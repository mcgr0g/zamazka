# Технический проект: apply-processing

## Overview

**Назначение:** Надёжное применение подтверждённого плана обогащения для фильмов, сериалов (включая простые аниме-раздачи) и сложных аниме с жёсткой границей между фазами анализа и применения (`ADR-001`), проверкой актуальности состава файлов по отпечатку снимка до первого побочного эффекта, режимом `DryRun`, сохранением результата в истории, отчётностью о частичных сбоях и проверкой неизменности плана и файлов при прямом повторе (`retry`).

**Пользователи:** Владелец медиатеки через серверный Web UI (`internal/web`) на телефоне и десктопе.

**Влияние на систему:** Вводит версионированный доменный контракт `InputSnapshot` и канонический отпечаток файлов во всех трёх сервисах анализа (`movieanalysis`, `seriesanalysis`, `animeanalysis`), создаёт чистый прикладной пакет `internal/usecase/applyprocessing` (единая точка проверки снимка, синхронного исполнения фильмов/сериалов и делегирования сложных аниме в `animeprocessing.Service`), расширяет `001_init.up.sql` и `db.Repository` хранением снимков/планов и их контрольной суммы, подключает в `internal/web` и `cmd/zamazka` экран результата применения `apply_result.html`, обработку `POST /analysis/apply` для фильмов и сериалов и обёртку проверки снимка для `type=anime` и `POST /anime/retry`.

### Goals

- Обеспечить обязательную проверку актуальности состава файлов загрузки в qBittorrent по `InputSnapshot` до первого побочного эффекта при обычном применении (`1.1–1.4`) и при прямом `retry` (`6.1–6.2`).
- Исполнять строго подтверждённые операции плана без пересчёта состава файлов, названий и пропусков (`2.1`), выполняя переименования и перевод категории для фильмов, сериалов, простых аниме и `flat_rename` (`2.2`) либо делегируя фоновую переупаковку `remux` в `animeprocessing` (`2.3`, `6.3`).
- Надёжно сохранять итоговые сведения плана и фактический `SavePath` (с учётом `AutoTMM`) в SQLite при завершении синхронного применения (`3.1`) и фиксировать запуск/завершение фоновой переупаковки (`3.2`).
- Предоставить прозрачную отчётность о частичном выполнении при сбоях на любом шаге (`4.1–4.3`), включая отдельный отказ записи истории после успешных изменений в qBittorrent (`4.4`).
- Поддержать безопасный режим `DryRun` с показом точных операций подтверждённого плана пользователю и структурным JSON-логированием без мутации qBittorrent, диска и истории (`5.1–5.2`).

### Non-Goals

- Разбор имён, подбор стратегий, разрешение конфликтов и ручное редактирование паттерна (`movie-analysis`, `series-analysis`, `anime-analysis`).
- Внутренняя механика `mkvmerge`, перекодировка субтитров, вложение шрифтов, проверка диска/inode, `.ignore` и тегирование `zamazano` (`anime-processing`).
- Автоматический откат уже выполненных переименований в qBittorrent при частичном сбое (за границами требований).
- Просмотр списка завершённых обогащений (`processing-history`), пост-действия (`post-actions`), потеряшки (`orphan-handling`), автоматическая перезагрузка (`redownload`) и внешний поиск (`external-lookup`).
- Доработка устаревшего пакета `internal/usecase/processor` (в сборке `cmd/zamazka` не используется).

## Boundary Commitments

### This Spec Owns

- Доменные контракты снимка входа, отпечатка и результата/ошибок применения (`internal/domain/snapshot.go`, `dto_apply_processing.go`, `errors_apply_processing.go`), а также расширение `MovieRenamePlan`, `SeriesRenamePlan`, `AnimeEnrichmentPlan` и сущностей `Kino`, `Serial`, `Anime`.
- Формирование `InputSnapshot` на выходе `movieanalysis`, `seriesanalysis`, `animeanalysis` без изменения их логики разбора и классификации.
- Единый прикладной оркестратор применения `internal/usecase/applyprocessing`: валидация `InputSnapshot` и `PlanDigest`, сверка отпечатка с qBittorrent, синхронное выполнение `MovieRenamePlan` и `SeriesRenamePlan`, режим `DryRun` с JSON-логированием через `slog`, трекинг выполненных шагов для частичных сбоев и делегирование `AnimeEnrichmentPlan` / `RetryAnimeRemux` в `AnimeProcessor`.
- Детализация выполненных шагов при сбое в `animeprocessing/flat_rename.go` (`*domain.ApplyPartialError`) и фиксация `PlanDigest` в `animeprocessing`.
- Расширение стартовой схемы `001_init.up.sql` (`plan_json`, `plan_digest`, `custom_pattern` для `kino`; `plan_json`, `plan_digest` для `serial`; `plan_digest` для `anime`) и методов `internal/infra/db`.
- Перенос подтверждённого плана со снимком через Web UI (включая отказ от повторного вызова `AnalyzeAnime` на `POST /analysis/apply`), экран `apply_result.html` для фильмов и сериалов, обновление `anime_result.html` для частичных сбоев и несовпадения отпечатка и подключение в `cmd/zamazka`.

### Out of Boundary

- Изменение алгоритмов парсинга в `internal/mediaparse` и эвристик разрешения конфликтов в `*analysis`.
- Переписывание логики `flat_rename`, `remux`, `MKVChecker`, `DiskChecker` и `MKVMergeRunner` в `internal/usecase/animeprocessing` и `internal/infra/remuxer`.
- Создание файлов `.ignore` для `SkippedFiles` фильмов и сериалов (изоляция подкаталогов через `.ignore` относится исключительно к `anime-processing`).
- Автоматическое применение при перезагрузках (`redownload`), экраны истории (`processing-history`), пост-действий (`post-actions`) и очистки потеряшек (`orphan-handling`).
- Редактирование `internal/usecase/processor`.

### Allowed Dependencies

Направление зависимостей следует правилам слоёв из `docs/steering/structure.md`:

- `internal/domain` — только стандартная библиотека Go (`crypto/sha256`, `encoding/binary`, `encoding/hex`, `errors`, `fmt`, `path`, `sort`, `strings`, `time`).
- `internal/usecase/movieanalysis`, `internal/usecase/seriesanalysis`, `internal/usecase/animeanalysis` — `internal/domain`, `internal/mediaparse` и stdlib; не импортируют `applyprocessing`.
- `internal/usecase/applyprocessing` — только `internal/domain` и stdlib; объявляет минимальные потребительские интерфейсы `TorrentClient`, `HistoryStore` и `AnimeProcessor`; не импортирует `internal/usecase/animeprocessing`, `internal/mediaparse`, `internal/infra/*` и `internal/usecase/processor`.
- `internal/usecase/animeprocessing` — только `internal/domain` и stdlib; использует `*domain.ApplyPartialError` и `domain.ComputePlanDigest` без зависимости от `applyprocessing`.
- `internal/infra/db` и `internal/infra/qbittorrent` — зависят от `internal/domain` и локальных инфраструктурных пакетов; реализуют контракты `applyprocessing` неявно.
- `internal/web` — зависит от `internal/domain`, `internal/usecase/environment`, `internal/usecase/downloads` и stdlib; объявляет минимальный интерфейс `ApplyProcessingService`.
- `cmd/zamazka` — связывает адаптер qBittorrent (`qbApplyAdapter`), `db.Repository`, `animeprocessing.Service` и `applyprocessing.Service` с `web.Dependencies`.

