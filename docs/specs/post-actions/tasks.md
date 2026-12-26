# План реализации: post-actions

- [x] 1. Основа: доменные контракты и хранилище истории в SQLite
- [x] 1.1 Определить доменные контракты действий после обогащения и расширить `domain.Anime`
  - Создать `internal/domain/post_actions.go` с доменными типами контекста карточки (`PostActionCardState`), формы и предпросмотра правки (`PostActionEditView`, `PostActionRenameRequest`, `PostActionPlannedRename`), исходов операций (`PostActionRenameOutcome`, `PostActionStep`, `PostActionPosterOutcome`, `PostActionNFOOutcome`), структур `PostActionPosterRequest`, `PostActionNFORequest`, `EpisodeNFO`, `DownloadedPoster`, `PostActionFileMove`, `PostActionMovedFile`, `PostActionDirCleanupResult`, `PostActionTorrentView`, `PostActionRecord`, `PostActionDBUpdate` и sentinel-ошибок сценариев (многопольные структуры передавать в контрактах по указателю `*T` по правилам `development.md`).
  - Добавить поле `PosterURL string` в `domain.Anime` (`internal/domain/entity.go`) и опциональное поле `MovieVersion string` в `domain.EnrichmentFact` (`internal/domain/processing_history.go`).
  - Наблюдаемый результат: пакет `internal/domain` компилируется без внешних зависимостей, а `mise run task-check ./internal/domain` проходит без ошибок.
  - _Boundary: Domain Contracts_
  - _Requirements: 1.1, 1.2, 1.3, 1.4, 2.1, 2.2, 2.3, 2.4, 2.5, 3.1, 3.2, 3.3, 3.4, 3.5, 4.1, 4.2, 4.3, 4.4, 5.1, 5.2, 5.3, 5.4, 5.5_

- [x] 1.2 Обновить стартовую схему SQLite, репозиторий пост-действий и модель данных
  - В `internal/infra/db/migrations/001_init.up.sql` добавить колонку `poster_url TEXT NOT NULL DEFAULT ''` в таблицу `anime` и синхронизировать `docs/system/data-model.md`.
  - В `internal/infra/db/repository.go` и `internal/infra/db/processing_history.go` поддержать чтение и запись `anime.poster_url`.
  - Создать `internal/infra/db/post_actions.go`: реализовать `GetCompletedForPostActions` (чтение завершённого агрегата с `CustomPattern`, `PosterURL`, `Year`/`Season`, `PlanJSON`, `SavePath`, `TargetPath`, `Mode`), `UpdateCompletedPostActions` (транзакционная сверка и смена `history_revision`, обновление метаданных, сводки, факта, дельты `external_files` и контрольных точек `anime_remux_episodes` для `remux` без перезаписи `plan_json` и `plan_digest`) и `ListForeignExternalPaths`.
  - Наблюдаемый результат: модульные и интеграционные тесты `internal/infra/db/post_actions_test.go` подтверждают стартовую схему, атомарность обновления для `kino`/`serial`/`anime`, отказ при устаревшей ревизии, неизменность `plan_json`/`SourceName`, обновление `external_files` и `anime_remux_episodes`; `docs/system/data-model.md` синхронизирован; `mise run task-check ./internal/infra/db` проходит без ошибок.
  - _Boundary: History Repository Extension_
  - _Depends: 1.1_
  - _Requirements: 2.2, 3.3, 3.4, 4.4, 5.3, 5.4_

