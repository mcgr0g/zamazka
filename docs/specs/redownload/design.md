# Technical Design: redownload

## Overview

**Purpose.** Спецификация `redownload` добавляет безопасное обнаружение и обработку перезагрузок — повторно скачанных раздач с новым хешем торрента — для сериалов, фильмов (с единственным основным видеофайлом) и аниме (`flat_rename` и `remux`) как из категорий ожидания, так и из целевых (обогащённых) категорий после обогащения. Система переносит актуальные исправления из истории (название, сезон/год/версию, паттерн, стратегию и упорядоченные аниме-группы), пропускает неизменившиеся готовые MKV при переупаковке, безопасно перепривязывает или очищает собственные вспомогательные файлы при смене имени корневой папки и обновляет существующую запись истории новым хешем (в том числе если старая запись была потеряшкой или сканер потеряшек ещё не успел её пометить).

**Users.** Пользователь `zamazka` получает в хронологически отсортированном списке «Загрузки» (новые сверху) маркеры перезагрузки (включая пометку категории `из <category>`) и причины сработавших предохранителей, адаптивный серверный фильтр `Все · Перезагрузки · Обычные` при наличии перезагрузок, экран выбора «Перезагрузка» с машинным diff файлов и равноправными действиями (`manual`, значение по умолчанию) либо автоматическую обработку по расписанию после 100% завершения скачивания (`auto` с настраиваемым интервалом `redownload.scan_min`).

**Impact.** Добавляется прикладной пакет `internal/usecase/redownload`, чистые доменные модули сопоставления и переиспользования в `internal/domain`, транзакционная замена хеша и кросс-типовые выборки завершённых хешей в `internal/infra/db`, поле `AddedOn` в `qbittorrent/types/downloads.go`, опциональное поле `redownload.scan_min` в `internal/infra/config` и показ на «Обзоре» («Проверка по расписанию»), поддержка целевых категорий в `analysis_adapter.go`, `downloads.Service`, `applyprocessing` и `animeprocessing` (работа на месте без повторного `SetCategory` и очистка устаревших собственных `external_files` через `historyfs.Cleaner`), цикл проверки по расписанию при `auto` в `cmd/zamazka`, адаптивный фильтр в «Загрузках» и экран 10 «Перезагрузка» в `internal/web`, а также эксплуатационный контракт для внешних утилит обновления торрентов ([external-redownload.md](../../operations/external-redownload.md)).

### Goals
- Точное сопоставление полностью скачанных новых загрузок из категорий ожидания и целевых категорий (с кросс-типовым исключением завершённых хешей `serial ∪ kino ∪ anime` и тихим пропуском несовпавших/ручных/забытых раздач в целевых категориях) по каталогу содержимого / корневой папке и исходному составу и размерам файлов из `InputSnapshot` (`plan_json`) с распознаванием трёх видов изменений (`size_changed`, `files_added`, `files_renamed`) и учётом записей `orphaned = 1`.
- Строгие предохранители в обоих режимах (`manual` и `auto`): 100% завершённость в qBittorrent, запрет переноса при живом старом торренте для всех типов контента, один основной видеофайл фильма, применимость паттерна, наличие ранее выбранных аниме-групп, блокировка `remux` при совпадении каталога загрузки с целевой категорией (`BlockRemuxTargetOverlap` + `validateDistinctTargetDir`), отсутствие скрытого автоудаления торрентов и медиафайлов.
- Работа на месте для незарегистрированных перезагрузок из целевой категории: пропуск повторного `SetCategory` и ожидания `AutoTMM` при применении (`serial`, `kino`, `flat_rename`), поддержка «Разобрать как новую» (`analysis_adapter.go`) и двухслойно защищённого удаления (`downloads.Service` с `ErrDeleteCompletedForbidden`).
- Единая хронологическая сортировка `AddedOn DESC, Name ASC, Hash ASC` в «Загрузках» и адаптивный серверный фильтр `Все · Перезагрузки · Обычные` (без JS, виден только при `RedownloadCount > 0`).
- Инкрементальная переупаковка аниме (`remux`) только для новых и изменившихся эпизодов с проверкой размеров исходных видео/дорожек/шрифтов и без зависимости от очищаемой при публикации `anime_remux_episodes`.
- Атомарная замена хеша существующей записи истории (без дублей и без «лимба») при фактическом отсутствии прежнего хеша в qBittorrent, с перепривязкой актуальных и безопасной очисткой устаревших собственных `external_files` при смене имени корневой папки.

### Non-Goals
- Одновременное переименование нескольких версий фильма в одной раздаче (при `> 1` видеофайла срабатывает предохранитель).
- Индивидуальные переключатели стратегии перезагрузки для отдельных записей истории.
- Автоматическое удаление старых торрентов в qBittorrent или готовых файлов на диске.
- Ревью стыка `post-actions` с очищаемой таблицей `anime_remux_episodes` (вынесено в `Existing Spec Updates` в `docs/steering/roadmap.md`).

## Boundary Commitments

### This Spec Owns
- Доменные контракты перезагрузки, чистую логику сопоставления / машинного diff / проверки завершённости (`internal/domain/redownload.go`, `internal/domain/redownload_match.go`) и общую оценку переиспользования эпизодов `remux` по постоянным данным истории (`internal/domain/redownload_remux.go`).
- Прикладной сервис `internal/usecase/redownload` (оценка раздела загрузок из категорий ожидания и целевых категорий, проверка принадлежности целевой перезагрузки, сборка планов из истории через `mediaparse`, ручной `Inspect`/`Apply`, цикл по расписанию `ScanAuto`/`StartBackground`/`Wait` с защитой от зацикливания).
- SQL-операции в `internal/infra/db/redownload.go` (`ListCompletedForRedownload`, `ListCompletedHashes`, `IsCompletedHash`, транзакционные `ReplaceCompletedKinoHash`, `ReplaceCompletedSerialHash`, `ReplaceCompletedFlatRenameHash` с возвратом устаревших `external_files` для безопасной очистки), обновление индексов `idx_*_orphaned_path` в `001_init.up.sql`, удаление неиспользуемых `Find*ByPath` и поддержка `ReplaceHistory` в `PublishRemuxCompletion`.
- Расширение `internal/infra/qbittorrent/types/downloads.go` и `cmd/zamazka/downloads_adapter.go` полем `AddedOn`; точечное расширение `internal/usecase/downloads` (`AddedOn`, хронология `AddedOn DESC, Name ASC, Hash ASC`, обогащённые категории, `ErrDeleteCompletedForbidden` и двухслойно защищённое удаление перезагрузок из целевой категории) и `cmd/zamazka/analysis_adapter.go` (разрешение незарегистрированной загрузки из целевой категории для «Разобрать как новую»).
- Расширение `applyprocessing` и `animeprocessing` для опционального `ReplaceHistory` (двойная детерминированная блокировка `MutationGuard`, разрешение владения целевыми путями `OldHash`, проверка размеров исходных файлов при `remux` reuse, очистка устаревших собственных `external_files` через `historyfs.Cleaner`) и работы на месте при совпадении текущей и целевой категории (пропуск `SetCategory` и `waitForTorrentMove` при `!IsCompletedHash`; блокировка перекрытия `remux` через `validateDistinctTargetDir`).
- Необязательный параметр `redownload.scan_min` (по умолчанию `5` минут) в `internal/infra/config` и отображение интервала на экране «Обзор» (`environment`, `welcome_info.go`, `welcome.go`, `welcome.html`: «Проверка по расписанию: каждые N мин»).
- Хронология (новые сверху), маркеры перезагрузки (включая `из <category>`) и адаптивный серверный фильтр `Все · Перезагрузки · Обычные` в «Загрузках», вложенный экран 10 «Перезагрузка» (`GET /redownload`), обработчик `POST /redownload/apply` (включая `DryRun → Применить`) и подключение в `cmd/zamazka`.
- Эксплуатационный контракт к внешним утилитам обновления торрентов ([external-redownload.md](../../operations/external-redownload.md)).

### Out of Boundary
- Базовое получение списков необработанных загрузок категорий ожидания и удаление обычных необработанных загрузок (`download-list`), а также удаление посторонних ручных раздач в целевых категориях.
- Первичный анализ, три состояния результата и ручное редактирование параметров (`movie-analysis`, `series-analysis`, `anime-analysis`).
- Внутренняя механика `flat_rename`, `mkvmerge`, вложений шрифтов и тегирования (`anime-processing`).
- Списки завершённых обогащений, выгрузка отчёта, удаление и «Забыть» (`processing-history`).
- Правка названия/паттерна, скачивание постера и управление `nfo-файлом` после обогащения (`post-actions`).
- Обнаружение потеряшек и очистка остатков (`orphan-handling`), внешний поиск (`external-lookup`).

