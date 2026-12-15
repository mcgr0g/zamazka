# Технический проект: series-analysis

## Overview

**Назначение:** Пользователь открывает выбранную загрузку сериала (включая простые аниме-раздачи без внешних дорожек) из списка загрузок и получает детерминированный анализ без побочных эффектов: одно из трёх состояний результата («Получится», «Нестыковки», «Не распознано»), распознанные название, сезон и сработавший паттерн имён файлов, проверку непрерывности эпизодов, по-эпизодное разрешение конфликтов (`≤ 1` основного видео на серию), ручное уточнение с пересчётом, предпросмотр плана обогащения в конвенции Jellyfin и скачивание диагностического снимка без секретов.

**Пользователи:** Владелец медиатеки через серверный Web UI (`internal/web`) на телефоне и десктопе.

**Влияние на систему:** Подключает экран анализа сериала к точке входа `{prefix}/analysis?type=serial&hash=...`, выделяет общие ошибки анализа в `internal/domain` и общие чистые примитивы классификации файлов в `internal/mediaparse`, добавляет парсер сериалов (`SeriesParser`), самостоятельный чистый пакет `internal/usecase/seriesanalysis`, единую диспетчеризацию `/analysis`, `/analysis/snapshot` и `/analysis/apply` в `internal/web` и общий адаптер чтения раздачи из qBittorrent в `cmd/zamazka`.

### Goals

- Обеспечить многофайловый разбор сериала и простых аниме-раздач по стратегиям `[[serial_parser.strategies]]` или ручному паттерну с проверкой непрерывности эпизодов и тремя состояниями результата.
- Отделить ошибки подключения/отсутствия загрузки в qBittorrent от отказа распознавания и нестыковок без побочных эффектов в qBittorrent, на диске и в SQLite.
- Реализовать по-эпизодное разрешение конфликтов (не более одного основного видео на серию), допуск частичной сборки и ручной пересчёт названия, сезона и временного паттерна.
- Реализовать экран анализа сериала по правилам `screen-map.md` (единый блок «План обогащения», диапазон серий, пример файла, справка плейсхолдеров, JSON-снимок без секретов, действия «Пробный запуск (DryRun)» и «Применить» с fallback `501`).

### Non-Goals

- Выполнение переименований в qBittorrent, смена категории, проверка отпечатка, фактический запуск DryRun и запись истории (`apply-processing`).
- Сложные аниме-раздачи с внешними звуковыми дорожками, субтитрами, шрифтами, `extra`, постером и переупаковкой `mkvmerge` (`anime-analysis`, `anime-processing`).
- Внешний поиск названия по кнопке «Подобрать название» (`external-lookup`), создание `.nfo` (`post-actions`) и редактирование `config.toml` (`configuration`).

## Boundary Commitments

### This Spec Owns

- Чистый многофайловый разбор сериалов по стратегиям `serial_parser.strategies` и ручному паттерну, нормализацию двузначных номеров сезона/эпизода и форматирование имени Jellyfin `Название - SXXEXX.ext` (`internal/mediaparse`).
- Выделение общих доменных ошибок анализа (`internal/domain`) и общих чистых примитивов классификации расширений (`internal/mediaparse`) с обновлением существующих потребителей в `movieanalysis`, `web` и `cmd/zamazka` без совместимых шимов.
- Прикладной сервис `seriesanalysis.Service` (`internal/usecase/seriesanalysis`): чтение метаданных и файлов через read-only интерфейс `TorrentReader`, проверка непрерывности эпизодов, группировка конфликтов по номеру эпизода, валидация ручных правок, подготовка предварительного плана `domain.SeriesRenamePlan` и санитизированного снимка `domain.SeriesDiagnosticSnapshot`.
- Серверный экран анализа сериала, по-эпизодный выбор ролей, скачивание JSON-снимка и передача плана в опциональный `SeriesApplyHandler` (`internal/web`), а также сборка зависимостей в `cmd/zamazka`.

### Out of Boundary

- Изменение состояния загрузок в qBittorrent, файловой системы и таблиц SQLite во время анализа или пересчёта.
- Исполнение подтверждённого плана, проверка отпечатка снимка и запись истории (`apply-processing`).
- Обработка `type=anime` в `/analysis` (продолжает возвращать `501 Not Implemented` до реализации `anime-analysis`).
- Получение списка загрузок и удаление раздач (`download-list`), внешний поиск названия (`external-lookup`).

### Allowed Dependencies

- `internal/domain` — только стандартная библиотека; содержит доменные DTO сериала и общие sentinel-ошибки анализа.
- `internal/mediaparse` — новые файлы `media_files.go` и `series_parser.go` зависят только от `internal/domain` и стандартной библиотеки; `name_parser.go` с legacy-зависимостью на `internal/infra/config` не импортируется из `seriesanalysis`.
- `internal/usecase/seriesanalysis` — зависит только от `internal/domain`, `internal/mediaparse` и стандартной библиотеки; объявляет минимальный интерфейс `TorrentReader` без импорта `internal/infra/qbittorrent/*` и `internal/usecase/processor`.
- `internal/web` — зависит от `internal/domain`, `internal/usecase/environment`, `internal/usecase/downloads` и стандартной библиотеки; объявляет потребительский интерфейс `SeriesAnalysisService` в `web.Dependencies`, не импортирует `internal/infra/*` и `internal/usecase/seriesanalysis`.
- `cmd/zamazka` — точка сборки: маппит `cfg.Serial.Strategies` и `cfg.Extensions.Extensions` в чистые структуры `mediaparse`, связывает `qbtypes.Client` через общий адаптер `qbAnalysisClient`, `mediaparse.NewSeriesParser` и `seriesanalysis.NewService`.

### Revalidation Triggers

- Изменение структуры `domain.DownloadSelection` или URL-контракта `{prefix}/analysis` в `download-list`.
- Введение общего версионированного плана и отпечатка (`ADR-001`) в `apply-processing` (заменит временные `MovieApplyHandler` и `SeriesApplyHandler`).
- Добавление кнопки «Подобрать название» рядом с полем названия при проектировании `external-lookup`.
- Отказ от `UniversalParser` при полном вытеснении `internal/usecase/processor`.

## Architecture

### Existing Architecture Analysis

