# Технический проект: anime-analysis

## Overview

**Назначение:** Пользователь открывает выбранную сложную аниме-загрузку (с внешними звуковыми дорожками и субтитрами в подкаталогах аниме-групп) из списка загрузок и получает детерминированный анализ без изменения qBittorrent и истории: одно из трёх состояний результата («Получится», «Нестыковки», «Не распознано»), распознанные название, сезон, сработавший паттерн, постер и бонусы `extra`, все найденные группы озвучки и субтитров с покрытием и стабильной последовательностью по умолчанию, разрешение конфликтов видеофайлов (`main`/`extra`/`skip`), ручное уточнение с пересчётом, сверку с ранее завершёнными эпизодами сбойной переупаковки для переиспользования готовых MKV, предпросмотр плана обогащения в конвенции Jellyfin и скачивание диагностического снимка без секретов.

**Пользователи:** Владелец медиатеки через серверный Web UI (`internal/web`) на телефоне и десктопе.

- **Влияние на систему:** Подключает экран анализа аниме к маршрутам `{prefix}/analysis?type=anime&hash=...`, `{prefix}/analysis/snapshot` и `{prefix}/analysis/apply`, добавляет чистый парсер аниме (`AnimeParser`) в `internal/mediaparse` и опциональную секцию `[anime_parser.extras]` в `config.toml` (с обновлением эксплуатационного руководства в `docs/operations/configuration.md`), самостоятельный пакет `internal/usecase/animeanalysis`, read-only чтение незавершённой переупаковки (дополнение таблицы `anime_remux_episodes` в стартовой миграции `001_init.up.sql` и `GetIncompleteRemux` в `internal/infra/db`), проверку целостности MKV на диске в `internal/infra/remuxer`, общую диспетчеризацию анализа в `internal/web` и адаптер qBittorrent в `cmd/zamazka`.

### Goals

- Реализовать разбор сложных аниме-раздач по стратегиям `[[anime_parser.strategies]]` или ручному паттерну с классификацией видео, внешних аудио, субтитров, явных бонусов `extra`, постера `poster` и шрифтов, не считая прочие немедийные файлы ошибками эпизодов.
- Автоматически извлекать найденные группы озвучки и субтитров, вычислять покрытие по эпизодам, включать все группы по умолчанию в детерминированной последовательности и позволять уточнять их состав и приоритетный порядок без клиентского JS.
- Обеспечить три состояния результата («Получится», «Нестыковки», «Не распознано»), разграничение нестыковок в плане и выпадающих элементов, разрешение конфликтов нескольких видео на эпизод (`main` `≤ 1` / `extra` / `skip`), ручную правку с пересчётом и диагностический снимок без секретов qBittorrent.
- Обеспечить поэпизодную проверку переиспользования при повторном анализе после незавершённой или сбойной переупаковки (сравнение параметров сборки и целостности готовых MKV на диске без изменения истории и без вызова `mkvmerge`).

### Non-Goals

- Простые аниме-раздачи без внешних звуковых дорожек и субтитров (`series-analysis`).
- Исполнение `flat-rename` или фоновой переупаковки через `mkvmerge`, проверка свободного места и inode, конвертация субтитров в UTF-8, вложение шрифтов, перенос `extra`/постера, создание `.ignore`, тегирование `zamazano` и запись истории (`anime-processing`, `apply-processing`).
- Списки загрузок (`download-list`), редактирование постоянной конфигурации (`configuration`), внешний поиск названия (`external-lookup`) и очистка истории (`processing-history`).

## Boundary Commitments

### This Spec Owns

- Чистый разбор сложного аниме в `internal/mediaparse` (`AnimeParser`): классификация видео/аудио/субтитров, явных бонусов `extra` (по настраиваемым каталогам и маркерам `[anime_parser.extras]` с fallback на встроенные значения по умолчанию), лексикографически первого `poster`, шрифтов `.ttf`/`.otf` и игнорируемых немедийных файлов; извлечение аниме-групп и языка; разбор по стратегиям и ручному паттерну; форматирование целевых имён Jellyfin для `remux` и `flat_rename`.
- Опциональная конфигурация `[anime_parser.extras]` (`directories`, `markers`) в `internal/infra/config` и `config.toml` без нарушения обратной совместимости для существующих пользовательских конфигов (`configuration` Req 6.5) и описание типовых/нетиповых сценариев в `docs/operations/configuration.md`.
- Доменные модели анализа аниме (`internal/domain/dto_anime_analysis.go`): запрос, три состояния, роли файлов, группы озвучки и субтитров, конфликтные эпизоды, отпечаток сборки эпизода, статус переиспользования MKV, подтверждаемый план `AnimeEnrichmentPlan` и санитизированный снимок `AnimeDiagnosticSnapshot`.
- Прикладной сервис `animeanalysis.Service` (`internal/usecase/animeanalysis`): read-only чтение раздачи (`TorrentReader`), чтение незавершённой переупаковки (`RemuxHistoryReader`), проверка целостности готовых MKV (`RemuxArtifactChecker`), непрерывность эпизодов, покрытие групп, валидация конфликтов и ручного ввода, расчёт переиспользования эпизодов и подготовка плана и снимка без мутаций.
- Схема и read-only чтение завершённых эпизодов переупаковки (`anime_remux_episodes` в `001_init.up.sql`, `Repository.GetIncompleteRemux` в `internal/infra/db`) и read-only проверка MKV-файла (`CheckMKV` в `internal/infra/remuxer`).
- Серверный экран анализа аниме, вынесение общей диспетчеризации анализа в `internal/web/analysis_dispatch.go`, опциональный `AnimeApplyHandler` и сборка зависимостей в `cmd/zamazka`.

### Out of Boundary

- Изменение торрентов, категорий, тегов или имён файлов в qBittorrent, создание/удаление файлов на диске и запись в SQLite при анализе или пересчёте.
- Выбор/изменение стратегии обработки (`flat_rename` ↔ `remux`) во время применения, проверка отпечатка снимка перед применением, режим `DryRun` исполнения, запуск `mkvmerge` и запись в `anime_remux_episodes` (`anime-processing`, `apply-processing`).
- Обслуживание экранов списков загрузок (`download-list`) и внешнего поиска названия (`external-lookup`).

### Allowed Dependencies

- `internal/domain` — только стандартная библиотека; содержит доменные DTO анализа аниме, записи контрольной точки переупаковки, статус MKV-файла и общие `ErrAnalysis*`.
- `internal/mediaparse` — `anime_parser.go` и `media_files.go` зависят только от стандартной библиотеки (без импорта `internal/infra/config`).
- `internal/usecase/animeanalysis` — зависит только от `internal/domain`, `internal/mediaparse` и стандартной библиотеки; объявляет минимальные read-only интерфейсы `TorrentReader`, `RemuxHistoryReader` и `RemuxArtifactChecker` без импорта `internal/infra/*` и `internal/usecase/processor`.
- `internal/infra/db` и `internal/infra/remuxer` — удовлетворяют read-only интерфейсам `animeanalysis` неявно через типы `internal/domain` без импорта `internal/usecase/animeanalysis`.
- `internal/web` — зависит от `internal/domain`, `internal/usecase/environment`, `internal/usecase/downloads` и стандартной библиотеки; объявляет `AnimeAnalysisService` и `AnimeApplyHandler` в `web.Dependencies`.
- `cmd/zamazka` — точка сборки: маппит `cfg.Anime.Strategies`, `cfg.Anime.Extras`, `cfg.Extensions.Extensions` и read-only `cfg.AnimeProcessing.Strategy`, связывает `qbAnalysisClient`, `repo`, `remuxer.NewMKVChecker()`, `mediaparse.NewAnimeParser` и `animeanalysis.NewService`.

### Revalidation Triggers

- Изменение структуры `domain.AnimeEnrichmentPlan` или `domain.AnimeCompletedEpisodeRecord` при проектировании `anime-processing` и `apply-processing`.
- Замена временных `*ApplyHandler` на общий контракт версионированного плана и отпечатка (`ADR-001`) в `apply-processing`.
- Добавление кнопки «Подобрать название» рядом с полем названия на экране анализа при проектировании `external-lookup`.
- Изменение формата хранения завершённых эпизодов переупаковки в `anime_remux_episodes` при реализации `anime-processing`.

## Architecture

### Existing Architecture Analysis

