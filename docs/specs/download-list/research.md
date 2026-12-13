# Исследование и проектные решения: download-list

## Summary

- **Feature**: `download-list`
- **Discovery Scope**: Extension (расширение существующего приложения: `internal/usecase/downloads`, `internal/infra/qbittorrent`, `internal/infra/db`, `internal/web`, `cmd/zamazka`)
- **Key Findings**:
  1. Текущий `internal/usecase/downloads` нигде не используется (`cmd/` и `internal/` на него не ссылаются), напрямую импортирует `internal/infra/qbittorrent/types` (отклонение от `structure.md`), не проверяет пустоту настроенной категории и не поддерживает аниме, историю и удаление. Его можно чисто перепроектировать с потребительскими интерфейсами.
  2. В `qbtypes.Download` отсутствует поле `Tags` (`json:"tags"`), возвращаемое qBittorrent `/api/v2/torrents/info`, а в `qbittorrent/v3/downloads.go` есть дефекты (`Warn` при `err == nil`, срез `string(body)[:200]` с риском паники, `Delete` передаёт параметры в query вместо form body, `MaxRetries == 0` пропускает цикл).
  3. В SQLite-схеме (`001_init.up.sql`) таблица `anime` хранит `processing_status`, но не имеет колонки причины сбоя (`processing_error`), необходимой для требования `5.3`; также `db.Repository` не имеет методов пакетного чтения статусов аниме по хешам и удаления незавершённой записи попытки (`applied = 0`).

## Research Log

### Текущее состояние `downloads` и нарушения слоёв

- **Context**: Проверка `Current State` в `brief.md` и соответствия `docs/steering/structure.md` перед проектированием.
- **Sources Consulted**: `internal/usecase/downloads/service.go`, `docs/steering/structure.md`, `cmd/zamazka/main.go`.
- **Findings**:
  - `internal/usecase/downloads` не имеет потребителей в репозитории, поэтому обратная совместимость с `GetPendingSeries`/`GetPendingMovies` (возвращающими `[]qbtypes.Download`) не требуется.
  - Прямой импорт `internal/infra/qbittorrent/types` в `usecase` зафиксирован в `structure.md` как отклонение, не подлежащее копированию.
  - Передача пустой категории в `GetDownloads(ctx, "")` запрашивает все торренты qBittorrent без фильтра, что нарушает изоляцию списков по настроенной категории (`3.1–3.3`).
- **Implications**: `downloads.Service` определяет минимальные потребительские интерфейсы (`TorrentClient`, `HistoryStore`) поверх доменных/прикладных типов; адаптер над `qbtypes.Client` живёт в точке сборки `cmd/zamazka`.

### Контракт qBittorrent API для списка и удаления

- **Context**: Проверка готовности `internal/infra/qbittorrent` к фильтрации по тегу `zamazano` (`5.1`) и удалению с файлами (`6.3`, `6.4`).
- **Sources Consulted**: `internal/infra/qbittorrent/types/downloads.go`, `internal/infra/qbittorrent/v3/downloads.go`, `internal/infra/qbittorrent/v3/auth.go`, `docs/system/contracts/qbittorrent.md`.
- **Findings**:
  - Эндпоинт `/api/v2/torrents/info` возвращает поле `"tags"` в виде строки с тегами через запятую (`"zamazano, other"`). В `qbtypes.Download` нужно добавить `Tags string` (`json:"tags"`).
  - В `v3/downloads.go`: `GetDownloads` логирует `Warn` при успешном ответе, обрезает `string(body)[:200]` без проверки длины и не делает ни одной попытки при `MaxRetries == 0`; `Delete` отправляет `hashes` и `deleteFiles` в query string вместо `application/x-www-form-urlencoded` body (в отличие от `Login` в `v3/auth.go`).
  - Автоматический повторный `Login` при сбое запроса не вводится: `first-run` и `brief.md` относят политику переподключения вне границ `download-list`.
- **Implications**: Точечно расширить `qbtypes.Download` полем `Tags` и исправить указанные дефекты `v3/downloads.go` без изменения сигнатуры `qbtypes.Client`.

### Хранение состояния фоновой переупаковки и очистка незавершённых попыток

- **Context**: Проверка `internal/infra/db` и `001_init.up.sql` на соответствие требованиям `5.1–5.4` и `6.2–6.4`.
- **Sources Consulted**: `internal/infra/db/migrations/001_init.up.sql`, `internal/infra/db/repository.go`, `internal/domain/entity.go`, `docs/system/data-model.md`.
- **Findings**:
  - Таблица `anime` содержит `processing_status` (`idle`, `processing`, `completed`, `failed`), `strategy` и `applied`, но не содержит текста причины ошибки для отображения пользователю (`5.3`).
  - В `db.Repository` отсутствуют методы чтения статусов аниме по списку хешей и удаления незавершённой записи попытки (`applied = 0`) по типу контента и хешу.
- **Implications**: Добавить колонку `processing_error TEXT NOT NULL DEFAULT ''` напрямую в `001_init.up.sql` (до первого релиза отдельная миграция не нужна), поле `ProcessingError string` в `domain.Anime`, и два узких метода в `db.Repository` (`ListAnimeStatesByHashes` и `DeletePendingByHash`). Записи с `applied = 1` (завершённая история) этим методом не удаляются.

### Web UI, маршруты и точки передачи в анализ / повтор

