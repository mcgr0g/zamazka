# Research & Design Decisions: external-lookup

## Summary
- **Feature**: `external-lookup`
- **Discovery Scope**: Extension + new isolated adapter (`internal/infra/search`, `internal/usecase/externallookup`, новый вложенный экран выбора в `internal/web`, точечные правки `internal/infra/config` и `welcome`)
- **Key Findings**:
  - Актуальная OpenAPI-спецификация `karust/openserp` v2.2.0 (`docs/openapi.yaml`) предоставляет готовый безопасный endpoint `GET /health` (без поисковых запросов во внешние системы), мультипоиск `GET /mega/search` и движковые маршруты `GET /{engine}/search` (`google`, `yandex`, `baidu`, `bing`, `duck`, `ecosia`), параметры `text`, `lang`, `limit`, конверт `SearchEnvelope`/`MegaSearchEnvelope` с `results[]` и `serp_features[]` и машиночитаемые коды ошибок `ErrorResponse`.
  - В `internal/infra/config` секция `[external_lookup]` уже существует, но не содержит `language`, не имеет переопределений `EXT_LOOKUP_*` и в `validateExternalLookup` останавливает запуск приложения при пустом `endpoint` или неверном/отсутствующем `timeout` вместо мягкой деградации в статус «недонастроен».
  - Все четыре существующие формы редактирования (`movie_analysis.go`, `series_analysis.go`, `anime_analysis.go`, `post_actions.go`) полностью восстанавливают состояние из плоских полей `r.PostForm`, что позволяет реализовать отдельный вложенный экран выбора без клиентского JS и без серверных сессий — через перенос всех полей формы и скрытый флаг `lookup_return=1`.
  - В `OverviewOnly` экран «Обзор» остаётся рабочим, поэтому проверка доступности `POST /external-lookup/check` регистрируется рядом с `GET /` (вне `scenarioRoutes()`, с `CrossOriginProtection`), а `POST /analysis/lookup` и `POST /history/{type}/{id}/edit/lookup` входят в `scenarioRoutes()` и в режиме `OverviewOnly` возвращают `503`.

## Research Log

### Контракт OpenSERP API v2.2.0
- **Context**: Требуется точный протокол поиска, передачи языка, проверки доступности на «Обзоре» и распознавания `bot challenge`, таймаутов и некорректных ответов.
- **Sources Consulted**: OpenAPI-спецификация `karust/openserp` (`docs/openapi.yaml`, версия API `2.2.0`).
- **Findings**:
  - **Маршруты поиска:** `GET /{engine}/search` (`engine` ∈ `google`, `yandex`, `baidu`, `bing`, `duck`, `ecosia`) и `GET /mega/search` (по умолчанию `mode=balanced`, `dedupe=true`, `merge=true`).
  - **Параметры запроса:** `text` (строка поиска), `lang` (опциональный код языка, например `RU`, `EN` — поведение зависит от движка), `limit` (1–100, по умолчанию 10).
  - **Успешный конверт v2 (`SearchEnvelope` / `MegaSearchEnvelope`):** поля `query`, `meta` (`engines_failed`, `engine_errors`), `results[]` (`rank`, `type`, `title`, `url`, `display_url`, `snippet`, `domain`, `engine`), `serp_features[]` (`type` включая `knowledge_panel`, `featured_snippet`, `ai_summary`, `title`, `text`, `links[]`) и `pagination` (плюс `clusters[]` для `/mega/search`).
  - **Обратная совместимость с OpenSERP v1:** ранние релизы возвращали плоский JSON-массив `[{rank, title, description, url, ad}]`; декодер несложно сделать совместимым с обоими форматами.
  - **Ошибки (`ErrorResponse`):** поля `error`, `code`, `message`, `reason`, `meta`. Значимые коды: `captcha_detected` (429), `blocked` (403/429), `rate_limited`, `search_timeout` (504), `request_timeout`, `parser_failure` (502), `engine_internal` (502), `all_engines_failed` (502), `circuit_open`, `proxy_*` (503).
  - **Проверка доступности:** `GET /health` возвращает `200` (для `healthy`/`degraded`) или `503` (для `unhealthy`) со схемой `HealthStatus` (`status`, `uptime`, `engines[]` с `name`, `initialized`, `status` ∈ `ready | not_initialized | circuit_open`). Альтернатива `/ready` проверяет только draining-состояние процесса и не даёт списка движков.
