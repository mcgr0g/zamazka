# Technical Design: orphan-handling

## Overview

**Purpose.** Спецификация `orphan-handling` добавляет подтверждённое обнаружение потеряшек (завершённых записей истории, чья загрузка отсутствует в qBittorrent), прозрачный список с инвентаризацией остаточных файлов приложения и маркировкой переупаковки с контентом на диске, а также безопасное подтверждённое удаление остатков, переупаковки или только зависшей записи истории.

**Users.** Пользователь `zamazka` получает автоматическое фоновое обновление состояния потеряшек (или отключает фон через `data.orphan_scan_min = 0`), запускает ручную проверку «Проверить сейчас» и очищает потеряшки через отдельный корневой раздел Web UI «Потеряшки» без риска скрытого автоудаления.

**Impact.** В систему добавляется прикладной пакет `internal/usecase/revision`, частичный индекс `idx_anime_orphaned` в SQLite, общие чистые функции сборки областей очистки в `internal/domain`, фоновый цикл проверки в `cmd/zamazka` и 4-й корневой пункт нижнего меню Web UI «Потеряшки».

### Goals
- Надёжное подтверждённое выявление потеряшек по всем типам контента (`serial`, `kino`, `anime` `flat_rename` и `remux`) с защитой от ложных срабатываний при сбоях qBittorrent и автоматическим снятием признака при возврате раздачи.
- Прозрачная классификация остатков на диске с явной маркировкой переупаковки с контентом и однородное подтверждённое удаление трёх видов без автоудаления, перепривязки и скрытия.
- Переиспользование единых контрактов `internal/domain`, `internal/infra/historyfs` и `MutationGuard` без дублирования логики очистки.

### Non-Goals
- Отдельное действие «Игнорировать» (скрытие потеряшки) и автоматическое удаление файлов/записей по таймеру.
- Перепривязка потеряшки к новой загрузке и обработка перезагрузок (`redownload`).
- Изменение сценариев «Истории» (`processing-history`) и пост-действий (`post-actions`) для существующих загрузок.
- Интеграция с Jellyfin API и добавление переменной окружения для `data.orphan_scan_min`.

## Boundary Commitments

### This Spec Owns
- Фоновое (по `data.orphan_scan_min`) и ручное обнаружение потеряшек для опубликованных завершённых обогащений всех типов контента, включая автоматическое снятие `orphaned = 0` при возврате хеша в qBittorrent.
- Хранение и индексация признака `orphaned` для `anime` (`idx_anime_orphaned`) и SQL-операции ревизии (выборка завершённых записей, массовое обновление `orphaned`, выборка потеряшек).
- Инвентаризация остаточных файлов приложения на диске для списка потеряшек, классификация действия очистки и подтверждённое удаление остатков, переупаковки или только записи истории.
- Серверные маршруты и шаблоны Web UI для корневого экрана «Потеряшки», страницы подтверждения и экрана исхода, а также подключение 4-го пункта нижнего меню.
- Валидация `data.orphan_scan_min >= 0` в загрузчике конфигурации.

### Out of Boundary
- `processing-history` владеет списками, карточкой, выгрузкой отчёта, удалением живых загрузок и действием «Забыть».
- `post-actions` владеет переименованием, скачиванием постера и управлением `nfo-файлом` для существующих загрузок.
- `apply-processing` и `anime-processing` владеют первичным обогащением, публикацией `EnrichmentFact` и регистрацией `external_files`.
- `download-list` владеет незавершёнными и сбойными задачами переупаковки.
- `first-run` / `welcome` владеют режимом «Только Обзор» (`OverviewOnly`) при отказе стартового входа в qBittorrent.
- `redownload` владеет сопоставлением перезагрузок с новыми хешами (включая временные потеряшки онгоингов).

### Allowed Dependencies
- Внутри процесса: `internal/domain`, `internal/infra/db`, `internal/infra/historyfs`, `internal/infra/qbittorrent`, `internal/infra/config`, `internal/web`, `cmd/zamazka` (`MutationGuard`).
- Направление импортов строго по `docs/steering/structure.md`: `internal/web` → `internal/usecase/revision` + `internal/domain`; `internal/usecase/revision` → `internal/domain` (только потребительские интерфейсы); `internal/infra/*` → `internal/domain`; связывание выполняется в `cmd/zamazka`.
- Внешние системы: локальная SQLite, qBittorrent 5 WebUI API (`GET /api/v2/torrents/info`), локальная файловая система через `os.Root`. Новых внешних библиотек нет.

