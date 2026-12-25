# Технический спринт: доработки `configuration`, `first-run` и `welcome`

Рабочая очередь исправлений по итогам ревью спецификаций, системных контрактов, эксплуатационной документации и реализации контуров `configuration`, `first-run` и `welcome` (по аналогии с закрытыми `tech-sprint-series-apply.md` и `tech-sprint-movie-downloads.md`). Не заменяет основной `roadmap.md` и не вводит крупные новые возможности — после закрытия всех пунктов файл можно удалить или сжать в `Implementation Notes`.

## Порядок работы

- Пункты проходятся **строго последовательно**, по одному пункту в чистой сессии:
  1. короткое уточнение затронутой спецификации / системного контракта (где отмечено);
  2. реализация и тесты;
  3. `mise run task-check <пакет>...` (и `mise run check` перед коммитом);
  4. независимое ревью по `git diff` и чек-листу пункта;
  5. выборочный коммит и отметка `[x]` в этом файле.

## Задачи спринта

- [x] **T1 (P1, баг / безопасность). Перенести валидацию `web.port` и `web.base_path` в `config.Load()` и запретить `{}` в `normalizeBasePath`**
  - *Затронуто:* `docs/specs/configuration/design.md`, `docs/specs/welcome/design.md`, `internal/infra/config`, `internal/web/handler.go`, `cmd/zamazka/web.go`, `cmd/zamazka/main.go`.
  - *Проблема:*
    - `normalizeBasePath` в `internal/web/handler.go` не запрещает фигурные скобки `{` и `}`, которые в Go 1.22+ `http.ServeMux` задают wildcard-сегменты: значения `"/app{"`, `"/app/{$}"` или `"/{id}"` (при подключённом `History`) вызывают **панику** `mux.HandleFunc` вместо ошибки запуска, а `"/{app}"` тихо превращает префикс в wildcard для любого односегментного пути;
    - `web.port` (`1..65535`) и `web.base_path` не валидируются в `config.Load()`. При невалидном порте (включая `WEB_PORT=0`/`99999` или пропущенный `[web]`) или невалидном `base_path` приложение успевает создать лог-файл, открыть и смигрировать `zamazka.db`, выполнить сетевой `Login` в qBittorrent и запустить мутирующие `RecoverStaleProcessing` / `RecoverRemuxFinalizations`, и только потом падает в `runWebServer` без `*config.LoadError` и подсказок по исправлению.
  - *Решение:* вынести/применить единую валидацию `base_path` (запретив `{`, `}`, `*`, `"`, `<`, `>`, не-ASCII или ограничив сегменты допустимыми RFC 3986 pchar) и диапазона `1 <= web.port <= 65535` в `config.Config.validate` (с сохранением `Source: "WEB_PORT"`, если порт задан через ENV); обновить фикстуру `sources_test.go` (`base_path = "configured"`) и добавить негативные тесты на `{}` в `TestNewHandlerBasePathValidation`.

- [x] **T2 (P1, безопасность / баг). Исправить `Origin`/`Referer` и валидацию `qbittorrent.address`, пересмотреть дефолт `ssl_ignore`**
  - *Затронуто:* `docs/specs/configuration/brief.md`, `docs/specs/configuration/requirements.md`, `internal/infra/config`, `internal/infra/qbittorrent/v3/client.go`.
  - *Проблема:*
    - `v3.client.doRequest` передаёт сырой `c.config.Address` в заголовки `Origin` и `Referer`: при адресе с path-префиксом (`http://nas.local/qbit`) нарушается RFC 6454 (риск HTTP 403 от CSRF-проверки qBittorrent 5 / reverse proxy), а при userinfo в URL (`http://user:pass@nas.local:8080`) учётные данные утекают в открытые заголовки; кроме того, `v3.New` мутирует переданный `cfg.Address`, срезает лишь один хвостовой `/` (`TrimSuffix`) и паникует при `logger == nil`;
    - `config.Config.validate` не проверяет `qbittorrent.address` через `url.Parse` (схема `http`/`https`, непустой `Hostname()`, запрет `User`/query/fragment), пропускает whitespace-only для `data.dir` и `qbittorrent.username`, а при ошибке ENV-переопределения указывает источником файл `config.toml`;
    - во встроенном `internal/infra/config/config.toml` задано `ssl_ignore = true` без ENV-переопределения — в рекомендованном контейнерном сценарии (встроенный конфиг + `QBIT_ADDRESS=https://...`) проверка TLS молча отключена.
  - *Решение:* валидировать `qbittorrent.address` и non-whitespace поля в `config.Load()` с корректным источником ENV vs файл; в `v3.New` не мутировать входной `*cfg`, использовать `strings.TrimRight`, защититься от `logger == nil`, формировать `Origin` строго как `scheme://host`, а `Referer` без `User`; сменить встроенный дефолт на `ssl_ignore = false` и добавить опциональное переопределение `QBIT_SSL_IGNORE` (с отражением в `.env.template` и документации).

