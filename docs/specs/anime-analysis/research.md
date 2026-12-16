# Исследование и проектные решения: anime-analysis

## Summary
- **Feature**: `anime-analysis`
- **Discovery Scope**: Extension (расширение `internal/domain`, `internal/mediaparse`, `internal/infra/db`, `internal/infra/remuxer`, `internal/web` и `cmd/zamazka` по образцу реализованного `series-analysis` с выделением самостоятельного пакета `internal/usecase/animeanalysis`)
- **Key Findings**:
  1. Текущий код анализа аниме в `internal/usecase/processor/anime_pipeline.go` привязан к фазе применения (`ProcessFixes`), читает только `req.CustomPattern` и `filepath.Base`, перезаписывает дубликаты видео в `videoMap`, молча отбрасывает несовпавшие файлы и не поддерживает извлечение/упорядочивание групп, бонусы `extra`, постер и шрифты.
  2. Реализованный срез `series-analysis` уже выделил общие ошибки `domain.ErrAnalysis*`, общие чистые типы `mediaparse/media_files.go` и общий адаптер `cmd/zamazka/analysis_adapter.go`, а в `internal/web/movie_analysis.go` остались общие диспетчеры `/analysis`, `/analysis/snapshot`, `/analysis/apply`, которые удобно вынести в `internal/web/analysis_dispatch.go` для симметричной поддержки `kino`, `serial` и `anime`.
  3. Требование `9` (повторный анализ после незавершённой переупаковки) требует поэпизодного чтения истории завершённых эпизодов и проверки наличия и целостности готовых MKV-файлов на диске без изменения истории (`2.7`) и без жёсткой зависимости этапа анализа от наличия `mkvmerge` в `PATH`. До первого релиза схему достаточно дополнять в `001_init.up.sql`.

## Research Log

### Текущий разбор аниме, фикстуры и стратегии `anime_parser`
- **Context**: Сверка `Current State`, существующих стратегий в `config.toml` и тестовых фикстур в `internal/mediaparse/testdata/anime_fixtures.toml`.
- **Sources Consulted**:
  - `internal/usecase/processor/anime_pipeline.go`, `anime_pipeline_test.go`
  - `internal/mediaparse/media_files.go`, `series_parser.go`, `placeholders.go`, `name_parser.go`
  - `internal/mediaparse/testdata/anime_fixtures.toml`, `internal/infra/config/config.toml`
- **Findings**:
  - В `config.toml` настроены две стратегии `[[anime_parser.strategies]]` с `has_root_folder = true`: `folder_pattern = "%t TV-%s"` с `file_pattern = "%* S%s ep.%e%*"` и `%* %e.%*`.
  - В реальном qBittorrent `GetFiles` многофайловой раздачи с корневой папкой возвращает пути с префиксом корневой папки (например, `One Punch Man TV-2/RUS Sound/[AniPlague]/...`), тогда как в `anime_fixtures.toml` и одиночных случаях `files` могут начинаться сразу от корня раздачи при `TorrentName = "One Punch Man TV-2"`.
  - В `anime_fixtures.toml` бонус `One Punch Man S2 ep.01 creditless OP ver.[BDRemux].mkv` и его внешние дорожки (`...creditless OP ver.[BDRemux].AniPlague.mka`, `...Cafesubs.ass`) содержат `ep.01` и маркер `creditless`; если не классифицировать бонусы до группировки эпизодов, они создают ложный конфликт с `ep.01` и ложную «дорожку без видео».
  - Имя аниме-группы и языка внешних дорожек располагается либо в подкаталогах (например, `RUS Sound/[AniPlague]/...`, `RUS Subs/[Cafesubs]/...`), либо в захвате `%g` паттерна.
- **Implications**:
  - `AnimeParser` должен определять корневую папку через `detectCommonRootFolder(allPaths)` с запасным вариантом по `torrentName`, если у файлов нет общего префикса-папки.
  - Классификация бонусов (`extra`) по каталогам бонусов и характерным маркерам (`NCOP`, `NCED`, `NC AVANT`, `NC B-PART`, `creditless`, `textless` и т.п.) должна выполняться для видео и связанных вспомогательных дорожек до группировки основных эпизодов; перечни каталогов и маркеров стоит вынести в опциональную секцию `[anime_parser.extras]` файла `config.toml` с встроенным fallback (чтобы не ломать существующие пользовательские конфиги без автослияния) и описать в `docs/operations/configuration.md`.
  - `media_files.go` может перенести к себе общий хелпер `parseNonNegativeInt` из `series_parser.go` для переиспользования без дублирования.