- В `internal/usecase/processor/anime_pipeline.go` логика `classifyAnimeFile` и сборки `videoMap`/`audioMap`/`subsMap` смешана с `ProcessFixes`, не читает `anime_parser.strategies`, перезаписывает дубликаты видео на один эпизод, не извлекает группы, бонусы `extra`, постер и шрифты.
- В `internal/domain/errors_analysis.go`, `internal/mediaparse/media_files.go` и `cmd/zamazka/analysis_adapter.go` уже выделены общие примитивы анализа (`ErrAnalysis*`, `ParseStrategy`, `MediaExtensions`, `mediaClassifier`, `qbAnalysisClient`), которые переиспользуются напрямую.
- В `internal/web/movie_analysis.go` размещены общие диспетчеры `handleAnalysisPost`, `handleAnalysisSnapshotGet`, `handleAnalysisApplyPost`, `writeSnapshotJSON` и `snapshotHashPrefix`, а в `internal/web/downloads.go` для `CategoryAnime` сейчас возвращается `501 Not Implemented`.
- В `internal/infra/db/migrations/001_init.up.sql` у таблицы `anime` отсутствует поэпизодное хранение параметров завершённой переупаковки (поскольку проект находится до первого релиза, схема дополняется прямо в `001_init.up.sql`).

### Architecture Pattern & Boundary Map

Используется слоистая архитектура с инверсией зависимостей через узкие потребительские интерфейсы на стороне `internal/usecase/animeanalysis` и `internal/web`.

```mermaid
flowchart LR
    Browser[Браузер] --> Web[Веб слой internal web]
    Web --> AnimeSvc[Интерфейс AnimeAnalysisService]
    Web -.-> ApplyHandoff[Опциональный AnimeApplyHandler]
    AnimeAnalyzer[Сервис animeanalysis] -.-> AnimeSvc
    AnimeAnalyzer --> Parser[Парсер аниме mediaparse]
    AnimeAnalyzer --> TorrentIfc[Интерфейс TorrentReader]
    AnimeAnalyzer --> HistoryIfc[Интерфейс RemuxHistoryReader]
    AnimeAnalyzer --> CheckerIfc[Интерфейс RemuxArtifactChecker]
    Wiring[Точка сборки cmd zamazka] --> Web
    Wiring --> AnimeAnalyzer
    Wiring --> QBitAdapter[Общий адаптер qBittorrent]
    Wiring --> DBRepo[Репозиторий db Repository]
    Wiring --> MKVChecker[Проверка MKV remuxer]
    QBitAdapter -.-> TorrentIfc
    DBRepo -.-> HistoryIfc
    MKVChecker -.-> CheckerIfc
    QBitAdapter --> QBitV3[Клиент qbittorrent v3]
```

**Ключевые архитектурные решения** (обоснование альтернатив — в [research.md](research.md)):
- Самостоятельный `AnimeParser` в `internal/mediaparse/anime_parser.go` поверх общих хелперов `media_files.go`: классификация бонусов `extra` (по настраиваемым `AnimeExtrasRules` с безопасным дефолтом) до группировки эпизодов, выбор первого лексикографически `poster`, сбор шрифтов, извлечение групп и языков из относительных путей и `%g`.
- Управление составом и порядком групп через серверную форму без JS (чекбокс включения + числовой приоритет со стабильной сортировкой).
- Read-only проверка переиспользования сбойной переупаковки (Требование `9`) через таблицу `anime_remux_episodes` в `001_init.up.sql` и легковесную проверку файла + EBML-заголовка в `internal/infra/remuxer` без зависимости от `mkvmerge` в `PATH`.
- Выделение общих веб-диспетчеров анализа в `internal/web/analysis_dispatch.go` для единообразной маршрутизации `kino`, `serial` и `anime`.

### Technology Stack

| Слой | Выбор / Версия | Role in Feature | Notes |
|---|---|---|---|
| Web UI | Go `net/http`, `html/template`, `go:embed`, Bulma 1.0.4 | Рендер экрана анализа аниме, группы, конфликты, пересчёт, JSON-снимок | Серверный HTML без клиентского JS по `ADR-002` и `screen-map.md` |
| Прикладной слой | Go 1.25.7 (`internal/usecase/animeanalysis`) | Оркестрация анализа, непрерывность, покрытие групп, отпечаток сборки и план | Только `internal/domain`, `internal/mediaparse`, stdlib (`crypto/sha256`) |
| Парсер имён | Go 1.25.7 (`internal/mediaparse`) | Многопапочный разбор аниме, `extra`, `poster`, группы, формат Jellyfin | Переиспользует `ExtractMetadata` и `media_files.go` |
| Хранилище (read) | SQLite `modernc.org/sqlite` (`internal/infra/db`) | Read-only чтение контрольных точек сбойной переупаковки (`anime_remux_episodes`) | Стартовая миграция `001_init.up.sql` (pre-release) |
| Проверка MKV | Go stdlib `os` (`internal/infra/remuxer`) | Read-only проверка существования, размера и EBML-заголовка готового MKV | Без запуска внешнего процесса `mkvmerge` |
| Клиент торрентов | `internal/infra/qbittorrent/v3` через `cmd/zamazka` | Read-only чтение метаданных и файлов раздачи категории `ani-raw` | Переиспользует `qbAnalysisClient` |

## File Structure Plan

### Directory Structure

```text
internal/
├── domain/
│   └── dto_anime_analysis.go                # DTO запроса, 3 состояний, групп, extra, отпечатка переупаковки, плана и снимка
├── mediaparse/
│   ├── anime_parser.go                      # AnimeParser: стратегии, ручной паттерн, extra, постер, шрифты, группы, Jellyfin
│   └── anime_parser_test.go                 # Тесты парсера на anime_fixtures.toml, бонусах, группах и именовании
├── usecase/
│   └── animeanalysis/
│       ├── service.go                       # Service, read-only интерфейсы, 3 состояния, конфликты, группы, переиспользование MKV, снимок
│       └── service_test.go                  # Тесты всех сценариев 1.1–9.4 без мутаций qBittorrent и БД
├── infra/
│   └── remuxer/
│       ├── check.go                         # MKVChecker: read-only проверка присутствия, размера и EBML-заголовка MKV
│       └── check_test.go                    # Тесты проверки целого, отсутствующего, пустого и повреждённого MKV
└── web/
    ├── analysis_dispatch.go                 # Общие маршрутизаторы POST /analysis, GET /analysis/snapshot, POST /analysis/apply и writeSnapshotJSON
    ├── anime_analysis.go                    # Обработчики экрана анализа аниме, форм пересчёта/групп/конфликтов, снимка и apply
    ├── anime_analysis_test.go               # httptest + goquery тесты экрана анализа аниме, 422, групп, снимка и 501
    └── templates/
        └── anime_analysis.html              # Серверный шаблон анализа аниме по screen-map.md и anime-analysis.html
```

### Modified Files

- `internal/infra/config/config.go`, `config.toml`, `config_test.go` — выделение `AnimeParserConfig` (`Strategies`, опциональная секция `[anime_parser.extras]` с `directories`, `markers` и проверкой `v.IsSet("anime_parser.extras")`, сохраняющей явные пустые списки пользователя и подставляющей `DefaultAnimeExtrasRules()` только при отсутствии секции).
- `docs/operations/configuration.md` — документация секции `[anime_parser.extras]`, типовых сценариев разбора бонусов (дефолт, кнопка `В extra`, добавление маркера) и нетипового сценария (диагностический снимок для внешнего агента).
- `internal/mediaparse/media_files.go` — перенос `parseNonNegativeInt` из `series_parser.go` для совместного использования в `series_parser.go` и `anime_parser.go`.
- `internal/mediaparse/series_parser.go` — использование общего `parseNonNegativeInt` из `media_files.go`.
- `internal/infra/db/migrations/001_init.up.sql` — добавление таблицы `anime_remux_episodes` в стартовую схему (проект до первого релиза).
- `docs/system/data-model.md` — синхронизация описания таблицы `anime_remux_episodes` в стартовой схеме.
- `internal/infra/db/repository.go` — добавление read-only метода `GetIncompleteRemux(ctx context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error)` для чтения сбойной/незавершённой переупаковки и записей `anime_remux_episodes`.
- `internal/infra/db/db_test.go` — добавление тестов `GetIncompleteRemux` и проверки таблицы `anime_remux_episodes`.
- `internal/web/handler.go` — добавление `AnimeAnalysis AnimeAnalysisService` и `AnimeApplyHandler` в `Dependencies`, загрузка `anime_analysis.html`, учёт `h.animeAnalysis != nil` при регистрации маршрутов `/analysis*`.
- `internal/web/downloads.go` — маршрутизация `domain.CategoryAnime` в `handleAnalysisHandoff` при подключённом `h.animeAnalysis`.
- `internal/web/movie_analysis.go` — удаление перенесённых в `analysis_dispatch.go` диспетчеров и хелпера `writeSnapshotJSON` с сохранением movie-логики.
- `cmd/zamazka/analysis_adapter.go`, `cmd/zamazka/analysis_adapter_test.go` — добавление `newQBAnimeAnalysisAdapter` на базе `qbAnalysisClient`.
- `cmd/zamazka/main.go`, `cmd/zamazka/main_test.go` — сборка `mediaparse.NewAnimeParser(...)`, `animeanalysis.NewService(...)` с подключением `repo` (read-only) и `remuxer.NewMKVChecker()`, передача в `web.Dependencies.AnimeAnalysis`.