- В `internal/web/downloads.go` `handleAnalysisHandoff` обрабатывает только `CategoryKino`, а для `CategorySerial` возвращает `501 Not Implemented`.
- В `internal/web/handler.go` маршруты `POST /analysis`, `GET /analysis/snapshot` и `POST /analysis/apply` подключены напрямую к movie-обработчикам.
- В `internal/mediaparse/movie_parser.go` уже реализованы чистые структуры `ParseStrategy` и `MediaExtensions`, но при `HasRootFolder = true` совпадение файла не требует обязательного совпадения `FolderPattern`, что несовместимо со стратегией `serial_parser` вида `folder_pattern = "%t TV-%s"`, `file_pattern = "%* %e.%*"`.
- В `internal/domain/errors_movie_analysis.go` и `cmd/zamazka/movie_analysis_adapter.go` логика ошибок и чтения раздачи из qBittorrent дублируется для следующего типа контента.

### Architecture Pattern & Boundary Map

Используется слоистая архитектура с инверсией зависимостей на потребительских интерфейсах (`SeriesAnalysisService` в `internal/web`, `TorrentReader` в `internal/usecase/seriesanalysis`) и общим read-only адаптером qBittorrent в `cmd/zamazka`.

```mermaid
flowchart LR
    Browser[Браузер] --> Web[Веб слой internal web]
    Web --> SeriesSvc[Интерфейс SeriesAnalysisService]
    Web -.-> ApplyHandoff[Опциональный SeriesApplyHandler]
    SeriesAnalyzer[Сервис seriesanalysis] -.-> SeriesSvc
    SeriesAnalyzer --> Parser[Парсер сериалов mediaparse]
    SeriesAnalyzer --> TorrentPort[Интерфейс TorrentReader]
    Wiring[Точка сборки cmd zamazka] --> Web
    Wiring --> SeriesAnalyzer
    Wiring --> QBitAdapter[Общий адаптер qBittorrent]
    QBitAdapter -.-> TorrentPort
    QBitAdapter --> QBitV3[Клиент qbittorrent v3]
    QBitV3 --> QBitServer[Сервер qBittorrent]
```

**Ключевые архитектурные решения** (обоснование альтернатив — в [research.md](research.md)):
- Обобщение общих sentinel-ошибок анализа (`errors_analysis.go`), примитивов классификации файлов (`media_files.go`) и read-only чтения раздачи в `cmd/zamazka` с чистым обновлением потребителей `movieanalysis` без шимов.
- Раздельные `SeriesParser` и `SeriesAnalyzer`: строгая проверка `FolderPattern` при `HasRootFolder = true`, извлечение общей корневой папки из путей видеофайлов, проверка непрерывности на интервале от минимального до максимального найденного эпизода и сохранение относительных подкаталогов в `TargetPath`.
- По-эпизодная карта выбора основного видео в `SeriesAnalysisRequest` и единая диспетчеризация `/analysis`, `/analysis/snapshot` и `/analysis/apply` в `internal/web` с двумя кнопками («Пробный запуск (DryRun)» и «Применить» / «Применить частичную сборку»).

### Technology Stack

| Слой | Выбор / Версия | Role in Feature | Notes |
|---|---|---|---|
| Web UI | Go `net/http`, `html/template`, `go:embed`, Bulma 1.0.4 | Рендер экрана анализа сериала, пересчёт, JSON-снимок, передача в apply | Серверный HTML без клиентского JS по `ADR-002` и `screen-map.md` |
| Прикладной слой | Go 1.25.7 (`internal/usecase/seriesanalysis`) | Оркестрация анализа, непрерывность эпизодов, конфликты, снимок | Только `internal/domain`, `internal/mediaparse`, stdlib |
| Парсер имён | Go 1.25.7 (`internal/mediaparse`) | Многофайловый разбор серий, классификация файлов, `SXXEXX` Jellyfin | Переиспользует `ExtractMetadata` и общие хелперы `media_files.go` |
| Инфраструктура | `internal/infra/qbittorrent/v3` через адаптер в `cmd/zamazka` | Read-only чтение свойств раздачи и списка файлов | Без вызовов мутации и без доступа к SQLite |

## File Structure Plan

### Directory Structure

```text
internal/
├── domain/
│   ├── errors_analysis.go              # Общие sentinel-ошибки анализа и валидации (заменяет errors_movie_analysis.go)
│   └── dto_series_analysis.go          # DTO запроса, 3 состояний, эпизодов, плана и снимка сериала
├── mediaparse/
│   ├── media_files.go                  # Общие чистые типы ParseStrategy, MediaExtensions и классификация файлов
│   ├── series_parser.go                # SeriesParser: стратегии с корневой папкой, ручной паттерн, формат SXXEXX
│   └── series_parser_test.go           # Модульные тесты парсера сериалов, подкаталогов и форматирования Jellyfin
├── usecase/
│   └── seriesanalysis/
│       ├── service.go                  # Service, интерфейс TorrentReader, непрерывность, конфликты и снимок
│       └── service_test.go             # Тесты 3 состояний, пропусков, по-эпизодных конфликтов, пересчёта и снимка
├── web/
│   ├── series_analysis.go              # Обработчики GET/POST /analysis, GET /analysis/snapshot, POST /analysis/apply для serial
│   ├── series_analysis_test.go         # httptest + goquery тесты экрана сериала, валидации, снимка и apply
│   └── templates/
│       └── series_analysis.html        # Серверный шаблон анализа сериала по screen-map.md и макетам
cmd/
└── zamazka/
    ├── analysis_adapter.go             # Общий read-only адаптер qbtypes.Client для movieanalysis и seriesanalysis (заменяет movie_analysis_adapter.go)
    └── analysis_adapter_test.go        # Тесты маппинга ошибок и данных раздачи (заменяет movie_analysis_adapter_test.go)
```

### Modified Files

