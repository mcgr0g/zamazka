# Technical Design: post-actions

## Overview

**Purpose.** Спецификация `post-actions` предоставляет корректирующие действия над завершёнными обогащениями из карточки истории: объединённую правку названия (сезона/года/версии) и/или повторный разбор исходных имён по новому паттерну с предпросмотром и `DryRun`, скачивание и замену постера по ссылке, а также создание, обновление и удаление `nfo-файла` строго для записей с единственной серией.

**Users.** Пользователь `zamazka` открывает карточку завершённого обогащения в Web UI, при необходимости загружает постер или управляет `nfo-файлом` прямо на карточке либо переходит на вложенный экран «Правка названия» для повторного переименования без повторного запуска первичного анализа и без повторной переупаковки `mkvmerge`.

**Impact.** Добавляются новый прикладной пакет `internal/usecase/postactions`, инфраструктурные пакеты `internal/infra/posterfetch` и `internal/infra/postfs`, транзакционные методы обновления завершённой записи в `internal/infra/db`, колонка `poster_url` в таблице `anime`, маршруты и шаблоны Web UI, а также согласуется отбор внешних файлов медиатеки при удалении `DeleteRemuxOnly` в `internal/usecase/processinghistory`.

### Goals

- Повторное переименование строго от неизменных исходных имён из истории (с сохранением их якорем для последующих правок и будущего `redownload`).
- Безопасные операции на диске и в сети: `os.Root` без переходов по символическим ссылкам, защита от SSRF при загрузке постера без наследования `qbittorrent.ssl_ignore`, защита от перезаписи чужих файлов и файлов торрента.
- Единая модель опубликованного факта ([ADR-005](../../system/decisions/ADR-005-completed-enrichment-facts.md)) и реестра `external_files`, согласованная с `processing-history` и будущим `orphan-handling`.

### Non-Goals

- Первичный анализ, смена категории после обогащения и повторная сборка через `mkvmerge` (`movie-analysis`, `series-analysis`, `anime-analysis`, `apply-processing`, `anime-processing`).
- Переименование корневого каталога торрента в qBittorrent (`renameFolder`).
- Отдельная кнопка удаления постера до удаления записи из истории.
- Создание `nfo-файлов` для фильмов или многосерийных загрузок.
- Автоматическое обнаружение потеряшек (`orphan-handling`), перекачек (`redownload`) и внешний поиск подсказок названия (`external-lookup`).

## Boundary Commitments

### This Spec Owns

- Проверку доступности и актуальности файлов записи перед пост-действиями (qBittorrent для `kino`/`serial`/`flat_rename`; локальная медиатека для `remux`).
- Объединённую правку метаданных и/или повторный разбор исходных имён новым паттерном, предпросмотр, `DryRun`, выполнение переименования (включая перенос каталога релиза `remux` при смене названия или сезона) и автопересоздание существующего `nfo-файла`.
- Валидацию URL, безопасную HTTP/HTTPS-загрузку изображения, размещение и замену файла постера на диске с фиксацией URL, пути и `FileIdentity`.
- Проверку применимости (ровно 1 эпизод в `serial`/`anime`), генерацию XML `<episodedetails>`, создание, перезапись и ручное удаление `nfo-файла`.
- Транзакционное обновление завершённого агрегата истории, ревизии `history_revision` и реестра `external_files`.

### Out of Boundary

- `processing-history` владеет списками, сводкой, отчётом и сценариями удаления/«Забыть»; в рамках `post-actions` в него вносится только точечное исправление отбора пост-файлов (`poster_file`, `nfo_file`) внутри `media_root` для `DeleteRemuxOnly` и подключение встроенных блоков карточки.
- `apply-processing` и `anime-processing` владеют первичным применением и переупаковкой `mkvmerge`.
- `external-lookup` владеет кнопкой подбора названия из внешнего источника; форма «Правка названия» работает с введённым пользователем названием и допускает будущее добавление кнопки без ломки контракта.

### Allowed Dependencies

- SQLite (`internal/infra/db`), существующий адаптер qBittorrent (`internal/infra/qbittorrent`), парсеры и форматтеры Jellyfin (`internal/mediaparse`), `internal/infra/historyfs`, стандартная библиотека Go (`net/http`, `net/netip`, `encoding/xml`, `image/jpeg`, `image/png`, `os.Root`).
- Новые внешние библиотеки не добавляются.
- Прикладной пакет `internal/usecase/postactions` объявляет минимальные потребительские интерфейсы с доменными типами и не импортирует `internal/infra/*` или `internal/web`.
- При неудаче стартового входа в qBittorrent действует режим «Только Обзор» (`503` на все маршруты `post-actions` через `scenarioRoutes()`).

### Revalidation Triggers

- Изменение структуры `EnrichmentFact`, `HistoryScope`, `external_files` или `history_revision`: проверить `processing-history`, `orphan-handling` и `redownload`.
- Изменение правил формирования каталога или имён `remux` (`BuildAnimeRemuxTargetDir`, `BuildEpisodeFingerprint`): проверить `anime-analysis`, `anime-processing` и `redownload`.
- Изменение маршрутов `/history/{type}/{id}/...`: проверить паритет `OverviewOnly` (`TestOverviewOnlyRouteParity`) и `CrossOriginProtection`.

## Architecture

### Existing Architecture Analysis

Текущая реализация `processing-history` уже публикует `EnrichmentFact` (с парами `Renames`, сводкой `Summary`, `Files`, `Scopes` и ревизией `history_revision`), сохраняет исходный подтверждённый план с `InputSnapshot` в `plan_json`, ведёт реестр `external_files` с `FileIdentity` и координирует мутации через `MutationGuard` по хешу.

При этом выявлены два точечных зазора:
1. В таблице `anime` и структуре `domain.Anime` отсутствует поле `poster_url` (у `kino` и `serial` оно уже есть).
2. В `processinghistory.buildRemuxScope` фильтрация `external_files` для `DeleteRemuxOnly` опирается на `domain.IsRemuxArtifact` и пропускает `ArtifactPosterFile` и `ArtifactNFOFile`, созданные пост-действиями внутри `media_root`. Оба зазора закрываются в рамках этой спецификации.

### Architecture Pattern & Boundary Map

```mermaid
flowchart LR
    Web[Серверный Web UI<br/>internal/web] --> Post[Сервис пост-действий<br/>internal/usecase/postactions]
    Post --> Parse[Парсеры и форматтеры<br/>internal/mediaparse]
    Post --> Repo[Репозиторий SQLite<br/>internal/infra/db]
    Post --> QB[Адаптер qBittorrent<br/>cmd/zamazka]
    Post --> Fetch[Загрузчик постеров<br/>internal/infra/posterfetch]
    Post --> FS[Файловые операции<br/>internal/infra/postfs]
    FS --> HFS[Фиксация идентичности<br/>internal/infra/historyfs]
    QB --> QBit[qBittorrent API]
    Fetch --> HTTP[Внешний HTTP/HTTPS]
    FS --> Disk[Локальная ФС os.Root]
```