## System Flows

```mermaid
sequenceDiagram
    participant U as Браузер
    participant W as WebHandler
    participant A as AnimeAnalyzer
    participant P as AnimeParser
    participant Q as qBittorrent
    participant H as HistoryReader
    participant C as MKVChecker

    U->>W: GET /analysis?type=anime&hash=H
    W->>A: AnalyzeAnime(ctx, AnimeAnalysisRequest)
    A->>Q: GetDownload(hash) + GetFiles(hash)
    alt qBittorrent недоступен
        Q-->>A: ErrAnalysisQBittorrentUnavailable
        A-->>W: ErrAnalysisQBittorrentUnavailable
        W-->>U: Ошибка подключения без плана
    else Загрузка найдена
        Q-->>A: Download + Files
        A->>P: ClassifyAndParse(paths, torrentName)
        P-->>A: Videos + Tracks + Extra + Poster + Fonts + Groups
        opt В истории есть незавершённый remux
            A->>H: GetIncompleteRemux(hash)
            H-->>A: AnimeRemuxCheckpoint
            A->>Q: GetCategorySavePath(enrichedCategory)
            Q-->>A: categorySavePath
            A->>C: CheckDir(categorySavePath)
            loop По каждому эпизоду плана
                A->>C: CheckMKV(currentTargetPath, expectedSize)
                C-->>A: RemuxFileStatus
            end
        end
        A-->>W: AnimeAnalysisResult (success | conflicts | unrecognized)
        W-->>U: HTML-страница анализа аниме
    end
```

Поток пересчёта (`POST {prefix}/analysis` с `type=anime`) валидирует непустой `pattern` (при ручном переопределении или очистке поля) и ограничение `≤ 1` основного видео на каждый спорный эпизод, заново читает актуальные файлы раздачи из qBittorrent и разграничивает два сценария: если на предыдущем шаге сработала стратегия (`manual=0` и непустой `matched_pattern`) и пользователь не изменил `pattern`, сохраняются контекст сработавшей стратегии (`ParseAnimeWithStrategies`, `folder_pattern`, `MatchedStrategyName`) и `ModeAuto`, а изменённые `title`, `season`, состав/порядок групп и роли спорных видео накладываются поверх результата стратегии; если же пользователь изменил `pattern` или ни одна стратегия не сработала (`manual=1` или пустой `matched_pattern`), разбор выполняется строго через `ParseAnimeWithPattern` в режиме `ModeManual`. Далее каждый эпизод заново сопоставляется с контрольной точкой переупаковки в истории; при изменении итогового имени, видеофайла, порядка/состава дорожек или шрифтов отметка переиспользования снимается с выводом предупреждения о пересборке (9.3).

## Requirements Traceability

| Requirement | Summary | Components | Interfaces | Flows |
|---|---|---|---|---|
| 1.1 | Ошибка подключения при недоступности qBittorrent | `AnimeAnalyzer`, `qbAnalysisClient`, `Web Anime Handler` | `AnimeAnalysisService.AnalyzeAnime` | GET / POST `/analysis` |
| 1.2 | Отсутствие плана при недоступности qBittorrent | `AnimeAnalyzer`, `Web Anime Handler` | `AnimeAnalysisResult.Plan == nil` | GET / POST `/analysis` |
| 1.3 | Показ предупреждений и нестыковок | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeAnalysisResult.Warnings`, `Conflicts` | GET / POST `/analysis` |
| 1.4 | Предупреждение о нестыковках или неполном распознавании | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeAnalysisStateConflicts` | GET / POST `/analysis` |
| 1.5 | Возможность уточнить сведения, группы и нестыковки | `Web Anime Handler`, `anime_analysis.html` | `AnimeAnalysisRequest` | POST `/analysis` |
| 2.1 | Получение файлов и категории выбранной загрузки | `AnimeAnalyzer`, `qbAnalysisClient` | `TorrentReader.GetDownload`, `GetFiles` | GET / POST `/analysis` |
| 2.2 | Классификация видео, внешних аудио и субтитров по расширениям и подкаталогам, группировка по эпизодам | `AnimeParser`, `AnimeAnalyzer` | `ClassifyAnimeFiles`, `ParseAnime` | GET / POST `/analysis` |
| 2.3 | Выделение явных бонусов по каталогу/маркерам в `extra` без конфликта с эпизодом | `AnimeParser` | `ClassifyAnimeFiles` | GET / POST `/analysis` |
| 2.4 | Отбор первого лексикографически `poster` и игнорирование прочих немедийных файлов | `AnimeParser`, `AnimeAnalyzer` | `AnimeClassification.PosterFile` | GET / POST `/analysis` |
| 2.5 | Показ итоговой сводки и доступа к полному составу эпизодов и файлов | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeAnalysisResult.AllFiles`, `EpisodeGroups` | GET / POST `/analysis` |
| 2.6 | Запрет изменения загрузки в qBittorrent при анализе | `AnimeAnalyzer`, `TorrentReader` | Read-only `TorrentReader` | Весь поток анализа |
| 2.7 | Запрет изменения истории обогащений при анализе | `AnimeAnalyzer`, `RemuxHistoryReader` | Read-only `RemuxHistoryReader` | Весь поток анализа |
| 3.1 | Определение найденных групп озвучки/субтитров и вычисление покрытия | `AnimeParser`, `AnimeAnalyzer` | `AnimeGroupSummary` | GET / POST `/analysis` |
| 3.2 | Включение всех найденных групп по умолчанию в фиксированной детерминированной последовательности | `AnimeAnalyzer` | `AnimeAnalysisResult.VoiceGroups`, `SubtitleGroups` | GET `/analysis` |
| 3.3 | Показ найденных групп, их последовательности и покрытия по эпизодам | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeGroupSummary.CoverageCount` | GET / POST `/analysis` |
| 3.4 | Уточнение состава и приоритетного порядка групп до подтверждения плана | `AnimeAnalyzer`, `Web Anime Handler`, `anime_analysis.html` | `AnimeAnalysisRequest.VoiceGroups`, `SubtitleGroups` | POST `/analysis` |
| 4.1 | Проверка настроенных стратегий аниме в порядке приоритета | `AnimeParser` | `ParseAnimeWithStrategies` | GET `/analysis` |
| 4.2 | Использование первой распознавшей стратегии для разбора и группировки | `AnimeParser` | `ParseAnimeWithStrategies` | GET `/analysis` |
| 4.3 | Показ как минимум первого и последнего итоговых имён Jellyfin | `AnimeParser`, `AnimeAnalyzer`, `anime_analysis.html` | `AnimeEnrichmentPlan.FirstTargetName`, `LastTargetName` | GET / POST `/analysis` |
| 4.4 | Сообщение о недоступности плана переименования при невозможности сформировать имена | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeAnalysisResult.PlanUnavailableReason` | GET / POST `/analysis` |
| 4.5 | Переход в полный отказ при несовпадении ни одной стратегии с видеофайлами | `AnimeParser`, `AnimeAnalyzer` | `AnimeAnalysisStateUnrecognized` | GET `/analysis` |
| 4.6 | Отсутствие плана обогащения в состоянии полного отказа до пересчёта | `AnimeAnalyzer` | `AnimeAnalysisResult.Plan == nil` | GET / POST `/analysis` |
| 5.1 | Редактирование временного паттерна без изменения общей конфигурации | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeAnalysisRequest.Pattern` | POST `/analysis` |
| 5.2 | Задание или исправление названия сериала и номера сезона | `Web Anime Handler`, `anime_analysis.html` | `AnimeAnalysisRequest.Title`, `Season` | POST `/analysis` |
| 5.3 | Подстановка сработавшего паттерна стратегии для редактирования | `AnimeAnalyzer` | `AnimeAnalysisResult.EditablePattern` | GET `/analysis` |
| 5.4 | Подстановка паттерна первой стратегии аниме при полном отказе | `AnimeAnalyzer`, `AnimeParser` | `DefaultAnimePattern` | GET `/analysis` |
| 5.5 | Подстановка распознанных названия и сезона в поля редактирования | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeAnalysisResult.Title`, `Season` | GET / POST `/analysis` |
| 5.6 | Показ поддерживаемых плейсхолдеров и их назначения | `AnimeParser`, `anime_analysis.html` | `SupportedAnimePlaceholders` | GET / POST `/analysis` |
| 5.7 | Отклонение пустого паттерна при ручном уточнении или пересчёте | `AnimeAnalyzer` | `ErrAnalysisEmptyPattern` | POST `/analysis` |
| 5.8 | Пояснение об обязательности пустого паттерна в форме | `Web Anime Handler`, `anime_analysis.html` | `ValidationError` (`422`) | POST `/analysis` |
| 5.9 | Обновление состояния, дорожек и итоговых имён при успешном пересчёте | `AnimeAnalyzer`, `Web Anime Handler` | `AnalyzeAnime` | POST `/analysis` |
| 5.10 | Сообщение о неудаче пересчёта или недоступности имён | `AnimeAnalyzer`, `anime_analysis.html` | `PlanUnavailableReason`, `Warnings` | POST `/analysis` |
| 6.1 | Проверка непрерывности эпизодов, конфликтов видео, покрытия групп, дорожек без видео и нераспознанных медиа | `AnimeAnalyzer` | `AnimeAnalysisStateConflicts` | GET / POST `/analysis` |
| 6.2 | Представление результата в одном из трёх состояний | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeAnalysisState` | GET / POST `/analysis` |
| 6.3 | Разграничение нестыковок в плане с оговоркой/выбором и выпадающих элементов | `AnimeAnalyzer`, `anime_analysis.html` | `EpisodeGroups`, `UnmatchedTracks`, `UnrecognizedMedia` | GET / POST `/analysis` |
| 6.4 | Назначение ролей спорным видеофайлам (`main`/`extra`/`skip`), `≤ 1` основного на эпизод | `AnimeAnalyzer`, `Web Anime Handler` | `ErrAnalysisMultipleMainVideos`, `EpisodeSelections` | POST `/analysis` |
| 6.5 | Формирование частичного плана по выбранным эпизодам, группам, `extra` и постеру | `AnimeAnalyzer` | `AnimeEnrichmentPlan` | POST `/analysis` |
| 7.1 | Подготовка плана при непустых названии, сезоне, `≥ 1` эпизоде и `≤ 1` видео на спорный эпизод | `AnimeAnalyzer` | `AnimeAnalysisResult.Plan` | GET / POST `/analysis` |
| 7.2 | Блокировка передачи плана при отсутствии обязательных сведений с указанием причины | `AnimeAnalyzer`, `Web Anime Handler` | `PlanUnavailableReason`, `Plan == nil` | GET / POST `/analysis` |
| 7.3 | Использование только сведений текущего анализа или последнего пересчёта | `AnimeAnalyzer` | `AnimeEnrichmentPlan` | GET / POST `/analysis` |
| 7.4 | Предоставление плана пользователю для проверки и подтверждения | `anime_analysis.html`, `Web Anime Handler` | `POST /analysis/apply` (`AnimeApplyHandler`) | POST `/analysis/apply` |
| 8.1 | Показ примера исходного пути/имени файла при нестыковках и отказе | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeAnalysisResult.SampleFile` | GET / POST `/analysis` |
| 8.2 | Скачивание диагностического снимка (имя, категория, относительные пути, правила, ошибки) | `AnimeAnalyzer`, `Web Anime Handler` | `BuildAnimeSnapshot` | GET `/analysis/snapshot` |
| 8.3 | Исключение учётных данных и секретов qBittorrent из снимка | `AnimeAnalyzer`, `AnimeDiagnosticSnapshot` | Белый список полей снимка | GET `/analysis/snapshot` |
| 9.1 | Сопоставление планируемой сборки каждого эпизода с историей сбойной переупаковки и проверка MKV на диске | `AnimeAnalyzer`, `RemuxHistoryReader`, `RemuxArtifactChecker` | `GetIncompleteRemux`, `CheckMKV` | GET / POST `/analysis` |
| 9.2 | Отметка готовых к переиспользованию эпизодов при совпадении параметров и целостности MKV | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeEpisodePlan.ReuseReady` | GET / POST `/analysis` |
| 9.3 | Снятие отметки переиспользования и предупреждение при изменении параметров или повреждении/отсутствии MKV | `AnimeAnalyzer`, `anime_analysis.html` | `AnimeEpisodeRemuxStatusNeedsRebuild`, `Warnings` | GET / POST `/analysis` |
| 9.4 | Включение к сборке незавершённых/сбойных/изменённых эпизодов при сохранении переиспользования остальных | `AnimeAnalyzer`, `AnimeEnrichmentPlan` | `AnimeEpisodePlan.RemuxStatus`, `ReuseReady` | POST `/analysis/apply` |