- `internal/mediaparse/movie_parser.go` — перенос общих типов `ParseStrategy`, `MediaExtensions`, `ClassifyMovieFiles` и строковых хелперов на базу `media_files.go` без изменения публичного поведения `MovieParser`.
- `internal/usecase/movieanalysis/service.go`, `service_test.go` — переход с `domain.ErrMovie*` на `domain.ErrAnalysis*`.
- `internal/web/handler.go` — добавление `SeriesAnalysis SeriesAnalysisService` и `SeriesApplyHandler` в `Dependencies`, регистрация `series_analysis.html` и единых маршрутов диспетчеризации `handleAnalysisPost`, `handleAnalysisSnapshotGet`, `handleAnalysisApplyPost`.
- `internal/web/downloads.go` — маршрутизация `domain.CategorySerial` в `handleAnalysisHandoff` при подключённом `h.seriesAnalysis`.
- `internal/web/movie_analysis.go`, `movie_analysis_test.go` — обновление на `domain.ErrAnalysis*`, вынесение диспетчеров анализа и проверка совместимости `kino` при подключении `serial`.
- `cmd/zamazka/main.go` — сборка `mediaparse.NewSeriesParser(...)`, `seriesanalysis.NewService(...)` и передача в `web.Dependencies.SeriesAnalysis`.

## System Flows

```mermaid
sequenceDiagram
    participant U as Браузер
    participant W as WebHandler
    participant S as SeriesAnalyzer
    participant P as SeriesParser
    participant Q as qBittorrent

    U->>W: GET /analysis?type=serial&hash=H
    W->>S: AnalyzeSeries(ctx, SeriesAnalysisRequest)
    S->>Q: GetDownload(hash) + GetFiles(hash)
    alt qBittorrent недоступен
        Q-->>S: ErrAnalysisQBittorrentUnavailable
        S-->>W: ErrAnalysisQBittorrentUnavailable
        W-->>U: Баннер ошибки подключения без плана
    else Загрузка найдена
        Q-->>S: Download + Files
        S->>P: ClassifyFiles + ParseStrategies
        P-->>S: MatchedEpisodes + Unrecognized + NonMedia + Strategy
        S-->>W: SeriesAnalysisResult (success | conflicts | unrecognized)
        W-->>U: HTML-страница анализа сериала
    end
```

Поток пересчёта (`POST {prefix}/analysis` с `type=serial`) повторно запрашивает актуальную раздачу и файлы из qBittorrent, валидирует непустой `pattern` и ограничение `≤ 1` основного файла на каждый спорный эпизод, применяет ручной паттерн и явные поля пользователя (`title`, `season`) поверх результата разбора и перерисовывает страницу без изменений в конфигурации, qBittorrent и SQLite. Кнопки «Пробный запуск (DryRun)» и «Применить» отправляют подготовленный план на `POST {prefix}/analysis/apply`.

## Requirements Traceability

