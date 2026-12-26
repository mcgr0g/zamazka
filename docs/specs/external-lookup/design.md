# Technical Design: external-lookup

## Overview

**Purpose.** Спецификация `external-lookup` добавляет необязательную подсказку названия контента из внешнего поискового сервиса (первая реализация — OpenSERP) по явному запросу пользователя на всех четырёх экранах редактирования названия (`movie-analysis`, `series-analysis`, `anime-analysis`, `post-actions`), с выбором источника запроса, отдельным вложенным экраном выбора длинных названий без обрезки, настройкой через `[external_lookup]` / `EXT_LOOKUP_*` (включая `language`), мягкой деградацией при недонастроенности и разовой проверкой доступности на экране «Обзор».

**Users.** Пользователь `zamazka` уточняет название фильма, сериала или аниме, не покидая приложение и не теряя несохранённых правок формы, при полном контроле над итоговым названием и без риска сорвать запуск или локальное обогащение.

**Impact.** Добавляются пакеты `internal/usecase/externallookup` и `internal/infra/search`, чистые функции построения поискового запроса в `internal/mediaparse/lookup_query.go`, доменные контракты в `internal/domain/external_lookup.go`, адаптеры в `cmd/zamazka/external_lookup_adapter.go`, вложенный экран выбора и нижние блоки запуска в `internal/web`, а также выполняются точечные обновления `internal/infra/config` и `welcome` первой волной внутри реализации `external-lookup`.

### Goals
- Явный запуск внешнего поиска из нижней зоны действий форм анализа и «Правки названия» с переключателем из трёх источников запроса без дублирования стратегий `mediaparse`.
- Отдельный вложенный серверный экран выбора с полноширинными радиокарточками без обрезки длинных названий (80–230+ символов) и нижними кнопками подтверждения/отмены.
- Единая подстановка выбранного варианта строго в поле «Название» с полным сохранением правок исходной формы без клиентского JS и без автоприменения.
- Настройка через `[external_lookup]` (с необязательным `language`) и пять переменных `EXT_LOOKUP_*` (без `EXT_LOOKUP_API_KEY`), мягкая деградация в статус «Недонастроен» и безопасная кнопка «Проверить» на «Обзоре» (`GET /health` OpenSERP).

### Non-Goals
- Автоматический запуск внешнего поиска при открытии анализа, «Правки названия» или «Обзора».
- Платные или требующие ключа провайдеры и переменная `EXT_LOOKUP_API_KEY`.
- Переключение языка на экранах анализа или «Правки названия», отдельное поле произвольного поискового запроса, особая подстановка года/сезона по категориям.
- Вторая система стратегий очистки релиз-тегов поверх `mediaparse`.
- Сохранение описаний, рейтингов, актёров или постеров из выдачи внешнего поиска; изменение `mise.toml`; раздувание встроенного `config.toml` комментариями под провайдеров.

## Boundary Commitments

### This Spec Owns
- Контракты внешнего поиска, статусов конфигурации, результатов и sentinel-ошибок (`internal/domain/external_lookup.go`).
- Чистые функции фильтрации основных видеофайлов и сборки поискового запроса из трёх источников (`internal/mediaparse/lookup_query.go`).
- Адаптер OpenSERP v2/v1 (`internal/infra/search`) с проверкой доступности `GET /health`, лимитом ответа `2 MiB`, таймаутами, классификацией `ErrorResponse` и независимой проверкой TLS.
- Прикладной сервис `internal/usecase/externallookup` с минимальными потребительскими интерфейсами.
- Серверные маршруты, нижний блок запуска на 4 экранах, вложенный экран выбора названия, перенос несохранённого состояния формы без JS и проверка доступности на экране «Обзор».
- Точечные правки смежных закрытых спецификаций, выполняемые **первой волной внутри `external-lookup`** с синхронизацией их документации:
  - `configuration`: поле `external_lookup.language`, 5 переменных `EXT_LOOKUP_*`, мягкая деградация неполной настройки `[external_lookup]`, обновление `docs/specs/configuration/requirements.md`, `docs/operations/configuration.md` и `.env.template`;
  - `welcome`: статус «Недонастроен» с причиной, показ языка и кнопка «Проверить» на «Обзоре», обновление `docs/specs/welcome/requirements.md`.

### Out of Boundary
- Локальный разбор паттернов, три состояния анализа и подготовка планов (`movie-analysis`, `series-analysis`, `anime-analysis`).
- Исполнение планов, `DryRun`, переупаковка (`apply-processing`, `anime-processing`).
- Сохранение изменений, постеры по ссылке и `nfo-файлы` (`post-actions`).
- История, потеряшки и перезагрузки (`processing-history`, `orphan-handling`, `redownload`).
- Каскад выбора `config.toml` и автономный старт с SQLite (`configuration`, `first-run`).

### Allowed Dependencies
- Внутри процесса: `internal/domain`, `internal/mediaparse`, `internal/usecase/externallookup`, `internal/usecase/environment`, `internal/infra/search`, `internal/infra/config`, `internal/infra/qbittorrent` (через адаптер в `cmd/zamazka`), `internal/usecase/postactions` (через адаптер в `cmd/zamazka`), `internal/web`, `cmd/zamazka`.
- Направление импортов строго по [structure.md](../../steering/structure.md):
  - `internal/web` → `internal/domain`, `internal/usecase/*`;
  - `internal/usecase/externallookup` → `internal/domain`, `internal/mediaparse` (без импорта `internal/infra/*`);
  - `internal/infra/search` → `internal/domain` (неявно удовлетворяет потребительскому интерфейсу `Provider`);
  - `cmd/zamazka` связывает реализации с потребительскими интерфейсами.