## Components and Interfaces

| Component | Domain / Layer | Intent | Req Coverage | Key Dependencies | Contracts |
|---|---|---|---|---|---|
| `Domain DTOs` | `internal/domain` | DTO 3 состояний, ролей, групп, плана, контрольной точки переупаковки и снимка | 1.1–1.4, 2.2–2.5, 3.1–3.4, 4.3–4.5, 6.1–6.5, 7.1–7.3, 8.2, 9.1–9.4 | stdlib | State |
| `AnimeParser & MediaFiles` | `internal/mediaparse` | Классификация `extra`/`poster`/шрифтов, извлечение групп/языков, стратегии и Jellyfin-имена | 2.2–2.4, 3.1, 4.1–4.5, 5.4, 5.6, 6.3 | stdlib | Service |
| `AnimeAnalyzer` | `internal/usecase/animeanalysis` | Оркестрация анализа, непрерывность, группы, конфликты, отпечаток переупаковки, снимок | 1.1–9.4 | `TorrentReader` (P0), `AnimeParser` (P0), `RemuxHistoryReader` (P1), `RemuxArtifactChecker` (P1) | Service |
| `RemuxHistoryReader` | `internal/infra/db` | Read-only чтение сбойной/незавершённой переупаковки и завершённых эпизодов из SQLite | 2.7, 9.1 | `internal/domain` (P0) | Service |
| `RemuxArtifactChecker` | `internal/infra/remuxer` | Read-only проверка наличия, размера и EBML-заголовка готового MKV на диске | 9.1–9.3 | `internal/domain` (P0) | Service |
| `Web Analysis Dispatch & Anime Handler` | `internal/web` | Общая диспетчеризация `/analysis*`, экран 3 состояний аниме, выбор групп/конфликтов, снимок и apply | 1.1–1.5, 2.5, 3.3–3.4, 4.3–4.5, 5.1–5.10, 6.2–6.4, 7.2, 7.4, 8.1–8.3, 9.2–9.3 | `AnimeAnalysisService` (P0), `AnimeApplyHandler` (P1) | API |
| `qbAnalysisClient & App Wiring` | `cmd/zamazka` | Адаптер `ani-raw` поверх `qbAnalysisClient` и сборка `AnimeParser` + `AnimeAnalyzer` | 1.1, 2.1, 2.6, 4.1 | `qbtypes.Client` (P0), `db.Repository` (P1), `remuxer` (P1) | Service |

### Domain Layer

#### Domain DTOs (`internal/domain/dto_anime_analysis.go`)

| Field | Detail |
|---|---|
| Intent | Контракты трёхсостоянийного анализа аниме, ролей конфликтного видео, групп озвучки/субтитров, контрольной точки переупаковки, плана и снимка |
| Requirements | 1.1–1.4, 2.2–2.5, 3.1–3.4, 4.3–4.5, 6.1–6.5, 7.1–7.3, 8.2, 9.1–9.4 |

**Responsibilities & Constraints**
- Использует общие sentinel-ошибки `ErrAnalysisQBittorrentUnavailable`, `ErrAnalysisDownloadNotFound`, `ErrAnalysisEmptyPattern`, `ErrAnalysisMultipleMainVideos` из `internal/domain/errors_analysis.go`.
- Задаёт роли видеоконфликтов (`AnimeVideoRoleMain = "main"`, `AnimeVideoRoleExtra = "extra"`, `AnimeVideoRoleSkip = "skip"`), общие роли файлов (`main`, `extra`, `audio`, `subtitles`, `poster`, `font`, `ignored_non_media`, `unrecognized`, `unmatched_track`, `skip`) и статусы переиспользования эпизодов (`needs_build`, `reuse_ready`, `needs_rebuild`).
- Описывает типы контрольной точки сбойной переупаковки (`AnimeRemuxCheckpoint`, `AnimeCompletedEpisodeRecord`, `RemuxFileStatus`) для read-only обмена между `internal/infra/db`, `internal/infra/remuxer` и `internal/usecase/animeanalysis`.

**Contracts**: State [x] (подробные определения типов приведены в разделе Data Models).

### Parser Layer

#### AnimeParser & MediaFiles (`internal/mediaparse/anime_parser.go`, `media_files.go`)

| Field | Detail |
|---|---|
| Intent | Классификация сложных аниме-раздач, извлечение групп/языков, разбор по стратегиям или ручному паттерну и форматирование имён Jellyfin |
| Requirements | 2.2–2.4, 3.1, 4.1–4.5, 5.4, 5.6, 6.3 |