| Requirement | Summary | Components | Interfaces | Flows |
|---|---|---|---|---|
| 1.1 | Ошибка подключения при недоступности qBittorrent | `SeriesAnalyzer`, `Web Series Analysis Handler` | `SeriesAnalysisService.AnalyzeSeries` | GET / POST `/analysis` |
| 1.2 | Не создавать план при недоступности qBittorrent | `SeriesAnalyzer`, `Web Series Analysis Handler` | `SeriesAnalysisResult.Plan == nil` | GET / POST `/analysis` |
| 1.3 | Показ предупреждений и нестыковок | `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisResult.Warnings`, `Conflicts` | GET / POST `/analysis` |
| 1.4 | Предупреждение при неполном распознавании или нестыковках | `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisStateConflicts` | GET / POST `/analysis` |
| 1.5 | Возможность уточнения сведений и разрешения нестыковок | `series_analysis.html`, `Web Series Analysis Handler` | `SeriesAnalysisRequest` | POST `/analysis` |
| 2.1 | Получение файлов и категории выбранной загрузки | `SeriesAnalyzer`, `qbAnalysisClient` | `TorrentReader.GetDownload`, `GetFiles` | GET / POST `/analysis` |
| 2.2 | Показ сводки и доступ к полному составу файлов | `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisResult.AllFiles` | GET / POST `/analysis` |
| 2.3 | Показ распознанного названия, включая нестыковки | `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisResult.Title` | GET / POST `/analysis` |
| 2.4 | Показ распознанного сезона и структуры эпизодов | `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisResult.Season`, `EpisodeGroups` | GET / POST `/analysis` |
| 2.5 | Показ сработавшего паттерна имён файлов стратегии | `SeriesParser`, `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisResult.MatchedPattern` | GET `/analysis` |
| 2.6 | Не изменять загрузку в qBittorrent при анализе | `SeriesAnalyzer`, `TorrentReader` | Read-only `TorrentReader` | Весь поток анализа |
| 2.7 | Не изменять историю обогащений при анализе | `SeriesAnalyzer` | Нет зависимости на `MediaRepository` | Весь поток анализа |
| 3.1 | *(deprecated: предварительный выбор режима снят)* | — | — | — |
| 3.2 | *(deprecated: выбор режима снят)* | — | — | — |
| 4.1 | Проверка настроенных стратегий сериала по приоритету | `SeriesParser`, `SeriesAnalyzer` | `ParseSeriesWithStrategies` | GET `/analysis` |
| 4.2 | Использование результата первой совпавшей стратегии | `SeriesParser` | `ParseSeriesWithStrategies` | GET `/analysis` |
| 4.3 | Показ первого и последнего итоговых имён Jellyfin | `SeriesParser`, `SeriesAnalyzer`, `series_analysis.html` | `FormatSeriesTargetName`, `SeriesRenamePlan` | GET / POST `/analysis` |
| 4.4 | Сообщение о недоступности плана при неудаче сборки имён | `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisResult.PlanUnavailableReason` | GET / POST `/analysis` |
| 4.5 | Состояние полного отказа при 0 совпавших видеофайлов | `SeriesParser`, `SeriesAnalyzer` | `SeriesAnalysisStateUnrecognized` | GET / POST `/analysis` |
| 4.6 | Отсутствие плана в состоянии полного отказа до пересчёта | `SeriesAnalyzer` | `SeriesAnalysisResult.Plan == nil` | GET / POST `/analysis` |
| 5.1 | Редактирование временного паттерна без изменения конфигурации | `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisRequest.Pattern` | POST `/analysis` |
| 5.2 | Возможность задать или исправить название и сезон | `series_analysis.html`, `Web Series Analysis Handler` | `SeriesAnalysisRequest.Title`, `Season` | POST `/analysis` |
| 5.3 | Подстановка сработавшего паттерна стратегии для правки | `SeriesAnalyzer` | `SeriesAnalysisResult.EditablePattern` | GET `/analysis` |
| 5.4 | Подстановка паттерна 1-й стратегии при полном отказе | `SeriesAnalyzer`, `SeriesParser` | `DefaultSeriesPattern` | GET `/analysis` |
| 5.5 | Подстановка распознанных названия и сезона в поля правки | `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisResult.Title`, `Season` | GET / POST `/analysis` |
| 5.6 | Показ поддерживаемых плейсхолдеров и их назначения | `SeriesParser`, `series_analysis.html` | `SupportedSeriesPlaceholders` | GET / POST `/analysis` |
| 5.7 | Отклонение пустого паттерна при ручном пересчёте | `SeriesAnalyzer` | `ErrAnalysisEmptyPattern` | POST `/analysis` |
| 5.8 | Пояснение об обязательности паттерна при пустом вводе | `Web Series Analysis Handler`, `series_analysis.html` | `ValidationError` | POST `/analysis` |
| 5.9 | Обновление состояния и итоговых имён при успешном пересчёте | `SeriesAnalyzer`, `Web Series Analysis Handler` | `AnalyzeSeries` | POST `/analysis` |
| 5.10 | Сообщение о неудаче пересчёта или недоступности имён | `SeriesAnalyzer`, `series_analysis.html` | `PlanUnavailableReason`, `Warnings` | POST `/analysis` |
| 6.1 | Подготовка плана при чистом успехе или частичной сборке | `SeriesAnalyzer` | `SeriesAnalysisResult.Plan` | GET / POST `/analysis` |
| 6.2 | Использование только сведений текущего анализа / пересчёта | `SeriesAnalyzer` | `SeriesAnalysisResult.Plan` | GET / POST `/analysis` |
| 6.3 | Применение ручного паттерна, названия и сезона в формате Jellyfin | `SeriesAnalyzer`, `SeriesParser` | `FormatSeriesTargetName` | POST `/analysis` |
| 6.4 | Передача подготовленного плана к проверке и подтверждению | `series_analysis.html`, `Web Series Analysis Handler` | `POST /analysis/apply` (`SeriesApplyHandler`) | POST `/analysis/apply` |
| 7.1 | Игнорирование немедийных файлов вне настроенных расширений | `MediaFiles`, `SeriesParser` | `ClassifyMediaFiles` | GET / POST `/analysis` |
| 7.2 | Проверка непрерывности эпизодов, перевод в нестыковки | `SeriesAnalyzer` | `SeriesAnalysisStateConflicts`, `MissingEpisodes` | GET / POST `/analysis` |
| 7.3 | Три состояния результата, диапазон имён и полный перечень | `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisState`, `AllFiles` | GET / POST `/analysis` |
| 7.4 | Разграничение элементов в плане с оговоркой и выпадающих видео | `SeriesAnalyzer`, `series_analysis.html` | `EpisodeGroups`, `UnrecognizedVideos` | GET / POST `/analysis` |
| 7.5 | По-эпизодный выбор ролей (`main`/`skip`), `≤ 1` основного на серию | `SeriesAnalyzer`, `Web Series Analysis Handler` | `ErrAnalysisMultipleMainVideos`, `EpisodeSelections` | POST `/analysis` |
| 7.6 | Частичная сборка плана только по выбранным основным эпизодам | `SeriesAnalyzer` | `SeriesRenamePlan.Changes`, `SkippedFiles` | POST `/analysis` |
| 8.1 | Показ примера исходного пути/имени при нестыковках и отказе | `SeriesAnalyzer`, `series_analysis.html` | `SeriesAnalysisResult.SampleFile` | GET / POST `/analysis` |
| 8.2 | Скачивание JSON-снимка (имя, категория, пути, правила, ошибки) | `SeriesAnalyzer`, `Web Series Analysis Handler` | `BuildSeriesSnapshot` | GET `/analysis/snapshot` |
| 8.3 | Исключение учётных данных и секретов qBittorrent из снимка | `SeriesAnalyzer`, `SeriesDiagnosticSnapshot` | Белый список полей снимка | GET `/analysis/snapshot` |

## Components and Interfaces

| Component | Domain / Layer | Intent | Req Coverage | Key Dependencies | Contracts |
|---|---|---|---|---|---|
| `Domain DTOs & Errors` | `internal/domain` | Общие ошибки анализа и DTO результата, эпизодов, плана и снимка сериала | 1.1–1.4, 2.2–2.4, 5.7, 6.1, 7.2–7.6, 8.2 | stdlib | State |
| `MediaFiles & SeriesParser` | `internal/mediaparse` | Общая классификация расширений, многофайловый разбор серий, формат `SXXEXX` Jellyfin | 2.5, 4.1–4.5, 5.4, 5.6, 6.3, 7.1 | `internal/domain` (P0) | Service |
| `SeriesAnalyzer` | `internal/usecase/seriesanalysis` | Оркестрация анализа, проверка непрерывности, по-эпизодные конфликты и снимок | 1.1–1.5, 2.1–2.7, 4.1–4.6, 5.1–5.10, 6.1–6.4, 7.1–7.6, 8.1–8.3 | `TorrentReader` (P0), `SeriesParser` (P0) | Service |
| `Web Series Analysis Handler` | `internal/web` | Диспетчеризация `/analysis`, экран 3 состояний, формы пересчёта/выбора и снимок | 1.1–1.5, 2.2–2.5, 4.3–4.5, 5.1–5.10, 6.4, 7.2–7.5, 8.1–8.3 | `SeriesAnalysisService` (P0), `SeriesApplyHandler` (P1) | API |
| `qbAnalysisClient` | `cmd/zamazka` | Общий read-only адаптер `qbtypes.Client` для `movieanalysis` и `seriesanalysis` | 1.1, 2.1, 2.6 | `qbtypes.Client` (P0) | Service |

### Domain Layer

#### Domain DTOs & Errors (`internal/domain/errors_analysis.go`, `internal/domain/dto_series_analysis.go`)

| Field | Detail |
|---|---|
| Intent | Единые доменные ошибки анализа и контракты трёхсостоянийного анализа сериала, плана и снимка |
| Requirements | 1.1–1.4, 2.2–2.4, 5.7, 6.1, 7.2–7.6, 8.2 |

