# Research & Design Decisions: redownload

## Summary
- **Feature**: `redownload`
- **Discovery Scope**: Complex Integration (стыкует `domain`, `config`, `environment`, `db`, `downloads`, `applyprocessing`, `animeprocessing`, `historyfs`, `mediaparse`, `remuxer`, `web` и `cmd/zamazka`)
- **Key Findings**:
  - В qBittorrent 5 поле `SavePath` обычно общее для всех раздач одной категории, поэтому сопоставление должно опираться на каталог содержимого (`ContentPath`) / общую корневую папку и нормализованный состав исходных файлов и размеров из неизменного `InputSnapshot` внутри `plan_json` (с учётом `EnrichmentFact.SourcePath` до переноса категории).
  - Таблица `anime_remux_episodes` является временным чекпоинтом незавершённой/сбойной переупаковки и штатно очищается в `PublishRemuxCompletion`; для `redownload` единственным постоянным источником прежнего состава эпизодов, дорожек, шрифтов и размеров исходных файлов служат `plan_json`, `history_result_json` и `external_files`.
  - Действующий `domain.BuildEpisodeFingerprint` (`anime-episode-fp/v2`) не включает размеры исходных файлов; для инкрементальной переупаковки перезагрузки необходима отдельная проверка совпадения размеров исходных видео, дорожек и шрифтов (вместе с композицией на внутренних путях и целостностью готового MKV).
  - Чтобы избежать «лимба» и дублирования записей истории при обновлении, синхронные сценарии (`kino`, `serial`, `anime flat_rename`) выполняют атомарную замену хеша в одной транзакции SQLite, а фоновый `anime remux` использует двухфазную схему: прежняя завершённая строка остаётся нетронутой на время работы `mkvmerge` и атомарно обновляется в `PublishRemuxCompletion` под двойной детерминированной блокировкой `MutationGuard` по обоим хешам.
  - Внешние утилиты обновления торрентов часто сохраняют прежнюю целевую категорию (`series`/`movie`/`ani-ready`), поэтому поиск перезагрузок сканирует обе категории (`pending` и `target`) с кросс-типовым исключением завершённых хешей (`serial ∪ kino ∪ anime` через `db.ListCompletedHashes`) и тихим пропуском несовпавших/ручных/забытых раздач из целевых категорий; контракт к внешним утилитам зафиксирован в [external-redownload.md](../../operations/external-redownload.md).
  - Для незарегистрированной загрузки, уже находящейся в целевой категории, обогащение (`applyprocessing` и `animeprocessing` `flat_rename`) пропускает `SetCategory` и ожидание переноса `AutoTMM`, выполняя переименование на месте; для `remux` сохраняется блокировка перекрытия каталогов (`BlockRemuxTargetOverlap` + `validateDistinctTargetDir`).
  - Список «Загрузки» объединяет обычные раздачи категории ожидания и обнаруженные перезагрузки из целевой категории, сортируется по `AddedOn DESC, Name ASC, Hash ASC` и показывает адаптивный серверный фильтр `Все · Перезагрузки · Обычные` (без JS) только при `RedownloadCount > 0`.
  - Удаление из «Загрузок» защищено двумя слоями: проверкой `IsCompletedHash` по всем трём типам контента (`ErrDeleteCompletedForbidden`) и проверкой принадлежности торрента из целевой категории к обнаруженным перезагрузкам (чтобы случайные ручные раздачи в целевых категориях нельзя было удалить через `/downloads/delete`).
  - При смене имени корневой папки (`[1-8]` → `[1-9]`) актуальные собственные `external_files` (`poster_file`, `nfo_file`, `.ignore`) перепривязываются, а устаревшие очищаются существующим `historyfs.Cleaner` (`os.Root` + строгая сверка `FileIdentity`).
  - Страница результата `DryRun` (`apply_result.html` / `anime_result.html`) должна получать `ApplyActionURL = /redownload/apply`, чтобы последующее подтверждение «Применить» не теряло контекст замены существующей записи истории (`ReplaceHistory`).

## Research Log