### Граница с `anime-processing`, `apply-processing` и выбор стратегии
- **Context**: Проверка стыка `anime-analysis` с `anime-processing`, `apply-processing`, `docs/system/contracts/parsing-and-naming.md` и `docs/design/screen-map.md`.
- **Sources Consulted**:
  - `docs/specs/anime-analysis/requirements.md`, `brief.md`
  - `docs/specs/anime-processing/requirements.md`, `brief.md`
  - `docs/specs/apply-processing/requirements.md`
  - `docs/system/contracts/parsing-and-naming.md`, `docs/design/screen-map.md`, `docs/design/mockups/anime-analysis.html`
- **Findings**:
  - `anime-analysis` отвечает за разбор структуры, группы, постер, `extra`, разрешение конфликтов, ручной пересчёт, проверку переиспользования при сбойной переупаковке и подготовку плана; выбор/переназначение стратегии выполнения (`flat_rename` или `remux`) и проверка ресурсов диска/inode/`mkvmerge` относятся к `anime-processing`.
  - При этом экран анализа показывает действующую стратегию по умолчанию из конфигурации (`anime_processing.strategy`) и итоговые имена Jellyfin (`{Title} - SXXEXX.mkv` для `remux`, `{Title} - SXXEXX{ext}` для видео и `{Title} - SXXEXX.{lang}.{Group}{ext}` для дорожек в `flat_rename`).
  - В `internal/web/movie_analysis.go` уже находятся общие диспетчеры `handleAnalysisPost`, `handleAnalysisSnapshotGet`, `handleAnalysisApplyPost` и `writeSnapshotJSON`.
- **Implications**:
  - Передавать действующую стратегию по умолчанию (read-only `domain.AnimeStrategy`) в `animeanalysis.Service` для корректного предпросмотра имён и отображения в сводке, а в `domain.AnimeEnrichmentPlan` фиксировать оба представления целей (`RemuxTargetName` и `FlatTargetName` / треки с `Lang` и `Group`) и постер/`extra`/шрифты, чтобы `anime-processing` мог исполнять любую из двух стратегий без повторного парсинга.
  - Вынести общие диспетчеры `/analysis*` и `writeSnapshotJSON` из `internal/web/movie_analysis.go` в `internal/web/analysis_dispatch.go`, добавив `AnimeAnalysisService` и опциональный `AnimeApplyHandler` (с fallback `501 Not Implemented`).

### Повторный анализ после сбойной переупаковки (Требование 9)
- **Context**: Проектирование read-only проверки ранее завершённых эпизодов переупаковки и целостности MKV-файлов на диске.
- **Sources Consulted**:
  - `docs/system/data-model.md`, `internal/infra/db/migrations/001_init.up.sql`, `migrations.go`, `repository.go`, `db_test.go`
  - `internal/infra/remuxer/mkvmerge.go`
  - `docs/specs/anime-analysis/requirements.md` (Req 2.7, 9.1–9.4)
- **Findings**:
  - В `001_init.up.sql` у таблицы `anime` есть `processing_status`, `target_path`, `applied`, но нет таблицы для сохранённых параметров сборки отдельных эпизодов переупаковки; поскольку проект ещё не выходил в первый релиз, стартовую миграцию `001_init.up.sql` можно корректировать напрямую без создания инкрементальной `002_*`.
  - Требование `2.7` запрещает изменение истории при анализе, а `anime-analysis` не должен требовать наличия внешнего бинарника `mkvmerge` в `PATH` на этапе чтения.
- **Implications**:
  - Добавить таблицу `anime_remux_episodes` в `001_init.up.sql` (хранящую для каждого успешно собранного эпизода `torrent_hash`, `episode_number`, `target_name`, `target_file_path`, `video_path`, `audio_paths_json`, `subtitle_paths_json`, `font_paths_json`, `build_fingerprint`, `file_size`, `completed_at`) и реализовать read-only метод `GetIncompleteRemux` в `db.Repository` без методов записи в интерфейсе `animeanalysis`.
  - В `internal/usecase/animeanalysis` объявить два узких потребительских интерфейса: `RemuxHistoryReader` и `RemuxArtifactChecker`.
  - В `internal/infra/remuxer` реализовать быструю read-only проверку MKV-файла (`CheckMKV`): регулярный файл, `size > 0`, совпадение ожидаемого `file_size` (если > 0) и наличие 4-байтового EBML-заголовка Matroska (`0x1A 0x45 0xDF 0xA3`).

