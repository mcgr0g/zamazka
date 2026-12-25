# Технический проект: movie-analysis

## Overview

**Назначение:** Пользователь открывает выбранную загрузку фильма из списка загрузок и получает детерминированный анализ без побочных эффектов: одно из трёх состояний результата («Получится», «Нестыковки», «Не распознано»), распознанные сведения, сработавший паттерн имён файлов, предлагаемое итоговое имя в конвенции Jellyfin, выбор не более одного основного видеофайла при конфликте, ручное уточнение с пересчётом и скачивание диагностического снимка без секретов.

**Пользователи:** Владелец медиатеки через серверный Web UI (`internal/web`) на телефоне и десктопе.

**Влияние на систему:** Подключает экран анализа фильма к уже существующей точке входа `{prefix}/analysis?type=kino&hash=...` (из `download-list`), расширяет `internal/mediaparse` многофайловым разбором фильмов и форматированием имён Jellyfin, добавляет самостоятельный чистый пакет `internal/usecase/movieanalysis` без зависимости от транспортных типов qBittorrent и передаёт его сервис в `web.Dependencies` при сборке в `cmd/zamazka/main.go`.

### Goals

- Предоставить единый поток анализа фильма из трёх состояний («Получится», «Нестыковки», «Не распознано») с чётким отделением ошибок подключения qBittorrent от отказа распознавания.
- Обеспечить игнорирование немедийных файлов, выявление конфликтов (2+ видеофайлов на фильм) и нераспознанных лишних видеофайлов, а также выбор не более одного основного видеофайла для плана.
- Поддержать ручное уточнение названия, года, необязательной версии и временного паттерна имён файлов (со справкой плейсхолдеров и примером исходного файла) с пересчётом без изменения общей конфигурации.
- Обеспечить выгрузку диагностического снимка загрузки в JSON без учётных данных и секретов qBittorrent и передачу подготовленного плана к downstream-подтверждению.

### Non-Goals

- Выполнение переименований в qBittorrent, смена категории, проверка отпечатка снимка, DryRun и запись в SQLite (`apply-processing`).
- Анализ сериалов (`series-analysis`) и аниме (`anime-analysis`), обработка аниме (`anime-processing`).
- Внешний поиск названия (`external-lookup`) и редактирование `config.toml` в Web UI (`configuration`).
- Получение списка загрузок и удаление необработанных загрузок (`download-list`).

## Boundary Commitments

### This Spec Owns

- Многофайловый разбор загрузки фильма по стратегиям `kino_parser.strategies` или по временному ручному паттерну, классификация файлов (основные кандидаты, нераспознанные видео, прочие/немедийные файлы) и форматирование итогового имени фильма в фиксированной конвенции Jellyfin (`internal/mediaparse`).
- Прикладной сервис `movieanalysis.Service` (`internal/usecase/movieanalysis`): чтение метаданных раздачи и списка файлов через потребительский интерфейс `TorrentReader`, построение трёхсостоянийного результата `domain.MovieAnalysisResult`, валидация ручных правок и выбора не более одного основного файла, подготовка предварительного плана `domain.MovieRenamePlan` и формирование диагностического снимка `domain.MovieDiagnosticSnapshot` без секретов.
- Серверные HTTP-маршруты и HTML-шаблон экрана «Анализ фильма» (`GET/POST {prefix}/analysis`, `GET {prefix}/analysis/snapshot`, `POST {prefix}/analysis/apply`) в `internal/web` согласно [screen-map.md](../../design/screen-map.md) и [movie-analysis.html](../../design/mockups/movie-analysis.html).
- Тонкий адаптер qBittorrent для `movieanalysis.TorrentReader` и передача зависимостей в существующий `web.Dependencies` при вызове `web.NewHandler` в `cmd/zamazka`.

### Out of Boundary

- Изменение состояния загрузок в qBittorrent, файловой системы и таблиц SQLite во время анализа или пересчёта.
- Исполнение подтверждённого плана, проверка отпечатка, DryRun и запись истории (`apply-processing`).
- Точки входа для `serial` и `anime` в `/analysis` (продолжают возвращать `501 Not Implemented` через существующий fallback, пока не реализованы `series-analysis` и `anime-analysis`).
- Получение списка загрузок и удаление раздач (`download-list`), внешний поиск названия (`external-lookup`).

### Allowed Dependencies