**Architecture Integration.** Стрелки показывают направление вызовов, не импортов. `cmd/zamazka` собирает реализации и передаёт их в `postactions.Service` через потребительские интерфейсы, подключая общий `MutationGuard` (тот же экземпляр, что у `applyprocessing`, `animeprocessing` и `processinghistory`). Все мутации защищены проверкой `HistoryRevision` под блокировкой хеша.

### Technology Stack

| Layer | Choice / Version | Role in Feature | Notes |
|---|---|---|---|
| Web | Go 1.25.7, `net/http`, `html/template`, Bulma 1.0.4 | Карточка со встроенными формами постера/NFO, экран правки и экран результата | [ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md), [screen-map.md](../../design/screen-map.md) |
| Application | Go 1.25.7 (`internal/usecase/postactions`) | Предусловия, расчёт переименований, `DryRun`, оркестрация постера и NFO | Потребительские интерфейсы, параметры `*T` |
| Parsing | `internal/mediaparse`, `internal/domain` | Разбор паттерна по исходным именам и форматтеры Jellyfin | Без дублирования формул |
| Storage | `database/sql`, `modernc.org/sqlite` 1.46.1 | Чтение контекста и транзакционное обновление с проверкой `history_revision` | Правка в `001_init.up.sql` до release-тегов `v*` |
| External HTTP | Go stdlib `net/http`, `net/netip`, `image/jpeg`, `image/png` | Валидация URL, SSRF-безопасная загрузка и проверка байтов постера | Не наследует `qbittorrent.ssl_ignore` |
| Local FS | Go stdlib `os.Root`, `encoding/xml`, `internal/infra/historyfs` | Атомарная запись постера и NFO, переименование/перенос `remux`, очистка пустых каталогов | Без `RemoveAll` и переходов по symlink |

## File Structure Plan

### Directory Structure

| File | Responsibility |
|---|---|
| `internal/domain/post_actions.go` | Новый: DTO контекста доступности, запросов/предпросмотра/исходов переименования, постера и NFO, метаданные транзакционного обновления и sentinel-ошибки пост-действий. |
| `internal/usecase/postactions/interface.go` | Новый: потребительские интерфейсы (`Repository`, `TorrentOperations`, `PosterFetcher`, `FileOperations`, `MutationGuard`, парсеры `MovieParser`, `SeriesParser`, `AnimeParser`). |
| `internal/usecase/postactions/service.go` | Новый: конструктор, проверка доступности и предусловий (`Availability`), общие хелперы ревизии, блокировки и структурного логирования. |
| `internal/usecase/postactions/rename.go` | Новый: извлечение неизменных исходных имён, пересчёт плана для `kino`, `serial`, `flat_rename` и `remux`, разрешение цепочек/циклов, `DryRun`, выполнение переименования и автопересоздание NFO. |
| `internal/usecase/postactions/poster.go` | Новый: проверка доступности, выбор безопасного пути постера (`poster.<ext>` / `folder.<ext>` / `<VideoStem>-poster.<ext>`), скачивание, атомарная замена и обновление истории. |
| `internal/usecase/postactions/nfo.go` | Новый: строгая проверка единственной серии, создание/перезапись и ручное удаление `nfo-файла`, обновление `external_files` и сводки. |
| `internal/infra/posterfetch/fetcher.go` | Новый: валидация URL, SSRF-защищённый `DialContext` + проверка редиректов, лимиты времени/размера и верификация байтов JPEG/PNG/WebP. |
| `internal/infra/postfs/fs.go` | Новый: генерация XML `<episodedetails>`, атомарная запись/удаление постера и NFO через `os.Root`, проверка доступности и переименование/перенос `remux` с уборкой пустых частных каталогов. |
| `internal/infra/db/post_actions.go` | Новый: `GetCompletedForPostActions`, `UpdateCompletedPostActions` (атомарное обновление основной таблицы, `external_files` и новой `history_revision`), `ListForeignExternalPaths`. |
| `cmd/zamazka/post_actions_adapter.go` | Новый: адаптер qBittorrent (`InspectWithFiles`, `RenameFile`) с единым классификатором ошибок и безопасной обёрткой без раскрытия сырых ответов API. |
| `internal/web/post_actions.go` | Новый: обработчики экрана «Правка названия», `DryRun`/применения, встроенных форм постера и NFO на карточке, перевод ошибок и view-модели. |
| `internal/web/templates/post_action_edit.html` | Новый: форма правки названия/сезона/года/версии/паттерна, справка плейсхолдеров, предпросмотр переименований и кнопки «Пробный запуск (DryRun)» / «Применить». |
| `internal/web/templates/post_action_result.html` | Новый: экран результата правки (`DryRun` с переходом к применению, `Готово`, `Частичный сбой` с выполненными и оставшимися шагами). |
| `internal/usecase/postactions/*_test.go`, `internal/infra/posterfetch/fetcher_test.go`, `internal/infra/postfs/fs_test.go`, `internal/infra/db/post_actions_test.go`, `cmd/zamazka/post_actions_adapter_test.go`, `internal/web/post_actions_test.go`, `cmd/zamazka/post_actions_browser_test.go` | Новые: модульные, интеграционные и сквозные браузерные тесты соответствующих пакетов. |

### Modified Files

| File | Change |
|---|---|
| `internal/domain/entity.go` | Добавить поле `PosterURL string` в `domain.Anime`. |
| `internal/infra/db/migrations/001_init.up.sql` | Добавить колонку `poster_url TEXT NOT NULL DEFAULT ''` в таблицу `anime`; синхронизировать `docs/system/data-model.md`. |
| `internal/infra/db/repository.go`, `internal/infra/db/processing_history.go` | Поддержать `poster_url` при чтении и записи `anime`. |
| `internal/usecase/processinghistory/delete.go` | В `buildRemuxScope` включать в зачистку все `external_files` записи внутри подтверждённого `media_root` (включая `poster_file` и `nfo_file`). |
| `internal/web/handler.go` | Добавить зависимость `PostActions`, шаблоны `post_action_edit.html` и `post_action_result.html` и зарегистрировать маршруты `post-actions` в `scenarioRoutes()` с `CrossOriginProtection` на мутирующих `POST`. |
| `internal/web/processing_history.go`, `internal/web/templates/history_detail.html` | Подключить встроенные блоки карточки: статус доступности пост-действий, ссылку «Исправить название или паттерн», форму постера по ссылке и блок управления `nfo-файлом`. |
| `cmd/zamazka/main.go` | Собрать `posterfetch`, `postfs`, `qbPostActionsAdapter`, `postactions.Service` (с общим `MutationGuard` и парсерами `mediaparse`) и передать в `web.Dependencies`. |

