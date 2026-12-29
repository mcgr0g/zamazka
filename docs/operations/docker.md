# Контейнерное развёртывание и dev-доставка на NAS

Руководство описывает сборку образа `zamazka` на базе `ghcr.io/linuxserver/baseimage-alpine:3.23` (`s6-overlay` v3), настройку томов и прав доступа на NAS, работу за reverse proxy и быструю доставку dev-сборки по SSH без registry. Проектные решения зафиксированы в [ADR-004](../system/decisions/ADR-004-deployment-and-reverse-proxy.md), параметры конфигурации — в [configuration.md](configuration.md).

## Контракт образа

`Dockerfile` собирает статический бинарник `zamazka` (pure-Go SQLite без CGO) и укладывает его в `ghcr.io/linuxserver/baseimage-alpine:3.23` с установленными пакетами `ca-certificates`, `mkvtoolnix` и `tzdata`.

Основные переменные окружения:

| Переменная | Значение в образе | Назначение |
|---|---|---|
| `PUID` / `PGID` | задаётся пользователем (базовый образ) | UID/GID владельца файлов медиатеки и загрузок (должны совпадать с `qbittorrent` / `sonarr` / `radarr`) |
| `UMASK` | задаётся пользователем (рекомендуется `002`) | Маска прав для создаваемых медиафайлов и каталогов (вместе с default ACL на NAS) |
| `TZ` | задаётся пользователем (базовый образ) | Часовой пояс контейнера |
| `CONFIG_DIR` | `/config` | Каталог с пользовательским `config.toml` (только чтение для приложения) |
| `DATA_DIR` | `/data` | Каталог SQLite-истории `zamazka.db` (требуется запись) |
| `WEB_HOST` | `0.0.0.0` | Адрес прослушивания Web UI для работы в bridge-сети и за reverse proxy (допустим также `"*"`) |
| `WEB_PORT` | `20260` | Порт HTTP-сервера Web UI |
| `S6_SERVICES_GRACETIME` | `25000` | Время ожидания (в мс) штатного завершения сервиса `svc-zamazka` после `SIGTERM` перед принудительной остановкой |
| `S6_KILL_GRACETIME` | `5000` | Время ожидания (в мс) завершения оставшихся дочерних процессов в финальной фазе остановки контейнера |

Поведение `s6-overlay` (`docker/root/etc/s6-overlay/s6-rc.d/`):

- `init-zamazka-config` создаёт `${DATA_DIR}` и выполняет `lsiown -R abc:abc "${DATA_DIR}"` (при отсутствии `LSIO_NON_ROOT_USER` и `LSIO_READ_ONLY_FS`). Каталог `/media` намеренно не затрагивается.
- Владение `/config` и обработка `PUID`/`PGID`/`UMASK`/`TZ` выполняются штатными скриптами `linuxserver/baseimage-alpine`.
- `svc-zamazka` запускает `/usr/local/bin/zamazka` через `exec s6-setuidgid abc` (либо напрямую при заданном `LSIO_NON_ROOT_USER`), чтобы сигнал `SIGTERM` корректно доставлялся приложению для graceful shutdown.
- В `svc-zamazka/timeout-down` и `ENV S6_SERVICES_GRACETIME=25000` заложено окно до 25 секунд на штатную остановку HTTP-сервера, фоновых воркеров (`revision`, `redownload`, `animeprocessing`) и checkpoint SQLite WAL; в Docker Compose для согласованной остановки указывайте `stop_grace_period: 30s`.

## Тома и права доступа на NAS

- `/config` — конфигурация `config.toml` (независимый том).
- `/data` — база истории `zamazka.db` (независимый том).
- `/media` — общий том медиатеки и загрузок, смонтированный по **точно тому же пути**, что и внутри контейнера `qbittorrent` (например, `${ROOT}/media:/media`). `zamazka` не делает path-mapping и обращается к путям, которые возвращает API qBittorrent.

Файлы медиатеки (`.ignore`, постеры, `.nfo`, переупакованные MKV и копируемые `extras`) создаются с режимами `0o666` / `0o777` без принудительного `chmod`, поэтому при `UMASK=002` и `setgid` / POSIX default ACL на NAS они остаются доступны для Jellyfin и SMB. Приватные файлы (`zamazka.db`, логи, временные перекодированные субтитры) сохраняют права `0o750` / `0o600`.

## Холодный старт и проверка готовности (`/healthz`)

При одновременном запуске контейнеров на NAS `zamazka` выполняет короткий стартовый `retry/backoff` входа в qBittorrent (до 6 попыток, паузы `500ms`, `1s`, `2s`, `3s`, `4s`, общий бюджет `18s`) только для временных сетевых ошибок и таймаутов попытки. Ошибки аутентификации (`403` / неверный пароль / нет cookie), TLS и неверный тип адаптера не повторяются, чтобы не спровоцировать блокировку IP в qBittorrent. Если после исчерпания попыток qBittorrent недоступен, приложение стартует в режиме «Только Обзор» до перезапуска контейнера.