## Architecture Pattern Evaluation

| Option | Description | Strengths | Risks / Limitations | Notes |
|---|---|---|---|---|
| Самостоятельный пакет `internal/usecase/animeanalysis` + расширение `mediaparse`, `db` (read), `remuxer` (check), `web` | Чистая слоистая архитектура с узкими потребительскими интерфейсами (`TorrentReader`, `RemuxHistoryReader`, `RemuxArtifactChecker`) | Изоляция от legacy `processor`, соблюдение запрета мутации истории и qBittorrent на уровне интерфейсов, лёгкое модульное и интеграционное тестирование | Таблица `anime_remux_episodes` добавляется в `001_init.up.sql` до первого релиза | **Выбрано** |
| Расширение `internal/usecase/processor` | Добавление новой логики в `processAnimePipeline` и `ProcessTorrentAnalysis` | Нет нового пакета в `usecase` | Смешение с legacy `QBitClient` и мутациями, противоречит `structure.md` | Отклонено |
| Вызов `mkvmerge -J` при анализе для проверки целостности MKV | Проверка структуры контейнера через внешний процесс | Глубокая проверка треков MKV | Требует `mkvmerge` в `PATH` даже для `flat_rename` или первичного анализа, замедляет повторный пересчёт | Отклонено (достаточна проверка существования, размера и заголовка EBML) |

## Design Decisions

### Decision: Вынесение правил бонусов `extra` в опциональную секцию `[anime_parser.extras]` и руководство эксплуатации
- **Context**: Пользовательский `config.toml` не объединяется со встроенным, а релиз-группы аниме иногда используют нестандартные папки/теги бонусов (`PV`, `CM`, `Omake`, `Tokuten`).
- **Alternatives Considered**:
  1. Зашить списки каталогов и маркеров бонусов только в коде.
  2. Добавить опциональную секцию `[anime_parser.extras]` (`directories`, `markers`) в `config.toml` и `internal/infra/config` с автоматическим fallback на встроенный `DefaultAnimeExtrasRules()`, если секция не указана в пользовательском файле, а также описать типовые и нетиповые сценарии в `docs/operations/configuration.md`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Сохраняет обратную совместимость старых пользовательских конфигов (`configuration` Req 6.5), позволяет адаптировать распознавание бонусов без пересборки, отображает действующие правила в диагностическом снимке и даёт пользователю понятное руководство по типовым и нетиповым случаям.
- **Trade-offs**: Увеличивает встроенный `config.toml` на одну секцию; короткие пользовательские маркеры требуют проверки по границам токенов, чтобы не цеплять названия обычных эпизодов.
- **Follow-up**: Проверить тестами совместимость старых `config.toml` без `[anime_parser.extras]`, сопоставление маркеров по границам токенов и наличие правил `extras` в `AnimeDiagnosticSnapshot`.

### Decision: Отдельный чистый пакет `AnimeParser` и детерминированное извлечение групп/бонусов/постера
- **Context**: Сложная аниме-раздача сочетает в одном торренте видеофайлы, внешние дорожки в подкаталогах групп, бонусы (в том числе с номером серии вроде `ep.01 creditless OP`), постер и шрифты/немедийные файлы.
- **Alternatives Considered**:
  1. Пытаться адаптировать `SeriesParser` через флаги.
  2. Вынести чистый `AnimeParser` (`internal/mediaparse/anime_parser.go`), переиспользуя `media_files.go` и `ExtractMetadata`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Правила выделения `extra`, поиска `poster`, детекции шрифтов и извлечения групп озвучки/субтитров из относительных путей специфичны для аниме и не должны усложнять сериальный парсер.
- **Trade-offs**: Потребуется отдельный набор тестов `anime_parser_test.go` на базе `anime_fixtures.toml` и дополнительных граничных кейсов.
- **Follow-up**: Вынести `parseNonNegativeInt` в `media_files.go`, сохранив поведение `series_parser.go` без изменений.