- [x] 2. Независимые адаптеры, согласование очистки remux и прикладной сервис
- [x] 2.1 (P) Реализовать SSRF-безопасный загрузчик постеров `internal/infra/posterfetch`
  - Создать `internal/infra/posterfetch/fetcher.go`: валидация URL (строго `http`/`https`, непустой хост, запрет `UserInfo` и управляющих символов), отдельный `http.Client` со стандартной проверкой TLS (без `qbittorrent.ssl_ignore`), таймаут `15s`, до `5` редиректов с повторной валидацией на каждом шаге и собственный `DialContext`, блокирующий не-глобальные IP (loopback, private, link-local, multicast, unspecified, CGNAT `100.64.0.0/10`) прямо на этапе подключения; предусмотреть явную тестовую опцию разрешения loopback только для тестов.
  - Ограничить чтение тела ответа `10 MiB` и проверять фактическое содержимое изображения (`JPEG` через `image/jpeg.DecodeConfig`, `PNG` через `image/png.DecodeConfig`, `WebP` через `http.DetectContentType` и проверку заголовка `RIFF....WEBP` + `VP8`/`VP8L`/`VP8X`), без конвертации формата.
  - Наблюдаемый результат: тесты `internal/infra/posterfetch/fetcher_test.go` покрывают невалидные схемы/`UserInfo`, блокировку loopback/private/редиректа на loopback, лимит редиректов, лимит размера, корректные `JPEG`/`PNG`/`WebP` и отклонение HTML/битых файлов; `mise run task-check ./internal/infra/posterfetch` проходит без ошибок.
  - _Boundary: Poster Fetcher_
  - _Depends: 1.1_
  - _Requirements: 4.1, 4.2_

- [x] 2.2 (P) Реализовать локальные файловые операции `internal/infra/postfs`
  - Создать `internal/infra/postfs/fs.go` поверх `os.Root` и `internal/infra/historyfs` (без переходов по символическим ссылкам и без `RemoveAll`): `CheckFilesExist`, `PathExists`, `WriteFileAtomic` (временный файл + `Sync` + `Rename` + `Capture`), `WriteEpisodeNFO` (сериализация UTF-8 XML `<episodedetails>` с `<title>`, `<showtitle>`, `<season>`, `<episode>` через `encoding/xml`), `RemoveFile` (различение `alreadyAbsent` и реальной ошибки ФС), `RenameFiles` (проверка коллизий до мутаций, создание подкаталогов внутри корня, двухфазное разрешение циклов, фиксация `FileIdentity`) и `RemoveEmptyDirs` (удаление снизу вверх только пустых каталогов без затрагивания корня).
  - Наблюдаемый результат: тесты `internal/infra/postfs/fs_test.go` на временной ФС подтверждают корректный XML с экранированием спецсимволов, атомарную запись и `FileIdentity`, защиту от `..` и символических ссылок, циклы переименования и уборку только пустых каталогов; `mise run task-check ./internal/infra/postfs` проходит без ошибок.
  - _Boundary: PostFS Adapter_
  - _Depends: 1.1_
  - _Requirements: 1.3, 1.4, 3.2, 3.4, 4.3, 5.3, 5.4, 5.5_

- [x] 2.3 (P) Согласовать очистку `DeleteRemuxOnly` и реализовать адаптер qBittorrent для пост-действий
  - В `internal/usecase/processinghistory/delete.go` обновить `buildRemuxScope`, чтобы при удалении только результатов переупаковки включались все `external_files` записи внутри подтверждённого `media_root` (включая созданные пост-действиями `poster_file` и `nfo_file`); добавить модульный тест в `internal/usecase/processinghistory/`.
  - Создать `cmd/zamazka/post_actions_adapter.go`: реализовать `InspectWithFiles` и `RenameFile` над `qbittorrent/types.Client` с единым классификатором ошибок (различение `ErrPostActionQBUnavailable`, `ErrPostActionQBOutcomeUnknown`, `ErrPostActionQBRejected` без раскрытия сырых ответов клиента) и табличными тестами в `cmd/zamazka/post_actions_adapter_test.go`.
  - Наблюдаемый результат: `mise run task-check ./internal/usecase/processinghistory ./cmd/zamazka` проходит без ошибок.
  - _Boundary: ProcessingHistory Remux Scope & qBittorrent Post Adapter_
  - _Depends: 1.1_
  - _Requirements: 1.1, 1.2, 3.1, 4.4, 5.3_