- [x] **T3 (P1, баг / пробел в дизайне). Усилить валидацию настроек qBittorrent, категорий, парсеров и типизации TOML**
  - *Затронуто:* `docs/specs/configuration/requirements.md`, `docs/specs/configuration/design.md`, `internal/infra/config`, `internal/infra/qbittorrent/v3/client.go`.
  - *Проблема:*
    - `qbittorrent.timeout <= 0` и `retry_delay <= 0` принимаются валидацией, а `v3.New` создаёт голый `&http.Transport{}` вместо клона `http.DefaultTransport` — при `timeout <= 0` запросы после стартового `Login` (включая `RecoverRemuxFinalizations`) могут зависать бесконечно, а `retry_delay <= 0` даёт busy-retry;
    - пропущенный `qbittorrent.api_version` во внешнем `config.toml` не валидируется и не имеет дефолта (`""` → отказ адаптера на старте и переход в «Только Обзор»);
    - категории `category_*_pending` / `category_*_enriched` не проверяются на пустоту, пробелы, совпадение `pending == enriched` и пересечение `pending` между типами контента;
    - `unmarshalConfig` использует `WeaklyTypedInput: true` (по умолчанию в Viper), из-за чего `web.port = true` или `qbittorrent.password = 12345` декодируются молча, тогда как `decodeString` проверяет тип строго;
    - `name_parser.extensions.video = ["", " ", "."]` и стратегии с пустыми паттернами проходят валидацию, делая парсер неработоспособным.
  - *Решение:* требовать `qbittorrent.timeout > 0`, `retry_delay >= 0` (или `> 0`), валидные непересекающиеся категории, явную валидацию или дефолт `"v3"` для `api_version`, хотя бы одно непустое нормализованное видеорасширение и непустые паттерны стратегий; включить `decoder.WeaklyTypedInput = false`; в `v3.New` клонировать `http.DefaultTransport` и задавать безопасный фолбек таймаута при `<= 0`.

- [x] **T4 (P1, баг / краевой случай). Починить загрузку миграций SQLite и инициализацию `internal/infra/db`**
  - *Затронуто:* `internal/infra/db/migrations.go`, `internal/infra/db/db.go`, `cmd/zamazka/main.go`.
  - *Проблема:*
    - `applyMigrationsFrom` использует `filepath.Join("migrations", ...)` вместо `path.Join` (нарушение контракта `io/fs.FS` → падение на Windows), игнорирует ошибку `strconv.Atoi` (некорректно названный файл получает `version == 0` и молча пропускается) и полагается на лексикографический порядок `fs.ReadDir` вместо числовой сортировки версий (`10_` применится раньше `2_`);
    - в `db.New` не задаётся `PRAGMA busy_timeout` (дефолт `0` → мгновенный `SQLITE_BUSY` при кратковременной внешней блокировке), `SetMaxOpenConns(1)` / `SetMaxIdleConns(1)` вызываются **после** `initializeDB`, а `db.New` и `applyMigrationsFrom` используют `context.Background()` без проброса `ctx` и без таймаута на миграции.
  - *Решение:* перейти на `path.Join`, проверять `strconv.Atoi`, требовать `version > 0` и уникальность версий, сортировать миграции по числовому `version`; пробросить `ctx` в `db.New(ctx, ...)` и `applyMigrationsFrom` (с проверкой `ctx.Err()` до `db.New` и таймаутом на миграции), выставлять `SetMaxOpenConns(1)` / `SetMaxIdleConns(1)` до `initializeDB` и задавать `busy_timeout` (например, `5000` мс).

