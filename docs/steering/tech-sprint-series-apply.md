# Технический спринт: доработки `series-analysis` и `apply-processing`

Рабочая очередь исправлений по итогам ревью спецификаций, системных контрактов и реализации контуров `series-analysis` и `apply-processing` (по аналогии с закрытым `tech-sprint-anime.md`). Не заменяет основной `roadmap.md` и не вводит крупные новые возможности — после закрытия всех пунктов файл можно удалить или сжать в `Implementation Notes`.

## Порядок работы

- Пункты проходятся **строго последовательно**, по одному пункту в чистой сессии:
  1. короткое уточнение затронутой спецификации / системного контракта (где отмечено);
  2. реализация и тесты;
  3. `mise run task-check <пакет>...` (и `mise run check` перед коммитом);
  4. независимое ревью по `git diff` и чек-листу пункта;
  5. выборочный коммит и отметка `[x]` в этом файле.

## Задачи спринта

- [x] **T1 (P0, гонка — `R1`). Закрыть TOCTOU в `applyprocessing.ApplyAnime` и `RetryAnimeRemux`**
  - *Затронуто:* `apply-processing`, `anime-processing`, `internal/usecase/applyprocessing`, `internal/usecase/animeprocessing`, `cmd/zamazka/torrent_mutation_guard.go`.
  - *Проблема:* `applySync` держит `lockMutation(ctx, hash)` на весь цикл «проверка снимка → мутации → сохранение истории», но `ApplyAnime` и `RetryAnimeRemux` выполняют `verifyTorrentSnapshot`, `GetRemuxFinalization` и `loadAndVerifyRetryPlan` **вне** лока, а затем вызывают `animeprocessing`, который захватывает тот же нереентрантный `torrentMutationGuard` (прямой захват в `applyprocessing` дал бы deadlock). Между проверкой и захватом лока параллельная мутация (`Delete`, повторный `ApplyAnime`/`RetryAnimeRemux`, фоновая финализация) может изменить файлы, стадию или `anime.plan_json`; `animeprocessing.RetryAnimeRemux` перечитывает `GetAnimeByHash` без повторной сверки `PlanDigest` и `InputSnapshot`.
  - *Решение:* выполнять проверку снимка, стадии и дайджеста плана внутри критической секции под захваченным `lockMutation` (через проверку/callback внутри `animeprocessing` или единый уровень владения локом на границе шлюза).

- [x] **T2 (P0, безопасность/валидация — `D1`). Валидировать `Changes` против `Snapshot.Files` и проверять коллизии путей**
  - *Затронуто:* `apply-processing`, `series-analysis`, `internal/usecase/applyprocessing`, `internal/usecase/seriesanalysis`.
  - *Проблема:* `verifyTorrentSnapshot` сверяет только `Snapshot.FilesFingerprint` с qBittorrent, а перечень `Changes` (`change_src_*`, `change_dst_path_*`) приходит из POST-формы отдельно и не сверяется со снимком. Отсутствуют проверки: наличия каждого `SourcePath` в `Snapshot.Files`; корректности `TargetPath` (запрет `../`, абсолютных путей, пустых/небезопасных компонентов); дубликатов `SourcePath` и коллизий `TargetPath` между эпизодами или с непереименовываемыми файлами (`SkippedFiles`, `UnrecognizedVideos`, `AuxiliaryMediaFiles`); пересекающихся цепочек переименований (`A -> B`, `B -> C`).
  - *Решение:* добавить валидацию `Changes` относительно `Snapshot.Files` до первого `RenameFile` в `applyprocessing` и детекцию коллизий в `seriesanalysis` при сборке плана.

