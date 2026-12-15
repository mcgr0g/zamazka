# Исследование и проектные решения: series-analysis

## Summary
- **Feature**: `series-analysis`
- **Discovery Scope**: Extension (расширение `internal/domain`, `internal/mediaparse`, `internal/web` и `cmd/zamazka` по образцу реализованного `movie-analysis` с выделением самостоятельного пакета `internal/usecase/seriesanalysis`)
- **Key Findings**:
  1. Реализованный срез `movie-analysis` задал чистую архитектуру без зависимости от `internal/infra/config` и `processor`, но содержит movie-специфичные sentinel-ошибки в `internal/domain/errors_movie_analysis.go`, дублирующийся адаптер `qbMovieAnalysisAdapter` и жёсткую привязку `POST /analysis`, `GET /analysis/snapshot`, `POST /analysis/apply` к `CategoryKino` в `internal/web/movie_analysis.go`.
  2. Стратегии `[[serial_parser.strategies]]` в `config.toml` включают как бескаталожные сериалы (`%t.S%sE%e.%*`), так и простые аниме-сезон-паки с `has_root_folder = true` и широкой файловой маской (`%* %e.%*` при строгой `folder_pattern = "%t TV-%s"`), поэтому в парсере сериалов нельзя допускать совпадение файла при провале обязательной `folder_pattern`.
  3. Закрытие `Q-001` зафиксировало в `docs/design/screen-map.md` и `app-flow-series.html` единый блок «План обогащения» (без префиксов `1-й:`/`Последний:`), короткую шапку вложенного экрана без дублирования имени загрузки и пару действий «Пробный запуск (DryRun)» и «Применить» (с переходом на `501` до реализации `apply-processing`).

## Research Log

### Текущий код сериального разбора, `movie-analysis` и общие ошибки домена
- **Context**: Сверка `Current State` и поиск точек переиспользования и обобщения между `movie-analysis` и `series-analysis`.
- **Sources Consulted**:
  - `internal/mediaparse/name_parser.go`, `placeholders.go`, `movie_parser.go`, `testdata/series_fixtures.toml`
  - `internal/domain/dto_analysis.go`, `dto_movie_analysis.go`, `errors_movie_analysis.go`
  - `internal/usecase/movieanalysis/service.go`, `internal/usecase/processor/analyze.go`, `serial_kino.go`
  - `cmd/zamazka/main.go`, `movie_analysis_adapter.go`
- **Findings**:
  - `UniversalParser.Parse` использует `internal/infra/config`, не фильтрует файлы по `VideoExtensions`, возвращает только первое совпадение и не строит структуру всех эпизодов.
  - `movie_parser.go` уже содержит чистые типы `ParseStrategy` и `MediaExtensions` и хелперы классификации/нормализации, но в `movie_parser.go` при `HasRootFolder` допускается успех по `fileOK` без `folderOK`, что опасно для сериальной стратегии `%t TV-%s` + `%* %e.%*`.
  - `calculateTargetName` в `processor/serial_kino.go` форматирует имя как `%s - S%sE%s%s` без дополнения нуля (`4` → `S04`, `1` → `E01`) и без санитизации разделителей пути.
  - `errors_movie_analysis.go` объявляет четыре sentinel-ошибки (`ErrMovieQBittorrentUnavailable`, `ErrMovieDownloadNotFound`, `ErrMovieEmptyPattern`, `ErrMovieMultipleMainVideos`), три из которых полностью совпадают по смыслу для любого анализа.
- **Implications**:
  - Обобщить общие sentinel-ошибки анализа в `internal/domain/errors_analysis.go`, общие чистые типы/хелперы классификации файлов в `internal/mediaparse/media_files.go` и общий хелпер/адаптер чтения торрента в `cmd/zamazka`, обновив вызывающие стороны `movieanalysis`, `web` и `cmd/zamazka` без совместимых алиасов (по `docs/steering/development.md`).
  - Разделить логику `SeriesParser` (`internal/mediaparse/series_parser.go`) и `MovieParser`, сохранив строгую проверку `folder_pattern` при `HasRootFolder = true`.

### Экранные правила, смежные эффекты qBittorrent и маршрутизация Web UI
- **Context**: Проверка согласованности `requirements.md`, `screen-map.md`, `series-analysis.html`, `app-flow-series.html` и существующих маршрутов `internal/web`.
- **Sources Consulted**:
  - `docs/design/screen-map.md`, `docs/design/mockups/series-analysis.html`, `docs/design/mockups/app-flow-series.html`
  - `internal/web/handler.go`, `downloads.go`, `movie_analysis.go`, `templates/movie_analysis.html`
  - `internal/usecase/downloads/service.go`, `internal/infra/qbittorrent/types/downloads.go`