### Сопоставление каталогов qBittorrent (`SavePath` vs `ContentPath`) и трёх видов изменений
- **Context**: При аудите `internal/infra/qbittorrent/types/downloads.go`, `internal/infra/db/repository.go` и `internal/usecase/applyprocessing/sync_apply.go` подтвердилось, что `SavePath` в qBittorrent является корнем категории (например, `/downloads/sonarr`), одинаковым для разных сериалов.
- **Sources Consulted**: `internal/infra/qbittorrent/types/downloads.go`, `internal/domain/snapshot.go`, `internal/domain/processing_history.go`, `internal/infra/db/repository.go`.
- **Findings**:
  - У раздачи с общей корневой папкой онгоинга имя этой папки может меняться при обновлении (например, `Show [1-8]` → `Show [1-10]`). Нормализация относительных путей с отсечением общей корневой папки (`innerPath`) позволяет точно сопоставить прежние файлы и распознать все три вида изменений.
  - Для однофайловых раздач (фильмы и серии без папки) корневой папки нет, поэтому сравнение опирается на нормализованное имя/расширение файла, `ContentPath` и подтверждённый `SourcePath` из факта истории.
  - Классификация изменений покрывает: `size_changed` (те же внутренние имена, изменился размер хотя бы одного файла), `files_added` (все или большинство прежних имён сохранены, добавлены новые файлы), `files_renamed` (количество файлов совпадает, мультимножество размеров совпадает полностью, имена изменились), а также вспомогательный `identical_files` (полное совпадение состава и размеров под новым хешем).
  - При несовпадении `SourcePath`/`ContentPath` (или совпадении только на уровне общего `SavePath` категории) одного совпадения имени папки недостаточно: требуется подтверждённое сходство исходного состава/размеров (пересечение по внутренним именам ≥ 50% прежних файлов либо полное совпадение мультимножества размеров при равном числе файлов). Несколько подтверждённых кандидатов переводят результат в `ambiguous` (безопасный отказ).
- **Implications**: Неиспользуемые `FindSerialByPath`, `FindKinoByPath`, `FindAnimeByPath` и фильтрующие `WHERE orphaned = 0` индексы `idx_*_orphaned_path` заменяются выборкой всех опубликованных завершённых записей типа (`ListCompletedForRedownload`), включая `orphaned = 1`.

### Проверка 100% завершённости загрузки в qBittorrent 5
- **Context**: Требование `1.1` запрещает автоматическое и ручное применение перезагрузки для недокачанных или проверяемых загрузок.
- **Sources Consulted**: `docs/system/contracts/qbittorrent.md`, `internal/infra/qbittorrent/types/downloads.go`.
- **Findings**:
  - Одной проверки `Progress >= 1.0` недостаточно, так как состояния `checkingUP`, `checkingDL`, `checkingResumeData`, `moving`, `allocating`, `metaDL`, `missingFiles`, `error` не гарантируют готовность файлов.
  - Безопасный белый список завершённых состояний qBittorrent 5 (в нижнем регистре): `uploading`, `stalledup`, `queuedup`, `forcedup`, `pausedup`, `stoppedup` при условии `Progress >= 1.0`.
- **Implications**: Общий чистый предикат `domain.IsDownloadCompleteForRedownload(progress, state)` используется во всех местах (список «Загрузки», экран 10 «Перезагрузка», ручное применение и фоновый цикл `auto`).

### Постоянные данные завершённой переупаковки и проверка размеров исходных файлов
- **Context**: При чтении `internal/infra/db/processing_history.go` обнаружено, что `PublishRemuxCompletion` удаляет строки из `anime_remux_episodes`.
- **Sources Consulted**: `internal/infra/db/processing_history.go`, `internal/domain/anime_remux.go`, `internal/usecase/animeprocessing/remux.go`, `internal/infra/remuxer/`.
- **Findings**:
  - Постоянные данные завершённого `remux` всегда доступны в `anime.plan_json` (`AnimeEnrichmentPlan` + исходный `InputSnapshot` с точными размерами всех файлов), `anime.history_result_json` (`EnrichmentFact.TargetPath`, `Renames`, `Scopes`) и `external_files` (`remux_episode`, `remux_poster`, `remux_extra`, `FileIdentity`).
  - `BuildEpisodeFingerprint` сравнивает только итоговое имя, путь видео, упорядоченные дорожки (тип, путь, язык, группа) и шрифты. Если в новой загрузке заменён файл с тем же именем и другим размером, отпечаток совпал бы ложно.
