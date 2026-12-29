# Среда разработки и инструменты

Практическое руководство по подготовке локальной среды разработки `zamazka`, установке внешних утилит и запуску проверок. Версии стека и полный перечень задач `mise` зафиксированы в [tech.md](../steering/tech.md), правила и уровни тестирования — в [testing.md](../steering/testing.md).

## Инструменты разработки (`mise`)

Проект использует [mise](https://mise.jdx.dev/installing-mise.html) для управления версией Go и инструментами из `mise.toml`.

Первичная настройка в корне репозитория:

```bash
mise install
go mod tidy
```

Основные команды разработки (см. `mise.toml`):

- `mise run lint` — запуск `golangci-lint run ./...`;
- `mise run test` — запуск всех тестов с детектором гонок (`go test -v -race ./...`);
- `mise run build` — сборка `./cmd/zamazka` в `./bin/zamazka` с подстановкой `APP_VERSION` в `main.appVersion`;
- `mise run build-linux` — статическая кросс-сборка под Linux `amd64` в `./bin/zamazka-linux-amd64`;
- `mise run docker-build-dev` — локальная сборка dev Docker-образа `zamazka:dev` (`linux/amd64`);
- `mise run docker-deploy` — доставка dev-образа на удалённый хост по SSH по параметрам `mise.local.toml` / `DEPLOY_*` (подробнее в [docker.md](docker.md));
- `mise run runb` — запуск собранного `./bin/zamazka`;
- `mise run rung` — запуск `./cmd/zamazka` через `go run`.

## Внешняя утилита переупаковки (`mkvtoolnix`)

Для переупаковки аниме (`remux`) приложение вызывает внешнюю утилиту `mkvmerge` из пакета `mkvtoolnix`, доступную в `PATH` (обоснование выбора `mkvmerge` вместо FFmpeg — в [tech.md](../steering/tech.md)).

Установка по операционным системам:

- **macOS:** `brew install mkvtoolnix`
- **Alpine Linux:** `apk add --no-cache mkvtoolnix`
- **Debian / Ubuntu:** `sudo apt install mkvtoolnix`

Проверка доступности: `mkvmerge --version`.

## Линтеры и git hooks

В репозитории настроены `.golangci.yml` (формат v2, включая `gofmt` и `goimports`) и `.pre-commit-config.yaml`:

- Интеграция `golangci-lint` с редакторами описана в [официальной документации](https://golangci-lint.run/docs/welcome/integrations/).
- Установка и ручной прогон git hooks:

```bash
pre-commit install
pre-commit run --all-files
```

## Расширенные локальные проверки

Быстрый прогон `mise run test` не требует Docker и браузера. Дополнительные изолированные проверки бинарника включаются явными переменными окружения (подробнее в [testing.md](../steering/testing.md)):

- `ZAMAZKA_ISOLATED_TEST=1` — проверка запуска собранного бинарника в изолированном Docker-контейнере (`--network none`);
- `ZAMAZKA_BROWSER_TEST=1` — smoke-проверка Web UI в чистом профиле Chrome/Chromium через `chromedp` (добавление `ZAMAZKA_BROWSER_HEADED=1` открывает окно браузера для визуальной отладки).

## SDD-скиллы (`cc-sdd`)

Скиллы спецификаций `.agents/skills/kiro-*` основаны на шаблонах [cc-sdd](https://github.com/gotalab/cc-sdd).

Для проверки расхождений с ванильной версией и безопасного обновления:

1. Развернуть актуальную версию `cc-sdd` во временный каталог (вне репозитория) и сравнить `.agents/skills/` с эталоном через `diff -ru <tmp>/.agents/skills .agents/skills`.
2. При обновлении сохранять проектные правила и перекрытия, описанные в [AGENTS.md](../../AGENTS.md) и [development.md](../steering/development.md) (обязательные проверки `mise run task-check` / `mise run check`, синхронизация `Current State` и `docs/system/`, правила мокапов и ретроспективы).
