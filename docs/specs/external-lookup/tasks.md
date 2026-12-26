# Implementation Plan

- [ ] 1. Базовые доменные контракты внешнего поиска
- [ ] 1.1 Определить доменные контракты внешнего поиска и sentinel-ошибки
  - Создать `internal/domain/external_lookup.go` с типами источников запроса (`title`, `files`, `folder`), статусов конфигурации (`disabled`, `misconfigured`, `ready`), кодов недонастроенности, DTO запросов/ответов провайдера, проверки доступности, входов адаптеров и результатов (многопольные входные структуры передавать по указателю `*T`), а также доменными sentinel-ошибками `ErrExternalLookup*`.
  - Подтвердить чистоту пакета и прохождение проверок `internal/domain`.
  - _Boundary: Domain (internal/domain)_
  - _Requirements: 1.1, 2.1, 2.2, 2.4, 4.3, 4.4, 5.1, 5.2_

- [ ] 2. Конфигурация, построитель запроса, адаптер OpenSERP и модель обзора
- [ ] 2.1 (P) Обновить конфигурацию: поле `language`, пять переменных `EXT_LOOKUP_*`, мягкая деградация и синхронизация документации
  - Добавить `language = ""` в секцию `[external_lookup]` встроенного `internal/infra/config/config.toml` (без раздувания комментариями) и поля `Language`, `Status`, `MisconfigReason` в `ExternalLookupConfig` (`internal/infra/config/config.go`, `load_error.go`), сохранив существующие поля для совместимости сборки смежных пакетов.
  - Поддержать ровно пять переопределений окружения (`EXT_LOOKUP_ENABLED`, `EXT_LOOKUP_PROVIDER`, `EXT_LOOKUP_ENDPOINT`, `EXT_LOOKUP_TIMEOUT`, `EXT_LOOKUP_LANGUAGE`); не добавлять `EXT_LOOKUP_API_KEY` и не изменять `mise.toml`.
  - Сохранить фатальность синтаксических ошибок TOML, неверных типов полей и не-bool `EXT_LOOKUP_ENABLED`, а неполную или семантически непригодную настройку включённого `[external_lookup]` (все 6 кодов `MisconfigReason`) переводить в `Status = misconfigured` без остановки запуска.
  - Обновить unit-тесты конфигурации и `--example-config` (`config_test.go`, `validation_test.go`, проверка отсутствия утечки `api_key`); синхронизировать `docs/specs/configuration/requirements.md`, `docs/operations/configuration.md` (включая удаление устаревшей пометки про нереализованный `orphan_scan_min`) и `.env.template`.
  - _Boundary: Config (internal/infra/config, config docs)_
  - _Depends: 1.1_
  - _Requirements: 2.1, 4.1, 4.2, 4.3, 4.4, 4.5_
- [ ] 2.2 (P) Реализовать фильтрацию основных видеофайлов и чистую сборку поискового запроса
  - Создать `internal/mediaparse/lookup_query.go` с `FilterPrimaryVideoPaths` поверх `newMediaClassifier` и `AnimeExtrasRules` (исключая немедийные файлы, шрифты, постеры, `extra`, `.nfo`, `.ignore` и внешние аудио/субтитровые дорожки) и `BuildExternalLookupQuery` для трёх источников (`title`, `files` — 1 файл / 2+ упорядоченное пересечение токенов / при `n >= 3` и пустом строгом пересечении фоллбэк на `>= ceil(n/2)`, `folder` с фоллбэком на `detectCommonRootFolder`) без дублирования стратегий парсера.
  - Покрыть `internal/mediaparse/lookup_query_test.go` все три источника, фильтрацию служебных и бонусных файлов, однофайловые и многофайловые кейсы.
  - _Boundary: Mediaparse (internal/mediaparse)_
  - _Depends: 1.1_
  - _Requirements: 1.2, 1.3, 1.5, 1.7, 1.8_
- [ ] 2.3 (P) Реализовать адаптер OpenSERP v2/v1 и проверку доступности `/health`
  - Создать `internal/infra/search/openserp.go` с `ParseProviderSpec` (`openserp`, `openserp:mega`, `openserp:{google,yandex,baidu,bing,duck,ecosia}`), `ValidateEndpointURL` (строго `http`/`https`, без `userinfo` и `#fragment`, `loopback`/LAN по умолчанию без отдельного флага) и `OpenSERPClient` с собственным `http.Transport` (стандартная проверка TLS без наследования `qbittorrent.ssl_ignore`).
  - Реализовать `Search`: подсказка типа контента (`фильм`/`сериал`/`аниме` для `ru` или пустого языка; `movie`/`series`/`anime` для `en`, если слово ещё отсутствует в запросе), `&lang=`, `limit=10`, лимит тела `2 MiB`, декодирование конверта v2 (`SearchEnvelope`/`MegaSearchEnvelope` + `knowledge_panel` из `serp_features`) и плоского массива v1, отсев рекламы, дедупликация до 8 вариантов, сохранение `Title` без обрезки и `Context` до 180 рун, маппинг `ErrorResponse` и HTTP-кодов в доменные sentinel-ошибки без утечки сырого тела.
  - Реализовать `CheckHealth` через `GET /health` (`healthy`/`degraded`/`unhealthy`, `engines[]`, совместимость с `200` без `engines`).
  - Подтвердить в `internal/infra/search/openserp_test.go` через `httptest.Server` все форматы ответов, 230-символьное название, лимит `2 MiB`, классы ошибок, `/health` и отклонение самоподписанного `httptest.NewTLSServer`.
  - _Boundary: Search Adapter (internal/infra/search)_
  - _Depends: 1.1_
  - _Requirements: 1.1, 2.2, 2.3, 2.4, 2.5, 4.2, 4.4, 4.5, 5.2_