### Allowed Dependencies
- Строго по `docs/steering/structure.md` (контроль `depguard`):
  - `internal/domain` → только stdlib;
  - `internal/usecase/redownload` → `internal/domain`, `internal/mediaparse` (потребительские интерфейсы `TorrentReader`, `HistoryStore`, `PlanApplier`, `MKVChecker`, `MutationGuard`);
  - `internal/usecase/downloads` → `internal/domain` (опциональные потребительские интерфейсы `TargetRedownloadChecker` и `HistoryStore.IsCompletedHash`);
  - `internal/usecase/applyprocessing` и `internal/usecase/animeprocessing` → без новых кросс-импортов (опциональные `ScopeCleaner` и `IsCompletedHash` через потребительские интерфейсы);
  - `internal/infra/db`, `internal/infra/config`, `internal/infra/historyfs` → `internal/domain`;
  - `internal/web` → `internal/usecase/redownload` (локальный потребительский интерфейс `RedownloadService`), `internal/usecase/downloads`, `internal/domain`;
  - `cmd/zamazka` → связывает адаптеры qBittorrent, `analysis_adapter`, `downloads_adapter`, `applyprocessing`, `db`, `historyfs.Cleaner`, `remuxer.MKVChecker`, `MutationGuard` и запускает цикл проверки по расписанию.
- Новых внешних библиотек не требуется.

### Revalidation Triggers
- Изменение структуры `InputSnapshot` / `EnrichmentFact` / `plan_json` (`domain`, `applyprocessing`, `animeprocessing`, `post-actions`): перепроверить `redownload_match.go`, `redownload_remux.go` и `db/redownload.go`.
- Изменение предиката завершённости в `internal/infra/db/processing_history.go`: перепроверить `ListCompletedForRedownload`, `ListCompletedHashes`, `IsCompletedHash` и `ReplaceCompleted*Hash`.
- Изменение контрактов `applyprocessing.Service` / `animeprocessing.Service` / `remuxer.MKVChecker`: перепроверить `cmd/zamazka/redownload_adapter.go`.
- Изменение `downloads.Service`, `qbtypes.Download.AddedOn` или `cmd/zamazka/analysis_adapter.go`: перепроверить слияние списка «Загрузки», сортировку `AddedOn DESC`, защищённое удаление и разбор незарегистрированной загрузки из целевой категории.
- Изменение `scenarioRoutes()` или правил `OverviewOnly`: перепроверить `TestOverviewOnlyRouteParity` для `/redownload` и `/redownload/apply`.

## Architecture

### Existing Architecture Analysis
В проекте реализованы единая граница `InputSnapshot → ProcessingPlan → Apply` ([ADR-001](../../system/decisions/ADR-001-analysis-processing-boundary.md)), неизменяемый `plan_json` (не перезаписывается `post-actions`), опубликованные факты `EnrichmentFact` с `SourcePath`/`TargetPath`/`Renames` ([ADR-005](../../system/decisions/ADR-005-completed-enrichment-facts.md)), реестр `external_files` с `FileIdentity`, общая блокировка мутаций по хешу `torrentMutationGuard` и единый реестр маршрутов `scenarioRoutes()`.

Поскольку `anime_remux_episodes` очищается при `PublishRemuxCompletion`, `redownload` опирается исключительно на постоянные таблицы (`kino`, `serial`, `anime`, `external_files`). Старые неиспользуемые методы `Find*ByPath` (с `WHERE orphaned = 0`) удаляются, а индексы `idx_*_orphaned_path` приводятся к актуальной выборке завершённых записей.

### Architecture Pattern & Boundary Map

```mermaid
flowchart LR
    Web["Web UI (Загрузки, Экран 10, Обзор)"] --> DL["usecase/downloads"]
    Web --> RD["usecase/redownload"]
    DL --> RD
    DL --> Repo["db.Repository"]
    Ticker["Цикл по расписанию auto (cmd)"] --> RD
    RD --> Guard["MutationGuard"]
    RD --> Repo
    RD --> QB["qbRedownloadAdapter"]
    RD --> MP["mediaparse"]
    RD --> MKV["remuxer.MKVChecker"]
    RD --> Applier["applyRedownloadAdapter"]
    Web --> Analysis["analysis_adapter (cmd)"]
    Analysis --> Repo
    Applier --> Apply["usecase/applyprocessing"]
    Apply --> Anime["usecase/animeprocessing"]
    Apply --> Cleaner["historyfs.Cleaner"]
    Anime --> Cleaner
    Apply --> Repo
    Anime --> Repo
```

**Architecture Integration.**
- **Selected pattern:** изолированный прикладной сервис `internal/usecase/redownload` с минимальными потребительскими интерфейсами, переиспользующий штатные `applyprocessing` и `animeprocessing` через опциональное поле `ReplaceHistory`.
- **Domain boundaries:** чистые функции сопоставления (`redownload_match.go`) и оценки переиспользования `remux` (`redownload_remux.go`) находятся в `internal/domain` и разделяются между `redownload` и `animeprocessing` без дублирования формул.
- **Existing patterns preserved:** `CrossOriginProtection` на мутирующих `POST`, `OverviewOnly` (`503`) через `scenarioRoutes()`, `DryRun` без побочных эффектов, безопасная работа с `os.Root`, graceful shutdown с `Wait()` до закрытия SQLite.
- **Steering compliance:** полное соответствие `structure.md`, `tech.md`, `development.md` (включая передачу структур `> 80` байт по указателю `*T` под `gocritic`), `ADR-002` и `screen-map.md`.

### Technology Stack

| Layer | Choice / Version | Role in Feature | Notes |
|---|---|---|---|
| Web | Go 1.25.7, `net/http`, `html/template`, Bulma 1.0.4 | Маркер в «Загрузках», экран 10 «Перезагрузка», показ `scan_min` на «Обзоре» | [ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md), [redownload.html](../../design/mockups/redownload.html) |
| Application | Go 1.25.7 (`sync`, `time`, `context`) | Оценка, планирование, ручное применение, фоновый цикл `auto` | `internal/usecase/redownload` |
| Parsing & Check | `internal/mediaparse`, `internal/infra/remuxer` | Применение сохранённого паттерна, проверка MKV | Без новых парсеров |
| Storage | `database/sql`, `modernc.org/sqlite` 1.46.1 | Выборка завершённых кандидатов, атомарная замена хеша и `external_files` | `001_init.up.sql` |
| Config | `github.com/spf13/viper` 1.21.0, TOML | Необязательный `redownload.scan_min` (дефолт `5`) | Без ломки существующих конфигов |

## File Structure Plan

### Directory Structure
```
internal/
├── domain/
│   ├── redownload.go                # Типы перезагрузки, ReplaceHistory, sentinel-ошибки, IsDownloadCompleteForRedownload
│   ├── redownload_match.go          # Нормализация путей, классификация 3 видов изменений, машинный diff и оценка сходства
│   ├── redownload_match_test.go     # Unit-тесты сопоставления, неоднозначности и смены корневой папки
│   ├── redownload_remux.go          # Чистая оценка переиспользования эпизодов remux (композиция + размеры исходных файлов)
│   └── redownload_remux_test.go     # Unit-тесты переиспользования (совпадение, смена размера, смена порядка дорожек/шрифтов)
├── usecase/
│   └── redownload/
│       ├── interface.go             # Потребительские интерфейсы и Options
│       ├── service.go               # EvaluateSection, IsTargetRedownload, Inspect, Apply, ScanAuto, StartBackground, Wait
│       ├── planner.go               # Сборка MovieRenamePlan / SeriesRenamePlan / AnimeEnrichmentPlan и проверки предохранителей
│       ├── service_test.go          # Unit-тесты оценки, предохранителей, целевых категорий, анти-зацикливания и расписания под -race
│       └── planner_test.go          # Unit-тесты планировщика для сериалов, фильмов и аниме (flat_rename и remux)
├── infra/
│   └── db/
│       ├── redownload.go            # ListCompletedForRedownload, ListCompletedHashes, IsCompletedHash, ReplaceCompleted{Kino,Serial,FlatRename}Hash
│       └── redownload_test.go       # Интеграционные тесты SQLite (выборка orphaned=0/1, UNION хешей, замена хеша, external_files, PublishRemuxCompletion)
└── web/
    ├── redownload.go                # GET /redownload, POST /redownload/apply, интеграция DryRun -> /redownload/apply
    ├── redownload_test.go           # HTTP и DOM-тесты (goquery) всех состояний экрана 10, маркеров и ошибок
    └── templates/
        └── redownload.html          # Вложенный экран 10 «Перезагрузка» (без нижнего меню)
cmd/zamazka/
├── redownload_adapter.go            # qbRedownloadAdapter + applyRedownloadAdapter
├── redownload_adapter_test.go       # Табличные тесты классификатора ошибок и маппинга адаптеров
└── redownload_browser_test.go       # In-process интеграционные тесты (сериал, anime remux reuse, auto) + браузерный smoke (ZAMAZKA_BROWSER_TEST=1)
```

