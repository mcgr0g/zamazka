# Журнал исследования и проектных решений: apply-processing

## Summary
- **Feature**: `apply-processing`
- **Discovery Scope**: Extension (интеграционное расширение существующего конвейера анализа, обработки аниме, SQLite-хранилища, Web UI и `cmd/zamazka`)
- **Key Findings**:
  - Все три сервиса анализа (`movieanalysis`, `seriesanalysis`, `animeanalysis`) строят планы без версионированного `InputSnapshot` и канонического отпечатка состава файлов, а обработчик `handleAnimeApplyPost` в `internal/web` заново вызывает `AnalyzeAnime` на `POST /analysis/apply`, что нарушает границу `ADR-001` при изменении файлов между анализом и применением.
  - В `internal/usecase/animeprocessing` уже реализованы `flat_rename` (с `.ignore` и `AutoTMM`), фоновый `remux` (с `anime_remux_episodes`, `external_files`, `DiskChecker`, `MKVChecker`), восстановление зависших задач и `RetryAnimeRemux`, однако отсутствуют проверка `InputSnapshot`, проверка целостности сохранённого `plan_json` при прямом `retry` и детализация частично выполненных шагов при синхронном сбое `flat_rename`.
  - В `internal/web` маршруты `POST /analysis/apply` для фильмов и сериалов возвращают `501 Not Implemented` при отсутствии обработчика в `cmd/zamazka`, а legacy-пакет `internal/usecase/processor` не подключён и содержит известные дефекты (`SavePath: req.TorrentHash`, отсутствие проверки отпечатка и частичного отчёта, `DryRun` только в лог).

## Research Log

### Граница фаз и перенос подтверждённого плана через Web UI (`ADR-001`)
- **Context**: Требования `1.1–1.4`, `2.1` и `5.1–5.2` требуют выполнять строго подтверждённый на этапе анализа план без повторного пересчёта состава файлов, названий и пропусков из текущего содержимого загрузки в qBittorrent.
- **Sources Consulted**: `docs/system/decisions/ADR-001-analysis-processing-boundary.md`, `docs/system/contracts/analysis-and-plan.md`, `internal/web/movie_analysis.go`, `internal/web/series_analysis.go`, `internal/web/anime_analysis.go`, `internal/web/anime_processing.go`.
- **Findings**:
  - `handleMovieApplyPost` и `handleSeriesApplyPost` уже восстанавливают план из полей формы без обращения к qBittorrent, но в формах отсутствуют поля для `SaveKino`/`SaveSerial` (`Title`, `Year`/`Season`, `Mode`, `CustomPattern`, `DetectedParts`) и `InputSnapshot`.
  - `handleAnimeApplyPost` восстанавливает параметры анализа и заново вызывает `AnalyzeAnime`, из-за чего добавленный или изменившийся после анализа файл в qBittorrent молча попал бы в новый план и обошёл проверку отпечатка.
  - Передача сериализованного `InputSnapshot` (для фильмов и сериалов через `snapshot_json` в дополнение к полям формы) и полного `AnimeEnrichmentPlan` с `InputSnapshot` через `plan_json` в скрытом поле HTML-формы (как на экране анализа, так и в форме `DryRun` на экране результата) сохраняет stateless-модель серверного Web UI (`ADR-002`) без серверного кеша сессий и полностью исключает повторный анализ при `POST /analysis/apply`.
- **Implications**: При подключении `ApplyProcessing` в `internal/web` `handleAnimeApplyPost` декодирует `plan_json` напрямую и не вызывает `AnalyzeAnime`; отсутствие корректного снимка отклоняется на границе до обращения к мутациям.