Направление импортов строго следует [structure.md](../../steering/structure.md):
- `internal/domain` — только стандартная библиотека; содержит новые DTO анализа фильма (`MovieAnalysisRequest`, `MovieAnalysisResult`, `MovieRenamePlan`, `MovieDiagnosticSnapshot`).
- `internal/mediaparse` — новый `movie_parser.go` зависит только от `internal/domain` и стандартной библиотеки и принимает чистые структуры `ParseStrategy` и `MediaExtensions` через `NewMovieParser` (legacy-импорт `internal/infra/config` остаётся изолированным в существующем `name_parser.go` до этапов `series-analysis` и `anime-analysis`).
- `internal/usecase/movieanalysis` — зависит только от `internal/domain`, `internal/mediaparse` и стандартной библиотеки; объявляет минимальный потребительский интерфейс `TorrentReader`, не импортирует `internal/infra/qbittorrent/*` и изолирован от legacy-пакета `internal/usecase/processor`.
- `internal/web` — зависит от `internal/domain`, `internal/usecase/environment`, `internal/usecase/downloads` и стандартной библиотеки; объявляет минимальный потребительский интерфейс `MovieAnalysisService` в `web.Dependencies`, не импортирует `internal/infra/*` и `internal/usecase/movieanalysis`.
- `cmd/zamazka` — точка сборки: маппит `cfg.Kino.Strategies` и `cfg.NameParser.Extensions` в чистые структуры `mediaparse`, связывает `qbtypes.Client` через адаптер `qbMovieAnalysisAdapter`, `mediaparse.NewMovieParser` и `movieanalysis.NewService`, передавая результат в `web.Dependencies` при вызове `web.NewHandler`.

### Revalidation Triggers

- Изменение структуры `domain.DownloadSelection` или URL-контракта `{prefix}/analysis` в `download-list`.
- Введение общего контракта подтверждённого плана и отпечатка при проектировании `apply-processing` (потребует подключения `MovieApplyHandler`).
- Добавление кнопки «Подобрать название» рядом с полем названия при проектировании `external-lookup`.
- Устранение legacy-зависимости `mediaparse` от `internal/infra/config`.

## Architecture

### Existing Architecture Analysis

- В `internal/web/downloads.go` маршрут `GET {prefix}/analysis` валидирует `type` и `hash`, формирует `domain.DownloadSelection` и передаёт его в `deps.AnalysisHandler`; при `nil` рендерит `handoff_unavailable.html` (`501`).
- В `internal/usecase/processor/analyze.go` `ProcessTorrentAnalysis` читает только `GetFiles`, не запрашивает метаданные раздачи, не классифицирует файлы и возвращает плоский `domain.KinoAnalysisResult` либо `error`.
- В `internal/mediaparse/name_parser.go` `UniversalParser.Parse` останавливается на первом совпавшем файле любой природы без фильтрации по `VideoExtensions()`.
- В `cmd/zamazka/main.go` `processor.Service` не инстанцируется; `connection.Client` может быть `nil`, если стартовый вход в qBittorrent не удался.

### Architecture Pattern & Boundary Map

Используется слоистая архитектура с инверсией зависимостей на потребительских интерфейсах (`MovieAnalysisService` в `internal/web`, `TorrentReader` в `internal/usecase/movieanalysis`) и тонким адаптером qBittorrent в `cmd/zamazka`.

```mermaid
flowchart LR
    Browser[Браузер] --> Web[Веб слой internal web]
    Web --> MovieSvc[Интерфейс MovieAnalysisService]
    Web -.-> ApplyHandoff[Точка передачи в apply]
    MovieAnalyzer[Сервис movieanalysis] -.-> MovieSvc
    MovieAnalyzer --> Parser[Парсер фильмов mediaparse]
    MovieAnalyzer --> TorrentPort[Интерфейс TorrentReader]
    Wiring[Точка сборки cmd zamazka] --> Web
    Wiring --> MovieAnalyzer
    Wiring --> QBitAdapter[Адаптер qBittorrent]
    QBitAdapter -.-> TorrentPort
    QBitAdapter --> QBitV3[Клиент qbittorrent v3]
    QBitV3 --> QBitServer[Сервер qBittorrent]
```

**Ключевые архитектурные решения** (обоснование альтернатив — в [research.md](research.md)):
- Единый вход `AnalyzeMovie(ctx, MovieAnalysisRequest)` обслуживает и первичный `GET`, и ручной пересчёт `POST`, гарантируя отсутствие расхождений в классификации и конвенции Jellyfin.
- Размещение в самостоятельном пакете `internal/usecase/movieanalysis` с узким потребительским интерфейсом `TorrentReader` полностью изолирует новую логику от legacy-пакета `internal/usecase/processor` (`QBitClient` на `qbtypes.Client`).
- Диагностический снимок формируется как санитизированный JSON-объект `MovieDiagnosticSnapshot` по белому списку полей без доступа к `config.QBittorrent`.
- Подтверждение плана на экране анализа передаётся в подключённый сервис `applyprocessing` (или в тестовый перехватчик `MovieApplyHandler`; при отсутствии обоих рендерится fallback `501 Not Implemented` через `handoff_unavailable.html`).

### Technology Stack