### Modified Files
- `internal/infra/qbittorrent/types/downloads.go` — добавить поле `AddedOn int64` (`json:"added_on"`) в `Download`.
- `cmd/zamazka/downloads_adapter.go`, `downloads_adapter_test.go` — пробросить `AddedOn` в `downloads.Torrent`.
- `internal/usecase/downloads/service.go`, `errors.go`, `service_test.go` — добавить `AddedOn` в `Torrent`/`Item`, `Category` в `Item`, обогащённые категории в `Categories`, `IsCompletedHash(ctx, hash)` в `HistoryStore`, опциональный `SetTargetRedownloadChecker(...)`, sentinel `ErrDeleteCompletedForbidden`, детерминированную сортировку `AddedOn DESC, Name ASC, Hash ASC` в `List` и двухслойно защищённые `GetDeleteCandidate`/`Delete` для незарегистрированных перезагрузок из целевой категории (строгий запрет удаления хеша из завершённой истории всех трёх типов и отказ для посторонней ручной раздачи).
- `cmd/zamazka/analysis_adapter.go`, `analysis_adapter_test.go` — расширить `qbAnalysisClient` полями `targetCategory` и `CompletedHashChecker` (`IsCompletedHash`): сначала искать в `pendingCategory`, затем в `targetCategory` только при `!IsCompletedHash(ctx, hash)` (разрешает «Разобрать как новую» для незарегистрированной перезагрузки без показа завершённых записей).
- `internal/infra/config/config.toml`, `config.go`, `load_error.go`, `config_test.go`, `validation_test.go` — добавить необязательный `redownload.scan_min` (`ScanMin int`, дефолт `5` при отсутствии ключа, проверка `>= 1` при явном задании).
- `internal/usecase/environment/info.go`, `cmd/zamazka/welcome_info.go`, `welcome_info_test.go`, `internal/web/welcome.go`, `welcome_test.go`, `internal/web/templates/welcome.html` — передать и показать `RedownloadScanMin` на «Обзоре» при `strategy = "auto"` («Проверка по расписанию: каждые N мин»).
- `internal/domain/dto_movie_analysis.go`, `dto_series_analysis.go`, `dto_anime_analysis.go`, `dto_apply_processing.go`, `dto_anime_processing.go`, `processing_history.go` — добавить опциональное поле `ReplaceHistory *HistoryReplaceTarget` (`json:"replace_history,omitempty"`).
- `internal/infra/db/migrations/001_init.up.sql`, `internal/infra/db/repository.go`, `internal/infra/db/processing_history.go` — удалить неиспользуемые `FindSerialByPath`, `FindKinoByPath`, `FindAnimeByPath`; обновить индексы `idx_*_orphaned_path` на завершённые записи (без фильтра `orphaned = 0`); поддержать `ReplaceHistory` в `remuxFinalizationStage` и `PublishRemuxCompletion`.
- `internal/usecase/applyprocessing/interface.go`, `service.go`, `sync_apply.go`, `service_test.go` — разрешить `dl.Category == spec.targetCategory` при `!IsCompletedHash(ctx, spec.hash)` (пропуская `SetCategory` и `waitForTorrentMove` при работе на месте); поддержать `ReplaceHistory` (двойная детерминированная блокировка `MutationGuard`, `ReplaceCompletedKinoHash`/`ReplaceCompletedSerialHash`) и опциональный `SetScopeCleaner` (`historyfs.Cleaner`) для очистки устаревших собственных `external_files` при смене имени корневой папки.
- `internal/usecase/animeprocessing/interface.go`, `service.go`, `flat_rename.go`, `remux.go`, `service_test.go` — в `flat_rename.go` пропускать `SetCategory` и `waitForTorrentMove` при `dl.Category == s.opts.EnrichedCategory && !IsCompletedHash(ctx, hash)`; поддержать `ReplaceHistory` (`lockMutationPair`, проброс `ReplaceHistory` в `RemuxCompletion`, `ReplaceCompletedFlatRenameHash`, очистка устаревших собственных `external_files` через существующий `s.cleaner`, разрешение владения целевыми путями `OldHash`, проверка переиспользования эпизодов через `domain.EvaluateRemuxRedownloadReuse`); сохранить `validateDistinctTargetDir` для блокировки перекрытия каталога при `remux`.
- `internal/infra/historyfs/cleanup.go` — переиспользуется без изменений (через `Cleaner.Cleanup` со строгим `FileIdentity` и `os.Root`).
- `internal/web/handler.go`, `downloads.go`, `downloads_test.go`, `templates/downloads.html`, `apply_processing.go`, `anime_processing.go`, `overview_only_test.go` — добавить `RedownloadService` в `Dependencies`, зарегистрировать `GET /redownload` и `POST /redownload/apply` в `scenarioRoutes()`, в `handleDownloadsList` объединять раздачи ожидания и целевые перезагрузки с сортировкой `AddedOn DESC, Name ASC, Hash ASC`, отображать подзаголовок `{{.ContentTypeLabel}} · новые сверху`, адаптивный серверный фильтр `Все · Перезагрузки · Обычные` (`?type=<t>&filter=all|redownload|regular`, только при `RedownloadCount > 0`), метку категории `из <category>`, маркеры перезагрузки/блокировки и кнопку `Удалить…`, обрабатывать `ErrDeleteCompletedForbidden` (`409`), пробросить `ApplyActionURL` и скрытые поля `replace_history` для `DryRun`.
- `cmd/zamazka/main.go`, `startup_lifecycle_test.go` — пробросить `targetCategory` и `repo` (`IsCompletedHash`) в `analysis_adapter`, настроить `downloads.NewService` (обогащённые категории и `SetTargetRedownloadChecker`), подключить `historyfs.New()` к `applyprocessing` (`SetScopeCleaner`), собрать `redownload.Service`, запустить `StartBackground(ctx)` при `strategy == auto`, зарегистрировать `defer waitRedownloadScanner(...)` до `store.Close()`.
- Синхронизация документации в рамках соответствующих задач: `docs/operations/external-redownload.md`, `docs/specs/configuration/requirements.md`, `docs/specs/welcome/requirements.md`, `docs/specs/download-list/requirements.md`, `docs/operations/configuration.md`, `docs/system/data-model.md`, `docs/system/context.md`, `docs/steering/tech.md`, `docs/steering/structure.md`, `docs/specs/redownload/brief.md`.

## System Flows

### Поток 1: Обнаружение и оценка перезагрузки

```mermaid
sequenceDiagram
    participant Trigger as "Расписание auto или Загрузки или Экран 10"
    participant RD as "redownload.Service"
    participant QB as "qbRedownloadAdapter"
    participant DB as "db.Repository"
    participant Match as "domain.EvaluateRedownloadMatch"

    Trigger->>RD: "EvaluateSection / EvaluateDownload / ScanAuto"
    RD->>QB: "GetAllDownloads(ctx)"
    alt "Ошибка qBittorrent или AuthError"
        QB-->>RD: "ErrRedownloadQB*"
        RD-->>Trigger: "Прервать без мутаций"
    else "Полный список получен"
        QB-->>RD: "Все активные загрузки (pending и target категории)"
        RD->>DB: "ListCompletedHashes(ctx)"
        RD->>RD: "Исключить хеши из serial ∪ kino ∪ anime и проверить IsDownloadCompleteForRedownload"
        alt "Не завершена (<100% или checking)"
            RD-->>Trigger: "pending: StatusNotReady / target: тихо пропустить"
        else "Полностью скачана"
            RD->>QB: "GetFiles(ctx, newHash)"
            RD->>DB: "ListCompletedForRedownload(ctx, contentType)"
            RD->>Match: "Сопоставить каталог/корневую папку и InputSnapshot"
            Match-->>RD: "Кандидат, тип изменения и машинный diff"
            alt "target-категория и нет совпадения (ручная или забытая)"
                RD-->>Trigger: "Тихо пропустить без ошибок и без показа"
            else "Совпадение найдено"
                RD->>RD: "Проверить наличие oldHash среди активных загрузок и перекрытие remux"
                alt "Прежний торрент жив в qBittorrent"
                    RD-->>Trigger: "StatusBlocked (BlockLiveOldTorrent)"
                else "anime remux и каталог перекрывает целевую категорию"
                    RD-->>Trigger: "StatusBlocked (BlockRemuxTargetOverlap)"
                else "Прежний торрент отсутствует"
                    RD->>RD: "Собрать план и проверить предохранители"
                    RD-->>Trigger: "StatusReady или StatusBlocked с причиной"
                end
            end
        end
    end
```