### Revalidation Triggers
- Изменение предиката завершённых обогащений или структуры `HistoryScope` / `ExternalArtifact` в `internal/domain` или `internal/infra/db`: перепроверить `processing-history`, `post-actions` и `orphan-handling`.
- Изменение контракта `historyfs.Cleaner` (`Capture`, `InspectPathsAllowMismatch`, `CleanupAllowMismatch`): перепроверить `processing-history` и `orphan-handling`.
- Изменение правил режима `OverviewOnly` или нижнего меню `internal/web`: перепроверить `welcome`, `download-list`, `processing-history` и `orphan-handling`.
- Реализация `redownload`: учитывать, что потеряшки с `orphaned = 1` могут существовать для обновляемых онгоингов и возвращаться к `orphaned = 0` при обновлении хеша.

## Architecture

### Existing Architecture Analysis
`processing-history` и `post-actions` уже зафиксировали единую модель завершённых фактов (`CompletedEnrichment`, `EnrichmentFact.Scopes`, `external_files` с `FileIdentity`, `HistoryRevision`) и безопасный механизм проверки/очистки путей (`historyfs.Cleaner` на базе `os.Root`). `cmd/zamazka` предоставляет общую блокировку мутаций по хешу (`MutationGuard`) и изолирует режим `OverviewOnly`. Единственное дублирование, которое требуется устранить перед подключением `revision`, — вынести `buildCleanupScopes` и `buildRemuxScope` из `internal/usecase/processinghistory` в `internal/domain`.

### Architecture Pattern & Boundary Map

```mermaid
flowchart LR
    Web[Серверный Web UI] --> Rev[Сервис ревизии]
    Scheduler[Фоновый тикер в cmd] --> Rev
    Rev --> Guard[Блокировка мутаций по хешу]
    Rev --> Repo[Репозиторий SQLite]
    Rev --> QB[Адаптер qBittorrent]
    Rev --> Disk[Адаптер historyfs]
    QB --> Torrent[qBittorrent API]
    Disk --> FS[Локальная ФС]
```

**Architecture Integration.**
- **Selected pattern:** слоистый прикладной сервис `internal/usecase/revision` с потребительскими интерфейсами, подключаемый в `cmd/zamazka` только при успешном стартовом входе.
- **Domain boundaries:** `revision` не импортирует `processinghistory` и инфраструктурные пакеты; общие чистые функции построения `HistoryScope` размещаются в `internal/domain`.
- **Existing patterns preserved:** оптимистичная проверка `HistoryRevision` под `MutationGuard` (защита от TOCTOU), `CrossOriginProtection` на `POST`, `os.Root` без переходов по символическим ссылкам, graceful shutdown с `Wait()` до закрытия SQLite.
- **Steering compliance:** полное соответствие `structure.md`, `tech.md`, `ADR-002` и `screen-map.md`.

### Technology Stack

| Layer | Choice / Version | Role in Feature | Notes |
|---|---|---|---|
| Web | Go 1.25.7, `net/http`, `html/template`, Bulma 1.0.4 | Корневой экран «Потеряшки», подтверждение и исход без JS | [ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md), [orphan-handling.html](../../design/mockups/orphan-handling.html) |
| Application | Go 1.25.7 (`sync`, `time`, `context`) | Сериализованное сканирование, инвентаризация, очистка | Пакет `internal/usecase/revision` |
| Storage | `database/sql`, `modernc.org/sqlite` 1.46.1 | Индекс `idx_anime_orphaned`, чтение и обновление `orphaned`, удаление | Общая миграция `001_init.up.sql` |
| Infrastructure | qBittorrent 5 (`v3`), `os.Root` (`historyfs`) | Полный список загрузок и безопасная очистка ФС | Без новых внешних библиотек |

## File Structure Plan

### Directory Structure
```
internal/
├── domain/
│   ├── orphan_revision.go          # Типы потеряшек, действий очистки, сводки скана и sentinel-ошибки
│   └── processing_history.go       # Экспорт чистых BuildHistoryCleanupScopes и BuildRemuxCleanupScope
├── usecase/
│   └── revision/
│       ├── interface.go            # Потребительские интерфейсы Repository, TorrentLister, DiskInspectorCleaner, MutationGuard
│       ├── service.go              # Scan (сериализация, защита от сбоев qBit), фоновый цикл Start/Wait, LastScanStatus
│       ├── cleanup.go              # ListOrphans (инвентаризация и классификация), Confirmation, Execute
│       └── service_test.go         # Unit-тесты сканера, планировщика, классификации и очистки
├── infra/
│   └── db/
│       ├── orphan_revision.go      # ListCompletedForRevision, ApplyOrphanStatusDiff, ListOrphanedCompleted, GetOrphanedCompleted
│       └── orphan_revision_test.go # Интеграционные тесты SQL-ревизии на SQLite
└── web/
    ├── orphan_revision.go          # Маршруты GET /orphans, POST /orphans/scan, GET /orphans/{type}/{id}/confirm, POST /orphans/{type}/{id}/delete
    ├── orphan_revision_test.go     # HTTP и DOM-тесты (goquery) всех экранов и ошибок
    └── templates/
        ├── orphans_list.html       # Корневой экран «Потеряшки» с нижним меню (4 пункта) и кнопкой «Проверить сейчас»
        └── orphan_confirm.html     # Вложенный экран подтверждения (3 вида) и экрана исхода очистки
cmd/zamazka/
├── orphan_revision_adapter.go      # Адаптер qBittorrent (GetDownloads(ctx, "") -> множество хешей + классификация ошибок)
├── orphan_revision_adapter_test.go # Тесты адаптера (успех, пустой список, AuthError, сетевая/HTTP ошибка)
└── orphan_revision_browser_test.go # Сквозная проверка навигации, ручного скана и подтверждённого удаления
```