- [x] **T5 (P1, баг / краевой случай). Устранить гонку `sharedWriter` в `internal/logger` и логировать фатальные ошибки старта в `LOG_FILE`**
  - *Затронуто:* `internal/logger/logger.go`, `internal/infra/config/config.go`, `cmd/zamazka/main.go`.
  - *Проблема:*
    - `sharedWriter` пишется в `Init` и читается в `New` без блокировки `mu`, а до первого успешного `Init` равен `nil` (паника при записи); к тому же `Init` мутирует `globalLevel`/`levelVars`/`moduleLevels` до попытки открыть файл лога;
    - `decodeLoggingConfig` при ключе `LOG_LEVEL_` добавляет пустое имя модуля `""` в `ModuleLevels`;
    - в `run()` фатальные ошибки после `logger.Init` (`db.New`, `RecoverStaleProcessing`, `RecoverRemuxFinalizations`, `runWebServer`) возвращаются без записи в `appLogger` до закрытия `logCloser` — при запуске с `LOG_FILE` причина падения не попадает в лог-файл.
  - *Решение:* инициализировать `sharedWriter = os.Stdout`, защитить его мьютексом `mu`, открывать файл лога до обновления глобального состояния; фильтровать `module == ""` в `decodeLoggingConfig`; логировать фатальные ошибки в `appLogger.Error` перед выходом из `run()`.

- [x] **T6 (P1, баг / гигиена). Отклонять неизвестные CLI-аргументы, удалить мёртвую секцию `[log]` и сохранить комментарии в `--example-config`**
  - *Затронуто:* `cmd/zamazka/main.go`, `internal/infra/config/config.toml`, `internal/infra/config/config.go`, `internal/infra/config/example.go`.
  - *Проблема:*
    - `runCommand` проверяет только `len(args) == 1 && args[0] == "--example-config"`, а любые другие аргументы (`--help`, `-h`, `--version`, опечатка `--example-confg`) молча игнорирует и запускает сервер с БД, qBittorrent и recovery;
    - во встроенном `config.toml` присутствует мёртвая секция `[log]\nlevel = "debug"`, а в `QBittorrentConfig` — мёртвые поля `LogLevelGlobal`/`LogFile`;
    - `WriteExample` пересобирает TOML через `viper.WriteConfigTo`, теряя все комментарии и порядок разделов исходного `config.toml`.
  - *Решение:* обрабатывать `--example-config` и `--help`/`-h`, а на неизвестные флаги/аргументы возвращать ошибку usage до запуска `run(ctx)`; удалить `[log]` из `config.toml` и мёртвые поля из `QBittorrentConfig`; формировать вывод `WriteExample` на основе исходного текста `defaultConfigFile` с подстановкой `CHANGE_ME` / пустого `api_key` и проверкой результата через `decodeTOML`.

- [ ] **T7 (P1, баг). Починить браузерный smoke-тест `TestWelcomeBuiltBinaryBrowserSmoke` после внедрения `CategoryPathsReader` (`W1`)**
  - *Затронуто:* `cmd/zamazka/welcome_browser_test.go`.
  - *Проблема:* после подключения `CategoryPaths` в `cmd/zamazka/main.go` открытие `GET /custom-prefix/` выполняет `GET /api/v2/torrents/categories`, однако `qbStub` в подтесте успешного входа разрешает только `POST /api/v2/auth/login` и падает с `unexpected qBittorrent request`. Браузерная проверка путей категорий из `welcome/design.md` не реализована.
  - *Решение:* поддержать `GET /api/v2/torrents/categories` в `qbStub` для успешного входа, проверить отображение путей сохранения категорий в DOM (и «не получено» + 0 запросов категорий при отказе входа).

- [ ] **T8 (P1, эксплуатация / безопасность). Задать таймауты `http.Server`, HTTP-заголовки безопасности и кэширование `bulma.min.css`**
  - *Затронуто:* `cmd/zamazka/web.go`, `internal/web/handler.go`, `internal/web/assets.go`, `internal/web/welcome_test.go`, `internal/web/assets_test.go`.
  - *Проблема:*
    - на `http.Server` задан только `ReadHeaderTimeout` (`IdleTimeout` и `ReadTimeout` равны `0` — висящие keep-alive соединения за reverse proxy и медленные `POST`);
    - `writeHTMLResponse` не выставляет `Content-Security-Policy`, `X-Frame-Options: DENY`, `Referrer-Policy: same-origin` и `Cache-Control: no-store`;
    - встроенный `bulma.min.css` (662 КБ) раздаётся без `ETag`/`If-None-Match` и `Cache-Control`, перезагружаясь при каждом переходе между экранами.
  - *Решение:* задать `IdleTimeout` и `ReadTimeout` в `serveWebServer`; добавить заголовки безопасности и `Cache-Control: no-store` в `writeHTMLResponse`; добавить вычисляемый один раз `ETag`, поддержку `304 Not Modified` и `Cache-Control` в `handleCSS`.