**Flow Decisions:**
- Ошибка получения полного списка загрузок или файлов из qBittorrent немедленно прерывает проверку без мутаций истории, ФС и qBittorrent (Req `1.5`).
- Проверяются обе категории (`pendingCategory` и `targetCategory`), но все хеши, уже присутствующие в завершённой истории любого из трёх типов контента (`ListCompletedHashes`), исключаются до сопоставления; несовпавшие, ручные и забытые раздачи в целевой категории тихо пропускаются (Req `5.1`, `5.2`).
- Проверка живого старого торрента выполняется **всегда** по полному множеству активных хешей из `GetAllDownloads` — в обоих режимах (`manual` и `auto`) для всех типов контента (Req `1.6`).
- Для аниме `remux` при совпадении каталога загрузки с целевой категорией возвращается `BlockRemuxTargetOverlap` (Req `5.5`).
- При отсутствии старого хеша в qBittorrent обновление существующей записи допускается независимо от текущего значения `orphaned` (Req `4.4`).

### Поток 2: Применение перезагрузки (синхронное, работа на месте и двухфазный `remux`)

```mermaid
flowchart TD
    Start["Apply (manual или auto)"] --> Reverify["Повторно проверить 100% готовность, сходство, отсутствие oldHash, перекрытие remux и отпечаток InputSnapshot"]
    Reverify -->|Отказ предохранителя| Abort["Вернуть причину без мутаций (оставить для анализа)"]
    Reverify -->|OK| Mode{"Тип и стратегия"}
    Mode -->|DryRun| Dry["Запустить DryRun через applyprocessing (ApplyActionURL = /redownload/apply)"]
    Mode -->|"kino / serial / flat_rename"| SyncLock["Двойной MutationGuard (min/max hash)"]
    SyncLock --> InPlace{"Текущая категория == targetCategory?"}
    InPlace -->|Нет| SyncExecMove["Переименовать, SetCategory, ожидание AutoTMM, (flat_rename: .ignore)"]
    InPlace -->|Да| SyncExecPlace["Переименовать на месте (пропустить SetCategory и waitForTorrentMove), (flat_rename: .ignore)"]
    SyncExecMove -->|Успех| SyncDB["ReplaceCompleted*Hash: новый хеш, orphaned=0, перепривязка external_files"]
    SyncExecPlace -->|Успех| SyncDB
    SyncDB --> CleanStale["historyfs.Cleaner: удалить устаревшие собственные external_files и пустые частные каталоги"]
    SyncExecMove -->|Сбой| SyncErr["PartialError без перезаписи истории"]
    SyncExecPlace -->|Сбой| SyncErr
    Mode -->|"anime remux"| RemuxLock["Двойной MutationGuard (min/max hash)"]
    RemuxLock --> Reuse["validateDistinctTargetDir + EvaluateRemuxRedownloadReuse + CheckMKV (размеры исходных файлов)"]
    Reuse --> Stage["Фоновый mkvmerge для новых/изменившихся эпизодов -> временная строка newHash"]
    Stage --> Finalize["StageRemuxCompletion (с ReplaceHistory) -> тег zamazano"]
    Finalize --> Pub["PublishRemuxCompletion: перенос в id, newHash, orphaned=0, external_files, удаление временной строки"]
```

## Requirements Traceability

| Requirement | Summary | Components | Interfaces | Flows |
|---|---|---|---|---|
| 1.1 | Запрет авто/ручного применения до 100% завершения и вне checking | `domain.redownload`, `redownload.Service`, `web.redownload` | `IsDownloadCompleteForRedownload`, `EvaluateDownload`, `Apply` | Поток 1, 2 |
| 1.2 | Поиск завершённого кандидата по каталогу/корневой папке и снимку файлов (включая `orphaned = 1`) | `db.redownload`, `domain.redownload_match`, `redownload.Service` | `ListCompletedForRedownload`, `EvaluateRedownloadMatch` | Поток 1 |
| 1.3 | Распознавание 3 видов изменений (размер, новые файлы, переименование) | `domain.redownload_match` | `RedownloadChangeKind`, `RedownloadFileDiff` | Поток 1 |
| 1.4 | Недостаточность одного общего каталога категории или имени папки | `domain.redownload_match` | `EvaluateRedownloadMatch` | Поток 1 |
| 1.5 | Прерывание при ошибке qBittorrent без мутаций и показ причины | `qbRedownloadAdapter`, `redownload.Service`, `web.redownload` | `ErrRedownloadQB*`, `Inspect` | Поток 1 |
| 1.6 | Запрет переноса при живой старой загрузке в `auto` и `manual` с советом и без автоудаления | `redownload.Service`, `web.redownload`, `redownload.html` | `BlockLiveOldTorrent` | Поток 1, 2 |
| 2.1 | Отказ при недостаточном сходстве с показом причины | `domain.redownload_match`, `redownload.Service`, `web.redownload` | `StatusNotMatched` / `BlockInsufficientSimilarity` | Поток 1 |
| 2.2 | Предохранители: >1 видеофильма, отказ паттерна, отсутствие аниме-группы | `redownload.planner` | `BlockMovieMultipleVideos`, `BlockPatternMismatch`, `BlockMissingAnimeGroup` | Поток 1 |
| 2.3 | Нулевые побочные эффекты при срабатывании любого предохранителя | `redownload.Service`, `redownload.planner` | Проверки до вызова `PlanApplier` | Поток 1, 2 |
| 2.4 | Оставление загрузки доступной для обычного анализа | `web.downloads`, `web.redownload`, `redownload.html` | Ссылка `/analysis?type=...&hash=...` | Поток 1 |
| 3.1 | Глобальная `strategy` (`manual`/`auto`) + необязательный `scan_min` и показ на «Обзоре» («Проверка по расписанию») | `infra/config`, `environment`, `welcome_info.go`, `web.welcome` | `RedownloadConfig.ScanMin`, `Info.RedownloadScanMin` | — |
| 3.2 | Автоприменение по расписанию при `auto` (категории ожидания и целевые категории) | `redownload.Service`, `cmd/zamazka/main.go` | `ScanAuto`, `StartBackground`, `Wait` | Поток 1, 2 |
| 3.3 | Маркер в «Загрузках», diff и 3 равноправных выбора при `manual` (без живой старой загрузки) | `web.downloads`, `web.redownload`, `redownload.html` | `EvaluateSection`, `GET /redownload` | Поток 1 |
| 3.4 | Применение прежних исправлений с предпросмотром и поддержкой `DryRun` | `redownload.Service`, `web.redownload`, `applyprocessing` | `POST /redownload/apply`, `ApplyActionURL` | Поток 2 |
| 3.5 | Отказ или разбор как новой без побочных эффектов | `web.redownload`, `redownload.html` | Переход на `/analysis` или `/downloads` | — |
| 4.1 | Перенос актуальных исправлений (включая `post-actions` и упорядоченные аниме-группы) | `redownload.planner`, `db.redownload` | `Build*PlanFromHistory` | Поток 2 |
| 4.2 | Планы переименования для сериала, фильма с 1 видеофайлом и `flat_rename` (включая работу на месте в целевой категории) | `redownload.planner`, `applyprocessing`, `animeprocessing` | `ApplyMovie`, `ApplySeries`, `ApplyAnime` | Поток 2 |
| 4.3 | Инкрементальная переупаковка `remux` с проверкой размеров исходных файлов и целостности MKV | `domain.redownload_remux`, `redownload.planner`, `animeprocessing` | `EvaluateRemuxRedownloadReuse`, `CheckMKV` | Поток 2 |
| 4.4 | Обновление существующей записи истории (новый хеш, `orphaned = 0`), перепривязка актуальных и очистка устаревших собственных `external_files` | `db.redownload`, `db.processing_history`, `applyprocessing`, `animeprocessing`, `historyfs.Cleaner` | `ReplaceCompleted*Hash`, `PublishRemuxCompletion`, `Cleanup` | Поток 2 |
| 4.5 | Отсутствие ложного успеха при сбое или `DryRun`, сообщение об ошибке и доступность повтора | `applyprocessing`, `animeprocessing`, `redownload.Service`, `web.redownload` | `*domain.ApplyPartialError`, `DryRun` | Поток 2 |
| 5.1 | Проверка категорий ожидания и целевых категорий, кросс-типовое исключение завершённых хешей, тихий пропуск несовпавших/ручных/забытых | `db.redownload`, `redownload.Service` | `ListCompletedHashes`, `EvaluateSection` | Поток 1 |
| 5.2 | Отображение целевых перезагрузок с меткой категории в «Загрузках» и автоприменение по расписанию при `auto` | `redownload.Service`, `web.downloads`, `templates/downloads.html` | `TargetRedownloadItem`, `ScanAuto` | Поток 1, 2 |
| 5.3 | Разбор как новой (`analysis_adapter`) и двухслойно защищённое удаление перезагрузок из целевой категории | `cmd/zamazka/analysis_adapter.go`, `downloads.Service`, `db.redownload`, `web.downloads` | `IsCompletedHash`, `IsTargetRedownload`, `ErrDeleteCompletedForbidden` | — |
| 5.4 | Пропуск `SetCategory` и ожидания `AutoTMM` при применении на месте в целевой категории (`serial`, `kino`, `flat_rename`) | `applyprocessing`, `animeprocessing` | `executeSyncMutations`, `applyFlatRenameChanges` | Поток 2 |
| 5.5 | Блокировка `remux` при совпадении каталога загрузки с целевой категорией | `redownload.planner`, `animeprocessing` | `BlockRemuxTargetOverlap`, `validateDistinctTargetDir` | Поток 1, 2 |
| 5.6 | Хронологический порядок `AddedOn DESC` и адаптивный фильтр `Все · Перезагрузки · Обычные` при наличии перезагрузок | `qbittorrent/types`, `downloads_adapter.go`, `downloads.Service`, `web.downloads`, `templates/downloads.html` | `AddedOn`, `RedownloadCount`, `?filter=all\|redownload\|regular` | — |