### Modified Files
- `internal/infra/db/migrations/001_init.up.sql` — добавить частичный индекс `CREATE INDEX IF NOT EXISTS idx_anime_orphaned ON anime(orphaned) WHERE orphaned = 1;` (и синхронизировать `docs/system/data-model.md`).
- `internal/infra/config/config.go` — добавить проверку `c.Data.OrphanScanMin < 0` в `Config.validate` (с тестом в `config_test.go`).
- `internal/usecase/processinghistory/delete.go` — перевести вызовы локальных `buildCleanupScopes` / `buildRemuxScope` на общие `domain.BuildHistoryCleanupScopes` / `domain.BuildRemuxCleanupScope`.
- `internal/web/handler.go` — добавить `OrphansService` в `Dependencies`, зарегистрировать маршруты `/orphans*` в `scenarioRoutes()` (с `useCSRF: true` для `POST` и блокировкой `503` в режиме `OverviewOnly`).
- `internal/web/welcome.go`, `internal/web/downloads.go`, `internal/web/processing_history.go` и шаблоны `welcome.html`, `downloads_list.html`, `history_list.html` — добавить 4-й пункт нижнего меню «Потеряшки» (`ShowOrphansNav`, `OrphansURL`, пересчёт `NavCols`).
- `cmd/zamazka/main.go` — в `runConnected` собрать `revision.Service`, запустить фоновый цикл (если `cfg.Data.OrphanScanMin > 0`), зарегистрировать `defer waitOrphanScanner(...)` до `store.Close()` и передать сервис в `web.Dependencies`.

## System Flows

### Поток 1: Обнаружение потеряшек (фоново и вручную)

```mermaid
sequenceDiagram
    participant Trigger as Фоновый тикер или POST scan
    participant Rev as revision Service
    participant QB as qBittorrent Adapter
    participant DB as SQLite Repository

    Trigger->>Rev: Scan ctx
    Rev->>Rev: Захватить scanMu
    Rev->>QB: ListAllTorrentHashes ctx
    alt Ошибка сети, таймаут или AuthError
        QB-->>Rev: ErrOrphanScanQBUnavailable или AuthFailed
        Rev-->>Trigger: Прервать без изменения БД
    else Полный список получен
        QB-->>Rev: Множество активных хешей
        Rev->>DB: ListCompletedForRevision ctx
        DB-->>Rev: Завершённые записи с флагом orphaned
        Rev->>Rev: Вычислить diff markOrphan и restoreActive
        Rev->>DB: ApplyOrphanStatusDiff ctx markOrphan restoreActive
        DB-->>Rev: OK
        Rev-->>Trigger: OrphanScanSummary
    end
```

**Flow Decisions:**
- Любая ошибка от `ListAllTorrentHashes` прерывает проход до обращения к SQLite на запись; состояние всех записей остаётся нетронутым (Req 1.5).
- Если активный хеш снова появился в qBittorrent, запись переводится обратно в `orphaned = 0` в той же транзакции (Req 1.6).
- Никакие файлы на диске и записи истории в ходе `Scan` не удаляются (Req 1.4, 3.5).

### Поток 2: Подтверждённое удаление потеряшки

```mermaid
flowchart TD
    List[Список потеряшек GET orphans] --> Confirm[Подтверждение GET confirm]
    Confirm --> Post[Подтверждённый POST delete]
    Post --> Check[Проверить key, action, revision и orphaned]
    Check --> Lock[Захватить MutationGuard по хешу]
    Lock --> Recheck[Повторно загрузить и проверить под блокировкой]
    Recheck -->|Только из истории| VerifyEmpty[Убедиться что файлов приложения нет на диске]
    VerifyEmpty --> RemoveDB[RemoveCompleted в SQLite]
    Recheck -->|Остатки или переупаковка| BuildScope[Собрать HistoryScope из domain]
    BuildScope --> Inspect[InspectPathsAllowMismatch]
    Inspect --> Cleanup[CleanupAllowMismatch через os Root]
    Cleanup -->|Ошибка ФС| KeepDB[Сохранить запись истории и вернуть ProblemPaths]
    Cleanup -->|Успех или часть уже отсутствовала| RemoveDB
```

