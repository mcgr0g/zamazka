# Журнал исследования и проектных решений: anime-processing

---
**Назначение:** Фиксация результатов исследования кодовой базы и внешних интерфейсов, архитектурных сопоставлений, синтеза решений и компромиссов, лежащих в основе `design.md`.
---

## Summary
- **Feature**: `anime-processing`
- **Discovery Scope**: Extension + Complex Integration (новый чистый прикладной пакет `internal/usecase/animeprocessing`, расширение адаптеров `qbittorrent`, `remuxer`, `db`, `domain`, `web` и сборки в `cmd/zamazka`)
- **Key Findings**:
  1. Legacy-пакет `internal/usecase/processor` (`processAnimePipeline`) полностью оторван от `animeanalysis`: игнорирует `AnimeEnrichmentPlan`, перезаписывает дубликаты видео, не переносит внешние дорожки/постер/`extra` в `flat-rename`, не выставляет `SavePath` для `remux`, работает синхронно и сохраняет `req.TorrentHash` в `save_path`. В соответствии со `structure.md` новая реализация выносится в чистый пакет `internal/usecase/animeprocessing` без добавления кода в `processor`.
  2. `internal/infra/qbittorrent/v3` уже реализует авторизацию и заголовки qBittorrent 5 (`Origin`/`Referer`), но не имеет чтения путей категорий (`/api/v2/torrents/categories`) и управления тегами (`/api/v2/torrents/createTags`, `addTags`, `removeTags`), а `SetCategory` и `RenameFile` передают параметры через query string вместо form body и не маппят `403` в `AuthError`.
  3. Зависимости `golang.org/x/sys` и `golang.org/x/text` уже присутствуют в `go.mod`, что позволяет реализовать кроссплатформенную проверку диска и индексных дескрипторов (`unix.Statfs` / `windows.GetDiskFreeSpaceEx`) и перекодировку не-UTF-8 текстовых субтитров без внешних утилит и новых сторонних пакетов.

## Research Log

### 1. Граница между `anime-analysis`, `anime-processing` и `apply-processing`
- **Context**: `anime-analysis` уже реализован и формирует `domain.AnimeEnrichmentPlan`, а `internal/web` содержит опциональные хуки `AnimeApplyHandler` и `AnimeRetryHandler`, сейчас возвращающие `501 Not Implemented`. Требуется встроить исполнение аниме до реализации общей спецификации `apply-processing`.
- **Sources Consulted**: `docs/specs/anime-analysis/design.md`, `docs/specs/apply-processing/requirements.md`, `docs/steering/roadmap.md`, `internal/web/handler.go`, `internal/web/anime_analysis.go`.
- **Findings**:
  - `animeanalysis` рассчитывает `BuildFingerprint` (SHA-256) для каждого эпизода и читает `anime_remux_episodes` через `GetIncompleteRemux`, но не сохраняет план и не выполняет сборку.
  - В форме подтверждения на `anime_analysis.html` отсутствует выбор стратегии (`flat_rename` / `remux`), хотя требование `1.1` требует позволять выбор стратегии со значением по умолчанию из настроек.
  - `apply-processing` отвечает за общую проверку отпечатка `InputSnapshot` перед побочными эффектами для всех типов контента, тогда как `anime-processing` владеет самой механикой `flat_rename`, фоновой переупаковки `remux`, проверкой каталогов/ресурсов и поэпизодным повтором.
- **Implications**:
  - `internal/usecase/animeprocessing` проектируется как самостоятельный прикладной сервис с методами `ProcessAnime(ctx, AnimeProcessRequest)` и `RetryAnimeRemux(ctx, hash)` — это позволяет подключить `POST /analysis/apply` (для `type=anime`) и `POST /anime/retry` сразу в рамках `anime-processing`, а при последующей реализации `apply-processing` обернуть вызов проверкой отпечатка снимка без переписывания логики переупаковки и `flat_rename`.