## Components and Interfaces

| Component | Domain/Layer | Intent | Req Coverage | Key Dependencies (P0/P1) | Contracts |
|---|---|---|---|---|---|
| `domain.redownload*` | Domain | Типы, предикат готовности, сопоставление, diff, оценка `remux` reuse | 1.1–1.4, 1.6, 2.1, 4.3, 4.4, 5.5 | stdlib (P0) | Data, Pure Functions |
| `redownload.Service` + `planner` | Application | Оценка раздела (`pending` + `target`), сборка планов, предохранители, ручной `Apply`, цикл по расписанию `auto` | 1.1–1.6, 2.1–2.4, 3.2–3.5, 4.1–4.5, 5.1, 5.2, 5.5 | `TorrentReader` (P0), `HistoryStore` (P0), `PlanApplier` (P0), `MKVChecker` (P0), `MutationGuard` (P0) | Service, Batch |
| `downloads.Service` (ext.) | Application | Сортировка `AddedOn DESC, Name ASC, Hash ASC`, двухслойно защищённое удаление перезагрузок из целевой категории | 5.3, 5.6 | `HistoryStore.IsCompletedHash` (P0), `TargetRedownloadChecker` (P0) | Service |
| `applyprocessing` / `animeprocessing` (ext.) | Application | Выполнение планов с `ReplaceHistory`, двойной блокировкой, работой на месте в целевой категории и очисткой устаревших `external_files` | 4.2–4.5, 5.4, 5.5 | `HistoryStore` (P0), `MutationGuard` (P0), `historyfs.Cleaner` (P1) | Service |
| `db.redownload` + `processing_history` (ext.) | Infrastructure | Выборка кандидатов, кросс-типовой `ListCompletedHashes`/`IsCompletedHash`, атомарная замена хеша и расчёт устаревших `external_files` | 1.2, 4.1, 4.4, 4.5, 5.1, 5.3 | SQLite (P0) | Repository |
| `historyfs.Cleaner` | Infrastructure | Безопасная очистка устаревших собственных `external_files` и пустых частных каталогов через `os.Root` со строгим `FileIdentity` | 4.4 | stdlib `os.Root` (P0) | FS Cleanup |
| `qbittorrent/types` + `downloads_adapter.go` (ext.) | Infra / Composition | Декодирование и проброс `AddedOn` (`added_on`) | 5.6 | HTTP qBittorrent (P0) | Adapter |
| `infra/config` (ext.) + `environment` | Infra / App | Необязательный `redownload.scan_min` (дефолт `5`) и снимок для «Обзора» | 3.1 | Viper (P0) | Config |
| `cmd/zamazka/analysis_adapter.go` (ext.) | Composition (`cmd`) | Допуск незарегистрированной загрузки из целевой категории к «Разобрать как новую» | 5.3 | `qbtypes.Client` (P0), `IsCompletedHash` (P0) | Adapter |
| `cmd/zamazka/redownload_adapter.go` | Composition (`cmd`) | Адаптеры qBittorrent и `applyprocessing` + сборка и жизненный цикл в `main.go` | 1.1–1.6, 3.2, 4.2–4.5, 5.1, 5.2 | `qbtypes.Client` (P0), `applyprocessing.Service` (P0) | Adapter, Runtime |
| `web.redownload` + `downloads` + `welcome` (ext.) | Web | Хронология, фильтр `Все · Перезагрузки · Обычные`, маркеры `из <category>`, экран 10, `POST /redownload/apply`, `scan_min` на «Обзоре» | 1.1, 1.5, 1.6, 2.1–2.4, 3.1, 3.3–3.5, 4.5, 5.2, 5.3, 5.6 | `RedownloadService` (P0), `downloads.Service` (P0), `CrossOriginProtection` (P0) | HTTP API |

### Domain Layer

#### `internal/domain/redownload.go`
- `HistoryReplaceTarget`: `{Key HistoryKey, OldHash string, ExpectedRevision HistoryRevision}` (опциональное поле `ReplaceHistory *HistoryReplaceTarget` в планах и запросах `json:"replace_history,omitempty"`).
- `RedownloadChangeKind`: `size_changed`, `files_added`, `files_renamed`, `identical_files`.
- `RedownloadMatchStatus`: `none`, `not_ready`, `ready`, `blocked`.
- `RedownloadBlockReason`: `not_complete`, `live_old_torrent`, `insufficient_similarity`, `ambiguous_match`, `movie_multiple_videos`, `pattern_mismatch`, `missing_anime_group`, `remux_target_overlap`, `preset_invalid`.
- `RedownloadFileDiff`: `{OldFileCount, NewFileCount, AddedCount, RemovedCount, SizeChangedCount, RenamedCount, UnchangedCount int, ChangeKinds []RedownloadChangeKind}`.
- `TargetRedownloadItem`: `{Hash, Name, Category, SavePath string, Size int64, NumFiles int, AddedOn int64, State string, Progress float64, Badge RedownloadBadge}`.
- `RedownloadSectionResult`: `{Badges map[string]RedownloadBadge, TargetItems []TargetRedownloadItem}`.
- `IsDownloadCompleteForRedownload(progress float64, state string) bool` — проверяет `progress >= 1.0` и принадлежность `strings.ToLower(strings.TrimSpace(state))` к `uploading`, `stalledup`, `queuedup`, `forcedup`, `pausedup`, `stoppedup`.
- Sentinel-ошибки: `ErrRedownloadNotFound`, `ErrRedownloadNotReady`, `ErrRedownloadBlocked`, `ErrRedownloadNoMatch`, `ErrRedownloadSnapshotMismatch`, `ErrRedownloadRevisionConflict`, `ErrRedownloadQBUnavailable`, `ErrRedownloadQBAuthFailed`, `ErrRedownloadQBRejected`, `ErrRedownloadQBTimeout`.

#### `internal/domain/redownload_match.go`
- `EvaluateRedownloadMatch(dl *RedownloadTorrentInput, files []InputSnapshotFile, candidates []RedownloadHistoryCandidate) RedownloadMatchResult`.
- Нормализует относительные пути через `NormalizeSnapshotPath`, вычисляет общую корневую папку (`rootFolder`) и внутренние пути (`innerPath`, без общей корневой папки).
- Правила сопоставления для каждого завершённого кандидата того же типа контента (исключая `newHash == cand.TorrentHash`):
  1. Проверка привязки каталога: `exactPathMatch` (`SourcePath` / `SavePath` + одинаковый `rootFolder` или совпадающий `ContentPath`), либо `differentCatalog` (общий `SavePath` категории или смена каталога после переноса категории).
  2. Вычисление `diff` по внутренним путям и размерам (старый `InputSnapshot` из `plan_json` vs новые `files`).
  3. Подтверждение сходства:
     - `size_changed`: все прежние внутренние пути присутствуют и совпадают по именам, `SizeChangedCount > 0` (при `AddedCount == 0 && RemovedCount == 0`);
     - `files_added`: доля совпавших прежних внутренних путей `>= 0.5` (и для `>= 2` файлов минимум `2` совпавших пути либо `1/1` для однофайлового случая), `AddedCount > 0` и `RemovedCount == 0`;
     - `files_renamed`: `len(old) == len(new) > 0`, мультимножество размеров `size > 0` совпадает на `100%`, имена изменились;
     - `identical_files`: `len(old) == len(new) > 0`, все внутренние пути и размеры совпадают.
  4. Если `differentCatalog` и совпало только имя `rootFolder` без выполнения одного из правил сходства выше — отклоняется с `BlockInsufficientSimilarity`.
  5. Если подтверждённых кандидатов `> 1` — возвращается `BlockAmbiguousMatch` с перечнем названий кандидатов.