### Revalidation Triggers

- Изменение формата или версии `InputSnapshot` (`InputSnapshotVersion`) либо алгоритма `ComputeFilesFingerprint` требует ревалидации всех трёх пакетов анализа и `applyprocessing`.
- Добавление полей в `MovieRenamePlan`, `SeriesRenamePlan` или `AnimeEnrichmentPlan` требует проверки скрытых полей HTML-форм и `DryRun` round-trip в `internal/web`.
- Потребители `plan_json` / `plan_digest` / `custom_pattern` в `processing-history`, `post-actions`, `redownload` и `orphan-handling` должны опираться на обновлённый `docs/system/data-model.md`.

## Architecture

### Existing Architecture Analysis

- **Анализ (`movieanalysis`, `seriesanalysis`, `animeanalysis`):** строят планы без `InputSnapshot`; в `MovieRenamePlan` отсутствуют `Title`, `Year`, `Mode`, `MatchedPattern`, `DetectedParts`, а в `SeriesRenamePlan` — `Season`, `Mode`, `DetectedParts`.
- **Обработка аниме (`animeprocessing`):** полностью закрывает `flat_rename`, фоновый `remux` и `retry` по `anime_remux_episodes`, но не проверяет `InputSnapshot`, не сверяет целостность `plan_json` при `retry` и не возвращает перечень частично выполненных шагов при сбое в `flat_rename`.
- **Веб-слой (`internal/web`):** для `kino` и `serial` уже восстанавливает план из POST-формы без обращения к qBittorrent (возвращая `501`, когда хендлер не задан), но для `anime` повторно вызывает `AnalyzeAnime` на `POST /analysis/apply`, что нарушает границу `ADR-001`.
- **Точка сборки (`cmd/zamazka`):** уже собирает `db.Repository`, `downloads`, `*analysis` и `animeprocessing`, но не подключает применение фильмов и сериалов.

### Architecture Pattern & Boundary Map

Применяется слоистая архитектура с инверсией зависимостей через минимальные потребительские интерфейсы на стороне `internal/usecase/applyprocessing` и `internal/web`. `applyprocessing.Service` выступает единым шлюзом подтверждённого применения для всех трёх типов контента.

```mermaid
flowchart LR
    Browser[Браузер] --> Web[Веб слой internal web]
    Web --> ApplyIfc[Интерфейс ApplyProcessingService]
    ApplySvc[Сервис applyprocessing] -.-> ApplyIfc
    ApplySvc --> QBitPort[Интерфейс TorrentClient]
    ApplySvc --> HistPort[Интерфейс HistoryStore]
    ApplySvc --> AnimePort[Интерфейс AnimeProcessor]
    AnimeSvc[Сервис animeprocessing] -.-> AnimePort
    Wiring[Точка сборки cmd zamazka] --> Web
    Wiring --> ApplySvc
    Wiring --> AnimeSvc
    Wiring --> QBitAdapter[Адаптер qbApplyAdapter]
    Wiring --> DBRepo[Репозиторий db Repository]
    QBitAdapter -.-> QBitPort
    QBitAdapter --> QBitV3[Клиент qbittorrent v3]
    DBRepo -.-> HistPort
    DBRepo --> SQLiteDB[База zamazka db]
```

**Ключевые архитектурные решения:**

- **Единый оркестратор `applyprocessing` без кросс-импортов в `usecase`:** синхронное применение фильмов, сериалов и простых аниме объединено в одном пакете, а сложное аниме и `retry` делегируются в `animeprocessing.Service` через потребительский интерфейс `AnimeProcessor`.
- **Stateless перенос снимка и плана через HTML-формы:** для фильмов и сериалов формы анализа и `DryRun` передают `snapshot_json` вместе с полями плана; для аниме формы анализа и `DryRun` передают `plan_json`, а `handleAnimeApplyPost` при подключённом `ApplyProcessing` декодирует подтверждённый `AnimeEnrichmentPlan` без повторного вызова `AnalyzeAnime`.
- **Единая модель частичного сбоя `*domain.ApplyPartialError`:** как синхронное применение в `applyprocessing`, так и `flat_rename` в `animeprocessing` фиксируют каждый выполненный внешний шаг и при ошибке возвращают структурированный отчёт с шагом сбоя и признаком `ExternalSucceeded` для отдельной диагностики отказа записи в историю (`4.4`).

### Technology Stack

| Слой | Выбор / Версия | Роль в функции | Примечания |
|---|---|---|---|
| Домен и отпечатки | Go 1.25.7 (`internal/domain`) | `InputSnapshot`, `ComputeFilesFingerprint` (SHA-256), `ComputePlanDigest`, `ApplyPartialError` | Только stdlib |
| Прикладной слой | `internal/usecase/applyprocessing` | Проверка снимка, синхронное переименование, `DryRun`, `AutoTMM` ожидание, обёртка `AnimeProcessor` | Только `internal/domain` и stdlib |
| Логирование | `log/slog` | Структурное JSON-логирование планов `DryRun` и аудита применения | Без вывода секретов |
| Клиент торрентов | `internal/infra/qbittorrent/v3` | `GetDownloads`, `GetFiles`, `GetCategories`, `RenameFile`, `SetCategory` | Используются существующие методы `types.Client` |
| Хранилище | SQLite `modernc.org/sqlite` (`internal/infra/db`) | Сохранение `Kino`, `Serial`, `Anime` с `plan_json`, `plan_digest`, `custom_pattern`, фактическим `save_path` | Встраивается в `001_init.up.sql` |
| Web UI | Go `net/http`, `html/template`, Bulma 1.0.4 | Экраны результата `apply_result.html` и `anime_result.html`, `POST /analysis/apply`, `POST /anime/retry` | Серверный HTML по `ADR-002` |

## File Structure Plan

### Directory Structure

```text
internal/
├── domain/
│   ├── snapshot.go                     # InputSnapshot, InputSnapshotFile, BuildInputSnapshot, ComputeFilesFingerprint, ComputePlanDigest
│   ├── dto_apply_processing.go         # Запросы, результаты, операции и состояния синхронного применения
│   └── errors_apply_processing.go      # Sentinel-ошибки и структура частичного сбоя ApplyPartialError
├── usecase/
│   └── applyprocessing/
│       ├── interface.go                # Потребительские интерфейсы TorrentClient, HistoryStore, AnimeProcessor, Options
│       ├── service.go                  # Service, ApplyMovie, ApplySeries, ApplyAnime, RetryAnimeRemux, валидация снимка/дайджеста
│       ├── sync_apply.go               # Общий конвейер переименования, SetCategory, AutoTMM, JSON-лог DryRun, SaveKino/SaveSerial
│       └── service_test.go             # Unit-тесты сценариев 1.1–6.3 для кино, сериалов и обёртывания аниме
└── web/
    ├── apply_processing.go             # Исполнение ApplyMovie/ApplySeries/ApplyAnime/Retry, маппинг ошибок и частичных сбоев
    ├── apply_processing_test.go        # httptest + goquery тесты DryRun, Apply, mismatch, partial failure, history failure
    └── templates/
        └── apply_result.html           # Вложенный экран результата применения для фильмов и сериалов
cmd/zamazka/
├── apply_processing_adapter.go         # Адаптер qbtypes.Client -> applyprocessing.TorrentClient
└── apply_processing_adapter_test.go    # Unit-тесты адаптера (файлы, категории, маппинг ошибок qBittorrent)
```