Для проверки готовности доступен лёгкий JSON-эндпоинт `<base>/healthz` (`GET` / `HEAD`, без обращений к qBittorrent, OpenSERP и БД, без раскрытия URL и детальных причин отказа):

- подключённый режим — `200 OK`: `{"status":"ok","mode":"connected","version":"..."}`;
- режим «Только Обзор» — `503 Service Unavailable`: `{"status":"degraded","mode":"overview_only","reason":"qbittorrent_failed","version":"..."}` (либо `"restricted"`).

Пример проверки для Docker Compose (подставьте ваш `WEB_BASE_PATH` и `WEB_PORT`):

```yaml
healthcheck:
  test: ["CMD-SHELL", "wget --spider -q http://127.0.0.1:${WEB_PORT:-20260}${WEB_BASE_PATH:-/zamazka}/healthz || exit 1"]
  interval: 30s
  timeout: 5s
  retries: 3
  start_period: 25s
```

## Пример Docker Compose (qBittorrent + OpenSERP + zamazka)

Пример разворачивает три сервиса в изолированной пользовательской bridge-сети `zamazka-net` и показывает все поддерживаемые переменные окружения `zamazka` (базовые переменные контейнера и все переопределения приложения поверх встроенного `config.toml`):

```yaml
services:
  qbittorrent:
    image: lscr.io/linuxserver/qbittorrent:latest
    container_name: qbittorrent
    restart: unless-stopped
    environment:
      PUID: "1000"
      PGID: "1000"
      TZ: "Europe/Moscow"
      UMASK: "002"
      WEBUI_PORT: "8080"
    volumes:
      - ./qbittorrent/config:/config
      - ./media:/media
    ports:
      - "8080:8080"
    networks:
      - zamazka-net

  openserp:
    # Проверенный релиз для внешнего поиска названий: v0.8.22 (API v2.2.0 / OpenAPI 3.0.3)
    image: karust/openserp:latest
    container_name: openserp
    restart: unless-stopped
    init: true
    shm_size: 2gb
    command: serve -l
    environment:
      OPENSERP_SERVER_HOST: "0.0.0.0"
      OPENSERP_SERVER_PORT: "7000"
    networks:
      - zamazka-net

  zamazka:
    image: ghcr.io/mcgr0g/zamazka:latest
    container_name: zamazka
    restart: unless-stopped
    stop_grace_period: 30s
    depends_on:
      - qbittorrent
      - openserp
    environment:
      # Переменные контейнера (linuxserver/baseimage-alpine + s6-overlay)
      PUID: "1000"
      PGID: "1000"
      UMASK: "002"
      TZ: "Europe/Moscow"
      S6_SERVICES_GRACETIME: "25000"
      S6_KILL_GRACETIME: "5000"

      # Пути конфигурации и SQLite-истории
      CONFIG_DIR: "/config"
      DATA_DIR: "/data"

      # Параметры Web UI
      WEB_HOST: "0.0.0.0"
      WEB_PORT: "20260"
      WEB_BASE_PATH: "/zamazka"

      # Подключение к qBittorrent (замените пароль в рабочей среде)
      QBIT_ADDRESS: "http://qbittorrent:8080"
      QBIT_SSL_IGNORE: "false"
      QBIT_USERNAME: "admin"
      QBIT_PASSWORD: "adminadmin" # значение по умолчанию из встроенного config.toml

      # Категории qBittorrent (до и после обогащения)
      QBIT_CATEGORY_SERIES_PENDING: "sonarr"
      QBIT_CATEGORY_SERIES_ENRICHED: "series"
      QBIT_CATEGORY_MOVIE_PENDING: "radarr"
      QBIT_CATEGORY_MOVIE_ENRICHED: "movie"
      QBIT_CATEGORY_ANIME_PENDING: "ani-raw"
      QBIT_CATEGORY_ANIME_ENRICHED: "ani-ready"

      # Обработка аниме
      ANIME_STRATEGY: "flat_rename" # "flat_rename" | "remux"
      ANIME_REMUX_TAG: "zamazano"

      # Опциональный внешний поиск названий через OpenSERP
      EXT_LOOKUP_ENABLED: "true"
      EXT_LOOKUP_PROVIDER: "openserp:mega" # openserp | openserp:mega | openserp:{google,yandex,baidu,bing,duck,ecosia}
      EXT_LOOKUP_ENDPOINT: "http://openserp:7000"
      EXT_LOOKUP_TIMEOUT: "25s"
      EXT_LOOKUP_LANGUAGE: "ru"
    volumes:
      - ./zamazka/config:/config:ro
      - ./zamazka/data:/data
      - ./media:/media # путь обязан совпадать с томом /media внутри qbittorrent
    ports:
      # Для работы за reverse proxy уберите публикацию порта наружу
      - "20260:20260"
    healthcheck:
      test: ["CMD-SHELL", "wget --spider -q http://127.0.0.1:${WEB_PORT:-20260}${WEB_BASE_PATH:-/zamazka}/healthz || exit 1"]
      interval: 30s
      timeout: 5s
      retries: 3
      start_period: 25s
    networks:
      - zamazka-net

networks:
  zamazka-net:
    driver: bridge
```