## System Flows

### Flow 1: Повторное переименование (предпросмотр → DryRun / Применение)

```mermaid
flowchart TD
    Card[Карточка истории] --> EditGet[GET /edit: загрузка и проверка доступности]
    EditGet -->|Недоступно| Blocked[Показ причины блокировки без формы]
    EditGet -->|Доступно| Form[Форма: название, сезон/год/версия, паттерн]
    Form --> Preview[POST /edit: разбор исходных имён без мутаций]
    Preview -->|Ошибка паттерна/конфликт| FormErr[Показ ошибки на форме]
    Preview -->|План готов| ShowPlan[Предпросмотр: текущее -> новое + каталог remux + NFO]
    ShowPlan --> DryRun[POST /edit/apply dry_run=1]
    DryRun --> DryView[Результат DryRun + кнопка Применить]
    ShowPlan --> Apply[POST /edit/apply dry_run=0]
    DryView --> Apply
    Apply --> Guard[MutationGuard + проверка HistoryRevision и доступности]
    Guard -->|Конфликт/недоступно| ErrView[Результат: ошибка без изменений]
    Guard -->|ОК| Exec{Тип и стратегия}
    Exec -->|kino / serial / flat_rename| QBRename[RenameFile в qBittorrent + переименование single-file постера]
    Exec -->|anime remux| RemuxMove[Переименование и перенос в mediaRoot/Title/Season XX через os.Root]
    QBRename -->|Сбой на шаге k| Partial[Остановка: выполненные и оставшиеся шаги, история не меняется]
    RemuxMove -->|Сбой на шаге k| Partial
    QBRename -->|Успех| NFO{Был ли nfo-файл?}
    RemuxMove -->|Успех| NFO
    NFO -->|Да| RecreateNFO[Запись нового .nfo -> удаление старого .nfo]
    NFO -->|Нет| Commit[Атомарное обновление SQLite + новая ревизия]
    RecreateNFO -->|Успех| Commit
    RecreateNFO -->|Ошибка NFO| CommitPartial[Сохранение новых имён файлов + возврат частичной ошибки NFO]
    Commit -->|Успех| Done[Результат: Готово -> ссылка на карточку]
    Commit -->|Ошибка БД| DBFail[Внешние изменения выполнены, ошибка БД]
```

**Flow Decisions:**
- При `DryRun` внешние системы и SQLite не изменяются; в структурный лог пишется blueprint-запись, а на экране результата рендерится форма «Применить» с теми же параметрами и актуальной `revision`.
- Цепочки переименований (`A → B, B → C`) упорядочиваются топологически; циклы (`A ↔ B`) разрешаются двухфазно через уникальное временное имя в том же каталоге (`.zamazka-tmp-<id>-<n><ext>`).
- Если все переименования файлов прошли, а автопересоздание `nfo-файла` упало на диске, обновлённые имена файлов и метаданные фиксируются в истории (чтобы не потерять трекинг уже переименованных файлов), при этом операция возвращает частичную ошибку (`Completed: false`), явно показывая, что видео переименованы, а `nfo-файл` не пересоздан и требует повтора с карточки.

### Flow 2: Загрузка постера по ссылке и жизненный цикл `nfo-файла`

```mermaid
flowchart TD
    Card[Карточка /history/type/id] --> PosterPost[POST /poster]
    PosterPost --> CheckP[MutationGuard + HistoryRevision + доступность]
    CheckP --> Fetch[posterfetch: URL + SSRF-check + TLS + лимит 10 MiB + JPEG/PNG/WebP]
    Fetch -->|Ошибка| RejectP[Отклонение без удаления прежнего постера и без изменения БД]
    Fetch -->|ОК| ResolveP[Выбор пути: poster/folder/stem-poster + проверка коллизий]
    ResolveP --> WriteP[postfs: атомарная запись + Capture Identity + удаление старого постера]
    WriteP --> SaveP[SQLite: poster_url + external_files + Summary.HasPoster + новая ревизия]

    Card --> NFOCreate[POST /nfo]
    NFOCreate --> CheckN[Проверка: serial/anime и ровно 1 эпизод + ревизия + доступность]
    CheckN -->|Неприменимо| RejectN[Отказ без создания файла]
    CheckN -->|ОК| WriteN[postfs: XML episodedetails -> атомарная запись VideoStem.nfo]
    WriteN --> SaveN[SQLite: external_files + Summary.HasNFO=true + новая ревизия]

    Card --> NFODel[POST /nfo/delete]
    NFODel --> DelN[postfs: удаление зарегистрированного .nfo через os.Root]
    DelN -->|Удалён или уже отсутствовал| SaveDelN[SQLite: удалить из external_files + HasNFO=false + новая ревизия]
    DelN -->|Ошибка ФС| KeepN[История не меняется, показ причины]
```

## Requirements Traceability