- **Implications**: В `internal/domain/redownload_remux.go` вводится чистая функция оценки переиспользования эпизода для перезагрузки: она сопоставляет композицию эпизода по внутренним путям (с отсечением меняющейся корневой папки), сверяет точные размеры исходных видео, дорожек и шрифтов (из старого `InputSnapshot` и нового `InputSnapshot`), проверяет расчётный целевой путь по актуальной целевой категории и подтверждает целостность готового MKV через `remuxer.MKVChecker.CheckMKV` (опираясь на размер из `external_files.Identity.Size`). Эта же функция переиспользуется в `animeprocessing`, чтобы исключить расхождение логики между планированием и исполнением.

### Безопасная замена существующей записи истории без дублей и «лимба»
- **Context**: Требование `4.4` предписывает обновлять существующую запись истории новым хешем (со снятием `orphaned`, если он был выставлен), когда старый хеш фактически отсутствует в qBittorrent (даже если сканер потеряшек ещё не сработал или отключён).
- **Sources Consulted**: `internal/infra/db/processing_history.go`, `internal/usecase/applyprocessing/sync_apply.go`, `internal/usecase/animeprocessing/flat_rename.go`, `internal/usecase/animeprocessing/remux.go`, `cmd/zamazka/torrent_mutation_guard.go`.
- **Findings**:
  - Существующие `SaveCompletedKino`, `SaveCompletedSerial`, `SaveCompletedFlatRename` выполняют `ON CONFLICT(torrent_hash)` и создадут вторую строку при новом хеше.
  - Для фонового `remux` вызов `SaveAnime` с заменой хеша в момент старта испортил бы прежнюю завершённую карточку в случае сбоя `mkvmerge`.
  - В `animeprocessing.loadRemuxOwnershipContext` целевые пути в `external_files`, принадлежащие `OldHash`, при отсутствии контекста замены были бы отклонены как чужие (`ErrAnimeProcTargetPathConflict`).
- **Implications**:
  - Вводится доменная структура `domain.HistoryReplaceTarget{Key, OldHash, ExpectedRevision}` (`json:"replace_history,omitempty"`).
  - При `ReplaceHistory != nil` блокируются оба хеша (`OldHash` и `NewHash`) через `MutationGuard` в детерминированном лексикографическом порядке (исключает взаимоблокировки).
  - Для `kino`, `serial`, `anime flat_rename`: после успешных внешних мутаций вызываются транзакционные `ReplaceCompleted*Hash`, которые сверяют `(id, old_hash, expected_revision)`, обновляют `torrent_hash = new_hash`, `orphaned = 0`, метаданные/факт/план/ревизию и переносят владение `external_files` (удаляя несуществующие более записи и сохраняя живые `poster_file`/`nfo_file` на диске с обновлением `torrent_hash`).
  - Для `anime remux`: новая фоновая сборка хранится в `anime` под временной строкой `new_hash` (`applied = 0`, `processing_status = 'processing'`) без изменения старой завершённой строки; в `animeprocessing` пути из `external_files`, принадлежащие `OldHash`, считаются допустимыми для переиспользования и не считаются конфликтом. В момент `PublishRemuxCompletion`, если стадия содержит `ReplaceHistory`, транзакция сверяет старую завершённую строку `(id, old_hash, expected_revision)`, удаляет временную строку `new_hash`, атомарно переносит публикацию и новый хеш в существующую строку `id` (с `orphaned = 0`), перепривязывает `external_files` и очищает временные чекпоинты `anime_remux_episodes`.

### Синхронизация маршрута подтверждения после `DryRun`
- **Context**: `apply_result.html` и `anime_result.html` отправляют форму подтверждения из `DryRun` на `ApplyActionURL` (по умолчанию `/analysis/apply`).
- **Sources Consulted**: `internal/web/apply_processing.go`, `internal/web/anime_processing.go`, `internal/web/templates/apply_result.html`, `internal/web/templates/anime_result.html`.
- **Findings**: В `/analysis/apply` нет проверок перезагрузки (живой старый торрент, актуальный `ReplaceHistory`), а `buildMovieDryRunHiddenFields` / `buildSeriesDryRunHiddenFields` не сериализуют `replace_history`.
- **Implications**: Для перезагрузки `ApplyActionURL` устанавливается в `{prefix}/redownload/apply`, а скрытые поля несут `type`, `hash`, `old_id`, `old_hash`, `expected_revision` (и `plan_json` для `anime`). Повторный `POST /redownload/apply` с `dry_run=0` заново проверяет все предохранители, отпечаток `InputSnapshot` и наличие старого хеша в qBittorrent перед запуском.