### Канонический отпечаток файлов загрузки и проверка целостности при retry
- **Context**: На этапе анализа сервис получает метаданные и файлы из qBittorrent, классифицирует их через `mediaparse` и строит план. На этапе применения (`Apply`) необходимо сверить отпечаток текущего списка файлов qBittorrent с отпечатком снимка до первого побочного эффекта (`1.1`, `6.1`), не выполняя повторную классификацию `mediaparse` (`2.1`).
- **Sources Consulted**: `internal/infra/qbittorrent/types/downloads.go` (`qbtypes.File`), `internal/usecase/animeprocessing/remux.go` (`buildEpisodeFingerprint`), `docs/system/contracts/analysis-and-plan.md`.
- **Findings**:
  - `qbtypes.Client.GetFiles` возвращает только относительный путь `Name` и размер `Size` без хешей содержимого и классификации.
  - Чтобы отпечаток состава файлов воспроизводился одинаково на фазе анализа и на фазе применения без повторного парсинга, `FilesFingerprint` должен вычисляться детерминированно (SHA-256 с length-prefixed кодированием, аналогично `buildEpisodeFingerprint`) по тройке `(SnapshotVersion, TorrentHash, отсортированные пары (NormalizedPath, Size))`.
  - Сам `domain.InputSnapshot` дополнительно сохраняет классифицированные типы файлов (`Kind`), версию контракта парсера и отпечаток правил разбора (`ConfigVersion`) согласно системному контракту `analysis-and-plan.md`.
  - Для проверки неизменности сохранённого плана при прямом `RetryAnimeRemux` (`6.1`) недостаточно полагаться только на JSON-синтаксис `plan_json`: требуется хранить криптографическую контрольную сумму `plan_digest` (SHA-256 от сохранённого JSON плана) и сверять её до повторного запуска.
- **Implications**: Расширение `internal/domain` чистым пакетом типов `InputSnapshot` и функцией `ComputeFilesFingerprint` / `ComputePlanDigest`, а также добавление `plan_json` и `plan_digest` в стартовую схему `001_init.up.sql` (по правилу pre-release миграций).

### Интеграция с `animeprocessing`, `AutoTMM` и частичное выполнение
- **Context**: Требуется переиспользовать `internal/usecase/animeprocessing` без дублирования механики `flat_rename`/`remux`/`retry`, но обеспечить единую проверку `InputSnapshot` и прозрачный отчёт о частичных сбоях (`4.1–4.4`).
- **Sources Consulted**: `internal/usecase/animeprocessing/service.go`, `internal/usecase/animeprocessing/flat_rename.go`, `internal/usecase/animeprocessing/remux.go`, `docs/steering/structure.md`, `docs/steering/development.md`.
- **Findings**:
  - Пакеты одного слоя `internal/usecase/*` не должны импортировать друг друга. При этом публичные методы `animeprocessing.Service` (`ProcessAnime`, `RetryAnimeRemux`) используют только `context.Context` и `domain`-типы, поэтому `animeprocessing.Service` может неявно удовлетворять потребительскому интерфейсу `AnimeProcessor` внутри нового пакета `internal/usecase/applyprocessing`.
  - Для синхронного применения фильмов и сериалов требуется повторять логику учёта `AutoTMM` и ожидания переноса каталога после `SetCategory` по образцу `flat_rename.go`, чтобы сохранять в `serial.save_path` и `kino.save_path` фактический каталог загрузки, а не `TorrentHash` (дефект унаследованного `processor`).
  - В `flat_rename.go` при сбое на одном из шагов `RenameFile`, `SetCategory`, записи `.ignore` или `saveFlatRenameHistory` ранее возвращался пустой результат без списка уже выполненных шагов. Возврат доменной ошибки `*domain.ApplyPartialError` (реализующей `Unwrap()`) позволяет сохранить совместимость существующих тестов и передать в `applyprocessing` и `internal/web` точный список выполненных и невыполненных шагов, этап сбоя и флаг `ExternalSucceeded`.
- **Implications**: Новая структура `*domain.ApplyPartialError` используется единообразно и в `applyprocessing` (для `kino`/`serial`), и в `animeprocessing` (`flat_rename`).