- **Implications**: Использование `GET /health` для кнопки «Проверить» полностью удовлетворяет требованию `5.2` (без поисковых запросов в поисковые системы и с полезной сводкой по готовым движкам). Декодер поддерживает и `SearchEnvelope` v2, и плоский массив v1, отсеивает рекламу (`type == "ad"`, `ad`, `is_ad`) и извлекает `title` + краткий контекст из домена/`snippet`/`description`.

### Состояние конфигурации и экрана «Обзор»
- **Context**: Нужны необязательный `language`, 5 ENV `EXT_LOOKUP_*` (без `EXT_LOOKUP_API_KEY`), мягкая деградация неполной настройки и статус + кнопка «Проверить» на «Обзоре».
- **Sources Consulted**: `internal/infra/config/config.go`, `config.toml`, `load_error.go`, `example.go`, `validation_test.go`, `internal/usecase/environment/info.go`, `cmd/zamazka/welcome_info.go`, `internal/web/welcome.go`, `internal/web/templates/welcome.html`.
- **Findings**:
  - В `config.toml` уже объявлена секция `[external_lookup]` с полями `enabled = false`, `provider = ""`, `endpoint = ""`, `timeout = "5s"`, `api_key = ""`.
  - В `applyEnvironment` поддерживаются только 6 ENV (`DATA_DIR`, `WEB_PORT`, `QBIT_*`). Переменная `EXT_LOOKUP_ENABLED` должна парситься через `strconv.ParseBool` (как `QBIT_SSL_IGNORE`).
  - `validateExternalLookup` сейчас возвращает фатальный `LoadError` при отсутствии `endpoint` / `timeout` или `timeout <= 0`, если `enabled = true`. Также отсутствует проверка URL-формата `endpoint` и допустимости `provider`.
  - `example.go` заменяет `api_key` на `""`, не затрагивая остальные ключи `[external_lookup]`, так что добавление `language = ""` не ломает `--example-config`.
  - `cmd/zamazka/welcome_info.go` сейчас очищает `ExternalLookupProvider` и `ExternalLookupEndpoint`, когда `Enabled == false`, и не передаёт язык или причину недонастроенности.
  - В `docs/operations/configuration.md` осталась устаревшая пометка, что фоновый сканер потеряшек `data.orphan_scan_min` «ещё не реализован» — её уместно синхронизировать при обновлении этого же файла.
- **Implications**: Разделить ошибки `[external_lookup]` на фатальные (синтаксис TOML, неверный тип `enabled` или не-строковый тип строковых полей, не-bool `EXT_LOOKUP_ENABLED`) и нефатальные семантические (пустой/невалидный `provider`, пустой/невалидный URL `endpoint`, отсутствующий/неположительный/неразбираемый `timeout` при `enabled = true`), переводящие сервис в `ExternalLookupStatusMisconfigured` с безопасным кодом причины. В `web.Dependencies` сервис `ExternalLookup` передаётся в обоих режимах (`runConnected` и `OverviewOnly`), чтобы кнопка «Проверить» работала на «Обзоре» всегда, но при `OverviewOnly` маршруты `/analysis/lookup` и `/history/{type}/{id}/edit/lookup` остаются заблокированными с `503`.