> **Что настраивается только через `/config/config.toml`:** `zamazka` может стартовать с этими переменными окружения поверх встроенной конфигурации по умолчанию даже без пользовательского файла `config.toml`. Параметры `redownload.strategy`, `redownload.scan_min`, `data.orphan_scan_min`, уровни логирования (`LOG_LEVEL_GLOBAL`, `LOG_FILE`, `LOG_LEVEL_<MODULE>`), расширения и пользовательские стратегии разбора (`[[*_parser.strategies]]`, `[anime_parser.extras]`) задаются только в `/config/config.toml` (шаблон генерируется командой `--example-config`, см. ниже).

## Работа в bridge-сети и за Traefik

- В образе задан `WEB_HOST=0.0.0.0`, поэтому сервис доступен из общей пользовательской bridge-сети Docker Compose по имени контейнера и порту `20260`.
- Reverse proxy (например, Traefik) должен проксировать запросы с сохранением настроенного префикса `web.base_path` (по умолчанию `/zamazka`).
- Собственная аутентификация в `zamazka` отсутствует; не публикуйте порт `20260` напрямую во внешнюю сеть без контроля доступа на reverse proxy.

## Чеклист безопасного тестирования рядом с рабочим qBittorrent

Перед запуском тестового контейнера против боевого экземпляра qBittorrent:

1. Создайте отдельные тестовые категории в qBittorrent (например, `ani-raw-test` / `ani-ready-test`, `sonarr-test` / `series-test`, `radarr-test` / `movie-test`) с собственными каталогами сохранения внутри `/media`.
2. Используйте отдельный каталог `test-data:/data` и отдельный `test-config/config.toml` (либо передайте категории, `ANIME_STRATEGY`, `ANIME_REMUX_TAG` и `WEB_BASE_PATH` напрямую через `environment:` без пользовательского `config.toml`).
3. В тестовом `config.toml` задайте `redownload.strategy = "manual"` и `data.orphan_scan_min = 0`, чтобы фоновые сканеры не трогали боевые раздачи.
4. Если в WebUI qBittorrent включён HTTPS, в `QBIT_ADDRESS` / `qbittorrent.address` необходимо указывать схему `https://` (а для самоподписанного сертификата или несовпадения имени хоста — дополнительно `QBIT_SSL_IGNORE=true`).

При генерации шаблона `config.toml` из образа обязательно переопределяйте `--entrypoint`, иначе базовый `/init` от LinuxServer.io выведет баннер и запустит фоновый сервис:

```bash
docker run --rm --entrypoint /usr/local/bin/zamazka zamazka:dev --example-config > config.toml
```

## Быстрая dev-доставка по SSH (без registry)

Для отладки на NAS образ доставляется напрямую по SSH через `scripts/docker-deploy.sh` и задачу `mise run docker-deploy`. Параметры задаются в локальном `mise.local.toml` (исключён из git):

```toml
[env]
DEPLOY_HOST = "my-nas"
DEPLOY_REMOTE_BUILD = "1"
DEPLOY_SUDO = "0"
```

Поддерживаемые переменные: `DEPLOY_HOST` (обязательна), `DEPLOY_REMOTE_BUILD` (`1`/`true`/`yes` — сборка прямо на сервере без локального Docker), `DEPLOY_SUDO` (`1`/`true`/`yes` — запускать `sudo docker` с `ssh -t`), `DEPLOY_TAG` (по умолчанию `zamazka:dev`), `DEPLOY_PLATFORM` (по умолчанию `linux/amd64`).

```bash
# Обычный запуск после создания mise.local.toml:
mise run docker-deploy

# Разовое переопределение (например, локальная сборка через Docker Desktop):
DEPLOY_REMOTE_BUILD=0 mise run docker-deploy
```

Локальная сборка без отправки:

- `mise run build-linux` — статический бинарник `./bin/zamazka-linux-amd64`;
- `mise run docker-build-dev` — локальный образ `zamazka:dev` для `linux/amd64`.
