# Контекст системы

Документ описывает состав компонентов `zamazka`, внешние системы, сквозные системные инварианты и известные архитектурные расхождения. Правила слоёв и направления импортов зафиксированы в [structure.md](../steering/structure.md), фактический стек — в [tech.md](../steering/tech.md). Актуальный ход реализации каждой возможности отражается в `brief.md` (`Current State`) и `tasks.md` соответствующей спецификации.

## Архитектура и состав пакетов

Точка запуска `cmd/zamazka` загружает и проверяет конфигурацию, инициализирует логирование и SQLite-хранилище истории (`db.NewWithContext` с `PRAGMA busy_timeout = 5000`, лимитами пула до инициализации и числовой сортировкой миграций) и выполняет единственную попытку входа в qBittorrent (нефатальную при отказе). При отказе стартового входа запускается HTTP-сервер Web UI (`internal/web`) на `127.0.0.1` в режиме «Только Обзор» (`OverviewOnly`: доступны только обзор и встроенный CSS, остальные сценарии отвечают `503 Service Unavailable`, фоновые задачи и восстановление не запускаются). При успешном входе собираются снимок `environment.Info`, прикладные сервисы `downloads`, `movieanalysis`, `seriesanalysis`, `animeanalysis`, `animeprocessing` (с адаптерами qBittorrent и `MKVMergeRunner`, парсерами `mediaparse`, `db.Repository`, проверкой MKV-файлов `remuxer.MKVChecker` и проверкой диска/inode `remuxer.DiskChecker`), единый шлюз применения `applyprocessing` (с адаптером `qbApplyAdapter`, `db.Repository` и делегированием сложных аниме в `animeprocessing`), сервис истории `processinghistory` и сервис пост-действий `postactions` (с `qbPostActionsAdapter`, `posterfetch.Fetcher`, `postfs.FS` и теми же парсерами `mediaparse`) с общей блокировкой мутаций `MutationGuard`, `historyfs.Cleaner` и составным проверщиком стадии переупаковки `RemuxStageChecker`; перед запуском полного HTTP-сервера Web UI выполняются восстановление зависших задач переупаковки (`RecoverStaleProcessing`) и завершение подготовленных стадий финализации (`RecoverRemuxFinalizations`). При остановке сервер завершает активные запросы за 5 секунд, затем точка запуска с ограниченным таймаутом ожидает завершения активных фоновых задач обработки аниме (`Wait`) до закрытия базы данных. Устаревший конвейер `internal/usecase/processor` в `cmd/zamazka` не подключается.

### Текущие пакеты