| Requirement | Summary | Components | Interfaces | Flows |
|---|---|---|---|---|
| 1.1 | Проверка доступности qBittorrent и загрузки для обычных и `flat-rename` | PostActions Service, qBittorrent Adapter | `InspectAvailability`, `InspectWithFiles` | Flow 1, Flow 2 |
| 1.2 | Блокировка пост-действий при недоступности/отсутствии/расхождении файлов в qBittorrent | PostActions Service, Web UI | `InspectAvailability` | Flow 1, Flow 2 |
| 1.3 | Проверка каталога медиатеки и файлов `remux` без записи в qBittorrent | PostActions Service, PostFS | `InspectAvailability`, `CheckRemuxFiles` | Flow 1, Flow 2 |
| 1.4 | Блокировка пост-действий `remux` при отсутствии каталога или файлов | PostActions Service, Web UI | `InspectAvailability` | Flow 1, Flow 2 |
| 2.1 | Изменение названия (сезона/года/версии) и/или паттерна с фиксированной конвенцией Jellyfin | PostActions Service, MediaParse, Web UI | `PrepareEdit`, `PreviewRename` | Flow 1 |
| 2.2 | Применение нового паттерна к неизменным исходным именам из истории | PostActions Service, Repository, MediaParse | `GetCompletedForPostActions`, `PreviewRename` | Flow 1 |
| 2.3 | Отклонение некорректного паттерна, пустого названия или конфликта путей | PostActions Service, Domain Validation | `PreviewRename`, `ValidateRenamePairs` | Flow 1 |
| 2.4 | Обязательный предпросмотр (`текущее → новое`, каталог `remux`) и подтверждение | PostActions Service, Web UI | `PreviewRename`, `ApplyRename` | Flow 1 |
| 2.5 | Поддержка пробного запуска (`DryRun`) с переходом к применению | PostActions Service, Web UI | `ApplyRename` (`DryRun=true`) | Flow 1 |
| 3.1 | Переименование через qBittorrent (включая дорожки `flat-rename`) без смены категории | PostActions Service, qBittorrent Adapter | `RenameFile` | Flow 1 |
| 3.2 | Переименование и перенос `remux` на диске с уборкой пустых папок без `mkvmerge` и qBittorrent | PostActions Service, PostFS | `ApplyRemuxMoves` | Flow 1 |
| 3.3 | Обновление истории, метаданных, ревизии и путей с сохранением исходных имён | PostActions Service, Repository | `UpdateCompletedPostActions` | Flow 1 |
| 3.4 | Автопересоздание ранее созданного `nfo-файла` после переименования | PostActions Service, PostFS, Repository | `WriteEpisodeNFO`, `RemoveFile` | Flow 1 |
| 3.5 | Остановка на ошибке, показ выполненных и оставшихся шагов без ложного успеха | PostActions Service, Web UI | `PostActionRenameOutcome` | Flow 1 |
| 4.1 | Проверка формата и допустимости ссылки на постер до загрузки | PosterFetcher, PostActions Service | `FetchPoster` | Flow 2 |
| 4.2 | Отклонение невалидного URL, недоступности, превышения лимита или не-изображения без потерь | PosterFetcher, PostActions Service | `FetchPoster`, `SavePoster` | Flow 2 |
| 4.3 | Сохранение файла постера рядом с контентом с безопасной заменой прежнего | PostActions Service, PostFS | `WriteFileAtomic`, `RemoveFile` | Flow 2 |
| 4.4 | Сохранение `poster_url`, пути и `FileIdentity` в истории и `external_files` (и очистка при удалении) | Repository, ProcessingHistory | `UpdateCompletedPostActions`, `buildRemuxScope` | Flow 2 |
| 5.1 | Проверка условия единственной серии (`serial`/`anime`, 1 эпизод) | PostActions Service | `CheckNFOEligibility`, `SaveNFO` | Flow 2 |
| 5.2 | Отказ для фильмов и загрузок с 0 или >1 эпизодами | PostActions Service, Web UI | `SaveNFO` | Flow 2 |
| 5.3 | Генерация, атомарная запись/перезапись `<VideoStem>.nfo` и регистрация в `external_files` | PostActions Service, PostFS, Repository | `WriteEpisodeNFO`, `UpdateCompletedPostActions` | Flow 2 |
| 5.4 | Ручное удаление `nfo-файла` (включая обработку отсутствия на диске) и очистка истории | PostActions Service, PostFS, Repository | `DeleteNFO`, `RemoveFile` | Flow 2 |
| 5.5 | Ошибка ФС при записи/удалении `nfo-файла` без ложного обновления истории | PostActions Service, PostFS | `SaveNFO`, `DeleteNFO` | Flow 2 |

## Components and Interfaces

| Component | Domain/Layer | Intent | Req Coverage | Key Dependencies (P0/P1) | Contracts |
|---|---|---|---|---|---|
| PostActions Service | Прикладной (`internal/usecase/postactions`) | Проверка доступности, расчёт и выполнение правки, постера и NFO | 1.1–5.5 | Repository (P0), MediaParse (P0), QB Adapter (P0), PostFS (P0), PosterFetcher (P0), MutationGuard (P0) | Service, State |
| History Repository Ext | Инфраструктура (`internal/infra/db`) | Чтение контекста правки и транзакционное обновление с проверкой `history_revision` | 2.2, 3.3, 3.4, 4.4, 5.3, 5.4 | SQLite (P0) | Service, State |
| Poster Fetcher | Инфраструктура (`internal/infra/posterfetch`) | Валидация URL, SSRF-защищённое скачивание и проверка изображения | 4.1, 4.2 | Go `net/http`, `net/netip` (P0) | Service |
| PostFS Adapter | Инфраструктура (`internal/infra/postfs`) | Атомарная запись постера/NFO, переименование/перенос `remux` через `os.Root` | 1.3, 1.4, 3.2, 3.4, 4.3, 5.3–5.5 | `os.Root`, `historyfs.Cleaner` (P0) | Service |
| qBittorrent Post Adapter | Сборка (`cmd/zamazka`) | Проверка наличия торрента, списка файлов и вызов `RenameFile` | 1.1, 1.2, 3.1 | `qbittorrent/types.Client` (P0) | Service |
| ProcessingHistory Remux Scope Fix | Прикладной (`internal/usecase/processinghistory`) | Включение `poster_file` и `nfo_file` внутри `media_root` в `DeleteRemuxOnly` | 4.4, 5.3 | `internal/domain` (P0) | Service |
| PostActions Web UI | Представление (`internal/web`) | Встроенные формы карточки, экран «Правка названия» и экран результата | 1.2, 1.4, 2.1, 2.3–2.5, 3.5, 4.1–4.4, 5.1–5.5 | PostActions Service (P0), History Service (P0) | API |

### Application Layer

#### PostActions Service (`internal/usecase/postactions`)

| Field | Detail |
|---|---|
| Intent | Единая точка координации всех корректирующих действий над завершённым обогащением. |
| Requirements | 1.1, 1.2, 1.3, 1.4, 2.1, 2.2, 2.3, 2.4, 2.5, 3.1, 3.2, 3.3, 3.4, 3.5, 4.1, 4.2, 4.3, 4.4, 5.1, 5.2, 5.3, 5.4, 5.5 |

**Responsibilities & Constraints.** Не импортирует `infra/*` и `web`; все многопольные структуры запросов/результатов передаёт по указателю (`*T`); все мутации берут `MutationGuard.Lock(ctx, hash)` и повторно читают агрегат и сверяют `HistoryRevision` под блокировкой (защита от TOCTOU).

**Dependencies**
- Inbound: `internal/web` (P0).
- Outbound: `Repository`, `TorrentOperations`, `PosterFetcher`, `FileOperations`, `MutationGuard`, `MovieParser`/`SeriesParser`/`AnimeParser` (P0).

**Contracts:** Service [x], State [x]

##### Service Interface

```go
// Входные и выходные контракты в internal/domain/post_actions.go
InspectCardState(ctx context.Context, key domain.HistoryKey) (*domain.PostActionCardState, error)
LoadEditForm(ctx context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error)
PreviewRename(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionEditView, error)
ApplyRename(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error)
SavePoster(ctx context.Context, req *domain.PostActionPosterRequest) (*domain.PostActionPosterOutcome, error)
SaveNFO(ctx context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error)
DeleteNFO(ctx context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error)
```

