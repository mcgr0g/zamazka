# Исследование и проектные решения: post-actions

## Summary

- **Feature**: `post-actions`
- **Discovery Scope**: Extension (расширение существующего контура `processing-history`, `mediaparse`, `historyfs`, `db` и `internal/web` с двумя новыми инфраструктурными точками: безопасная HTTP/HTTPS-загрузка постера и генерация/запись XML `nfo-файла`).
- **Key Findings**:
  1. **Неизменный якорь исходных имён уже существует в хранилище**: `EnrichmentFact.Renames[i].SourceName` и `plan_json` (`InputSnapshot`, `MovieRenamePlan`, `SeriesRenamePlan`, `AnimeEnrichmentPlan`) уже сохраняются в SQLite при `applyprocessing` и `animeprocessing`. Повторное переименование в `post-actions` может опираться на `plan_json` и `fact.Renames` без добавления отдельных таблиц, если строго сохранять `SourceName` и `plan_json` (в части `InputSnapshot` и исходных привязок) неизменными, а обновлять `TargetName`, сводку, `history_revision`, `title`/`year`/`season`/`custom_pattern`/`poster_url`/`target_path`, `external_files` и `anime_remux_episodes`.
  2. **Выявленный межспецификационный дефект в `processinghistory.buildRemuxScope`**: текущая функция фильтрует `external_files` по `domain.IsRemuxArtifact` (`remux_episode`, `remux_poster`, `remux_extra`), из-за чего созданные `post-actions` файлы `poster_file` и `nfo_file` в каталоге медиатеки `remux` не попали бы в зачистку при «Удалить только файлы переупаковки». Необходимо расширить отбор для `DeleteRemuxOnly` на все `external_files` записи внутри подтверждённого `media_root` (включая `poster_file` и `nfo_file`).
  3. **Выравнивание схемы и путей на диске**: таблице `anime` и `domain.Anime` не хватает `poster_url` (зафиксировано в `docs/system/data-model.md`); для однофайловых раздач без собственной папки (`ContentPath` — файл прямо в общем `SavePath`) сохранение `poster.<ext>` в общий каталог категории опасно, поэтому по конвенции Jellyfin требуется `<VideoStem>-poster.<ext>` с переименованием при последующей правке названия.

## Research Log

### 1. Хранение исходных и текущих имён, метаданных и ревизий

- **Context**: Требования 2.2 и 3.3 требуют применять новый паттерн к исходным именам файлов (не к ранее переименованным) и сохранять исходные имена неизменными при многократных переименованиях.
- **Sources**: `internal/infra/db/migrations/001_init.up.sql`, `internal/infra/db/processing_history.go`, `internal/domain/processing_history.go`, `internal/usecase/applyprocessing/sync_apply.go`, `internal/usecase/animeprocessing/flat_rename.go`, `internal/usecase/animeprocessing/remux.go`, `docs/system/decisions/ADR-005-completed-enrichment-facts.md`.
- **Findings**:
  - Для `kino` (`MovieRenamePlan`), `serial` (`SeriesRenamePlan`) и `anime` (`AnimeEnrichmentPlan`) `plan_json` фиксирует исходные файлы (`InputSnapshot`), выбранные видео/дорожки и первоначальный `MatchedPattern`.
  - В `EnrichmentFact.Renames` сохранены пары `SourceName → TargetName`:
    - для `kino` и `serial`: относительные пути файлов внутри торрента;
    - для `anime` (`flat_rename`): относительные пути эпизодов, внешних дорожек, постера и `extra` внутри торрента;
    - для `anime` (`remux`): `SourceName` — исходный относительный путь видеофайла/постера/`extra` в торренте, `TargetName` — абсолютный путь готового файла в целевом каталоге медиатеки.
  - `anime` пока не содержит `poster_url` (у `kino` и `serial` колонка уже есть). Поскольку в репозитории отсутствуют release-теги `v*`, по правилу `AGENTS.md` и `docs/system/data-model.md` колонка `poster_url TEXT NOT NULL DEFAULT ''` добавляется прямо в `001_init.up.sql`.
  - Для `kino` поле `Version` (необязательное издание фильма вроде `Director's Cut`) не хранится отдельной колонкой в таблице `kino`; его актуальное значение удобно хранить в `EnrichmentFact` (новое опциональное поле `MovieVersion` или `PostMetadata`) либо выводить при инициализации формы из `TargetName`/плана, чтобы повторное открытие «Правки названия» сохраняло введённую версию.
  - Для `serial` номер сезона хранится в `fact.Summary.Subtitle` (`S05`) и `plan_json`; отдельной колонки `season` в таблице `serial` нет. При обновлении `serial` обновляются `title`, `custom_pattern`, `mode`, `history_revision`, `history_summary_json` (включая `Subtitle = "SXX"`) и `history_result_json`.