**Responsibilities & Constraints**
- `ClassifyAnimeFiles(paths []string)`:
  - Выделяет явные бонусы (`ExtraVideos`, `ExtraTracks`) по двум правилам до эпизодной группировки с использованием `AnimeExtrasRules` (получаемых из опциональной секции `[anime_parser.extras]` или дефолтного набора при пустой/отсутствующей конфигурации): (а) сегмент каталога без учёта корневой папки равен одному из настроенных каталогов бонусов (по умолчанию `extra`, `extras`, `bonus`, `bonuses`, `special`, `specials`, `sp`, `ncop`, `nced`, `creditless`, без учёта регистра); (б) имя файла без расширения содержит характерный маркер бонуса (по умолчанию `ncop`, `nced`, `nc avant`, `nc b-part`, `creditless`, `textless`, `clean op`, `clean ed`, `clean opening`, `clean ending` с учётом допустимых разделителей и границ токенов). Бонусные аудио/субтитры с таким же признаком также относятся к `extra`, чтобы не создавать ложных конфликтов «дорожка без видео».
  - Отбирает постер (`PosterFile`): среди немедийных файлов с графическим расширением (`.jpg`, `.jpeg`, `.png`, `.webp`) и базовым именем без расширения `"poster"` (без учёта регистра) сортирует пути лексикографически и выбирает первый.
  - Выделяет шрифты (`FontFiles`, расширения `.ttf`, `.otf`, сортировка лексикографически) и прочие немедийные файлы (`NonMediaFiles`) без влияния на ошибки и конфликты эпизодов.
  - Распределяет оставшиеся медиафайлы на `VideoFiles`, `AudioFiles`, `SubtitleFiles` по настроенным расширениям `MediaExtensions`.
- `ParseAnimeWithStrategies(classified AnimeClassification, torrentName string)` и `ParseAnimeWithPattern(...)`:
  - Определяет корневую папку через `detectCommonRootFolder(allPaths)`; при отсутствии общего префикса в путях использует непустое `torrentName` как запасной `rootFolder` для стратегий с непустым `FolderPattern` (без отсечения префикса при разборе путей).
  - При непустом `FolderPattern` требует совпадения `ExtractMetadata(rootFolder, folderPat)`.
  - При авторазборе первой активной стратегией считается первая по приоритету стратегия, чей `FilePattern` распознал хотя бы один видеофайл с номером серии `%e`. Далее **и видеофайлы, и внешние аудио/субтитры** разбираются строго этим активным `FilePattern` (либо ручным паттерном при пересчёте) по `baseNameWithExt`, без скрытого перебора остальных стратегий-кандидатов: несовпавшие дорожки отправляются в `UnrecognizedMedia` со статусом `conflicts` для ручной корректировки паттерна (`5.9`, `6.3`).
  - Для видеофайлов и внешних аудио/субтитров извлекает `title`, `season`, `episode` (и опционально `group`) через `coalesce(fileMeta[...], folderMeta[...])`.
  - Для каждой внешней аудио- и субтитровой дорожки определяет `GroupName` и `Language`: (1) из захвата `%g` при наличии; (2) иначе из самого глубокого подкаталога (после снятия общего `rootFolder`), пропуская контейнерные папки вроде `RUS Sound`, `RUS Subs`, `Audio`, `Sound`, `Subs`, `Subtitles`, `Voice`, `Dub` и очищая внешние скобки `[...]` / `(...)`; (3) иначе из последнего неслужебного суффикса имени или `"Без группы"`. Язык определяется по маркерам `eng`/`en` → `"en"`, `jpn`/`ja`/`jap` → `"ja"`, по умолчанию `"ru"`.
- Функции форматирования (используют единую доменную санитизацию `domain.SanitizePathComponent`):
  - `FormatAnimeEpisodeBaseName(title, season, episode string) (string, bool)` → `{Title} - S{Season}E{Episode}` (`%02d`).
  - `FormatAnimeRemuxTargetName(title, season, episode string) (string, bool)` → `{Title} - S{Season}E{Episode}.mkv`.
  - `FormatAnimeTrackTargetName(title, season, episode, lang, group, ext string) (string, bool)` → `{Title} - S{Season}E{Episode}.{lang}.{Group}{ext}` (для `flat_rename`).
- `SupportedAnimePlaceholders()`: `%t` (Название аниме), `%s` (Номер сезона), `%e` (Номер серии, обязателен для разбора), `%g` (Аниме-группа), `%v` (Версия или качество, опционально), `%*` (Прочий текст).

**Contracts**: Service [x]

```go
type AnimeExtrasRules struct {
	Directories []string
	Markers     []string
}

type AnimeParser struct { /* strategies, classifier, extras */ }

func DefaultAnimeExtrasRules() AnimeExtrasRules
func NewAnimeParser(strategies []ParseStrategy, ext MediaExtensions, extras AnimeExtrasRules) *AnimeParser
func (p *AnimeParser) ExtrasRules() AnimeExtrasRules
func (p *AnimeParser) DefaultAnimePattern() string
func (p *AnimeParser) Strategies() []ParseStrategy
func (p *AnimeParser) Extensions() MediaExtensions
func (p *AnimeParser) ClassifyAnimeFiles(paths []string) AnimeClassification
func (p *AnimeParser) ParseAnimeWithStrategies(classified AnimeClassification, torrentName string) AnimeParseOutcome
func (p *AnimeParser) ParseAnimeWithPattern(classified AnimeClassification, torrentName, pattern string) AnimeParseOutcome
```

### Application Layer

#### AnimeAnalyzer (`internal/usecase/animeanalysis/service.go`)

| Field | Detail |
|---|---|
| Intent | Оркестрация анализа сложного аниме, группировка эпизодов и дорожек, покрытие групп, конфликты, ручной пересчёт, переиспользование сбойной переупаковки и снимок |
| Requirements | 1.1–9.4 |

**Responsibilities & Constraints**
- Полностью read-only: не изменяет qBittorrent (`TorrentReader`), не изменяет SQLite (`RemuxHistoryReader`), не модифицирует файлы на диске (`RemuxArtifactChecker`).
- Валидация входа до сетевых вызовов:
  - `req.ManualSubmitted && strings.TrimSpace(req.Pattern) == ""` → `domain.ErrAnalysisEmptyPattern` (5.7).
  - Наличие эпизода с `> 1` файлом с ролью `main` в `req.EpisodeSelections` → `domain.ErrAnalysisMultipleMainVideos` (6.4).
- Выбор ролей видео при конфликте (`>= 2` видеофайла на эпизод): при отсутствии явного выбора предвыбирается крупнейший по размеру файл (`main`, при равенстве — первый лексикографически), остальные получают `skip`. Пользователь может назначить каждому файлу `main` (`≤ 1`), `extra` (переходит в `ExtraFiles`) или `skip` (6.4, 6.5).
- Стабильный порядок групп по умолчанию: все найденные группы озвучки и субтитров сортируются детерминированно (без учёта регистра по имени с запасным сравнением по точному имени) и включаются (`Enabled: true`, `Order: 1..N`). При передаче пользовательских предпочтений (`req.VoiceGroups`, `req.SubtitleGroups`) группы сортируются стабильно по `(Order, DefaultOrder)` с сохранением флага `Enabled` (3.2, 3.4).
- Покрытие и выпадающие элементы:
  - Для каждой группы подсчитываются серии из активных основных эпизодов, где есть дорожка этой группы (`CoverageCount / TotalEpisodes`, `MissingEpisodeNumbers`).
  - Дорожки с распознанным номером эпизода, для которого нет основного видео в плане (или он пропущен), попадают в `UnmatchedTracks` («выпадает из плана»); дорожки и видео с нераспознанным номером эпизода — в `UnrecognizedMedia` («выпадает из плана») (6.3).
- Условия `State = AnimeAnalysisStateSuccess`:
  - `len(EpisodeGroups) >= 1`, нет видеоконфликтов, нет пропусков в `[minEp..maxEp]`, нет `UnrecognizedMedia`, нет `UnmatchedTracks`, нет расхождения сезонов, все включённые группы покрывают 100% эпизодов, заполнены `Title` и `Season`, и `Plan != nil` (6.1, 6.2). Иначе при наличии хотя бы одного распознанного видеоэпизода — `AnimeAnalysisStateConflicts`; при 0 распознанных видео — `AnimeAnalysisStateUnrecognized` (`Plan == nil`).