- Внешние системы: HTTP-API OpenSERP (`karust/openserp`, OpenAPI 3.0.3 / v2.2.0 `docs/openapi.yaml`) и read-only запросы qBittorrent (`GetDownload`, `GetFiles`). Новых сторонних Go-библиотек нет — только стандартная библиотека.

### Revalidation Triggers
- Изменение полей форм анализа (`movie_analysis.go`, `series_analysis.go`, `anime_analysis.go`) или `post_action_edit.html`: перепроверить `collectPreservedFormFields` и возврат `lookup_return=1`.
- Изменение `AnimeExtrasRules` или классификации расширений в `internal/mediaparse`: перепроверить `FilterPrimaryVideoPaths`.
- Изменение `config.ExternalLookupConfig` или `environment.Info`: перепроверить `welcome`, `configuration` и `cmd/zamazka/welcome_info.go`.
- Переход на новую версию OpenAPI OpenSERP или добавление второго провайдера: перепроверить [ADR-003](../../system/decisions/ADR-003-external-lookup-provider.md) и `internal/infra/search/openserp.go`.

## Architecture

### Architecture Pattern & Boundary Map

```mermaid
flowchart LR
    Web[Серверный Web UI] --> EL[Сервис externallookup]
    Web --> An[Сервисы анализа и postactions]
    EL --> MP[mediaparse query builder]
    EL --> Prov[Provider OpenSERPClient]
    EL --> QB[Адаптер qBittorrent]
    EL --> PA[Адаптер postactions]
    Cfg[config.Load] --> Env[environment.Info]
    Cfg --> Prov
    Cfg --> EL
    Env --> Web
    Prov --> OpenSERP[OpenSERP API]
    QB --> Torrent[qBittorrent API]
```

**Architecture Integration.**
- **Selected pattern:** изолированный прикладной сервис `internal/usecase/externallookup` с минимальными потребительскими интерфейсами (`interface.go`) и инфраструктурный адаптер `internal/infra/search`.
- **Existing patterns preserved:** `CrossOriginProtection` на всех новых `POST`, единый реестр `scenarioRoutes()` с паритетом `OverviewOnly` (`503`) для сценариев поиска, независимая проверка `POST /external-lookup/check` рядом с `GET /` для экрана «Обзор», отсутствие клиентского JS ([ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md)), передача многопольных входных структур по указателю `*T` (`gocritic` `hugeParam`).
- **Steering compliance:** полное соответствие [structure.md](../../steering/structure.md), [tech.md](../../steering/tech.md), [development.md](../../steering/development.md) и [screen-map.md](../../design/screen-map.md).

### Technology Stack

| Layer | Choice / Version | Role in Feature | Notes |
|---|---|---|---|
| Web | Go 1.25.7, `net/http`, `html/template`, Bulma 1.0.4 | Блок запуска внизу 4 форм, вложенный экран выбора с радиокарточками, проверка на «Обзоре» | [ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md), [external-lookup.html](../../design/mockups/external-lookup.html) |
| Application | Go 1.25.7 (`context`, `errors`, `strings`) | Оркестрация поиска, валидация состояния и блокировок | `internal/usecase/externallookup` |
| Parsing | Go stdlib (`path`, `strings`, `slices`) | Фильтрация основных видео и упорядоченное пересечение токенов | `internal/mediaparse/lookup_query.go` |
| Infrastructure | Go stdlib (`net/http`, `net/url`, `encoding/json`, `io`) | Клиент OpenSERP v2/v1 (`GET /health`, `/mega/search`, `/{engine}/search`) | `internal/infra/search`, без новых зависимостей |
| Configuration | Viper 1.21.0 + ENV | Поле `language`, 5 `EXT_LOOKUP_*`, мягкая деградация | `internal/infra/config` |

## Requirements Traceability Matrix