- **Implications**:
  - Репозиторий `internal/infra/db` получает два точечных метода: чтение полного контекста редактирования завершённой записи (`GetCompletedForPostActions` — агрегат `CompletedEnrichment` + `CustomPattern`, `PosterURL`, `Year`/`Season`, `PlanJSON`, `SavePath`, `TargetPath`, `Mode`) и транзакционное обновление с проверкой `history_revision` (`UpdateCompletedPostActions`), атомарно обновляющее основную таблицу, новую `history_revision`, `external_files` (upsert/delete дельты) и при необходимости `anime_remux_episodes`.

### 2. Переименование в qBittorrent и локальное переименование/перенос `remux`

- **Context**: Требования 1.1–1.4, 3.1–3.2, 3.5 и смежные контракты (`redownload`, `processing-history`, `anime-processing`).
- **Sources**: `internal/infra/qbittorrent/v3/files.go`, `internal/domain/rename_validation.go`, `internal/domain/anime_remux.go`, `internal/usecase/animeprocessing/flat_rename.go`, `internal/usecase/animeprocessing/paths.go`, `internal/infra/historyfs/cleanup.go`.
- **Findings**:
  - **Без `renameFolder` в qBittorrent**: ни `applyprocessing`, ни `flat_rename` не переименовывают корневую папку торрента — все операции используют `RenameFile` с сохранением относительного каталога (`TorrentRoot/<NewName>.ext`). Сохранение этого же правила в `post-actions` защищает `.ignore`-файлы в подкаталогах `flat_rename` и сопоставление корневой папки в будущем `redownload`.
  - **Цепочки и циклы переименований (`A → B, B → C` и `A ↔ B`)**: при повторном переименовании по новому паттерну возможна перестановка номеров эпизодов (например, `E01.mkv → E02.mkv` и `E02.mkv → E01.mkv`).
    - Для qBittorrent и для локальной ФС `remux` используется двухфазный план при наличии циклов (через уникальное временное имя в том же каталоге `.zamazka-rename-<uuid>-<idx><ext>`), а для ацикличных цепочек — топологический порядок (`orderRenameSteps`, уже отработанный в `animeprocessing/flat_rename.go`).
  - **Синхронное переименование дорожек `flat_rename`**: при правке названия/сезона/паттерна для `flat_rename` переименовываются и видеофайлы эпизодов, и связанные внешние аудио/субтитры (формат `{Title} - S{Season}E{Episode}.{lang}.{Group}.ext` с `uniqueTargetRelPath`), при этом постер и `extra` внутри торрента и `.ignore` остаются на своих путях.
  - **Перенос каталога `remux` при смене названия или сезона**:
    - Новый каталог рассчитывается единой функцией `domain.BuildAnimeRemuxTargetDir(mediaRoot, newTitle, newSeasonCode)`.
    - Проверяется непересечение с `sourceDir` (исходным `SavePath` торрента) и отсутствие конфликта с `external_files` других загрузок (`ListForeignRemuxArtifacts` / проверка по `media_root`) и с существующими неопознанными файлами в целевом каталоге.
    - Все операции с файлами и каталогами `remux` выполняются внутри `os.Root` на `mediaRoot` без переходов по символическим ссылкам; перемещаются только принадлежащие данной записи файлы (`remux_episode`, `remux_poster`, `poster_file`, `remux_extra`, `nfo_file`).
    - После успешного перемещения старые частные каталоги из `fact.Scopes[i].PrivateDirs` удаляются снизу вверх, **только если пусты** (аналогично `historyfs.Cleanup`), сохраняя безопасность при общем каталоге сезона с другой раздачей.
    - В `anime_remux_episodes` обновляются `episode_number`, `target_name`, `target_file_path` и пересчитанный `build_fingerprint` (через `domain.BuildEpisodeFingerprint`), чтобы будущий `redownload` сохранял совместимость с переименованными MKV.

### 3. Безопасная загрузка постера и правила размещения на диске