### Конфигурация `redownload.scan_min` и защита фонового `auto` от зацикливания
- **Context**: Решение владельца `3А`: добавить необязательный `redownload.scan_min` (дефолт `5` минут) без ломки существующих пользовательских `config.toml` и показывать его на «Обзоре» при `strategy = "auto"`.
- **Sources Consulted**: `internal/infra/config/config.go`, `internal/infra/config/load_error.go`, `internal/infra/config/config.toml`, `cmd/zamazka/welcome_info.go`, `internal/web/welcome.go`.
- **Findings**:
  - В `config.Load` при отсутствии `redownload.scan_min` (`!v.IsSet("redownload.scan_min")`) безопасно подставляется `defaultRedownloadScanMin = 5`. При явном задании ключа проверяется `>= 1` (`errPositiveMinutes`), а несовпадение типа завершает загрузку (`WeaklyTypedInput = false`).
  - В фоновом режиме `auto` если попытка применения для `(hash, filesFingerprint)` завершилась ошибкой (например, нехватка места, отсутствие `mkvmerge`, отказ qBittorrent), без запоминания фоновый цикл повторял бы её каждые `scan_min` минут.
- **Implications**: `redownload.Service` хранит в памяти карту последних неудачных автопопыток `failedAuto map[string]string` (`hash -> filesFingerprint`); при изменении состава/размеров файлов (новый отпечаток) или явном ручном запуске попытка снова разрешена.

### Поиск в целевых категориях и кросс-типовое исключение завершённых хешей
- **Context**: Требования `5.1` и `5.2` расширяют обнаружение перезагрузок на целевые (обогащённые) категории (`series`, `movie`, `ani-ready`), не затрагивая ручные и забытые раздачи.
- **Sources Consulted**: `internal/infra/config/config.go` (`validateCategories`), `internal/infra/db/processing_history.go`, `internal/usecase/downloads/service.go`.
- **Findings**:
  - `validateCategories` проверяет уникальность только среди категорий ожидания; целевые категории могут разделять имя между типами контента и содержать раздачи, добавленные вручную мимо `zamazka`.
  - В `processing_history.go` единые предикаты завершённости заданы для всех трёх таблиц (`kinoCompletedPredicate`, `serialCompletedPredicate`, `animeCompletedPredicate`).
- **Implications**: В `db/redownload.go` добавляются `ListCompletedHashes(ctx)` (`UNION` всех завершённых хешей `kino ∪ serial ∪ anime`) и точечный `IsCompletedHash(ctx, hash)`. Перед сопоставлением исключаются все завершённые хеши независимо от типа контента, а несовпавшие или незавершённые раздачи из целевых категорий тихо пропускаются без ошибок и без попадания в «Загрузки».

### Работа на месте для незарегистрированных загрузок из целевой категории
- **Context**: Требования `5.3`, `5.4` и `5.5` определяют разбор как новой, переименование на месте без повторного `SetCategory` и защиту переупаковки от перекрытия каталогов.
- **Sources Consulted**: `cmd/zamazka/analysis_adapter.go`, `internal/usecase/applyprocessing/sync_apply.go`, `internal/usecase/animeprocessing/flat_rename.go`, `internal/usecase/animeprocessing/paths.go`.
- **Findings**:
  - `qbAnalysisClient.getDownload` сейчас ищет только в `pendingCategory`, а `applyprocessing.executeSyncApply` возвращает `ErrApplyCategoryMismatch`, если `dl.Category != pendingCategory`.
  - `applyprocessing.executeSyncMutations` и `animeprocessing.applyFlatRenameChanges` безусловно вызывают `SetCategory` и при `AutoTMM` ожидают перенос каталога.
  - `animeprocessing.validateDistinctTargetDir` уже блокирует `remux` при пересечении `sourceDir` с `categorySavePath` или `targetDir`.