#### `internal/domain/redownload_remux.go`
- `EvaluateRemuxRedownloadReuse(in *RemuxRedownloadReuseInput) map[int]RemuxEpisodeReuseDecision`.
- Сравнивает эпизод нового `AnimeEnrichmentPlan` с прежним эпизодом из `oldPlan` (`plan_json`) и фактическими артефактами `external_files`:
  - ищет готовый артефакт `ArtifactRemuxEpisode` по расчётному целевому пути `newTargetPath` в актуальной целевой категории (`BuildAnimeRemuxEpisodeTargetPath`) и определяет соответствующий исходный эпизод в неизменяемом `oldPlan` по `ExternalArtifact.SourcePath` (что позволяет переиспользовать MKV после переименования названия, сезона или номера серии в `post-actions`); при отсутствии `SourcePath` консервативно сверяет `EpisodeNumber` и равенство `oldTargetPath == newTargetPath`;
  - нормализует пути видео, упорядоченных дорожек (с сохранением порядка, типа, языка ISO 639-2 и группы) и отсортированных шрифтов к внутренним путям (без меняющейся корневой папки);
  - проверяет точное совпадение **размеров исходных файлов** видео, каждой дорожки и каждого шрифта (по старому и новому `InputSnapshot`);
  - возвращает признак `FingerprintAndSizesOK` и ожидаемый размер готового MKV из `external_files.Identity.Size` (для последующей read-only проверки `CheckMKV`).

### Application Layer

#### `internal/usecase/redownload` (`interface.go`, `service.go`, `planner.go`)
```go
type TorrentReader interface {
    GetAllDownloads(ctx context.Context) ([]TorrentDownload, error)
    GetFiles(ctx context.Context, hash string) ([]domain.InputSnapshotFile, error)
    GetCategorySavePath(ctx context.Context, category string) (string, error)
}

type HistoryStore interface {
    ListCompletedForRedownload(ctx context.Context, contentType domain.DownloadCategory) ([]domain.RedownloadHistoryCandidate, error)
    ListCompletedHashes(ctx context.Context) (map[string]struct{}, error)
    IsCompletedHash(ctx context.Context, hash string) (bool, error)
}

type PlanApplier interface {
    ApplyMovie(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error)
    ApplySeries(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error)
    ApplyAnime(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error)
}

type MKVChecker interface {
    CheckDir(ctx context.Context, path string) error
    CheckMKV(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error)
}

type MutationGuard interface {
    Lock(ctx context.Context, hash string) (func(), error)
}
```
- `Options`: `{Strategy domain.RedownloadStrategy, ScanIntervalMin int, Categories ...}`.
- Публичные методы `Service`:
  - `EvaluateSection(ctx context.Context, contentType domain.DownloadCategory, pendingTorrents []TorrentDownload) (domain.RedownloadSectionResult, error)` — за один проход читает полный список загрузок qBittorrent (`GetAllDownloads`), исключает все завершённые хеши (`ListCompletedHashes`), оценивает готовые раздачи из категории ожидания (выставляя `Badges`) и из целевой категории (возвращая только совпавшие подтверждённые или остановленные предохранителем раздачи в `TargetItems`, тихо пропуская несовпавшие, ручные, забытые и незавершённые).
  - `IsTargetRedownload(ctx context.Context, contentType domain.DownloadCategory, hash string) (bool, error)` — подтверждает, что незарегистрированный торрент в целевой категории совпадает с завершённой записью истории данного типа (используется вторым слоем защиты в `downloads.Service`).
  - `Inspect(ctx context.Context, contentType domain.DownloadCategory, hash string) (*domain.RedownloadEvaluation, error)` — полная оценка для экрана 10 «Перезагрузка» для раздач из категории ожидания или целевой категории (включая план обогащения и компактную сводку эпизодов `remux`).
  - `Apply(ctx context.Context, req *domain.RedownloadApplyRequest) (*domain.RedownloadApplyOutcome, error)` — повторно проверяет `IsDownloadCompleteForRedownload`, сходство, фактическое отсутствие `oldHash` в qBittorrent, неперекрытие каталога `remux` и `FilesFingerprint`; при `DryRun` не мутирует внешние системы и возвращает результат для показа с `ApplyActionURL = /redownload/apply`.
  - `ScanAuto(ctx context.Context) (domain.RedownloadScanSummary, error)` — сериализованный через `scanMu` проход по всем трём парам категорий (ожидания и целевым) при `Strategy == RedownloadAuto`. Пропускает пары `(hash, filesFingerprint)` из `failedAuto`; при сбое запоминает их, при успехе очищает.
  - `StartBackground(ctx context.Context)` / `Wait()` — запускается только при `Strategy == RedownloadAuto` и `ScanIntervalMin > 0`, делает немедленный асинхронный первый проход, затем по тикеру `time.NewTicker(time.Duration(ScanIntervalMin) * time.Minute)`.
- `planner.go`:
  - *Кино:* проверяет `len(videoFiles) == 1`; при `> 1` → `BlockMovieMultipleVideos`. Использует актуальные `Title`, `Year`, `MovieVersion` (из `EnrichmentFact`) и `CustomPattern` (либо штатные стратегии), формирует `MovieRenamePlan` с `ReplaceHistory`.
  - *Сериал:* применяет актуальный `CustomPattern` (или стратегии) ко всем видеофайлам; если хотя бы один видеофайл не разобрался или есть дубль эпизода → `BlockPatternMismatch`. Извлекает сезон из `EnrichmentFact.Summary.Subtitle` (либо из разбора). Формирует `SeriesRenamePlan` с `ReplaceHistory`.
  - *Аниме (`flat_rename` и `remux`):* классифицирует файлы через `mediaparse.AnimeParser`, разбирает актуальным паттерном, проверяет наличие **каждой** сохранённой ранее выбранной группы (`VoiceGroups`, `SubtitleGroups`) на новых/изменившихся эпизодах (при отсутствии → `BlockMissingAnimeGroup`); для `remux` сначала проверяет перекрытие каталога загрузки с каталогом целевой категории (при пересечении → `BlockRemuxTargetOverlap`), затем вызывает `domain.EvaluateRemuxRedownloadReuse` + `MKVChecker.CheckDir`/`CheckMKV` и помечает `ReuseReady` / `RemuxStatus` для неизменившихся эпизодов. Формирует `AnimeEnrichmentPlan` с `ReplaceHistory`.

#### Расширения `internal/usecase/downloads`, `cmd/zamazka/analysis_adapter.go`, `internal/usecase/applyprocessing` и `internal/usecase/animeprocessing`
- `internal/usecase/downloads`:
  - поля `AddedOn int64` в `Torrent`/`Item`, `Category string` в `Item`, поля обогащённых категорий в `Categories`, `IsCompletedHash(ctx, hash)` в `HistoryStore`, опциональный `SetTargetRedownloadChecker(func(ctx, contentType, hash) (bool, error))` и sentinel `ErrDeleteCompletedForbidden`;
  - `List` выполняет детерминированную сортировку `AddedOn DESC, Name ASC, Hash ASC`;
  - `GetDeleteCandidate`/`Delete` сначала проверяют `IsCompletedHash` по всем трём типам (при `true` → `ErrDeleteCompletedForbidden`), затем ищут хеш в `pendingCategory`; если его там нет, проверяют `targetCategory` и допускают удаление **только** при `TargetRedownloadChecker == true` (иначе `ErrDownloadNotFound`).
- `cmd/zamazka/analysis_adapter.go`:
  - `qbAnalysisClient` принимает `targetCategory` и опциональный `CompletedHashChecker` (`IsCompletedHash`); `getDownload` ищет сначала в `pendingCategory`, а затем в `targetCategory` только если `!IsCompletedHash(ctx, hash)`.