### 2. HTTP WebUI API qBittorrent 5 (категории, теги, переименование)
- **Context**: Требования `1.2–1.4`, `2.1–2.5` и `4.4` опираются на получение `savePath` целевой категории, переименование файлов торрента, смену категории при `flat_rename` и создание/присвоение тега `zamazano` при `remux`.
- **Sources Consulted**: `docs/system/contracts/qbittorrent.md`, `internal/infra/qbittorrent/types/`, `internal/infra/qbittorrent/v3/`, документация qBittorrent WebUI API v2.
- **Findings**:
  - `GET /api/v2/torrents/categories` возвращает JSON-словарь `{ "<name>": { "name": "...", "savePath": "..." } }`. Если у категории не задан собственный путь сохранения, `savePath` равен `""`, что по требованию `1.3` должно отклонять запуск переупаковки без подстановки глобального каталога по умолчанию.
  - `POST /api/v2/torrents/createTags` принимает form parameter `tags` (через запятую) и создаёт глобальные теги при их отсутствии; `POST /api/v2/torrents/addTags` принимает `hashes` и `tags`; `POST /api/v2/torrents/removeTags` (для симметрии контракта) также принимает `hashes` и `tags`.
  - В `v3` методы `SetCategory` и `RenameFile` передают `url.Values` в query-параметрах (`doRequest(ctx, "POST", ..., nil, form)`), в отличие от `Delete`, использующего `strings.NewReader(form.Encode())`. Перевод всех POST-мутаций на form body и маппинг `403 Forbidden -> *types.AuthError` устраняет несовместимость с qBittorrent 5 и упрощает отладку.
- **Implications**: Расширяем `qbtypes.Client` и `v3` методами `GetCategories`, `CreateTags`, `AddTags`, `RemoveTags` и выравниваем `SetCategory` / `RenameFile`.

### 3. Параметры `mkvmerge`, вложение шрифтов и UTF-8 субтитры
- **Context**: Требования `3.4–3.6` и `5.1` требуют атомарной сборки через `.tmp`, осмысленных имён и языков дорожек, вложения `.ttf`/`.otf` шрифтов и преобразования не-UTF-8 текстовых субтитров в UTF-8.
- **Sources Consulted**: документация `mkvmerge` (MKVToolNix), `internal/infra/remuxer/mkvmerge.go`, `go.mod`.
- **Findings**:
  - В `mkvmerge` per-file опции указываются строго **перед** соответствующим входным файлом: `--language 0:<iso639-2>` (`rus`, `eng`, `jpn`) и `--track-name 0:<group>`. Оригинальный видеофайл передаётся первым входом без вырезания его внутренних потоков и глав.
  - Для шрифтов используются стандартные MIME-типы совместимости: `.ttf` → `application/x-truetype-font`, `.otf` → `application/vnd.ms-opentype` (опции `--attachment-mime-type <mime> --attach-file <path>`).
  - Код возврата `mkvmerge`: `0` — успех; `1` — предупреждения при созданном выходном файле; `2` (и прочие) — фатальная ошибка. При коде `1` целесообразно проверять наличие и EBML-заголовок `.tmp` через `MKVChecker` / проверку размера перед принятием результата, а при любой другой ошибке или отмене контекста немедленно удалять `.tmp`.
  - Для перекодировки текстовых субтитров (`.ass`, `.ssa`, `.srt`, `.vtt`) в `go.mod` уже имеется `golang.org/x/text`: проверка BOM (`UTF-8`, `UTF-16 LE/BE`), `utf8.Valid` (при совпадении исходный файл передаётся напрямую без копирования), а при не-UTF-8 — декодирование в зависимости от языка (`Shift_JIS` для `ja`, `Windows-1252` для `en`, `Windows-1251` с fallback на `Windows-1252` для `ru`/по умолчанию) во временный каталог задачи, чтобы не трогать исходные сидируемые файлы в qBittorrent.
- **Implications**: Сохраняем существующую сигнатуру `MKVMergeRunner.Execute` для обратной совместимости с тестами `first-run` и `processor`, добавляя `CheckAvailable()` и `RemuxPlanEpisode(...)`.