| ID | Требование (кратко) | Компоненты / маршруты | Проверка (тесты) |
|---|---|---|---|
| `1.1` | Явный запуск для фильма/сериала/аниме и `post-actions` с передачей типа контента | `POST /analysis/lookup`, `POST /history/{type}/{id}/edit/lookup`, `externallookup.Service` | `usecase/externallookup`, `web/external_lookup_test.go` |
| `1.2` | Многофайловый источник «из имён файлов»: повторяющиеся части только основных видеофайлов | `mediaparse.FilterPrimaryVideoPaths`, `BuildExternalLookupQuery` | `mediaparse/lookup_query_test.go` |
| `1.3` | Однофайловый источник «из имён файлов»: имя единственного основного видеофайла | `mediaparse.BuildExternalLookupQuery` | `mediaparse/lookup_query_test.go` |
| `1.4` | Никаких автозапросов при открытии анализа, правки названия и «Обзора» | `handle*Get`, `handleOverview` | `web/external_lookup_test.go`, browser test |
| `1.5` | Источник «из поля названия» использует текущее значение поля | `mediaparse.BuildExternalLookupQuery` (`ExternalLookupSourceTitleField`) | `mediaparse/lookup_query_test.go`, `web/external_lookup_test.go` |
| `1.6` | При непустом поле названия по умолчанию выбран источник «из поля названия» | `build*ViewData` (4 экрана) | `web/external_lookup_test.go` |
| `1.7` | Источник «из имени корневой папки» очищает разделители | `mediaparse.BuildExternalLookupQuery` (`ExternalLookupSourceFolderName`) | `mediaparse/lookup_query_test.go` |
| `1.8` | В `post-actions` (включая `remux`) источник «из имён файлов» берёт неизменные исходные имена из истории | `cmd` адаптер `postactions`, `LookupForPostAction` | `usecase/externallookup`, `web/external_lookup_test.go` |
| `1.9` | Нет запроса при пропавшей загрузке в qBittorrent или заблокированной карточке `post-actions` | `LookupForAnalysis`, `LookupForPostAction` | `usecase/externallookup`, `web/external_lookup_test.go` |
| `1.10` | Показ фактически использованного запроса («Искали по: …»), смена источника и повтор | `templates/external_lookup.html`, `handle*LookupPost` | `web/external_lookup_test.go`, browser test |
| `2.1` | Выключен / не настроен / недонастроен: локальная работа без сбоев, статус с причиной, без сетевого запроса | `config.Load`, `externallookup.Service`, 4 экрана, `welcome.html` | `config`, `usecase/externallookup`, `web` |
| `2.2` | Полные варианты без обрезки с переносом строк и кратким контекстом на отдельном экране | `internal/infra/search/openserp.go`, `templates/external_lookup.html` | `infra/search`, `web/external_lookup_test.go` |
| `2.3` | Пустая выдача: понятное сообщение, прежнее название и поля сохранены | `templates/external_lookup.html` | `usecase/externallookup`, `web/external_lookup_test.go` |
| `2.4` | Сбой сети, таймаут, `bot challenge`, ошибка или некорректный ответ: не блокирует работу, прежнее название сохранено | `OpenSERPClient` маппинг ошибок, `templates/external_lookup.html` | `infra/search/openserp_test.go`, `web/external_lookup_test.go` |
| `2.5` | Никаких изменений в qBittorrent, на диске и в SQLite; не сохраняются описания, рейтинги и постеры | Только read-only интерфейсы в `externallookup` | `usecase/externallookup`, `cmd/external_lookup_browser_test.go` |
| `2.6` | Поддержка незавершённых загрузок по снимку qBittorrent без чтения диска | `qbExternalLookupAdapter` (`GetDownload` + `GetFiles`) | `cmd/external_lookup_adapter_test.go` |
| `3.1` | Запрет автоприменения без показа и явного подтверждения выбора | `templates/external_lookup.html` → возврат в форму | `web/external_lookup_test.go` |
| `3.2` | Подстановка строго в поле «Название» (без особых правил по категориям), возврат с пересчётом предпросмотра без переименования/записи | `handle*LookupPost`, `lookup_return=1`, `movie/series/anime/post_actions` | `web/external_lookup_test.go`, browser test |
| `3.3` | Отказ / «‹ Назад» оставляют прежнее название без изменений | Кнопка «Оставить прежнее» с сохранением исходного `title` | `web/external_lookup_test.go` |
| `3.4` | После выбора и подтверждения плана/действия используется итоговое подтверждённое название | Штатный контур `POST /analysis/apply` и `POST /history/.../edit/apply` | `web/external_lookup_test.go`, browser test |
| `3.5` | Полное сохранение несохранённых правок формы (паттерн, сезон/год/версия, группы, роли, стратегия, `revision`) | `collectPreservedFormFields`, `lookup_return=1`, `selected_strategy` | `web/external_lookup_test.go` |
| `3.6` | Варианты как радиокнопки с отдельной нижней кнопкой подтверждения (без мгновенного выбора по клику) | `templates/external_lookup.html` (`<input type="radio">`) | `web/external_lookup_test.go`, browser test |
| `4.1` | Пять ENV `EXT_LOOKUP_*` перекрывают непустыми значениями параметры TOML | `config.applyEnvironment` | `internal/infra/config/validation_test.go` |
| `4.2` | Глобальный `language` передаётся в OpenSERP (`&lang=...`); пустой или неподдерживаемый не даёт ошибки | `OpenSERPClient.Search` | `infra/search/openserp_test.go`, `config` |
| `4.3` | Неполная/семантически непригодная настройка включённого `[external_lookup]` не останавливает старт → статус «Недонастроен» | `config.evaluateExternalLookup` | `internal/infra/config/validation_test.go` |
| `4.4` | Loopback/LAN по умолчанию; проверка схемы/userinfo/fragment; лимит тела `2 MiB` и таймаута; независимый TLS | `search.ValidateEndpointURL`, `http.Client` с дефолтным `Transport` | `infra/search/openserp_test.go` |
| `4.5` | Секрет (`api_key`) не попадает в логи, «Обзор», ошибки, диагностические снимки и отчёты истории | `config.LoadError`, `example.go`, `environment.Info`, `OpenSERPClient` | `config`, `infra/search`, `web/welcome_test.go` |
| `5.1` | «Обзор» показывает `Выключен` / `Недонастроен` (+ причина) / `Настроен` (`provider`, безопасный адрес, `language`) без автозапроса | `welcome.go`, `welcome.html`, `welcome_info.go` | `cmd/welcome_info_test.go`, `web/welcome_test.go` |
| `5.2` | Кнопка «Проверить» на «Обзоре» вызывает `GET /health` без поисковых запросов и выводит результат | `POST /external-lookup/check`, `OpenSERPClient.CheckHealth`, `welcome.html` | `infra/search`, `web/external_lookup_test.go`, browser test |
| `5.3` | В режиме «Только Обзор» сценарии поиска в анализе и `post-actions` недоступны (`503`) | `scenarioRoutes()` + `TestOverviewOnlyRouteParity` | `internal/web/overview_only_test.go` |

