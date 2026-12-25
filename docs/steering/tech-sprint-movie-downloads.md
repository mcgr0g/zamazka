# Технический спринт: доработки `download-list` и `movie-analysis`

Рабочая очередь исправлений по итогам ревью спецификаций, системных контрактов и реализации контуров `download-list` и `movie-analysis` (по аналогии с закрытым `tech-sprint-series-apply.md`). Не заменяет основной `roadmap.md` и не вводит крупные новые возможности — после закрытия всех пунктов файл можно удалить или сжать в `Implementation Notes`.

## Порядок работы

- Пункты проходятся **строго последовательно**, по одному пункту в чистой сессии:
  1. короткое уточнение затронутой спецификации / системного контракта (где отмечено);
  2. реализация и тесты;
  3. `mise run task-check <пакет>...` (и `mise run check` перед коммитом);
  4. независимое ревью по `git diff` и чек-листу пункта;
  5. выборочный коммит и отметка `[x]` в этом файле.

## Задачи спринта

- [x] **T1 (P0, гонка). Подключить `MutationGuard` к `downloads.Service.Delete` и защитить `DeletePendingByHash`**
  - *Затронуто:* `download-list`, `internal/usecase/downloads`, `cmd/zamazka`, `internal/infra/db`.
  - *Проблема:* `torrentMutationGuard` подключён к `animeprocessing`, `applyprocessing` и `processinghistory`, но не подключён к `downloads.Service`. Между `GetDeleteCandidate` и `client.Delete` / `DeletePendingByHash` остаётся TOCTOU:
    - можно удалить аниме-торрент прямо из-под стартовавшего `mkvmerge` (нарушение требования `download-list` 6.2), а `DeletePendingByHash` удаляет запись по `WHERE torrent_hash = ? AND applied = 0` без проверки `processing_status <> 'processing'` и `remux_finalization_json`;
    - можно удалить фильм или сериал, который параллельно уже обогащён и переведён в enriched-категорию (`applied = 1`), оставив осиротевшую запись в истории;
    - два параллельных `POST /downloads/delete` одновременно проходят `GetDeleteCandidate`.
  - *Решение:* добавить потребительский интерфейс `MutationGuard` и `SetMutationGuard` в `downloads.Service`, захватывать блокировку по хешу в `Delete` до `GetDeleteCandidate` и удерживать до завершения `DeletePendingByHash`; подключить `guard` в `cmd/zamazka/main.go`; усилить SQL-предикат `DeletePendingByHash` для аниме (`AND processing_status <> 'processing' AND (remux_finalization_json IS NULL OR remux_finalization_json = '')`).

- [x] **T2 (P0, безопасность). Включить `CrossOriginProtection` на всех мутирующих `POST`-маршрутах**
  - *Затронуто:* `download-list`, `movie-analysis`, `internal/web/handler.go`.
  - *Проблема:* `http.NewCrossOriginProtection()` сейчас создаётся только внутри ветки `if h.history != nil` и оборачивает исключительно `POST /history/{type}/{id}/confirm/{action}`. Мутирующие `POST /downloads/delete` (необратимое удаление файлов), `POST /anime/retry` и `POST /analysis/apply` зарегистрированы без CSRF-защиты.
  - *Решение:* создать один `csrf := http.NewCrossOriginProtection()` в `registerRoutes` и обернуть им все мутирующие `POST`-обработчики; добавить тесты на отклонение cross-origin `POST`.

- [x] **T3 (P0, баг / пробел в дизайне). Сохранять относительный каталог в `TargetPath` для папочных торрентов фильма**
  - *Затронуто:* `docs/specs/movie-analysis/design.md`, `internal/usecase/movieanalysis`, `internal/web/movie_analysis.go`, `internal/web/apply_processing.go`, `internal/web/templates/movie_analysis.html`.
  - *Проблема:* `buildRenamePlan` формирует `Changes` с голым именем файла `TargetPath: targetName` без `path.Dir(selectedMain)` (например, `Dune (2021)/Dune (2021).mkv` → `Dune (2021).mkv`). В отличие от `seriesanalysis.buildTargetPath`, для любого папочного торрента фильма `applyprocessing` вызывает `RenameFile` с выносом видеофайла в корень `SavePath` в отрыве от сопутствующих файлов (либо qBittorrent отклоняет операцию), а `isNoOpRename` не распознаёт уже корректно названный файл внутри папки.
  - *Решение:* строить `TargetPath` с сохранением относительного каталога `path.Dir(selectedMain)`, передавать `target_path` в скрытых полях `movie_analysis.html` и `buildMovieDryRunHiddenFields`, читать его в `handleMovieApplyPost` и зафиксировать правило в `docs/specs/movie-analysis/design.md`.

