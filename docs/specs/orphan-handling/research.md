# Research & Design Decisions: orphan-handling

## Summary
- **Feature**: `orphan-handling`
- **Discovery Scope**: Extension (интеграция поверх существующих `processing-history`, `post-actions`, `historyfs`, `db`, `qbittorrent` и `web`)
- **Key Findings**:
  - Вся инфраструктура безопасной очистки путей и инвентаризации файлов уже реализована в `internal/infra/historyfs` (`Cleaner`: `Capture`, `InspectPathsAllowMismatch`, `CleanupAllowMismatch` поверх `os.Root` с защитой от символических ссылок, общих путей и уборкой пустых частных каталогов).
  - Предикат завершённых обогащений и единый реестр внешних файлов `external_files` с `HistoryScope` уже действуют в `internal/infra/db/processing_history.go` и `internal/domain/processing_history.go`; для `orphan-handling` достаточно добавить частичный индекс `idx_anime_orphaned` (`WHERE orphaned = 1`), методы выборки/обновления `orphaned` и вынести чистую сборку областей очистки в `internal/domain`.
  - Точка сборки `cmd/zamazka` уже поддерживает режим `OverviewOnly` при отказе стартового входа, `MutationGuard` по хешу и graceful shutdown (`Wait` до `store.Close()`); фоновый сканер потеряшек подключается по тому же шаблону без новых внешних зависимостей.

## Research Log

### Хранилище истории и предикат завершённости
- **Context**: Требуется определить, какие записи истории участвуют в ревизии потеряшек и какие изменения схемы SQLite нужны.
- **Sources Consulted**: `internal/infra/db/migrations/001_init.up.sql`, `internal/infra/db/processing_history.go`, `docs/system/data-model.md`.
- **Findings**:
  - Таблицы `kino`, `serial`, `anime` уже содержат колонку `orphaned BOOLEAN NOT NULL DEFAULT 0`.
  - Для `kino` и `serial` созданы частичные индексы `idx_kino_orphaned` и `idx_serial_orphaned` (`WHERE orphaned = 1`), а для `anime` индекс `idx_anime_orphaned` отсутствует.
  - Завершённые обогащения определяются единым предикатом: `applied = 1 AND completed_at IS NOT NULL AND history_revision <> ''`, а для `anime` дополнительно `processing_status = 'completed' AND remux_finalization_json IS NULL`.
  - `RemoveCompleted(ctx, key, revision)` уже транзакционно проверяет `history_revision` и удаляет `external_files`, `anime_remux_episodes` (для аниме) и основную строку.
- **Implications**: Новая таблица потеряшек не нужна. В `001_init.up.sql` добавляется только `idx_anime_orphaned`, а в `internal/infra/db/orphan_revision.go` — выборка завершённых записей для сверки, транзакционное обновление `orphaned` и выборка агрегатов `orphaned = 1`.

### Безопасная инвентаризация и очистка на диске
- **Context**: Требуется показывать фактические остаточные файлы приложения на диске, маркировать переупаковку с контентом и удалять только разрешённые пути и опустевшие частные каталоги без затрагивания медиафайлов.
- **Sources Consulted**: `internal/infra/historyfs/cleanup.go`, `internal/infra/historyfs/path.go`, `internal/usecase/processinghistory/delete.go`.
- **Findings**:
  - `historyfs.Cleaner.Capture` проверяет существование путей из `HistoryScope` через `os.Root` и `Lstat` без сбоя на несовпадении `FileIdentity` и возвращает состояния `present`, `absent`, `outside_root`, `access_denied`, `shared`.
  - `InspectPathsAllowMismatch` и `CleanupAllowMismatch` защищают `Root`, `MediaRoot`, `SharedPaths`, отвергают символические ссылки, удаляют только зарегистрированные `scope.Paths` и пустые `scope.PrivateDirs` (снизу вверх), возвращая шаги `HistoryStepAlreadyAbsent` и `*domain.HistoryCleanupError` с `ProblemPaths` при сбоях ФС.
  - Построение `HistoryScope` из `CompletedEnrichment` (`buildCleanupScopes` / `buildRemuxScope`) сейчас не экспортировано и находится в `internal/usecase/processinghistory/delete.go`.