| Расположение | Назначение |
|---|---|
| `cmd/zamazka` | сборка зависимостей (адаптеры qBittorrent и `MKVMergeRunner`, парсеры `mediaparse`, `db.Repository`, `historyfs.Cleaner`, `posterfetch.Fetcher`, `postfs.FS`, `remuxer.MKVChecker`, `remuxer.DiskChecker`, `MutationGuard`, `applyprocessing`, `animeprocessing`, `processinghistory`, `postactions`), CLI-флаги (`--example-config`, `-h`/`--help`), режим `OverviewOnly` при ошибке стартового входа, стартовое восстановление (`RecoverStaleProcessing`, `RecoverRemuxFinalizations`), запуск HTTP-сервера Web UI и graceful shutdown |
| `internal/infra/config` | загрузка конфигурации (внешний TOML / встроенный TOML через `go:embed` + 6 поддерживаемых ENV, строгая типизация `WeaklyTypedInput = false`, `ssl_ignore = false` по умолчанию, генерация примера с сохранением комментариев) и валидация |
| `internal/logger` | настройка и создание модульных JSON-логгеров на `log/slog` |
| `internal/domain` | категории, режимы, версионированный `InputSnapshot`, расчёт отпечатка и дайджеста плана, доменные сущности (`Serial`, `Kino`, `Anime` включая `PosterURL`, `ExternalArtifact`), DTO анализа/применения/истории/пост-действий и sentinel-ошибки |
| `internal/usecase/environment` | формирование снимка состояния и действующих настроек (`Info`, `CategoryPair`, `ConnectionStatus`) для обзора `welcome` |
| `internal/usecase/downloads` | получение списков загрузок и подтверждённое удаление по настроенным категориям qBittorrent |
| `internal/usecase/movieanalysis` | read-only анализ фильма, разрешение конфликта видеофайлов, ручной пересчёт, `InputSnapshot` и диагностический снимок |
| `internal/usecase/seriesanalysis` | read-only анализ сериала и простых аниме-раздач, непрерывность серий, конфликты, ручной пересчёт, `InputSnapshot` и диагностический снимок |
| `internal/usecase/animeanalysis` | read-only анализ сложного аниме, группы озвучки и субтитров, конфликты, переиспользование MKV при сбойной переупаковке, план и `InputSnapshot` |
| `internal/usecase/applyprocessing` | единый шлюз применения подтверждённых планов: проверка `InputSnapshot` и `PlanDigest` до побочных эффектов, синхронное переименование и смена категории для фильмов и сериалов (с `AutoTMM`, `DryRun`, отчётом о частичных сбоях и записью в историю) и делегирование аниме/повтора в `animeprocessing` |
| `internal/usecase/animeprocessing` | исполнение подтверждённого плана сложного аниме (`flat_rename` с частичным отчётом и фоновый `remux`), режим `DryRun`, поэпизодный `retry`, запись `PlanDigest`, учёт `external_files`, `RecoverStaleProcessing` и `RecoverRemuxFinalizations` |
| `internal/usecase/processinghistory` | история обогащений: списки, карточка детализации, выгрузка JSON-отчёта и подтверждённые действия (`DeleteAll`, `DeleteRemuxOnly` с охватом всех внешних файлов записи в `media_root`, локальное «Забыть») |
| `internal/usecase/postactions` | корректирующие действия после обогащения под `MutationGuard` и `HistoryRevision`: проверка доступности, предпросмотр и повторное переименование по исходным именам (`DryRun`, qBittorrent и локальный перенос `remux`), загрузка и сохранение постера, создание/перезапись/удаление `nfo-файла` для единственной серии |
| `internal/usecase/processor` | legacy-пакет прототипа (не используется в `cmd/zamazka`, сохранён временно вне рабочего контура) |
| `internal/mediaparse` | разбор имён и структуры по стратегиям (`MovieParser`, `SeriesParser`, `AnimeParser`), классификация расширений, бонусов `extra`, постера и шрифтов, трансляция плейсхолдеров |
| `internal/infra/db` | SQLite-хранилище (`NewWithContext`, `PRAGMA busy_timeout = 5000`, лимиты пула до инициализации), встроенные SQL-миграции (`migrations/`, `path.Join`, проверка и числовая сортировка версий) и репозиторий истории (включая `anime.poster_url`, `plan_json`/`plan_digest`/`custom_pattern`, чекпоинты `anime_remux_episodes`, реестр `external_files`, транзакционное обновление пост-действий и `ListForeignExternalPaths`) |
| `internal/infra/historyfs` | фиксация идентичности файлов (`device_id`, `inode`, `size`, `mtime_unix_nano`) и безопасная очистка через `os.Root` |
| `internal/infra/posterfetch` | SSRF-безопасная HTTP/HTTPS-загрузка постеров без `ssl_ignore`, с блокировкой не-глобальных IP, лимитом редиректов, таймаутом, лимитом `10 MiB` и проверкой `JPEG`/`PNG`/`WebP` |
| `internal/infra/postfs` | безопасные локальные файловые операции пост-действий поверх `os.Root` и `historyfs.Cleaner`: атомарная запись, UTF-8 XML `<episodedetails>`, удаление, переименование с двухфазным разрешением циклов и уборка пустых каталогов |
| `internal/infra/qbittorrent` | фабрика и адаптер `v3` (WebUI API qBittorrent 5, пути `/api/v2/...`, категории и теги), общие типы и ошибки в `types/` |
| `internal/infra/remuxer` | read-only проверка наличия и целостности готовых MKV (`MKVChecker`), перекодировка субтитров в UTF-8, проверка свободного места и inode (`DiskChecker`) и запуск внешней утилиты `mkvmerge` (`MKVMergeRunner`) для переупаковки аниме в целевой каталог |
| `internal/web` | серверный Web UI (`NewHandler`, режим `OverviewOnly`, `CategoryPathsReader`, списки загрузок, удаление, анализ фильма, сериала и аниме со снимками, `POST /analysis/apply` с `DryRun` и экранами результата, `POST /anime/retry`, `/history` с карточкой и встроенными формами постера/`nfo-файла`, `/history/{type}/{id}/{edit,edit/apply,poster,nfo,nfo/delete}`, заголовки безопасности/CSP и `ETag` для CSS) на `html/template` и встроенном CSS по [ADR-002](decisions/ADR-002-server-rendered-web-ui.md) |

### Целевые расширения по спецификациям

- **Основные экраны Web UI** (списки загрузок, анализ фильмов/сериалов/аниме, подтверждение плана, история, пост-действия, потеряшки, перезагрузка) — развиваются поверх серверного HTML по [ADR-002](decisions/ADR-002-server-rendered-web-ui.md); состав экранов и порядок шагов зависят от открытого вопроса [Q-001](../open-questions.md).
- **Контур ревизии потеряшек** (`internal/usecase/revision`) — изолированный прикладной контур фонового и ручного обнаружения и очистки потеряшек по [orphan-handling](../specs/orphan-handling/brief.md).
- **Внешний поиск названия** (`internal/infra/search`) — необязательный адаптер подсказки названия по [external-lookup](../specs/external-lookup/brief.md) и [ADR-003](decisions/ADR-003-external-lookup-provider.md).
- **Интеграция с Jellyfin API** — не входит в ближайшие границы; отнесена в раздел `Future` файла [roadmap.md](../steering/roadmap.md).