## File Structure Plan

### New Files
```
internal/
├── domain/
│   └── external_lookup.go          # Типы источников, статусов, запросов, результатов, проверки и sentinel-ошибок
├── mediaparse/
│   ├── lookup_query.go             # FilterPrimaryVideoPaths и BuildExternalLookupQuery
│   └── lookup_query_test.go        # Unit-тесты 3 источников, фильтрации и пересечения токенов
├── infra/
│   └── search/
│       ├── openserp.go             # OpenSERPClient, ParseProviderSpec, Search (v2+v1), CheckHealth (/health)
│       └── openserp_test.go        # Тесты httptest.Server: v2, v1, knowledge_panel, ad, 403/429/504/502, /health, лимиты
├── usecase/
│   └── externallookup/
│       ├── interface.go            # Потребительские интерфейсы Provider, TorrentLookupReader, PostActionLookupReader
│       ├── service.go              # ConfigState, CheckHealth, LookupForAnalysis, LookupForPostAction
│       └── service_test.go         # Unit-тесты сервиса, блокировок и изоляции ошибок
└── web/
    ├── external_lookup.go          # POST /external-lookup/check, /analysis/lookup, /history/{type}/{id}/edit/lookup
    ├── external_lookup_test.go     # HTTP/DOM-тесты (goquery) всех 4 форм, экрана выбора, сохранения правок, CSRF
    └── templates/
        └── external_lookup.html    # Вложенный экран выбора с полноширинными радиокарточками без обрезки
cmd/zamazka/
├── external_lookup_adapter.go      # Адаптер qBittorrent (GetDownload + GetFiles) и адаптер чтения postactions
├── external_lookup_adapter_test.go # Тесты классификации ошибок адаптера
└── external_lookup_browser_test.go # Сквозной браузерный smoke-тест (ZAMAZKA_BROWSER_TEST=1) с fake OpenSERP
```

### Modified Files
- `internal/infra/config/config.toml` — добавить `language = ""` в секцию `[external_lookup]` (без раздувания комментариями).
- `internal/infra/config/config.go`, `load_error.go`, `config_test.go`, `validation_test.go` — добавить `Language`, `Status`, `MisconfigCode`, 5 переменных `EXT_LOOKUP_*` (без `EXT_LOOKUP_API_KEY`), мягкую деградацию семантических ошибок `[external_lookup]`.
- `internal/usecase/environment/info.go`, `cmd/zamazka/welcome_info.go`, `cmd/zamazka/welcome_info_test.go` — добавить `ExternalLookupStatus`, `ExternalLookupLanguage`, `ExternalLookupMisconfigCode`.
- `internal/web/welcome.go`, `internal/web/welcome_test.go`, `internal/web/templates/welcome.html` — три статуса, показ языка, форма `POST /external-lookup/check` с кнопкой «Проверить» и результатом проверки.
- `internal/web/handler.go`, `internal/web/overview_only_test.go` — поле `ExternalLookup ExternalLookupService` в `Dependencies`; `POST /external-lookup/check` в `registerRoutes` с `CrossOriginProtection`; `POST /analysis/lookup` и `POST /history/{type}/{id}/edit/lookup` в `scenarioRoutes()` с `useCSRF: true` и тестом паритета `OverviewOnly` (`503`).
- `internal/web/movie_analysis.go`, `series_analysis.go`, `anime_analysis.go`, `post_actions.go` и шаблоны `movie_analysis.html`, `series_analysis.html`, `anime_analysis.html`, `post_action_edit.html` — нижний блок внешнего поиска с `formaction`, источник по умолчанию «из поля названия» при непустом `Title`, обработка `lookup_return=1` при пустом `pattern`, проброс `selected_strategy` в анализе аниме.
- `cmd/zamazka/main.go`, `cmd/zamazka/main_test.go` — сборка `search.NewOpenSERPClient` и `externallookup.NewService`; передача `ExternalLookup` в `web.Dependencies` в обоих режимах (в `OverviewOnly` — только для кнопки «Проверить» на «Обзоре», без адаптера qBittorrent/postactions).
- Документация, синхронизируемая внутри задач реализации: `docs/specs/configuration/requirements.md`, `docs/specs/welcome/requirements.md`, `docs/operations/configuration.md` (также убрать устаревшую фразу про нереализованный `orphan_scan_min`), `.env.template`, `docs/steering/structure.md`, `docs/steering/tech.md`, `docs/system/context.md`, `docs/specs/external-lookup/brief.md`.

## System Flows

### Поток 1: Поиск названия из анализа (с сохранением правок и `lookup_return=1`)

```mermaid
sequenceDiagram
    participant U as Пользователь
    participant W as Web UI
    participant S as externallookup Service
    participant QB as qBittorrent Adapter
    participant OS as OpenSERP

    U->>W: POST /analysis/lookup (formaction из формы уточнения)
    W->>W: Собрать preservedFields (все поля формы)
    W->>S: LookupForAnalysis(ctx, req)
    S->>QB: ReadTorrent(ctx, hash)
    alt Торрент отсутствует или ошибка qBittorrent
        QB-->>S: ErrAnalysisDownloadNotFound / Unavailable
        S-->>W: Ошибка (запрос в OpenSERP не отправляется)
        W-->>U: Штатный экран ошибки анализа
    else Загрузка найдена
        S->>S: BuildExternalLookupQuery (3 источника)
        S->>OS: Search(ctx, query, contentType, language)
        OS-->>S: Кандидаты или ErrExternalLookup*
        S-->>W: ExternalLookupResult
        W-->>U: Экран «Внешний поиск» (радиокарточки + preservedFields)
    end
    U->>W: «Подставить выбранное» → POST /analysis (lookup_return=1, title=выбранное)
    W-->>U: Исходная форма с новым title, всеми правками и пересчитанным предпросмотром
```