- Helper `lockMutationPair(ctx, guard, hashA, hashB)` — блокирует два хеша в отсортированном порядке (при равенстве или пустом втором — один замок), освобождает в обратном порядке.
- В `applyprocessing/sync_apply.go`:
  - при `dl.Category == spec.targetCategory` и `!IsCompletedHash(ctx, spec.hash)` допускается выполнение без `ErrApplyCategoryMismatch`, а шаги `SetCategory` и `waitForTorrentMove` пропускаются (переименование на месте);
  - при `spec.replaceHistory != nil` вызывает `history.ReplaceCompletedKinoHash` / `ReplaceCompletedSerialHash` вместо `SaveCompleted*` и после коммита удаляет возвращённые устаревшие `external_files` через опциональный `SetScopeCleaner(historyfs.Cleaner)` (нефатальное предупреждение при ошибке уборки).
- В `animeprocessing/flat_rename.go`:
  - при `dl.Category == s.opts.EnrichedCategory` и `!IsCompletedHash(ctx, hash)` пропускает `SetCategory` и `waitForTorrentMove` (работа на месте с записью обновлённых `.ignore`);
  - при `plan.ReplaceHistory != nil` использует `lockMutationPair`, вызывает `history.ReplaceCompletedFlatRenameHash` и удаляет возвращённые устаревшие `external_files` через существующий `s.cleaner` (нефатальное предупреждение при ошибке уборки).
- В `animeprocessing/remux.go`:
  - сохраняет `validateDistinctTargetDir` против записи результатов поверх исходной загрузки;
  - при `plan.ReplaceHistory != nil` использует `lockMutationPair`, передаёт `ReplaceHistory` в `RemuxCompletion`, а в `loadRemuxOwnershipContext` исключает `ReplaceHistory.OldHash` из `foreignByKey` (и загружает его `external_files` как `ownRemuxArts`, чтобы неизменившиеся готовые MKV, постер и `extra` переиспользовались без конфликта `ErrAnimeProcTargetPathConflict`);
  - в `evaluateRemuxReuse` при наличии `ReplaceHistory` дополнительно сверяет размеры исходных файлов через `domain.EvaluateRemuxRedownloadReuse` (читая старый `plan_json` через `GetAnimeByHash(oldHash)`).

### Infrastructure & Composition Layer

#### `internal/infra/db/redownload.go` и правки `001_init.up.sql`, `processing_history.go`, `repository.go`
- В `001_init.up.sql` обновить индексы (убрать `WHERE orphaned = 0` в пользу завершённых записей):
  ```sql
  CREATE INDEX idx_kino_orphaned_path ON kino(save_path) WHERE applied = 1 AND completed_at IS NOT NULL AND history_revision <> '';
  CREATE INDEX idx_serial_orphaned_path ON serial(save_path) WHERE applied = 1 AND completed_at IS NOT NULL AND history_revision <> '';
  CREATE INDEX idx_anime_orphaned_path ON anime(save_path)
      WHERE applied = 1 AND processing_status = 'completed' AND completed_at IS NOT NULL
        AND history_revision <> '' AND remux_finalization_json IS NULL;
  ```
- Удалить неиспользуемые `FindSerialByPath`, `FindKinoByPath`, `FindAnimeByPath` из `repository.go`.
- `ListCompletedHashes(ctx)` — возвращает множество всех `torrent_hash` с завершённой историей через `UNION` по таблицам `kino`, `serial` и `anime` с едиными предикатами `processing-history` (для кросс-типового исключения при поиске перезагрузок).
- `IsCompletedHash(ctx, hash)` — точечная проверка наличия хеша в завершённой истории любого типа контента (`EXISTS` по трём таблицам; используется в `analysis_adapter`, `downloads.Service`, `applyprocessing` и `animeprocessing`).
- `ListCompletedForRedownload(ctx, contentType)` — возвращает все завершённые записи (включая `orphaned = 1`) по единому предикату `processing-history` с декодированным `InputSnapshot` (из `plan_json`), `EnrichmentFact`, `CustomPattern`, метаданными (`Title`, `Year`, `Season`, `Strategy`, `VoiceGroups`, `SubtitleGroups`, `TargetPath`, `PosterURL`) и `external_files` (для `anime remux` и сохранения `poster_file`/`nfo_file`).
- `ReplaceCompletedKinoHash`, `ReplaceCompletedSerialHash`, `ReplaceCompletedFlatRenameHash` — в одной транзакции сверяют `(id, old_hash, expected_revision)`, обновляют `torrent_hash = new_hash`, `orphaned = 0`, метаданные, `save_path`, `plan_json`, `plan_digest`, `completed_at`, `history_revision`, `history_summary_json`, `history_result_json`, перепривязывают актуальные `external_files` на `new_hash` (сохраняя `poster_file`/`nfo_file` в неизменной корневой папке; для `flat_rename` заменяя `.ignore`) и возвращают `[]domain.HistoryScope` устаревших собственных артефактов (например, оставшихся в старой папке при смене `[1-8]` → `[1-9]`) для безопасной очистки через `historyfs.Cleaner`.
- `PublishRemuxCompletion` (при `stage.ReplaceHistory != nil`): в одной транзакции сверяет целевую завершённую строку `(id, old_hash, expected_revision)`, удаляет временную строку `new_hash` (`applied = 0`), переносит все опубликованные поля и `torrent_hash = new_hash`, `orphaned = 0` в существующую строку `id`, перепривязывает/обновляет `external_files` на `new_hash` и очищает `anime_remux_episodes` для `new_hash`.

#### `internal/infra/config` и `cmd/zamazka`
- В `config.toml`:
  ```toml
  [redownload]
  strategy = "manual" # "manual" | "auto"
  scan_min = 5
  ```
- В `config.go`: `RedownloadConfig.ScanMin int` (`mapstructure:"scan_min"`). Если `!v.IsSet("redownload.scan_min")`, подставляется `defaultRedownloadScanMin = 5`; при явном задании проверяется `>= 1` (`errPositiveMinutes`).
- В `cmd/zamazka/welcome_info.go` и `environment.Info`: поле `RedownloadScanMin int`.
- В `cmd/zamazka/redownload_adapter.go`: `qbRedownloadAdapter` (классификация `*qbtypes.AuthError`, таймаута, сети, 404/HTTP через `safeQBHistoryError` и `%w`) и `applyRedownloadAdapter` (обёртка над `applyprocessing.Service`).
- В `cmd/zamazka/main.go`: в `runConnected` создаётся `redownload.Service`; при `cfg.Redownload.Strategy == domain.RedownloadAuto` вызывается `defer waitRedownloadScanner(redownloadSvc, appLogger)` до `store.Close()` и `redownloadSvc.StartBackground(ctx)`.

### Web Layer

#### `internal/web/redownload.go` и правки `downloads.go`, `welcome.go`, `apply_processing.go`, `anime_processing.go`, `handler.go`

| Method | Endpoint | Request | Response | Errors |
|---|---|---|---|---|
| GET | `/redownload` | Query: `type`, `hash` | HTML `redownload.html` (diff, компактный план, 3 равноправных блока либо предохранитель) | 400, 404, 503 (`OverviewOnly`) |
| POST | `/redownload/apply` | Form (`multipart/form-data` / urlencoded): `type`, `hash`, `old_id`, `old_hash`, `expected_revision`, `dry_run` (`0`/`1`), опц. `plan_json`; CSRF | HTML `apply_result.html` / `anime_result.html` (`DryRun` с `ApplyActionURL = /redownload/apply`, `200` / `202 Accepted` для `remux`) | 400, 403 (CSRF), 404, 409, 422, 500, 503 |

- Маршруты регистрируются в `scenarioRoutes()` (`useCSRF: true` для `POST /redownload/apply`, автоматический паритет `OverviewOnly` → `503`).
- В `downloads.html` и `internal/web/downloads.go`: `handleDownloadsList` объединяет элементы из категории ожидания и `TargetItems` из `EvaluateSection`, сортирует их детерминированно по `AddedOn DESC, Name ASC, Hash ASC`, выводит подзаголовок `{{.ContentTypeLabel}} · новые сверху`, рендерит адаптивный серверный фильтр `Все · Перезагрузки · Обычные` (`?type=<t>&filter=all|redownload|regular`, без JS) **только при `RedownloadCount > 0`**. На карточках перезагрузок отображаются плашка (`Похоже на перезагрузку` / `Перезагрузка остановлена`), метка категории `из <category>`, кнопка `Перезагрузка` → `/redownload?type=...&hash=...` и симметричная кнопка `Удалить…` (обычная кнопка `Анализировать` при сбое оценки остаётся доступной). При `ErrDeleteCompletedForbidden` форма удаления возвращает `HTTP 409 Conflict`.
- В `welcome.html`: в блоке «Дополнительные настройки» при `strategy == auto` дополнительно показывается `Проверка по расписанию: каждые N мин`.

## Data Models