- [ ] 2.4 (P) Расширить модель снимка состояния `environment.Info`
  - Добавить поля `ExternalLookupStatus`, `ExternalLookupMisconfigReason`, `ExternalLookupLanguage` в `internal/usecase/environment/info.go` (сохраняя прежние поля для совместимости сборки до волны 4) и покрыть изменения тестами в `internal/usecase/environment/info_test.go`.
  - _Boundary: Environment Snapshot (internal/usecase/environment)_
  - _Depends: 1.1_
  - _Requirements: 4.5, 5.1_

- [ ] 3. Прикладной сервис внешнего поиска и адаптеры точки запуска
- [ ] 3.1 (P) Реализовать прикладной сервис внешнего поиска
  - Создать `internal/usecase/externallookup/interface.go` (минимальные потребительские интерфейсы `Provider`, `TorrentLookupReader`, `PostActionLookupReader` без импорта `internal/infra/*`) и `service.go` (`ConfigState`, `CheckHealth` без сетевого вызова при `disabled`/`misconfigured`, `LookupForAnalysis` с проверкой наличия торрента и поддержкой незавершённых загрузок до обращения к провайдеру, `LookupForPostAction` с проверкой незаблокированности записи и сборкой запроса строго по неизменным исходным именам видеофайлов из истории, включая `remux`, с возвратом фактически использованного запроса).
  - Покрыть `internal/usecase/externallookup/service_test.go` все сценарии, блокировки, изоляцию ошибок и работу под `-race`.
  - _Boundary: External Lookup Service (internal/usecase/externallookup)_
  - _Depends: 1.1, 2.2_
  - _Requirements: 1.1, 1.2, 1.3, 1.5, 1.7, 1.8, 1.9, 1.10, 2.1, 2.3, 2.4, 2.5, 2.6, 4.2, 5.2_
- [ ] 3.2 (P) Реализовать адаптеры чтения qBittorrent и пост-действий и обновить сборку снимка обзора
  - Создать `cmd/zamazka/external_lookup_adapter.go`: read-only `qbExternalLookupAdapter` (`GetDownload` + `GetFiles`, включая незавершённые загрузки) с классификацией ошибок в `ErrAnalysisDownloadNotFound` / `ErrAnalysisQBittorrentUnavailable` / `ErrAnalysisQBittorrentRejected` и `postActionLookupAdapter` поверх `postactions.Service.LoadEditForm`.
  - Обновить `cmd/zamazka/welcome_info.go` для передачи `ExternalLookupStatus`, `ExternalLookupMisconfigReason`, `ExternalLookupLanguage` без раскрытия `api_key`.
  - Покрыть unit-тестами `cmd/zamazka/external_lookup_adapter_test.go` и `cmd/zamazka/welcome_info_test.go`.
  - _Boundary: Cmd Adapters & Welcome Info (cmd/zamazka/external_lookup_adapter*, welcome_info*)_
  - _Depends: 1.1, 2.1, 2.4_
  - _Requirements: 1.8, 1.9, 2.6, 4.5, 5.1_

- [ ] 4. Серверный Web UI: «Обзор», 4 формы редактирования и экран выбора названия
- [ ] 4.1 Обновить экран «Обзор» и добавить проверку `POST /external-lookup/check`
  - Объявить потребительский интерфейс `ExternalLookupService` и поле `ExternalLookup` в `web.Dependencies` (`internal/web/handler.go`); зарегистрировать `POST /external-lookup/check` рядом с `GET /` с `CrossOriginProtection` (доступно и в полном режиме, и в `OverviewOnly`).
  - Обновить `internal/web/welcome.go` и `internal/web/templates/welcome.html`: отображение `Выключен` / `Недонастроен` (с безопасным русскоязычным пояснением причины) / `Настроен` (провайдер, безопасный адрес, язык при наличии), форма с кнопкой «Проверить» и баннером результата проверки без автозапросов при `GET /`.
  - Синхронизировать `docs/specs/welcome/requirements.md` и подтвердить HTTP-, DOM- и CSRF-тестами в `internal/web/welcome_test.go` и `internal/web/overview_only_test.go`.
  - _Boundary: Web UI Overview (internal/web/handler.go, welcome*, overview_only_test.go, welcome requirements)_
  - _Depends: 2.4, 3.1_
  - _Requirements: 1.4, 2.1, 4.3, 4.5, 5.1, 5.2, 5.3_