- [ ] **T9 (P2, краевые случаи). Устранить мелкие краевые случаи веб-слоя, `mkvmerge` и `Login`**
  - *Затронуто:* `internal/web/handler.go`, `internal/web/welcome.go`, `internal/infra/remuxer/mkvmerge.go`, `internal/infra/qbittorrent/v3/auth.go`.
  - *Проблема:*
    - в `registerOverviewOnlyRoutes` вручную продублирован список из 23 маршрутов — при добавлении новых экранов легко забыть маршрут и получить `404` вместо `503`;
    - `HEAD /` не вызывает `CategoryPathsReader`, но `writeHTMLResponse` выставляет `Content-Length` от урезанного HTML (расходится с `GET /`);
    - `welcome.go` проверяет `Version`, `AnimeRemuxTag` и `ExternalLookupProvider` на `!= ""` без `strings.TrimSpace`;
    - в `runMKVMergeCommand` не задан `cmd.WaitDelay`, из-за чего при задержке закрытия пайпов `waitAnimeProcessing` (5с) может выйти по таймауту до остановки воркера, закрыв SQLite под активной задачей;
    - `v3.client.Login` закрывает `resp.Body` без дренирования, мешая переиспользованию keep-alive соединения.
  - *Решение:* добавить единый реестр маршрутов или тест-инвариант паритета обычного и overview-only режимов; не выставлять неточный `Content-Length` для `HEAD /`; применить `strings.TrimSpace` в `nonEmptyOr` и `HasExternalLookupProvider`; задать `cmd.WaitDelay` в `runMKVMergeCommand`; дренировать `resp.Body` через `io.LimitReader` перед `Close()` в `Login`.

- [x] **T10 (P2, тесты). Закрыть пробелы в тестовом покрытии `first-run` и `db`**
  - *Затронуто:* `internal/infra/db/db_test.go`, `cmd/zamazka/startup_lifecycle_test.go`, `cmd/zamazka/main_test.go`.
  - *Задачи:*
    - добавить тесты `db.New` на повреждённый (не-SQLite) файл `zamazka.db` и на read-only файл `zamazka.db` (`0400`) внутри доступного для записи каталога;
    - добавить тесты `applyMigrationsFrom` на множественные миграции (`001_`, `002_`, `010_`), дубликаты и невалидное имя файла;
    - добавить прямой тест `runMain()` на код возврата `1` при ошибке конфига/БД;
    - добавить тест отказа `RecoverStaleProcessing` / `RecoverRemuxFinalizations` на старте `run(ctx)` с проверкой, что Web UI не запускается.

- [ ] **T11 (P2, документация). Синхронизировать спецификации `configuration`, `first-run`, `welcome` и эксплуатационную документацию**
  - *Затронуто:* `docs/operations/configuration.md`, `docs/specs/configuration/{brief,requirements}.md`, `docs/specs/first-run/{brief,design}.md`, `docs/specs/welcome/{brief,design,tasks}.md`, `docs/system/context.md`, `docs/steering/tech.md`.
  - *Задачи:*
    - `docs/operations/configuration.md`: устранить прямое противоречие по `external_lookup.timeout` при `enabled = false`, явно указать требование размещения `LOG_*` до первого `[table]`, обновить устаревшее описание «только read-only экран `welcome`»;
    - `docs/specs/configuration/`: исправить `flat-rename` → `flat_rename` в `requirements.md` (Req 5) и актуализировать `brief.md` (`Existing Spec Touchpoints`);
    - `docs/specs/first-run/` и `docs/system/context.md`: актуализировать `Current State` и `design.md` (полный Web UI, режим `OverviewOnly`, `RecoverRemuxFinalizations`, `processinghistory`, убрать устаревшие ссылки на `MKVMergeRunner.Execute` и `processor/anime_pipeline_test.go`);
    - `docs/specs/welcome/`: убрать устаревший `AnimeTargetDir` и несуществующие `NewWelcomeHandler` / `NewWelcomeHandlerWithLogger` в `brief.md` и `design.md`, отразить `NewHandler`, режим `OverviewOnly` и задачу `W1` в `tasks.md`;
    - `docs/steering/tech.md`: согласовать описание `.env.template` с фактическим наличием тестового `QBIT_PASSWORD='adminadmin'`.