| Слой | Выбор / Версия | Role in Feature | Notes |
|---|---|---|---|
| Web UI | `net/http`, `html/template`, `go:embed`, Bulma 1.0.4 | Рендер экрана анализа фильма, форма пересчёта, отдача JSON-снимка | Без JS и CDN, по [ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md) |
| Прикладной слой | Go 1.25.7 (`internal/usecase/movieanalysis`) | Оркестрация анализа, валидация правок и выбора основного файла, снимок | Только `internal/domain`, `internal/mediaparse`, stdlib |
| Парсер имён | Go 1.25.7 (`internal/mediaparse`) | Многофайловый разбор кино, фильтрация видео, конвенция Jellyfin | Переиспользует `TranslatePattern` и `ExtractMetadata` |
| Инфраструктура | `internal/infra/qbittorrent/v3` через адаптер в `cmd/zamazka` | Чтение метаданных раздачи и списка файлов (read-only) | SQLite и мутации qBittorrent не вызываются |

## File Structure Plan

### Directory Structure

```text
internal/
├── domain/
│   └── dto_movie_analysis.go         # DTO запроса, результата, кандидатов, плана и снимка фильма
├── mediaparse/
│   └── movie_parser.go               # Пофайловый разбор фильма, классификация расширений, Jellyfin-имя, плейсхолдеры
├── usecase/
│   └── movieanalysis/
│       ├── service.go                # Service, интерфейс TorrentReader, логика 3 состояний и пересчёта
│       └── service_test.go           # Модульные тесты анализа, конфликтов, ручного пересчёта и отсутствия секретов в снимке
├── web/
│   ├── movie_analysis.go             # HTTP-обработчики GET/POST /analysis, GET /analysis/snapshot, POST /analysis/apply
│   ├── movie_analysis_test.go        # httptest + goquery тесты маршрутов, состояний, валидации и снимка
│   └── templates/
│       └── movie_analysis.html       # Серверный шаблон трёх состояний, конфликтов и ручной правки по макету
cmd/
└── zamazka/
    ├── analysis_adapter.go           # Общий адаптер qbtypes.Client -> movieanalysis/seriesanalysis/animeanalysis.TorrentReader
    └── analysis_adapter_test.go      # Тесты маппинга ошибок и данных раздачи в адаптере
```

### Modified Files

- `internal/web/handler.go` — добавление `MovieAnalysis MovieAnalysisService` и `MovieApplyHandler` в `Dependencies`, регистрация шаблона `movie_analysis.html` и маршрутов `POST {prefix}/analysis`, `GET {prefix}/analysis/snapshot`, `POST {prefix}/analysis/apply`.
- `internal/web/downloads.go` — диспетчеризация `handleAnalysisHandoff`: для `domain.CategoryKino` при подключённом `h.movieAnalysis` вызов `h.handleMovieAnalysisPage`, для остальных типов — прежний `h.analysisHandler` или `501 Not Implemented`.
- `cmd/zamazka/main.go` — маппинг `cfg.Kino.Strategies` и `cfg.NameParser.Extensions`, сборка `mediaparse.NewMovieParser(...)`, `movieanalysis.NewService(...)` и передача в `web.Dependencies.MovieAnalysis`.

## System Flows

```mermaid
sequenceDiagram
    participant U as Браузер
    participant W as WebHandler
    participant M as MovieAnalyzer
    participant P as MovieParser
    participant Q as qBittorrent

    U->>W: GET /analysis?type=kino&hash=H
    W->>M: AnalyzeMovie(ctx, MovieAnalysisRequest)
    M->>Q: GetDownload(hash) + GetFiles(hash)
    alt qBittorrent недоступен
        Q-->>M: ErrAnalysisQBittorrentUnavailable
        M-->>W: ErrAnalysisQBittorrentUnavailable
        W-->>U: Ошибка подключения без плана
    else Загрузка найдена
        Q-->>M: Download + Files
        M->>P: ClassifyFiles + ParseStrategies
        P-->>M: Candidates + Unrecognized + NonMedia + Strategy
        M-->>W: MovieAnalysisResult (success | conflicts | unrecognized)
        W-->>U: HTML-страница по состоянию
    end
```

Поток пересчёта (`POST {prefix}/analysis`) повторяет чтение актуального списка файлов из qBittorrent, валидирует непустой `pattern` (и выбор не более одного основного видеофайла), применяет ручной паттерн и явные поля пользователя (`title`, `year`, `version`) поверх извлечённых значений и возвращает обновлённый `MovieAnalysisResult` без записи в конфигурацию, qBittorrent или SQLite.

## Requirements Traceability

