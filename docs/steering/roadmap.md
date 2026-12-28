# Roadmap

## Overview

`zamazka` — локальный инструмент обогащения загрузок qBittorrent для корректного распознавания сериалов, фильмов и аниме в Jellyfin (см. [product.md](product.md) и [glossary.md](glossary.md)). Базовый контур из 14 вертикальных спецификаций (`configuration` → `redownload`) и их завершённые доработки реализованы и зафиксированы в `docs/specs/`, [structure.md](structure.md), [tech.md](tech.md) и истории git; здесь ведётся только актуальный бэклог.

## Constraints

- Архитектура слоёв, стек и правила изменений: [structure.md](structure.md), [tech.md](tech.md), [development.md](development.md), [ADR-001](../system/decisions/ADR-001-analysis-processing-boundary.md)–[ADR-005](../system/decisions/ADR-005-completed-enrichment-facts.md).
- Карта экранов Web UI зафиксирована в [screen-map.md](../design/screen-map.md) ([Q-001](../open-questions.md#q-001-состав-экранов-web-ui-и-порядок-шагов) закрыт); отдельный CJM не создаётся.

## Existing Spec Updates

Активные уточнения к реализованным спецификациям:

- [ ] redownload -- Учитывать переименование/перенос `remux` из `post-actions` при оценке переиспользования MKV в `EvaluateRemuxRedownloadReuse` (по актуальным `external_files` и `SourcePath`, а не только по неизменным `Title`/`SeasonCode` в `plan_json`). Dependencies: redownload, post-actions

## Specs (dependency order)

Новых спецификаций в работе нет (все 14 спецификаций базового контура реализованы — см. `docs/specs/`).

## Technical Follow-ups

Технические проверки и автоматизация:

- **Проверка уязвимостей и обновление стека (`govulncheck`):** актуализировать зависимости и подключить `govulncheck ./...` и `go mod verify` в регулярные проверки.
- **Автоматизация заметок к релизу (`git-cliff` / GitHub Releases):** к первому релизу настроить GitHub Actions workflow на пуш тега `v*` с генерацией описания релиза по истории коммитов и ссылкой `Full Changelog: .../compare/vPrev...vNext` (опционально с `CHANGELOG.md`).
- **Защитная проверка заморозки `001_init.up.sql` в CI/pre-commit (низкий приоритет):** после первых тестовых минорных релизов на NAS и стабилизации схемы БД блокировать правки `001_init.up.sql` при наличии release-тегов `v*`.

## Future

Идеи вне ближайших спецификаций:

- **Игнорирование SSL для Jellyfin:** отдельная настройка проверки сертификата отложена до интеграции с Jellyfin API ([product.md](product.md)); действующий флаг SSL для qBittorrent уже относится к [configuration](../specs/configuration/requirements.md) и [welcome](../specs/welcome/requirements.md).
- **Извлечение названий серий из переменных частей имён файлов:** автоматические заголовки эпизодов помимо номера сезона и серии.
- **Интеграция с Jellyfin API:** запуск пересканирования медиатеки и обмен данными с Jellyfin после обогащения.