### Modified Files

- `internal/domain/entity.go` — добавление `CustomPattern`, `PlanJSON`, `PlanDigest` в `Kino`, `PlanJSON`, `PlanDigest` в `Serial`, `PlanDigest` в `Anime`.
- `internal/domain/dto_movie_analysis.go` — расширение `MovieRenamePlan` полями `Title`, `Year`, `Mode`, `MatchedPattern`, `DetectedParts`, `Snapshot`.
- `internal/domain/dto_series_analysis.go` — расширение `SeriesRenamePlan` полями `Season`, `Mode`, `DetectedParts`, `Snapshot`.
- `internal/domain/dto_anime_analysis.go` — расширение `AnimeEnrichmentPlan` полями `Mode`, `Snapshot`.
- `internal/usecase/movieanalysis/service.go`, `service_test.go` — заполнение `InputSnapshot` и расширенных полей `MovieRenamePlan`.
- `internal/usecase/seriesanalysis/service.go`, `service_test.go` — заполнение `InputSnapshot` и расширенных полей `SeriesRenamePlan`.
- `internal/usecase/animeanalysis/service.go`, `service_test.go` — заполнение `Mode` и `InputSnapshot` в `AnimeEnrichmentPlan`.
- `internal/usecase/animeprocessing/flat_rename.go`, `remux.go`, `service_test.go` — учёт `plan.Mode`, вычисление и запись `PlanDigest`, возврат `*domain.ApplyPartialError` при частичном сбое или отказе записи истории в `flat_rename`.
- `internal/infra/db/migrations/001_init.up.sql`, `internal/infra/db/repository.go`, `db_test.go`, `docs/system/data-model.md` — добавление столбцов `custom_pattern` (`kino`), `plan_json` (`kino`, `serial`), `plan_digest` (`kino`, `serial`, `anime`) и обновление SQL-запросов `Repository`.
- `internal/web/handler.go`, `movie_analysis.go`, `series_analysis.go`, `anime_analysis.go`, `anime_processing.go`, `downloads.go`, `templates/movie_analysis.html`, `templates/series_analysis.html`, `templates/anime_analysis.html`, `templates/anime_result.html` и связанные `*_test.go` — добавление `ApplyProcessing` в `Dependencies`, передача `snapshot_json`/`plan_json` в формах анализа и `DryRun`, отказ от повторного `AnalyzeAnime` при подтверждении плана с `plan_json`, рендер `apply_result.html` и частичных ошибок/несовпадения снимка в `anime_result.html`.
- `cmd/zamazka/main.go`, `main_test.go` — инициализация `applyprocessing.Service` (с передачей `animeProcessingSvc` как `AnimeProcessor`), подключение в `web.Dependencies` и обновление тестовых стабов `Seed`/mock qBittorrent для прямого `retry`.

## System Flows

### Анализ, DryRun и применение с проверкой `InputSnapshot`

```mermaid
sequenceDiagram
    participant U as Пользователь
    participant W as WebHandler
    participant An as AnalysisService
    participant Ap as ApplyService
    participant Q as qBittorrent
    participant H as HistoryStore

    U->>W: Открыть или пересчитать анализ
    W->>An: AnalyzeMovie или Series или Anime
    An->>Q: GetDownload и GetFiles
    An-->>W: AnalysisResult и Plan с InputSnapshot
    W-->>U: Форма плана со снимком и кнопками DryRun и Применить

    U->>W: POST /analysis/apply dry_run 1
    W->>Ap: Apply с Plan и DryRun true
    Ap->>Q: GetDownload для путей
    Ap-->>W: Результат DryRun и JSON лог
    W-->>U: Экран результата DryRun со скрытым планом и снимком

    U->>W: POST /analysis/apply dry_run 0
    W->>Ap: Apply с тем же Plan и DryRun false
    Ap->>Q: GetDownload и GetFiles
    alt Отпечаток файлов не совпал или загрузка не найдена
        Ap-->>W: ErrApplySnapshotMismatch или ErrApplyDownloadNotFound
        W-->>U: Остановка до мутаций и ссылка Повторить анализ
    else Отпечаток совпал
        Ap->>Q: RenameFile по плану и SetCategory или делегирование в AnimeProcessor
        Ap->>H: SaveKino или SaveSerial или SaveAnime
        Ap-->>W: ApplyResult State completed или started
        W-->>U: Экран результата Готово или Переупаковка в фоне
    end
```

Проверка отпечатка в `DryRun` не блокирует предпросмотр (`1.1` задаёт сверку отпечатка для обычного режима без `DryRun`), однако переход из `DryRun` к реальному применению сохраняет исходный `InputSnapshot` из фазы анализа и блокирует запуск при любом изменении файлов между анализом и финальным подтверждением.

### Прямой повтор (`retry`) сбойной переупаковки

```mermaid
sequenceDiagram
    participant U as Пользователь
    participant W as WebHandler
    participant Ap as ApplyService
    participant H as HistoryStore
    participant Q as qBittorrent
    participant P as AnimeProcessor

    U->>W: POST /anime/retry с hash
    W->>Ap: RetryAnimeRemux hash
    Ap->>H: GetAnimeByHash hash
    Ap->>Ap: Сверка PlanDigest с PlanJSON и валидация Snapshot
    alt План отсутствует или повреждён
        Ap-->>W: ErrAnimeProcNoRetryPlan или ErrApplyPlanCorrupted
        W-->>U: Ошибка и ссылка Повторить анализ
    else План целостен
        Ap->>Q: GetDownload и GetFiles
        alt Файлы изменились или торрент не найден
            Ap-->>W: ErrApplySnapshotMismatch или ErrApplyDownloadNotFound
            W-->>U: Остановка до запуска remux и ссылка Повторить анализ
        else Отпечаток совпал
            Ap->>P: RetryAnimeRemux hash
            P-->>W: AnimeProcessResult State started
            W-->>U: HTTP 202 Переупаковка запущена в фоне
        end
    end
```

### Частичное выполнение и отказ сохранения истории