- [x] **T4 (P1, пробел в дизайне / утечка файлов). Удалять учтённые внешние артефакты с диска при удалении сбойного аниме**
  - *Затронуто:* `docs/specs/download-list/requirements.md`, `docs/specs/download-list/design.md`, `internal/usecase/downloads`, `internal/infra/db`, `internal/web/templates/download_delete.html`.
  - *Контекст и решение владельца:* в `animeprocessing/remux.go` готовые MKV записываются в целевой каталог, `anime_remux_episodes` и `external_files` **после каждого эпизода** (чтобы `retry` мог их переиспользовать). При падении в середине сезона уже собранные эпизоды лежат на диске; текущее удаление сбойной загрузки через «Загрузки» удаляет только исходный торрент и стирает записи в БД, оставляя MKV неучтёнными сиротами. Решение владельца: **удалять**.
  - *Решение:* уточнить в `requirements.md`/`design.md` и реализовать удаление учтённых в `external_files` артефактов текущей загрузки на диске (не занятых другими загрузками, через `historyfs.Cleaner` по проверенной идентичности) до очистки записей БД; явно отражать наличие и удаление внешних артефактов на экране подтверждения удаления.

- [x] **T4.2 (P1, упрощение контракта — `processing-history`). Разрешить удаление файлов при несовпадении `FileIdentity` в истории обогащений**
  - *Затронуто:* `docs/specs/processing-history/requirements.md`, `docs/specs/processing-history/design.md`, `internal/usecase/processinghistory`, `internal/infra/historyfs`, тесты истории.
  - *Контекст и решение владельца:* проект становится слишком перегружен ограничениями; если пользователь явно подтверждает удаление в `processing-history`, несовпадение `FileIdentity` (`device_id`/`inode`/`size`/`mtime`) не должно блокировать удаление (аналогично принятому в `T4` подходу для `download-list`).
  - *Решение:* перевести `processinghistory` на `InspectPathsAllowMismatch` / `CleanupAllowMismatch`, сохранив блокировку при отказе прав доступа (`access denied`), символических ссылках, общих путях и выходе за пределы корня; синхронизировать `requirements.md`, `design.md` и тесты.

- [x] **T5 (P1, контракт ошибок qBittorrent и БД). Выровнять обработку ошибок в адаптерах и веб-слое**
  - *Затронуто:* `docs/system/contracts/qbittorrent.md`, `cmd/zamazka/downloads_adapter.go`, `cmd/zamazka/analysis_adapter.go`, `internal/usecase/downloads`, `internal/web/downloads.go`, `internal/web/movie_analysis.go`.
  - *Проблема:*
    - в `downloads_adapter.go` и `analysis_adapter.go` HTTP 4xx/5xx маскируются под `ErrQBittorrentUnavailable` / `ErrAnalysisQBittorrentUnavailable` (нарушение `qbittorrent.md`);
    - в `downloads_adapter.go` не обрабатывается `context.Canceled` и не скрывается сырое тело ответа; при таймауте `Delete` пользователю выдаётся ложное «Загрузка не удалена, история не изменялась», хотя сервер мог уже удалить торрент;
    - в `handleDownloadsList` ошибка SQLite (`ListAnimeStatesByHashes`) возвращает HTTP `200` вместо `500`;
    - в `downloads.Service.Delete` сбой `DeletePendingByHash` после успешного `client.Delete` (в том числе из-за отмены HTTP-контекста) отдаёт общее сообщение об ошибке удаления, хотя файлы уже удалены.
  - *Решение:* привести `mapQBDownloadsError` и `mapQBAnalysisError` к контракту `qbittorrent.md` (с отдельным sentinel `ErrDeleteOutcomeUnknown` при таймауте удаления и табличными тестами всех веток); возвращать `500` при ошибке БД в `handleDownloadsList`; вызывать `DeletePendingByHash` через `context.WithoutCancel(ctx)` с коротким таймаутом и отдельным sentinel `ErrHistoryCleanupFailed`.