**Ключевые инварианты операций:**
- `InspectCardState` возвращает для карточки: доступность пост-действий (`Available`, `BlockedReason`, `BlockedCode`), текущий `PosterURL`, состояние NFO (`NFOEligible`, `NFOIneligibleReason`, `HasNFO`, `NFOFileName`), актуальную `Revision` и `CustomPattern`. Для `kino`/`serial`/`flat_rename` проверяет qBittorrent (ошибка связи не ломает карточку — возвращает `Available: false` с безопасной причиной); для `remux` проверяет только локальную медиатеку без обращения к qBittorrent.
- `PreviewRename` и `ApplyRename` пересчитывают новые имена строго по неизменным исходным именам из `fact.Renames[i].SourceName` и исходному `plan_json`:
  - `kino`: при изменённом паттерне разбирает исходное имя главного видеофайла через `MovieParser.ParseMovieWithPattern`, применяет явно введённые `Title` / `Year` / `Version`, форматирует через `mediaparse.FormatMovieTargetName`, сохраняет относительный подкаталог.
  - `serial`: при изменённом паттерне разбирает исходные видеофайлы эпизодов через `SeriesParser.ParseSeriesWithPattern` (проверяя, что все исходные эпизоды распознаны без дублей номеров серий), применяет введённые `Title` и `Season`, форматирует через `mediaparse.FormatSeriesTargetName`, сохраняет относительные подкаталоги.
  - `anime` (`flat_rename`): при изменённом паттерне разбирает исходные видеофайлы эпизодов через `AnimeParser.ParseVideoWithPattern` (если паттерн не менялся — сохраняет исходные номера эпизодов из `plan_json`), применяет `Title` и `Season`, формирует новые имена видео (`FormatAnimeEpisodeBaseName`) и синхронные имена выбранных дорожек (`FormatAnimeTrackTargetName` с сохранёнными `Language` и `Group`) в `commonRoot` с `uniqueTargetRelPath`.
  - `anime` (`remux`): аналогично пересчитывает номера эпизодов и `FormatAnimeRemuxTargetName`, вычисляет целевой каталог `domain.BuildAnimeRemuxTargetDir(mediaRoot, title, seasonCode)`, формирует перечень переносов/переименований для `remux_episode`, `remux_poster`/`poster_file`, `remux_extra` и (если есть) `nfo_file`.
- Защита от пустых/нулевых изменений: если при `PreviewRename` ни одно имя файла и целевой каталог не меняются, но изменились метаданные (например, паттерн при тех же итоговых именах), система явно показывает, что переименований файлов нет, и позволяет применить обновление метаданных либо сообщает, что изменений нет.
- `SavePoster`: определяет целевой путь постера:
  1. Для `remux` — `<targetDir>/poster.<ext>` (внутри `mediaRoot`).
  2. Для `kino`/`serial`/`flat_rename`, если `ContentPath` — каталог (многофайловая раздача или торрент с корневой папкой внутри `SavePath`) — `<contentDir>/poster.<ext>`; если имя `poster.<ext>` занято файлом самого торрента (присутствует в `GetFiles` и отсутствует в `external_files` записи), используется `<contentDir>/folder.<ext>`.
  3. Для однофайлового торрента без собственной папки (`ContentPath` — файл прямо внутри `SavePath`) — `<SavePath>/<VideoStem>-poster.<ext>`.
  Перед записью проверяет `ListForeignExternalPaths`, чтобы не перезаписать файл другой записи истории. После атомарной записи нового файла удаляет прежний собственный `ArtifactPosterFile` или `ArtifactRemuxPoster` (если путь изменился).
- `SaveNFO` / `DeleteNFO`:
  - `NFOEligible == true` строго при `(ContentType == CategorySerial || ContentType == CategoryAnime) && episodeCount == 1 && currentEpisodeVideoPath != ""`.
  - Путь файла: `<EpisodeVideoDir>/<EpisodeVideoStem>.nfo`. Перед записью проверяет, что путь не занят файлом торрента или чужим `external_files`.
  - При `DeleteNFO`: удаляет зарегистрированный `ArtifactNFOFile` через `postfs.RemoveFile`; если файл уже отсутствовал (`AlreadyAbsent`), снимает его из `external_files`, ставит `Summary.HasNFO = false` и возвращает уведомление; при ошибке ФС история не обновляется.

##### State Management

Все мутации (`ApplyRename` с `DryRun == false`, `SavePoster`, `SaveNFO`, `DeleteNFO`) выполняются под `MutationGuard.Lock(ctx, torrentHash)` и сверяют `HistoryRevision` как до, так и внутри транзакции SQLite. Каждая успешная мутация генерирует новый `HistoryRevision` (UUID v7), поэтому любые открытые вкладки подтверждения удаления или правки со старой ревизией безопасно отклоняются с `409 Conflict`.

### Infrastructure Layer

#### History Repository Extension (`internal/infra/db/post_actions.go`)

| Field | Detail |
|---|---|
| Intent | Чтение полного контекста редактирования завершённой записи и атомарная публикация результата пост-действий. |
| Requirements | 2.2, 3.3, 3.4, 4.4, 5.3, 5.4 |

**Contracts:** Service [x], State [x]

##### Service Interface

```go
GetCompletedForPostActions(ctx context.Context, key domain.HistoryKey) (*domain.PostActionRecord, error)
UpdateCompletedPostActions(ctx context.Context, update *domain.PostActionDBUpdate) error
ListForeignExternalPaths(ctx context.Context, excludeHash string, root string) (map[string]string, error)
```

`UpdateCompletedPostActions` в одной SQL-транзакции:
1. Сверяет `id`, предикат завершённости и `history_revision = expectedRevision` (при несовпадении возвращает `domain.ErrHistoryRevisionConflict`).
2. Обновляет основную таблицу (`kino`, `serial` или `anime`): `title`, `custom_pattern`, `mode`, `poster_url` (плюс `year` для `kino`, `season` и `target_path` для `anime`), новую `history_revision`, `history_summary_json`, `history_result_json`, `updated_at = CURRENT_TIMESTAMP`. Поля `plan_json` и `plan_digest` (хранящие исходный `InputSnapshot`) не перезаписываются.
3. Применяет дельту `external_files`: удаляет снятые пути (`RemoveArtifactPaths`) и делает `UPSERT` добавленных/обновлённых `UpsertArtifacts` с их `FileIdentity`.

Временная таблица контрольных точек `anime_remux_episodes` (штатно очищаемая при публикации завершённого `remux` в `PublishRemuxCompletion`) не читается и не изменяется `post-actions`: данные завершённой переупаковки берутся исключительно из постоянной опубликованной истории (`EnrichmentFact`, `external_files`, неизменяемый `plan_json`).