**Responsibilities & Constraints**
- `errors_analysis.go` заменяет `errors_movie_analysis.go` и определяет общие sentinel-ошибки для проверки через `errors.Is`:
  - `ErrAnalysisQBittorrentUnavailable`
  - `ErrAnalysisDownloadNotFound`
  - `ErrAnalysisEmptyPattern`
  - `ErrAnalysisMultipleMainVideos`
- `dto_series_analysis.go` определяет состояния `SeriesAnalysisState` (`success`, `conflicts`, `unrecognized`), роли файлов (`main`, `skip`, `unrecognized`, `ignored_non_media`, `auxiliary_media`), запрос с по-эпизодным выбором и ручными полями, группы эпизодов, предварительный план `SeriesRenamePlan` и санитизированный `SeriesDiagnosticSnapshot`.

**Contracts**: State [x]

```go
type SeriesAnalysisState string

const (
	SeriesAnalysisStateSuccess      SeriesAnalysisState = "success"
	SeriesAnalysisStateConflicts    SeriesAnalysisState = "conflicts"
	SeriesAnalysisStateUnrecognized SeriesAnalysisState = "unrecognized"
)

type SeriesFileRole string

const (
	SeriesFileRoleMain            SeriesFileRole = "main"
	SeriesFileRoleSkip            SeriesFileRole = "skip"
	SeriesFileRoleUnrecognized    SeriesFileRole = "unrecognized"
	SeriesFileRoleIgnoredNonMedia SeriesFileRole = "ignored_non_media"
	SeriesFileRoleAuxiliaryMedia  SeriesFileRole = "auxiliary_media"
)

type SeriesEpisodeSelection struct {
	EpisodeNumber int
	SelectedFile  string // "__none__" чтобы пропустить весь спорный эпизод
	SelectedFiles []string
}

type SeriesAnalysisRequest struct {
	TorrentHash       string
	ManualSubmitted   bool
	Pattern           string
	Title             string
	Season            string
	EpisodeSelections []SeriesEpisodeSelection
}
```

### Parser Layer

#### MediaFiles & SeriesParser (`internal/mediaparse/media_files.go`, `internal/mediaparse/series_parser.go`)

| Field | Detail |
|---|---|
| Intent | Общая классификация расширений и многофайловый разбор сериалов/простых аниме с нормализацией `SXXEXX` |
| Requirements | 2.5, 4.1–4.5, 5.4, 5.6, 6.3, 7.1 |

**Responsibilities & Constraints**
- `media_files.go` выносит общие чистые структуры `ParseStrategy`, `MediaExtensions`, `PlaceholderDoc`, `FileClassification` и методы классификации/очистки путей без импорта `internal/infra/config` (`movie_parser.go` переиспользует их напрямую).
- `SeriesParser.ParseSeriesWithStrategies(videoFiles []string)`:
  - Вычисляет общий корневой каталог по видеофайлам (`detectCommonRootFolder`: непустое первое звено пути при совпадении у всех видеофайлов; иначе `""`).
  - Проверяет стратегии `serial_parser.strategies` по приоритету (4.1). Если `HasRootFolder == true`: при отсутствии корневого каталога стратегия пропускается; при непустом `FolderPattern` его совпадение с корневой папкой (`ExtractMetadata(commonRoot, folderPat)`) обязательно (чтобы широкие маски вроде `%* %e.%*` не перехватывали чужие раздачи).
  - Для каждого видеофайла сопоставляет `FilePattern` с полным базовым именем файла **с расширением** (`path.Base(slashPath)`, аналогично `UniversalParser`, а не `baseNameWithoutExt`): это обязательно для штатных стратегий 2 (`%t TV-%s %e.%*`) и 3 (`%* %e.%*`), где точка перед `%*` опирается на расширение, а для масок без `.%*` `TranslatePattern` автоматически добавляет `.*$`.
  - Объединяет поля файла и корневой папки через `coalesce(fileMeta[...], folderMeta[...])` для `title`, `season` и `episode` (`Title` очищается `cleanExtractedField`, `Season` и `Episode` проверяются как неотрицательные целые через `strconv.Atoi`), требуя непустой корректный `episode`.
  - Первая стратегия, распознавшая хотя бы один видеофайл с непустым номером эпизода (4.2), применяется ко всем видеофайлам раздачи, разделяя их на `MatchedVideos` и `UnrecognizedVideos`.
- `SeriesParser.ParseSeriesWithPattern(videoFiles []string, pattern string)`: сопоставляет `path.Base(slashPath)` (с расширением) с заданным вручную шаблоном; при отсутствии токена `%e` выставляет `MissingEpisodeToken = true`, а ошибка или отсутствие корректного `episode` отправляет файл в `UnrecognizedVideos`.
- `FormatSeriesTargetName(title, season, episode, ext string) (string, bool)`: формирует `{Title} - S{Season}E{Episode}{ext}`, где `Title` санитизирован, а `Season` и `Episode` распознаны как неотрицательные целые и дополнены нулём до 2 цифр (`fmt.Sprintf("%02d", n)`). Возвращает `"", false` при пустом `title`, `season` или `episode`.
- `SupportedSeriesPlaceholders()`: `%t` (Название сериала), `%s` (Номер сезона), `%e` (Номер серии, обязателен для разбора), `%v` (Версия или качество, опционально), `%*` (Прочий текст).

**Contracts**: Service [x]

```go
type SeriesVideoMatch struct {
	Path      string
	Title     string
	Season    string
	SeasonNum int
	HasSeason bool
	Episode   string
	EpisodeNum int
}

type SeriesParseOutcome struct {
	MatchedStrategyName string
	MatchedPattern      string
	MissingEpisodeToken bool
	MatchedVideos       []SeriesVideoMatch
	UnrecognizedVideos  []string
}
```

### Application Layer

#### SeriesAnalyzer (`internal/usecase/seriesanalysis/service.go`)

| Field | Detail |
|---|---|
| Intent | Оркестрация анализа сериала, проверки непрерывности, по-эпизодных конфликтов и JSON-снимка |
| Requirements | 1.1–1.5, 2.1–2.7, 4.1–4.6, 5.1–5.10, 6.1–6.4, 7.1–7.6, 8.1–8.3 |