- [x] **T6 (P1, валидация плана и коллизии). Привести валидацию фильма в соответствие с `series-analysis`**
  - *Затронуто:* `internal/usecase/movieanalysis`, `internal/web/movie_analysis.go`, `internal/web/templates/movie_analysis.html`.
  - *Проблема:*
    - `movieanalysis` не проверяет `Changes` через `domain.ValidateRenamePairsAgainstSnapshot` — коллизия целевого пути с другим файлом торрента пропускается на анализе и в `DryRun`, но падает `422` в `ApplyMovie`;
    - поле `Year` не валидируется (принимаются произвольные строки вроде `"abc"` или `"202199"` → попадают в имя файла и SQLite и дают статус `success`);
    - название из одних запрещённых символов (`":::"`) даёт состояние `conflicts` с пустыми `Conflicts`/`Warnings` (проверка смотрит на `title != ""`, а не `domain.SanitizePathComponent(title) != ""`);
    - `handleMovieApplyPost` делает `strings.TrimSpace` на `main_file`, ломая пути с ведущим/хвостовым пробелом; форма применения в `movie_analysis.html` не использует `enctype="multipart/form-data"` (URL-раздувание `snapshot_json` на крупных Blu-ray раздачах).
  - *Решение:* формировать `InputSnapshot` до `buildRenamePlan` и проверять `Changes` через `domain.ValidateRenamePairsAgainstSnapshot`; валидировать `Year` (`^\d{4}$` или пусто) и `SanitizePathComponent(title) == ""`; убрать `TrimSpace` с путей файлов и перевести форму применения на `multipart/form-data`.

- [x] **T7 (P1, ручной пересчёт, очистка полей и 422). Починить сохранение контекста стратегии и сброс полей в `movie-analysis`**
  - *Затронуто:* `internal/usecase/movieanalysis`, `internal/web/movie_analysis.go`, `internal/web/templates/movie_analysis.html`.
  - *Проблема:*
    - любой `POST /analysis` для фильма форсирует `ManualSubmitted: true` (нет скрытых полей `manual`/`matched_pattern`, в отличие от `series-analysis`), поэтому выбор файла или правка `Title`/`Year` без смены паттерна теряет `FolderPattern`, `MatchedStrategyName` и переводит `ModeAuto` в `ModeManual`;
    - в `resolveMetadata` проверка непустого значения не позволяет пользователю очистить ошибочно авто-извлечённую `Version` (или `Year`);
    - `renderMovieValidationError` (HTTP `422`) перезапускает авто-анализ без сброса `data.HasPlan = false` — на странице с ошибкой валидации остаются активными кнопки «Пробный запуск» и «Применить» от авто-плана, а контекст выбранных ролей и `SnapshotURL` теряется.
  - *Решение:* перенести паттерн `resolveSeriesPostManualSubmitted` и `renderSeriesValidationError` на `movie-analysis`, добавить признак явной отправки метаданных (`MetadataSubmitted`), чтобы очистка `Version`/`Year` срабатывала, и не терять ручные поля в `movieSnapshotURLForRequest`.

- [x] **T8 (P1, стратегии парсера и незавершённая загрузка). Починить `HasRootFolder` и предупреждение `Progress < 1` в `movie-analysis`**
  - *Затронуто:* `internal/mediaparse/movie_parser.go`, `cmd/zamazka/analysis_adapter.go`, `internal/usecase/movieanalysis`, `internal/web/templates/movie_analysis.html`.
  - *Проблема:*
    - в `MovieParser.matchVideoWithStrategy` проверка `if !fileOK && !folderOK` позволяет стратегии с `has_root_folder = true` срабатывать на однофайловых раздачах и при несовпадении `folder_pattern`, если совпал `file_pattern` (расхождение с `docs/system/contracts/parsing-and-naming.md`);
    - `qbMovieAnalysisAdapter` не пробрасывает `Progress`/`State` в `movieanalysis` (в отличие от `series`/`anime`), поэтому недокачанный фильм получает зелёный статус «Получится» без предупреждения; вдобавок блок `IsSuccess` в `movie_analysis.html` не выводит `.Warnings`.
  - *Решение:* требовать наличия корневой папки и совпадения `FolderPattern` при `st.HasRootFolder == true` (по аналогии с `series_parser.go`); пробросить `Progress`/`State`, добавить предупреждение о незавершённой загрузке и вывод `.Warnings` в `IsSuccess`.