#### Poster Fetcher (`internal/infra/posterfetch`)

| Field | Detail |
|---|---|
| Intent | Валидация URL и безопасное скачивание изображения постера по HTTP/HTTPS. |
| Requirements | 4.1, 4.2 |

**Contracts:** Service [x]

##### Service Interface

```go
FetchPoster(ctx context.Context, rawURL string) (*domain.DownloadedPoster, error)
```

**Validation & Security Rules:**
- Схема строго `http` или `https`; непустой hostname; запрещены `UserInfo` (`user:pass@`), управляющие символы и невалидный URL → `domain.ErrPostActionInvalidPosterURL`.
- Отдельный `http.Transport` с `TLSClientConfig` по умолчанию (никогда не включает `InsecureSkipVerify` из `qbittorrent.ssl_ignore`), общий таймаут `15s`, до `5` редиректов (каждый целевой URL редиректа проходит ту же валидацию схемы/хоста/UserInfo).
- Собственный `DialContext`: разрешает IP через `net.DefaultResolver.LookupNetIP(ctx, "ip", host)`, отфильтровывает и блокирует любой адрес, не являющийся глобальным unicast (`!addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() || cgnatPrefix.Contains(addr)`), и подключается строго к проверенному IP (защита от DNS rebinding) → при отказе `domain.ErrPostActionPosterURLBlocked`.
- Чтение ответа через `io.LimitReader(resp.Body, 10<<20 + 1)`: при превышении `10 MiB` → `domain.ErrPostActionPosterTooLarge`.
- Проверка реального содержимого:
  - JPEG: `image/jpeg.DecodeConfig` + расширение `.jpg`;
  - PNG: `image/png.DecodeConfig` + расширение `.png`;
  - WebP: `http.DetectContentType` == `"image/webp"` + проверка структуры заголовка `RIFF....WEBP` и чанка `VP8 `/`VP8L`/`VP8X` + расширение `.webp`.
  - Любой другой тип или битое изображение → `domain.ErrPostActionPosterInvalidImage`.

#### PostFS Adapter (`internal/infra/postfs`)

| Field | Detail |
|---|---|
| Intent | Безопасные файловые операции на диске через `os.Root` для постера, `nfo-файла` и `remux`. |
| Requirements | 1.3, 1.4, 3.2, 3.4, 4.3, 5.3, 5.4, 5.5 |

**Contracts:** Service [x]

##### Service Interface

```go
CheckFilesExist(ctx context.Context, root string, paths []string) (missing []string, err error)
PathExists(ctx context.Context, root, targetPath string) (exists bool, err error)
WriteFileAtomic(ctx context.Context, root, targetPath string, content []byte) (domain.FileIdentity, error)
WriteEpisodeNFO(ctx context.Context, root, targetPath string, nfo *domain.EpisodeNFO) (domain.FileIdentity, error)
RemoveFile(ctx context.Context, root, targetPath string) (alreadyAbsent bool, err error)
RenameFiles(ctx context.Context, root string, moves []domain.PostActionFileMove) (results []domain.PostActionMovedFile, err error)
RemoveEmptyDirs(ctx context.Context, root string, dirs []string) []domain.PostActionDirCleanupResult
```

**Implementation Notes:**
- Все пути проверяются на нахождение строго внутри `root` (`os.OpenRoot(root)`), без `..` и без переходов по символическим ссылкам (`Lstat` / `root.Stat` + проверка отсутствия symlink на промежуточных сегментах).
- `WriteFileAtomic`: создаёт недостающие подкаталоги внутри `root` (`MkdirAll` относительно `root`), пишет во временный файл `.zamazka-tmp-<uuid>` в том же каталоге, `Sync` + `Close`, `root.Rename(tmpRel, targetRel)`, и снимает `FileIdentity` через `historyfs.Capture` (при ошибке удаляет временный файл).
- `WriteEpisodeNFO`: формирует UTF-8 XML:
  ```xml
  <?xml version="1.0" encoding="utf-8" standalone="yes"?>
  <episodedetails>
    <title>Show Title - S01E01</title>
    <showtitle>Show Title</showtitle>
    <season>1</season>
    <episode>1</episode>
  </episodedetails>
  ```
  и записывает через `WriteFileAtomic`.
- `RenameFiles`: до первого переименования проверяет, что ни один конечный путь (не являющийся источником в этом же пакете) не занят существующим файлом на диске (`ErrPostActionTargetConflict`); создаёт целевые подкаталоги внутри `root`, выполняет двухфазный перенос при циклах и возвращает фактически выполненные перемещения (с новыми `FileIdentity`) для отчёта при частичной ошибке.
- `RemoveEmptyDirs`: сортирует каталоги от самых глубоких к корню и удаляет через `root.Remove`, только если каталог пуст и не совпадает с `root`.

#### qBittorrent Post Adapter (`cmd/zamazka/post_actions_adapter.go`)

| Field | Detail |
|---|---|
| Intent | Проверка доступности загрузки, списка текущих файлов и переименование через `qbittorrent/types.Client`. |
| Requirements | 1.1, 1.2, 3.1 |

**Contracts:** Service [x]

##### Service Interface

```go
InspectWithFiles(ctx context.Context, hash string) (domain.PostActionTorrentView, error)
RenameFile(ctx context.Context, hash, oldPath, newPath string) error
```

Все ошибки `GetDownloads`, `GetFiles` и `RenameFile` проходят через единый классификатор адаптера (по [contracts/qbittorrent.md](../../system/contracts/qbittorrent.md)), различающий `ErrPostActionQBUnavailable` (`AuthError`, network/TLS, canceled), `ErrPostActionQBOutcomeUnknown` (timeout, `DeadlineExceeded` на мутации) и `ErrPostActionQBRejected` (HTTP 4xx/5xx без раскрытия сырого тела ответа).

### Presentation Layer

#### PostActions Web UI (`internal/web`)

| Field | Detail |
|---|---|
| Intent | Встроенные формы постера и `nfo-файла` на карточке истории, экран «Правка названия» и экран результата. |
| Requirements | 1.2, 1.4, 2.1, 2.3, 2.4, 2.5, 3.5, 4.1, 4.2, 4.3, 4.4, 5.1, 5.2, 5.3, 5.4, 5.5 |

**Contracts:** API [x]

##### API Contract

Все маршруты относительны к `basePath`, регистрируются в `scenarioRoutes()` (`OverviewOnly` → `503`), мутирующие `POST` защищены `net/http.CrossOriginProtection` и ограничены `http.MaxBytesReader` (`64 KiB`).