### Поток 2: Поиск названия из «Правки названия» (`post-actions`)

```mermaid
sequenceDiagram
    participant U as Пользователь
    participant W as Web UI
    participant S as externallookup Service
    participant PA as postactions Adapter
    participant OS as OpenSERP

    U->>W: POST /history/{type}/{id}/edit/lookup (formaction)
    W->>S: LookupForPostAction(ctx, req)
    S->>PA: LoadPostActionLookupInput(ctx, key)
    alt Карточка заблокирована или не найдена
        PA-->>S: Blocked / NotFound
        S-->>W: Ошибка (запрос в OpenSERP не отправляется)
        W-->>U: Экран блокировки / ошибки правки
    else Доступна
        S->>S: FilterPrimaryVideoPaths(OriginalNames) + BuildExternalLookupQuery
        S->>OS: Search(ctx, query, contentType, language)
        OS-->>S: Кандидаты или ошибка
        W-->>U: Экран «Внешний поиск» (radio + скалярные поля + revision)
    end
    U->>W: «Подставить выбранное» → POST /history/{type}/{id}/edit (lookup_return=1)
    W-->>U: Форма «Правка названия» с новым title, revision и предпросмотром
```

### Поток 3: Разовая проверка доступности на экране «Обзор»

```mermaid
sequenceDiagram
    participant U as Пользователь
    participant W as Web UI
    participant S as externallookup Service
    participant OS as OpenSERP

    U->>W: POST /external-lookup/check
    W->>S: CheckHealth(ctx)
    alt Выключен или недонастроен
        S-->>W: Status (без сетевого запроса)
    else Настроен
        S->>OS: GET /health
        OS-->>S: HealthStatus или ошибка
        S-->>W: ExternalLookupHealthResult
    end
    W-->>U: Экран «Обзор» (200) с результатом проверки
```

## Component & Contract Details

### 1. Доменные контракты (`internal/domain/external_lookup.go`)

- `ExternalLookupSource`: `ExternalLookupSourceTitleField` (`"title"`), `ExternalLookupSourceFiles` (`"files"`), `ExternalLookupSourceFolder` (`"folder"`).
- `ExternalLookupStatusKind`: `ExternalLookupDisabled` (`"disabled"`), `ExternalLookupMisconfigured` (`"misconfigured"`), `ExternalLookupReady` (`"ready"`).
- `ExternalLookupMisconfigReason`: `""`, `"missing_provider"`, `"unknown_provider"`, `"missing_endpoint"`, `"invalid_endpoint"`, `"missing_timeout"`, `"invalid_timeout"`.
- `ExternalLookupConfigState`: `Status`, `MisconfigReason`, `Provider`, `DisplayEndpoint`, `Language`.
- `ExternalLookupCandidate`: `Title` (без обрезки), `Context` (необязательный, до `180` рун).
- `ExternalLookupProviderRequest` (`*T`): `Query string`, `ContentType DownloadCategory`, `Language string`.
- `ExternalLookupProviderResult`: `Candidates []ExternalLookupCandidate`.
- `ExternalLookupHealthResult`: `Available bool`, `Degraded bool`, `ReadyEngines []string`, `UnavailableEngines []string`, `StatusCode string`, `Err error`.
- `ExternalLookupAnalysisRequest` (`*T`): `TorrentHash string`, `ContentType DownloadCategory`, `Source ExternalLookupSource`, `TitleField string`.
- `ExternalLookupPostActionRequest` (`*T`): `Key HistoryKey`, `Source ExternalLookupSource`, `TitleField string`.
- `ExternalLookupResult`: `Source ExternalLookupSource`, `Query string`, `Candidates []ExternalLookupCandidate`, `ConfigState ExternalLookupConfigState`, `Err error`.
- Sentinel-ошибки:
  - `ErrExternalLookupDisabled` (`"external lookup disabled"`)
  - `ErrExternalLookupMisconfigured` (`"external lookup misconfigured"`)
  - `ErrExternalLookupUnavailable` (`"external lookup unavailable"`)
  - `ErrExternalLookupTimeout` (`"external lookup timed out"`)
  - `ErrExternalLookupBotChallenge` (`"external lookup bot challenge detected"`)
  - `ErrExternalLookupBadResponse` (`"external lookup returned invalid response"`)
  - `ErrExternalLookupEmptyQuery` (`"external lookup query is empty"`)

### 2. Конфигурация и мягкая деградация (`internal/infra/config`)

- Добавить `Language string` (`mapstructure:"language"`) и служебные поля `Status domain.ExternalLookupStatusKind`, `MisconfigReason domain.ExternalLookupMisconfigReason` в `ExternalLookupConfig`.
- Добавить в `internal/infra/config/config.toml` внутри `[external_lookup]` одну строку `language = ""`.
- Пять переопределений в `applyEnvironment`:
  - `EXT_LOOKUP_ENABLED` → `external_lookup.enabled` (разбор `strconv.ParseBool`; **некорректный тип — фатальный `LoadError`**, как `QBIT_SSL_IGNORE`);
  - `EXT_LOOKUP_PROVIDER` → `external_lookup.provider`;
  - `EXT_LOOKUP_ENDPOINT` → `external_lookup.endpoint`;
  - `EXT_LOOKUP_TIMEOUT` → `external_lookup.timeout`;
  - `EXT_LOOKUP_LANGUAGE` → `external_lookup.language`.
  Переменная `EXT_LOOKUP_API_KEY` **не** добавляется.