- Повторный анализ сбойной переупаковки (`9.1–9.4`):
  - Если `s.history != nil`, запрашивает `GetIncompleteRemux(ctx, hash)`. Ошибка чтения истории не блокирует базовый анализ: фиксируется в лог, в `Warnings` добавляется неблокирующее предупреждение, а эпизоды остаются без пометки переиспользования (`ReuseReady = false`).
  - Для каждого эпизода в плане вычисляет детерминированный SHA-256 `domain.BuildEpisodeFingerprint` по `(RemuxTargetName, VideoSourcePath, упорядоченные Tracks с типом, путём, ISO 639-2 языком и группой, отсортированные FontFiles)`.
  - При наличии незавершённой переупаковки запрашивает у `TorrentReader` актуальный путь сохранения целевой категории (`GetCategorySavePath(ctx, EnrichedCategory)`), строит текущий расчётный путь эпизода через `domain.BuildAnimeRemuxEpisodeTargetPath` и проверяет доступность корневого каталога категории через `s.checker.CheckDir`.
  - Если путь категории не задан, qBittorrent не вернул его или целевой каталог/файл недоступен для чтения (`CheckDir` или `CheckMKV` вернули ошибку доступа), файлы не объявляются повреждёнными и пропуск сборки не обещается: эпизоды без изменения отпечатка остаются в `needs_build` (`ReuseReady = false`), а в `Warnings` добавляется нейтральное предупреждение без блокировки редактирования и подтверждения плана.
  - При доступном каталоге, совпадении отпечатка, совпадении прежнего и актуального целевого пути и `RemuxFileIntact` выставляет `ReuseReady = true` (`AnimeEpisodeRemuxStatusReuseReady`), иначе при изменении параметров/пути либо статусах `RemuxFileMissing` / `RemuxFileCorrupted` переводит эпизод в `AnimeEpisodeRemuxStatusNeedsRebuild` и добавляет предупреждение о пересборке (9.2, 9.3).
- `BuildAnimeSnapshot`: собирает `AnimeDiagnosticSnapshot` по белому списку полей без адреса и учётных данных qBittorrent (8.2, 8.3).

**Contracts**: Service [x]

```go
type TorrentReader interface {
	GetDownload(ctx context.Context, hash string) (TorrentDownload, error)
	GetFiles(ctx context.Context, hash string) ([]TorrentFile, error)
	GetCategorySavePath(ctx context.Context, category string) (string, error)
}

type RemuxHistoryReader interface {
	GetIncompleteRemux(ctx context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error)
}

type RemuxArtifactChecker interface {
	CheckDir(ctx context.Context, path string) error
	CheckMKV(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error)
}

type Options struct {
	DefaultStrategy  domain.AnimeStrategy
	EnrichedCategory string
}
```

### Infrastructure Layer

#### RemuxHistoryReader (`internal/infra/db/migrations/001_init.up.sql`, `internal/infra/db/repository.go`)

| Field | Detail |
|---|---|
| Intent | Хранение и read-only чтение контрольных точек завершённых эпизодов незавершённой или сбойной переупаковки |
| Requirements | 2.7, 9.1 |

**Responsibilities & Constraints**
- Таблица `anime_remux_episodes` добавляется в стартовую схему `001_init.up.sql` (связана по `torrent_hash` и `episode_number`) без изменения существующих таблиц `kino`, `serial`, `anime`.
- `Repository.GetIncompleteRemux(ctx, hash)`:
  - Выбирает запись из `anime` с `torrent_hash = ?` и `strategy = 'remux'` при `processing_status IN ('failed', 'processing')` или `applied = 0`.
  - Если записи нет или записей в `anime_remux_episodes` нет, возвращает `nil, nil`.
  - Десериализует `audio_paths_json`, `subtitle_paths_json`, `font_paths_json` и возвращает `*domain.AnimeRemuxCheckpoint`.

**Contracts**: Service [x]

#### RemuxArtifactChecker (`internal/infra/remuxer/check.go`)

| Field | Detail |
|---|---|
| Intent | Быстрая read-only проверка присутствия и целостности готового MKV-файла на диске без внешнего процесса `mkvmerge` |
| Requirements | 9.1–9.3 |

**Responsibilities & Constraints**
- `MKVChecker.CheckDir(ctx, path)` проверяет, что каталог существует, является директорией и доступен для чтения, отделяя недоступность каталога от отсутствия/повреждения отдельного файла.
- `MKVChecker.CheckMKV(ctx, path, expectedSize)` возвращает:
  - `domain.RemuxFileMissing` — если файл не существует или является каталогом;
  - `domain.RemuxFileCorrupted` — если размер `<= 0`, не совпадает с `expectedSize` (при `expectedSize > 0`), либо первые 4 байта не равны EBML-сигнатуре Matroska (`0x1A, 0x45, 0xDF, 0xA3`);
  - `domain.RemuxFileIntact` — если все проверки пройдены;
  - ошибку — при отказе доступа или ошибке ввода-вывода при `stat`/`open`/`read`.

**Contracts**: Service [x]

### Web & Wiring Layer

#### Web Analysis Dispatch & Anime Handler (`internal/web/analysis_dispatch.go`, `anime_analysis.go`, `handler.go`, `downloads.go`, `templates/anime_analysis.html`)

| Field | Detail |
|---|---|
| Intent | Единая диспетчеризация `/analysis*` и серверный экран анализа аниме с группами, конфликтами, переиспользованием и снимком |
| Requirements | 1.1–1.5, 2.5, 3.3–3.4, 4.3–4.5, 5.1–5.10, 6.2–6.4, 7.2, 7.4, 8.1–8.3, 9.2–9.3 |

**Responsibilities & Constraints**
- Потребительские контракты в `internal/web`:
  - `AnimeAnalysisService`: `AnalyzeAnime`, `BuildAnimeSnapshot`.
  - `AnimeApplyHandler func(w http.ResponseWriter, r *http.Request, plan domain.AnimeEnrichmentPlan, dryRun bool)` (опционально; при `nil` отвечает `501 Not Implemented` через `handoff_unavailable.html`).
- `analysis_dispatch.go` маршрутизирует `CategoryKino`, `CategorySerial` и `CategoryAnime` в `handleAnalysisPost`, `handleAnalysisSnapshotGet` и `handleAnalysisApplyPost` с лимитом тела формы `16 МиБ` (возвращая `413 Payload Too Large` при превышении) и поддержкой `multipart/form-data` и `application/x-www-form-urlencoded`, сохраняя fallback `type == ""` → `kino` для совместимости с формой фильма.
- Экран `anime_analysis.html` следует [screen-map.md](../../design/screen-map.md) и макету [anime-analysis.html](../../design/mockups/anime-analysis.html):
  - Вложенная шапка (`‹ Назад` → `/downloads?type=anime`, заголовок `Анализ аниме`, без нижнего меню).
  - Карточка статуса (`Получится` / `Нестыковки` / `Не распознано`) с именем раздачи, предупреждениями и нестыковками, а при `HasPreparedFinalization` — явный предупреждающий баннер «Ожидает финализации переупаковки» с переходом в «Загрузки → Аниме» и блокировкой формирования/подтверждения плана (`HasPlan == false`).
  - Единый блок «План обогащения»: название и сезон, категория, стратегия по умолчанию (`flat_rename` / `remux`), постер и число `extra`, диапазон итоговых имён Jellyfin без префиксов `1-й:`/`Последний:`, сводка переиспользования MKV при сбойной переупаковке, форма подтверждения (`enctype="multipart/form-data"`, при активном `plan_json` — без дублирующих скрытых полей групп/ролей/паттерна), кнопки «Пробный запуск (DryRun)» и «Применить» / «Применить частичную сборку» (когда план сформирован), раскрываемый полный состав эпизодов (с пометкой переиспользования/пересборки), `extra`, шрифтов и файлов.
  - Блок «Аниме-группы озвучки и субтитров» внутри основной формы `POST /analysis`: для каждой группы чекбокс включения, числовое поле приоритета порядка и покрытие (`11 из 11`, отсутствующие серии).
  - Блок «Нестыковки»: спорные эпизоды с выбором роли каждого видео (`Основной`, `В extra`, `Пропустить`), пропуски эпизодов, выпадающие дорожки без видео и нераспознанные медиафайлы.
  - Блок «Уточнение сведений и паттерна»: пример исходного пути с подкаталогами, скрытые поля базового состояния (`manual`, `matched_pattern`), поля `pattern`, `title`, `season`, сетка плейсхолдеров (`%t`, `%s`, `%e`, `%g`, `%v`, `%*`), кнопка «Пересчитать»; при `ErrAnalysisEmptyPattern` или `ErrAnalysisMultipleMainVideos` — HTTP `422` с сохранением всех введённых полей, групп и ролей.
  - Кнопка «Скачать диагностический снимок (JSON)» с передачей текущих ручных параметров, групп и ролей спорных видео в query-строке `snapshotURL`.

**Contracts**: API [x]