- **Findings**:
  - `downloads.Service.List` выставляет `CanAnalyze: true` даже при `Progress < 1`; при анализе незавершённой загрузки её нельзя блокировать, но полезно показывать неблокирующее предупреждение.
  - Разбор нескольких видео на один эпизод отличается от фильма: конфликты возникают **по каждому номеру эпизода отдельно** (например, 2 видео на `E01` и 2 видео на `E05`), и на каждый спорный эпизод выбирается `≤ 1` основного файла (либо все пропускаются).
  - В `internal/web/handler.go` маршруты `POST /analysis`, `GET /analysis/snapshot` и `POST /analysis/apply` привязаны к movie-обработчикам; `handleMovieApplyPost` не читает поле `type`.
  - В `screen-map.md` (после закрытия `Q-001`) зафиксирован единый блок «План обогащения» с полями категории и числа переименований, строкой диапазона без префиксов `1-й:`/`Последний:` и двумя кнопками: «Пробный запуск (DryRun)» и «Применить» / «Применить частичную сборку».
- **Implications**:
  - Сделать в `internal/web` единые диспетчеры `handleAnalysisPost`, `handleAnalysisSnapshotGet` и `handleAnalysisApplyPost`, направляющие `type=serial` в `series_analysis.go` при сохранении поведения `type=kino` (и fallback по умолчанию на `kino` при отсутствии `type` в `POST /analysis/apply` для совместимости с текущим шаблоном фильма).

## Architecture Pattern Evaluation

| Option | Description | Strengths | Risks / Limitations | Notes |
|---|---|---|---|---|
| Самостоятельный пакет `internal/usecase/seriesanalysis` + общие примитивы в `domain` и `mediaparse` | Чистый пакет `seriesanalysis` по образцу `movieanalysis` с общими `ErrAnalysis*` и хелперами классификации файлов | Изоляция от legacy `processor`, отсутствие дублирования ошибок и классификации, параллельная тестируемость | Требует точечного обновления имён ошибок в `movieanalysis`, `web` и `cmd/zamazka` | **Выбрано** |
| Полная копия `movieanalysis` с `ErrSeries*` | Отдельные sentinel-ошибки и дублирующий адаптер qBittorrent | Не трогает файлы `movie-analysis` | Нарушает принцип недопущения дублирования логики и расходится с заметкой в `movie-analysis/research.md` | Отклонено |
| Размещение логики внутри `internal/usecase/processor` | Расширение `ProcessTorrentAnalysis` | Нет нового каталога в `usecase` | Смешение с legacy `QBitClient` и `serial_kino.go`, противоречит `structure.md` | Отклонено |

## Design Decisions

### Decision: Обобщение общих ошибок анализа и классификации файлов без объединения бизнес-DTO
- **Context**: `movie-analysis` и `series-analysis` используют одни и те же ошибки недоступности qBittorrent, отсутствия загрузки, пустого паттерна и множественного выбора основного файла, а также одинаковую классификацию расширений `video`/`audio`/`subtitles`. При этом их бизнес-результаты и планы принципиально различаются (один фильм с годом/версией против сезона с эпизодами, пропусками и по-эпизодными конфликтами).
- **Alternatives Considered**:
  1. Дублировать ошибки и классификацию файлов в `seriesanalysis`.
  2. Обобщить и бизнес-DTO в единый `AnalysisResult` для всех типов контента.
  3. Обобщить общие sentinel-ошибки (`errors_analysis.go`), общие чистые типы парсера (`media_files.go`) и общий qBittorrent-читатель в `cmd/zamazka`, оставив DTO и парсер сериалов раздельными (`SeriesAnalysisResult`, `SeriesParser`).
- **Selected Approach**: Вариант 3.
- **Rationale**: Убирает дублирование инфраструктурных/доменных примитивов по линзе обобщения, не размывая границы сериальной и фильмовой логики и не создавая «универсальных» DTO с лишними nullable-полями.
- **Trade-offs**: Потребует однократного переименования `domain.ErrMovie*` → `domain.ErrAnalysis*` в пакетах `movieanalysis`, `web` и `cmd/zamazka` (чистый рефакторинг по `development.md` без алиасов).
- **Follow-up**: Проверить тестами, что все существующие сценарии `movie-analysis` проходят без регрессий после замены ошибок.

