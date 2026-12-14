# Исследование и проектные решения: movie-analysis

## Summary
- **Feature**: `movie-analysis`
- **Discovery Scope**: Extension (расширение существующих `internal/mediaparse`, `internal/usecase/processor`, `internal/domain`, `internal/web` и `cmd/zamazka`)
- **Key Findings**:
  1. Текущий `UniversalParser.Parse` в `internal/mediaparse` перебирает все файлы без фильтрации по видео-расширениям и возвращает только первый совпавший результат без имени сработавшей стратегии, списка кандидатов и нераспознанных видео.
  2. Точка входа из списка загрузок (`GET {prefix}/analysis?type=kino&hash=...`) уже реализована в `internal/web` (спецификация `download-list`) через `web.AnalysisHandler` и заглушку `501 Not Implemented` при `AnalysisHandler == nil`; в `cmd/zamazka/main.go` сервисы анализа пока не собираются.
  3. Существующая функция `calculateTargetName` в `internal/usecase/processor/serial_kino.go` читает год из `req.Season`, не учитывает `Version` и не отделена от цикла применения; её логику для фильмов нужно вынести в чистую доменную/парсерную функцию конвенции Jellyfin.

## Research Log

### Текущий конвейер анализа и парсинга
- **Context**: Сверка раздела `Current State` из `brief.md` с актуальной кодовой базой перед проектированием `movie-analysis`.
- **Sources Consulted**:
  - `internal/usecase/processor/analyze.go`, `interface.go`, `serial_kino.go`
  - `internal/mediaparse/name_parser.go`, `placeholders.go`, `extensions.go`
  - `internal/domain/dto_analysis.go`, `download.go`
- **Findings**:
  - `Service.ProcessTorrentAnalysis` вызывает только `qbit.GetFiles(ctx, hash)` и не запрашивает метаданные самой раздачи (`Name`, `Category`, `Size`).
  - `ExtractMetadata` и `TranslatePattern` поддерживают `%t`, `%y`, `%v`, `%*`, `%s`, `%e`, `%g` и очищают `.`, `_`, `-` в `Title` и `Version`.
  - `Engine` предоставляет `VideoExtensions()`, `AudioExtensions()`, `SubtitleExtensions()`, но `UniversalParser.Parse` их не использует.
- **Implications**:
  - Нужно добавить многофайловый разбор фильма в `internal/mediaparse` (`movie_parser.go` с чистыми входными типами `ParseStrategy` и `MediaExtensions` без импорта `internal/infra/config`), не ломая существующий `UniversalParser.Parse` для сериалов и аниме.
  - Для отличия ошибки подключения к qBittorrent / отсутствия раздачи от отказа распознавания нужен отдельный узкий потребительский интерфейс чтения раздачи и файлов.

### Интеграция с Web UI и соблюдение слоистой архитектуры
- **Context**: Выбор способа подключения экрана анализа фильма к `internal/web` и `cmd/zamazka` с учётом `structure.md` и `screen-map.md`.
- **Sources Consulted**:
  - `docs/steering/structure.md`
  - `docs/design/screen-map.md`
  - `docs/design/mockups/movie-analysis.html`
  - `internal/web/handler.go`, `downloads.go`, `cmd/zamazka/main.go`, `downloads_adapter.go`
- **Findings**:
  - `structure.md` фиксирует как legacy-отклонение то, что `processor.QBitClient` встраивает `qbtypes.Client`, а `mediaparse` импортирует `internal/infra/config`.
  - `internal/web` уже использует паттерн минимального потребительского интерфейса (`DownloadsService` в `web.Dependencies`) и тонкий адаптер в `cmd/zamazka/downloads_adapter.go`.
  - В `movie-analysis.html` согласован единый экран с тремя состояниями («Получится», «Нестыковки», «Не распознано»), выбором единственного основного видеофайла, формой ручной правки (с примером файла и памяткой плейсхолдеров) и кнопкой скачивания снимка раздачи.
- **Implications**:
  - Новый сервис анализа фильма в `internal/usecase/movieanalysis` использует чистый потребительский интерфейс `TorrentReader` без импорта `qbtypes`.
  - `internal/web` получает минимальный интерфейс `MovieAnalysisService` в `web.Dependencies`, а существующий `AnalysisHandler` продолжает обслуживать неподключённые типы (`serial`, `anime`) через `501 Not Implemented`.

## Architecture Pattern Evaluation

| Option | Description | Strengths | Risks / Limitations | Notes |
|---|---|---|---|---|
| Отдельный пакет `internal/usecase/movieanalysis` | Самостоятельный чистый пакет анализа фильма с потребительским интерфейсом `TorrentReader` | Физическая изоляция от legacy `processor` (`QBitClient` на `qbtypes`), единообразие с `downloads` и `environment`, упрощает поэтапный разбор `processor` в будущих спецификациях | При переходе к `series-analysis` общие типы/ошибки чтения из qBittorrent потребуют выноса в `internal/domain` или общий хелпер при наличии второго потребителя | **Выбрано** |
| Расширение `internal/usecase/processor` | Новый `MovieAnalyzer` внутри `processor` | Не создаёт новый каталог в `internal/usecase/` | Смешивает чистый код с legacy-файлами (`QBitClient`, `anime_pipeline.go`, `serial_kino.go`) и затрудняет разбор `processor` | Отклонено |