#### qbAnalysisClient & App Wiring (`cmd/zamazka/analysis_adapter.go`, `cmd/zamazka/main.go`)

| Field | Detail |
|---|---|
| Intent | Подключение чтения раздач категории `ani-raw`, истории и проверки MKV в `cmd/zamazka` |
| Requirements | 1.1, 2.1, 2.6, 4.1 |

**Responsibilities & Constraints**
- `newQBAnimeAnalysisAdapter(client, cfg.QBittorrent.CategoryAnimePending)` переиспользует `qbAnalysisClient` без дублирования обработки ошибок.
- `newAnimeParserFromConfig(cfg)` маппит `cfg.Anime.Strategies`, `cfg.Anime.Extras` (подставляя `mediaparse.DefaultAnimeExtrasRules()`, только если `cfg.Anime.HasExtras == false` / секция `[anime_parser.extras]` не задана в пользовательском TOML) и `cfg.Extensions` в `mediaparse.NewAnimeParser`.
- `animeanalysis.NewService` получает адаптер qBittorrent, `repo` (`RemuxHistoryReader`), `remuxer.NewMKVChecker()` (`RemuxArtifactChecker`), парсер и `animeanalysis.Options{DefaultStrategy: cfg.AnimeProcessing.Strategy}`.

**Contracts**: Service [x]

## Data Models

### Domain Model (`internal/domain/dto_anime_analysis.go`)

```go
type AnimeAnalysisState string

const (
	AnimeAnalysisStateSuccess      AnimeAnalysisState = "success"
	AnimeAnalysisStateConflicts    AnimeAnalysisState = "conflicts"
	AnimeAnalysisStateUnrecognized AnimeAnalysisState = "unrecognized"
)

type AnimeVideoRole string

const (
	AnimeVideoRoleMain  AnimeVideoRole = "main"
	AnimeVideoRoleExtra AnimeVideoRole = "extra"
	AnimeVideoRoleSkip  AnimeVideoRole = "skip"
)

type AnimeFileRole string

const (
	AnimeFileRoleMain           AnimeFileRole = "main"
	AnimeFileRoleExtra          AnimeFileRole = "extra"
	AnimeFileRoleAudio          AnimeFileRole = "audio"
	AnimeFileRoleSubtitles      AnimeFileRole = "subtitles"
	AnimeFileRolePoster         AnimeFileRole = "poster"
	AnimeFileRoleFont           AnimeFileRole = "font"
	AnimeFileRoleIgnoredNonMedia AnimeFileRole = "ignored_non_media"
	AnimeFileRoleUnrecognized   AnimeFileRole = "unrecognized"
	AnimeFileRoleUnmatchedTrack AnimeFileRole = "unmatched_track"
	AnimeFileRoleSkip           AnimeFileRole = "skip"
)

type AnimeTrackKind string

const (
	AnimeTrackKindAudio     AnimeTrackKind = "audio"
	AnimeTrackKindSubtitles AnimeTrackKind = "subtitles"
)

type AnimeEpisodeRemuxStatus string

const (
	AnimeEpisodeRemuxStatusNeedsBuild   AnimeEpisodeRemuxStatus = "needs_build"
	AnimeEpisodeRemuxStatusReuseReady   AnimeEpisodeRemuxStatus = "reuse_ready"
	AnimeEpisodeRemuxStatusNeedsRebuild AnimeEpisodeRemuxStatus = "needs_rebuild"
)

type RemuxFileStatus string

const (
	RemuxFileIntact    RemuxFileStatus = "intact"
	RemuxFileMissing   RemuxFileStatus = "missing"
	RemuxFileCorrupted RemuxFileStatus = "corrupted"
)
```

Основные структуры запроса, результата, плана и контрольной точки:

```go
type AnimeVideoSelection struct {
	Path string
	Role AnimeVideoRole
}

type AnimeEpisodeSelection struct {
	EpisodeNumber int
	Videos        []AnimeVideoSelection
}

type AnimeGroupPreference struct {
	Name    string
	Enabled bool
	Order   int
}

type AnimeAnalysisRequest struct {
	TorrentHash       string
	ManualSubmitted   bool
	Pattern           string
	Title             string
	Season            string
	EpisodeSelections []AnimeEpisodeSelection
	VoiceGroups       []AnimeGroupPreference
	SubtitleGroups    []AnimeGroupPreference
}

type AnimeGroupSummary struct {
	Kind                  AnimeTrackKind
	Name                  string
	Enabled               bool
	Order                 int
	CoverageCount         int
	TotalEpisodes         int
	MissingEpisodeNumbers []int
	UnmatchedTrackCount   int
}

type AnimeEpisodeTrackPlan struct {
	Kind           AnimeTrackKind
	Group          string
	Language       string
	SourcePath     string
	FlatTargetName string
}

type AnimeEpisodePlan struct {
	EpisodeNumber      int
	EpisodeCode        string
	VideoSourcePath    string
	BaseTargetName     string // Например, "One Punch Man - S02E01"
	RemuxTargetName    string // Например, "One Punch Man - S02E01.mkv"
	FlatVideoTarget    string // Например, "One Punch Man - S02E01.mkv"
	Tracks             []AnimeEpisodeTrackPlan
	RemuxStatus        AnimeEpisodeRemuxStatus
	ReuseReady         bool
	ExistingTargetPath string
	BuildFingerprint   string
}

type AnimeEnrichmentPlan struct {
	TorrentHash               string
	Title                     string
	SeasonCode                string
	DefaultStrategy           AnimeStrategy
	MatchedPattern            string
	FirstTargetName           string
	LastTargetName            string
	RangeSummary              string
	PartialAssembly           bool
	HasIncompleteRemuxHistory bool
	HasPreparedFinalization   bool
	ReusableEpisodesCount     int
	BuildEpisodesCount        int
	PosterFile                string
	ExtraFiles                []string
	FontFiles                 []string
	SelectedVoiceGroups       []string
	SelectedSubtitleGroups    []string
	MissingEpisodes           []int
	Episodes                  []AnimeEpisodePlan
	SkippedFiles              []string
}

type AnimeCompletedEpisodeRecord struct {
	EpisodeNumber    int
	TargetName       string
	TargetFilePath   string
	VideoPath        string
	AudioPaths       []string
	SubtitlePaths    []string
	FontPaths        []string
	BuildFingerprint string
	FileSize         int64
}

type AnimeRemuxCheckpoint struct {
	TorrentHash       string
	ProcessingStatus  AnimeProcessingStatus
	TargetPath        string
	CompletedEpisodes []AnimeCompletedEpisodeRecord
}

type AnimeFileEntry struct {
	Path             string
	Size             int64
	Role             AnimeFileRole
	RoleReason       string
	TrackKind        AnimeTrackKind
	GroupName        string
	Language         string
	ExtractedTitle   string
	ExtractedSeason  string
	ExtractedEpisode string
	EpisodeNumber    int
	HasEpisode       bool
}

type AnimeEpisodeConflictGroup struct {
	EpisodeNumber int
	EpisodeCode   string
	SelectedMain  string
	TargetName    string
	HasConflict   bool
	Videos        []AnimeFileEntry
	VideoRoles    map[string]AnimeVideoRole
}

type AnimeAnalysisResult struct {
	State                     AnimeAnalysisState
	TorrentHash               string
	TorrentName               string
	Category                  string
	TotalSize                 int64
	TotalFiles                int
	IsIncomplete              bool
	DefaultStrategy           AnimeStrategy
	Title                     string
	Season                    string
	SeasonCode                string
	MatchedStrategyName       string
	MatchedPattern            string
	EditablePattern           string
	SampleFile                string
	PosterFile                string
	ExtraFiles                []AnimeFileEntry
	FontFiles                 []AnimeFileEntry
	VoiceGroups               []AnimeGroupSummary
	SubtitleGroups            []AnimeGroupSummary
	EpisodeGroups             []AnimeEpisodeConflictGroup
	ConflictGroups            []AnimeEpisodeConflictGroup
	MissingEpisodes           []int
	UnmatchedTracks           []AnimeFileEntry
	UnrecognizedMedia         []AnimeFileEntry
	IgnoredNonMediaFiles      []AnimeFileEntry
	AllFiles                  []AnimeFileEntry
	Warnings                  []string
	Conflicts                 []string
	HasIncompleteRemuxHistory bool
	HasPreparedFinalization   bool
	ReusableEpisodesCount     int
	BuildEpisodesCount        int
	Plan                      *AnimeEnrichmentPlan
	PlanUnavailableReason     string
}

type AnimeSnapshotStrategy struct {
	Name          string `json:"name"`
	FolderPattern string `json:"folder_pattern,omitempty"`
	FilePattern   string `json:"file_pattern"`
}

type AnimeSnapshotExtensions struct {
	Video     []string `json:"video"`
	Audio     []string `json:"audio"`
	Subtitles []string `json:"subtitles"`
}

type AnimeSnapshotExtras struct {
	Directories []string `json:"directories"`
	Markers     []string `json:"markers"`
}

type AnimeSnapshotRules struct {
	ActivePattern  string                    `json:"active_pattern,omitempty"`
	MatchedPattern string                    `json:"matched_pattern,omitempty"`
	Strategies     []AnimeSnapshotStrategy   `json:"strategies"`
	Extensions     AnimeSnapshotExtensions   `json:"extensions"`
	Extras         AnimeSnapshotExtras       `json:"extras"`
	Placeholders   []SnapshotPlaceholderRule `json:"placeholders,omitempty"`
	PatternNotes   string                    `json:"pattern_notes,omitempty"`
}

type AnimeSnapshotFile struct {
	Path      string        `json:"path"`
	Size      int64         `json:"size"`
	Role      AnimeFileRole `json:"role"`
	GroupName string        `json:"group_name,omitempty"`
}

type AnimeSnapshotGroup struct {
	Kind                  AnimeTrackKind `json:"kind"`
	Name                  string         `json:"name"`
	Enabled               bool           `json:"enabled"`
	Order                 int            `json:"order"`
	CoverageCount         int            `json:"coverage_count"`
	TotalEpisodes         int            `json:"total_episodes"`
	MissingEpisodeNumbers []int          `json:"missing_episode_numbers,omitempty"`
}

type AnimeDiagnosticSnapshot struct {
	SchemaVersion         int                       `json:"schema_version"`
	GeneratedAt           time.Time                 `json:"generated_at"`
	TorrentHash           string                    `json:"torrent_hash"`
	TorrentName           string                    `json:"torrent_name"`
	Category              string                    `json:"category"`
	State                 AnimeAnalysisState        `json:"state"`
	CommonRoot            string                    `json:"common_root,omitempty"`
	PlanUnavailableReason string                    `json:"plan_unavailable_reason,omitempty"`
	Warnings              []string                  `json:"warnings,omitempty"`
	Conflicts             []string                  `json:"conflicts,omitempty"`
	MissingEpisodes       []int                     `json:"missing_episodes,omitempty"`
	Rules                 AnimeSnapshotRules        `json:"rules"`
	VoiceGroups           []AnimeSnapshotGroup      `json:"voice_groups,omitempty"`
	SubtitleGroups        []AnimeSnapshotGroup      `json:"subtitle_groups,omitempty"`
	PosterFile            string                    `json:"poster_file,omitempty"`
	Fonts                 *SnapshotFontsSummary     `json:"fonts,omitempty"`
	DirectorySamples      []SnapshotDirectorySample `json:"directory_samples,omitempty"`
	Files                 []AnimeSnapshotFile       `json:"files"`
}
```