| Requirement | Summary | Components | Interfaces | Flows |
|---|---|---|---|---|
| 1.1 | Показ ошибки подключения при недоступности qBittorrent | `MovieAnalyzer`, `Web Movie Analysis Handler` | `MovieAnalysisService.AnalyzeMovie` | GET / POST `/analysis` |
| 1.2 | Не создавать план обогащения при недоступности qBittorrent | `MovieAnalyzer`, `Web Movie Analysis Handler` | `MovieAnalysisResult.Plan == nil` | GET / POST `/analysis` |
| 1.3 | Показ предупреждений и нестыковок анализа | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisResult.Warnings`, `Conflicts` | GET / POST `/analysis` |
| 1.4 | Предупреждение о неполном распознавании или нестыковках | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisStateConflicts` | GET / POST `/analysis` |
| 1.5 | Возможность уточнения сведений и разрешения нестыковок | `movie_analysis.html`, `Web Movie Analysis Handler` | `MovieAnalysisRequest` | POST `/analysis` |
| 2.1 | Получение файлов выбранной загрузки и её категории | `MovieAnalyzer`, `qbMovieAnalysisAdapter` | `TorrentReader.GetDownload` | GET / POST `/analysis` |
| 2.2 | Показ сводки распознавания и доступ к полному составу файлов | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisResult.AllFiles` | GET / POST `/analysis` |
| 2.3 | Показ распознанных названия, года и версии (в т.ч. при нестыковках) | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisResult.Title/Year/Version` | GET / POST `/analysis` |
| 2.4 | Не изменять загрузку в qBittorrent при анализе | `MovieAnalyzer`, `TorrentReader` | Read-only интерфейс `TorrentReader` | Весь поток анализа |
| 2.5 | Не изменять историю обогащений при анализе | `MovieAnalyzer` | Отсутствие зависимости на `MediaRepository` | Весь поток анализа |
| 2.6 | Показ сработавшего паттерна имён файлов стратегии | `MovieParser`, `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisResult.MatchedPattern` | GET `/analysis` |
| 3.1 | *(deprecated: предварительный выбор режима снят)* | — | — | — |
| 3.2 | *(deprecated: выбор режима снят)* | — | — | — |
| 4.1 | Проверка настроенных стратегий фильма в порядке приоритета | `MovieParser`, `MovieAnalyzer` | `ParseMovieWithStrategies` | GET `/analysis` |
| 4.2 | Использование результата первой распознавшей стратегии | `MovieParser` | `ParseMovieWithStrategies` | GET `/analysis` |
| 4.3 | Показ предлагаемого имени фильма Jellyfin в плане переименования | `MovieParser`, `MovieAnalyzer`, `movie_analysis.html` | `FormatMovieTargetName`, `MovieRenamePlan` | GET / POST `/analysis` |
| 4.4 | Сообщение о недоступности плана, если итоговое имя не сформировано | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisResult.PlanUnavailableReason` | GET / POST `/analysis` |
| 4.5 | Перевод в состояние полного отказа при отсутствии подходящей стратегии | `MovieParser`, `MovieAnalyzer` | `MovieAnalysisStateUnrecognized` | GET `/analysis` |
| 4.6 | Не создавать план при полном отказе до успешного ручного пересчёта | `MovieAnalyzer` | `MovieAnalysisResult.Plan == nil` | GET / POST `/analysis` |
| 5.1 | Редактирование временного паттерна без изменения общей конфигурации | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisRequest.Pattern` | POST `/analysis` |
| 5.2 | Подстановка сработавшего паттерна для редактирования | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisResult.EditablePattern` | GET `/analysis` |
| 5.3 | Подстановка паттерна первой стратегии при полном отказе | `MovieAnalyzer` | `MovieParser.DefaultMoviePattern` | GET `/analysis` |
| 5.4 | Показ поддерживаемых плейсхолдеров паттерна и их назначения | `MovieParser`, `movie_analysis.html` | `SupportedMoviePlaceholders` | GET / POST `/analysis` |
| 5.5 | Отклонение пустого паттерна при ручном уточнении / пересчёте | `MovieAnalyzer`, `Web Movie Analysis Handler` | `ErrAnalysisEmptyPattern` | POST `/analysis` |
| 5.6 | Пояснение об обязательности паттерна при пустом вводе | `Web Movie Analysis Handler`, `movie_analysis.html` | `ValidationError` | POST `/analysis` |
| 5.7 | Обновление состояния и итогового имени при успешном пересчёте | `MovieAnalyzer`, `Web Movie Analysis Handler` | `AnalyzeMovie` | POST `/analysis` |
| 5.8 | Сообщение о неудаче пересчёта или недоступности имени | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisResult.PlanUnavailableReason` | POST `/analysis` |
| 5.9 | Возможность задать или исправить название, год и необязательную версию | `movie_analysis.html`, `Web Movie Analysis Handler` | `MovieAnalysisRequest` | POST `/analysis` |
| 5.10 | Подстановка распознанных значений в поля редактирования | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisResult.Title/Year/Version` | GET / POST `/analysis` |
| 6.1 | Подготовка плана при однозначном распознавании или выборе основного видео | `MovieAnalyzer` | `MovieAnalysisResult.Plan` | GET / POST `/analysis` |
| 6.2 | Использование в плане только сведений текущего анализа / последнего пересчёта | `MovieAnalyzer` | `MovieAnalysisResult.Plan` | GET / POST `/analysis` |
| 6.3 | Использование ручного паттерна и введённых полей в конвенции Jellyfin | `MovieAnalyzer`, `MovieParser` | `FormatMovieTargetName` | POST `/analysis` |
| 6.4 | Передача подготовленного плана пользователю для проверки и подтверждения | `movie_analysis.html`, `Web Movie Analysis Handler` | `POST /analysis/apply` (`MovieApplyHandler`) | POST `/analysis/apply` |
| 7.1 | Игнорирование немедийных файлов вне настроенных расширений | `MovieParser` | `ClassifyMovieFiles` | GET / POST `/analysis` |
| 7.2 | Представление результата в одном из трёх состояний без ошибки qBittorrent | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisState` | GET / POST `/analysis` |
| 7.3 | Разграничение нестыковок плана/выбора и выпадающих лишних видеофайлов | `MovieAnalyzer`, `movie_analysis.html` | `RecognizedVideos`, `UnrecognizedVideos` | GET / POST `/analysis` |
| 7.4 | Назначение роли файлам (основной или пропустить), не более одного основного | `MovieAnalyzer`, `Web Movie Analysis Handler` | `ErrAnalysisMultipleMainVideos`, `SelectedMainFile` | POST `/analysis` |
| 7.5 | Формирование плана только для выбранного основного видео с пропуском лишних | `MovieAnalyzer` | `MovieRenamePlan.Changes`, `SkippedFiles` | POST `/analysis` |
| 8.1 | Показ примера исходного пути/имени файла при нестыковках и отказе | `MovieAnalyzer`, `movie_analysis.html` | `MovieAnalysisResult.SampleFile` | GET / POST `/analysis` |
| 8.2 | Скачивание диагностического снимка (имя, категория, пути, правила, ошибки) | `MovieAnalyzer`, `Web Movie Analysis Handler` | `BuildDiagnosticSnapshot` | GET `/analysis/snapshot` |
| 8.3 | Исключение учётных данных и секретов qBittorrent из снимка | `MovieAnalyzer`, `MovieDiagnosticSnapshot` | Белый список полей снимка | GET `/analysis/snapshot` |