- [x] **T3 (P0, ошибки адаптеров — `B1`). Не маскировать HTTP 4xx/5xx под `503 qBittorrent недоступен`**
  - *Затронуто:* `docs/system/contracts/qbittorrent.md`, `cmd/zamazka/apply_processing_adapter.go`, `cmd/zamazka/analysis_adapter.go`, `internal/usecase/applyprocessing`.
  - *Проблема:* `mapTorrentError` оборачивает любую ошибку, кроме `ErrApplyDownloadNotFound`, в `ErrApplyQBittorrentUnavailable`, из-за чего HTTP `409`/`400`/`500` на `RenameFile` и `SetCategory` превращаются в `503 Service Unavailable`. В обоих адаптерах отсутствует полная классификация по контракту `docs/system/contracts/qbittorrent.md` (`AuthError`, `ConnectionError` `network`/`tls` vs `timeout`, `context.Canceled`, `context.DeadlineExceeded`, отказы сервера HTTP 4xx/5xx без раскрытия сырого тела ответа); в `analysis_adapter.go` все ветки `mapQBAnalysisError` схлопываются в одну ошибку.
  - *Решение:* выровнять `apply_processing_adapter.go`, `analysis_adapter.go` и `mapTorrentError` под единый контракт классификатора ошибок и покрыть все ветки табличными тестами на каждый метод.

- [x] **T4 (P0, стабильность `series-analysis` — `D2`, `B5`). Ограничить `MissingEpisodes` и диагностировать нечисловой сезон**
  - *Затронуто:* `series-analysis`, `internal/usecase/seriesanalysis`, `internal/web/templates/series_analysis.html`.
  - *Проблема:* `findMissingEpisodes` разворачивает все целые от `minEp` до `maxEp` без предела — если в `%e` попадёт год или крупное число (например, `999999`), это вызовет OOM/DoS и раздует HTML-форму скрытыми полями `missing_ep`. Кроме того, нечисловой ручной `Season` (например, `"abc"`) подавляет `mixedSeasons`, но не попадает в `Conflicts`, оставляя только `PlanUnavailableReason`.
  - *Решение:* ограничить детализацию пропусков (интервалами `from..to` или порогом с агрегированной сводкой) и не раздувать POST-форму скрытыми `missing_ep` при большом разрыве; явно фиксировать конфликт при невалидном ручном значении сезона.

- [x] **T5 (P1, поведение `series-analysis` — `D3`, `B2`, `B4`). Контекст стратегии при пересчёте, `422` при ручном паттерне, `E00` и пути**
  - *Затронуто:* `series-analysis`, `docs/system/contracts/analysis-and-plan.md`, `internal/usecase/seriesanalysis`, `internal/mediaparse/series_parser.go`, `internal/web/series_analysis.go`, `internal/usecase/applyprocessing`.
  - *Проблемы:*
    - `D3` (аналог S3 в anime): любой `POST /analysis` для сериала выставляет `ManualSubmitted = true`, что отключает `folder_pattern` стратегии (`folderMeta = nil`), сбрасывает `MatchedStrategyName` и переводит план в `ModeManual` даже при простом выборе основного файла или уточнении метаданных без изменения паттерна.
    - `B2`: `renderSeriesValidationError` (HTTP `422` при `ErrAnalysisMultipleMainVideos`) пересчитывает раздачу с `ManualSubmitted: false`, из-за чего при ручном паттерне теряются `ConflictGroups` и пользователь лишается таблицы выбора спорных серий.
    - `B4`: `ApplySeries` теряет метку `E00` (`if ch.EpisodeNumber > 0`), `parseSeriesRenameChangesFromPost` игнорирует ошибку `strconv.Atoi` и делает `strings.TrimSpace` на `SourcePath`/`TargetPath` (как и `ApplyMovie`/`ApplySeries`).
  - *Решение:* уточнить в спеке `series-analysis` сохранение контекста стратегии при неизменном паттерне; в `422` пересчитывать с исходным ручным паттерном/названием/сезоном и пустым `EpisodeSelections`; исправить `EpisodeNumber >= 0` для `E00`, проверку `strconv.Atoi` и согласовать обработку пробелов в путях с `domain.NormalizeSnapshotPath`.

