# Технический проект: download-list

## Overview

**Назначение:** Пользователь открывает раздел «Загрузки» в Web UI и получает раздельные списки необработанных загрузок сериалов, фильмов и аниме из настроенных категорий qBittorrent, выбирает загрузку для передачи в анализ, отслеживает активные и сбойные фоновые переупаковки аниме (с переходом к прямому повтору или повторному анализу) и может с явным подтверждением удалить ненужную необработанную загрузку вместе с её файлами.

**Влияние на систему:** Расширяет существующий read-only HTTP-сервер (`internal/web`) до многоэкранного серверного интерфейса по [screen-map.md](../../design/screen-map.md) и [ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md), переводит `internal/usecase/downloads` на чистые потребительские интерфейсы без импорта `internal/infra/qbittorrent/types`, добавляет чтение поля `tags` в клиент qBittorrent и колонку `processing_error` в таблицу `anime` SQLite.

### Goals

- Раздельное получение и отображение списков сериалов, фильмов и аниме строго из настроенных категорий для анализа, с чётким различением пустого списка и ошибки подключения.
- Фильтрация уже переупакованных аниме-загрузок (по настроенному служебному тегу `remux_tag` и/или завершённому статусу в истории) и отображение активных/сбойных фоновых переупаковок с защитой от повторного запуска.
- Подтверждённое двухшаговое удаление необработанных загрузок через qBittorrent с запретом удаления во время активной переупаковки и безопасной очисткой незавершённых записей попытки в истории.
- Стабильный контракт передачи выбранной загрузки в анализ и сбойной переупаковки в прямой повтор (`retry`) для последующих спецификаций.

### Non-Goals

- Чтение списка файлов загрузки и сам анализ (`movie-analysis`, `series-analysis`, `anime-analysis`).
- Исполнение переупаковки, `flat-rename` и повторного запуска (`anime-processing`, `apply-processing`).
- Автоматическое переподключение или повторный `Login` к qBittorrent (относится к `first-run` / отдельному решению).
- Поиск, сортировка, пагинация, автообновление списка, счётчики во вкладках, отображение завершённой истории (`processing-history`), потеряшек (`orphan-handling`) и маркеров перезагрузки (`redownload`).

## Boundary Commitments

### This Spec Owns