### Четыре экрана редактирования и проброс состояния без JS
- **Context**: Нужна единая механика перехода на отдельный вложенный экран выбора названия и возврата с сохранением всех несохранённых правок формы.
- **Sources Consulted**: `internal/web/movie_analysis.go`, `series_analysis.go`, `anime_analysis.go`, `post_actions.go`, `analysis_dispatch.go`, `handler.go`, шаблоны `movie_analysis.html`, `series_analysis.html`, `anime_analysis.html`, `post_action_edit.html`, `internal/mediaparse/media_files.go`, `internal/mediaparse/anime_parser.go`.
- **Findings**:
  - Все 4 формы используют обычные `POST`-запросы (`application/x-www-form-urlencoded`) с плоскими именами полей (`pattern`, `title`, `year`, `version`, `season`, `manual`, `matched_pattern`, `main_file`, `video_path_i`/`role_i`, `ep_num_i`/`ep_i_path_j`/`ep_i_role_j`, `voice_group_*_i`, `sub_group_*_i`, `revision`, `movie_version`).
  - **Краевой случай 1 (`post-actions`):** `rec.Completed.Fact.Renames[i].SourceName` для `anime` со стратегией `flat_rename` включает не только видео, но и внешние аудио/субтитры, постер и `extra`. Поэтому для источника «из имён файлов» в `post-actions` обязательно прогонять `SourceName` через классификатор основных видеофайлов `mediaparse` (иначе дорожки и `extra` загрязнят пересечение).
  - **Краевой случай 2 (пустой `pattern` при возврате в `/analysis`):** `resolveMoviePostManualSubmitted` / `resolveSeriesPostManualSubmitted` / `resolveAnimePostManualSubmitted` при отправке формы с пустым `pattern` на нераспознанной раздаче трактуют это как ручную отправку пустого паттерна и возвращают `ErrAnalysisEmptyPattern` (`422`). При возврате из экрана внешнего поиска (`lookup_return=1`) пользователь не нажимал «Пересчитать» с пустым паттерном — он просто подставил название или отменил выбор. Следовательно, при `lookup_return=1` и пустом `pattern` обработчики анализа должны выполнять повторный авто-анализ (`ManualSubmitted = false`), накладывая выбранное/прежнее название и все сохранённые правки (сезон/год/версия, группы, роли) без ошибки валидации.
  - **Краевой случай 3 (выбор `strategy` в `anime_analysis.html`):** селект `strategy` находится в верхней форме применения (`POST /analysis/apply`), а форма уточнения (`POST /analysis`) его не содержит. Чтобы не терять выбранную пользователем стратегию при походе во внешний поиск и обратно, в форме уточнения аниме нужно добавить скрытое поле `selected_strategy` (или синхронизировать текущее значение при рендере) — без клиентского JS сохраняется последнее серверно известное значение `SelectedStrategy` (при наличии `strategy` в запросе).
  - **Краевой случай 4 (атрибут `formaction`):** HTML5 `formaction` и `formnovalidate` поддерживаются всеми современными браузерами без JavaScript и позволяют кнопке «Найти во внешнем поиске» внутри существующей `<form>` отправлять все текущие значения полей пользователя на `/analysis/lookup` или `/history/{type}/{id}/edit/lookup`, не теряя несохранённых правок, сделанных прямо перед нажатием.
  - **Краевой случай 5 (CSRF и лимит размера формы):** `CrossOriginProtection` в `internal/web/handler.go` уже защищает мутирующие `POST`; `POST /analysis/lookup`, `POST /history/{type}/{id}/edit/lookup` и `POST /external-lookup/check` подключаются через `CrossOriginProtection`. Для `POST /analysis/lookup` подходит существующий `parseAnalysisForm`, а для `POST /history/{type}/{id}/edit/lookup` — `maxHistoryFormBytes` (64 КиБ) с учётом возможного длинного названия (достаточно для 200–500 байт UTF-8).
  - **Краевой случай 6 (загруженность `post_action_edit.html` и `postactions`):** `postactions.Service` уже имеет `LoadEditForm` (который проверяет доступность/блокировку карточки и возвращает `OriginalNames`, `Revision`, `Available`). Для чтения неизменных исходных имён и проверки блокировки достаточно минимального метода/адаптера поверх `postactions` (без дублирования логики блокировки).
- **Implications**: Использование `formaction` + скрытый перенос полей на экране выбора + `lookup_return=1` полностью решает сохранение несохранённых правок без JS и без серверного хранилища черновиков.

## Architecture Pattern Evaluation

| Option | Description | Strengths | Risks / Limitations | Notes |
|---|---|---|---|---|
| Отдельный пакет `internal/usecase/externallookup` + `internal/infra/search` + `internal/mediaparse/lookup_query.go` | Минимальные потребительские интерфейсы, чистый построитель запроса рядом с классификацией `mediaparse`, адаптер OpenSERP в `infra/search` | Строго следует `structure.md`, изолирует сеть от анализа и пост-действий, переиспользует классификацию видео и `AnimeExtrasRules` | Требует небольшого адаптера чтения qBittorrent и `postactions` в `cmd/zamazka` | Выбранный вариант |
| Встраивание внешнего поиска внутрь `movieanalysis` / `seriesanalysis` / `animeanalysis` / `postactions` | Каждый сервис получает ссылку на провайдер | Меньше пакетов | Дублирует сборку запроса, обработку ошибок и статус конфигурации в 4 пакетах | Отклонён |
| Серверные черновики форм в SQLite или памяти | Хранить снимок формы на сервере перед переходом на экран выбора | Короткий HTML на экране выбора | Вводит лишнее состояние, TTL и очистку, нарушает простоту `ADR-002` | Отклонён |