### Decision: Многофайловый разбор сериала, проверка непрерывности и сохранение каталогов
- **Context**: Сериал может быть одиночной серией без папки, одноуровневой раздачей, раздачей с корневой папкой (включая простые аниме-раздачи из `serial_parser.strategies`) или деревом с подкаталогами сезонов. В `file_pattern` пользователь может опустить часть метаданных, но для формирования серии необходим номер эпизода `%e`.
- **Alternatives Considered**:
  1. Передавать `TorrentName` как `rootFolder` при `HasRootFolder`, как в `UniversalParser.Parse`.
  2. Определять общую корневую папку из относительных путей видеофайлов (`detectCommonRootFolder`), при `HasRootFolder && FolderPattern != ""` требовать обязательного совпадения `FolderPattern`, а также проверять непрерывность эпизодов по интервалу `[minEp .. maxEp]`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Опора на фактические пути файлов исключает ложное срабатывание при отличии отображаемого имени торрента от имени папки, а проверка `minEp .. maxEp` корректно принимает онгоинги (`E05`) и вторую часть сезона (`E13–E24`) без ложных пропусков `E01..E12`, выявляя реальные внутренние разрывы (`E04`). Сохранение относительного каталога `path.Dir(src)` в `TargetPath` безопасно для `qBittorrent RenameFile`.
- **Trade-offs**: Если в одной раздаче смешаны файлы разных сезонов без явного ручного `Season`, система переводит результат в `conflicts` с предупреждением о расхождении сезонов, требуя уточнения пользователем.
- **Follow-up**: Покрыть модульными тестами парсера онгоинг, сизон-паки из `series_fixtures.toml`, подкаталоги сезонов, пропуски, дубли на один эпизод, смешанные сезоны и ручной пересчёт.

### Decision: По-эпизодное разрешение конфликтов и контракт передачи в `apply-processing`
- **Context**: При совпадении нескольких видеофайлов на один номер эпизода (`Req 7.5`) пользователь назначает роль каждому файлу отдельно в рамках этого эпизода (`≤ 1` основного файла на эпизод). После анализа в Web UI доступны кнопки «Пробный запуск (DryRun)» и «Применить» (`screen-map.md`).
- **Alternatives Considered**:
  1. Один общий выбор файла на весь торрент (как в фильме).
  2. Карта выбранных основных файлов по номеру эпизода (`SelectedEpisodeFiles map[int]string` / массивы полей формы `ep_num_{i}`, `ep_{i}_path_{j}`, `ep_{i}_role_{j}`), по умолчанию предвыбирающая крупнейший файл в каждой спорной группе, плюс `SeriesApplyHandler` с признаком `dryRun bool`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Позволяет без клиентского JS разрешать конфликты сразу в нескольких эпизодах одним `POST /analysis`, сохраняет единообразие формы с `movie-analysis` и сразу готовит точку подключения `apply-processing` для обоих режимов (`DryRun` и `Apply`) через `501`-заглушку.
- **Trade-offs**: Для длинной раздачи с ручными правками ссылка на JSON-снимок передаёт параметры запроса через query-строку аналогично `movie-analysis`.
- **Follow-up**: При проектировании `apply-processing` заменить `MovieApplyHandler` и `SeriesApplyHandler` на единый контракт подтверждённого плана с отпечатком (`ADR-001`).

## Risks & Mitigations
- **Пересечение маршрутов `/analysis`, `/analysis/snapshot`, `/analysis/apply` с существующим `movie-analysis`:** регрессия существующих тестов `movie_analysis_test.go`. — *Mitigation:* сохранить совместимость `POST /analysis/apply` при пустом `type` как `kino` и прогнать полный `mise run check`.
- **Ложное срабатывание стратегий с широким `file_pattern` (`%* %e.%*`):** если не требовать `folderOK` при `HasRootFolder = true`, стратегия 3 перехватит чужие сериалы. — *Mitigation:* строго проверять `folderOK` и `fileOK` при `HasRootFolder = true` и не пустой маске.
- **Смешанные сезоны или двузначная/трёхзначная нумерация (`E105`):** некорректный padding. — *Mitigation:* использовать `fmt.Sprintf("%02d", n)` (даёт `01`..`99`, а `105` оставляет `105`).
- **Утечка секретов qBittorrent в диагностическом снимке:** попадание адреса или логина/пароля при сборе снимка. — *Mitigation:* белый список полей в `SeriesDiagnosticSnapshot` без доступа к `config.QBittorrent` и обязательный тест сериализации JSON.

## References
- [brief.md](brief.md) — актуализированная постановка, `Current State` и смежные эффекты.
- [requirements.md](requirements.md) — нормативные требования `series-analysis`.
- [screen-map.md](../../design/screen-map.md) — согласованная карта экранов Web UI.
- [series-analysis.html](../../design/mockups/series-analysis.html) и [app-flow-series.html](../../design/mockups/app-flow-series.html) — согласованные визуальные макеты.
- [structure.md](../../steering/structure.md) и [development.md](../../steering/development.md) — правила слоёв, переименований и обязательных проверок.
- [movie-analysis/design.md](../movie-analysis/design.md) — реализованный эталонный срез для фильмов.
