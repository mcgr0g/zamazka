---
name: kiro-impl-light
description: >-
  Lightweight, context-efficient workflow to take an already selected specification
  (from roadmap.md or after kiro-discovery) from brief/requirements sync through
  design, tasks, wave-based delegated implementation, silent review, verification,
  and retrospective. Model- and harness-agnostic; does not replace kiro-discovery
  for new ideas.
---

# Kiro Impl Light

Облегчённый проектный протокол доведения выбранной спецификации до реализации с экономией контекста (без обязательных «чистых субагентов» на каждый шаг).

**Граница ответственности:**
- Для **новых** идей и неясных границ по-прежнему используется `kiro-discovery`.
- `kiro-impl-light` запускается, когда спецификация уже выбрана (из `docs/steering/roadmap.md` или после `kiro-discovery`).

## Порядок этапов

### 1. Синхронизация `brief.md` и `requirements.md`
1. Прочитать `docs/steering/product.md`, `glossary.md`, `tech.md`, `structure.md`, `development.md` и `docs/system/` (по релевантности).
2. Сверить `Current State` и `Входные данные для design` в `docs/specs/<spec>/brief.md` с фактической кодовой базой и обновить при отставании.
3. Актуализировать `docs/specs/<spec>/requirements.md` (строго в терминах `glossary.md`, без Go-идентификаторов и без переиспользования/ломки существующих числовых ID).

### 2. Дизайн (UI + технический дизайн)
1. Если спецификация меняет Web UI — подготовить/обновить автономный HTML-мокап в `docs/design/mockups/<spec>.html` со встроенным `@layer fallback` и дать пользователю ссылку на файл (без рендера скриншотов в чат, если об этом не просили).
2. Зафиксировать ключевые исследования и стыки в `docs/specs/<spec>/research.md`.
3. Сформировать `docs/specs/<spec>/design.md` (трассировка всех числовых ID требований, границы слоёв, `File Structure Plan`, обработка ошибок, тестирование) и перевести `spec.json` в `phase: "design-generated"`, `approvals.design.generated: true`, `approvals.design.approved: false`.
4. Кратко представить владельцу ключевые проектные решения (в контрастном формате `А`/`Б`, если есть выбор) и дождаться согласования дизайна.

### 3. План задач и коммит спецификации
1. Сформировать `docs/specs/<spec>/tasks.md` с разбиением на волны, явными `_Boundary:_`, `_Depends:_`, `_Requirements:_` и синхронизацией затронутой документации внутри соответствующих задач реализации (см. `docs/steering/development.md`).
2. Обновить `spec.json` (`phase: "tasks-generated"`, `approvals.design.approved: true`, `approvals.tasks.generated: true`, `approvals.tasks.approved: true`, `ready_for_implementation: true`).
3. **Закоммитить спецификацию, мокап и `tasks.md` выборочным `git add <пути>` до начала реализации**, чтобы исполнители волн могли опираться на чистый коммит и отмечать `[x]` в `tasks.md`.

### 4. Реализация волнами и тихое ревью
1. **Последовательная задача** (одна активная задача в волне):
   - Исполнитель меняет только файлы в своей `_Boundary:_`.
   - Прогоняет `mise run task-check <затронутые пакеты>`.
   - Отмечает `- [x]` в `docs/specs/<spec>/tasks.md` и делает выборочный коммит только своих файлов.
2. **Параллельная волна в общем рабочем дереве (`shared`):**
   - Запускать параллельно только задачи с непересекающимися пакетами.
   - Исполнители параллельной волны **не редактируют `tasks.md` и не выполняют `git commit`** (исключает гонки на `tasks.md` и `.git/index.lock`).
   - После завершения волны координатор проверяет все пакеты, отмечает `[x]` в `tasks.md` и делает отдельные чистые коммиты по задачам.
3. **Тихое ревью и доработка:**
   - Координатор сам проверяет каждый завершённый коммит/дифф; текст ревью в чат пользователю не выводится.
   - Мелкие правки (1–3 строки) координатор вносит сам.
   - Для содержательных доработок задача возвращается **в тот же контекст/тред исполнителя**, который делал работу (без поднятия нового агента с нуля).

### 5. Финальная проверка, закрытие и ретроспектива
1. Выполнить `mise run check` и некешированный `mise exec -- go test -race -count=1 ./...` (и браузерный smoke-тест, если он входит в задачи).
2. Убедиться, что синхронизированы `docs/steering/` (`structure.md`, `tech.md`, `roadmap.md`), `docs/system/` (`context.md`, `data-model.md`, контракты) и `docs/specs/<spec>/brief.md` (`Current State`).
3. Обновить `docs/specs/<spec>/spec.json` (`phase: "implemented"`) и отметить `[x] <spec>` в `docs/steering/roadmap.md`; проверить чистоту `git status --short`.
4. В финальном ответе привести итог по коммитам/проверкам и короткую ретроспективу по трём вопросам из `AGENTS.md`.