- **Context**: Требования 4.1–4.4, инвариант `qbittorrent.ssl_ignore` (`docs/system/contracts/qbittorrent.md`) и изоляция `external_files` (`docs/system/data-model.md`).
- **Sources**: `docs/system/contracts/qbittorrent.md`, `internal/infra/historyfs/cleanup.go`, `internal/usecase/processinghistory/delete.go`.
- **Findings**:
  - **Безопасность HTTP-загрузки (SSRF и DoS)**:
    - Принимаются только `http` и `https` URL с непустым хостом и **без** `UserInfo` (`user:pass@`).
    - Используется отдельный `http.Client` со стандартной проверкой TLS (никогда не читает `qbittorrent.ssl_ignore`), общим таймаутом (15 с), лимитом редиректов (до 5, с повторной проверкой схемы/хоста/IP на каждом редиректе) и `DialContext`, разрешающим DNS и блокирующим любые не-глобальные IP (`netip.Addr`: loopback, private RFC1918/ULA, link-local unicast/multicast, unspecified, multicast, CGNAT `100.64.0.0/10`) прямо на этапе подключения сокета (защита от DNS rebinding).
    - Лимит тела ответа: `10 MiB` (`io.LimitReader(body, maxBytes+1)` — превышение сразу отклоняется).
    - Верификация содержимого: проверка реальных байтов, а не расширения URL — допускаются `image/jpeg` (`.jpg`), `image/png` (`.png`) и `image/webp` (`.webp`) с проверкой заголовка/декодирования конфигурации (`image/jpeg`, `image/png`, `golang.org/x/image/webp` или проверка RIFF/WEBP заголовка + `http.DetectContentType` — без добавления новых внешних зависимостей можно проверять JPEG/PNG через stdlib `image.DecodeConfig` и WebP по валидному заголовку RIFF/WEBP + `VP8`/`VP8L`/`VP8X` и `http.DetectContentType == "image/webp"`).
  - **Размещение постера на диске (Jellyfin)**:
    - *Запись со своим каталогом* (многофайловый торрент, где `ContentPath` — каталог внутри `SavePath`, либо `remux` с `TargetPath` внутри `mediaRoot`): файл кладётся в этот каталог как `poster.<ext>`. Если в торренте уже существует файл раздачи с именем `poster.<ext>` (не принадлежащий `external_files`), чтобы не повредить сидирование и хеш торрента, используется альтернативное стандартное имя Jellyfin `folder.<ext>` (и если и оно занято чужим/торрентным файлом — возвращается конфликт без перезаписи).
    - *Однофайловый торрент без собственной папки* (`ContentPath` — сам видеофайл прямо в `SavePath`, например одиночный фильм или одиночная серия): файл кладётся рядом как `<VideoStem>-poster.<ext>` внутри `SavePath`. При последующем переименовании такого видеофайла в `post-actions` файл `<OldVideoStem>-poster.<ext>` также переименовывается в `<NewVideoStem>-poster.<ext>` с обновлением `external_files` и `FileIdentity`.
    - *Замена прежнего постера*: сначала новый файл атомарно записывается (временный файл в том же каталоге + переименование, если путь совпадает — атомарная замена; если расширение изменилось — после записи нового файла удаляется прежний принадлежащий этой записи `poster_file` или `remux_poster`, предварительно проверенный через `os.Root`). При ошибке скачивания/проверки прежний постер не трогается.
  - **Согласованность с `processinghistory`**:
    - `fact.Scopes` при отсутствии области для `SavePath` (у `kino` и `serial` изначально `Scopes == nil`) дополняется областью `{Root: cleanSavePath}` (без добавления `SavePath` в `PrivateDirs`, чтобы общий каталог категории никогда не удалялся).
    - Для `remux` `buildRemuxScope` в `internal/usecase/processinghistory/delete.go` обновляется так, чтобы при `DeleteRemuxOnly` включать все `external_files` записи внутри подтверждённого `mediaRoot` (не только `IsRemuxArtifact`, но и `ArtifactPosterFile` / `ArtifactNFOFile` в медиатеке).

### 4. Генерация и жизненный цикл `nfo-файла` для единственной серии