```mermaid
flowchart TD
    Start[Проверка отпечатка пройдена] --> Renames[Цикл RenameFile по плану]
    Renames -->|Ошибка переименования| AbortPartial[Прервать оставшиеся шаги без записи истории]
    Renames -->|Все переименования ок| SetCat[SetCategory в целевую категорию]
    SetCat -->|Ошибка смены категории| AbortPartial
    SetCat -->|Категория обновлена| AutoTMM{Включён AutoTMM}
    AutoTMM -->|Да| WaitMove[Ожидание переноса и нового SavePath]
    WaitMove -->|Ошибка или таймаут| AbortPartial
    WaitMove -->|Перенос завершён| SaveHist[Запись в HistoryStore]
    AutoTMM -->|Нет| SaveHist
    SaveHist -->|Ошибка SQLite| ReportHistErr[ApplyPartialError с ExternalSucceeded true]
    SaveHist -->|Успех| Done[ApplyResult State completed]
    AbortPartial --> ReportPartial[ApplyPartialError со списком выполненных и невыполненных шагов]
```

## Requirements Traceability

| Requirement | Summary | Components | Interfaces | Flows |
|---|---|---|---|---|
| 1.1 | Получение файлов из qBittorrent и сверка отпечатка до мутаций при обычном применении | `SnapshotContract`, `ApplyProcessingService` | `BuildInputSnapshot`, `ComputeFilesFingerprint`, `TorrentClient.GetFiles` | Анализ, DryRun и применение |
| 1.2 | Остановка до первого изменения и предложение повторить анализ при расхождении отпечатка | `ApplyProcessingService`, `WebResultUI` | `ErrApplySnapshotMismatch` | Анализ, DryRun и применение |
| 1.3 | Остановка до изменений ФС/истории при недоступности qBittorrent или отсутствии загрузки | `ApplyProcessingService`, `QBApplyAdapter`, `WebResultUI` | `ErrApplyQBittorrentUnavailable`, `ErrApplyDownloadNotFound` | Анализ, DryRun и применение |
| 1.4 | Запрет переименований, смены категории, тегов, переупаковки и записи успеха при блокировке | `ApplyProcessingService` | `ApplyMovie`, `ApplySeries`, `ApplyAnime` | Анализ, DryRun и применение |
| 2.1 | Исполнение строго подтверждённого плана без пересчёта состава файлов, названий и пропусков | `WebApplyHandlers`, `ApplyProcessingService` | `MovieRenamePlan`, `SeriesRenamePlan`, `AnimeEnrichmentPlan` | Анализ, DryRun и применение |
| 2.2 | Выполнение переименований и смены категории для кино, сериалов, простых аниме и `flat-rename` | `ApplyProcessingService`, `AnimeProcessing` | `TorrentClient.RenameFile`, `TorrentClient.SetCategory`, `AnimeProcessor.ProcessAnime` | Анализ, DryRun и применение |
| 2.3 | Делегирование `remux` в фоновую переупаковку без смены категории исходной загрузки | `ApplyProcessingService`, `AnimeProcessing` | `AnimeProcessor.ProcessAnime` | Анализ, DryRun и применение |
| 3.1 | Сохранение завершённой записи истории с актуальным планом и `SavePath` после синхронного применения | `ApplyProcessingService`, `HistoryRepository`, `AnimeProcessing` | `HistoryStore.SaveKino`, `HistoryStore.SaveSerial`, `SaveAnime` | Анализ, DryRun и применение |
| 3.2 | Фиксация запуска `remux` в истории и переход в завершённое состояние после фона | `ApplyProcessingService`, `AnimeProcessing`, `HistoryRepository` | `AnimeProcessor.ProcessAnime`, `UpdateAnimeProcessingStatus` | Анализ, DryRun и применение |
| 4.1 | Прерывание оставшихся шагов и сообщение об ошибке без объявления успеха при любом сбое | `ApplyProcessingService`, `AnimeProcessing`, `WebResultUI` | `ApplyPartialError`, `ErrApplyPartialExecution` | Частичное выполнение |
| 4.2 | Отображение фактически выполненных действий и шага сбоя при частичном выполнении | `ApplyProcessingService`, `AnimeProcessing`, `WebResultUI` | `ApplyPartialError.ExecutedSteps`, `FailedStepLabel`, `RemainingSteps` | Частичное выполнение |
| 4.3 | Запрет записи статуса успешно завершённого обогащения при сбое qBittorrent или запуска `remux` | `ApplyProcessingService`, `AnimeProcessing` | `SaveKino`, `SaveSerial`, `SaveAnime` | Частичное выполнение |
| 4.4 | Отдельное сообщение об ошибке сохранения истории и показ изменений qBittorrent при сбое БД после qBittorrent | `ApplyProcessingService`, `AnimeProcessing`, `WebResultUI` | `ErrApplyHistorySaveFailed`, `ApplyPartialError.ExternalSucceeded` | Частичное выполнение |
| 5.1 | Показ точных планируемых операций в `DryRun` (имена, расположения, категория или стратегия аниме) | `ApplyProcessingService`, `WebResultUI` | `ApplyResult`, `AnimeProcessResult` | Анализ, DryRun и применение |
| 5.2 | Полное отсутствие мутаций qBittorrent, диска и истории в режиме `DryRun` | `ApplyProcessingService`, `AnimeProcessing` | `ApplyMovie`, `ApplySeries`, `ApplyAnime` | Анализ, DryRun и применение |
| 6.1 | Проверка отпечатка файлов в qBittorrent и неизменности сохранённого плана при прямом `retry` | `ApplyProcessingService`, `HistoryRepository`, `SnapshotContract` | `RetryAnimeRemux`, `ComputePlanDigest`, `ComputeFilesFingerprint` | Прямой retry |
| 6.2 | Остановка прямого `retry` до мутаций при расхождении отпечатка/плана или отсутствии загрузки | `ApplyProcessingService`, `WebResultUI` | `ErrApplySnapshotMismatch`, `ErrApplyPlanCorrupted`, `ErrApplyDownloadNotFound` | Прямой retry |
| 6.3 | Передача сведений о завершённых эпизодах для поэпизодной проверки и продолжения при `retry` и повторном анализе | `ApplyProcessingService`, `AnimeProcessing` | `AnimeProcessor.RetryAnimeRemux`, `AnimeProcessor.ProcessAnime`, `GetIncompleteRemux` | Прямой retry |

## Components and Interfaces