- **Implications**: `qbAnalysisClient` сначала проверяет `pendingCategory`, затем `targetCategory` только при `!IsCompletedHash(ctx, hash)`. В `applyprocessing` и `animeprocessing` (`flat_rename`) при `dl.Category == targetCategory && !IsCompletedHash(ctx, hash)` пропускаются `SetCategory` и `waitForTorrentMove`; в планировщике `redownload` добавляется явный `BlockRemuxTargetOverlap` в пару к `validateDistinctTargetDir`.

### Хронология `added_on DESC` и адаптивный серверный фильтр в «Загрузках»
- **Context**: Требование `5.6` и обновлённый мокап `docs/design/mockups/redownload.html` задают хронологический порядок и 3-кнопочный адаптивный фильтр без клиентского JS.
- **Sources Consulted**: `internal/infra/qbittorrent/types/downloads.go`, `internal/infra/qbittorrent/v3/downloads.go`, `internal/usecase/downloads/service.go`, `internal/web/downloads.go`, `internal/web/templates/downloads.html`.
- **Findings**:
  - `qbtypes.Download` не декодирует `added_on`, а `/api/v2/torrents/info` вызывается без `sort`.
  - Поскольку экран «Загрузки» объединяет раздачи категории ожидания и обнаруженные перезагрузки из целевой категории, сортировка только на стороне qBittorrent не обеспечит единый порядок после слияния.
- **Implications**: Добавить `AddedOn int64` (`json:"added_on"`) в `qbtypes.Download`, пробросить его через адаптеры и выполнять детерминированную сортировку в памяти (`AddedOn DESC, Name ASC, Hash ASC`). Адаптивный фильтр `Все · Перезагрузки · Обычные` (`?type=<t>&filter=all|redownload|regular`) рендерится сервером только при `RedownloadCount > 0`.

### Перепривязка и безопасная очистка устаревших `external_files` при смене имени корневой папки
- **Context**: Требование `4.4` и контракт [external-redownload.md](../../operations/external-redownload.md) описывают остающиеся после `deleteFiles = true` внешние файлы приложения (`poster.jpg`, `.nfo`, `.ignore`).
- **Sources Consulted**: `internal/infra/historyfs/cleanup.go`, `internal/usecase/animeprocessing/flat_rename.go`, `internal/infra/db/processing_history.go`.
- **Findings**:
  - При `deleteFiles = true` qBittorrent удаляет только файлы торрента. В `historyfs.Cleaner` уже реализованы безопасные операции через `os.Root` со строгой проверкой `FileIdentity` и удалением только пустых частных каталогов (`Cleanup`).
  - Для `animeprocessing` уже подключён `s.cleaner`; в `applyprocessing` опциональный `ScopeCleaner` ранее не требовался.
- **Implications**: Транзакционные `ReplaceCompleted*Hash` возвращают список устаревших `external_files` (чьи каталоги/пути больше не относятся к новой корневой папке) как `[]domain.HistoryScope`. После успешного коммита БД `applyprocessing` (через опциональный `SetScopeCleaner(historyfs.New())`) и `animeprocessing` (через существующий `s.cleaner`) выполняют безопасную очистку со строгой проверкой `FileIdentity`, возвращая лишь нефатальное предупреждение при ошибке уборки.

## Architecture Pattern Evaluation

| Option | Description | Strengths | Risks / Limitations | Notes |
|---|---|---|---|---|
| Отдельный пакет `internal/usecase/redownload` + переиспользование `applyprocessing` / `animeprocessing` | Чистая доменная логика сопоставления и reuse в `internal/domain`, оркестрация и фон в `usecase/redownload`, исполнение через существующие шлюзы с `ReplaceHistory` | Нулевое дублирование `DryRun`, `AutoTMM`, `mkvmerge`, `MutationGuard` и публикаций фактов; строгая совместимость с `depguard` | Требует точечных расширений `applyprocessing`, `animeprocessing` и `db` для `ReplaceHistory` | Выбранный вариант |
| Изолированный конвейер исполнения внутри `redownload` | Собственные вызовы `RenameFile`, `SetCategory`, `mkvmerge` и публикации SQLite | Не трогает `applyprocessing` и `animeprocessing` | Массовое дублирование логики безопасности, `os.Root`, финализации `remux` и высокий риск расхождения поведения | Отклонён |
| Обновление `anime_remux_episodes` для постоянных данных | Перестать очищать `anime_remux_episodes` при `PublishRemuxCompletion` | Проще читать эпизоды при `redownload` | Меняет контракт `processing-history` и смешивает временный чекпоинт со стабильным фактом; не решает проблему размеров исходных файлов | Отклонён (отдельное ревью стыка `post-actions` вынесено в `roadmap.md`) |