## Design Decisions

### Decision: Формат `external_lookup.provider` (`openserp` и `openserp:<engine>`)
- **Context**: В OpenSERP доступны и мультипоиск (`/mega/search`), и отдельные движки (`/{engine}/search`), при этом пользователь просил не раздувать `config.toml` лишними полями.
- **Alternatives Considered**:
  1. Поддерживать `provider = "openserp"` (= `openserp:mega`) и `provider = "openserp:<engine>"` для `{google, yandex, baidu, bing, duck, ecosia}`.
  2. Поддерживать только `provider = "openserp"` (всегда `/mega/search`) без выбора движка со стороны `zamazka`.
- **Selected Approach**: Вариант 1 (оставлен на утверждение пользователю при согласовании дизайна).
- **Rationale**: Не добавляет ни одного нового поля в TOML/ENV, но позволяет выбрать конкретный движок (например, `openserp:yandex` или `openserp:duck`), если другой движок временно выдаёт `bot challenge`.
- **Trade-offs**: Простая функция `ParseProviderSpec` (~25 строк) и явная проверка допустимого `<engine>` в `config.Load`.
- **Follow-up**: Зафиксировать допустимые значения в `docs/operations/configuration.md`.

### Decision: Подсказка типа контента в запросе к OpenSERP
- **Context**: `ProviderRequest` передаёт тип контента (`фильм`, `сериал`, `аниме`). Общий веб-поиск OpenSERP не имеет отдельного параметра типа контента в OpenAPI.
- **Alternatives Considered**:
  1. Добавлять в конец поискового текста короткое слово типа (`фильм` / `сериал` / `аниме` для `ru` или пустого языка; `movie` / `series` / `anime` для `en`), только если оно ещё отсутствует в запросе, и показывать итоговый текст в «Искали по: …».
  2. Отправлять текст запроса без слова типа контента.
- **Selected Approach**: Вариант 1 (оставлен на утверждение пользователю при согласовании дизайна).
- **Rationale**: Помогает отсечь нерелевантную выдачу (книги, вики-статьи об объектах, игры) при поиске коротких или неоднозначных названий.
- **Trade-offs**: Пользователь всегда видит фактически отправленную строку в «Искали по: …» и понимает, откуда взялось слово типа.

### Decision: Алгоритм пересечения повторяющихся частей имён основных видеофайлов
- **Context**: Для источника «из имён файлов» без дублирования стратегий `mediaparse` нужно выделять общую повторяющуюся часть имён основных видеофайлов.
- **Alternatives Considered**:
  1. Посимвольный/префиксный общий фрагмент (`longest common prefix`).
  2. Упорядоченное пересечение токенов: нормализация (снятие расширения, замена `.`, `_`, `-` на пробел, разбиение по пробелам, сравнение без учёта регистра с сохранением исходного регистра первого файла); для `n == 1` — все токены единственного файла; для `n >= 2` — токены, встречающиеся во всех файлах; если для `n >= 3` строгое пересечение пусто — фоллбэк на токены, встречающиеся минимум в `ceil(n/2)` файлах.
- **Selected Approach**: Вариант 2.
- **Rationale**: Устойчив к разному расположению номера серии и различающимся суффиксам (`1080p` vs `720p`, `08v2`), не требует regex-библиотеки стратегий и детерминирован.
- **Trade-offs**: При одинаковом префиксе релиз-группы в каждом файле группа остаётся в токенах (для таких случаев пользователь выбирает «Из поля названия» или «Из имени корневой папки» — именно для этого введён переключатель из 3 источников).