| Component | Domain / Layer | Intent | Req Coverage | Key Dependencies | Contracts |
|---|---|---|---|---|---|
| `SnapshotContract` | `internal/domain` | Версионированный `InputSnapshot`, канонический отпечаток файлов и дайджест плана | 1.1, 1.2, 6.1, 6.2 | Go stdlib (P0) | State |
| `AnalysisSnapshotProducers` | `internal/usecase/*analysis` | Заполнение `InputSnapshot` и недостающих полей планов без побочных эффектов | 1.1, 2.1, 3.1 | `domain` (P0), `mediaparse` (P0) | Service |
| `ApplyProcessingService` | `internal/usecase/applyprocessing` | Проверка снимка/дайджеста, синхронное применение кино/сериалов, `DryRun`, частичный отчёт, шлюз для аниме | 1.1–6.3 | `TorrentClient` (P0), `HistoryStore` (P0), `AnimeProcessor` (P0) | Service |
| `AnimeProcessingIntegration` | `internal/usecase/animeprocessing` | Запись `PlanDigest`, учёт `plan.Mode`, возврат `*domain.ApplyPartialError` из `flat_rename` | 2.2, 2.3, 3.1, 3.2, 4.1–4.4, 6.1, 6.3 | `domain` (P0), `HistoryStore` (P0), `TorrentClient` (P0) | Service |
| `HistoryRepository` | `internal/infra/db` | Хранение `plan_json`, `plan_digest`, `custom_pattern` для кино, сериалов и аниме | 3.1, 3.2, 4.3, 4.4, 6.1 | `modernc.org/sqlite` (P0) | State |
| `QBApplyAdapter` | `cmd/zamazka` | Маппинг `qbtypes.Client` в `applyprocessing.TorrentClient` и типизированных ошибок | 1.1, 1.3, 2.2, 4.1, 6.1, 6.2 | `qbtypes.Client` (P0) | Service |
| `WebApplyAndResultUI` | `internal/web` | Передача снимка/плана в формах анализа и `DryRun`, маршрутизация `apply`/`retry`, рендер `apply_result.html` и `anime_result.html` | 1.2–1.4, 2.1, 4.1–4.4, 5.1, 5.2, 6.2 | `ApplyProcessingService` (P0) | API |

### Домен и анализ (`internal/domain`, `internal/usecase/*analysis`)

#### `SnapshotContract` (`internal/domain`)

| Field | Detail |
|---|---|
| Intent | Единая модель снимка входа `InputSnapshot`, отпечатка файлов, дайджеста плана и частичных ошибок |
| Requirements | 1.1, 1.2, 2.1, 4.1, 4.2, 4.4, 6.1, 6.2 |

**Responsibilities & Constraints**
- Нормализует относительные пути (`\` -> `/`, удаление ведущих `/`, `path.Clean`) и сортирует файлы канонически по `(Path, Size, Kind)`.
- Вычисляет криптографически устойчивый `FilesFingerprint` (SHA-256 с 4-байтным префиксом длины полей) строго по `(Version, TorrentHash, отсортированные (NormalizedPath, Size))`, чтобы проверка на фазе `Apply` по данным qBittorrent не зависела от `mediaparse`.
- Вычисляет `PlanDigest` (SHA-256 от сериализованного `plan_json`) и проверяет внутреннюю согласованность `InputSnapshot`.

**Dependencies**
- External: стандартная библиотека Go — `crypto/sha256`, `encoding/binary`, `encoding/hex`, `path`, `sort` (P0).

**Contracts**: State [x]

```go
package domain

const InputSnapshotVersion = 1

type InputSnapshotFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Kind string `json:"kind,omitempty"`
}

type InputSnapshot struct {
	Version          int                 `json:"version"`
	TorrentHash      string              `json:"torrent_hash"`
	Files            []InputSnapshotFile `json:"files"`
	ParserVersion    string              `json:"parser_version"`
	ConfigVersion    string              `json:"config_version"`
	FilesFingerprint string              `json:"files_fingerprint"`
}

func NormalizeSnapshotPath(raw string) string
func BuildInputSnapshot(torrentHash string, files []InputSnapshotFile, parserVersion, configVersion string) InputSnapshot
func ComputeFilesFingerprint(version int, torrentHash string, files []InputSnapshotFile) string
func ValidateInputSnapshot(snap *InputSnapshot, expectedHash string) error
func ComputePlanDigest(planJSON []byte) string
```

#### `AnalysisSnapshotProducers` (`movieanalysis`, `seriesanalysis`, `animeanalysis`)

| Field | Detail |
|---|---|
| Intent | Формирование `InputSnapshot` и заполнение метаданных планов на выходе анализа |
| Requirements | 1.1, 2.1, 3.1 |

**Responsibilities & Constraints**
- Каждая функция анализа (`AnalyzeMovie`, `AnalyzeSeries`, `AnalyzeAnime`) при построении плана формирует `InputSnapshot` с нормализованным списком всех файлов раздачи, их классифицированными `Kind` (по результатам `mediaparse`) и `ConfigVersion` (отпечатком активных правил/расширений парсера).
- `movieanalysis`: заполняет в `MovieRenamePlan` поля `Title`, `Year`, `Mode` (`auto`/`manual`), `MatchedPattern`, `DetectedParts` (имя исходного файла или ключевой суффикс для `redownload`) и `Snapshot`.
- `seriesanalysis`: заполняет в `SeriesRenamePlan` поля `Season`, `Mode` (`auto`/`manual`), `DetectedParts` (коды эпизодов `E01`..`EXX`) и `Snapshot`.
- `animeanalysis`: заполняет в `AnimeEnrichmentPlan` поля `Mode` (`auto`/`manual`) и `Snapshot`.

**Dependencies**
- Outbound: `domain.BuildInputSnapshot` — построение снимка (P0).

**Contracts**: Service [x]

- Preconditions: `TorrentDownload` и `[]TorrentFile` успешно прочитаны из qBittorrent; план доступен (`Plan != nil`).
- Postconditions: `Plan.Snapshot.Version == domain.InputSnapshotVersion` и `Plan.Snapshot.FilesFingerprint != ""`.
- Invariants: побочные эффекты в qBittorrent, ФС и SQLite отсутствуют.

### Прикладной слой (`internal/usecase/applyprocessing`, `internal/usecase/animeprocessing`)

#### `ApplyProcessingService` (`internal/usecase/applyprocessing`)

| Field | Detail |
|---|---|
| Intent | Единый прикладной сервис проверки `InputSnapshot`, синхронного применения и делегирования аниме |
| Requirements | 1.1, 1.2, 1.3, 1.4, 2.1, 2.2, 2.3, 3.1, 3.2, 4.1, 4.2, 4.3, 4.4, 5.1, 5.2, 6.1, 6.2, 6.3 |

**Responsibilities & Constraints**
- До первого побочного эффекта в обычном режиме (`!DryRun`) проверяет валидность плана и `InputSnapshot`, доступность qBittorrent, наличие загрузки и точное совпадение `ComputeFilesFingerprint` по актуальным файлам из qBittorrent.
- Выполняет строго переданный набор операций `Changes` без повторного разбора или пересчёта `SkippedFiles`.
- При `DryRun == true` не вызывает мутирующие методы `TorrentClient`, `HistoryStore` и `AnimeProcessor` (для аниме передаёт `DryRun: true` и `verify == nil` в `AnimeProcessor.ProcessAnimeWithVerifier`), формирует такой же перечень операций и пишет структурированный JSON-план в `slog.Logger`.
- Для синхронного применения (`ApplyMovie`, `ApplySeries`) учитывает `AutoTMM`: до переименований запрашивает путь целевой категории `GetCategorySavePath`, выполняет `RenameFile` по очереди, вызывает `SetCategory`, при `AutoTMM == true` и отличающемся пути категории ожидает завершения переноса `State != "moving"` с обновлением фактического `SavePath`, после чего сохраняет запись в `HistoryStore` с `PlanJSON` и `PlanDigest`.
- При ошибке на любом этапе немедленно прерывает оставшиеся шаги, не вызывает `SaveKino`/`SaveSerial` при сбое qBittorrent и возвращает `*domain.ApplyPartialError`, если хотя бы один внешний шаг выполнен или внешние шаги завершились успешно, но отказало сохранение истории (`4.4`).
- Для `RetryAnimeRemux` делегирует проверку подготовленной стадии, чтение `Anime` из истории и пересборку в `AnimeProcessor.RetryAnimeRemuxWithVerifier` под единым захватом `MutationGuard`, передавая callback `verifyRetryAnimePlan` для сверки `PlanDigest`, `plan.Snapshot` и `Snapshot.FilesFingerprint` с актуальными файлами qBittorrent до старта пересборки (`6.1–6.2`).

**Dependencies**
- Outbound: `TorrentClient` — чтение загрузки/файлов/категорий, переименование и смена категории (P0).
- Outbound: `HistoryStore` — публикация завершённых `Kino`/`Serial` (P0).
- Outbound: `AnimeProcessor` — делегирование `ProcessAnimeWithVerifier` и `RetryAnimeRemuxWithVerifier` (P0).

**Contracts**: Service [x]

```go
package applyprocessing