- **Context**: Требования 3.4 и 5.1–5.5.
- **Findings**:
  - **Критерий применимости**: `content_type IN (serial, anime)` И количество распознанных/обогащённых эпизодов ровно `1` (`len(episodes) == 1`, подтверждено по `Summary.EpisodeCount == 1` и фактическому видеофайлу эпизода). Для `kino` и любых многосерийных/нулевых записей — отказ с явным sentinel `domain.ErrPostActionNFONotEligible`.
  - **Путь файла**: рядом с текущим видеофайлом единственного эпизода с тем же базовым именем и расширением `.nfo`: `<EpisodeVideoDir>/<EpisodeVideoStem>.nfo` (внутри `SavePath` для `serial`/`flat_rename` или внутри `targetDir` / `mediaRoot` для `remux`). Проверяется, что путь не занят файлом самого торрента или чужим `external_files` (если не принадлежит текущему `ArtifactNFOFile` этой записи).
  - **XML-структура (стандарт Jellyfin / Kodi `<episodedetails>`)**:
    ```xml
    <?xml version="1.0" encoding="utf-8" standalone="yes"?>
    <episodedetails>
      <title>{Title} - S{Season}E{Episode}</title>
      <showtitle>{Title}</showtitle>
      <season>{SeasonNum}</season>
      <episode>{EpisodeNum}</episode>
    </episodedetails>
    ```
    Сериализация через стандартный `encoding/xml` (корректное экранирование спецсимволов, UTF-8, без внешних библиотек).
  - **Автопересоздание при переименовании (3.4)**: если у записи есть активный `ArtifactNFOFile` в `external_files`, после успешного переименования видеофайла (или переноса `remux`) записывается новый `<NewVideoStem>.nfo` с обновлёнными `title`/`showtitle`/`season`/`episode`, а прежний `.nfo` (если путь изменился) удаляется через `os.Root`. Если пересоздание не удалось — возвращается частичный результат с выполненными переименованиями и ошибкой шага NFO (история не объявляется полностью обновлённой без предупреждения/частичного сбоя, либо — точнее — для согласованности после успешных внешних переименований обновлённые пути видео фиксируются в истории, но операция возвращает частичную ошибку с подробным перечнем шагов, чтобы последующие действия видели реальные имена файлов и не потеряли трекинг; подробный протокол зафиксирован в `design.md`).
  - **Ручное удаление (5.4)**: удаляет зарегистрированный `ArtifactNFOFile` через `os.Root`; если файл уже отсутствует на диске (`fs.ErrNotExist`), возвращает уведомление об отсутствии и очищает `ArtifactNFOFile` и `Summary.HasNFO = false` в истории. При реальной ошибке ФС (например, отказ доступа) история не меняется.

## Architecture Pattern Evaluation

| Option | Description | Strengths | Risks / Limitations | Notes |
|---|---|---|---|---|
| **A. Отдельный пакет `internal/usecase/postactions` + два узких инфра-адаптера (`posterfetch`, `postfs`)** (выбран) | Выделить бизнес-логику пост-действий в чистый `internal/usecase/postactions`, сетевую загрузку постера — в `internal/infra/posterfetch`, файловые операции (NFO, запись постера, переименование/перенос `remux` через `os.Root`) — в `internal/infra/postfs` (с переиспользованием `historyfs.Capture`). | Строгое соблюдение `structure.md` (слои и микроконтракты); полная тестируемость без сети/ФС; нет раздувания `processinghistory`. | Требует аккуратной синхронизации `HistoryRevision` и `EnrichmentFact` с `processinghistory`. | Согласуется с практикой отдельных пакетов `internal/usecase/*`. |
| **B. Встроить пост-действия внутрь `internal/usecase/processinghistory`** | Добавить правку, постер и NFO в существующий `processinghistory.Service`. | Меньше пакетов. | Нарушает границы спецификаций, смешивает read/delete-контур с парсером, HTTP-клиентом постеров и XML-генерацией; усложняет ревью и зависимости. | Отклонено. |

## Design Decisions

### Decision 1: Хранение неизменных исходных имён и ревизий без новых таблиц
- **Context**: Нужно многократно разбирать исходные имена новым паттерном, обновлять сводку/отчёт и защищаться от гонок.
- **Selected Approach**: Сохранять исходные `EnrichmentFact.Renames[i].SourceName` и `plan_json` неизменными; обновлять `TargetName`, `Summary`, `Files`, `Scopes`, `history_revision` и колонки метаданных (`title`, `year`, `season`, `custom_pattern`, `poster_url`, `target_path`) одной SQLite-транзакцией `UpdateCompletedPostActions` с проверкой ожидаемой `history_revision`. Добавить `poster_url` в таблицу `anime` в `001_init.up.sql`.
- **Rationale**: Минимальная схема без дублирования таблиц, полная совместимость с [ADR-005](../../system/decisions/ADR-005-completed-enrichment-facts.md), `processing-history` и `redownload`.