| Method | Endpoint | Request | Response | Errors |
|---|---|---|---|---|
| GET/HEAD | `/history/{type}/{id}` | Ключ записи | 200, карточка со сводкой + статус доступности пост-действий + встроенные формы постера и `nfo-файла` + ссылка в «Правку» | 400, 404, 500 |
| GET/HEAD | `/history/{type}/{id}/edit` | Ключ записи | 200, экран «Правка названия» (исходные имена, форма, начальный предпросмотр или баннер блокировки) | 400, 404, 500 |
| POST | `/history/{type}/{id}/edit` | Форма `title`, `season`/`year`/`version`, `pattern`, `revision` | 200, пересчитанный предпросмотр без побочных эффектов (или ошибки валидации) | 400, 404, 409, 500 |
| POST | `/history/{type}/{id}/edit/apply` | Форма + `dry_run=1\|0`, `revision` | 200, экран результата (`DryRun`, `Готово` или `Частичный сбой`) | 400, 403, 404, 409, 500, 502, 503 |
| POST | `/history/{type}/{id}/poster` | `poster_url`, `revision` | 200, обновлённая карточка со статусом успеха или ошибки (сохраняя введённый URL при ошибке) | 400, 403, 404, 409, 422, 500, 502, 503 |
| POST | `/history/{type}/{id}/nfo` | `revision` | 200, обновлённая карточка со статусом создания/обновления `nfo-файла` | 400, 403, 404, 409, 422, 500, 503 |
| POST | `/history/{type}/{id}/nfo/delete` | `revision` | 200, обновлённая карточка со статусом удаления `nfo-файла` (или уведомлением, что файл уже отсутствовал) | 400, 403, 404, 409, 500, 503 |

Визуальный эталон экранов и всех состояний закреплён в [карте экранов](../../design/screen-map.md) и мокапе [post-actions.html](../../design/mockups/post-actions.html).

## Data Models

### Domain Model

Агрегатом остаётся завершённое обогащение (`CompletedEnrichment` + поля записи в `kino`/`serial`/`anime`).

- **Неизменный якорь:** `EnrichmentFact.Renames[i].SourceName` и `plan_json` (`InputSnapshot`, выбранные эпизоды и дорожки) не изменяются пост-действиями.
- **Обновляемый факт:** `EnrichmentFact.Renames[i].TargetName`, `EnrichmentFact.TargetPath`, `EnrichmentFact.Summary` (`Title`, `Subtitle`, `BasePath`, `FirstTargetName`, `LastTargetName`, `HasPoster`, `HasNFO`), `EnrichmentFact.Files`, `EnrichmentFact.Scopes`, `EnrichmentFact.Revision` и (новое опциональное поле) `EnrichmentFact.MovieVersion string` (для сохранения версии фильма при повторной правке).
- **Реестр `external_files`:** единый источник истины о внешних файлах (`poster_file`, `nfo_file`, `remux_episode`, `remux_poster`, `remux_extra`, `ignore_file`) с их `FileIdentity`.
- **Область очистки `HistoryScope`:** при добавлении первого внешнего файла для `kino` или `serial` в `fact.Scopes` гарантируется наличие области `{Root: cleanSavePath}` (без включения общего `SavePath` в `PrivateDirs`); для `remux` при переносе каталога обновляются `PrivateDirs` (`<NewTitle>/Season XX`, `<NewTitle>`, и `<NewTitle>/Season XX/extras` при наличии `extra`).

### Physical Data Model

Изменения в `internal/infra/db/migrations/001_init.up.sql` (действует правило стартовой схемы до появления release-тегов `v*`):
- В таблице `anime` добавляется колонка `poster_url TEXT NOT NULL DEFAULT ''`.
- Таблицы `kino`, `serial`, `anime_remux_episodes` и `external_files` изменений колонок не требуют (`poster_url`, `custom_pattern`, `artifact_kind IN (..., 'poster_file', 'nfo_file')` уже присутствуют); временная таблица `anime_remux_episodes` не затрагивается `post-actions`.

### Cross-Service Data Management

Общей распределённой транзакции между qBittorrent, локальной ФС и SQLite нет:
- **Постер:** загрузка в память → проверка байтов → атомарная запись нового файла → удаление прежнего (если путь сменился) → коммит SQLite. При ошибке до записи старый постер и БД не тронуты; при ошибке коммита SQLite новый файл откатывается (если путь новый), старый постер не удаляется до подтверждения записи нового.
- **NFO:** генерация XML → атомарная запись → коммит SQLite (при ошибке коммита БД созданный новый файл, если его раньше не было, откатывается с диска; при ошибке ФС БД не меняется).
- **Переименование:** проверка предусловий и коллизий → переименования в qBittorrent / на диске (с остановкой на первой ошибке) → пересоздание NFO (если был) → коммит SQLite → уборка старых пустых частных каталогов `remux` (ошибка уборки пустого каталога фиксируется предупреждением без отката коммита).

## Error Handling

### Error Strategy

Все ожидаемые ошибки объявляются как sentinel-ошибки в `internal/domain/post_actions.go` и переводятся в понятные сообщения в `internal/web/post_actions.go` без раскрытия сырых ответов qBittorrent, путей хоста вне контекста ошибки или внутренних стектрейсов.

### Error Categories and Responses

| Состояние | Sentinel / Класс | HTTP | Поведение |
|---|---|---|---|
| Кросс-сайтовый `POST` | `CrossOriginProtection` | 403 | Отклонён до обработчика, без эффектов. |
| Неверные ключ или форма | `ErrPostActionInvalidRequest` | 400 | Без эффектов. |
| Запись не найдена / не завершена | `ErrHistoryNotFound` | 404 | Без эффектов. |
| Смена ревизии (`history_revision`) | `ErrHistoryRevisionConflict` | 409 | Без эффектов; предложить обновить карточку. |
| Недоступность qBittorrent | `ErrPostActionQBUnavailable` | 503 | Пост-действия заблокированы; карточка, отчёт и «Забыть» доступны. |
| Торрент отсутствует / файлы разошлись / каталог `remux` не найден | `ErrPostActionTorrentAbsent`, `ErrPostActionFilesDiverged`, `ErrPostActionRemuxMissing` | 409 | Пост-действия заблокированы с точной причиной без изменений. |
| Ошибка валидации паттерна / пустое название / конфликт путей | `ErrPostActionInvalidPattern`, `ErrPostActionInvalidInput`, `ErrPostActionTargetConflict` | 422 | Показ ошибки на форме без изменений. |
| Невалидный / заблокированный URL постера / не-изображение / >10 MiB | `ErrPostActionInvalidPosterURL`, `ErrPostActionPosterURLBlocked`, `ErrPostActionPosterInvalidImage`, `ErrPostActionPosterTooLarge` | 422 | Отказ без удаления прежнего постера и без изменения БД. |
| Сбой скачивания постера (сеть / HTTP 4xx-5xx) | `ErrPostActionPosterFetchFailed` | 502 | Отказ без удаления прежнего постера и без изменения БД. |
| NFO для фильма или != 1 серии | `ErrPostActionNFONotEligible` | 422 | Отказ без создания файла. |
| Частичный сбой переименования / неизвестный исход qBittorrent | `PostActionRenameOutcome` + `ErrPostActionPartialFailure` / `ErrPostActionQBOutcomeUnknown` | 502 / 500 | Остановка оставшихся шагов, отображение выполненных и оставшихся шагов. |
| Ошибка БД после успешных внешних изменений | `ErrPostActionHistorySaveFailed` | 500 | Не объявлять успех, показать выполненные шаги и ошибку БД. |