### 4. Проверка свободного места и индексных дескрипторов (inode)
- **Context**: Требования `3.2`, `3.3` и `7.3` обязывают проверять достаточность места и файловых узлов до создания целевых каталогов и запуска фоновой задачи, учитывая только оставшиеся к сборке/пересборке эпизоды.
- **Sources Consulted**: `golang.org/x/sys/unix` (проверено для `darwin` и `linux`), документация `GetDiskFreeSpaceEx` (Windows), `go.mod`.
- **Findings**:
  - Целевой каталог `{CategorySavePath}/{Title}/Season XX` на момент проверки может ещё не существовать; поэтому нужно подниматься вверх по `filepath.Dir` до первого существующего каталога-предка.
  - В `golang.org/x/sys/unix` структура `Statfs_t` и на Linux, и на macOS/BSD содержит поля `Bavail`, `Bsize`, `Files` и `Ffree`. Если `stat.Files == 0` (некоторые сетевые ФС вроде SMB/CIFS или ФС с динамическим выделением узлов), проверка inode не должна давать ложный отказ; при `stat.Files > 0` проверяется `stat.Ffree >= neededInodes`.
  - На Windows (`//go:build windows`) проверяется `GetDiskFreeSpaceEx` без статической проверки inode (NTFS выделяет записи MFT динамически из свободного места).
  - Расчёт места с учётом повторной попытки: суммируются размеры только тех эпизодов, у которых `ReuseReady == false` (видео + выбранные дорожки + шрифты), добавляется запас под одновременное существование одного `.tmp` (размер крупнейшего собираемого эпизода при пересборке/оверхеде контейнера + 5% запаса от собираемого объёма), плюс размер постера и `extra`.
- **Implications**: Реализуется отдельный `DiskChecker` в `internal/infra/remuxer` с build-тегами `unix` и `windows`.

### 5. Конвенция Jellyfin, `.ignore` и жизненный цикл БД / статуса
- **Context**: Требования `2.1–2.4`, `3.7`, `4.2–4.4`, `5.1–5.4`, `7.1–7.4` и инвариант единого реестра внешних файлов из `docs/system/context.md`.
- **Sources Consulted**: `docs/system/data-model.md`, `docs/system/context.md`, `docs/specs/processing-history/requirements.md`, `docs/specs/post-actions/requirements.md`, `internal/infra/db/db_test.go`, `internal/infra/db/migrations/001_init.up.sql`.
- **Findings**:
  - **Выбор и структура каталогов для `flat_rename` и `remux`**:
    - В qBittorrent API `/api/v2/torrents/info` возвращает `auto_tmm` (`bool`) и `state` (`"moving"` при переносе). Предварительное чтение `GetDownload` и `GetCategories` до мутаций позволяет заранее вычислить итоговый путь `finalSavePath` при `auto_tmm = true` (путь целевой категории после `SetCategory`), корректно показать пути в `DryRun` и создавать `.ignore` уже после `SetCategory` и завершения переноса в целевой каталог без оставления сиротских `.ignore` в `ani-raw`.
    - Для `remux` целевой каталог сезона имеет вид `<CategorySavePath>/<Title>/Season <XX>` (соответствует `db_test.go`), постер кладётся как `poster<ext>` в каталог сезона, бонусы — в `<TargetPath>/extras/` без `.ignore`.
    - Для `flat_rename` «корень загрузки» — это общий корневой каталог торрента внутри `SavePath` (или сам `SavePath`, если файлы торрента лежат без общей папки). Сохранение префикса корневой папки торрента критично, иначе файлы всех аниме смешаются в общем корне категории. Подкаталоги с невыбранными дорожками/шрифтами/отклонёнными файлами (на верхнем уровне внутри корня раздачи, строго за исключением корня и каталога `extras`) получают файл `.ignore`.
  - В `internal/domain/anime.go` константа `StatusPending = "pending"` расходилась со схемой SQLite (`'idle'`, `'processing'`, `'completed'`, `'failed'`), а в `anime` оставались помеченные к удалению поля `voice_preference`/`subs_preference`. Замена `StatusPending` на `StatusIdle = "idle"`, замена строковых предпочтений на `voice_groups_json`, `subtitle_groups_json`, `custom_pattern`, `plan_json`, а также введение таблицы `external_files` прямо в `001_init.up.sql` (согласно правилу pre-release миграций) закрывают контракт хранения для `anime-processing`, `processing-history`, `post-actions` и `orphan-handling`.