### Decision: Мягкая деградация неполной настройки `[external_lookup]`
- **Context**: Требование `4.3` требует не останавливать запуск приложения при неполной или семантически непригодной настройке включённого внешнего поиска, сохраняя fail-fast на синтаксических и типовых ошибках конфига.
- **Alternatives Considered**:
  1. Возвращать `LoadError` при невалидных `endpoint`/`timeout`/`provider` (текущее поведение).
  2. Оставлять фатальным только парсинг TOML, неверные типы полей и не-bool `EXT_LOOKUP_ENABLED`; семантические ошибки включённого `[external_lookup]` (пустой/неизвестный `provider`, пустой/невалидный URL `endpoint`, отсутствующий/неразбираемый/неположительный `timeout`) фиксировать в `ExternalLookupConfig.Status = Misconfigured` и `MisconfigCode` без ошибки `config.Load`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Гарантирует, что пользователь увидит статус «Недонастроен» и безопасную причину прямо в «Обзоре» и на формах, не теряя доступ к локальному обогащению.

### Decision: Маршрутизация `POST /external-lookup/check` вне `scenarioRoutes()`
- **Context**: В режиме `OverviewOnly` (когда стартовый вход в qBittorrent не удался) «Обзор» остаётся единственным доступным экраном, а все сценарные маршруты из `scenarioRoutes()` отвечают `503`.
- **Selected Approach**: Регистрировать `POST /external-lookup/check` в `registerRoutes` рядом с `GET /` (с `CrossOriginProtection`), а `POST /analysis/lookup` и `POST /history/{type}/{id}/edit/lookup` — внутри `scenarioRoutes()` (с `useCSRF: true`).
- **Rationale**: Проверка доступности OpenSERP не зависит от qBittorrent и относится к диагностике экрана «Обзор», тогда как подбор названия при анализе и правке истории требует живого контекста загрузок (`5.3`).

## Risks & Mitigations
- **Ложное срабатывание `ErrAnalysisEmptyPattern` при возврате из внешнего поиска на нераспознанной раздаче:** закрывается явным скрытым флагом `lookup_return=1`, проверенным тестами для всех трёх типов анализа (`movie`, `series`, `anime`).
- **Утечка `api_key` или сырых ответов OpenSERP в логи/UI/ошибки:** `OpenSERPClient` никогда не возвращает сырой текст HTTP-тела в ошибках (только класс sentinel-ошибки и безопасное описание для журнала без query/секретов); `api_key` не передаётся в `environment.Info`, не пишется в `LoadError` и очищается в `--example-config`.
- **Подмена/поломка вёрстки длинными названиями (80–230+ символов):** на экране выбора `overflow-wrap: anywhere` / `word-break: break-word`, без `text-overflow: ellipsis` и `white-space: nowrap`; отдельная строка радиокарточки во всю ширину и вынесенная вниз кнопка «Подставить выбранное».
- **Неучтённый размер ответа OpenSERP:** `io.LimitReader(resp.Body, maxResponseBytes+1)` с лимитом `2 MiB` и возвратом `ErrExternalLookupBadResponse` при превышении.
- **Смена `anime` `selected_strategy` при походе во внешний поиск:** скрытое поле `selected_strategy` в форме уточнения; при `lookup_return=1` восстанавливается на экране анализа аниме.
- **Превышение `maxHistoryFormBytes` (64 КиБ) при очень большом числе файлов:** в `post_action_edit.html` передаются только скалярные поля формы (`revision`, `title`, `season`/`year`/`movie_version`, `pattern`, `lookup_source`), а `OriginalNames` перечитываются из БД по ключу истории на сервере — форма остаётся компактной (< 4 КиБ).

## References
- [docs/specs/external-lookup/brief.md](brief.md) — актуализированная постановка
- [docs/specs/external-lookup/requirements.md](requirements.md) — утверждённые требования (`1.1–5.3`)
- [docs/design/screen-map.md](../../design/screen-map.md) — обновлённая карта экранов (11 экранов)
- [docs/design/mockups/external-lookup.html](../../design/mockups/external-lookup.html) — автономный HTML-мокап
- [docs/system/decisions/ADR-002-server-rendered-web-ui.md](../../system/decisions/ADR-002-server-rendered-web-ui.md) — серверный Web UI без клиентского JS
- [docs/system/decisions/ADR-003-external-lookup-provider.md](../../system/decisions/ADR-003-external-lookup-provider.md) — решение по провайдеру OpenSERP
- [OpenSERP OpenAPI Specification (`docs/openapi.yaml`)](https://github.com/karust/openserp/blob/main/docs/openapi.yaml) — контракт API `karust/openserp` v2.2.0