**Responsibilities & Constraints**
- Работает строго в режиме read-only: не мутирует qBittorrent и не обращается к `MediaRepository` (2.6, 2.7).
- Валидация входа до обращения к qBittorrent:
  - При `ManualSubmitted && strings.TrimSpace(req.Pattern) == ""` возвращает `domain.ErrAnalysisEmptyPattern` (5.7).
  - При наличии в `req.EpisodeSelections` любой группы с `len(SelectedFiles) > 1` возвращает `domain.ErrAnalysisMultipleMainVideos` (7.5).
- Читает метаданные раздачи (`Hash`, `Name`, `Category`, `Size`, `Progress`, `State`) и список файлов через `TorrentReader` (2.1).
- Классифицирует файлы на `VideoFiles`, `AuxiliaryMedia` (`audio`/`subtitles` — не вызывают конфликтов эпизодов) и `IgnoredNonMedia` (7.1).
- До ветвления состояний вычисляет общие поля для `conflicts` и `unrecognized`:
  - `EditablePattern`: при `req.ManualSubmitted == true` сохраняет `strings.TrimSpace(req.Pattern)`, иначе использует `outcome.MatchedPattern`, а при его отсутствии — `DefaultSeriesPattern()` (5.3, 5.4).
  - `SampleFile`: выбирает первый файл из `VideoFiles`, при их отсутствии — первый из `AllFiles`, иначе `dl.Name` (8.1).
- Состояние `unrecognized`: нет видеофайлов либо `len(MatchedVideos) == 0`. `Plan = nil`, `EditablePattern` и `SampleFile` уже заполнены; при `req.ManualSubmitted == true` сохраняет введённые пользователем `Title = strings.TrimSpace(req.Title)` и `Season = strings.TrimSpace(req.Season)` (5.5, 5.10). При `MissingEpisodeToken` добавляется явное предупреждение об обязательности `%e` (5.10).
- При наличии `len(MatchedVideos) >= 1`:
  - Определяет `Title` и `Season` (ручные непустые значения пользователя из `req` перекрывают извлечённые; при расхождении извлечённых сезонов без ручного `req.Season` фиксирует конфликт смешанных сезонов и оставляет `Plan = nil` с `PlanUnavailableReason` до уточнения сезона).
  - Группирует `MatchedVideos` по `EpisodeNum` (сортировка по возрастанию `EpisodeNum`). Для каждой группы с `>= 2` файлами без явного выбора предвыбирает крупнейший по размеру файл (при равенстве — первый лексикографически).
  - Проверяет непрерывность эпизодов на интервале `[minEp .. maxEp]`, формируя `MissingEpisodes []int` (7.2).
  - Формирует `SeriesRenamePlan` по выбранным основным файлам (в `TargetPath` сохраняется исходный относительный каталог `path.Dir(src)` + `TargetName`, в плане фиксируются `FirstTargetName`, `LastTargetName`, `RangeSummary`, `SkippedFiles`, `MissingEpisodes`, `PartialAssembly`).
  - Определяет `State = success`, только если: нет конфликтов (`>= 2` видео на эпизод), `len(MissingEpisodes) == 0`, `len(UnrecognizedVideos) == 0`, нет расхождения сезонов, заполнены `Title` и `Season`, и `Plan != nil`. Иначе `State = conflicts`.
  - Если `dl.Progress < 1`, выставляет `IsIncomplete = true` и добавляет информационное предупреждение (без блокировки анализа и без искажения статуса чистой структуры эпизодов).
- `BuildSeriesSnapshot` собирает `SeriesDiagnosticSnapshot` по белому списку полей (8.2, 8.3), полностью исключая учётные данные и адрес qBittorrent.

**Contracts**: Service [x]