- **Implications**: По правилу `docs/steering/structure.md` о единых детерминированных расчётах между пакетами `internal/usecase/*` функции `BuildHistoryCleanupScopes` и `BuildRemuxCleanupScope` выносятся в `internal/domain`. `revision` переиспользует `historyfs.Cleaner` напрямую без дублирования логики ФС.

### Интеграция с qBittorrent и изоляция сбоев
- **Context**: Необходимо исключить ложные потеряшки при недоступности qBittorrent, сетевых сбоях и истечении сессии.
- **Sources Consulted**: `internal/infra/qbittorrent/v3/downloads.go`, `internal/infra/qbittorrent/types/client.go`.
- **Findings**:
  - `GetDownloads(ctx, "")` запрашивает `GET /api/v2/torrents/info` по всем загрузкам с ретраями; при HTTP 403 немедленно возвращает `*qbtypes.AuthError`, при прочих HTTP != 200 или сетевых/декодировочных ошибках возвращает ненулевую ошибку.
  - Ошибочный `Warn`-лог из ранней постановки в `v3/downloads.go` уже отсутствует.
  - Пустой срез `[]Download` при `err == nil` — легитимный ответ, когда в qBittorrent не осталось ни одной загрузки.
- **Implications**: Адаптер `cmd/zamazka/orphan_revision_adapter.go` вызывает `GetDownloads(ctx, "")`, нормализует хеши в множество `map[string]struct{}` и классифицирует ошибки в `domain.ErrOrphanScanQBAuthFailed` / `domain.ErrOrphanScanQBUnavailable` с сохранением исходной причины через `%w`. Любая ошибка прерывает ревизию до обращения к БД на запись.

### Конфигурация, жизненный цикл и Web UI
- **Context**: Нужно подключить `data.orphan_scan_min`, фоновый цикл и 4-й корневой экран Web UI.
- **Sources Consulted**: `internal/infra/config/config.go`, `cmd/zamazka/main.go`, `internal/web/handler.go`, `docs/design/screen-map.md`, `docs/design/mockups/orphan-handling.html`.
- **Findings**:
  - `DataConfig.OrphanScanMin` уже декодируется из `[data].orphan_scan_min` (по умолчанию `10`), но `Config.validate` не проверяет `< 0`.
  - В режиме `OverviewOnly` (`cmd/zamazka/main.go`) фоновые горутины не запускаются, а все сценарные маршруты `internal/web` отвечают `503 Service Unavailable`.
  - В `internal/web` нижняя навигация использует `NavCols` и флаги `Show*Nav`; добавление 4-го пункта «Потеряшки» соответствует согласованной карте экранов.
- **Implications**: Добавить проверку `data.orphan_scan_min >= 0` в `Config.validate`, запускать фоновый цикл сканера только в `runConnected` при `OrphanScanMin > 0`, останавливать его по `ctx.Done()` с ожиданием `Wait` до `store.Close()`.

## Architecture Pattern Evaluation

| Option | Description | Strengths | Risks / Limitations | Notes |
|---|---|---|---|---|
| Отдельный пакет `internal/usecase/revision` с потребительскими интерфейсами | Один прикладной сервис (сканер + инвентаризация + очистка) и адаптеры в `cmd/zamazka` | Соответствует слоям `structure.md`, изолирован от `processinghistory`, переиспользует `historyfs` и `MutationGuard` | Требует выноса `BuildHistoryCleanupScopes` / `BuildRemuxCleanupScope` в `internal/domain` | Выбранный вариант |
| Расширение `internal/usecase/processinghistory` | Добавить сканер и маршруты потеряшек внутрь `processinghistory` | Не нужно выносить `buildCleanupScopes` | Смешивает read-only историю с фоновым планировщиком и опросом qBittorrent, нарушая границы спецификаций | Отклонён |
| Отдельная таблица `orphans` в SQLite | Хранить потеряшки в отдельной таблице с копированием данных | Изолированное хранилище | Дублирует строки, усложняет автоматический возврат `orphaned = 0` и будущую `redownload` | Отклонён (противоречит `data-model.md`) |

## Design Decisions

### Decision: Вынос построения областей очистки в `internal/domain`
- **Context**: И `processinghistory`, и `revision` строят `[]domain.HistoryScope` / `*domain.HistoryScope` из `domain.CompletedEnrichment`.
- **Alternatives Considered**:
  1. Скопировать `buildCleanupScopes` и `buildRemuxScope` в `internal/usecase/revision`.
  2. Вынести обе чистые функции в `internal/domain` (`BuildHistoryCleanupScopes`, `BuildRemuxCleanupScope`).