- [x] **T6 (P1, поведение `apply-processing` — `R2`, `D4`, `D5`, `B3`). Строгая категория, `SavePath`, `waitForTorrentMove` и ошибки `DryRun`**
  - *Затронуто:* `apply-processing`, `docs/system/contracts/analysis-and-plan.md`, `internal/usecase/applyprocessing`, `cmd/zamazka/apply_processing_adapter.go`.
  - *Согласованные продуктовые решения:*
    - **`R2` (подтверждено владельцем):** при синхронном применении фильма/сериала (`applySync`) требовать, чтобы раздача всё ещё находилась в настроенной `pending`-категории (при непустом `pendingCategory`); при несовпадении останавливать применение до мутаций с ошибкой конфликта состояния (HTTP `409`).
    - **`D4` (подтверждено владельцем):** **не** ослаблять проверку `SavePath` целевой категории при `AutoTMM == false`. Отсутствие явных путей категорий считается глобальной проблемой конфигурации — частичные успехи не должны её маскировать; сообщение об ошибке должно явно указывать на необходимость задать каталог категории в настройках qBittorrent (т.к. пустой `savePath` в qBittorrent формально означает путь по умолчанию).
  - *Оставшиеся исправления пункта:*
    - `D5`: заменить строгий `pathsEqual` (`filepath.Clean`) в `waitForTorrentMove` на сопоставление с учётом symlink и регистронезависимости ФС (по аналогии с `animeprocessing/paths.go`); заполнять `RemainingSteps` (включая шаг сохранения истории) при сбое ожидания переноса.
    - `B3`: не проглатывать молча ошибку `GetDownload` (и `GetCategorySavePath` при `AutoTMM`) в `executeSyncDryRun` — добавлять явное предупреждение в `DryRun` (или явно возвращать ошибку недоступности/отсутствия загрузки, уточнив контракт в спеке).

- [x] **T7 (P2, гигиена — `B6`). Мелкий техдолг веб-слоя и `applyprocessing`**
  - *Затронуто:* `internal/web/analysis_dispatch.go`, `internal/web/series_analysis.go`, `internal/web/templates/series_analysis.html`, `internal/usecase/applyprocessing/sync_apply.go`.
  - *Задачи:*
    - `renderAnalysisFormError` (`413` / битая форма) должен рендерить шаблон и ссылку «Назад» по фактическому типу контента (`kino`/`serial`/`anime`), а не всегда `movieAnalysis`;
    - удалить дублирующую локальную `newUUIDv7()` в `sync_apply.go` и использовать `domain.NewUUIDv7()`;
    - заменить дублированный рендер `501 handoff_unavailable` в `handleSeriesApplyPost` на общий `renderApplyUnavailableHandoff`;
    - перевести форму подтверждения плана сериала в `series_analysis.html` на `multipart/form-data` (по аналогии с крупными аниме-формами), чтобы снизить раздувание URL-encoding на сезонах с большим числом серий.

- [x] **T8 (P2, линт). Устранить 2 предсуществующих `gocyclo`-предупреждения в `internal/usecase/animeprocessing`**
  - *Затронуто:* `internal/usecase/animeprocessing/flat_rename.go` (`computeIgnoreSubdirs`, сложность 17 > 15) и `internal/usecase/animeprocessing/remux.go` (`collectSupersededRemuxArtifacts`, сложность 16 > 15).
  - *Причина:* предупреждения выявлены при прогоне `golangci-lint` в ходе `T1` и блокируют полностью зелёный `mise run check`.
  - *Решение:* выделить небольшие чистые хелперы без изменения поведения, чтобы вернуть цикломатическую сложность обеих функций в предел `<= 15`.

## Смежный кандидат в отдельное уточнение (`welcome`)

- [ ] **W1 (`welcome`, требует отдельного уточнения спеки). Отображение путей категорий qBittorrent на экране «Обзор»**
  - *Контекст:* по решению владельца из `D4` ненастроенные пути категорий — глобальная проблема конфигурации, которую не нужно маскировать.
  - *Идея:* расширить таблицу «Категории qBittorrent» в `welcome` фактическими `SavePath` из qBittorrent; если категория отсутствует в qBittorrent или её `SavePath` пуст — подсвечивать соответствующий блок/ячейку (например, красной пунктирной рамкой с явной подписью «путь не задан»).
  - *Что уточнить в спеке `welcome` до кода:* источник путей (однократное чтение при стартовом подключении или read-only запрос при открытии обзора), поведение в режиме «Только Обзор» при недоступности qBittorrent (не дублировать красную ошибку на каждую строку — показывать нейтральный статус «не получено»), а также проверку пересечения `pending`/`enriched` для аниме.