## Design Decisions

### Decision: Обобщённый контракт анализа фильма (авто + ручной пересчёт)
- **Context**: Требования 4.x, 5.x и 7.x описывают единый поток из трёх состояний: первичный анализ по стратегиям и ручное уточнение (`title`, `year`, `version`, `pattern`, `main_file`) с пересчётом на месте.
- **Alternatives Considered**:
  1. Два разных метода (`AnalyzeAuto` и `AnalyzeManual`) с разными возвращаемыми структурами.
  2. Единый метод `AnalyzeMovie(ctx, domain.MovieAnalysisRequest)` с опциональными полями уточнения и единым результатом `domain.MovieAnalysisResult`.
- **Selected Approach**: Вариант 2 — единый `MovieAnalysisRequest` (хеш и опциональные переопределения `Pattern`, `Title`, `Year`, `Version`, `SelectedMainFile`) и единый `MovieAnalysisResult` с явным полем `State` (`success` | `conflicts` | `unrecognized`).
- **Rationale**: Исключает дублирование логики классификации файлов, формирования плана и построения диагностического снимка между первым открытием экрана и пересчётом.
- **Trade-offs**: Требует чёткого различения «ручной пересчёт запрошен» (`ManualSubmitted: true`, чтобы валидировать пустой паттерн по Req 5.5–5.6) от первичного GET-запроса.
- **Follow-up**: Проверить переиспользование трёхсостоянийной модели в `series-analysis`.

### Decision: Формат и состав диагностического снимка без секретов
- **Context**: Требования 8.2–8.3 требуют скачивания снимка загрузки при нестыковках и отказе распознавания, содержащего имя, категорию, относительные пути, правила разбора и ошибки/нестыковки, но без секретов qBittorrent.
- **Alternatives Considered**:
  1. Текстовый дамп произвольного формата.
  2. Структурированный JSON-документ, формируемый в прикладном слое из уже загруженных данных анализа и санитизированных правил разбора.
- **Selected Approach**: Вариант 2 — JSON-документ `MovieDiagnosticSnapshot`, отдаваемый веб-слоем с `Content-Disposition: attachment`.
- **Rationale**: JSON легко читается внешним агентом (целевой сценарий из Req 8.2) и позволяет гарантировать белый список полей без доступа к `config.QBittorrent` (логин/пароль/адрес).
- **Trade-offs**: Требует повторного чтения списка файлов из qBittorrent при скачивании снимка (так как состояние на сервере не хранится в памяти между HTTP-запросами).
- **Follow-up**: Добавить тест, проверяющий отсутствие секретов (`username`, `password`, `address`) в выгружаемом JSON.

### Decision: Точка передачи подтверждённого плана к применению
- **Context**: Требования 6.1–6.4 требуют подготовки плана к подтверждению, а `screen-map.md` предусматривает кнопки подтверждения / пробного запуска, но само исполнение относится к `apply-processing`.
- **Alternatives Considered**:
  1. Отсутствие кнопки подтверждения до реализации `apply-processing`.
  2. Опциональный `MovieApplyHandler` в `web.Dependencies` (по аналогии с `AnalysisHandler` в `download-list`), возвращающий `501 Not Implemented` через `handoff_unavailable.html` до подключения `apply-processing`.
- **Selected Approach**: Вариант 2 — `MovieApplyHandler` в `web.Dependencies` для `POST {prefix}/analysis/apply` (или аналогичного маршрута).
- **Rationale**: Пользовательский поток в Web UI и тестах проверяется сквозным образом уже сейчас, без нарушения границы `apply-processing`.
- **Trade-offs**: Небольшой временный fallback `501`, который удаляется при подключении `apply-processing`.

## Risks & Mitigations
- **Разница между именем раздачи в qBittorrent и корневой папкой файлов**: Однофайловая раздача без подпапки имеет `rootFolder == ""`, но `torrent.Name` может отличаться от имени файла. — Mitigation: `detectRootFolder` используется для `HasRootFolder`-стратегий, а `torrent.Name` сохраняется в результате и диагностическом снимке как имя загрузки.
- **Недопустимые символы в имени файла Jellyfin при ручном вводе**: Пользователь может ввести `/`, `:` или лишние пробелы в названии/версии. — Mitigation: нормализация пробелов и отбрасывание/проверка недопустимых разделителей пути при сборке итогового имени.
- **Перезагрузка страницы / потеря раздачи между `GET` и `POST`**: Загрузка может быть удалена из qBittorrent, пока открыт экран анализа. — Mitigation: при каждом `GET`/`POST` проверяется наличие раздачи в qBittorrent; при отсутствии возвращается понятное сообщение со ссылкой назад в «Загрузки» (по `screen-map.md`).

## References
- [requirements.md](requirements.md) — нормативные требования `movie-analysis`.
- [brief.md](brief.md) — постановка и границы спецификации.
- [screen-map.md](../../design/screen-map.md) — карта экранов Web UI.
- [movie-analysis.html](../../design/mockups/movie-analysis.html) — согласованный визуальный прототип.
- [structure.md](../../steering/structure.md) — слоистая архитектура и правила зависимостей.