- Классификация ошибок в `config.Load`:

| Ситуация | Поведение |
|---|---|
| Синтаксическая ошибка TOML, не-bool `enabled` / `EXT_LOOKUP_ENABLED`, не-строка в строковых полях `[external_lookup]` | Фатальный `LoadError` (остановка старта) |
| Секция отсутствует или `enabled = false` | `Status = disabled` (семантика `provider`/`endpoint`/`timeout` не проверяется) |
| `enabled = true`, пустой `provider` | Запуск продолжается, `Status = misconfigured`, `MisconfigReason = "missing_provider"` |
| `enabled = true`, неизвестный `provider` (не `openserp`, не `openserp:mega`, не `openserp:{google,yandex,baidu,bing,duck,ecosia}`) | Запуск продолжается, `Status = misconfigured`, `MisconfigReason = "unknown_provider"` |
| `enabled = true`, пустой `endpoint` | Запуск продолжается, `Status = misconfigured`, `MisconfigReason = "missing_endpoint"` |
| `enabled = true`, невалидный `endpoint` (схема не `http`/`https`, пустой host, есть `userinfo` или `#fragment`) | Запуск продолжается, `Status = misconfigured`, `MisconfigReason = "invalid_endpoint"` |
| `enabled = true`, пустой `timeout` | Запуск продолжается, `Status = misconfigured`, `MisconfigReason = "missing_timeout"` |
| `enabled = true`, неразбираемый или `<= 0` `timeout` | Запуск продолжается, `Status = misconfigured`, `MisconfigReason = "invalid_timeout"` |
| `enabled = true`, все проверки пройдены | `Status = ready` |

`LoadError` и `environment.Info` никогда не содержат `external_lookup.api_key`.

### 3. Чистый построитель поискового запроса (`internal/mediaparse/lookup_query.go`)

```go
func FilterPrimaryVideoPaths(paths []string, ext MediaExtensions, extras *AnimeExtrasRules) []string
func BuildExternalLookupQuery(source domain.ExternalLookupSource, titleField, folderName string, primaryVideoPaths []string) string
```

- `FilterPrimaryVideoPaths`:
  - использует `newMediaClassifier(ext)` — оставляет только файлы с видеорасширениями (исключая аудио, субтитры, шрифты, постеры, `.nfo`, `.ignore` и прочие немедийные файлы);
  - если передан `extras != nil`, исключает бонусы `extra` по тем же правилам каталогов и маркеров, что и `AnimeParser`;
  - переиспользует логику `internal/mediaparse` без дублирования стратегий и без `noise_patterns`.
- `BuildExternalLookupQuery`:
  - `title`: `cleanExtractedField(titleField)` (сохраняя пользовательский текст с очисткой лишних пробелов);
  - `folder`: `cleanExtractedField(folderName)` (если `folderName` пуст, используется `detectCommonRootFolder(primaryVideoPaths)`);
  - `files`:
    - для каждого пути берётся `baseNameWithoutExt`, прогоняется через `cleanExtractedField`, разбивается на токены; сравнение без учёта регистра с сохранением регистра первого файла и порядка следования;
    - `n == 1`: возвращаются все токены единственного видеофайла;
    - `n >= 2`: возвращаются токены, присутствующие во всех `n` файлах (дедупликация внутри одного файла, чтобы слово из одного имени не дублировалось);
    - если при `n >= 3` строгое пересечение пусто — фоллбэк на токены, присутствующие минимум в `ceil(n/2)` файлах.

### 4. Адаптер OpenSERP (`internal/infra/search/openserp.go`)

- `ParseProviderSpec(raw string) (searchPath string, valid bool, misconfigReason domain.ExternalLookupMisconfigReason)`:
  - `"openserp"` / `"openserp:mega"` → `"/mega/search"`;
  - `"openserp:<engine>"` (`google`, `yandex`, `baidu`, `bing`, `duck`, `ecosia`) → `"/" + engine + "/search"`.
- `ValidateEndpointURL(raw string) (*url.URL, domain.ExternalLookupMisconfigReason)`:
  - строго `http` или `https`, непустой `Hostname()`, `User == nil`, `Fragment == ""`, без управляющих символов;
  - `loopback` и LAN-адреса разрешены по умолчанию без отдельного флага;
  - `http.Client` использует собственный `http.Transport` со стандартной проверкой TLS (не наследует `qbittorrent.ssl_ignore`).
- `Search(ctx context.Context, req *domain.ExternalLookupProviderRequest) (*domain.ExternalLookupProviderResult, error)`:
  - при непустом `req.ContentType` добавляет в конец `text` подсказку типа контента (`фильм`/`сериал`/`аниме` для `ru` или пустого `Language`; `movie`/`series`/`anime` для `en`), только если это слово ещё отсутствует в `text`;
  - формирует `GET {endpoint}{searchPath}?text=...&limit=10` (плюс `&lang=...` если `req.Language != ""`);
  - читает тело через `io.LimitReader(resp.Body, 2<<20 + 1)` — превышение возвращает `ErrExternalLookupBadResponse`;
  - декодирует v2 (`SearchEnvelope` / `MegaSearchEnvelope`: `results[]` и `serp_features[]` включая `knowledge_panel`) либо v1 массив (`[{rank, title, description, url, ad}]`);
  - отсекает рекламу (`type == "ad"`, `ad == true`, `is_ad == true`), дедуплицирует по `strings.ToLower(strings.TrimSpace(title))`, сохраняет `Title` целиком, собирает `Context` (`domain` + `snippet`/`description`, усечение до `180` рун по границе руны), ограничивает список `8` элементами.