## Design Decisions

### Decision: Двухфазная замена хеша для `anime remux`
- **Context**: Переупаковка работает асинхронно в фоне через `mkvmerge` и может упасть на середине или при перезапуске.
- **Alternatives Considered**:
  1. Заменять `torrent_hash` в существующей строке при старте `remux`.
  2. Держать временную строку `new_hash` (`applied = 0`) на время сборки и атомарно переносить публикацию в существующую строку `id` при `PublishRemuxCompletion`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Если `mkvmerge` упадёт или приложение перезапустится, существующая завершённая карточка истории (`old_hash`) остаётся полностью целой, а незавершённая попытка видна в «Загрузках → Аниме» для `retry` или удаления без «лимба».
- **Trade-offs**: Чуть сложнее SQL-логика `PublishRemuxCompletion` и требуется двойная блокировка `MutationGuard` по `(old_hash, new_hash)`.
- **Follow-up**: Проверить в интеграционном тесте сценарии успеха, сбоя на середине и восстановления подготовленной финализации (`RecoverRemuxFinalizations`).

### Decision: Совпадение по внутренним путям и размерам исходных файлов из `InputSnapshot`
- **Context**: В qBittorrent `SavePath` общий для категории, а корневая папка онгоинга часто меняет суффикс диапазона серий.
- **Alternatives Considered**:
  1. Точное сравнение `save_path` (как в старых `Find*ByPath`).
  2. Нормализация относительных путей с отсечением общей корневой папки + проверка `SourcePath`/`ContentPath` + сверка состава и размеров по `InputSnapshot`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Покрывает и общий каталог категории, и смену каталога при переводе категории в qBittorrent, и обновление имени корневой папки онгоинга, защищая от ложных срабатываний на одноимённые каталоги разных раздач.
- **Trade-offs**: Необходимо загружать завершённые кандидаты типа контента из SQLite (при локальной медиатеке число записей невелико — десятки/сотни, а JSON декодируется быстро).
- **Follow-up**: Убедиться в тестах на все 3 вида изменений, смену корневой папки, однофайловые фильмы, неоднозначность и недостаточное сходство.

### Decision: Детерминированная сортировка в памяти (`AddedOn DESC, Name ASC, Hash ASC`) после слияния
- **Context**: В разделе «Загрузки» объединяются элементы из категории ожидания и обнаруженные перезагрузки из целевой категории (`5.6`).
- **Alternatives Considered**:
  1. Передавать `sort=added_on&reverse=true` в `/api/v2/torrents/info` и доклеивать целевые перезагрузки в конец или начало.
  2. Декодировать `AddedOn` и выполнять общую сортировку объединённого списка в памяти.
- **Selected Approach**: Вариант 2.
- **Rationale**: Обеспечивает честную единую хронологию независимо от источника категории и тай-брейки при одинаковом `added_on`, не требуя изменения query-параметров `v3`.
- **Trade-offs**: Минимальные накладные расходы на сортировку десятков элементов в памяти.
- **Follow-up**: Проверить в тестах `downloads.Service` и `web/downloads_test.go` на смешанном списке из обеих категорий.

### Decision: Двухслойная защита удаления для перезагрузок из целевой категории
- **Context**: Симметричная кнопка `Удалить…` на карточке перезагрузки из целевой категории не должна позволять случайно удалить готовую запись истории или постороннюю ручную раздачу (`5.3`).
- **Alternatives Considered**:
  1. Разрешить удаление любого торрента из целевой категории, если его хеш не в истории.
  2. Проверять и отсутствие хеша в завершённой истории всех трёх типов (`IsCompletedHash` → `ErrDeleteCompletedForbidden`), и подтверждённое совпадение перезагрузки (`IsTargetRedownload`) перед разрешением `GetDeleteCandidate`/`Delete`.
- **Selected Approach**: Вариант 2.
- **Rationale**: Сохраняет строгую границу `download-list` (нельзя удалять посторонние ручные раздачи в `series`/`movie`/`ani-ready` подбором URL) и исключает случайное удаление уже обогащённой раздачи.
- **Trade-offs**: Дополнительный read-only вызов проверки кандидата при открытии/подтверждении удаления из целевой категории.
- **Follow-up**: Покрыть тестами `ErrDeleteCompletedForbidden` (`HTTP 409`) и `ErrDownloadNotFound` (`HTTP 404`) для ручной раздачи.

