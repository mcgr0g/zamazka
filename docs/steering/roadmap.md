# Roadmap

## Overview

`zamazka` — локальный инструмент обогащения загрузок qBittorrent для корректного распознавания сериалов, фильмов и аниме в Jellyfin (см. [product.md](product.md) и [glossary.md](glossary.md)). Базовый контур из 14 вертикальных спецификаций (`configuration` → `redownload`) и их завершённые доработки реализованы и зафиксированы в `docs/specs/`, [structure.md](structure.md), [tech.md](tech.md) и истории git; здесь ведётся только актуальный бэклог.

## Constraints

- Архитектура слоёв, стек и правила изменений: [structure.md](structure.md), [tech.md](tech.md), [development.md](development.md), [ADR-001](../system/decisions/ADR-001-analysis-processing-boundary.md)–[ADR-005](../system/decisions/ADR-005-completed-enrichment-facts.md).
- Карта экранов Web UI зафиксирована в [screen-map.md](../design/screen-map.md) ([Q-001](../open-questions.md#q-001-состав-экранов-web-ui-и-порядок-шагов) закрыт); отдельный CJM не создаётся.

## Existing Spec Updates

Активных уточнений к реализованным спецификациям нет.

## Specs (dependency order)

Новых спецификаций в работе нет (все 14 спецификаций базового контура реализованы — см. `docs/specs/`).

## v0.2 Reliability & Architecture Backlog (порядок простоты внедрения)

Правило процесса (гибрид):
- технические и инфраструктурные пункты реализуются напрямую по чеклисту ниже с проверкой через `mise run check` и синхронизацией `docs/steering/` и `docs/system/`;
- пункты, меняющие видимый контракт пользователя или оператора (поведение старта при недоступном qBittorrent, `/healthz`), оформляются обновлением соответствующих `docs/specs/*` (`first-run`, `welcome`) и `docs/system/*`.

- [x] **1. Гигиена сборки, инструментов и SQLite-схемы (до заморозки `001_init.up.sql`):** убрать self-replace `replace zamazka => ./` из `go.mod`; зафиксировать версии `golangci-lint`, `pre-commit` и `govulncheck` в `mise.toml` вместо `"latest"`; очистить `internal/infra/db/migrations/001_init.up.sql` (убрать устаревший комментарий `-- к удалению` у `anime.season` и 4 дублирующих индекса `idx_kino_torrent_hash`, `idx_serial_torrent_hash`, `idx_anime_hash`, `idx_anime_remux_episodes_hash` поверх `UNIQUE`/`PRIMARY KEY`); включить `PRAGMA journal_mode = WAL` и `PRAGMA synchronous = NORMAL` в `internal/infra/db`. Синхронизировать `docs/steering/tech.md`, `docs/system/data-model.md` и `docs/system/context.md`.
- [x] **2. Клиент qBittorrent (`internal/infra/qbittorrent`):** ввести типизированную `*qbtypes.APIStatusError` (убрать строковый поиск `"API error 404"` и ограничить чтение тела ошибок в `v3`), добавить выборку раздач по фильтру `hashes` (`/api/v2/torrents/info?hashes=...`) и реализовать потокобезопасную авто-реаутентификацию при `HTTP 403` (защищённое обновление cookie jar + одна повторная попытка запроса).
- [ ] **3. Вынос точки сборки из `cmd/zamazka` в `internal/app` и консолидация адаптеров:** оставить в `cmd/zamazka/main.go` только `appVersion` (для `-ldflags`), обработку сигналов и вызов `app.Run`; перенести Composition Root и lifecycle HTTP-сервера в `internal/app`, `torrentMutationGuard` — в `internal/syncguard` (или отдельный чистый пакет без `usecase`-импортов), свести дублирующийся маппинг ошибок qBittorrent в единый классификатор поверх `*qbtypes.APIStatusError`, разделить юнит-тесты адаптеров и E2E/браузерные тесты, добавить правила `depguard` для `cmd/**` и `internal/app/**` в `.golangci.yml`. Синхронизировать `docs/steering/structure.md` и `docs/system/context.md`.
- [ ] **4. Устойчивость холодного старта NAS и защита синхронных мутаций от обрыва браузера:** *(требует синхронизации `docs/specs/first-run/`, `docs/specs/welcome/` и `docs/system/`)* добавить короткий стартовый `retry/backoff` входа в qBittorrent (до ~15–20 с) для переживания гонки запуска контейнеров на NAS и эндпоинт `/healthz`; если после ретраев qBittorrent всё равно недоступен — запуск в режиме «Только Обзор» до рестарта контейнера. Отвязать критическую секцию подтверждённых многошаговых переименований (`applyprocessing`, `postactions`) от отмены `r.Context()` браузера (через контекст жизненного цикла с ограниченным таймаутом).
- [ ] **5. Очередь (семафор) на фоновый `mkvmerge` в `internal/usecase/animeprocessing`:** ограничить параллелизм фоновых задач `remux` до 1 активного процесса по умолчанию, чтобы исключить дисковый thrashing на HDD NAS и гонку проверок `checkRemuxDiskSpace` между разными хешами.
- [ ] **6. Устранение `N+1` вызовов `GetFiles` в `internal/usecase/redownload`:** добавить предварительный отсев и/или in-memory кэш состава файлов / отпечатков по `(hash, size, num_files, state)` (с учётом актуального набора кандидатов истории) в `EvaluateSection` / `ScanAuto`, чтобы наличие сотен старых раздач в целевой категории не вызывало сотни последовательных HTTP-запросов `GetFiles` на каждый `GET /downloads`.
- [ ] **7. Структурный cleanup (практичный минимум):** убрать пакетное глобальное состояние в `internal/logger` (перевести на экземпляр фабрики/менеджера в `internal/app`, упростив параллельные тесты) и декомпозировать три сверхкрупных файла >1800 строк (`internal/usecase/postactions/rename.go`, `internal/usecase/animeprocessing/remux.go`, `internal/usecase/animeanalysis/service.go`) на логические файлы внутри их пакетов без смены публичных контрактов.

**Осознанные компромиссы (вне скоупа `0.2`):** хранение сценарных DTO в `internal/domain` (для изоляции `internal/web`) и единый `*db.Repository` поверх трёх таблиц `kino`/`serial`/`anime` сохраняются сознательно, пока не появится продуктовая потребность менять модель.

## Technical Follow-ups

Технические проверки и автоматизация:

- **Автоматизация заметок к релизу (`git-cliff` / GitHub Releases):** к первому релизу настроить GitHub Actions workflow на пуш тега `v*` с генерацией описания релиза по истории коммитов и ссылкой `Full Changelog: .../compare/vPrev...vNext` (опционально с `CHANGELOG.md`). В CI-workflow учесть, что браузерные E2E-тесты требуют явного флага `ZAMAZKA_BROWSER_TEST=1`.
- **Неинтерактивный `.deb` и helper-скрипт для `systemd`:** после стабилизации контейнерной поставки рассмотреть сборку неинтерактивного `.deb`-пакета и отдельного дистрибутивно-независимого helper-скрипта (условно `zamazka-setup-service [путь]`), который через `stat` определяет владельца и группу каталога медиатеки/загрузок и после подтверждения создаёт drop-in `systemd` (`User=`/`Group=`) без изменения прав на существующие каталоги.
- **Защитная проверка заморозки `001_init.up.sql` в CI/pre-commit (низкий приоритет):** после первых тестовых минорных релизов на NAS и стабилизации схемы БД блокировать правки `001_init.up.sql` при наличии release-тегов `v*`.

## Future

Идеи вне ближайших спецификаций:

- **Игнорирование SSL для Jellyfin:** отдельная настройка проверки сертификата отложена до интеграции с Jellyfin API ([product.md](product.md)); действующий флаг SSL для qBittorrent уже относится к [configuration](../specs/configuration/requirements.md) и [welcome](../specs/welcome/requirements.md).
- **Извлечение названий серий из переменных частей имён файлов:** автоматические заголовки эпизодов помимо номера сезона и серии.
- **Интеграция с Jellyfin API:** запуск пересканирования медиатеки и обмен данными с Jellyfin после обогащения.