## Architecture Pattern Evaluation

| Option | Description | Strengths | Risks / Limitations | Notes |
|---|---|---|---|---|
| Доработка legacy `processor` | Продолжение развития `internal/usecase/processor/anime_pipeline.go` | Меньше новых файлов | Нарушает `structure.md` (зависимость на `qbtypes.Client`), смешивает сериалы/фильмы/аниме, несовместим с `AnimeEnrichmentPlan` | Отклонено по `structure.md` и `roadmap.md` |
| Чистый пакет `internal/usecase/animeprocessing` с потребительскими интерфейсами | Изолированный прикладной сервис `Service`, тонкий адаптер qBittorrent в `cmd/zamazka`, локальные интерфейсы в `usecase` и `web` | Полное соблюдение слоёв, простая тестируемость без реального qBittorrent/mkvmerge, чистый стык для `apply-processing` | Требует адаптера в `cmd/zamazka` и переноса выбора стратегии в форму подтверждения | Выбрано |

## Design Decisions

### Decision: Обобщение входной точки и разделение фаз исполнения
- **Context**: Обработка может запускаться после анализа (`POST /analysis/apply`), в режиме `DryRun`, или прямым повтором из списка загрузок (`POST /anime/retry`).
- **Alternatives Considered**:
  1. Дублировать логику разбора checkpoint/диска/mkvmerge в двух отдельных сценариях (первичный запуск и retry).
  2. Сосредоточить единый конвейер `startRemux(ctx, plan, dryRun)` в `animeprocessing.Service`, куда `RetryAnimeRemux` подаёт восстановленный из `plan_json` план, а `ProcessAnime` — подтверждённый план из формы анализа.
- **Selected Approach**: Вариант 2 — единый конвейер `startRemux` с поэпизодной сверкой `GetIncompleteRemux` + `CheckMKV` + проверкой совпадения целевого пути.
- **Rationale**: Гарантирует одинаковую проверку каталогов, непересечения путей, `mkvmerge`, свободного места/inode и переиспользования MKV как при прямом `retry`, так и при повторном анализе.
- **Trade-offs**: Требует хранить сериализованный `plan_json` в таблице `anime`, но даёт предсказуемый прямой `retry` без повторного разбора имён.
- **Follow-up**: При проектировании `apply-processing` добавить перед `ProcessAnime` / `RetryAnimeRemux` общую проверку отпечатка `InputSnapshot`.

### Decision: Поведение при ошибке тегирования qBittorrent после успешной сборки MKV (`5.4`)
- **Context**: После сборки всех MKV, постера и `extra` обращение к `CreateTags`/`AddTags` в qBittorrent может завершиться ошибкой.
- **Alternatives Considered**:
  1. Пометить всю задачу как `failed` с `applied = false`.
  2. Зафиксировать завершение сборки (`processing_status = completed`, `applied = true`) без удаления готовых MKV и сохранить предупреждение о сбое тегирования в `processing_error` и логе.
- **Selected Approach**: Вариант 2.
- **Rationale**: Медиатека на диске полностью собрана (требование `4.3` выполнено), торрент не должен возвращаться в список «к первичному анализу» с риском перезаписи или повторной сборки, при этом пользователь и история видят явное предупреждение об отсутствии тега `zamazano` (требование `5.4`).
- **Trade-offs**: Исходная загрузка в qBittorrent временно остаётся без тега `zamazano`, хотя в списке загрузок `download-list` уже скрывается по статусу `completed`/`applied = true` в истории.