- [ ] 4.2 Реализовать вложенный экран выбора названия, нижние блоки запуска на 4 формах и перенос правок без JS
  - Зарегистрировать `POST /analysis/lookup` и `POST /history/{type}/{id}/edit/lookup` в `scenarioRoutes()` (`internal/web/handler.go`) с `useCSRF: true` и подтвердить паритет `OverviewOnly` (`503`) в `TestOverviewOnlyRouteParity` (`internal/web/overview_only_test.go`).
  - Добавить в нижнюю зону действий всех четырёх форм (`movie_analysis.html`, `series_analysis.html`, `anime_analysis.html`, `post_action_edit.html`) за разделителем под «Пересчитать» / «Пересчитать предпросмотр» компактный блок внешнего поиска с переключателем из 3 источников (по умолчанию «из поля названия» при непустом `Title`), кнопкой `formaction` «Найти во внешнем поиске» при `ready` и статусной карточкой при `disabled`/`misconfigured`.
  - Создать `internal/web/templates/external_lookup.html` по согласованному мокапу: «‹ Назад», строка «Искали по: …» со сменой источника и «Искать снова», полноширинные радиокарточки без обрезки `…` и со свободным переносом строк, нижние кнопки «Подставить выбранное» и «Оставить прежнее», состояния пустой выдачи / ошибки / `bot challenge` / недонастроенности.
  - Реализовать `internal/web/external_lookup.go`: `collectPreservedFormFields`, скрытое поле `selected_strategy` в анализе аниме и обработку `lookup_return=1` при пустом `pattern` в `movie_analysis.go`, `series_analysis.go`, `anime_analysis.go` (перевыполнение авто-анализа с наложением выбранного названия и всех сохранённых правок без ложного `ErrAnalysisEmptyPattern`), а также интеграцию с `post_actions.go` с сохранением `HistoryRevision`.
  - Подтвердить HTTP-, DOM- и CSRF-тестами (`goquery`) в `internal/web/external_lookup_test.go` все 4 формы, 230-символьное название, сохранение несохранённых правок и `HistoryRevision`, отказ, ошибки, запрет автозапросов и паритет `OverviewOnly`.
  - _Boundary: Web UI Lookup & Forms (internal/web)_
  - _Depends: 4.1_
  - _Requirements: 1.1, 1.2, 1.4, 1.5, 1.6, 1.7, 1.8, 1.9, 1.10, 2.1, 2.2, 2.3, 2.4, 2.5, 3.1, 3.2, 3.3, 3.4, 3.5, 3.6, 5.3_

- [ ] 5. Сборка приложения, сквозная проверка и закрытие спецификации
- [ ] 5.1 Подключить `OpenSERPClient` и `externallookup.Service` в точке запуска приложения
  - В `cmd/zamazka/main.go` собрать `search.NewOpenSERPClient` (при `Status == ready`) и `externallookup.NewService`; передавать `ExternalLookup` в `web.Dependencies` как в режиме `OverviewOnly` (для кнопки «Проверить» на «Обзоре», без адаптера qBittorrent/postactions), так и в полном `runConnected` (с `qbExternalLookupAdapter` и `postActionLookupAdapter`).
  - Подтвердить в `cmd/zamazka/main_test.go` отсутствие падения при недонастроенном `[external_lookup]` и доступность проверки в `OverviewOnly` при `503` на сценарных маршрутах.
  - _Boundary: Composition Root (cmd/zamazka/main*)_
  - _Depends: 2.1, 2.3, 3.1, 3.2, 4.1, 4.2_
  - _Requirements: 1.1, 4.3, 5.2, 5.3_
- [ ] 5.2 Добавить сквозной браузерный smoke-тест и синхронизировать проектную документацию
  - Реализовать `cmd/zamazka/external_lookup_browser_test.go` (`TestExternalLookupBuiltBinaryBrowserSmoke` под `ZAMAZKA_BROWSER_TEST=1`) с fake OpenSERP `httptest.Server`: «Обзор → Проверить», переход из анализа на экран выбора с 230-символьным названием, радиовыбор и подтверждение с возвратом в форму без мутации qBittorrent/истории и без внешних запросов браузера.
  - Синхронизировать `Current State` в `docs/specs/external-lookup/brief.md`, `docs/steering/structure.md`, `docs/steering/tech.md`, `docs/system/context.md`, отметить `[x] external-lookup` в `docs/steering/roadmap.md`, перевести `docs/specs/external-lookup/spec.json` в `phase: "implemented"`, прогнать `mise run check` и некешированный `mise exec -- go test -race -count=1 ./...`.
  - _Boundary: Integration & Verification_
  - _Depends: 5.1_
  - _Requirements: 1.1, 1.4, 1.10, 2.2, 2.5, 3.1, 3.2, 3.4, 3.6, 5.2_

## Implementation Notes

*(заполняется по ходу реализации)*