## Components and Interfaces

| Component | Domain / Layer | Intent | Req Coverage | Key Dependencies | Contracts |
|---|---|---|---|---|---|
| `Domain DTOs` | `internal/domain` | Типы запроса, 3 состояний результата, кандидатов, плана и снимка | 1.3, 2.2, 2.3, 6.1, 7.2, 7.3, 8.2 | stdlib | State |
| `MovieParser` | `internal/mediaparse` | Классификация файлов, разбор кино по стратегиям/паттерну, конвенция Jellyfin | 2.6, 4.1–4.5, 5.3, 5.4, 6.3, 7.1 | `internal/domain` (P0) | Service |
| `MovieAnalyzer` | `internal/usecase/movieanalysis` | Оркестрация анализа, пересчёта, разрешения конфликтов и снимка без мутаций | 1.1–1.5, 2.1–2.6, 4.1–4.6, 5.1–5.10, 6.1–6.4, 7.1–7.5, 8.1–8.3 | `TorrentReader` (P0), `MovieParser` (P0) | Service |
| `Web Movie Analysis Handler` | `internal/web` | Серверный рендер экрана анализа, валидация форм пересчёта и отдача снимка | 1.1–1.5, 2.2, 2.3, 2.6, 4.3–4.5, 5.1–5.10, 6.4, 7.2–7.4, 8.1–8.3 | `MovieAnalysisService` (P0), `MovieApplyHandler` (P1) | API |
| `qbMovieAnalysisAdapter` | `cmd/zamazka` | Трансляция `qbtypes.Client` и его ошибок в `movieanalysis.TorrentReader` | 1.1, 2.1, 2.4 | `qbtypes.Client` (P0) | Service |

### Domain Layer

#### Domain DTOs (`internal/domain/dto_movie_analysis.go`)

| Field | Detail |
|---|---|
| Intent | Единые доменные контракты запроса, результата анализа, плана переименования и диагностического снимка фильма |
| Requirements | 1.3, 2.2, 2.3, 6.1, 7.2, 7.3, 8.2 |

**Responsibilities & Constraints**
- Определяет перечисления состояний `MovieAnalysisState` (`success`, `conflicts`, `unrecognized`) и ролей файлов (`main`, `skip`, `unrecognized`, `ignored_non_media`, `auxiliary_media`).
- Не содержит инфраструктурных тегов qBittorrent или секретных полей конфигурации.