- Бизнес-логика получения и фильтрации списков загрузок по типу контента (`serial`, `kino`, `anime`), классификация состояния аниме-загрузки (`ready`, `processing`, `failed`), валидация и выполнение подтверждённого удаления необработанной загрузки (`internal/usecase/downloads`).
- Контракт передачи выбранной загрузки в анализ (`domain.DownloadSelection`) и точки HTTP-перехода к анализу и прямому повтору сбойной переупаковки.
- Веб-маршруты и серверные шаблоны экрана «Загрузки», экрана «Подтверждение удаления», общей раскладки корневых и вложенных экранов (нижнее меню корневых экранов и кнопка «К загрузкам» на «Обзоре`).
- Добавление колонки `processing_error` прямо в базовую схему `001_init.up.sql` (релиза ещё не было, отдельная миграция не требуется) и узкие методы чтения статусов аниме и удаления незавершённой записи попытки в `internal/infra/db`.
- Добавление поля `Tags` в `qbtypes.Download` и исправление дефектов `GetDownloads`/`Delete` в `internal/infra/qbittorrent/v3`.

### Out of Boundary

- Загрузка, валидация и редактирование конфигурации (`configuration`).
- Политика стартового подключения и повторного входа в qBittorrent (`first-run`).
- Содержимое диагностики и настроек на экране «Обзор» (`welcome`; данная спецификация добавляет только навигацию к «Загрузкам»).
- Логика анализа файлов, построения плана, применения и фоновой переупаковки (`movie-analysis`, `series-analysis`, `anime-analysis`, `anime-processing`, `apply-processing`).
- Просмотр завершённой истории, удаление завершённых результатов и действие «Забыть» (`processing-history`), а также `post-actions`, `orphan-handling`, `redownload`.

### Allowed Dependencies

Направление импортов строго следует [structure.md](../../steering/structure.md):
- `internal/domain` — только стандартная библиотека; содержит доменные типы `DownloadCategory`, `DownloadSelection`, `AnimeProcessingState` и обновлённый `Anime`.
- `internal/usecase/downloads` — зависит только от `internal/domain` и стандартной библиотеки; объявляет потребительские интерфейсы `TorrentClient` и `HistoryStore`, не импортирует `internal/infra/*`.
- `internal/infra/qbittorrent` и `internal/infra/db` — зависят от `internal/domain` (и внутри `infra` от `config`/`types`), не импортируют `internal/usecase/*`.
- `internal/web` — зависит от `internal/domain`, `internal/usecase/environment`, `internal/usecase/downloads` и стандартной библиотеки; не импортирует `internal/infra/*`.
- `cmd/zamazka` — точка сборки: связывает `db.Repository`, адаптер над `qbtypes.Client`, `downloads.Service`, `environment.Info` и `web.NewHandler`.

### Revalidation Triggers

- Изменение набора или имён категорий для анализа или поля `anime_processing.remux_tag` в `configuration`.
- Изменение формата `domain.DownloadSelection` или URL-контракта передачи в анализ/повтор при проектировании `movie-analysis`, `series-analysis`, `anime-analysis`, `anime-processing`.
- Изменение значений `processing_status` или схемы таблицы `anime` в `anime-processing` / `apply-processing`.
- Появление корневых экранов «История» (`processing-history`) и «Потеряшки» (`orphan-handling`) — расширение нижнего меню корневых экранов.

## Architecture

### Existing Architecture Analysis

- В `cmd/zamazka` уже инициализируются конфигурация, SQLite-хранилище (`db.New`), единственный стартовый вход в qBittorrent (`connectQBittorrent`) и HTTP-сервер (`runWelcomeWebServer`).
- `internal/usecase/downloads` не имеет потребителей в кодовой базе; его старая реализация напрямую зависит от `qbtypes.Client`, не проверяет пустые категории и не поддерживает аниме.
- `internal/web` обслуживает только `welcome` под настроенным `basePath` и отдаёт встроенный `bulma.min.css`.

### Architecture Pattern & Boundary Map

Используется слоистая архитектура с инверсией зависимостей на потребительских интерфейсах в `usecase`. Тонкий адаптер в `cmd/zamazka` транслирует вызовы и ошибки `qbtypes.Client` в контракт `downloads.TorrentClient`, а `db.Repository` удовлетворяет `downloads.HistoryStore` напрямую через `internal/domain`.

```mermaid
flowchart LR
    Browser[Браузер] --> Web[Веб слой internal/web]
    Web --> WelcomeInfo[Снимок обзора environment]
    Web --> DownloadsSvc[Сервис списков downloads]
    Web -.-> DownstreamHandoff[Точки входа анализа и повтора]
    DownloadsSvc --> TorrentPort[Интерфейс TorrentClient]
    DownloadsSvc --> HistoryPort[Интерфейс HistoryStore]
    Wiring[Точка сборки cmd/zamazka] --> Web
    Wiring --> DownloadsSvc
    Wiring --> QBitAdapter[Адаптер qBittorrent]
    Wiring --> DBRepo[Репозиторий SQLite]
    QBitAdapter -.-> TorrentPort
    QBitAdapter --> QBitV3[Клиент qbittorrent v3]
    DBRepo -.-> HistoryPort
    DBRepo --> SQLite[База zamazka.db]
    QBitV3 --> QBitServer[Сервер qBittorrent]
```

**Ключевые архитектурные решения** (обоснование альтернатив — в [research.md](research.md)):
- Обобщённый метод `List(ctx, contentType)` вместо трёх дублирующих методов.
- Тонкий адаптер `qbittorrent` в `cmd/zamazka` полностью устраняет импорт `internal/infra/qbittorrent/types` из `internal/usecase/downloads`.
- Колонка `processing_error` добавляется напрямую в `001_init.up.sql` (до первого релиза отдельная миграция не требуется).
- Точки перехода к анализу и прямому повтору оформляются как опциональные downstream-обработчики в `web.Dependencies` с безопасной вложенной страницей `501 Not Implemented` до реализации соответствующих спецификаций.

### Technology Stack

| Слой | Выбор / Версия | Роль | Примечания |
|---|---|---|---|
| Web UI | `net/http`, `html/template`, `go:embed`, Bulma 1.0.4 | Серверный рендер списков, подтверждения удаления и навигации | Без JS и CDN, по [ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md) |
| Прикладной слой | Go 1.25.7 (`internal/usecase/downloads`) | Отбор по категориям, фильтрация аниме, защита и координация удаления | Только `internal/domain` и stdlib |
| Хранилище | `database/sql`, `modernc.org/sqlite` 1.46.1 | Чтение статуса/ошибки аниме по хешам, удаление незавершённых записей | Обновление базовой схемы `001_init.up.sql` |
| Клиент qBittorrent | `internal/infra/qbittorrent/v3` | Получение торрентов с `tags`, удаление с файлами | Исправление дефектов `GetDownloads` и `Delete` |

## File Structure Plan

### Новые файлы

```
internal/
├── domain/
│   └── download.go                        # DownloadSelection, AnimeHistoryState
├── usecase/
│   └── downloads/
│       ├── errors.go                      # Sentinel-ошибки сценариев (ErrQBittorrentUnavailable и др.)
│       └── service_test.go                # Unit-тесты списков, фильтрации аниме и удаления
├── infra/
│   └── db/
│       └── repository_downloads_test.go   # Интеграционные тесты ListAnimeStatesByHashes и DeletePendingByHash
└── web/
    ├── handler.go                         # Единый конструктор NewHandler, Dependencies, маршрутизация и общий layout
    ├── downloads.go                       # Обработчики GET /downloads, GET/POST /downloads/delete, точки перехода
    ├── downloads_test.go                  # Тесты рендера, ошибок, фильтрации, подтверждения, PRG, префикса
    └── templates/
        ├── downloads.html                 # Корневой экран «Загрузки» (список, пусто, ошибка, фильтр типа, нижнее меню)
        ├── download_delete.html           # Вложенный экран «Подтверждение удаления»
        └── handoff_unavailable.html       # Вложенный переходный экран для ещё не подключённых анализа / повтора
cmd/zamazka/
├── downloads_adapter.go                   # Тонкий адаптер qbtypes.Client -> downloads.TorrentClient (теги и ошибки)
└── downloads_adapter_test.go              # Unit-тесты адаптера (разбор тегов, маппинг ошибок)
```

### Изменяемые файлы

- `internal/domain/entity.go` — добавить поле `ProcessingError string` в `domain.Anime`.
- `internal/usecase/downloads/service.go` — перепроектировать `Service` с потребительскими интерфейсами `TorrentClient`, `HistoryStore` и типами `Torrent`, `Item`, добавить `List`, `GetDeleteCandidate`, `Delete`, проверку непустых категорий, фильтрацию аниме и защиту удаления.
- `internal/infra/qbittorrent/types/downloads.go` — добавить поле `Tags string` (`json:"tags"`) в `Download`.
- `internal/infra/qbittorrent/v3/downloads.go` и `internal/infra/qbittorrent/v3/client_test.go` — исправить баг логирования при `err == nil`, безопасную обрезку тела ответа, обработку `MaxRetries <= 0`, отправку form body в `Delete`; покрыть тестами `GetDownloads` (включая `tags`) и `Delete`.
- `internal/infra/db/migrations/001_init.up.sql` и `internal/infra/db/repository.go` — добавить колонку `processing_error TEXT NOT NULL DEFAULT ''` в таблицу `anime`, обновить чтение/запись `anime` с её учётом, добавить `ListAnimeStatesByHashes` и `DeletePendingByHash`.
- `internal/web/welcome.go`, `internal/web/templates/welcome.html` и `internal/web/welcome_test.go` — заменить `NewWelcomeHandler` / `NewWelcomeHandlerWithLogger` единым конструктором `web.NewHandler(basePath, deps)`, добавить кнопку «К загрузкам» и нижнее меню корневых экранов при подключённом `Downloads`.
- `cmd/zamazka/main.go`, `cmd/zamazka/web.go` — собрать `db.NewRepository`, `downloads.Service` (с адаптером qBittorrent) и передать их в `web.NewHandler`.
- `cmd/zamazka/welcome_browser_test.go` — расширить smoke-проверку переходом с «Обзора» на «Загрузки» под настроенным подпутём (или вынести в `downloads_browser_test.go`).

## System Flows

### Подтверждённое удаление необработанной загрузки

```mermaid
sequenceDiagram
    participant User as Пользователь
    participant Web as Веб слой
    participant Svc as Сервис downloads
    participant QBit as Клиент qBittorrent
    participant DB as Репозиторий SQLite

    User->>Web: GET /downloads/delete?type=anime&hash=H
    Web->>Svc: GetDeleteCandidate(ctx, anime, H)
    Svc->>QBit: ListByCategory(ctx, animePending)
    Svc->>DB: GetAnimeStateByHash(ctx, H)
    alt Статус processing
        Svc-->>Web: ErrAnimeProcessingActive
        Web-->>User: Вложенный экран с запретом удаления
    else Доступна к удалению
        Svc-->>Web: Candidate
        Web-->>User: Экран подтверждения удаления
    end

    User->>Web: POST /downloads/delete (type=anime, hash=H)
    Web->>Svc: Delete(ctx, anime, H)
    Svc->>QBit: ListByCategory(ctx, animePending)
    Svc->>DB: GetAnimeStateByHash(ctx, H)
    Note over Svc: Повторная проверка наличия в категории и отсутствия processing
    Svc->>QBit: Delete(ctx, H, true)
    alt Ошибка qBittorrent
        QBit-->>Svc: error
        Svc-->>Web: ErrQBittorrentUnavailable / ErrDeleteFailed
        Web-->>User: Ошибка удаления без очистки истории
    else Успех qBittorrent
        Svc->>DB: DeletePendingByHash(ctx, anime, H)
        Svc-->>Web: nil
        Web-->>User: 303 See Other -> /downloads?type=anime
    end
```

**Ключевые решения потока:**
- На шаге `GET` никакие внешние системы и БД не изменяются (`6.1`).
- На шаге `POST` состояние проверяется повторно (защита от гонки со стартом фоновой переупаковки и от подмены `hash` чужой категории).
- `DeletePendingByHash` вызывается строго после успешного ответа qBittorrent (`6.3`, `6.4`) и удаляет только записи с `applied = 0`.

## Requirements Traceability

| Requirement | Summary | Components | Interfaces | Flows |
|---|---|---|---|---|
| 1.1 | Ошибка подключения вместо списка (сериалы, фильмы, аниме) | `downloads.Service`, `QBitDownloadsAdapter`, `web.DownloadsHandler` | `Service.List`, `ErrQBittorrentUnavailable`, `ErrQBittorrentAuth` | Запрос `GET /downloads` |
| 2.1 | Пустой список при отсутствии загрузок (сериалы, фильмы) | `downloads.Service`, `web.DownloadsHandler` | `Service.List` -> пустой слайс без ошибки | Запрос `GET /downloads` |
| 3.1 | Раздельный список сериалов из категории сериалов | `downloads.Service`, `web.DownloadsHandler` | `Service.List(ctx, CategorySerial)` | `GET /downloads?type=serial` |
| 3.2 | Раздельный список фильмов из категории фильмов | `downloads.Service`, `web.DownloadsHandler` | `Service.List(ctx, CategoryKino)` | `GET /downloads?type=kino` |
| 3.3 | Раздельный список аниме из категории аниме | `downloads.Service`, `web.DownloadsHandler` | `Service.List(ctx, CategoryAnime)` | `GET /downloads?type=anime` |
| 4.1 | Возможность выбрать загрузку любого типа из списка | `web.DownloadsHandler`, `templates/downloads.html` | Ссылки выбора с `type` и `hash` | `GET /downloads` |
| 4.2 | Передача выбранной загрузки в анализ | `domain.DownloadSelection`, `web.Handler` | `GET /analysis?type=...&hash=...`, `AnalysisHandler` | Переход из списка в анализ |
| 5.1 | Исключение переупакованного аниме (`remux_tag` или `completed`/`applied`) | `downloads.Service`, `db.Repository`, `qbittorrent/v3` | `Torrent.Tags`, `HistoryStore.ListAnimeStatesByHashes` | Фильтрация в `Service.List(anime)` |
| 5.2 | Отображение активной переупаковки (`processing`) и блокировка запуска | `downloads.Service`, `web.DownloadsHandler` | `Item.AnimeStatus == StatusProcessing`, `Item.CanAnalyze == false` | `GET /downloads?type=anime` |
| 5.3 | Отображение сбойной переупаковки (`failed`), причины и действий retry / анализ | `db.Repository` (`processing_error` в `001_init.up.sql`), `downloads.Service`, `web.DownloadsHandler` | `Item.ProcessingError`, `Item.CanRetry`, `AnimeRetryHandler` | `GET /downloads?type=anime`, `/anime/retry` |
| 5.4 | Обычная необработанная аниме-загрузка доступна для выбора в анализ | `downloads.Service`, `web.DownloadsHandler` | `Item.CanAnalyze == true` | `GET /downloads?type=anime` |
| 6.1 | Явное подтверждение до любых изменений при удалении | `downloads.Service`, `web.DownloadsHandler`, `templates/download_delete.html` | `Service.GetDeleteCandidate`, `GET /downloads/delete` | Двухшаговое удаление |
| 6.2 | Запрет удаления аниме во время активной переупаковки | `downloads.Service`, `web.DownloadsHandler` | `ErrAnimeProcessingActive`, `Item.CanDelete == false` | Двухшаговое удаление |
| 6.3 | Подтверждённое удаление с файлами, очистка незавершённой попытки, уход из списка | `downloads.Service`, `qbittorrent/v3`, `db.Repository`, `web.DownloadsHandler` | `Service.Delete`, `TorrentClient.Delete(hash, true)`, `HistoryStore.DeletePendingByHash` | `POST /downloads/delete` + PRG |
| 6.4 | Ошибка qBittorrent при удалении: не очищать историю, показать причину | `downloads.Service`, `web.DownloadsHandler` | `ErrQBittorrentUnavailable`, `ErrDeleteFailed` | Ветвь ошибки в `POST /downloads/delete` |

## Components and Interfaces

| Компонент | Слой | Назначение | Покрытие | Ключевые зависимости (P0/P1) | Контракты |
|---|---|---|---|---|---|
| `downloads.Service` | Usecase | Списки по категориям, фильтрация аниме, валидация и координация удаления | `1.1–6.4` | `TorrentClient` (P0), `HistoryStore` (P0) | Service |
| `QBitDownloadsAdapter` | Composition (`cmd/zamazka`) | Адаптация `qbtypes.Client` к `downloads.TorrentClient` (разбор тегов, маппинг ошибок) | `1.1, 3.1–3.3, 5.1, 6.3, 6.4` | `qbtypes.Client` (P0) | Service |
| `qbittorrent/v3` (обновление) | Infra | Декодирование `tags` в `GetDownloads`, корректный form body в `Delete` | `3.1–3.3, 5.1, 6.3, 6.4` | HTTP API qBittorrent (P0) | API |
| `db.Repository` (расширение) | Infra | Пакетное чтение статусов/ошибок аниме по хешам и удаление незавершённых записей | `5.1–5.3, 6.2, 6.3` | SQLite `zamazka.db` (P0) | State |
| `web.Handler` и `DownloadsHandler` | Web | Маршрутизация, рендер «Загрузок», «Подтверждения удаления», навигация и точки передачи | `1.1–6.4` | `downloads.Service` (P0), `environment.Info` (P1) | API |

### Прикладной слой (`internal/usecase/downloads`)

#### `downloads.Service`

| Поле | Деталь |
|---|---|
| Intent | Предоставляет раздельные списки необработанных загрузок, статусы фоновой переупаковки аниме и безопасное удаление |
| Requirements | `1.1`, `2.1`, `3.1`, `3.2`, `3.3`, `4.1`, `4.2`, `5.1`, `5.2`, `5.3`, `5.4`, `6.1`, `6.2`, `6.3`, `6.4` |

**Responsibilities & Constraints**
- Изолирует выборку строго по настроенной категории каждого типа контента (`SeriesPending`, `MoviePending`, `AnimePending`); пустая категория отклоняется ошибкой `ErrCategoryNotConfigured` до вызова qBittorrent.
- Для `CategoryAnime` запрашивает состояния в `HistoryStore` по списку хешей и применяет правила `5.1–5.4`:
  - Исключает загрузку, если среди её тегов присутствует настроенный `RemuxTag` (сравнение после `strings.TrimSpace` без учёта регистра) **или** в истории для хеша зафиксирован статус `completed` либо `applied == true`.
  - Для статуса `processing` выставляет `CanAnalyze = false`, `CanRetry = false`, `CanDelete = false`.
  - Для статуса `failed` выставляет `CanAnalyze = true`, `CanRetry = true`, `CanDelete = true` и передаёт `ProcessingError`.
  - Для остальных (`idle` или нет записи в истории) выставляет `CanAnalyze = true`, `CanRetry = false`, `CanDelete = true`.
- Для `CategorySerial` и `CategoryKino` не обращается к `HistoryStore` при чтении списка (`CanAnalyze = true`, `CanDelete = true`).
- При удалении проверяет принадлежность хеша актуальному списку выбранного типа под `MutationGuard`, повторно проверяет отсутствие активного `processing` и подготовленной финализации для аниме. Для подготовленной финализации (`HasPreparedFinalization == true`) анализ и удаление запрещены до публикации или сброса: при непустой причине сбоя показывается `StatusFailed` с кнопкой `Повторить` (`CanRetry = true`); при пустой ошибке и статусе `processing`/пустом — `StatusProcessing` без кнопки `Повторить` (`CanRetry = false`); при ином неожиданном статусе без текста ошибки — `StatusFailed` с пояснением и кнопкой `Повторить`. Для сбойного аниме с записями в `external_files` (исключая пути, занятые другими загрузками по `ListAnimeTargetPathOwners`) до удаления торрента выполняются `ScopeCleaner.InspectPathsAllowMismatch` и `ScopeCleaner.CleanupAllowMismatch`: при отказе доступа, символической ссылке или выходе за пределы корня удаление останавливается без удаления торрента и записей БД (`ErrExternalCleanupBlocked` / `ErrExternalCleanupFailed`), чтобы загрузка осталась в списке для повторной попытки; несовпадение `FileIdentity` и уже отсутствующий каталог `scope.Root` не блокируют удаление незавершённой загрузки. После успешной очистки внешних артефактов вызывается `TorrentClient.Delete(ctx, hash, true)`, и только при успехе вызывается `HistoryStore.DeletePendingByHash(ctx, contentType, hash)`.

**Dependencies**
- Inbound: `internal/web` — вызов операций списка и удаления (P0).
- Outbound: `TorrentClient` — чтение загрузок категории и удаление с файлами (P0).
- Outbound: `HistoryStore` — чтение состояний аниме и очистка незавершённой записи попытки (P0).

**Contracts**: Service [x]

##### Service Interface

```go
type Categories struct {
    SeriesPending string
    MoviePending  string
    AnimePending  string
}

type Options struct {
    Categories Categories
    RemuxTag   string // по умолчанию "zamazano" из конфигурации
}

type Torrent struct {
    Hash     string
    Name     string
    Category string
    SavePath string
    Size     int64
    NumFiles int
    State    string
    Progress float64
    Tags     []string
}

type Item struct {
    Hash            string
    Name            string
    ContentType     domain.DownloadCategory
    Size            int64
    NumFiles        int
    State           string
    Progress        float64
    AnimeStatus     domain.AnimeProcessingStatus // пусто для serial/kino; ""/"processing"/"failed" для anime
    ProcessingError string
    CanAnalyze      bool
    CanRetry        bool
    CanDelete       bool
}

type TorrentClient interface {
    ListByCategory(ctx context.Context, category string) ([]Torrent, error)
    Delete(ctx context.Context, hash string, deleteFiles bool) error
}

type HistoryStore interface {
    ListAnimeStatesByHashes(ctx context.Context, hashes []string) (map[string]domain.AnimeHistoryState, error)
    DeletePendingByHash(ctx context.Context, contentType domain.DownloadCategory, hash string) error
}

type Service interface {
    List(ctx context.Context, contentType domain.DownloadCategory) ([]Item, error)
    GetDeleteCandidate(ctx context.Context, contentType domain.DownloadCategory, hash string) (Item, error)
    Delete(ctx context.Context, contentType domain.DownloadCategory, hash string) error
}
```

- **Preconditions:** `contentType` должен быть одним из `CategorySerial`, `CategoryKino`, `CategoryAnime` (иначе `ErrInvalidContentType`); `hash` для `GetDeleteCandidate`/`Delete` непуст (иначе `ErrDownloadNotFound`).
- **Postconditions:** `List` при отсутствии загрузок возвращает пустой срез и `nil` (не ошибку). `Delete` гарантирует, что `HistoryStore.DeletePendingByHash` не вызывается, если `TorrentClient.Delete` вернул ошибку.
- **Invariants:** Если `TorrentClient == nil`, все операции возвращают `ErrQBittorrentUnavailable`. Активно переупаковываемая аниме-загрузка (`StatusProcessing`) никогда не удаляется (`ErrAnimeProcessingActive`).

**Implementation Notes**
- Integration: `NewService(client TorrentClient, history HistoryStore, opts Options) *Service` — конкретный тип `*Service` реализует эти методы; в `internal/web` объявляется минимальный потребительский интерфейс на 3 метода (`List`, `GetDeleteCandidate`, `Delete`).
- Validation: Сравнение тега `RemuxTag` выполняется после `strings.TrimSpace` и `strings.EqualFold`, чтобы пробелы вокруг запятых в ответе qBittorrent (`"foo, zamazano"`) не ломали фильтрацию.
- Risks: Если `HistoryStore` вернул ошибку чтения при `List(CategoryAnime)`, возвращается обёрнутая ошибка хранилища — список аниме не показывается с ложной доступностью переупаковываемых раздач.

### Инфраструктурный слой (`internal/infra/qbittorrent`, `internal/infra/db`)

#### `qbittorrent/v3` и `QBitDownloadsAdapter`

| Поле | Деталь |
|---|---|
| Intent | Передаёт теги загрузок из qBittorrent API, корректно отправляет удаление и переводит ошибки адаптера в sentinel-ошибки `downloads` |
| Requirements | `1.1`, `3.1`, `3.2`, `3.3`, `5.1`, `6.3`, `6.4` |

**Responsibilities & Constraints**
- `qbtypes.Download` дополняется полем `Tags string` (`json:"tags"`).
- `v3/downloads.go`:
  - исправляет ошибочный `Warn` при `err == nil`;
  - безопасно обрезает `body_preview` в debug-логе (`min(len(body), 200)`);
  - выполняет минимум 1 попытку при `MaxRetries <= 0`;
  - в `Delete` отправляет `hashes` и `deleteFiles` в `application/x-www-form-urlencoded` теле `POST /api/v2/torrents/delete` (аналогично `Login`).
- `cmd/zamazka/downloads_adapter.go`:
  - разбирает строку `Download.Tags` по запятой с `strings.TrimSpace` и отбрасыванием пустых токенов;
  - оборачивает `*qbtypes.AuthError` в `downloads.ErrQBittorrentAuth`, а `*qbtypes.ConnectionError` / `context.DeadlineExceeded` — в `downloads.ErrQBittorrentUnavailable` через `%w`; прочие ошибки API удаления — в `downloads.ErrDeleteFailed`.

#### `db.Repository` (расширение для `download-list`)

| Поле | Деталь |
|---|---|
| Intent | Читает статус и причину сбоя аниме по набору хешей и удаляет только незавершённые записи попытки |
| Requirements | `5.1`, `5.2`, `5.3`, `6.2`, `6.3` |

**Contracts**: State [x]

- `ListAnimeStatesByHashes(ctx context.Context, hashes []string) (map[string]domain.AnimeHistoryState, error)`:
  - При пустом `hashes` возвращает пустую карту без SQL-запроса.
  - Читает `torrent_hash, processing_status, processing_error, applied` из `anime WHERE torrent_hash IN (?, ...)`.
- `DeletePendingByHash(ctx context.Context, contentType domain.DownloadCategory, hash string) error`:
  - Выбирает таблицу строго по `switch contentType` (`serial`, `kino`, `anime`), выполняя `DELETE FROM <table> WHERE torrent_hash = ? AND applied = 0`.
  - Отсутствие подходящей строки (`0 rows affected`) не является ошибкой. Записи с `applied = 1` никогда не удаляются.
- Существующие `GetAnimeByHash`, `FindAnimeByPath`, `SaveAnime` обновляются для чтения/сохранения `processing_error`.

### Веб-слой (`internal/web`)

#### `web.Handler` и `DownloadsHandler`

| Поле | Деталь |
|---|---|
| Intent | Серверный HTML-интерфейс корневого экрана «Загрузки», вложенного «Подтверждения удаления», навигации и точек перехода в анализ/повтор |
| Requirements | `1.1–6.4` |

**Dependencies**
- Inbound: HTTP-клиент / браузер (P0).
- Outbound: `environment.Info` (снимок обзора, P1), `DownloadsService` (потребительский интерфейс, P0), опциональные `AnalysisHandler` и `AnimeRetryHandler` (P2).

**Contracts**: API [x]

##### API Contract

Все пути строятся относительно нормализованного `basePath` (`<base>`).

| Метод | Путь | Параметры | Ответ | Ошибки |
|---|---|---|---|---|
| `GET`, `HEAD` | `<base>/` | — | HTML «Обзор» (с кнопкой «К загрузкам» и нижним меню при успешном стартовом входе; при неудачном стартовом входе — режим «Только Обзор» без переходов и с `503` на остальных маршрутах до перезапуска) | `500` при ошибке рендера |
| `GET`, `HEAD` | `<base>/downloads` | `?type=serial\|kino\|anime` (по умолчанию `serial`) | HTML «Загрузки»: список, пустой список либо блок ошибки подключения | `400` при неизвестном `type`; `500` при ошибке рендера |
| `GET`, `HEAD` | `<base>/downloads/delete` | `?type=…&hash=…` | HTML «Подтверждение удаления» (или сообщение о запрете при `processing`) | `400` невалидные параметры, `404` загрузка не найдена, `503` ошибка подключения (рендер понятной страницы) |
| `POST` | `<base>/downloads/delete` | form: `type`, `hash` | `303 See Other` → `<base>/downloads?type=<type>` | `400` невалидные параметры, `404` не найдена, `409` активная переупаковка, `502`/`503` ошибка qBittorrent (HTML с причиной без очистки истории) |
| `GET`, `HEAD` | `<base>/analysis` | `?type=…&hash=…` | Передаёт `domain.DownloadSelection` в `AnalysisHandler`; если не подключён — вложенная страница `501` с «‹ Назад» | `400` при невалидных `type` или пустом `hash` |
| `POST`, `GET` | `<base>/anime/retry` | `hash` | Передаёт `hash` в `AnimeRetryHandler`; если не подключён — вложенная страница `501` с «‹ Назад» | `400` при пустом `hash` |
| `GET`, `HEAD` | `<base>/static/bulma.min.css` | — | Встроенный Bulma CSS | — |

**Требования к разметке и UX (по [screen-map.md](../../design/screen-map.md)):**
- Одна центрированная колонка (`container is-max-tablet`) на всех экранах; перенос длинных имён без горизонтального скролла.
- **Корневые экраны («Обзор», «Загрузки»):** нижнее меню корневых экранов без счётчиков (на данном этапе — «Обзор» и «Загрузки», чтобы не было мёртвых ссылок); без плашки состояния qBittorrent в шапке.
- **Экран «Загрузки»:** список сверху, полоса переключения типа контента (`Сериалы` · `Фильмы` · `Аниме` — обычные ссылки `?type=…` без счётчиков) внизу прямо над нижним меню.
  - Карточка загрузки показывает имя, размер (человекочитаемый формат), число файлов, прогресс/состояние; для доступной загрузки — действия «Анализировать» (ссылка на `<base>/analysis?type=…&hash=…`) и «Удалить…» (ссылка на `<base>/downloads/delete?type=…&hash=…`).
  - Для аниме в `processing` — метка «Переупаковывается…», кнопки анализа и удаления отсутствуют (действие заблокировано).
  - Для аниме в `failed` — метка «Ошибка переупаковки», безопасный текст причины сбоя (`ProcessingError`), действия «Повторить (retry)», «Анализировать» и «Удалить…».
  - При пустом списке — явное информационное сообщение «В категории нет загрузок» (без оформления как ошибки).
  - При ошибке подключения — баннер ошибки с безопасной русскоязычной причиной (без паролей, куки и внутренних URL) и ссылкой «Повторить» на текущий `<base>/downloads?type=…`.
- **Вложенные экраны («Подтверждение удаления», переходные экраны):** без нижнего меню, верхняя шапка с кнопкой «‹ Назад» (ведёт на `<base>/downloads?type=…`) и коротким заголовком без дублирования имени загрузки. На подтверждении — одно действие, понятное описание последствий (удаление загрузки и файлов на диске), форма `POST` с кнопкой «Удалить загрузку и файлы» и ссылкой «Отмена».
- **Единый конструктор `web.NewHandler`:** вместо сохранения устаревших обёрток `NewWelcomeHandler` / `NewWelcomeHandlerWithLogger` весь пакет `internal/web` и тесты переводятся сразу на `web.NewHandler(basePath string, deps Dependencies)` (при `deps.Downloads == nil` обзор рендерится без навигации в «Загрузки»).

## Data Models

### Domain Model

```go
// internal/domain/download.go

// DownloadSelection фиксирует выбор загрузки для передачи из списка в анализ.
type DownloadSelection struct {
    ContentType DownloadCategory
    Hash        string
}

// AnimeHistoryState содержит минимальный снимок состояния фоновой переупаковки аниме из истории.
type AnimeHistoryState struct {
    TorrentHash      string
    ProcessingStatus AnimeProcessingStatus
    ProcessingError  string
    Applied          bool
}
```

### Physical Data Model (обновление базовой схемы SQLite)

В `internal/infra/db/migrations/001_init.up.sql` в таблицу `anime` напрямую добавляется колонка (до первого релиза отдельная миграция не требуется):

```sql
processing_error TEXT NOT NULL DEFAULT '',
```

- Индексы не изменяются: чтение статусов аниме по хешам использует существующий уникальный индекс `idx_anime_hash` / `UNIQUE(torrent_hash)`.

## Error Handling

### Error Strategy

Соответствует [structure.md](../../steering/structure.md#ошибки-между-слоями):
- Внутренние ошибки прикладного слоя — на английском в нижнем регистре, без точки, с сохранением первопричины через `%w`.
- В `internal/usecase/downloads/errors.go` объявляются sentinel-ошибки:
  - `ErrQBittorrentUnavailable` — клиент не создан в точке вызова, сетевая/TLS/таймаут ошибка (в боевом приложении при неудачном стартовом входе действует режим «Только Обзор» в `internal/web/handler.go` и `cmd/zamazka/main.go`, поэтому HTTP-запросы не доходят до `downloads.Service`).
  - `ErrQBittorrentAuth` — отказ авторизации / истёкшая сессия (`HTTP 403`).
  - `ErrCategoryNotConfigured` — категория для выбранного типа контента не задана в конфигурации.
  - `ErrInvalidContentType` — неизвестный тип контента.
  - `ErrDownloadNotFound` — загрузка с указанным хешем отсутствует в списке необработанных данного типа.
  - `ErrAnimeProcessingActive` — попытка удалить (или повторно запустить) аниме во время активной фоновой переупаковки.
  - `ErrDeleteFailed` — ошибка API qBittorrent при удалении загрузки.
- Веб-слой сопоставляет ошибки через `errors.Is` и переводит их в безопасные русскоязычные сообщения, никогда не раскрывая учётные данные, куки, полные URL qBittorrent или тексты низкоуровневых SQL/сетевых ошибок; технические детали пишутся в `slog.Logger`.

### Error Categories and Responses

- **Пользовательские ошибки (`400`, `404`):** неизвестный `type`, пустой `hash`, загрузка исчезла из qBittorrent → понятная страница с возвратом в список.
- **Конфликт состояния (`409`):** попытка удалить аниме в состоянии `processing` → страница с объяснением, что нужно дождаться завершения или остановки переупаковки, без изменений в qBittorrent и БД.
- **Ошибки внешнего сервиса (`502`, `503` на действиях; `200` с баннером ошибки на `GET /downloads`):** при неудачном стартовом входе в qBittorrent до перезапуска действует режим «Только Обзор» ([проект истории](../processing-history/design.md)) — переходы скрыты, а прямые запросы к `/downloads`, `/downloads/delete` и остальным сценариям отклоняются с `503` до вызова сервисов. Экран ошибки подключения на `GET /downloads` (и `503` при удалении без очистки истории) применяется при потере связи или ошибке авторизации **после успешного стартового входа** (`1.1`, `6.4`). На `GET /downloads` возвращается `200 OK` с явным блоком ошибки подключения.
- **Внутренние ошибки (`500`):** ошибка чтения/записи SQLite или рендера шаблона → логирование в `slog`, безопасная страница `500` без частичного HTML.

## Testing Strategy

- **Unit-тесты `internal/usecase/downloads` (`service_test.go`):**
  - Раздельная выборка сериалов, фильмов и аниме строго по своей категории; отказ `ErrCategoryNotConfigured` при пустой категории (`3.1–3.3`).
  - Пустой список сериалов/фильмов/аниме возвращает пустой срез без ошибки (`2.1`).
  - Ошибки подключения (`nil`-клиент, `ErrQBittorrentUnavailable`, `ErrQBittorrentAuth`) пробрасываются для всех трёх типов (`1.1`).
  - Фильтрация аниме: исключение по тегу `remux_tag` (включая разный регистр и пробелы), исключение по `completed` и `applied = true`; отображение `processing` (`CanAnalyze=false, CanDelete=false`), `failed` с `ProcessingError` (`CanRetry=true, CanAnalyze=true, CanDelete=true`), обычной необработанной (`CanAnalyze=true, CanDelete=true`) (`5.1–5.4`).
  - Удаление: успешное удаление с файлами (`deleteFiles=true`) и вызов `DeletePendingByHash`; запрет удаления `processing` (`ErrAnimeProcessingActive` без вызова `Delete`); отклонение чужого/отсутствующего хеша (`ErrDownloadNotFound`); при ошибке `TorrentClient.Delete` метод `DeletePendingByHash` не вызывается (`6.2–6.4`).
- **Unit-тесты `internal/infra/qbittorrent/v3` и `cmd/zamazka/downloads_adapter_test.go`:**
  - Декодирование поля `tags` в `GetDownloads`, короткое тело ошибки без паники, `MaxRetries == 0`, отправка `hashes` и `deleteFiles` в form body `Delete`.
  - Разбор тегов и маппинг `*qbtypes.ConnectionError` / `*qbtypes.AuthError` в sentinel-ошибки `downloads`.
- **Интеграционные тесты SQLite `internal/infra/db/repository_downloads_test.go`:**
  - Применение обновлённой `001_init.up.sql`, сохранение и чтение `processing_error`, пакетное чтение `ListAnimeStatesByHashes`.
  - `DeletePendingByHash` удаляет запись с `applied = 0` (включая `anime` в статусе `failed`) и **не трогает** запись с `applied = 1`.
- **HTTP и DOM-тесты `internal/web/downloads_test.go` (`httptest` + `goquery`):**
  - Списки для `serial`, `kino`, `anime`, пустой список, баннер ошибки подключения (без утечки секретов), контекстное экранирование имён торрентов и `ProcessingError`.
  - Аниме-карточки в состояниях `ready`, `processing` (без кнопок анализа/удаления), `failed` (причина ошибки, retry, анализ, удаление).
  - Двухшаговое удаление: `GET /downloads/delete` не мутирует состояние, `POST /downloads/delete` вызывает удаление и возвращает `303` на `<base>/downloads?type=…`, ошибка qBittorrent показывает причину без редиректа.
  - Передача выбора на `<base>/analysis?type=…&hash=…` и `<base>/anime/retry?hash=…` (как с подключённым обработчиком, так и с переходной страницей `501`).
  - Работа под корнем `/` и под непустым `base_path` (все ссылки, формы, «‹ Назад», нижнее меню, фильтр типа контента).
- **Smoke-проверка бинарника в браузере (по [ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md)):**
  - С локальной `httptest`-заглушкой qBittorrent и непустым `base_path`: переход с «Обзора» на «Загрузки», переключение вкладок `Сериалы` / `Фильмы` / `Аниме`, проверка применения Bulma CSS и отсутствия внешних сетевых запросов.