### Physical Data Model
Дополнений колонок или новых таблиц не требуется: схема `kino`, `serial`, `anime` и `external_files` в `001_init.up.sql` уже содержит `torrent_hash`, `orphaned`, `save_path`, `plan_json`, `plan_digest`, `custom_pattern`, `poster_url`, `voice_groups_json`, `subtitle_groups_json`, `history_revision`, `history_summary_json`, `history_result_json` и `remux_finalization_json`. Обновляются только частичные индексы `idx_*_orphaned_path` (см. раздел Infrastructure).

### JSON Extensions
- `HistoryReplaceTarget` (`json:"replace_history,omitempty"`):
  ```json
  {
    "key": { "content_type": "serial", "id": "<uuid>" },
    "old_hash": "<hex>",
    "expected_revision": "<rev>"
  }
  ```
  Сериализуется в `plan_json` (временно для повтора/финализации) и в `remux_finalization_json`.

## Error Handling

### Error Strategy
- Ошибки qBittorrent (`ErrRedownloadQBAuthFailed`, `ErrRedownloadQBUnavailable`, `ErrRedownloadQBRejected`, `ErrRedownloadQBTimeout`) прерывают проход без мутаций; на экране 10 отображается понятное сообщение с кнопкой «Повторить» и «К загрузкам».
- Предохранители (`BlockLiveOldTorrent`, `BlockInsufficientSimilarity`, `BlockAmbiguousMatch`, `BlockMovieMultipleVideos`, `BlockPatternMismatch`, `BlockMissingAnimeGroup`, `BlockRemuxTargetOverlap`, `BlockNotComplete`) не являются 5xx-ошибками: на экране 10 рендерятся как штатное состояние с объяснением причины и действиями «Открыть анализ» / «Отказаться».
- Попытка удалить через `/downloads/delete` загрузку, чей хеш уже присутствует в завершённой истории (`downloads.ErrDeleteCompletedForbidden`), возвращает `HTTP 409 Conflict` с пояснением о переходе в «Историю»; попытка удалить постороннюю ручную раздачу из целевой категории возвращает `HTTP 404 Not Found` (`downloads.ErrDownloadNotFound`).
- Конфликт ревизии или изменение файлов между `Inspect` / `DryRun` и `Apply` (`ErrApplySnapshotMismatch`, `ErrRedownloadRevisionConflict`, `ErrHistoryRevisionConflict`) возвращает `HTTP 409` с предложением вернуться к «Загрузкам» или повторить анализ.
- Частичный сбой при исполнении возвращает `*domain.ApplyPartialError` и отображается существующими экранами результата без обновления истории.

### Monitoring
- Модульный JSON-логгер `slog.Logger` (`module=redownload`) фиксирует: старт/остановку фонового сканера `auto`, итог `ScanAuto` (`checked`, `applied`, `blocked`, `skipped_failed`, `errors`), срабатывания предохранителей (с `hash`, `old_hash`, `reason`) и ошибки qBittorrent без раскрытия сырых ответов API.

## Testing Strategy

### Unit Tests
- `internal/domain/redownload_match_test.go`: все 3 вида изменений (`size_changed`, `files_added`, `files_renamed`) + `identical_files`, смена корневой папки онгоинга `[1-8]` → `[1-10]`, общий `SavePath` категории без сходства (отказ), `ambiguous_match`, `IsDownloadCompleteForRedownload` (все состояния qBittorrent 5 включая `checkingUP`/`pausedUP`/`stoppedUP`).
- `internal/domain/redownload_remux_test.go`: пропуск неизменившегося эпизода, обязательная пересборка при изменении размера исходного видео/дорожки/шрифта при том же имени, изменение порядка дорожек/языка/группы, смена целевого пути.
- `internal/usecase/redownload/planner_test.go` и `service_test.go`: сериал с `custom_pattern` из `post-actions` и отказом на новом файле, фильм с 1 видеофайлом и блокировкой на 2 видеофайлах, аниме `flat_rename` и `remux` (пропуск готовых MKV, блокировка при отсутствующей группе, `BlockRemuxTargetOverlap` при перекрытии с `ani-ready`), обнаружение перезагрузки в целевых категориях с кросс-типовым исключением `ListCompletedHashes` и тихим пропуском ручных/забытых раздач (`5.1`, `5.2`, `5.5`), блокировка живой старой загрузки в `manual` и `auto`, ошибка qBittorrent без мутаций, `ScanAuto` (включая целевые категории) + анти-зацикливание `(hash, filesFingerprint)` и сброс при смене отпечатка, отключение расписания при `manual`, гонки под `-race`.
- `internal/usecase/downloads/service_test.go`: детерминированная сортировка `AddedOn DESC, Name ASC, Hash ASC`, удаление незарегистрированной целевой перезагрузки, запрет удаления завершённого хеша (`ErrDeleteCompletedForbidden`), отказ для посторонней ручной раздачи в целевой категории (`ErrDownloadNotFound`) (`5.3`, `5.6`).
- `internal/usecase/applyprocessing/service_test.go` и `internal/usecase/animeprocessing/service_test.go`: работа на месте при `dl.Category == targetCategory` (пропуск `SetCategory` и `waitForTorrentMove`) (`5.4`), блокировка перекрытия `validateDistinctTargetDir` (`5.5`), перепривязка актуальных и безопасная очистка устаревших собственных `external_files` через `historyfs.Cleaner` при смене имени корневой папки (`[1-8]` → `[1-9]`) без затрагивания медиафайлов (`4.4`).
- `internal/infra/config`: отсутствие `redownload.scan_min` → дефолт `5`, явный `0`/`-1` → ошибка валидации, явный `10` → `10` (`3.1`).

### Integration Tests
- `internal/infra/db/redownload_test.go`: `ListCompletedForRedownload` (включая `orphaned = 1`, исключая `applied = 0`, `processing`, `failed`, подготовленную стадию), `ListCompletedHashes`/`IsCompletedHash` (кросс-типовой `UNION` по `kino`, `serial`, `anime`) (`5.1`, `5.3`), `ReplaceCompletedKinoHash`/`SerialHash`/`FlatRenameHash` (проверка смены хеша, `orphaned = 0`, конфликта ревизии, переноса актуальных `external_files` и возврата устаревших `HistoryScope` при смене имени корневой папки) (`4.4`), `PublishRemuxCompletion` с `ReplaceHistory` (перенос в существующий `id` и удаление временной строки `new_hash`).
- `cmd/zamazka/analysis_adapter_test.go` и `downloads_adapter_test.go`: допуск незарегистрированной загрузки из целевой категории к «Разобрать как новую» и отклонение завершённого хеша (`5.3`); проброс `AddedOn` (`5.6`).
- `cmd/zamazka/redownload_adapter_test.go`: классификация ошибок для всех методов `qbRedownloadAdapter` и делегирование `applyRedownloadAdapter`.
- `cmd/zamazka/startup_lifecycle_test.go`: старт/остановка цикла проверки по расписанию `redownload` при `auto` до закрытия БД и отсутствие запуска при `manual` / `OverviewOnly`.

### Web & E2E Tests
- `internal/web/downloads_test.go` и `welcome_test.go`: хронология `AddedOn DESC` поверх смешанного списка (`pending` + `target`), подзаголовок `новые сверху`, адаптивный 3-чиповый фильтр `Все · Перезагрузки · Обычные` (скрыт при `RedownloadCount == 0`, фильтрует через `?filter=all|redownload|regular` при `RedownloadCount > 0`), метка `из <category>`, `409 Conflict` для `ErrDeleteCompletedForbidden` (`5.2`, `5.3`, `5.6`); отображение `Проверка по расписанию: каждые N мин` на «Обзоре» при `auto` (`3.1`).
- `internal/web/redownload_test.go`: `GET /redownload` (все состояния из мокапа: сериал, аниме `remux`, живая старая загрузка, фильм с 2 видео, нет группы, мало сходства, не завершена, ошибка qBittorrent), `POST /redownload/apply` (`DryRun` → проверка `ApplyActionURL = /redownload/apply` и скрытых полей → реальное применение), CSRF-защита, паритет `OverviewOnly` (`503`), маркеры в «Загрузках».
- `cmd/zamazka/redownload_browser_test.go`: in-process интеграция сериала (обновление потеряшки без дубля в истории + случай без запуска сканера потеряшек + перезагрузка в целевой категории с пропуском `SetCategory`), инкрементальная переупаковка аниме `remux` (неизменившийся эпизод пропущен, изменённый по размеру пересобран) и цикл проверки по расписанию `auto`, а также браузерный smoke-тест под `ZAMAZKA_BROWSER_TEST=1` (маркер в «Загрузках» → адаптивный фильтр → экран 10 → `DryRun` → «Применить»).