### Совместимость общих контрактов и линтера (`gocritic`)
- **Context**: Расширение `MovieRenamePlan`, `SeriesRenamePlan`, `AnimeEnrichmentPlan` и доменных сущностей `Kino`, `Serial`, `Anime` увеличивает размер структур свыше 80 байт (`hugeParam`, `rangeValCopy`).
- **Sources Consulted**: `docs/steering/development.md`, `.golangci.yml`.
- **Findings**:
  - Новые методы прикладного интерфейса `applyprocessing` и внутренние помощники должны принимать многопольные планы и запросы по указателю `*T` или в рамках явных ограничений контракта (для существующих интерфейсов `Web`, где `MovieApplyHandler`/`SeriesApplyHandler`/`AnimeApplyHandler` используются только как тестовые перехватчики).
  - Добавление столбцов `custom_pattern`, `plan_json`, `plan_digest` в `kino` и `plan_json`, `plan_digest` в `serial` и `plan_digest` в `anime` с `NOT NULL DEFAULT ''` в `001_init.up.sql` не ломает существующие `INSERT` с явным перечнем столбцов в тестах.

## Architecture Pattern Evaluation

| Option | Description | Strengths | Risks / Limitations | Notes |
|---|---|---|---|---|
| Единый прикладной пакет `internal/usecase/applyprocessing` + обёртывание `animeprocessing` через потребительский интерфейс | Общий оркестратор `applyprocessing.Service` проверяет `InputSnapshot`, исполняет синхронное переименование `kino`/`serial`, а `anime` и `retry` делегирует в `AnimeProcessor` | Соблюдается запрет импортов между пакетами одного слоя, переиспользуется готовый `animeprocessing`, единая проверка отпечатка и единая модель частичных ошибок | Небольшая адаптация `flat_rename.go` для возврата `*domain.ApplyPartialError` и `PlanDigest` | Выбрано |
| Два раздельных пакета `movieprocessing` и `seriesprocessing` + проверка снимка внутри `animeprocessing` | Дублирование логики `InputSnapshot`, `RenameFile`/`SetCategory`/`AutoTMM` и частичных ошибок в 3 пакетах | Изолированные пакеты для каждой категории | Дублирование однотипной синхронной логики и 3 копии проверки отпечатка; расходится с входными данными `brief.md` | Отклонено |
| Серверное хранилище неподтверждённых планов в SQLite/памяти по токену | На фазе анализа генерируется `plan_id`, план кладётся в таблицу/кеш, форма передаёт только `plan_id` | Короткие формы HTML | Требует новой таблицы/очистки устаревших черновиков, усложняет многократный `DryRun` и ручной пересчёт, при рестарте или очистке ломает открытую вкладку | Отклонено (достаточно `snapshot_json` / `plan_json` в форме) |

## Design Decisions

### Decision: Единый версионированный контракт `InputSnapshot` и канонический отпечаток `FilesFingerprint`
- **Context**: Необходимо гарантировать неизменяемость состава файлов загрузки между анализом и применением (`1.1–1.4`, `6.1–6.2`, `ADR-001`) без повторного парсинга на этапе применения (`2.1`).
- **Alternatives Considered**:
  1. Сравнивать только количество файлов и общий размер торрента — не ловит переименование или замену файла равного размера.
  2. Повторно запускать `mediaparse` на этапе `Apply` и сравнивать весь `AnalysisResult` — нарушает `2.1` (запрет пересчёта) и привязывает `Apply` к `mediaparse`.