### Decision: Восстановление зависших задач и graceful shutdown
- **Context**: Фоновая горутина переупаковки живёт в процессе приложения; при `SIGTERM` или аварийном перезапуске процесс теряет активные горутины.
- **Selected Approach**: Фоновая задача запускается на корневом контексте приложения (не HTTP-запроса), регистрируется в `sync.WaitGroup` и карте активных хешей. При отмене контекста `exec.CommandContext` останавливает `mkvmerge`, `.tmp` удаляется, статус переводится в `failed`. При старте приложения `RecoverStaleAnimeProcessing` переводит все оставшиеся от прошлого аварийного падения строки `processing` в `failed` (сохраняя `anime_remux_episodes`).
- **Rationale**: Исключает вечную блокировку загрузки в статусе `Переупаковывается…` в списке загрузок и сохраняет все уже собранные эпизоды для `retry`.

### Decision: Build vs. Adopt для проверки ФС, перекодировки субтитров и сборки MKV
- **Selected Approach**:
  - **Сборка контейнера**: внешняя утилита `mkvmerge` (MKVToolNix) через `os/exec` (утверждено в `tech.md`).
  - **Проверка MKV**: существующий `remuxer.MKVChecker` на stdlib.
  - **Перекодировка субтитров**: `golang.org/x/text` (уже в `go.mod`, чистый Go без внешних зависимостей и CGO).
  - **Проверка диска/inode**: `golang.org/x/sys/unix` (`Statfs`) и `golang.org/x/sys/windows` (`GetDiskFreeSpaceEx`).

## Risks & Mitigations
- **Коллизии имён субтитров разных студий во временном каталоге (`remux`)**: по правилам трекеров дорожки разных студий часто имеют одинаковые имена файлов (`01.ass`). *Митигация*: при перекодировке во временном каталоге использовать подкаталог `<TempSubDir>/<sanitizedGroup>+<idx>/<baseName>` (имя студии перевода + `+` + индекс дорожки), сохраняя читаемость в логах и исходное имя/расширение файла.
- **Коллизии путей `extra` или дорожек в `flat_rename` и `remux`**: два файла в разных подкаталогах с одинаковым именем (`OP/intro.mkv` и `ED/intro.mkv`). *Митигация*: детерминированная дедупликация целевых имён (добавление безопасного числового суффикса или нормализованного префикса подкаталога при конфликте целевых путей), а также вызов `ReplaceExternalArtifacts` по завершении обработки для исключения устаревших путей в `external_files`.
- **Разница целевых имён при `DryRun` / переупаковке, если путь категории в qBittorrent изменился между сбойным запуском и `retry`**: контрольная точка `anime_remux_episodes` может указывать на файл в старом каталоге. *Митигация*: при проверке переиспользования в `animeprocessing` сверять не только `BuildFingerprint` и `CheckMKV`, но и совпадение `filepath.Clean(targetFilePath) == filepath.Clean(filepath.Join(targetDir, ep.RemuxTargetName))`.
- **Выход `mkvmerge` с кодом 1 (предупреждения при собранном файле)**: трактовка кода `1` как безусловного сбоя может прервать сезон из-за безобидного предупреждения субтитров. *Митигация*: при `exitCode == 1` проверять, что `.tmp` создан, непуст и проходит `checkEBMLHeader`; при прохождении — логировать warning и принимать файл, иначе — удалять `.tmp` и возвращать ошибку.
- **Файлы `.ignore`, созданные при `flat_rename`, не удаляются штатным удалением торрента в qBittorrent**: *Митигация*: регистрация каждого `.ignore` в `external_files` (`artifact_kind = 'ignore_file'`), чтобы последующие `processing-history` и `orphan-handling` точно знали и зачищали эти файлы.

## References
- `docs/specs/anime-processing/requirements.md` — утверждённые требования (критерии `1.1–7.4`).
- `docs/specs/anime-analysis/design.md` — контракт `AnimeEnrichmentPlan`, `BuildEpisodeFingerprint` и `anime_remux_episodes`.
- `docs/system/contracts/qbittorrent.md` — контракт адаптера qBittorrent 5.
- `docs/system/data-model.md` — правила схемы SQLite и пересмотра унаследованных полей `anime`.
- `docs/design/screen-map.md` — карта экранов Web UI (экраны «Загрузки», «Анализ», «Результат»).