Действия после обогащения (`internal/usecase/postactions`, `internal/infra/posterfetch`, `internal/infra/postfs` и маршруты `/history/{type}/{id}/{edit,edit/apply,poster,nfo,nfo/delete}`) переведены в рабочие пакеты выше; ход финальной проверки зафиксирован в [post-actions](../specs/post-actions/tasks.md).

## Внешние системы

- **qBittorrent**: источник списков загрузок, их файлов и путей категорий, а также HTTP-API переименования, смены категории, тегирования и удаления. Контракт адаптера: [contracts/qbittorrent.md](contracts/qbittorrent.md).
- **SQLite**: встроенная локальная БД истории `zamazka.db` в каталоге данных. Схема и правила хранения: [data-model.md](data-model.md).
- **mkvmerge (MKVToolNix)**: внешняя CLI-утилита в `PATH`, вызываемая из `internal/infra/remuxer` для сборки готовых файлов `remux` без перекодирования.
- **Провайдер внешнего поиска** (необязательный): внешний источник подсказки названия, запускаемый строго по явному действию пользователя; выбор провайдера зафиксирован как предложенный в [ADR-003](decisions/ADR-003-external-lookup-provider.md).

## Сквозные системные инварианты

Следующие правила действуют сразу для нескольких спецификаций и служат обязательными ориентирами при их проектировании:

1. **Разделение анализа и применения.** Граница `InputSnapshot` → `AnalysisResult` → `ProcessingPlan` → `Apply` реализована через `domain.InputSnapshot`, сервисы анализа (`movieanalysis`, `seriesanalysis`, `animeanalysis`) и единый шлюз `applyprocessing`: применение проверяет актуальность состава файлов в qBittorrent до первого побочного эффекта, а `DryRun` использует тот же подтверждённый план без изменения внешних систем и истории ([ADR-001](decisions/ADR-001-analysis-processing-boundary.md), [contracts/analysis-and-plan.md](contracts/analysis-and-plan.md)).
2. **Единый реестр внешних файлов приложения.** Все файлы, создаваемые `zamazka` на диске вне управления торрентом qBittorrent (`.nfo`, `.ignore`, скачанный файл постера, готовые MKV и сопутствующие файлы `remux` в целевом каталоге), учитываются единообразно в связке с записью истории. Это обеспечивает согласованное отображение, повторное переименование и зачистку в [processing-history](../specs/processing-history/requirements.md), [post-actions](../specs/post-actions/requirements.md) и [orphan-handling](../specs/orphan-handling/requirements.md) без «забытых» остатков на диске.
3. **Запрет скрытого автоудаления живых торрентов и файлов.** Приложение никогда не удаляет торренты в qBittorrent, исходные или готовые медиафайлы, `.nfo`, `.ignore` и постеры автоматически в фоне без явного подтверждения пользователя. Причины:
   - *риск неявного поведения*: фоновое удаление файлов с диска без явного согласия пользователя небезопасно для пользовательской медиатеки;
   - *риск ложного удаления полезного контента*: пользователь может сознательно снять торрент с раздачи, оставив медиафайлы (в том числе готовый `remux`) для просмотра, либо обновить раздачу онгоинга, из-за чего старый хеш временно пропадает из qBittorrent.
   При временной недоступности qBittorrent, сетевых сбоях или ошибках аутентификации записи не помечаются потеряшками и не удаляются.
4. **Проверка 100% завершения загрузки перед мутациями перезагрузки.** Обнаружение готового кандидата и любое применение (ручное или автоматическое) в сценарии [redownload](../specs/redownload/requirements.md) допускаются только после подтверждения, что новый торрент в qBittorrent полностью завершил скачивание. Незавершённые загрузки не переименовываются, не переупаковываются и не изменяют запись в истории.

## Известное расхождение

Рабочий контур приложения в `cmd/zamazka`, `internal/web`, `internal/domain`, `internal/usecase/*analysis`, `internal/usecase/applyprocessing`, `internal/usecase/animeprocessing` и `internal/infra/db` полностью реализует границу `InputSnapshot` → `ProcessingPlan` → `Apply` для фильмов, сериалов и аниме ([ADR-001](decisions/ADR-001-analysis-processing-boundary.md), [contracts/analysis-and-plan.md](contracts/analysis-and-plan.md)).

При этом устаревший пакет `internal/usecase/processor` (в котором фаза анализа возвращает DTO, а обработчики применения повторно запрашивают файлы у qBittorrent без версионированного снимка и проверки отпечатка) остаётся в репозитории временно как legacy-код и **не подключается в `cmd/zamazka`**. Фактическое состояние каждой возможности приведено в разделе `Current State` соответствующего `brief.md` и в `tasks.md`.