- [x] 2.4 (P) Реализовать прикладной сервис пост-действий `internal/usecase/postactions`
  - Создать `internal/usecase/postactions/` (`interface.go`, `service.go`, `rename.go`, `poster.go`, `nfo.go`) с минимальными потребительскими интерфейсами, координацией через `MutationGuard` и проверкой `HistoryRevision` под блокировкой.
  - Реализовать проверку доступности (`InspectCardState`), загрузку формы и предпросмотр переименования (`LoadEditForm`, `PreviewRename`) по неизменным исходным именам через `mediaparse` для `kino` (с годом/версией), `serial`, `anime` `flat_rename` (включая синхронные дорожки) и `anime` `remux` (включая смену каталога `<mediaRoot>/<Title>/Season XX/`).
  - Реализовать `ApplyRename` (режим `DryRun` с логированием blueprint; реальное переименование в qBittorrent без смены категории или на диске в `mediaRoot` с уборкой пустых старых каталогов; разрешение цепочек и циклов; переименование `<VideoStem>-poster.<ext>` для однофайловых раздач; автопересоздание существующего `nfo-файла`; частичные сбои и отказ БД после внешних изменений).
  - Реализовать `SavePoster` (выбор `poster.<ext>` / `folder.<ext>` / `<VideoStem>-poster.<ext>`, проверка чужих `external_files` и файлов торрента, замена старого постера, дополнение `fact.Scopes` для `kino`/`serial`) и `SaveNFO` / `DeleteNFO` (строго `serial`/`anime` с 1 эпизодом, обработка отсутствия файла при удалении, отсутствие ложного обновления БД при ошибке ФС).
  - Наблюдаемый результат: модульные тесты `internal/usecase/postactions/*_test.go` покрывают все 4 типа контента/стратегий, повторное переименование от исходных имён, `DryRun`, цепочки/циклы, частичные сбои, постер и NFO; `mise run task-check ./internal/usecase/postactions` проходит без ошибок.
  - _Boundary: PostActions Service_
  - _Depends: 1.1_
  - _Requirements: 1.1, 1.2, 1.3, 1.4, 2.1, 2.2, 2.3, 2.4, 2.5, 3.1, 3.2, 3.3, 3.4, 3.5, 4.1, 4.2, 4.3, 4.4, 5.1, 5.2, 5.3, 5.4, 5.5_

- [x] 3. Серверный Web UI и сборка приложения
- [x] 3.1 Реализовать серверный Web UI пост-действий и обновить карточку истории
  - Создать `internal/web/post_actions.go` и шаблоны `internal/web/templates/post_action_edit.html`, `internal/web/templates/post_action_result.html` по согласованному мокапу `docs/design/mockups/post-actions.html` и карте экранов `docs/design/screen-map.md`.
  - Обновить `internal/web/processing_history.go` и `internal/web/templates/history_detail.html`: добавить на карточку статус доступности пост-действий, ссылку «Исправить название или паттерн», встроенную форму постера по ссылке и блок управления `nfo-файлом` (при блокировке отключать только пост-действия, сохраняя доступными отчёт, удаление и «Забыть»).
  - В `internal/web/handler.go` добавить `PostActions` в `Dependencies`, загрузить новые шаблоны и зарегистрировать все маршруты (`/history/{type}/{id}/edit`, `/edit/apply`, `/poster`, `/nfo`, `/nfo/delete`) в `scenarioRoutes()` с `CrossOriginProtection` на мутирующих `POST` и ограничением формы `64 KiB`.
  - Наблюдаемый результат: `httptest`- и `goquery`-тесты в `internal/web/post_actions_test.go` подтверждают рендер карточки, правки, предпросмотра, `DryRun`, результата, частичного сбоя, встроенных форм постера и NFO, защиту CSRF (`403`) и паритет `OverviewOnly` (`TestOverviewOnlyRouteParity` → `503`); `mise run task-check ./internal/web` проходит без ошибок.
  - _Boundary: PostActions Web UI_
  - _Depends: 1.1, 2.4_
  - _Requirements: 1.2, 1.4, 2.1, 2.3, 2.4, 2.5, 3.5, 4.1, 4.2, 4.3, 4.4, 5.1, 5.2, 5.3, 5.4, 5.5_

- [x] 3.2 Подключить сервис пост-действий в точке запуска и синхронизировать документацию
  - В `cmd/zamazka/main.go` собрать `posterfetch`, `postfs`, `qbPostActionsAdapter`, `postactions.Service` (с общим `MutationGuard` и парсерами `mediaparse`) и передать его в `web.Dependencies`.
  - Синхронизировать `Current State` в `docs/specs/post-actions/brief.md`, а также `docs/steering/structure.md`, `docs/steering/tech.md` и `docs/system/context.md`.
  - Наблюдаемый результат: сборка и тесты `cmd/zamazka` проходят (`mise run task-check ./cmd/zamazka`), документация отражает новые пакеты и маршруты.
  - _Boundary: App Wiring & Docs Sync_
  - _Depends: 1.2, 2.1, 2.2, 2.3, 3.1_
  - _Requirements: 1.1, 1.2, 1.3, 1.4, 2.1, 2.2, 2.3, 2.4, 2.5, 3.1, 3.2, 3.3, 3.4, 3.5, 4.1, 4.2, 4.3, 4.4, 5.1, 5.2, 5.3, 5.4, 5.5_