## Requirements Traceability

| Requirement | Summary | Components | Interfaces | Flows |
|---|---|---|---|---|
| 1.1 | Периодическая фоновая проверка по положительному интервалу для всех типов | `revision.Service`, `cmd/zamazka`, `config` | `Start`, `Wait`, `Scan`, `ListCompletedForRevision` | Поток 1 |
| 1.2 | Отключение фоновой проверки при `orphan_scan_min = 0` | `cmd/zamazka`, `revision.Service`, `config` | `Start`, `Config.validate` | Поток 1 |
| 1.3 | Ручной запуск проверки независимо от фонового режима | `web.orphan_revision`, `revision.Service` | `POST /orphans/scan`, `Scan` | Поток 1 |
| 1.4 | Пометка подтверждённо пропавшей записи без удаления файлов/истории | `revision.Service`, `db.orphan_revision` | `ApplyOrphanStatusDiff` | Поток 1 |
| 1.5 | Прерывание при ошибке qBittorrent без изменения записей и вывод причины вручную | `orphan_revision_adapter`, `revision.Service`, `web.orphan_revision` | `ListAllTorrentHashes`, `ErrOrphanScanQB*` | Поток 1 |
| 1.6 | Автоматическое снятие `orphaned = 0` при возврате загрузки с тем же хешем | `revision.Service`, `db.orphan_revision` | `ApplyOrphanStatusDiff` | Поток 1 |
| 2.1 | Отдельный список всех подтверждённых потеряшек включая записи без файлов | `revision.Service`, `db.orphan_revision`, `web.orphan_revision` | `GET /orphans`, `ListOrphans`, `ListOrphanedCompleted` | — |
| 2.2 | Пустой список потеряшек без ошибки | `web.orphan_revision`, `orphans_list.html` | `GET /orphans` | — |
| 2.3 | Тип, название и фактическое состояние файлов приложения на диске | `revision.Service`, `historyfs.Cleaner`, `orphans_list.html` | `ListOrphans`, `Capture` | — |
| 2.4 | Явная маркировка переупаковки с контентом на диске и базовый каталог | `revision.Service`, `orphans_list.html` | `OrphanItem.IsRemuxWithContent`, `BaseDir` | — |
| 3.1 | Страница явного подтверждения с перечнем удаляемых файлов и записи | `revision.Service`, `web.orphan_revision`, `orphan_confirm.html` | `GET /orphans/{type}/{id}/confirm`, `Confirmation` | Поток 2 |
| 3.2 | «Удалить остатки и историю» для сериалов, фильмов, `flat-rename` | `revision.Service`, `domain.BuildHistoryCleanupScopes`, `historyfs.Cleaner`, `db` | `Execute`, `CleanupAllowMismatch`, `RemoveCompleted` | Поток 2 |
| 3.3 | «Удалить из истории» без изменения диска при отсутствии файлов | `revision.Service`, `db` | `Execute`, `Capture`, `RemoveCompleted` | Поток 2 |
| 3.4 | «Удалить переупаковку и историю» для `remux` с контентом на диске | `revision.Service`, `domain.BuildRemuxCleanupScope`, `historyfs.Cleaner`, `db` | `Execute`, `CleanupAllowMismatch`, `RemoveCompleted` | Поток 2 |
| 3.5 | Запрет автоудаления, перепривязки и скрытия/игнорирования | `revision.Service`, `web.orphan_revision` | Только явные `POST /delete` со страницы подтверждения | Потоки 1, 2 |
| 4.1 | Устойчивость к уже отсутствующим файлам с уведомлением и удалением истории | `revision.Service`, `historyfs.Cleaner`, `orphan_confirm.html` | `CleanupAllowMismatch`, `HistoryStepAlreadyAbsent`, `Warnings` | Поток 2 |
| 4.2 | Сохранение записи истории при ошибке ФС, вывод проблемных путей и выполненных шагов | `revision.Service`, `historyfs.Cleaner`, `orphan_confirm.html` | `*domain.HistoryCleanupError`, `HistoryOutcome` | Поток 2 |

## Components and Interfaces