- [x] **T9 (P1, противоречивый UI). Устранить конфликт отображения `HasPreparedFinalization` в `download-list`**
  - *Затронуто:* `docs/specs/download-list/design.md`, `internal/usecase/downloads`, `internal/web/downloads.go`, `internal/web/templates/downloads.html`.
  - *Проблема:* при `HasPreparedFinalization == true` и пустой `ProcessingError` `buildAnimeItem` выставляет одновременно `AnimeStatus = StatusProcessing` и `CanRetry = true`. В `downloads.html` это рендерит бейдж «Переупаковывается…», текст «Действия недоступны до завершения фоновой переупаковки.» и активную кнопку «Повторить (retry)». При `ProcessingStatus`, отличном от `processing` и пустой строки, карточка остаётся вовсе без статуса. В `design.md` это состояние не описано.
  - *Решение:* уточнить и согласовать модель состояний `HasPreparedFinalization` в `design.md`, `buildAnimeItem` и `downloads.html` (не показывать `CanRetry` поверх активной фоновой финализации без ошибки, либо явно разделить состояния «идёт финализация» и «требует повтора финализации»).

- [ ] **T10 (P2, краевые случаи парсера и tie-breaker). Согласовать `baseNameWithoutExt` с дефолтной стратегией и детерминировать выбор видео**
  - *Затронуто:* `internal/mediaparse/movie_parser.go`, `internal/infra/config/config.toml`, `internal/usecase/movieanalysis`.
  - *Проблема:*
    - `MovieParser` обрезает расширение (`baseNameWithoutExt`) до матча, из-за чего дефолтная стратегия `%t.%y.%v.%*` из `config.toml` не матчит имя без точки после версии (например, `Matrix.1999.DirectorsCut.mkv`), а ручной паттерн с расширением из `SampleFile` никогда не срабатывает;
    - в `resolveSelectedMain` при равном `Size` двух видеофайлов выбор зависит от порядка ответа qBittorrent (нет tie-breaker `m.Path < bestPath`, как в `seriesanalysis`).
  - *Решение:* согласовать дефолтную стратегию в `config.toml` и поведение `baseNameWithoutExt`/`baseNameWithExt` (с учётом жадности `%v`), добавить `m.Path < bestPath` в `resolveSelectedMain`.

- [ ] **T11 (P2, гигиена веб-слоя, клиента qBittorrent и документации)**
  - *Затронуто:* `internal/web/handler.go`, `internal/web/downloads.go`, `internal/web/movie_analysis.go`, `internal/web/analysis_dispatch.go`, `internal/domain/dto_movie_analysis.go`, `internal/infra/qbittorrent/v3`, `docs/specs/movie-analysis/brief.md`, `docs/specs/movie-analysis/design.md`.
  - *Задачи:*
    - `web`: вынести общую `maxFormBytes` в `handler.go` (убрать заимствование `maxMovieFormBytes` в `downloads.go`); заменить дубликат `defaultMoviePlaceholders()` на `mediaparse.SupportedMoviePlaceholders()`; в `analysis_dispatch.go` заменить вызовы `renderMovieAnalysisBadRequest` на `renderAnalysisErrorPage` с учётом `contentType`; унифицировать обработку ошибки `ParseForm` в `extractAnimeRetryHash`; убрать или задействовать неиспользуемое поле `MovieDiagnosticSnapshot.Errors`;
    - `qbittorrent/v3`: заменить прямой type assertion `*qbtypes.AuthError` на `errors.As`, `time.After` в ретрае — на `time.NewTimer` с `Stop()` и проверкой `ctx.Err()`, ограничить чтение ошибочного тела через `io.LimitReader`;
    - документация `movie-analysis`: актуализировать устаревшие ссылки (`movie_analysis_adapter.go`, `errors_movie_analysis.go`, `ErrMovie*`, «`POST /analysis/apply` возвращает `501`»).