type TorrentDownload struct {
	Hash     string
	Name     string
	Category string
	SavePath string
	State    string
	AutoTMM  bool
}

type TorrentFile struct {
	Name string
	Size int64
}

type TorrentClient interface {
	GetDownload(ctx context.Context, hash string) (TorrentDownload, error)
	GetFiles(ctx context.Context, hash string) ([]TorrentFile, error)
	GetCategorySavePath(ctx context.Context, category string) (string, error)
	RenameFile(ctx context.Context, hash, oldPath, newPath string) error
	SetCategory(ctx context.Context, hash, category string) error
}

type HistoryStore interface {
	SaveCompletedKino(ctx context.Context, row *domain.Kino, fact *domain.EnrichmentFact) (domain.HistoryKey, error)
	SaveCompletedSerial(ctx context.Context, row *domain.Serial, fact *domain.EnrichmentFact) (domain.HistoryKey, error)
}

type AnimeProcessor interface {
	ProcessAnimeWithVerifier(
		ctx context.Context,
		req domain.AnimeProcessRequest,
		verify func(ctx context.Context) error,
	) (domain.AnimeProcessResult, error)
	RetryAnimeRemuxWithVerifier(
		ctx context.Context,
		hash string,
		verifyPlan func(ctx context.Context, anime *domain.Anime) error,
	) (domain.AnimeProcessResult, error)
}

type Options struct {
	MoviePendingCategory   string
	MovieEnrichedCategory  string
	SeriesPendingCategory  string
	SeriesEnrichedCategory string
	MoveWaitTimeout        time.Duration
	MovePollInterval       time.Duration
}