- **Context**: Согласование маршрутов, навигации и вёрстки с закрытым `Q-001` (`docs/design/screen-map.md`) и `ADR-002`.
- **Sources Consulted**: `docs/design/screen-map.md`, `docs/system/decisions/ADR-002-server-rendered-web-ui.md`, `internal/web/welcome.go`, `internal/web/templates/welcome.html`.
- **Findings**:
  - Корневые экраны («Обзор», «Загрузки») используют одну центрированную колонку (`container is-max-tablet`) и нижнее меню без счётчиков и без плашки состояния qBittorrent в шапке.
  - На экране «Загрузки» фильтр типа контента (`Сериалы` / `Фильмы` / `Аниме`) располагается внизу над нижним меню.
  - Вложенный экран подтверждения удаления — без нижнего меню, с кнопкой «‹ Назад» (сохраняющей `?type=…`) и коротким заголовком без дублирования имени загрузки.
  - Спецификации `movie-analysis`, `series-analysis`, `anime-analysis` и `anime-processing` ещё не реализованы, но `download-list` должен передавать выбор в анализ (`4.2`) и повтор (`5.3`).
- **Implications**: Ввести единый `web.NewHandler(basePath, deps)` с точками расширения (`AnalysisHandler`, `AnimeRetryHandler`). Пока downstream-обработчики не подключены, маршруты передачи возвращают аккуратную вложенную страницу `501 Not Implemented` с кнопкой «‹ Назад» и подтверждением переданных параметров — без мёртвых 404.

## Design Decisions

### Decision: Обобщённый метод `List(ctx, contentType)` и тонкий адаптер qBittorrent в `cmd/zamazka`

- **Context**: `downloads.Service` должен обслуживать 3 типа контента без импорта `internal/infra/qbittorrent/types`.
- **Alternatives Considered**:
  1. Три отдельных метода `GetPendingSeries`/`GetPendingMovies`/`GetPendingAnime` с импортом `qbtypes`.
  2. Перенос `qbtypes.Download` в `internal/domain`.
  3. Один метод `List(ctx, domain.DownloadCategory)` в `downloads.Service` с потребительскими интерфейсами и тонким адаптером в `cmd/zamazka`.
- **Selected Approach**: Вариант 3.
- **Rationale**: Исключает дублирование логики между тремя типами, не загрязняет `internal/domain` JSON-тегами API qBittorrent и строго соблюдает направление зависимостей `structure.md`.
- **Trade-offs**: +1 небольшой файл-адаптер в `cmd/zamazka`, зато `downloads` полностью изолирован и легко тестируется юнит-тестами.

### Decision: Правка `001_init.up.sql` вместо отдельной миграции `002` и замена конструкторов `internal/web`

- **Context**: До первого релиза нет промышленных баз данных пользователей и внешних потребителей пакета `internal/web`.
- **Alternatives Considered**:
  1. Добавлять миграцию `002_anime_processing_error.up.sql` и оставлять обёртки `NewWelcomeHandler` / `NewWelcomeHandlerWithLogger` ради обратной совместимости.
  2. Обновить `001_init.up.sql` напрямую и сразу перейти на единый `web.NewHandler(basePath, deps)`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Не копит лишние файлы миграций и устаревшие конструкторы до релиза; уменьшает объём кода и тестов.
- **Trade-offs**: Локальные тестовые БД, созданные до правки, при необходимости пересоздаются с нуля.

### Decision: Навигация только по реализованным корневым экранам

- **Context**: `screen-map.md` предусматривает 4 корневых пункта нижнего меню («Обзор», «Загрузки», «История», «Потеряшки»), из которых на этапе `download-list` реализованы первые два.
- **Alternatives Considered**:
  1. Показать все 4 пункта сразу с 404 на «Истории» и «Потеряшках».
  2. Показать только реализованные корневые пункты («Обзор», «Загрузки») в общей раскладке нижнего меню, добавляя «Историю» и «Потеряшки» в их спецификациях.
- **Selected Approach**: Вариант 2.
- **Rationale**: Избегает неработающих ссылок в продакшн-интерфейсе при сохранении целевой структуры нижнего меню.

## Risks & Mitigations

- **Пустая категория в конфигурации**: Если категория для анализа пуста, запрос в qBittorrent без параметра `category` вернул бы чужие торренты. **Mitigation**: `downloads.Service` явно проверяет непустоту категории и возвращает `ErrCategoryNotConfigured` до вызова клиента.
- **Гонка при удалении во время старта переупаковки**: Загрузка может перейти в `processing` между открытием подтверждения и отправкой `POST`. **Mitigation**: Повторная проверка состояния аниме в `HistoryStore` непосредственно внутри `Delete` до вызова `TorrentClient.Delete`.
- **Удаление постороннего или уже переупакованного торрента через подмену `hash` в POST**: **Mitigation**: `Delete` проверяет, что `hash` присутствует в актуальном списке необработанных загрузок выбранного типа контента, и отклоняет запрос с `ErrDownloadNotFound`, если его там нет.
- **Дефекты существующего `v3/downloads.go`**: Паника на коротком теле ответа при ошибке API, некорректный `POST` query вместо body в `Delete`. **Mitigation**: Исправление и покрытие unit-тестами `httptest` в рамках этой спецификации.

## References

- [requirements.md](requirements.md) — утверждённые требования `download-list`
- [screen-map.md](../../design/screen-map.md) — согласованная карта экранов и принципы мобильной вёрстки (закрытый Q-001)
- [structure.md](../../steering/structure.md) — правила слоистой архитектуры и политики ошибок
- [qbittorrent.md](../../system/contracts/qbittorrent.md) — системный контракт адаптера qBittorrent
- [data-model.md](../../system/data-model.md) — системная модель данных SQLite
- [ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md) — серверный HTML, Bulma CSS и стратегия тестирования Web UI