- Маппинг ошибок:

| Ответ OpenSERP / транспорт | Sentinel-ошибка |
|---|---|
| `403`, `429`, `error` ∈ `{captcha_detected, blocked, rate_limited}` | `ErrExternalLookupBotChallenge` |
| `504`, `error` ∈ `{search_timeout, request_timeout}`, `context.DeadlineExceeded`, `net.Error.Timeout()` | `ErrExternalLookupTimeout` |
| `error == parser_failure`, невалидный JSON, тело `> 2 MiB` | `ErrExternalLookupBadResponse` |
| Прочие HTTP не-200 (`502`, `503`, `500`, `4xx`), `circuit_open`, `all_engines_failed`, `proxy_*`, прочие сетевые ошибки | `ErrExternalLookupUnavailable` |

- `CheckHealth(ctx context.Context) domain.ExternalLookupHealthResult`:
  - `GET {endpoint}/health` (без поисковых запросов);
  - разбирает `HealthStatus` (`status`, `engines[]`);
  - при `200` + `healthy` → `Available = true`, список готовых движков (`status == "ready"`); при `200` + `degraded` → `Available = true, Degraded = true`, списки готовых и неготовных движков; при `200` без массива `engines` (совместимость) → `Available = true`;
  - при `503` / `unhealthy` / ошибке сети / таймауте → `Available = false` с безопасной причиной (`ErrExternalLookupTimeout` / `ErrExternalLookupUnavailable` / `ErrExternalLookupBadResponse`).

### 5. Прикладной сервис (`internal/usecase/externallookup`)

Потребительские интерфейсы в `interface.go`:
- `Provider`: `Search(ctx context.Context, req *domain.ExternalLookupProviderRequest) (*domain.ExternalLookupProviderResult, error)`, `CheckHealth(ctx context.Context) domain.ExternalLookupHealthResult`.
- `TorrentLookupReader`: `GetLookupInput(ctx context.Context, hash string) (domain.ExternalLookupTorrentInput, error)` (поля: `Name`, `FilePaths`).
- `PostActionLookupReader`: `GetLookupInput(ctx context.Context, key domain.HistoryKey) (domain.ExternalLookupPostActionInput, error)` (поля: `Available`, `BlockedReason`, `OriginalPaths`).

Функция `Service`:
- `ConfigState() domain.ExternalLookupConfigState` — без I/O.
- `CheckHealth(ctx context.Context) domain.ExternalLookupHealthResult` — при `disabled`/`misconfigured` возвращает соответствующий статус без сетевого вызова.
- `LookupForAnalysis(ctx context.Context, req *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error)` — проверяет наличие торрента в `torrents` (если торрент пропал или qBittorrent недоступен — возвращает ошибку без вызова `Provider`), при `disabled`/`misconfigured` возвращает `ConfigState` и sentinel без вызова `Provider`, фильтрует видео через `mediaparse.FilterPrimaryVideoPaths`, строит итоговый запрос и вызывает `Provider.Search`. Возвращает фактически использованный `Query` (включая подсказку типа контента, если она добавлена провайдером).
- `LookupForPostAction(ctx context.Context, req *domain.ExternalLookupPostActionRequest) (*domain.ExternalLookupResult, error)` — проверяет доступность/незаблокированность записи через `postActions`, строит запрос по неизменным `OriginalPaths` и вызывает `Provider.Search`.

### 6. Web UI и проброс состояния формы без JS (`internal/web`)

- **Нижний блок на 4 формах** (`movie_analysis.html`, `series_analysis.html`, `anime_analysis.html`, `post_action_edit.html`):
  - размещён сразу под кнопкой «Пересчитать» / «Пересчитать предпросмотр» за разделителем;
  - при `ready`: селект `lookup_source` (по умолчанию `title`, если `Title != ""`, иначе `files`), вторичная кнопка `<button type="submit" formaction=".../lookup" formnovalidate name="lookup_action" value="1">Найти во внешнем поиске</button>`;
  - при `disabled` / `misconfigured`: компактная информационная/предупреждающая карточка со статусом и безопасной причиной (без кнопки запуска и без сетевых запросов).
- **Маршруты:**
  - `POST /external-lookup/check` — регистрируется в `registerRoutes` рядом с `GET /` (с `CrossOriginProtection`), работает и в полном режиме, и в `OverviewOnly`; перерендерит шаблон `welcome.html` с результатом проверки (не сохраняет состояние проверки в БД/памяти между перезагрузками).
  - `POST /analysis/lookup` и `POST /history/{type}/{id}/edit/lookup` — регистрируются в `scenarioRoutes()` с `useCSRF: true`, в `OverviewOnly` отвечают `503`.