| Component | Domain/Layer | Intent | Req Coverage | Key Dependencies (P0/P1) | Contracts |
|---|---|---|---|---|---|
| `domain.orphan_revision` + `Build*CleanupScope` | Domain | Доменные модели потеряшек, действий, исходов и сборка `HistoryScope` | 1.4–1.6, 2.1–2.4, 3.1–3.5, 4.1–4.2 | stdlib (P0) | Data, Pure Functions |
| `revision.Service` | Application | Сканирование, фоновый цикл, инвентаризация, подтверждение и очистка | 1.1–1.6, 2.1–2.4, 3.1–3.5, 4.1–4.2 | `Repository` (P0), `TorrentLister` (P0), `DiskInspectorCleaner` (P0), `MutationGuard` (P0) | Service, Batch |
| `db.orphan_revision` | Infrastructure | SQL-выборки и транзакционное обновление `orphaned` | 1.1, 1.4, 1.6, 2.1, 3.2–3.4 | SQLite (P0) | Repository |
| `orphan_revision_adapter` | Composition (`cmd`) | Полный список хешей из qBittorrent с классификацией ошибок | 1.1, 1.3–1.6 | `qbittorrent/types.Client` (P0) | Adapter |
| `web.orphan_revision` | Web | Маршруты, CSRF-защита и серверные шаблоны «Потеряшек» | 1.3, 1.5, 2.1–2.4, 3.1–3.5, 4.1–4.2 | `OrphansService` (P0), `CrossOriginProtection` (P0) | HTTP API |
| `cmd/zamazka` wiring | Composition (`cmd`) | Подключение сервиса, фоновый запуск и graceful shutdown | 1.1, 1.2 | `config` (P0), `revision.Service` (P0) | Runtime |

### Domain Layer

#### `internal/domain/orphan_revision.go` и `internal/domain/processing_history.go`

| Field | Detail |
|---|---|
| Intent | Единые типы потеряшек, сводки сканирования, sentinel-ошибок и чистые функции сборки областей очистки |
| Requirements | 1.4, 1.5, 1.6, 2.1, 2.3, 2.4, 3.1, 3.2, 3.3, 3.4, 4.1, 4.2 |

**Responsibilities & Constraints**
- Определяет `OrphanAction`: `OrphanActionDeleteArtifacts` (`delete_artifacts`), `OrphanActionDeleteRemux` (`delete_remux`), `OrphanActionDeleteHistoryOnly` (`delete_history_only`).
- Определяет `OrphanScanSummary` (`ScannedAt`, `CheckedCount`, `MarkedOrphanCount`, `RestoredCount`), `OrphanScanStatus` (`BackgroundEnabled`, `IntervalMinutes`, `HasLastScan`, `LastScan`, `LastError`).
- Определяет `OrphanFileEntry` (`Path`, `RelativePath`, `Kind ExternalArtifactKind`, `State HistoryPathState`) и `OrphanItem` (`Key`, `Revision`, `ContentType`, `Strategy`, `Title`, `Subtitle`, `CompletedAt`, `Action`, `IsRemuxWithContent`, `BaseDir`, `PresentFiles`, `AbsentCount`, `InspectionWarning`).
- Определяет `OrphanCleanupCommand` (`Key`, `Revision`, `Action`) и `OrphanCleanupOutcome` (переиспользует `HistoryStep`, `Warnings`, `ProblemPaths`, `HistoryRemoved`).
- Определяет sentinel-ошибки: `ErrOrphanNotFound`, `ErrOrphanNotOrphaned`, `ErrOrphanInvalidRequest`, `ErrOrphanRevisionConflict`, `ErrOrphanActionMismatch`, `ErrOrphanScanQBUnavailable`, `ErrOrphanScanQBAuthFailed`, `ErrOrphanCleanupFailed`.
- Экспортирует чистые функции `BuildHistoryCleanupScopes(agg *CompletedEnrichment) ([]HistoryScope, error)` и `BuildRemuxCleanupScope(agg *CompletedEnrichment) (*HistoryScope, error)` из `internal/domain/processing_history.go`.

### Application Layer

#### `internal/usecase/revision` (`Service`)

| Field | Detail |
|---|---|
| Intent | Координация фоновой и ручной ревизии потеряшек, инвентаризации остатков и подтверждённой очистки |
| Requirements | 1.1, 1.2, 1.3, 1.4, 1.5, 1.6, 2.1, 2.2, 2.3, 2.4, 3.1, 3.2, 3.3, 3.4, 3.5, 4.1, 4.2 |