**Contracts**: State [x]

```go
type MovieAnalysisState string

const (
	MovieAnalysisStateSuccess      MovieAnalysisState = "success"
	MovieAnalysisStateConflicts    MovieAnalysisState = "conflicts"
	MovieAnalysisStateUnrecognized MovieAnalysisState = "unrecognized"
)

type MovieAnalysisRequest struct {
	TorrentHash      string
	ManualSubmitted  bool
	Pattern          string
	Title            string
	Year             string
	Version          string
	SelectedMainFile string
}
```

### Parser Layer

#### MovieParser (`internal/mediaparse/movie_parser.go`)

| Field | Detail |
|---|---|
| Intent | Многофайловый разбор фильма по стратегиям или ручному паттерну с классификацией расширений и форматированием Jellyfin |
| Requirements | 2.6, 4.1, 4.2, 4.3, 4.4, 4.5, 5.3, 5.4, 6.3, 7.1 |

**Responsibilities & Constraints**
- Классифицирует все файлы раздачи на видеофайлы (`VideoExtensions`), прочие медиафайлы (`AudioExtensions` + `SubtitleExtensions`) и немедийные файлы (вне настроенных расширений, игнорируются без ошибок по 7.1).
- Перебирает `kino_parser.strategies` в порядке приоритета (4.1) до первой стратегии, совпавшей хотя бы с одним видеофайлом (4.2), затем прогоняет **все** видеофайлы через выбранную стратегию (или ручной `file_pattern`), разделяя их на распознанных кандидатов и нераспознанные лишние видеофайлы.
- Предоставляет `FormatMovieTargetName(title, year, version, ext string) (string, bool)` по конвенции Jellyfin (`Title (Year) - Version.ext`, `Title (Year).ext`, `Title - Version.ext`, `Title.ext`; если `title == ""` — возвращает `"", false`).
- Предоставляет `SupportedMoviePlaceholders()` (`%t`, `%y`, `%v`, `%*`) и `DefaultMoviePattern()` (паттерн первой стратегии фильма).

**Contracts**: Service [x]

```go
type ParseStrategy struct {
	Name          string
	HasRootFolder bool
	FolderPattern string
	FilePattern   string
}

type MediaExtensions struct {
	Video     []string
	Audio     []string
	Subtitles []string
}

type MovieFileClassification struct {
	VideoFiles     []string
	AuxiliaryMedia []string
	NonMediaFiles  []string
}

type MovieVideoMatch struct {
	Path    string
	Title   string
	Year    string
	Version string
}

type MovieParseOutcome struct {
	MatchedStrategyName string
	MatchedPattern      string
	MatchedVideos       []MovieVideoMatch
	UnrecognizedVideos  []string
}
```