- **Универсальный перенос полей (`collectPreservedFormFields`):**
  - при переходе на экран выбора собирает все пары `(name, value)` из `r.PostForm`, исключая служебные поля `lookup_source`, `lookup_action`, `picked_title`, `lookup_confirm`, `lookup_return`;
  - на экране `external_lookup.html` выводит их как `<input type="hidden">`;
  - в `anime_analysis.html` форма уточнения дополнительно хранит `<input type="hidden" name="selected_strategy" value="{{.SelectedStrategy}}">`, и `handleAnimeAnalysisPost` восстанавливает `SelectedStrategy` из этого поля;
  - форма подтверждения на экране выбора отправляет `POST` обратно на `/analysis` или `/history/{type}/{id}/edit` с `lookup_return=1`, `title = picked_title` (при «Подставить выбранное») либо прежним `title` (при «Оставить прежнее» / «‹ Назад»);
  - при `lookup_return=1` и пустом `pattern` обработчики `handleMovieAnalysisPost` / `handleSeriesAnalysisPost` / `handleAnimeAnalysisPost` выполняют повторный авто-анализ (`ManualSubmitted = false`) с наложением переданных `title`, `season`/`year`/`version`, групп и ролей, исключая ложный `ErrAnalysisEmptyPattern`.
- **Экран `external_lookup.html`:**
  - верхняя шапка `‹ Назад` (форма возврата с прежним `title`) и заголовок «Внешний поиск» (без нижнего меню);
  - блок «Искали по: …» + селект смены источника + «Искать снова» (`POST` на тот же `/lookup` маршрут с сохранением `preservedFields`);
  - полноширинные радиокарточки (`<label>` + `<input type="radio" name="picked_title">`), `overflow-wrap: anywhere`, без `text-overflow: ellipsis` и `white-space: nowrap`;
  - нижний блок с «Подставить выбранное» (`is-primary`) и «Оставить прежнее» (`is-light`);
  - отдельные аккуратные состояния для пустой выдачи, `bot challenge`, таймаута, недоступности, некорректного ответа и недонастроенности.

### 7. Безопасность и приватность

- `endpoint` проверяется на `http`/`https`, непустой host, отсутствие `userinfo` и `#fragment`; loopback/LAN разрешены по умолчанию без отдельного флага.
- Клиент OpenSERP не наследует `qbittorrent.ssl_ignore`.
- Ограничение тела ответа `2 MiB` (`io.LimitReader`) и таймаут `context.WithTimeout` (`cfg.ExternalLookup.Timeout`).
- `CrossOriginProtection` на всех трёх новых `POST`-маршрутах.
- Секрет `api_key` не попадает в логи, ошибки, `environment.Info`, HTML, диагностические снимки и отчёты истории. Сырые тела ответов OpenSERP не прокидываются в UI и ошибки.

## Testing Strategy

- **`internal/infra/config`:** все 5 ENV `EXT_LOOKUP_*` (включая отсутствие поддержки `EXT_LOOKUP_API_KEY`), `language`, фатальные ошибки синтаксиса/типов vs мягкая деградация (все 6 кодов `MisconfigReason`), `--example-config` с `language = ""` и пустым `api_key`, проверка отсутствия утечки секретов.
- **`internal/mediaparse`:** `FilterPrimaryVideoPaths` (исключение аудио, субтитров, шрифтов, постеров, `extra`, `.nfo`, `.ignore`), `BuildExternalLookupQuery` для всех 3 источников (1 файл, 2 файла с пересечением, 3+ файла с фоллбэком на большинство, пустая папка, русские/транслит-имена).
- **`internal/infra/search`:** `httptest.Server` на v2 `SearchEnvelope`, `/mega/search`, `/{engine}/search`, `knowledge_panel`, фильтрацию рекламы, v1-массив, дедупликацию и лимит 8 вариантов, усечение `Context` до 180 рун без разрыва UTF-8, `Title` длиной 230+ символов без обрезки, передачу `&lang=`, подсказку типа контента, маппинг `403`/`429`/`504`/`502`/`503`/`parser_failure`/превышения `2 MiB`/невалидного JSON, `GET /health` (`healthy`, `degraded`, `unhealthy`, `200` без `engines`, ошибка сети), отсутствие наследования `ssl_ignore` (самоподписанный `httptest.NewTLSServer` отклоняется).
- **`internal/usecase/externallookup`:** `disabled`/`misconfigured` без вызова `Provider`, пропавший торрент в анализе и заблокированная карточка в `post-actions` без вызова `Provider`, неизменные исходные имена в `post-actions` (включая `remux`), `CheckHealth`.
- **`cmd/zamazka/external_lookup_adapter_test.go` & `welcome_info_test.go`:** классификация ошибок qBittorrent, передача `Status`/`Language`/`MisconfigReason` в `environment.Info`.
- **`internal/web/external_lookup_test.go`, `welcome_test.go`, `overview_only_test.go`:** `goquery`-проверки всех 4 нижних блоков, выбора источника по умолчанию, экрана выбора (230-символьное название без обрезки, радиокнопки, нижняя кнопка подтверждения, «Искали по: …»), сохранения всех несохранённых полей формы (`pattern`, `season`/`year`/`version`, аниме-группы, роли спорных видео, `selected_strategy`, `revision`), `lookup_return=1` при пустом `pattern`, «Обзора» (все 5 состояний + `POST /external-lookup/check`), `OverviewOnly` (`POST /external-lookup/check` → `200`, `/analysis/lookup` и `/history/.../edit/lookup` → `503`), `CrossOriginProtection` (межсайтовый `POST` отклоняется `403`).
- **`cmd/zamazka/external_lookup_browser_test.go`:** лёгкий smoke-тест под `ZAMAZKA_BROWSER_TEST=1` против собранного бинарника и `httptest.Server` (fake OpenSERP): «Обзор → Проверить», переход из анализа на экран выбора с длинным аниме-названием, радиовыбор и возврат в форму с сохранением правок и без внешних запросов/изменений в qBittorrent.