- [x] 4. Сквозная проверка и закрытие спецификации
  - Добавить изолированный браузерный smoke-тест `cmd/zamazka/post_actions_browser_test.go` (`chromedp` под `base_path` со стендом qBittorrent и локальным тестовым HTTP-сервером постера): карточка односерийного сериала → скачивание постера → создание `nfo-файла` → переход в «Правку названия» → смена названия и паттерна → `DryRun` → «Применить» → проверка обновления файла и `.nfo` и сохранности исходных имён в JSON-отчёте → удаление `nfo-файла`.
  - Выполнить полный шлюз `mise run check` и некешированный прогон `mise exec -- go test -race -count=1 ./...`.
  - После прохождения всех проверок обновить `docs/specs/post-actions/spec.json` (`phase: "implemented"`) и отметить `[x] post-actions` в `docs/steering/roadmap.md`.
  - Наблюдаемый результат: `mise run check`, некешированные тесты с `-race` и браузерный тест завершаются с кодом `0`, спецификация переведена в `implemented`.
  - _Boundary: End-to-End Verification_
  - _Depends: 3.2_
  - _Requirements: 1.1, 1.2, 1.3, 1.4, 2.1, 2.2, 2.3, 2.4, 2.5, 3.1, 3.2, 3.3, 3.4, 3.5, 4.1, 4.2, 4.3, 4.4, 5.1, 5.2, 5.3, 5.4, 5.5_

## Implementation Notes

- **Интеграционный тест (`cmd/zamazka/post_actions_integration_test.go`):** собирает реальные `db.Repository` (изолированная SQLite в `t.TempDir()`), `posterfetch.NewForTest(true)`, `postfs.New()`, `newQBPostActionsAdapter` над `httptest`-стабом qBittorrent, общий `newTorrentMutationGuard()`, реальные парсеры `mediaparse`, `postactions.Service`, `processinghistory.Service` и `web.NewHandler("/zamazka", ...)`. Покрыты оба ключевых сценария: односерийный сериал (скачивание JPEG-постера `<VideoStem>-poster.jpg`, создание `<VideoStem>.nfo`, предпросмотр, `DryRun` без мутаций, применение с переименованием в qBittorrent, пересозданием `.nfo`, переносом постера и сохранением исходного `SourceName` в JSON-отчёте, ручное удаление `.nfo`) и `anime remux` (WebP-постер `poster.webp`, `nfo-файл` для 1 серии, локальный перенос в `mediaRoot/NewTitle/Season 01/` с уборкой старых пустых папок и нулевыми `renameFile` в qBittorrent, последующее подтверждённое `DeleteRemuxOnly` без остатков).
- **Браузерный smoke-тест (`cmd/zamazka/post_actions_browser_test.go`):** `TestPostActionsBuiltBinaryBrowserSmoke` под `ZAMAZKA_BROWSER_TEST=1` запускает собранный бинарник под `e2eBasePath` с изолированным `chromedp`: проверяет обогащение односерийного сериала → карточку истории → отказ SSRF-защиты бинарника на loopback URL постера → создание `.nfo` → правку названия → предпросмотр → `DryRun` → применение → пересозданный `.nfo` и сохранность `SourceName` в JSON-отчёте → удаление `.nfo`, а также отсутствие `<script>`, встроенный Bulma CSS и отсутствие внешних запросов.
- **Локальная фикстура конфигурации для `post_actions_browser_test.go`:** выделен `writePostActionsE2EConfigFixture`, поддерживающий актуальный `address = "http://127.0.0.1:8080"` в `internal/infra/config/config.toml` (при необходимости стоит синхронизировать `writeE2EConfigFixture` в `welcome_browser_test.go` отдельной правкой).