- **Selected Approach**: В `internal/domain` объявляются `InputSnapshot` (`Version`, `TorrentHash`, `Files`, `ParserVersion`, `ConfigVersion`, `FilesFingerprint`) и чистая функция `ComputeFilesFingerprint(version, hash, files)`. Пути нормализуются (`\` -> `/`, удаление ведущих `/`, `path.Clean`), сортируются лексикографически по `(Path, Size)` и хешируются SHA-256 с явным бинарным префиксом длины.
- **Rationale**: Одинаково вычисляется и в `movieanalysis`/`seriesanalysis`/`animeanalysis`, и в `applyprocessing` по данным `qbtypes.File` (`Name`, `Size`) без зависимости `applyprocessing` на `mediaparse`.
- **Trade-offs**: Требует передачи `snapshot_json` (или `plan_json`) в HTML-формах анализа и `DryRun`, размер которых для типичной раздачи составляет несколько килобайт (в пределах лимита формы 1 МБ).
- **Follow-up**: Проверить граничные кейсы нормализации Windows-разделителей и пустых путей в unit-тестах.

### Decision: Унифицированный механизм отчёта о частичном выполнении `*domain.ApplyPartialError`
- **Context**: При сбое в середине переименования, смене категории, ожидании переноса `AutoTMM`, записи `.ignore` или сохранении в SQLite пользователь должен видеть фактически выполненные шаги и шаг сбоя без ложного успеха (`4.1–4.4`).
- **Alternatives Considered**:
  1. Автоматический откат (`RenameFile` обратно) при ошибке — может завершиться новой ошибкой при недоступном qBittorrent и прямо отнесён `requirements.md` за границы спецификации.
  2. Возврат отдельного поля в `ApplyResult` при `err == nil` — противоречит идиоматике Go и опасно тем, что вызывающий код может принять результат за успешный.
- **Selected Approach**: Возвращать ошибку `*domain.ApplyPartialError` (оборачивающую `Cause` и sentinel `ErrApplyPartialExecution` или `ErrApplyHistorySaveFailed`), содержащую `ExecutedSteps`, `RemainingSteps`, `FailedStage`, `FailedStepLabel` и `ExternalSucceeded`.
- **Rationale**: Стандартные проверки `err != nil` и `errors.Is` продолжают работать во всех тестах, а веб-слой извлекает детали через `errors.As` для отображения точного списка выполненных шагов и отдельной диагностики отказа сохранения истории (`4.4`).
- **Trade-offs**: Добавляет небольшой адаптер в `animeprocessing/flat_rename.go` для накопления `ExecutedSteps`.
- **Follow-up**: Покрыть сценарии сбоя на N-м файле, на `SetCategory`, на `AutoTMM` move wait и на `SaveKino`/`SaveSerial`/`SaveAnime`.

### Decision: Исполнение `Apply` через `internal/usecase/applyprocessing` с обёртыванием `animeprocessing`
- **Context**: `animeprocessing` уже реализован и подключён в `cmd/zamazka`, а синхронное применение фильмов и сериалов отсутствует.
- **Alternatives Considered**:
  1. Дописать проверку `InputSnapshot` внутрь `animeprocessing` и сделать отдельный пакет `standardprocessing` — дублирует проверку отпечатка и нарушает единую точку входа `apply-processing`.
  2. Перенести `flat_rename`/`remux` из `animeprocessing` в `applyprocessing` — избыточный рефакторинг уже принятой спецификации `anime-processing`.
- **Selected Approach**: Создать `internal/usecase/applyprocessing` с единым контуром проверки `InputSnapshot` + `PlanDigest` и синхронным исполнением `kino`/`serial`, а `ApplyAnime` и `RetryAnimeRemux` делегируют в `animeprocessing.Service` через минимальный потребительский интерфейс `AnimeProcessor`.
- **Rationale**: Соблюдает направление зависимостей `structure.md`, полностью переиспользует `animeprocessing` и обеспечивает единообразную проверку снимка и отчётность.
- **Trade-offs**: Потребуется тонкий адаптер qBittorrent в `cmd/zamazka` для `applyprocessing.TorrentClient` и маршрутизация `POST /analysis/apply` и `POST /anime/retry` через `ApplyProcessingService` в `internal/web`.
- **Follow-up**: Проверить совместимость существующих `internal/web` и `cmd/zamazka/main_test.go` при подключении `ApplyProcessing`.

### Decision: Целостность сохранённого плана при прямом `retry` через `plan_digest`
- **Context**: Требование `6.1` обязывает при прямом `retry` проверять как текущий отпечаток файлов в qBittorrent, так и неизменность сохранённого подтверждённого плана обогащения.
- **Alternatives Considered**:
  1. Оборачивать `plan_json` в новый JSON-конверт `{digest, plan}` — ломает прямую десериализацию `Anime.PlanJSON` в `domain.AnimeEnrichmentPlan` в существующих тестах `animeprocessing` и `main_test.go`.
- **Selected Approach**: Добавить поле `PlanDigest` в `domain.Anime` (и `Kino`, `Serial`) и столбец `plan_digest TEXT NOT NULL DEFAULT ''` в `001_init.up.sql`, вычисляемый функцией `domain.ComputePlanDigest([]byte(PlanJSON))`. `applyprocessing.RetryAnimeRemux` до вызова `animeprocessing` проверяет совпадение `PlanDigest` с `PlanJSON`, валидность `plan.Snapshot` и совпадение `Snapshot.FilesFingerprint` с текущими файлами qBittorrent.
- **Rationale**: Сохраняет обратную совместимость формата `PlanJSON` для `animeprocessing` и гарантирует обнаружение искажения или неполноты сохранённого плана до повторного запуска `remux`.
- **Trade-offs**: Требует обновления `001_init.up.sql`, `internal/infra/db/repository.go` и `docs/system/data-model.md`.
- **Follow-up**: В `cmd/zamazka/main_test.go` (в тесте рестарта и прямого `retry`) обновлять `PlanDigest` при засеве тестовых записей в SQLite.

## Risks & Mitigations
- **Разрыв контракта в тестах при переходе `handleAnimeApplyPost` на `plan_json`** — в `internal/web/anime_analysis_test.go` и `anime_processing_test.go` существующие тесты конструируют форму без `plan_json`. *Митигация*: при подключённом `ApplyProcessing` требовать `plan_json` (безопасный отказ `400 Bad Request`), а в самих тестовых файлах `internal/web` обновить формы `DryRun`/подтверждения под передачу `plan_json` и сохранить обратную совместимость тестовых перехватчиков `MovieApplyHandler`/`SeriesApplyHandler`/`AnimeApplyHandler`.
- **Отсутствие пути целевой категории при `AutoTMM = true`** — в qBittorrent категория может существовать без явного `savePath` или быть не настроена. *Митигация*: до первого `RenameFile` проверять наличие настроенного имени целевой категории (`ErrApplyTargetCategoryNotSet`); если `AutoTMM = true`, предварительно запрашивать `GetCategorySavePath` (ошибка сети/доступа блокирует запуск до переименований; пустой `savePath` категории при `AutoTMM = false` не блокирует `SetCategory`).
- **Сбой сохранения в SQLite после успешных изменений в qBittorrent (`4.4`)** — нельзя откатывать переименования вслепую и нельзя объявлять успех. *Митигация*: возвращать `*domain.ApplyPartialError` с `ExternalSucceeded = true` и обёрткой `ErrApplyHistorySaveFailed`, явно показывать пользователю выполненные операции в qBittorrent и ошибку сохранения истории.

## References
- [ADR-001: Граница анализа и применения](../../system/decisions/ADR-001-analysis-processing-boundary.md)
- [ADR-002: Серверный Web UI](../../system/decisions/ADR-002-server-rendered-web-ui.md)
- [Контракт анализа и применения](../../system/contracts/analysis-and-plan.md)
- [Контракт qBittorrent](../../system/contracts/qbittorrent.md)
- [Модель данных](../../system/data-model.md)
- [Карта экранов Web UI](../../design/screen-map.md)
- [Правила архитектуры и слоёв](../../steering/structure.md)
- [Правила изменения кода и контрактов](../../steering/development.md)