**Responsibilities & Constraints**
- Сериализует запуски `Scan` через `scanMu` (фоновые и ручные проверки не накладываются).
- Гарантирует отсутствие ложных срабатываний: любая ошибка `TorrentLister.ListAllTorrentHashes` прерывает скан до записи в БД.
- При инвентаризации (`ListOrphans` / `Confirmation`) использует `DiskInspectorCleaner.Capture` (read-only); при ошибке доступа к пути (`access_denied` / `outside_root`) сохраняет `InspectionWarning` и не классифицирует запись как «без файлов на диске».
- При `Execute` всегда проверяет `Key`, `Revision`, `Action`, `orphaned == true`, затем захватывает `MutationGuard.Lock(ctx, hash)` и повторно проверяет агрегат под блокировкой (защита от TOCTOU).
- При ошибке ФС на этапе `CleanupAllowMismatch` не вызывает `RemoveCompleted`, возвращает `OrphanCleanupOutcome` с `HistoryRemoved: false`, `ProblemPaths` и выполненными `Steps`.

**Dependencies**
- Inbound: `internal/web` (HTTP-обработчики, P0), `cmd/zamazka` (фоновый запуск и остановка, P0).
- Outbound: `Repository` (P0), `TorrentLister` (P0), `DiskInspectorCleaner` (P0), `MutationGuard` (P0).

**Contracts**: Service [x] / Batch [x] / State [x]

##### Service Interface
```go
type Repository interface {
    ListCompletedForRevision(ctx context.Context) ([]domain.RevisionTarget, error)
    ApplyOrphanStatusDiff(ctx context.Context, markOrphan, restoreActive []domain.HistoryKey) error
    ListOrphanedCompleted(ctx context.Context) ([]domain.CompletedEnrichment, error)
    GetOrphanedCompleted(ctx context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error)
    RemoveCompleted(ctx context.Context, key domain.HistoryKey, revision domain.HistoryRevision) error
}

type TorrentLister interface {
    ListAllTorrentHashes(ctx context.Context) (map[string]struct{}, error)
}

type DiskInspectorCleaner interface {
    Capture(ctx context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error)
    InspectPathsAllowMismatch(ctx context.Context, scopes []domain.HistoryScope) error
    CleanupAllowMismatch(ctx context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error)
}

type MutationGuard interface {
    Lock(ctx context.Context, torrentHash string) (func(), error)
}
```
Публичные методы `revision.Service`:
- `Scan(ctx context.Context) (domain.OrphanScanSummary, error)` — выполняет сериализованную сверку и обновляет статус последнего скана.
- `StartBackground(ctx context.Context)` / `Wait()` — запускает фоновый цикл по `intervalMin > 0` (при `0` ничего не запускает) и ожидает его завершения при отмене `ctx`.
- `ScanStatus() domain.OrphanScanStatus` — возвращает снимок расписания и результата последней проверки.
- `ListOrphans(ctx context.Context) ([]domain.OrphanItem, error)` — возвращает все подтверждённые потеряшки с фактической инвентаризацией файлов и классификацией действия.
- `Confirmation(ctx context.Context, key domain.HistoryKey) (domain.OrphanItem, error)` — формирует свежие данные для экрана подтверждения без побочных эффектов.
- `Execute(ctx context.Context, cmd domain.OrphanCleanupCommand) (domain.OrphanCleanupOutcome, error)` — выполняет ровно одно подтверждённое действие очистки.

##### Batch / Job Contract
- **Trigger:** `time.NewTicker(time.Duration(intervalMin) * time.Minute)` в фоновой горутине (только при `intervalMin > 0` и успешном стартовом входе) + ручной вызов `POST /orphans/scan`. Первый фоновый проход выполняется после стартового восстановления `animeprocessing` (или по первому тику / немедленно при старте без блокировки запуска HTTP-сервера — выбрать немедленный асинхронный первый проход в горутине перед входом в `ticker.C`, чтобы пользователь видел актуальное состояние сразу после запуска).
- **Idempotency & recovery:** повторный `Scan` полностью идемпотентен; при ошибке qBittorrent изменения не вносятся, следующая итерация повторяет сверку.

##### State Management
- `orphaned` (`0`/`1`) хранится в SQLite в таблицах `serial`, `kino`, `anime`.
- `LastScan` / `LastError` хранятся в памяти `Service` под `sync.RWMutex` (не критичны к рестарту процесса).

### Infrastructure & Composition Layer

#### `internal/infra/db/orphan_revision.go`

| Field | Detail |
|---|---|
| Intent | SQL-операции ревизии и выборки потеряшек поверх существующих таблиц истории |
| Requirements | 1.1, 1.4, 1.6, 2.1, 3.2, 3.3, 3.4 |