### Decision: Отказ от автоповтора для сбойных `(hash, filesFingerprint)` в фоне
- **Context**: При `redownload.strategy = "auto"` временная или постоянная ошибка (нет места, нет `mkvmerge`, отказ qBittorrent) не должна спамить нагрузкой каждый тик.
- **Alternatives Considered**:
  1. Повторять попытку каждый тик `scan_min`.
  2. Запоминать `(hash -> filesFingerprint)` в памяти до изменения состава файлов или ручного запуска.
- **Selected Approach**: Вариант 2.
- **Rationale**: Исключает бесконечный цикл ошибок без создания новых таблиц/журналов в БД (по правилу `development.md`).
- **Trade-offs**: После устранения внешней проблемы (например, освобождения места) пользователь либо запускает обработку вручную с экрана «Перезагрузка», либо перезапускает приложение.
- **Follow-up**: Проверить в модульных тестах `ScanAuto` сброс блокировки при смене `filesFingerprint`.

## Risks & Mitigations
- **Взаимоблокировка при двойной блокировке `MutationGuard` (`old_hash`, `new_hash`)** — захватывать блокировки строго в отсортированном порядке (`min`, `max`), при совпадении хешей брать один замок, при ошибке захвата второго освобождать первый.
- **Ложная перезапись чужого файла при `remux` перезагрузки** — в `animeprocessing` разрешать только целевые пути, принадлежащие именно `ReplaceHistory.OldHash` (а не произвольному другому хешу); пути остальных загрузок и неопознанные файлы на диске по-прежнему дают `ErrAnimeProcTargetPathConflict`.
- **Потеря контекста `ReplaceHistory` при переходе `DryRun → Применить`** — единый маршрут `POST /redownload/apply` с повторной проверкой `InputSnapshot`, `IsDownloadCompleteForRedownload` и фактического отсутствия старого хеша в qBittorrent.
- **Ложная пометка старого живого торрента из-за временной ошибки `GetDownloads`** — любая ошибка чтения из qBittorrent немедленно прерывает оценку и фоновый цикл без мутаций и без вывода статуса «отсутствует».
- **Расхождение `redownload` и `animeprocessing` в оценке переиспользования эпизодов** — вынести расчёт в единственную чистую функцию `domain.EvaluateRemuxRedownloadReuse`.
- **Общая целевая категория для нескольких типов контента** — исключать хеши из объединённого множества `ListCompletedHashes` (`kino ∪ serial ∪ anime`) до сопоставления, чтобы готовая запись одного типа не появлялась как «новая перезагрузка» в другом типе.
- **Устаревшие собственные внешние файлы после смены имени корневой папки** — удалять только записи, возвращённые транзакцией `ReplaceCompleted*Hash`, через `historyfs.Cleaner` со строгим `FileIdentity` и `os.Root`; при ошибке уборки выдавать нефатальное предупреждение, не откатывая успешно заменённую историю.

## References
- [brief.md](brief.md) — актуализированная постановка `redownload` и решения владельца (`1А`, `2А`, `3А`).
- [requirements.md](requirements.md) — утверждённые требования `1.1–5.6`.
- [external-redownload.md](../../operations/external-redownload.md) — эксплуатационные требования к внешним утилитам обновления торрентов (`Р-1`–`Р-6`).
- [screen-map.md](../../design/screen-map.md) и [redownload.html](../../design/mockups/redownload.html) — навигация и визуальный мокап.
- [analysis-and-plan.md](../../system/contracts/analysis-and-plan.md) — контракт `InputSnapshot`, планов и `DryRun`.
- [data-model.md](../../system/data-model.md) — схема SQLite (`001_init.up.sql`).
- [qbittorrent.md](../../system/contracts/qbittorrent.md) — контракт адаптера qBittorrent 5.
- [ADR-001](../../system/decisions/ADR-001-analysis-processing-boundary.md), [ADR-002](../../system/decisions/ADR-002-server-rendered-web-ui.md), [ADR-005](../../system/decisions/ADR-005-completed-enrichment-facts.md).