**Implementation Notes**
- Integration: переиспользует существующие `ExtractMetadata` и очистку разделителей из `name_parser.go`, не изменяя поведение `UniversalParser.Parse` для сериалов и аниме.
- Validation: `FormatMovieTargetName` нормализует пробелы и отклоняет/очищает разделители пути (`/`, `\`) в пользовательском вводе.
- Risks: если в `kino_parser.strategies` нет ни одной стратегии, `DefaultMoviePattern()` возвращает безопасный шаблон по умолчанию `"%t (%y)"`.

### Application Layer

#### MovieAnalyzer (`internal/usecase/movieanalysis/service.go`)

| Field | Detail |
|---|---|
| Intent | Оркестрация анализа фильма, пересчёта с ручными правками, разрешения конфликта видеофайлов и сборки снимка |
| Requirements | 1.1–1.5, 2.1–2.6, 4.1–4.6, 5.1–5.10, 6.1–6.4, 7.1–7.5, 8.1–8.3 |

**Responsibilities & Constraints**
- Работает строго в режиме read-only: не вызывает методы мутации qBittorrent и не обращается к `MediaRepository` (2.4, 2.5).
- Читает свойства раздачи (`Name`, `Category`, `Size`) и список файлов с размерами через потребительский интерфейс `TorrentReader` (2.1).
- Определяет состояние результата:
  - `unrecognized`: нет видеофайлов, либо ни одна стратегия (или ручной паттерн) не распознала ни один видеофайл. План не создаётся (`Plan == nil`), `EditablePattern` заполняется первой стратегией (5.3).
  - `conflicts`: распознан хотя бы 1 видеофайл, но `len(MatchedVideos) >= 2`, либо `len(UnrecognizedVideos) >= 1`, либо отсутствует `Title` или `Year` (неполное распознавание). По умолчанию предвыбирает первый самый крупный распознанный видеофайл, если `SelectedMainFile` не передан; при `SelectedMainFile == "__none__"` (пользователь пропустил все) план не создаётся.
  - `success`: ровно 1 распознанный видеофайл, 0 нераспознанных видеофайлов, заполнены `Title` и `Year`, итоговое имя Jellyfin сформировано.
- При ручном пересчёте (`ManualSubmitted == true`): отклоняет пустой `Pattern` с sentinel-ошибкой `ErrAnalysisEmptyPattern` (5.5–5.6); накладывает непустые `Title`/`Year`/`Version` пользователя поверх результата разбора (5.7, 6.3).
- При формировании `MovieRenamePlan.Changes[].TargetPath` сохраняется относительный каталог исходного файла (`path.Dir` нормализованного `SourcePath`), если файл находится внутри папки торрента (аналогично `series-analysis`), чтобы переименование не выносило видеофайл в корень `SavePath` в отрыве от сопутствующих файлов. Для однофайловых раздач `TargetPath` совпадает с `TargetName`.
- При формировании диагностического снимка `BuildDiagnosticSnapshot(ctx, hash)` собирает только `torrent_hash`, `torrent_name`, `category`, относительные пути файлов, действующие правила разбора (имена и паттерны стратегий, расширения) и текущие предупреждения/нестыковки/ошибки (8.2), полностью исключая конфигурацию подключения qBittorrent (8.3).

**Dependencies**
- Inbound: `Web Movie Analysis Handler` — вызов анализа, пересчёта и снимка (P0).
- Outbound: `TorrentReader` — получение данных раздачи и файлов (P0).
- Outbound: `*mediaparse.MovieParser` — разбор и правила (P0).

**Contracts**: Service [x]

```go
type TorrentDownload struct {
	Hash     string
	Name     string
	Category string
	Size     int64
}

type TorrentFile struct {
	Name string
	Size int64
}

type TorrentReader interface {
	GetDownload(ctx context.Context, hash string) (TorrentDownload, error)
	GetFiles(ctx context.Context, hash string) ([]TorrentFile, error)
}
```

Sentinel-ошибки объявлены в `internal/domain` (`errors_analysis.go`), чтобы `web`, сервис и адаптер проверяли их через `errors.Is` без взаимных импортов:
- `domain.ErrAnalysisQBittorrentUnavailable` — qBittorrent недоступен или сессия недействительна.
- `domain.ErrAnalysisQBittorrentRejected` — отказ сервера qBittorrent (HTTP 4xx/5xx).
- `domain.ErrAnalysisDownloadNotFound` — загрузка с указанным хешем отсутствует в qBittorrent.
- `domain.ErrAnalysisEmptyPattern` — при ручном пересчёте передан пустой паттерн.
- `domain.ErrAnalysisMultipleMainVideos` — выбрано более одного основного видеофайла.

### Web & Wiring Layer

#### Web Movie Analysis Handler (`internal/web/movie_analysis.go`, `handler.go`, `downloads.go`, `templates/movie_analysis.html`)

| Field | Detail |
|---|---|
| Intent | Серверный рендер экрана анализа фильма в 3 состояниях, обработка форм пересчёта/выбора файла и скачивание снимка |
| Requirements | 1.1–1.5, 2.2, 2.3, 2.6, 4.3–4.5, 5.1–5.10, 6.4, 7.2–7.4, 8.1–8.3 |

**Responsibilities & Constraints**
- Определяет минимальный потребительский интерфейс `MovieAnalysisService`:
  - `AnalyzeMovie(ctx context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error)`
  - `BuildMovieSnapshot(ctx context.Context, req domain.MovieAnalysisRequest) (domain.MovieDiagnosticSnapshot, error)`
- Маршруты под `h.prefix`:
  - `GET/HEAD {prefix}/analysis?type=kino&hash=...` — первичный анализ (при `type=serial|anime` делегирует в прежний `AnalysisHandler` / `501`).
  - `POST {prefix}/analysis` — пересчёт с ручными полями (`title`, `year`, `version`, `pattern`), выбором роли видеофайлов (`role_<index>` / `main_file`, проверка не более одного основного файла) и перерисовкой результата.
  - `GET {prefix}/analysis/snapshot?type=kino&hash=...` (при ручной правке дополнительно `manual=1&pattern=...&title=...&year=...&version=...&main_file=...`) — отдача JSON-снимка с `Content-Disposition: attachment; filename="snapshot-<hashPrefix>.json"`.
  - `POST {prefix}/analysis/apply` — передача подготовленного плана в `deps.MovieApplyHandler` (если `nil` — рендер `handoff_unavailable.html` со статусом `501`).
- Шаблон `movie_analysis.html` следует вложенной раскладке [screen-map.md](../../design/screen-map.md) (кнопка «‹ Назад» в «Загрузки» с `?type=kino`, без нижнего меню) и визуальной структуре [movie-analysis.html](../../design/mockups/movie-analysis.html) на классах Bulma CSS без клиентского JS.

#### qbMovieAnalysisAdapter (`cmd/zamazka/analysis_adapter.go`, `cmd/zamazka/main.go`)

| Field | Detail |
|---|---|
| Intent | Адаптация `qbtypes.Client` к `movieanalysis.TorrentReader` с маппингом транспортных ошибок и обработкой `client == nil` |
| Requirements | 1.1, 2.1, 2.4 |

**Responsibilities & Constraints**
- При `client == nil` возвращает `domain.ErrAnalysisQBittorrentUnavailable`.
- Получает список раздач категории `CategoryMoviePending` (или всех раздач при пустой категории) и находит нужную по `hash`; при отсутствии возвращает `domain.ErrAnalysisDownloadNotFound`.
- Маппит `*qbtypes.AuthError`, `*qbtypes.ConnectionError` и `context.DeadlineExceeded` в `domain.ErrAnalysisQBittorrentUnavailable`.

## Error Handling

### Error Strategy

- **Ошибки подключения к qBittorrent (`ErrAnalysisQBittorrentUnavailable`):** отображаются на экране анализа как баннер ошибки подключения без блока плана обогащения (1.1, 1.2), с кнопкой возврата в «Загрузки».
- **Исчезнувшая раздача (`ErrAnalysisDownloadNotFound`):** вложенное сообщение о том, что загрузка больше не найдена в qBittorrent, со ссылкой «Вернуться к загрузкам» (по `screen-map.md`).
- **Ошибки валидации формы (`ErrAnalysisEmptyPattern`, `ErrAnalysisMultipleMainVideos`):** перерисовывают страницу анализа (HTTP `422 Unprocessable Entity` или `200` с сохранёнными введёнными полями и заметным баннером пояснения), не теряя введённые пользователем `title`, `year`, `version` и не ломая текущую форму.
- **Отказ распознавания / недоступность итогового имени:** не являются HTTP-ошибкой сервера — отображаются штатными состояниями `unrecognized` / `conflicts` с подсказкой причины, примером файла, формой правки и кнопкой скачивания снимка.

## Testing Strategy

- **Unit Tests (`internal/mediaparse/movie_parser_test.go`):**
  - Классификация файлов: игнорирование немедийных файлов (`.nfo`, `.txt`, `.jpg`) и отделение прочих медиа от видеокандидатов (7.1).
  - Приоритетный перебор стратегий `kino_parser.strategies`, возврат первой сработавшей стратегии и её паттерна (2.6, 4.1, 4.2).
  - Многофайловый разбор: выявление 2+ конкурирующих видеофайлов и нераспознанных лишних видео (7.2, 7.3).
  - Форматирование имени Jellyfin с годом/версией/без года и отказ при пустом названии (4.3, 4.4, 6.3).
- **Unit / Component Tests (`internal/usecase/movieanalysis/service_test.go`):**
  - Три состояния результата (`success`, `conflicts`, `unrecognized`) и разграничение с `ErrAnalysisQBittorrentUnavailable` (1.1, 1.2, 4.5, 4.6, 7.2).
  - Ручной пересчёт: подстановка сработавшего паттерна или паттерна 1-й стратегии, отклонение пустого паттерна, обновление результата при успешном пересчёте, неизменность `config.Config` и отсутствие вызовов мутации/БД (2.4, 2.5, 5.1–5.10).
  - Выбор не более одного основного видеофайла (`ErrAnalysisMultipleMainVideos`) и формирование плана только для выбранного файла с пропуском лишних (7.4, 7.5).
  - Генерация `MovieDiagnosticSnapshot` и проверка отсутствия полей/значений секретов qBittorrent (`username`, `password`, `address`) (8.2, 8.3).
- **Web Integration Tests (`internal/web/movie_analysis_test.go`):**
  - `httptest` + `goquery`: рендер всех трёх состояний под `basePath`, проверка справки плейсхолдеров, примера файла, состава файлов (1.3–1.5, 2.2, 2.3, 5.4, 8.1).
  - `POST /analysis`: пересчёт, ошибка пустого паттерна, выбор основного файла, передача плана на `/analysis/apply` (`501` при `MovieApplyHandler == nil`) (5.5–5.8, 6.4, 7.4).
  - `GET /analysis/snapshot`: заголовки скачивания и валидный JSON без секретов (8.2, 8.3).
  - `GET /analysis?type=serial&hash=...`: сохранение прежнего поведения `501 Not Implemented` без регрессии.
- **Adapter Tests (`cmd/zamazka/analysis_adapter_test.go`):**
  - Обработка `client == nil`, маппинг сетевых/auth ошибок в `ErrAnalysisQBittorrentUnavailable` и отсутствующего хеша в `ErrAnalysisDownloadNotFound`.