### Decision 2: Перенос каталога `remux` при смене названия или сезона
- **Context**: Готовый `remux` организован как `<mediaRoot>/<Title>/Season XX/<Title> - SXXEXX.mkv`.
- **Selected Approach**: При изменении названия или сезона перемещать принадлежащие записи файлы в `<mediaRoot>/<NewSanitizedTitle>/Season YY/` через `os.Root`, предварительно проверяя отсутствие конфликтов с другими записями и сторонними файлами, обновляя `target_path`, `external_files`, `fact.Scopes` и `anime_remux_episodes`, и удалять старые частные каталоги только если они пусты.
- **Rationale**: В Jellyfin структура папок сериала/сезона критична для идентификации контента; безопасная проверка коллизий и уборка только пустых папок сохраняет защиту совместных каталогов сезона из `anime-processing`.

### Decision 3: Изолированная загрузка постера без `qbittorrent.ssl_ignore` и с SSRF-защитой
- **Context**: Пользователь вводит произвольный URL постера в Web UI.
- **Selected Approach**: `internal/infra/posterfetch` проверяет схему (`http`/`https`), запрещает `UserInfo`, фильтрует приватные/loopback/link-local/multicast IP на уровне `DialContext` (включая каждый редирект до 5 шагов), использует стандартную проверку TLS (независимо от `qbittorrent.ssl_ignore`), ограничивает ответ 10 МиБ и таймаутом 15 с, проверяет фактические байты изображения (JPEG/PNG/WebP).
- **Rationale**: Исключает SSRF во внутреннюю сеть NAS/localhost и подмену не-изображением, соответствует `docs/system/contracts/qbittorrent.md`.

### Decision 4: Не переименовывать корневой каталог торрента в qBittorrent (`renameFolder` не вводится)
- **Context**: `docs/system/contracts/qbittorrent.md` допускал добавление `renameFolder` «при необходимости».
- **Selected Approach**: Для `kino`, `serial` и `flat_rename` переименовывать только файлы через существующий `RenameFile`, сохраняя относительную директорию торрента (как в `applyprocessing` и `flat_rename`).
- **Rationale**: Сохраняет стабильность путей `.ignore` при `flat_rename`, `ContentPath`/`SavePath` в qBittorrent и сопоставление корневой папки в будущем `redownload`.

## Risks & Mitigations

- **Риск 1: Частичный сбой при многофайловом переименовании (qBittorrent или `remux`) или сбой записи БД после внешних изменений.**
  - *Mitigation*: При сбое на шаге N (либо сбое пересоздания NFO после переименования) немедленно останавливать оставшиеся шаги; если часть файлов уже переименована, фиксировать фактические применённые имена (или возвращать чёткий структурированный исход `PostActionRenameOutcome` с `ExecutedSteps`, `RemainingSteps`, `HistoryUpdated` и причиной), чтобы пользователь видел точное состояние и мог безопасно повторить или сверить файлы.
- **Риск 2: Забытые `poster_file` / `nfo_file` в медиатеке при «Удалить только файлы переупаковки».**
  - *Mitigation*: В рамках этой же спецификации обновить `processinghistory.buildRemuxScope`, чтобы удалять все `external_files` записи внутри `mediaRoot` (не только `IsRemuxArtifact`), и покрыть это модульным и интеграционным тестом.
- **Риск 3: Смешение `remux_poster` (из раздачи) и `poster_file` (скачанного по URL) при повторном обновлении постера.**
  - *Mitigation*: Явно различать собственные артефакты постера данной записи (`ArtifactPosterFile` и `ArtifactRemuxPoster`) при замене и проверять `external_files` на принадлежность другим записям (защита общего постера сезона), а также проверять список файлов торрента для `flat_rename`/`serial`/`kino`, чтобы не перезаписывать файлы сидируемой раздачи.
- **Риск 4: Расхождение `OverviewOnly` при добавлении новых маршрутов `/history/{type}/{id}/edit`, `/poster`, `/nfo`.**
  - *Mitigation*: Все новые маршруты регистрируются исключительно в `scenarioRoutes()` в `internal/web/handler.go` и автоматически проверяются существующим `TestOverviewOnlyRouteParity`.