```go
type TorrentDownload struct {
	Hash     string
	Name     string
	Category string
	Size     int64
	Progress float64
	State    string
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

### Web & Wiring Layer

#### Web Series Analysis Handler (`internal/web/series_analysis.go`, `handler.go`, `downloads.go`, `templates/series_analysis.html`)

| Field | Detail |
|---|---|
| Intent | Серверный рендер экрана анализа сериала по `screen-map.md`, обработка пересчёта, по-эпизодного выбора и снимка |
| Requirements | 1.1–1.5, 2.2–2.5, 4.3–4.5, 5.1–5.10, 6.4, 7.2–7.5, 8.1–8.3 |

**Responsibilities & Constraints**
- Потребительские интерфейсы в `internal/web`:
  - `SeriesAnalysisService`: `AnalyzeSeries`, `BuildSeriesSnapshot`.
  - `SeriesApplyHandler func(w http.ResponseWriter, r *http.Request, plan domain.SeriesRenamePlan, dryRun bool)` (опционально; при `nil` отвечает `501 Not Implemented` через `handoff_unavailable.html`).
- Единая маршрутизация в `internal/web` (маршруты `/analysis*` регистрируются в `handler.go` при `h.downloads != nil || h.movieAnalysis != nil || h.seriesAnalysis != nil`):
  - `GET/HEAD {prefix}/analysis`: `CategorySerial` → `handleSeriesAnalysisGet`, `CategoryKino` → `handleMovieAnalysisGet`, иначе → `AnalysisHandler` / `501`.
  - `POST {prefix}/analysis`: диспетчер `handleAnalysisPost` по `type` (`serial` / `kino`).
    - Для `type=serial`: `buildSeriesAnalysisRequestFromPost` читает поля формы `type="serial"`, `hash`, `pattern`, `title`, `season` и по-эпизодный выбор из блока конфликтов для каждой группы `i` (`0..N-1`): скрытое `ep_num_{i}` и пары `ep_{i}_path_{j}`, `ep_{i}_role_{j}` (`"main"` / `"skip"` для `j = 0..M-1`). Внутри группы `i` собираются пути с `role == "main"`: `0` выбранных дают `SelectedFile = "__none__"`, `1` — `SelectedFile = path`, `> 1` — заполняют `SelectedFiles` (что вызывает `ErrAnalysisMultipleMainVideos`).
    - При ошибках `422` (`ErrAnalysisEmptyPattern`, `ErrAnalysisMultipleMainVideos`) повторно запрашивает базовое состояние анализа и перерисовывает форму, сохраняя введённые `title`, `season`, `pattern` и выбор эпизодов с заметным `ValidationError` (5.8, 7.5).
  - `GET/HEAD {prefix}/analysis/snapshot`: диспетчер `handleAnalysisSnapshotGet` по `type` (`serial` / `kino`), отдача JSON с `Content-Disposition: attachment; filename="snapshot-<hashPrefix>.json"`.
    - `seriesSnapshotURLForRequest` при `ManualSubmitted == true` добавляет к URL снимка query-параметры `manual=1`, `pattern`, `title`, `season` и повторяемый `ep_sel=<episode>:<path>` (где `<path>` — выбранный файл или `"__none__"`; `buildSeriesSnapshotRequest` разбирает его через `strings.SplitN(..., ":", 2)` для безопасной обработки двоеточий в путях).
  - `POST {prefix}/analysis/apply`: диспетчер `handleAnalysisApplyPost` (`type == "serial"` → `handleSeriesApplyPost`; `type == "kino"` или пустой `type` для совместимости с формой фильма → `handleMovieApplyPost`).
    - Форма плана в `series_analysis.html` передаёт скрытые поля `type="serial"`, `hash`, `title`, `season_code`, `matched_pattern`, `first_target_name`, `last_target_name`, `range_summary`, `partial_assembly` (`"1"`/`"0"`), повторяемое `missing_ep`, индексные переименования `change_ep_{k}`, `change_src_{k}`, `change_dst_path_{k}`, `change_dst_name_{k}` (`k = 0..`), повторяемое `skipped` и кнопку `dry_run` (`"1"` для «Пробный запуск (DryRun)», `"0"` для «Применить» / «Применить частичную сборку»).
    - `handleSeriesApplyPost` проверяет непустой `hash` и наличие хотя бы одного переименования (`len(Changes) > 0`), иначе возвращает `400 Bad Request`; при `SeriesApplyHandler == nil` рендерит `501` через `handoff_unavailable.html` с `DetailLabel: "Диапазон имён Jellyfin"` и `DetailValue: plan.RangeSummary`.
- Шаблон `series_analysis.html` следует [screen-map.md](../../design/screen-map.md) и макетам: без нижнего меню, кнопка `‹ Назад` на `/downloads?type=serial`, короткий заголовок `Анализ сериала` без дублирования имени раздачи, единый блок «План обогащения» (`Название и сезон`, `Категория`, `Переименований`, `Паттерн`, первая и последняя серии со строкой диапазона без префиксов `1-й:`/`Последний:`, раскрываемый полный список файлов), секция «Нестыковки» (спорные эпизоды с выбором `Основной`/`Пропустить` в каждом, пропуски, нераспознанные видео), форма ручной правки (с примером файла и справкой плейсхолдеров), кнопки «Пробный запуск (DryRun)» и «Применить» / «Применить частичную сборку», кнопка скачивания снимка.

#### qbAnalysisClient (`cmd/zamazka/analysis_adapter.go`, `cmd/zamazka/main.go`)

| Field | Detail |
|---|---|
| Intent | Общий read-only адаптер `qbtypes.Client` для `movieanalysis` и `seriesanalysis` без дублирования логики |
| Requirements | 1.1, 2.1, 2.6 |

**Responsibilities & Constraints**
- Единая внутренняя структура `qbAnalysisClient{client, pendingCategory}` выполняет `getDownload` и `getFiles`, обрабатывает `client == nil` и маппит `*qbtypes.AuthError`, `*qbtypes.ConnectionError`, `context.DeadlineExceeded` в `domain.ErrAnalysisQBittorrentUnavailable`, а отсутствие в категории / `404` — в `domain.ErrAnalysisDownloadNotFound`.
- Тонкие обёртки `newQBMovieAnalysisAdapter` и `newQBSeriesAnalysisAdapter` преобразуют результат в целевой тип соответствующего пакета `usecase`.

## Data Models

### Domain Model (`internal/domain/dto_series_analysis.go`)

```go
type SeriesFileEntry struct {
	Path             string
	Size             int64
	Role             SeriesFileRole
	RoleReason       string
	ExtractedTitle   string
	ExtractedSeason  string
	ExtractedEpisode string
	EpisodeNumber    int
	HasEpisode       bool
}

type SeriesEpisodeGroup struct {
	EpisodeNumber int
	EpisodeCode   string // Например, "E01"
	SelectedFile  string
	TargetName    string
	HasConflict   bool
	Videos        []SeriesFileEntry
}

type SeriesRenameChange struct {
	EpisodeNumber int
	SourcePath    string
	TargetPath    string // Относительный каталог + TargetName
	TargetName    string // Базовое имя Jellyfin без каталога
}

type SeriesRenamePlan struct {
	TorrentHash     string
	Title           string
	SeasonCode      string // Например, "S05"
	MatchedPattern  string
	FirstTargetName string
	LastTargetName  string
	RangeSummary    string
	PartialAssembly bool
	MissingEpisodes []int
	Changes         []SeriesRenameChange
	SkippedFiles    []string
}

type SeriesAnalysisResult struct {
	State                 SeriesAnalysisState
	TorrentHash           string
	TorrentName           string
	Category              string
	TotalSize             int64
	TotalFiles            int
	IsIncomplete          bool
	Title                 string
	Season                string
	SeasonCode            string
	MatchedStrategyName   string
	MatchedPattern        string
	EditablePattern       string
	SampleFile            string
	Warnings              []string
	Conflicts             []string
	MissingEpisodes       []int
	EpisodeGroups         []SeriesEpisodeGroup
	UnrecognizedVideos    []SeriesFileEntry
	AuxiliaryMediaFiles   []SeriesFileEntry
	IgnoredNonMediaFiles  []SeriesFileEntry
	AllFiles              []SeriesFileEntry
	Plan                  *SeriesRenamePlan
	PlanUnavailableReason string
}

type SeriesSnapshotStrategy struct {
	Name          string `json:"name"`
	HasRootFolder bool   `json:"has_root_folder"`
	FolderPattern string `json:"folder_pattern,omitempty"`
	FilePattern   string `json:"file_pattern"`
}

type SeriesSnapshotExtensions struct {
	Video     []string `json:"video"`
	Audio     []string `json:"audio"`
	Subtitles []string `json:"subtitles"`
}