func NewService(torrents TorrentClient, history HistoryStore, anime AnimeProcessor, opts Options, log *slog.Logger) *Service
func (s *Service) ApplyMovie(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error)
func (s *Service) ApplySeries(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error)
func (s *Service) ApplyAnime(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error)
func (s *Service) RetryAnimeRemux(ctx context.Context, hash string) (domain.AnimeProcessResult, error)
```

- **Preconditions:**
  - `req != nil`, `TorrentHash != ""`, для кино и сериалов `len(Changes) > 0`; для `DryRun == false` обязателен валидный `InputSnapshot`.
  - Для `ApplyMovie`/`ApplySeries` при `!DryRun`: настроены `MovieEnrichedCategory` / `SeriesEnrichedCategory`.
- **Postconditions:**
  - При `DryRun == true` внешние системы и SQLite не изменены; возвращается `State == domain.ApplyStateDryRun`.
  - При успешном синхронном применении все переименования выполнены, категория переведена в целевую, запись сохранена в SQLite с `Applied == true`, фактическим `SavePath`, `PlanJSON` и `PlanDigest`.
- **Invariants:**
  - Наличие `SourcePath == TargetPath` в `Changes` пропускается без лишнего вызова `RenameFile`, но отображается как планируемая/проверенная операция без мутации.
  - Запись `Applied = true` не выполняется до успешного завершения всех внешних шагов.

#### `AnimeProcessingIntegration` (`internal/usecase/animeprocessing`)

| Field | Detail |
|---|---|
| Intent | Сохранение `PlanDigest` и `Mode` в истории аниме и отчётность о частичном выполнении `flat_rename` |
| Requirements | 2.2, 2.3, 3.1, 3.2, 4.1, 4.2, 4.3, 4.4, 6.1, 6.3 |

**Responsibilities & Constraints**
- В `saveFlatRenameHistory` и `saveRemuxStartHistory` записывает `Mode` из `plan.Mode` (по умолчанию `auto`) и `PlanDigest: domain.ComputePlanDigest(planBytes)`.
- В `executeFlatRename` / `applyFlatRenameChanges` отслеживает каждый выполненный шаг (`rename`, `set_category`, `wait_move`, `write_ignore`, `save_history`). При ошибке возвращает `*domain.ApplyPartialError`, оборачивая исходную причину (и `ErrApplyHistorySaveFailed`, если все операции qBittorrent и `.ignore` завершились успешно, но отказала запись в БД).
- Поэпизодное восстановление и проверка `MKVChecker` в `startRemux` и `RetryAnimeRemux` остаются без изменений.

**Implementation Notes**
- Integration: существующие вызовы `animeprocessing.Service.ProcessAnime` и `RetryAnimeRemux` сохраняют прежние сигнатуры; новые поля `ApplyPartialError` извлекаются через `errors.As`.
- Risks: в `saveFlatRenameHistory` очистка `DeleteRemuxEpisodes` и `ReplaceExternalArtifacts` выполняются после `SaveAnime`; ошибка любого из этих вызовов истории после успешных операций в qBittorrent маркируется `ExternalSucceeded = true`.

### Хранилище и инфраструктура (`internal/infra/db`, `cmd/zamazka`)

#### `HistoryRepository` (`internal/infra/db`)

| Field | Detail |
|---|---|
| Intent | Персистентность `custom_pattern`, `plan_json` и `plan_digest` в SQLite-репозитории |
| Requirements | 3.1, 3.2, 4.3, 4.4, 6.1 |

**Responsibilities & Constraints**
- Расширяет `001_init.up.sql` (по правилу pre-release миграций) столбцами `custom_pattern`, `plan_json`, `plan_digest` в `kino`, `plan_json`, `plan_digest` в `serial` и `plan_digest` в `anime` со значением `NOT NULL DEFAULT ''`.
- Обновляет `GetKinoByHash`, `FindKinoByPath`, `SaveKino`, `GetSerialByHash`, `FindSerialByPath`, `SaveSerial`, `GetAnimeByHash`, `FindAnimeByPath`, `SaveAnime` для чтения и записи новых полей с безопасным `sql.NullString` там, где существующие поля допускают `NULL`.

**Dependencies**
- External: `modernc.org/sqlite` — встроенный SQLite-драйвер (P0).

**Contracts**: State [x]

- Согласован с обновлённым `docs/system/data-model.md`.

#### `QBApplyAdapter` (`cmd/zamazka`)

| Field | Detail |
|---|---|
| Intent | Адаптация `qbtypes.Client` к минимальному контракту `applyprocessing.TorrentClient` |
| Requirements | 1.1, 1.3, 2.2, 4.1, 6.1, 6.2 |

**Responsibilities & Constraints**
- Транслирует ошибки `*qbtypes.AuthError`, `*qbtypes.ConnectionError` и `context.DeadlineExceeded` в `domain.ErrApplyQBittorrentUnavailable`, а `API error 404` / отсутствие хеша — в `domain.ErrApplyDownloadNotFound`.
- Инкапсулирует `GetDownload`, `GetFiles`, `GetCategorySavePath`, `RenameFile`, `SetCategory` по образцу `anime_processing_adapter.go`, не протекая типами `qbtypes` в `applyprocessing`.

### Веб-слой (`internal/web`)

#### `WebApplyAndResultUI` (`internal/web`)

| Field | Detail |
|---|---|
| Intent | Перенос подтверждённого плана со снимком, маршрутизация `apply`/`retry` и отображение результата |
| Requirements | 1.2, 1.3, 1.4, 2.1, 3.1, 3.2, 4.1, 4.2, 4.3, 4.4, 5.1, 5.2, 6.1, 6.2, 6.3 |

**Responsibilities & Constraints**
- **Формы анализа (`movie_analysis.html`, `series_analysis.html`, `anime_analysis.html`):** передают скрытые поля метаданных и сериализованный снимок (`snapshot_json` для фильмов/сериалов; `plan_json` для аниме).
- **Обработка `POST /analysis/apply`:**
  - `kino` (и пустой `type`) и `serial`: парсят поля плана и `snapshot_json` в `MovieRenamePlan` / `SeriesRenamePlan`; при наличии `MovieApplyHandler`/`SeriesApplyHandler` вызывают тестовый перехватчик, иначе при наличии `ApplyProcessing` вызывают `ApplyMovie`/`ApplySeries`, иначе возвращают `501 Not Implemented`.
  - `anime`: если передан `plan_json`, декодируют `AnimeEnrichmentPlan` напрямую (без повторного вызова `AnalyzeAnime`) и применяют выбранную стратегию из формы; если `plan_json` отсутствует при подключённом `ApplyProcessing`, возвращают `400 Bad Request` с предложением повторить анализ (предотвращая обход проверки отпечатка); далее передают в `AnimeApplyHandler` (если задан), `ApplyProcessing.ApplyAnime` или fallback `AnimeProcessing.ProcessAnime` (только при `ApplyProcessing == nil`).
- **Обработка `POST /anime/retry`:** вызывает `AnimeRetryHandler` (если задан), иначе `ApplyProcessing.RetryAnimeRemux` (если задан), иначе `AnimeProcessing.RetryAnimeRemux`.
- **Экраны результата:**
  - `apply_result.html` отображает состояния фильма и сериала (`DryRun` с формой подтверждения `dry_run=0` и полным пробросом скрытых полей плана и `snapshot_json`, `Готово`, `Файлы изменились`, `Выполнено частично`, `Ошибка сохранения истории`, `Загрузка не найдена`, `qBittorrent недоступен`).
  - `anime_result.html` дополняется блоками несовпадения снимка (`Файлы изменились` + кнопка «Повторить анализ»), повреждения сохранённого плана, отчёта о частичном выполнении/ошибке сохранения истории и скрытым полем `plan_json` на экране `DryRun`.

**Dependencies**
- Inbound: HTTP-клиент/браузер — `POST /analysis/apply`, `POST /anime/retry` (P0).
- Outbound: `ApplyProcessingService` — потребительский интерфейс применения (P0).

**Contracts**: API [x]

| Method | Endpoint | Request | Response | Errors |
|---|---|---|---|---|
| POST | `/analysis/apply` | Form (`type=kino\|serial\|anime`, поля плана + `snapshot_json`/`plan_json`, `dry_run=0\|1`) | `200` (`DryRun`/`Completed`), `202` (`Started remux`), HTML `apply_result` или `anime_result` | `400` (битая форма/отсутствует `plan_json`), `404` (нет загрузки), `409` (`ErrApplySnapshotMismatch` / `ErrAnimeProcAlreadyActive`), `422` (предусловия/невалидный снимок), `503` (qBittorrent недоступен), `500` (частичный сбой/ошибка истории) |
| POST | `/anime/retry` | Form (`hash`) | `202` (`Started remux`), HTML `anime_result` | `400` (пустой хеш), `404`, `409` (`ErrApplySnapshotMismatch` / `ErrAnimeProcAlreadyActive`), `422` (`NoRetryPlan`/`PlanCorrupted`/предусловия), `503` (qBittorrent недоступен), `500` |

```go
type ApplyProcessingService interface {
	ApplyMovie(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error)
	ApplySeries(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error)
	ApplyAnime(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error)
	RetryAnimeRemux(ctx context.Context, hash string) (domain.AnimeProcessResult, error)
}
```

## Data Models

### Domain Model

- **Расширения планов (`internal/domain`):**
  - `MovieRenamePlan`: добавляются `Title string`, `Year string`, `Mode ProcessMode`, `MatchedPattern string`, `DetectedParts []string`, `Snapshot InputSnapshot`.
  - `SeriesRenamePlan`: добавляются `Season string`, `Mode ProcessMode`, `DetectedParts []string`, `Snapshot InputSnapshot`.
  - `AnimeEnrichmentPlan`: добавляются `Mode ProcessMode`, `Snapshot InputSnapshot`.
- **Запросы и результат применения (`dto_apply_processing.go`):**
  - `MovieApplyRequest{Plan MovieRenamePlan, DryRun bool}`
  - `SeriesApplyRequest{Plan SeriesRenamePlan, DryRun bool}`
  - `AnimeApplyRequest{Plan AnimeEnrichmentPlan, Strategy AnimeStrategy, DryRun bool}`
  - `ApplyState`: `dry_run`, `completed`.
  - `ApplyOperationKind`: `rename`, `category`.
  - `ApplyOperation`: `Kind`, `EpisodeCode`, `SourcePath`, `TargetPath`.
  - `ApplyResult`: `ContentType`, `TorrentHash`, `Title`, `Subtitle` (год фильма или `SeasonCode`), `State`, `DryRun`, `SourcePath`, `TargetPath`, `FromCategory`, `TargetCategory`, `Operations []ApplyOperation`, `Warnings []string`.
- **Частичное выполнение и ошибки (`errors_apply_processing.go`):**
  - `ApplyFailureStage`: `rename`, `set_category`, `wait_move`, `write_ignore`, `save_history`.
  - `ApplyExecutedStep`: `Kind` (`rename` | `category` | `ignore`), `Label`, `SourcePath`, `TargetPath`.
  - `ApplyPartialError`: `ContentType`, `TorrentHash`, `FailedStage`, `FailedStepLabel`, `ExternalSucceeded bool`, `ExecutedSteps []ApplyExecutedStep`, `RemainingSteps []ApplyExecutedStep`, `Cause error`.

### Physical Data Model

Изменения в `internal/infra/db/migrations/001_init.up.sql` (по правилу pre-release изменений стартовой схемы) и `docs/system/data-model.md`:

- В таблице `kino`: добавляются `custom_pattern TEXT NOT NULL DEFAULT ''`, `plan_json TEXT NOT NULL DEFAULT ''`, `plan_digest TEXT NOT NULL DEFAULT ''`.
- В таблице `serial`: добавляются `plan_json TEXT NOT NULL DEFAULT ''`, `plan_digest TEXT NOT NULL DEFAULT ''`.
- В таблице `anime`: добавляется `plan_digest TEXT NOT NULL DEFAULT ''`.

## Error Handling

### Error Strategy

Каждая ошибка классифицируется до возврата в Web UI:
1. **Предпроверочные ошибки (до первого побочного эффекта):**
   - `ErrApplySnapshotMismatch` (`409`): файлы изменились с момента анализа -> сообщение «Файлы изменились», кнопка «Повторить анализ».
   - `ErrApplyPlanCorrupted` (`422`): несовпадение `PlanDigest` с `PlanJSON` при `retry` -> предложение повторить анализ.
   - `ErrApplyInvalidSnapshot` / `ErrApplyInvalidPlan` (`422` / `400`): отсутствует или повреждён снимок/план -> предложение повторить анализ.
   - `ErrApplyDownloadNotFound` (`404`): торрент исчез из qBittorrent -> возврат в список загрузок.
   - `ErrApplyQBittorrentUnavailable` (`503`): сбой сети/TLS/таймаута/авторизации qBittorrent -> сообщение без раскрытия учётных данных.
   - `ErrApplyTargetCategoryNotSet` (`422`): не настроена целевая категория после обогащения.
2. **Ошибки исполнения (`*domain.ApplyPartialError`):**
   - Отказ `RenameFile`, `SetCategory`, `waitForTorrentMove`, создания `.ignore` (`4.1–4.3`): прерывание оставшихся шагов, без записи `Applied = true` в историю, HTTP `503` (если причина в `ErrApplyQBittorrentUnavailable` / `ErrAnimeProcQBittorrentUnavailable`) или `500`, рендер списков «Что уже сделано» и «Не выполнено» с указанием шага сбоя.
   - Отказ `SaveKino` / `SaveSerial` / `saveFlatRenameHistory` после успешных операций в qBittorrent (`4.4`, `ExternalSucceeded == true`, оборачивает `ErrApplyHistorySaveFailed`): HTTP `500`, явное сообщение, что изменения в qBittorrent выполнены, но запись в историю не сохранена, вместе с перечнем выполненных операций.

### Monitoring

- `DryRun` и реальное применение логируют структурный JSON-план/итог через переданный `slog.Logger` (`msg: "apply processing blueprint"` / `"apply processing completed"` / `"apply processing failed"`, поля `content_type`, `hash`, `dry_run`, `operations_count`, `blueprint_json`) без секретов и учётных данных.

## Testing Strategy

Наряду со стандартами из `docs/steering/testing.md` проверяются конкретные сценарии из критериев приёмки `apply-processing`:

- **Unit Tests (`internal/domain`, `internal/usecase/*analysis`, `internal/usecase/applyprocessing`, `internal/usecase/animeprocessing`):**
  1. Канонизация и отпечаток (`1.1`, `1.2`): `BuildInputSnapshot` и `ComputeFilesFingerprint` инвариантны к порядку входных файлов и разделителям `\`/`/`, реагируют на добавление, удаление, переименование и изменение размера файла на 1 байт; `ValidateInputSnapshot` отклоняет пустые/подменённые/чужие хеши.
  2. Блокировка до побочных эффектов (`1.1–1.4`, `6.1–6.2`): при изменении файлов в qBittorrent, отсутствии торрента, ошибке qBittorrent или повреждении `PlanDigest` в `ApplyMovie`, `ApplySeries`, `ApplyAnime` и `RetryAnimeRemux` счётчики вызовов `RenameFile`, `SetCategory`, `Save*`, `ProcessAnime`, `RetryAnimeRemux` строго равны нулю.
  3. Строгое следование подтверждённому плану (`2.1–2.3`): `ApplyMovie` и `ApplySeries` переименовывают только `Plan.Changes` (не пересчитывая `SkippedFiles` или названия) и переводят категорию; `ApplyAnime` для `remux` не меняет категорию исходной загрузки и делегирует в `AnimeProcessor`; `RetryAnimeRemux` после проверки отпечатка и `PlanDigest` передаёт управление в `AnimeProcessor.RetryAnimeRemux` для поэпизодного продолжения (`6.3`).
  4. Частичное выполнение и сбой истории (`4.1–4.4`): отказ на 2-м `RenameFile`, на `SetCategory`, на таймауте `AutoTMM` и на `SaveKino`/`SaveSerial`/`saveFlatRenameHistory` останавливает конвейер, не сохраняет `Applied = true` при сбое qBittorrent и возвращает `*domain.ApplyPartialError` с точным списком выполненных/оставшихся шагов и `ExternalSucceeded = true` при ошибке БД.
  5. Безопасный `DryRun` и `AutoTMM` (`3.1`, `5.1–5.2`): `DryRun` возвращает полные операции, пишет JSON-лог в буфер `slog` и не вызывает мутации; при `AutoTMM = true` синхронное применение ожидает переноса и сохраняет в историю итоговый `SavePath`, `PlanJSON`, `PlanDigest`, `Mode`, `CustomPattern`, `DetectedParts`.
- **Integration Tests (`internal/infra/db`, `internal/web`, `cmd/zamazka`):**
  1. SQLite (`internal/infra/db`): сохранение и чтение `kino`, `serial`, `anime` с `custom_pattern`, `plan_json`, `plan_digest` на реальном файле БД во временном каталоге.
  2. Web UI (`internal/web`, `httptest` + `goquery`): сквозной `DryRun -> Apply` round-trip для фильма, сериала и аниме с сохранением исходного `snapshot_json`/`plan_json` без повторного `AnalyzeAnime`, рендер `apply_result.html` и `anime_result.html` для `409` («Файлы изменились» + ссылка «Повторить анализ»), частичного сбоя («Что уже сделано» + шаг сбоя) и отказа истории (`4.4`), а также проверка `POST /anime/retry` через `ApplyProcessing`.
  3. Сборка `cmd/zamazka`: проверка `qbApplyAdapter` и интеграционный тест `run()` для применения плана и `POST /anime/retry` с тестовым сервером qBittorrent и SQLite.
- **E2E / Browser Smoke (`cmd/zamazka`):**
  1. Открытие анализа фильма/сериала, запуск `DryRun`, переход к «Применить» с экрана `DryRun`, проверка отсутствия `<script>` и корректности ссылок возврата под настроенным `base_path`.