### Monitoring

Структурные логи `log/slog` фиксируют `content_type`, `id`, `action` (`rename`, `rename_dry_run`, `poster`, `nfo_save`, `nfo_delete`), `stage` и `error_class` (без сырого ответа qBittorrent, без `UserInfo` и без тела скачанного файла).

## Testing Strategy

### Unit Tests

- `internal/usecase/postactions`:
  - проверка доступности (`kino`/`serial`/`flat_rename` против qBittorrent: доступен, отсутствует, недоступен, текущие файлы разошлись; `remux` против ФС: доступен, нет каталога/MKV, без вызовов qBittorrent);
  - пересчёт переименований от неизменных исходных имён для всех 4 вариантов (`kino` с годом/версией, `serial`, `flat_rename` с синхронными дорожками, `remux` со сменой каталога и без смены), включая повторное переименование (2-й раз подряд по другому паттерну), цепочки `A→B, B→C` и циклы `A↔B`;
  - режим `DryRun` (отсутствие мутаций qBittorrent/ФС/БД, точный перечень операций);
  - частичные сбои: отказ на k-м шаге переименования (остановка, `ExecutedSteps`/`RemainingSteps`), отказ пересоздания NFO после успешных переименований, отказ коммита БД после внешних изменений, конфликт `HistoryRevision`;
  - постер: валидация, выбор пути (папка / `folder.<ext>` при конфликте с файлом торрента / `<stem>-poster.<ext>` для однофайлового торрента + переименование `<stem>-poster.<ext>` при правке названия), замена при смене расширения, отказ при чужом владельце, сохранение старого постера при ошибке;
  - NFO: допуск строго для `serial` и `anime` с ровно 1 эпизодом, отказ для `kino`, 0 и >1 эпизодов, автопересоздание при переименовании, ручное удаление (присутствует / уже отсутствует / ошибка ФС без ложного обновления БД).
- `internal/infra/posterfetch`: валидация схем и `UserInfo`, блокировка loopback/private/link-local/CGNAT IP (включая редирект на loopback), лимит редиректов, лимит 10 MiB, определение JPEG/PNG/WebP и отклонение HTML/SVG/битых байтов, проверка что `ssl_ignore` не используется.
- `internal/infra/postfs`: XML-генерация `<episodedetails>` (экранирование спецсимволов UTF-8), атомарная запись и `FileIdentity`, защита от `..` и symlink через `os.Root`, переименование с циклами и защитой от перезаписи существующих файлов, уборка только пустых каталогов.
- `internal/usecase/processinghistory`: тест `DeleteRemuxOnly` с созданными пост-действиями `poster_file` и `nfo_file` внутри `media_root` — все они удаляются вместе с MKV и пустыми частными каталогами.

### Integration Tests

- `internal/infra/db`: транзакционное обновление `UpdateCompletedPostActions` для `kino`, `serial`, `anime` (`poster_url`, новая `history_revision`, конфликт устаревшей ревизии, дельта `external_files`, неизменность `plan_json` и `SourceName`, а также сохранение `0` строк в `anime_remux_episodes` до и после операции) и `ListForeignExternalPaths`.
- `cmd/zamazka/post_actions_adapter_test.go`: табличный тест классификации всех ошибок (`AuthError`, `ConnectionTimeout`, `ConnectionNetwork`, `ConnectionTLS`, `DeadlineExceeded`, `Canceled`, HTTP 500 без сырого тела) для `InspectWithFiles` и `RenameFile`.

### E2E / UI Tests

- `internal/web/post_actions_test.go` (`httptest` + `goquery`):
  - карточка с активными и заблокированными пост-действиями (при недоступном qBittorrent отчёт и «Забыть» остаются доступными);
  - форма «Правка названия» → `POST /edit` (предпросмотр, ошибки валидации) → `POST /edit/apply` (`DryRun` → `Применить` → `Готово` и `Частичный сбой`);
  - встроенные `POST /poster`, `POST /nfo`, `POST /nfo/delete`, защита `CrossOriginProtection` (`403`), паритет `OverviewOnly` (`TestOverviewOnlyRouteParity` → `503` на все новые маршруты).
- `cmd/zamazka/post_actions_browser_test.go` (`chromedp` под префиксом `base_path`, изолированные локальные стенды qBittorrent + локальный HTTP-сервер постера для тестового стенда с явной тестовой опцией разрешения loopback только в тесте):
  - открыть карточку завершённого односерийного сериала → создать `nfo-файл` → перейти в «Правку названия» → изменить название и паттерн → `DryRun` → «Применить» → убедиться, что файл и `.nfo` обновились, а в отчёте JSON сохранились исходные имена; удалить `nfo-файл` с карточки.

## Optional Sections

### Security Considerations

- Защита от SSRF в `posterfetch`: проверка IP выполняется на уровне `DialContext` непосредственно перед `net.Dialer.DialContext` на каждом редиректе, исключая DNS rebinding и доступ к localhost/LAN/metadata IP. В тестах `posterfetch` и сквозном браузерном тесте разрешение loopback подключается исключительно через явный тестовый конструктор/опцию (не доступную через `config.toml` или ENV).
- `CrossOriginProtection` включён на всех мутирующих маршрутах (`POST /edit/apply`, `POST /poster`, `POST /nfo`, `POST /nfo/delete`); пути на диске никогда не принимаются из HTTP-параметров.
- Ограничение размера форм `64 KiB` и размера скачиваемого постера `10 MiB`.

### Migration Strategy

Release-тегов `v*` нет; действует правило стартовой схемы из [data-model.md](../../system/data-model.md). Колонка `poster_url TEXT NOT NULL DEFAULT ''` добавляется в таблицу `anime` в `001_init.up.sql` с синхронизацией `docs/system/data-model.md`. Для испытаний используется новый каталог `DATA_DIR` (существующая тестовая БД сохраняется нетронутой). После заморозки схемы будущие изменения оформляются инкрементальными миграциями.