**Responsibilities & Constraints**
- Использует тот же предикат завершённости, что и `processing_history.go` (`applied = 1 AND completed_at IS NOT NULL AND history_revision <> ''`, а для `anime` дополнительно `processing_status = 'completed' AND remux_finalization_json IS NULL`).
- `ApplyOrphanStatusDiff` выполняет все обновления `SET orphaned = 1` и `SET orphaned = 0` в одной транзакции SQLite, ограничивая `UPDATE` тем же предикатом завершённости.
- `ListOrphanedCompleted` и `GetOrphanedCompleted` возвращают `CompletedEnrichment` (включая `external_files`) только при `orphaned = 1`.
- Удаление использует существующий `RemoveCompleted(ctx, key, revision)`.

#### `cmd/zamazka/orphan_revision_adapter.go`

| Field | Detail |
|---|---|
| Intent | Адаптер `TorrentLister` поверх `qbittorrent/types.Client` с единым классификатором ошибок |
| Requirements | 1.1, 1.3, 1.4, 1.5, 1.6 |

**Responsibilities & Constraints**
- Вызывает `client.GetDownloads(ctx, "")`.
- Классифицирует `*qbtypes.AuthError` в `fmt.Errorf("%w: %w", domain.ErrOrphanScanQBAuthFailed, err)`, прочие ошибки — в `fmt.Errorf("%w: %w", domain.ErrOrphanScanQBUnavailable, err)` без раскрытия сырых ответов API.
- Собирает нормализованное множество хешей (`strings.ToLower(strings.TrimSpace(d.Hash))`, пропуская пустые).

### Web Layer

#### `internal/web/orphan_revision.go`

| Field | Detail |
|---|---|
| Intent | Серверные маршруты и HTML-шаблоны для раздела «Потеряшки» |
| Requirements | 1.3, 1.5, 2.1, 2.2, 2.3, 2.4, 3.1, 3.2, 3.3, 3.4, 3.5, 4.1, 4.2 |

##### API Contract
| Method | Endpoint | Request | Response | Errors |
|---|---|---|---|---|
| GET | `/orphans` | — | HTML `orphans_list.html` (статус проверки, список потеряшек или пустое состояние, 4-пунктовое нижнее меню) | 500, 503 (`OverviewOnly`) |
| POST | `/orphans/scan` | CSRF (`CrossOriginProtection`) | HTML `orphans_list.html` с баннером результата ручной проверки или ошибки qBittorrent (без потери сохранённого списка) | 403 (CSRF), 503 (`OverviewOnly`) |
| GET | `/orphans/{type}/{id}/confirm` | Path: `type` (`serial`/`kino`/`anime`), `id` | HTML `orphan_confirm.html` с перечнем последствий/файлов, базовым каталогом, скрытыми `revision` и `action`, явной кнопкой подтверждения и «Отмена» (без лишнего чекбокса) | 400, 404, 503 (`OverviewOnly`) |
| POST | `/orphans/{type}/{id}/delete` | Form: `revision`, `action`; CSRF | HTML `orphan_confirm.html` в режиме исхода (`IsOutcome: true`: успех, предупреждение о уже отсутствующих файлах или ошибка ФС с `ProblemPaths` и сохранённой историей) | 400, 403 (CSRF), 404, 409, 500, 503 |

**Implementation Notes**
- Все маршруты строятся относительно настроенного `basePath` и регистрируются в `scenarioRoutes()` (автоматически закрыты `503` в режиме `OverviewOnly`).
- В шаблоне `orphans_list.html` карточки переупаковки с контентом на диске выделяются явным тегом «Переупаковка · контент на диске» и показывают `BaseDir` (Req 2.4).
- Кнопка действия на карточке строго соответствует `OrphanItem.Action`: «Удалить остатки и историю…», «Удалить переупаковку и историю…», «Удалить из истории…». Кнопки «Игнорировать» или «Перепривязать» отсутствуют (Req 3.5).

## Data Models

### Physical Data Model
Изменение в `internal/infra/db/migrations/001_init.up.sql` (до заморозки схемы по правилу проекта):
```sql
CREATE INDEX IF NOT EXISTS idx_anime_orphaned ON anime(orphaned) WHERE orphaned = 1;
```
Схема таблиц `kino`, `serial`, `anime` и `external_files` не меняется: колонка `orphaned BOOLEAN NOT NULL DEFAULT 0` и поля фактов завершения уже присутствуют.

### Domain Model
- `domain.RevisionTarget`: `{Key HistoryKey, TorrentHash string, Orphaned bool}` — минимальная проекция для сравнения в `Scan`.
- `domain.OrphanAction`:
  - `delete_artifacts` — для `serial`, `kino`, `anime (flat_rename)` при наличии хотя бы одного файла приложения на диске или ошибки инспекции пути;
  - `delete_remux` — для `anime (remux)` при наличии готовых файлов на диске или ошибки инспекции пути;
  - `delete_history_only` — для любого типа контента при подтверждённом отсутствии файлов приложения на диске.