- **Selected Approach**: Вариант 2 — разместить чистые функции в `internal/domain/processing_history.go` и использовать их из обоих прикладных пакетов.
- **Rationale**: Прямое требование `docs/steering/structure.md` о единых детерминированных расчётах между пакетами `internal/usecase/*`; исключает расхождение правил границ очистки.
- **Trade-offs**: Минимальный рефакторинг `internal/usecase/processinghistory/delete.go` (замена локальных вызовов на вызовы `domain.*`).
- **Follow-up**: Прогнать существующие тесты `internal/usecase/processinghistory` после переноса.

### Decision: Запрет автоудаления и скрытого игнорирования
- **Context**: При исчезновении торрента в qBittorrent на диске могут оставаться медиафайлы и готовая переупаковка, которые пользователь оставил для просмотра или обновления онгоинга.
- **Alternatives Considered**:
  1. Автоматически удалять файлы или записи при обнаружении потеряшки.
  2. Добавить действие «Игнорировать» (скрытие записи из списка потеряшек).
  3. Оставлять потеряшку в списке до явного подтверждённого действия пользователя.
- **Selected Approach**: Вариант 3 — сканер только выставляет/снимает `orphaned`; любое удаление выполняется исключительно по подтверждённому `POST` с проверкой `HistoryRevision`.
- **Rationale**: Сохраняет полный контроль пользователя над медиатекой и диском без скрытых состояний и без риска случайной потери файлов.
- **Trade-offs**: Потеряшки остаются видимыми в разделе «Потеряшки», пока пользователь сам не примет решение (или торрент не вернётся в qBittorrent).
- **Follow-up**: Учесть в будущей спецификации `redownload`, что запись с `orphaned = 1` может быть сопоставлена с новым торрентом.

### Decision: Сериализация сканирований и защита от гонок с мутациями
- **Context**: Фоновый тикер и ручная кнопка «Проверить сейчас» могут сработать одновременно; кроме того, очистка потеряшки может пересечься с действиями в «Истории».
- **Alternatives Considered**:
  1. Запускать сканирования параллельно.
  2. Сериализовать сканирования через `scanMu` внутри `revision.Service`, а удаление потеряшки выполнять под общим `MutationGuard` по хешу и с проверкой `HistoryRevision`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Исключает гонку между фоновым и ручным сканом, а `MutationGuard` + повторная проверка агрегата и `HistoryRevision` под блокировкой гарантируют защиту от TOCTOU.
- **Trade-offs**: Ручной запуск, совпавший по времени с фоновым сканом, дожидается завершения текущего прохода (обычно десятки миллисекунд).
- **Follow-up**: Покрыть тестом на конкурентный запуск с `-race`.

## Risks & Mitigations
- **Ложное срабатывание при сбое qBittorrent**: прерывать скан при любой ошибке `ListAllTorrentHashes` без записи в SQLite; покрыть unit-тестами для сетевой ошибки, HTTP 500 и `*qbtypes.AuthError`.
- **Ошибочная классификация как «нет файлов на диске» при ошибке доступа к ФС**: при `access_denied` / `outside_root` на этапе инвентаризации списка не переводить запись в «Удалить из истории», а сохранять целевое действие очистки файлов с предупреждением об ошибке проверки.
- **Утечка горутины фонового сканера при завершении процесса**: привязать цикл к корневому `ctx` приложения и вызывать `revisionSvc.Wait()` через `defer` до `store.Close()`.

## References
- [docs/specs/orphan-handling/brief.md](brief.md) — актуализированная постановка
- [docs/specs/orphan-handling/requirements.md](requirements.md) — утверждённые требования
- [docs/design/screen-map.md](../../design/screen-map.md) — согласованная карта экранов Web UI
- [docs/design/mockups/orphan-handling.html](../../design/mockups/orphan-handling.html) — мокап экранов и состояний
- [docs/system/data-model.md](../../system/data-model.md) — модель данных SQLite
- [docs/system/decisions/ADR-002-server-rendered-web-ui.md](../../system/decisions/ADR-002-server-rendered-web-ui.md) — серверный Web UI без клиентского JS