type SeriesSnapshotRules struct {
	Strategies     []SeriesSnapshotStrategy `json:"strategies"`
	Extensions     SeriesSnapshotExtensions `json:"extensions"`
	ActivePattern  string                   `json:"active_pattern,omitempty"`
	MatchedPattern string                   `json:"matched_pattern,omitempty"`
}

type SeriesSnapshotFile struct {
	Path string         `json:"path"`
	Size int64          `json:"size"`
	Role SeriesFileRole `json:"role"`
}

type SeriesDiagnosticSnapshot struct {
	GeneratedAt           time.Time            `json:"generated_at"`
	TorrentHash           string               `json:"torrent_hash"`
	TorrentName           string               `json:"torrent_name"`
	Category              string               `json:"category"`
	State                 SeriesAnalysisState  `json:"state"`
	Files                 []SeriesSnapshotFile `json:"files"`
	Rules                 SeriesSnapshotRules  `json:"rules"`
	Warnings              []string             `json:"warnings,omitempty"`
	Conflicts             []string             `json:"conflicts,omitempty"`
	MissingEpisodes       []int                `json:"missing_episodes,omitempty"`
	Errors                []string             `json:"errors,omitempty"`
	PlanUnavailableReason string               `json:"plan_unavailable_reason,omitempty"`
}
```

Санитизированные JSON-теги используются только в структурах диагностического снимка (`SeriesDiagnosticSnapshot` и вложенных `SeriesSnapshot*`) по аналогии с `dto_movie_analysis.go`, полностью исключая поля конфигурации и учётные данные qBittorrent.

## Error Handling

### Error Strategy

- **`domain.ErrAnalysisQBittorrentUnavailable` (`503 Service Unavailable`):** баннер ошибки подключения без блока плана обогащения, кнопка «Повторить» и ссылка возврата в `/downloads?type=serial` (1.1, 1.2).
- **`domain.ErrAnalysisDownloadNotFound` (`404 Not Found`):** сообщение об исчезновении или смене категории загрузки в qBittorrent со ссылкой «Вернуться к загрузкам» (по `screen-map.md`).
- **`domain.ErrAnalysisEmptyPattern`, `domain.ErrAnalysisMultipleMainVideos` (`422 Unprocessable Entity`):** перерисовка формы анализа с сохранением пользовательских `title`, `season`, `pattern` и заметным баннером пояснения (5.8, 7.5).
- **Отказ распознавания / нестыковки / невозможность сформировать имена Jellyfin:** штатные состояния UI `unrecognized` / `conflicts` (HTTP `200`) с причиной, примером файла, формой правки и ссылкой на JSON-снимок (4.4–4.6, 5.10, 8.1–8.2).

## Testing Strategy

- **Unit Tests (`internal/mediaparse/series_parser_test.go`):**
  - Разбор одиночного онгоинга, сизон-паков из `testdata/series_fixtures.toml` и простых аниме-раздач с `HasRootFolder = true` (включая стратегии 2 `%t TV-%s %e.%*` и 3 `%* %e.%*`, сопоставление с полным `path.Base` с расширением и слияние `title`/`season` через `coalesce(fileMeta, folderMeta)`); отказ стратегии 3 при несовпадении `FolderPattern`; ручной разбор паттерном с `.%*` и без него.
  - Классификация немедийных файлов, вспомогательных аудио/субтитров и нераспознанных видеофайлов (7.1).
  - Нормализация `FormatSeriesTargetName` (`S04E01`, `S05E105`, санитизация `/`, `\`, отказ при пустом названии/сезоне/эпизоде).
- **Unit / Component Tests (`internal/usecase/seriesanalysis/service_test.go`):**
  - Проверка ошибок `ErrAnalysisQBittorrentUnavailable`, `ErrAnalysisDownloadNotFound` (`Plan == nil`), неблокирующего флага `IsIncomplete` при `Progress < 1` (1.1, 1.2, 2.1).
  - Три состояния результата: чистый успех (`E01..E12`, одиночный `E05`, вторая часть сезона `E13..E24`), нестыковки (пропуски `[E04]`, несколько видео на эпизод, нераспознанное видео, смешанные сезоны), полный отказ (4.5, 4.6, 7.2–7.4).
  - По-эпизодное разрешение конфликтов: предвыбор крупнейшего файла, валидация `ErrAnalysisMultipleMainVideos`, пропуск отдельного спорного эпизода (`__none__`), частичная сборка `SeriesRenamePlan` с сохранением относительных каталогов (7.5, 7.6).
  - Ручной пересчёт (`ErrAnalysisEmptyPattern`, наложение `Title`/`Season`, сохранение `EditablePattern`, `Title`, `Season` и заполнение `SampleFile` как при `conflicts`, так и при неудачном пересчёте в `unrecognized`, предупреждение при отсутствии `%e`, неизменность конфигурации и отсутствие мутаций) (2.6, 2.7, 5.1–5.10, 6.1–6.3, 8.1).
  - Сериализация `SeriesDiagnosticSnapshot` и проверка отсутствия полей/значений секретов qBittorrent (8.2, 8.3).
- **Web Integration Tests (`internal/web/series_analysis_test.go`):**
  - `httptest` + `goquery`: рендер трёх состояний под `basePath`, проверка отсутствия нижнего меню, кнопки `‹ Назад`, единого блока «План обогащения», диапазона без префиксов `1-й:`/`Последний:`, раскрываемого перечня файлов, примера файла и справки плейсхолдеров (1.3–1.5, 2.2–2.5, 4.3, 5.6, 7.3, 8.1).
  - `POST /analysis`: пересчёт, `422` на пустом паттерне и множественном выборе в эпизоде, перерисовка при сохранении введённых полей; проверка отсутствия регрессии `movie_analysis_test.go` и `501` для `anime` (5.7–5.9, 7.5).
  - `GET /analysis/snapshot`: заголовки вложения и JSON без секретов; `POST /analysis/apply`: fallback `501` при `nil` и вызов `SeriesApplyHandler` для `dry_run=1` и `dry_run=0` (6.4, 8.2, 8.3).
- **Adapter & Wiring Tests (`cmd/zamazka/analysis_adapter_test.go`, `main_test.go`):**
  - Маппинг `nil`-клиента, сетевых/авторизационных ошибок и `404` для обоих типов анализа; проверка сборки `SeriesAnalysis` в `cmd/zamazka` и прохождение `mise run check`.