### Physical Data Model (`internal/infra/db/migrations/001_init.up.sql`)

```sql
CREATE TABLE anime_remux_episodes (
    torrent_hash TEXT NOT NULL,
    episode_number INTEGER NOT NULL,
    target_name TEXT NOT NULL,
    target_file_path TEXT NOT NULL,
    video_path TEXT NOT NULL,
    audio_paths_json TEXT NOT NULL DEFAULT '[]',
    subtitle_paths_json TEXT NOT NULL DEFAULT '[]',
    font_paths_json TEXT NOT NULL DEFAULT '[]',
    build_fingerprint TEXT NOT NULL,
    file_size INTEGER NOT NULL DEFAULT 0,
    completed_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (torrent_hash, episode_number)
);

CREATE INDEX idx_anime_remux_episodes_hash ON anime_remux_episodes(torrent_hash);
```

Санитизированный снимок `AnimeDiagnosticSnapshot` строится строго по белому списку полей без полей конфигурации и учётных данных qBittorrent.

## Error Handling

### Error Strategy

- **`domain.ErrAnalysisQBittorrentUnavailable` (`503 Service Unavailable`):** баннер ошибки подключения без плана обогащения, кнопка «Повторить» и ссылка возврата в `/downloads?type=anime` (1.1, 1.2).
- **`domain.ErrAnalysisDownloadNotFound` (`404 Not Found`):** сообщение об исчезновении или смене категории загрузки в qBittorrent со ссылкой «Вернуться к загрузкам».
- **`domain.ErrAnalysisEmptyPattern`, `domain.ErrAnalysisMultipleMainVideos` (`422 Unprocessable Entity`):** перерисовка формы анализа с сохранением пользовательских `title`, `season`, `pattern`, предпочтений групп и ролей конфликтных видео с явным пояснением ошибки (5.8, 6.4).
- **Отказ распознавания / нестыковки / блокировка обязательных полей:** штатные состояния `unrecognized` / `conflicts` (HTTP `200`) с причиной блокировки плана (`PlanUnavailableReason`), примером исходного пути, формой правки и ссылкой на JSON-снимок (4.4–4.6, 5.10, 7.2, 8.1–8.2).

## Testing Strategy

- **Unit Tests (`internal/infra/config/config_test.go`, `internal/mediaparse/anime_parser_test.go`):**
  - Загрузка опциональной секции `[anime_parser.extras]` из встроенного `config.toml` и обратная совместимость пользовательского TOML без этой секции (fallback на встроенные правила).
  - Разбор `testdata/anime_fixtures.toml` с корневой папкой и путями без префикса; выделение `creditless` / `NCOP` / `NCED` / `NC AVANT` / `NC B-PART` / папки `extra/` (и пользовательских маркеров по границам токенов) без конфликта с эпизодом (2.3); отбор лексикографически первого `poster` без учёта регистра и игнорирование прочих немедийных файлов (2.4); выделение `.ttf`/`.otf` шрифтов; извлечение групп и языков из подкаталогов (`RUS Sound/[AniPlague]`) и `%g` (2.2, 3.1); форматирование имён Jellyfin для `remux` и `flat_rename` и справка плейсхолдеров (4.3, 5.6).
- **Unit / Component Tests (`internal/usecase/animeanalysis/service_test.go`):**
  - Ошибки `ErrAnalysisQBittorrentUnavailable`, `ErrAnalysisDownloadNotFound` (`Plan == nil`), неблокирующее предупреждение при `Progress < 1`, отсутствие вызовов мутации (1.1, 1.2, 2.1, 2.6, 2.7).
  - Три состояния: чистый успех с полным покрытием групп, нестыковки (пропуски эпизодов, несколько видео на серию, неполное покрытие группы, дорожка без видео, нераспознанные медиафайлы, смешанные сезоны), полный отказ с предзаполненным шаблоном 1-й стратегии (3.2, 4.5, 4.6, 5.4, 6.1–6.3).
  - Выбор ролей конфликтного видео (`main` / `extra` / `skip`), ошибка `ErrAnalysisMultipleMainVideos` при `> 1` `main`, пересчёт состава и порядка групп, частичная сборка плана и блокировка при пустом названии/сезоне/0 эпизодах (3.4, 5.7, 5.9, 6.4, 6.5, 7.1–7.3).
  - Повторный анализ сбойной переупаковки: совпадение отпечатка и целого MKV → `ReuseReady = true`; изменение группы/порядка/названия/сезона или отсутствующий/повреждённый MKV → снятие `ReuseReady` и предупреждение; новые/сбойные эпизоды помечены к сборке (9.1–9.4).
  - Сериализация `AnimeDiagnosticSnapshot` без секретов qBittorrent (8.2, 8.3).
- **Infrastructure Tests (`internal/infra/db/db_test.go`, `internal/infra/remuxer/check_test.go`):**
  - Таблица `anime_remux_episodes` в `001_init.up.sql` и read-only чтение `GetIncompleteRemux` для сбойной и завершённой записей (9.1).
  - `MKVChecker.CheckMKV` на валидном EBML-файле, отсутствующем файле, несовпадающем размере и битом заголовке (9.1–9.3).
- **Web Integration & Wiring Tests (`internal/web/anime_analysis_test.go`, `cmd/zamazka/analysis_adapter_test.go`, `main_test.go`):**
  - `httptest` + `goquery`: рендер 3 состояний под `basePath`, отсутствие нижнего меню, кнопка `‹ Назад`, блок групп с чекбоксами/порядком/покрытием, выбор `main`/`extra`/`skip` на конфликтах, пересчёт `POST /analysis`, `422` при пустом паттерне и множественном `main`, статус переиспользования MKV, `GET /analysis/snapshot`, `POST /analysis/apply` с `501` fallback и передачей в `AnimeApplyHandler`, отсутствие регрессий `movie_analysis_test.go` и `series_analysis_test.go`.
  - Адаптер `ani-raw` и сборка `AnimeAnalysis` в `cmd/zamazka`, прогон `mise run check`.