## Error Handling

### Error Strategy
- **Сбои qBittorrent при сканировании** (`ErrOrphanScanQBAuthFailed`, `ErrOrphanScanQBUnavailable`): немедленный выход из `Scan` без мутации SQLite; при фоновом запуске — структурированный `slog.Warn` и сохранение текста причины в `LastError`; при ручном `POST /orphans/scan` — отображение понятного баннера ошибки на странице «Потеряшки» поверх неизменённого списка.
- **Конфликт ревизии или изменение состояния** (`ErrOrphanRevisionConflict`, `ErrOrphanNotOrphaned`, `ErrOrphanActionMismatch`): `HTTP 409` с предложением вернуться к списку потеряшек или открыть подтверждение повторно (без частичных мутаций).
- **Уже отсутствующие файлы на диске**: не считаются ошибкой; `CleanupAllowMismatch` фиксирует `HistoryStepAlreadyAbsent`, добавляется предупреждение `cleanup_path_absent`, запись истории удаляется, пользователю показывается исход с предупреждением и шагами (Req 4.1).
- **Ошибка файловой системы или выхода за область** (`ErrHistoryScopeConflict`, `ErrHistoryScopeOutsideRoot`, `ErrOrphanCleanupFailed` с `*domain.HistoryCleanupError`): удаление записи в SQLite не выполняется (`HistoryRemoved = false`), пользователю показывается причина, `ProblemPaths`, уже выполненные шаги и ссылка «Открыть подтверждение повторно» (Req 4.2).

### Monitoring
- Модульный JSON-логгер `slog.Logger` (`module=revision`) фиксирует: старт/остановку фонового сканера, итог каждого скана (`checked`, `marked_orphan`, `restored`), ошибки qBittorrent при скане и результаты/ошибки подтверждённых очисток с `key`, `action`, `history_removed`.

## Testing Strategy

### Unit Tests (`internal/usecase/revision`, `internal/domain`, `internal/infra/config`)
- `domain`: `BuildHistoryCleanupScopes` и `BuildRemuxCleanupScope` (покрытие артефактов, отказ при неразрешённом пути, сбор `PrivateDirs`/`SharedPaths`).
- `config`: валидация `data.orphan_scan_min` (`0` допустимо, `> 0` допустимо, `< 0` возвращает ошибку).
- `revision.Service` (скан): пометка отсутствующих хешей всех 4 видов (`serial`, `kino`, `anime flat_rename`, `anime remux`), автоматическое снятие `orphaned = 0` при возврате хеша, прерывание без мутаций при сетевой/auth ошибке qBittorrent, сериализация конкурентных вызовов `Scan` под `-race`, отключение фонового цикла при `intervalMin == 0`.
- `revision.Service` (инвентаризация и очистка): классификация трёх действий (остатки, переупаковка с контентом, только история), сохранение целевого действия при ошибке доступа к ФС, успешное удаление с предупреждением при уже отсутствующих файлах (Req 4.1), сохранение записи истории и возврат `ProblemPaths` при ошибке ФС (Req 4.2), защита от TOCTOU через `MutationGuard` и `HistoryRevision`.

### Integration Tests (`internal/infra/db`, `cmd/zamazka`)
- `db/orphan_revision_test.go`: выборка только опубликованных завершённых записей (исключение `applied = 0`, `processing`, `failed`, `remux_finalization_json IS NOT NULL`), транзакционное `ApplyOrphanStatusDiff`, `ListOrphanedCompleted` с `external_files`, проверка наличия индекса `idx_anime_orphaned`.
- `cmd/zamazka/orphan_revision_adapter_test.go`: маппинг `GetDownloads(ctx, "")`, пустой список, `*qbtypes.AuthError`, сетевая/HTTP ошибка.

### Web & E2E Tests (`internal/web`, `cmd/zamazka`)
- `internal/web/orphan_revision_test.go`: рендер списка (пустой, 4 вида карточек, маркировка переупаковки с `BaseDir`), `POST /orphans/scan` (успех и ошибка qBittorrent), 3 вида подтверждения, 3 вида исхода (успех, уже отсутствующие файлы, ошибка ФС с сохранённой историей), проверка `OverviewOnly` (`503`), проверка 4-пунктового нижнего меню на всех корневых экранах.
- `cmd/zamazka/orphan_revision_browser_test.go`: сквозной сценарий со сборкой зависимостей: переход в «Потеряшки» → ручной скан → подтверждённое удаление остатков без затрагивания медиафайлов в том же каталоге → проверка исчезновения из списка и из SQLite.