### Decision: Неблокирующее управление составом и порядком групп без клиентского JavaScript
- **Context**: Требования `3.2–3.4` требуют включать по умолчанию все найденные группы в фиксированной детерминированной последовательности, показывать их покрытие и позволять уточнить состав и приоритетный порядок без JS (`ADR-002`).
- **Alternatives Considered**:
  1. Drag-and-drop на клиентском JavaScript.
  2. Чекбокс включения и числовое поле приоритета для каждой группы озвучки и субтитров со стабильной сортировкой `(Order, OriginalIndex/Name)` на сервере при `POST /analysis`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Полностью соответствует `ADR-002` и `screen-map.md`, работает одним `POST /analysis` вместе с ручной правкой паттерна и разрешением конфликтов видеофайлов.
- **Trade-offs**: Приоритет задаётся числом, а не перетаскиванием; при первом `GET` порядок фиксирован (алфавитная сортировка имён групп без учёта регистра).

### Decision: Read-only проверка переиспользования сбойной переупаковки по каноническому отпечатку эпизода
- **Context**: Требования `9.1–9.4` требуют сопоставлять планируемую сборку каждого эпизода (итоговое имя, основной видеофайл, упорядоченные дорожки, шрифты) с ранее завершёнными эпизодами и проверять наличие/целостность готовых MKV на диске.
- **Alternatives Considered**:
  1. Отложить всю логику переиспользования в `anime-processing`, оставив `anime-analysis` без информации о готовых эпизодах.
  2. Добавить read-only контракты `RemuxHistoryReader` (SQLite таблица `anime_remux_episodes`) и `RemuxArtifactChecker` (проверка файла и EBML-заголовка в `internal/infra/remuxer`), вычисляя канонический SHA-256 отпечаток сборки каждого эпизода в `animeanalysis`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Напрямую выполняет `9.1–9.4` на этапе анализа и пересчёта (включая немедленное снятие отметки переиспользования при смене состава групп или правке названия/сезона) без нарушения запрета на изменение истории (`2.7`).
- **Trade-offs**: Расширяет `001_init.up.sql` таблицей `anime_remux_episodes` на этапе `anime-analysis`; запись в таблицу будет реализована в `anime-processing`.

## Risks & Mitigations
- **Ложное срабатывание бонусов по коротким маркерам (`OP`, `ED`, `SP`) в названиях сериалов:** может отправить обычный эпизод в `extra`. — *Mitigation:* использовать строгие маркеры (`ncop`, `nced`, `nc avant`, `nc b-part`, `creditless`, `textless`, `clean op/ed`) с проверкой границ токенов и точных имён папок бонусов.
- **Несовпадение структуры путей в `anime_fixtures.toml` и qBittorrent `GetFiles`:** в фикстурах корневая папка задана отдельно от путей, а в qBittorrent входит в путь. — *Mitigation:* в `AnimeParser` проверять `detectCommonRootFolder(allPaths)` с fallback на `TorrentName` и отделять общие контейнерные папки (`RUS Sound`, `RUS Subs`) при извлечении имени группы.
- **Регрессия маршрутов `/analysis*` для фильмов и сериалов при выделении `analysis_dispatch.go`:** — *Mitigation:* сохранить совместимость всех маршрутов и форм `kino`/`serial` и прогнать `movie_analysis_test.go`, `series_analysis_test.go` и `mise run check`.

## References
- [brief.md](brief.md) — постановка, `Current State` и входные данные для проектирования.
- [requirements.md](requirements.md) — нормативные требования `anime-analysis` (`1.1–9.4`).
- [series-analysis/design.md](../series-analysis/design.md) — реализованный эталонный срез для сериалов.
- [screen-map.md](../../design/screen-map.md) и [anime-analysis.html](../../design/mockups/anime-analysis.html) — согласованная карта экранов и прототип экрана анализа аниме.
- [parsing-and-naming.md](../../system/contracts/parsing-and-naming.md) и [data-model.md](../../system/data-model.md) — контракты разбора имён, конвенций Jellyfin и модели данных.
- [structure.md](../../steering/structure.md) и [development.md](../../steering/development.md) — правила слоёв, переименований и обязательных проверок.
