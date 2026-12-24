# Технический проект: anime-processing

## Overview

**Назначение:** Исполнение подтверждённого плана обогащения сложной аниме-загрузки из [anime-analysis](../anime-analysis/requirements.md) по одной из двух выбранных пользователем стратегий — плоское переименование в корне загрузки (`flat_rename`) с изоляцией невыбранных подкаталогов через `.ignore` или фоновая переупаковка (`remux`) через `mkvmerge` в отдельный каталог медиатеки, полученный из настроек целевой категории qBittorrent, с поэпизодным контрольным сохранением, повторной попыткой (`retry`), режимом `DryRun` и служебным тегом `zamazano`.

**Пользователи:** Владелец медиатеки через серверный Web UI (`internal/web`) на телефоне и десктопе.

**Влияние на систему:** Создаёт чистый прикладной пакет `internal/usecase/animeprocessing`, расширяет `internal/infra/qbittorrent` чтением путей категорий и управлением тегами, `internal/infra/remuxer` — передачей имён/языков дорожек, перекодировкой не-UTF-8 субтитров, вложением шрифтов `.ttf`/`.otf` и проверкой свободного места и индексных дескрипторов, `internal/infra/db` и `001_init.up.sql` — хранением плана, упорядоченных групп, поэпизодных контрольных точек и реестра внешних файлов `external_files`, а также подключает экран результата, выбор стратегии и маршруты `POST /analysis/apply` (`type=anime`) и `POST /anime/retry` в `internal/web` и `cmd/zamazka`.

### Goals

- Обеспечить выбор стратегии (`flat_rename` или `remux`) при передаче подтверждённого плана, получение исходного и целевого каталогов из qBittorrent и блокировку запуска при отсутствии, совпадении или взаимной вложенности каталогов (`1.1–1.5`).
- Реализовать `flat_rename` для основных эпизодов, спецвыпусков, выбранных внешних дорожек с языковыми и групповыми суффиксами, постера и `extra`, изоляцию невыбранных подкаталогов через `.ignore` (не затрагивая корень и `extras`) и перевод в целевую категорию (`2.1–2.5`, `5.3`).
- Реализовать неблокирующую фоновую переупаковку `remux` через `mkvmerge` с предварительной проверкой утилиты, свободного места и inode, атомарной записью через `.tmp`, метаданными дорожек, UTF-8 субтитрами, шрифтами, постером и `extra`, сохранением исходной загрузки в сырой категории с тегом `zamazano`, защитой от сбоев и поэпизодным `retry` (`3.1–3.8`, `4.1–4.4`, `5.1–5.2`, `5.4`, `7.1–7.4`).
- Поддержать режим `DryRun` для обеих стратегий с показом планируемых операций и путей без изменения `mkvmerge`, файловой системы, qBittorrent и истории (`6.1–6.2`).

### Non-Goals

- Разбор имён, классификация `extra`/`poster`/шрифтов, разрешение конфликтов видео и управление группами (`anime-analysis`).
- Общая проверка отпечатка `InputSnapshot` перед применением и применение планов фильмов/сериалов (`apply-processing`).
- Просмотр завершённых записей истории и удаление готовых результатов (`processing-history`), пост-действия (`post-actions`), очистка потеряшек (`orphan-handling`) и автостратегия перезагрузки (`redownload`).

## Boundary Commitments

### This Spec Owns

- Прикладную оркестрацию исполнения сложного аниме в `internal/usecase/animeprocessing`: выбор и валидацию стратегии, разрешение исходного и целевого каталогов из qBittorrent, проверку непересечения каталогов, `flat_rename`, фоновую очередь и жизненный цикл `remux`, восстановление зависших задач при старте и прямой `retry`.
- Доменные контракты исполнения и ошибок обработки аниме (`internal/domain/dto_anime_processing.go`, `errors_anime_processing.go`, `SelectedStrategy` в `AnimeEnrichmentPlan`, замена `StatusPending` на `StatusIdle` в `anime.go`, обновление `Anime` и `ExternalArtifact` в `entity.go`).
- Инфраструктурное расширение клиента qBittorrent (`GetCategories`, `CreateTags`, `AddTags`, `RemoveTags`, исправление передачи form body и `403 -> AuthError` в `SetCategory`/`RenameFile`).
- Инфраструктурную сборку `mkvmerge` (`RemuxPlanEpisode` с `--language`, `--track-name`, `--attach-file`, UTF-8 конвертацией субтитров) и кроссплатформенную проверку свободного места и индексных дескрипторов (`DiskChecker`).
- Расширение стартовой схемы `001_init.up.sql` (`voice_groups_json`, `subtitle_groups_json`, `custom_pattern`, `plan_json` в `anime` и таблица `external_files`) и методы сохранения/восстановления/очистки в `internal/infra/db`.
- Селектор стратегии в форме подтверждения анализа аниме, экран результата обработки (`anime_result.html`), подключение обработки `POST /analysis/apply` (`type=anime`) и `POST /anime/retry` и сборку зависимостей в `cmd/zamazka`.

### Out of Boundary

- Изменение алгоритмов парсинга, группировки и вычисления `BuildFingerprint` в `internal/mediaparse` и `internal/usecase/animeanalysis`.
- Реализация общей проверки отпечатка `InputSnapshot` и применение планов фильмов/сериалов в `apply-processing`.
- Доработка унаследованного `internal/usecase/processor` (новая функциональность в `processor` не добавляется).
- Экраны истории обогащений, карточек, удаления результатов `remux` и очистки `.ignore`-остатков после удаления торрентов (`processing-history`, `orphan-handling`).

### Allowed Dependencies

Направление зависимостей строго следует [structure.md](../../steering/structure.md):
- `internal/domain` — только стандартная библиотека.
- `internal/usecase/animeprocessing` — только `internal/domain` и стандартная библиотека (`context`, `crypto/sha256`, `encoding/json`, `errors`, `fmt`, `io`, `log/slog`, `os`, `path/filepath`, `sort`, `strings`, `sync`); не импортирует `internal/infra/*`, `internal/mediaparse` или `internal/usecase/processor`.
- `internal/infra/qbittorrent`, `internal/infra/remuxer`, `internal/infra/db` — зависят от `internal/domain` (и локальных инфраструктурных пакетов), неявно удовлетворяют потребительским интерфейсам `animeprocessing` без его импорта.
- `internal/web` — зависит от `internal/domain`, `internal/usecase/environment`, `internal/usecase/downloads` и stdlib; объявляет минимальный интерфейс `AnimeProcessingService`.
- `cmd/zamazka` — точка сборки: связывает адаптер qBittorrent, `db.Repository`, `remuxer.MKVMergeRunner`, `remuxer.MKVChecker`, `remuxer.DiskChecker` и `animeprocessing.Service` с `web.Dependencies` и координирует graceful shutdown фоновых задач.

### Revalidation Triggers

- Внедрение общей проверки отпечатка `InputSnapshot` в `apply-processing` (оборачивание вызова `animeprocessing.Service` проверкой снимка).
- Использование таблицы `external_files` и полей `voice_groups_json`, `subtitle_groups_json`, `custom_pattern`, `plan_json` в `processing-history`, `post-actions` и `orphan-handling`.
- Расширение `qbtypes.Client` для `post-actions` (`renameFolder`).

## Architecture

### Existing Architecture Analysis

- В `internal/usecase/processor/anime_pipeline.go` логика `processAnimePipeline` дублирует разбор файлов, игнорирует `AnimeEnrichmentPlan`, переименовывает только видеофайлы в `flat_rename`, не задаёт `SavePath` при `remux`, работает синхронно и записывает хеш в поле `save_path` БД. Новый пакет `internal/usecase/animeprocessing` изолирует корректное исполнение на чистых интерфейсах, не затрагивая legacy `processor`.
- В `internal/usecase/animeanalysis` уже вычисляются `BuildFingerprint`, `RemuxTargetName`, `FlatVideoTarget`, `FlatTargetName` дорожек и читается `GetIncompleteRemux` для предпросмотра переиспользования.
- В `internal/infra/qbittorrent/v3` реализованы `Login`, `GetDownloads`, `GetFiles`, `GetProperties`, `Delete`, `RenameFile`, `SetCategory`, но отсутствуют запросы категорий и тегов.
- В `internal/infra/db/migrations/001_init.up.sql` уже существует таблица `anime_remux_episodes`, но отсутствуют поля упорядоченных групп, паттерна, сохранённого плана и реестр внешних файлов `external_files`.

### Architecture Pattern & Boundary Map

Используется слоистая архитектура с инверсией зависимостей через минимальные потребительские интерфейсы в `internal/usecase/animeprocessing` и `internal/web`.

```mermaid
flowchart LR
    Browser[Браузер] --> Web[Веб слой internal web]
    Web --> AnimeProcIfc[Интерфейс AnimeProcessingService]
    AnimeProcSvc[Сервис animeprocessing] -.-> AnimeProcIfc
    AnimeProcSvc --> QBitPort[Интерфейс TorrentClient]
    AnimeProcSvc --> HistoryPort[Интерфейс HistoryStore]
    AnimeProcSvc --> RemuxPort[Интерфейс RemuxRunner]
    AnimeProcSvc --> CheckerPort[Интерфейс RemuxArtifactChecker]
    AnimeProcSvc --> DiskPort[Интерфейс DiskSpaceChecker]
    Wiring[Точка сборки cmd zamazka] --> Web
    Wiring --> AnimeProcSvc
    Wiring --> QBitAdapter[Адаптер qBittorrent]
    Wiring --> DBRepo[Репозиторий db Repository]
    Wiring --> MKVRunner[Утилита remuxer MKVMergeRunner]
    Wiring --> MKVChecker[Проверка remuxer MKVChecker]
    Wiring --> DiskCheck[Проверка remuxer DiskChecker]
    QBitAdapter -.-> QBitPort
    QBitAdapter --> QBitV3[Клиент qbittorrent v3]
    DBRepo -.-> HistoryPort
    DBRepo --> SQLiteDB[База zamazka db]
    MKVRunner -.-> RemuxPort
    MKVRunner --> MKVMergeBin[Процесс mkvmerge]
    MKVChecker -.-> CheckerPort
    DiskCheck -.-> DiskPort
```

**Ключевые архитектурные решения** (обоснование альтернатив — в [research.md](research.md)):
- **Единый конвейер с разделением стратегий:** `ProcessAnime` и `RetryAnimeRemux` сходятся в одном сервисе `animeprocessing.Service`. `flat_rename` выполняется синхронно через qBittorrent и `.ignore` на диске; `remux` после синхронных предпроверок запускает фоновую горутину на жизненном контексте приложения (не HTTP-запроса).
- **Целевой каталог медиатеки из qBittorrent:** вместо удалённой настройки `target_dir` используется `savePath` целевой категории `CategoryAnimeEnriched` из `/api/v2/torrents/categories`. Если категория не найдена или `savePath == ""`, запуск отклоняется без подстановки глобального каталога по умолчанию (`1.3`). Итоговый каталог релиза имеет вид `<CategorySavePath>/<SanitizedTitle>/Season <XX>`, согласованный со схемой `anime_remux_episodes` и конвенцией Jellyfin.
- **Хранение плана и реестр внешних файлов в `001_init.up.sql`:** в `anime` добавляются `voice_groups_json`, `subtitle_groups_json`, `custom_pattern`, `plan_json` взамен устаревших `voice_preference`/`subs_preference`, а таблица `external_files` фиксирует каждый `.ignore`, MKV-эпизод, постер и `extra` для последующих `processing-history` и `orphan-handling`.
- **Обработка ошибки тега в qBittorrent (`5.4`):** при успешной сборке всех MKV, постера и `extra` ошибка `CreateTags`/`AddTags` не удаляет чистые MKV и не откатывает `completed`, а сохраняет предупреждение этапа отметки в `processing_error` (для видимости в истории и логах).
- **Восстановление зависших задач при старте:** незавершённые строки в статусе `processing` после аварийного перезапуска переводятся на старте в `failed` с сохранением контрольных точек `anime_remux_episodes`.

### Technology Stack

| Слой | Выбор / Версия | Роль в функции | Примечания |
|---|---|---|---|
| Прикладной слой | Go 1.25.7 (`internal/usecase/animeprocessing`) | Исполнение `flat_rename`, оркестрация `remux`, очередь фона, повтор `retry` | Только `internal/domain` и stdlib |
| Клиент торрентов | `internal/infra/qbittorrent/v3` | `GetCategories`, `CreateTags`, `AddTags`, `RemoveTags`, `RenameFile`, `SetCategory` | HTTP WebUI API `/api/v2/...` для qBittorrent 5 |
| Переупаковка MKV | `mkvmerge` (MKVToolNix) через `os/exec` | Сборка `.mkv` без перекодирования с дорожками, языками и шрифтами | Проверяется через `exec.LookPath` до старта фона |
| Субтитры и ФС | `golang.org/x/text`, `golang.org/x/sys` | Перекодировка не-UTF-8 субтитров и проверка места/inode (`Statfs` / `GetDiskFreeSpaceEx`) | Уже присутствуют в `go.mod` |
| Хранилище | SQLite `modernc.org/sqlite` (`internal/infra/db`) | Таблицы `anime`, `anime_remux_episodes` и `external_files` | Стартовая миграция `001_init.up.sql` |
| Web UI | Go `net/http`, `html/template`, Bulma 1.0.4 | Выбор стратегии на экране анализа, экран результата `anime_result.html`, `POST /anime/retry` | Без клиентского JS по `ADR-002` |

## File Structure Plan

### Directory Structure

```text
internal/
├── domain/
│   ├── dto_anime_processing.go              # Запрос, результат, плановые операции и состояния обработки аниме
│   └── errors_anime_processing.go           # Sentinel-ошибки для трансляции в HTTP/UI
├── usecase/
│   └── animeprocessing/
│       ├── interface.go                     # Минимальные потребительские интерфейсы и внутренние типы-адаптеры
│       ├── service.go                       # Service, ProcessAnime, RetryAnimeRemux, реестр активных задач, Wait, Recover
│       ├── flat_rename.go                   # Построение и выполнение flat_rename, дедупликация имён и запись .ignore
│       ├── remux.go                         # Предусловия, расчёт переиспользования/ресурсов, фоновый цикл remux и чекпоинты
│       ├── paths.go                         # Санитизация каталогов, вычисление корневого префикса и проверка пересечения путей
│       └── service_test.go                  # Тесты сценариев 1.1–7.4 с тестовыми двойниками qBittorrent/FS/mkvmerge
├── infra/
│   ├── qbittorrent/
│   │   └── v3/
│   │       ├── categories_tags.go           # GetCategories, CreateTags, AddTags, RemoveTags (qBittorrent 5 form body)
│   │       └── categories_tags_test.go      # httptest-проверки категорий, тегов и исправленных RenameFile/SetCategory
│   └── remuxer/
│       ├── subtitles.go                     # Определение кодировки и конвертация текстовых субтитров в UTF-8 во временный файл
│       ├── subtitles_test.go                # Тесты UTF-8, UTF-8 BOM, UTF-16 LE/BE, Windows-1251, Shift-JIS
│       ├── disk.go                          # DiskChecker и поиск ближайшего существующего каталога-предка
│       ├── disk_unix.go                     # Проверка свободных байт и inode через unix.Statfs
│       ├── disk_windows.go                  # Проверка свободных байт через windows.GetDiskFreeSpaceEx
│       └── disk_test.go                     # Тесты достаточности и нехватки места/файловых узлов
└── web/
    ├── anime_processing.go                  # Обработка apply (type=anime), retry, маппинг ошибок и рендер anime_result
    ├── anime_processing_test.go             # httptest + goquery тесты выбора стратегии, DryRun, remux, flat_rename, retry
    └── templates/
        └── anime_result.html                # Вложенный экран результата обработки аниме (DryRun, фон, готово, ошибки)
cmd/zamazka/
├── anime_processing_adapter.go              # Тонкий адаптер qbtypes.Client -> animeprocessing.TorrentClient
└── anime_processing_adapter_test.go         # Unit-тесты адаптера (категории, пути, теги, маппинг ошибок)
```

### Modified Files

- `internal/domain/anime.go` — замена неиспользуемой `StatusPending = "pending"` на `StatusIdle AnimeProcessingStatus = "idle"` для соответствия схеме SQLite.
- `internal/domain/entity.go` — замена `VoicePreference`/`SubsPreference` в `Anime` на `VoiceGroups []string`, `SubtitleGroups []string`, `CustomPattern string`, `PlanJSON string`; добавление `ExternalArtifactKind` и `ExternalArtifact`.
- `internal/domain/dto_anime_analysis.go` — добавление `SelectedStrategy AnimeStrategy` и метода `EffectiveStrategy() AnimeStrategy` в `AnimeEnrichmentPlan`.
- `internal/infra/qbittorrent/types/downloads.go`, `client.go` — добавление `AutoTMM` (`auto_tmm`) в `Download`, `Category` и методов `GetCategories`, `CreateTags`, `AddTags`, `RemoveTags` в `types.Client`.
- `internal/infra/qbittorrent/v3/downloads.go`, `files.go` — отправка параметров `SetCategory` и `RenameFile` в form body и возврат `*qbtypes.AuthError` при `403 Forbidden`.
- `internal/infra/remuxer/mkvmerge.go`, `mkvmerge_test.go` — добавление `CheckAvailable()` и `RemuxPlanEpisode(...)` с метаданными дорожек, языками, вложением `.ttf`/`.otf` и UTF-8 субтитрами, сохраняя совместимость `Execute`.
- `internal/infra/db/migrations/001_init.up.sql`, `docs/system/data-model.md` — замена `voice_preference`/`subs_preference` на `voice_groups_json`, `subtitle_groups_json`, `custom_pattern`, `plan_json` в `anime`, добавление таблицы `external_files`.
- `internal/infra/db/repository.go`, `db_test.go`, `repository_downloads_test.go` — обновление запросов `Anime`, безопасный scan `sql.NullString`, методы `UpdateAnimeProcessingStatus`, `UpsertRemuxEpisode`, `DeleteRemuxEpisodes`, `UpsertExternalArtifact`, `ReplaceExternalArtifacts`, `RecoverStaleAnimeProcessing` и транзакционная очистка эпизодов/артефактов в `DeletePendingByHash`.
- `internal/web/handler.go`, `anime_analysis.go`, `downloads.go`, `templates/anime_analysis.html`, `anime_analysis_test.go` — добавление `AnimeProcessing AnimeProcessingService` в `Dependencies`, селектора стратегии в форме подтверждения на `anime_analysis.html`, валидации `strategy` в `handleAnimeApplyPost`, маршрутизации `POST /analysis/apply` и `POST /anime/retry` в `AnimeProcessingService` при отсутствии переопределяющих тестовых хендлеров и безопасного редиректа при `GET /anime/retry`.
- `cmd/zamazka/main.go`, `main_test.go`, `welcome_info_test.go`, `analysis_adapter_test.go`, `downloads_adapter_test.go`, `internal/usecase/processor/anime_pipeline_test.go` — сборка `animeprocessing.Service` и адаптера в `main.go`, вызов `RecoverStaleProcessing` на старте, ожидание `Wait()` при остановке и доопределение новых методов `qbtypes.Client` в существующих тестовых стабах.

## System Flows

### Сценарий переупаковки (`remux`), `DryRun` и `retry`

```mermaid
sequenceDiagram
    participant U as Пользователь
    participant W as WebHandler
    participant S as AnimeProcessingSvc
    participant Q as qBittorrent
    participant D as DiskChecker
    participant R as MKVMergeRunner
    participant H as HistoryStore
    participant C as MKVChecker
    participant BG as BackgroundWorker

    U->>W: POST /analysis/apply (strategy=remux) или POST /anime/retry
    W->>S: ProcessAnime / RetryAnimeRemux
    S->>Q: GetDownload(hash) + GetCategorySavePath(enrichedCat)
    alt qBittorrent недоступен, нет пути или каталоги пересекаются
        S-->>W: ErrAnimeProc* (без изменений ФС и БД)
        W-->>U: Экран результата с ошибкой
    else Каталоги валидны
        S->>H: GetIncompleteRemux(hash)
        loop По эпизодам плана
            S->>C: CheckMKV(expectedTargetFile, prev.FileSize)
        end
        alt DryRun == true
            S-->>W: AnimeProcessResult (State=dry_run, пути, reuse)
            W-->>U: Предпросмотр операций DryRun
        else DryRun == false
            S->>R: CheckAvailable()
            S->>D: CheckTargetSpace(targetDir, remainingBytes, remainingInodes)
            S->>H: SaveAnime(status=processing, applied=false, plan_json)
            S->>BG: Запуск горутины на bgCtx
            S-->>W: AnimeProcessResult (State=started)
            W-->>U: Экран «Переупаковка запущена в фоне»
            BG->>R: RemuxPlanEpisode (только !ReuseReady)
            alt Ошибка mkvmerge или отмена
                BG->>H: UpdateAnimeProcessingStatus(failed, err, applied=false)
            else Все эпизоды, постер и extra собраны
                BG->>Q: EnsureTagAndAssign(hash, remuxTag)
                BG->>H: UpdateAnimeProcessingStatus(completed, tagWarn, applied=true)
            end
        end
    end
```

**Ключевые решения потока:**
- При `DryRun` (требование `6.1–6.2`) пути загружаются только на чтение из qBittorrent (включая проверку непересечения и статус переиспользования эпизодов), после чего сразу возвращается результат без вызова `mkvmerge`, проверки мутаций, создания файлов и записи в SQLite.
- В режиме `remux` до создания целевых каталогов и до запуска фоновой горутины проверяются доступность `mkvmerge` (`3.1`), наличие свободного места и индексных дескрипторов с учётом только недостающих/изменившихся эпизодов (`3.2`, `3.3`, `7.3`).
- Каждый собранный эпизод сразу фиксируется в `anime_remux_episodes` и `external_files`, поэтому при сбое последующего эпизода все предыдущие остаются пригодными для `retry` (`7.1–7.4`).

### Сценарий плоского переименования (`flat_rename`)

1. Проверка `GetDownload(hash)` (наличие загрузки, непустой `SavePath`, `AutoTMM`, `State`) и предварительное чтение `GetCategorySavePath(enrichedCategory)` из `/api/v2/torrents/categories`. Вычисление ожидаемого итогового каталога `finalSavePath`: если `dl.AutoTMM == true` и для целевой категории в qBittorrent задан непустой `savePath`, то `finalSavePath = enrichedCatSavePath`, иначе `finalSavePath = dl.SavePath`.
2. Вычисление общего префикса корневого каталога торрента `commonRoot` по всем файлам плана; формирование операций `RenameFile` с сохранением `commonRoot`:
   - основные эпизоды и спецвыпуски → `<commonRoot>/<FlatVideoTarget>`;
   - выбранные аудио и субтитры → `<commonRoot>/<FlatTargetName>` (с дедупликацией при коллизии);
   - постер → `<commonRoot>/poster<ext>`;
   - бонусы `extra` → `<commonRoot>/extras/<uniqueExtraName>`.
3. Вычисление верхнеуровневых невыбранных подкаталогов внутри `<commonRoot>` (для `SkippedFiles` и `FontFiles`, строго исключая корень и `extras` без учёта регистра) для записи `.ignore` по пути `finalSavePath`.
4. В режиме `DryRun` результат возвращается (включая итоговые пути `.ignore` с учётом `finalSavePath`) без вызовов qBittorrent на запись, создания `.ignore` и записи БД.
5. В обычном режиме:
   - последовательно выполняются `RenameFile`;
   - вызывается `SetCategory(hash, enrichedCategory)` (`2.5`); при ошибке переименования или смены категории выполнение останавливается без сохранения статуса успешного обогащения (`5.3`);
   - если `dl.AutoTMM == true` и `finalSavePath != dl.SavePath`, выполняется кратковременное ожидание завершения переноса файлов в qBittorrent (опрос `GetDownload` до `State != "moving"` и перехода `SavePath` на `finalSavePath` с ограниченным таймаутом);
   - файлы `.ignore` создаются уже в актуальном каталоге `finalSavePath` (исключая появление сиротских `.ignore` в `ani-raw` при ATM-переносе), после чего сохраняются запись истории (`SavePath = finalSavePath`, `completed`, `applied = true`), очистка устаревших `anime_remux_episodes` и замена артефактов через `ReplaceExternalArtifacts` (`ignore_file`).

## Requirements Traceability

| Requirement | Summary | Components | Interfaces | Flows |
|---|---|---|---|---|
| 1.1 | Выбор стратегии (`flat_rename` / `remux`) со значением по умолчанию | `Web UI`, `AnimeProcessingService` | `AnimeProcessRequest.Strategy`, форма в `anime_analysis.html` | `POST /analysis/apply` |
| 1.2 | Получение исходного каталога загрузки и целевого пути категории из qBittorrent | `AnimeProcessingService`, `QBitAnimeProcessingAdapter`, `qBittorrent v3` | `TorrentClient.GetDownload`, `GetCategorySavePath`, `GetCategories` | Предпроверка `ProcessAnime` |
| 1.3 | Отказ при недоступности qBittorrent, пустом исходном или целевом каталоге без изменений | `AnimeProcessingService`, `Web UI` | `ErrAnimeProcQBittorrentUnavailable`, `ErrAnimeProcSourcePathMissing`, `ErrAnimeProcTargetCategoryNotSet` | Предпроверка `ProcessAnime` / `RetryAnimeRemux` |
| 1.4 | Запрет совпадения или взаимной вложенности исходного каталога загрузки с корнем целевой категории и конечным каталогом сезона | `AnimeProcessingService` (`paths.go`) | `validateDistinctTargetDir`, `ErrAnimeProcTargetOverlapsSource` | Предпроверка `remux` |
| 1.5 | Исполнение строго подтверждённого состава эпизодов, групп, `extra`, постера, названия и сезона | `AnimeProcessingService` | `domain.AnimeEnrichmentPlan` | `flat_rename` и `remux` |
| 2.1 | `flat_rename`: перенос основных видео и спецвыпусков в корень раздачи через qBittorrent | `AnimeProcessingService` (`flat_rename.go`) | `TorrentClient.RenameFile` | Поток `flat_rename` |
| 2.2 | `flat_rename`: перенос выбранных аудио/субтитров в корень с суффиксами группы и языка | `AnimeProcessingService` (`flat_rename.go`) | `TorrentClient.RenameFile`, `AnimeEpisodeTrackPlan.FlatTargetName` | Поток `flat_rename` |
| 2.3 | `flat_rename`: размещение постера и `extra` для Jellyfin без `.ignore` в `extras` | `AnimeProcessingService` (`flat_rename.go`) | `TorrentClient.RenameFile` | Поток `flat_rename` |
| 2.4 | `flat_rename`: создание `.ignore` в невыбранных подкаталогах без затрагивания корня и `extras` | `AnimeProcessingService` (`flat_rename.go`), `HistoryStore` | `UpsertExternalArtifact` (`ignore_file`) | Поток `flat_rename` |
| 2.5 | `flat_rename`: смена категории в qBittorrent и сохранение завершённой записи в истории | `AnimeProcessingService`, `QBitAnimeProcessingAdapter`, `HistoryStore` | `SetCategory`, `SaveAnime` | Завершение `flat_rename` |
| 3.1 | `remux`: предварительная проверка доступности `mkvmerge` до создания каталогов и запуска фона | `AnimeProcessingService`, `MKVMergeRunner` | `RemuxRunner.CheckAvailable`, `ErrAnimeProcMKVMergeUnavailable` | Предпроверка `remux` |
| 3.2 | `remux`: проверка достаточности свободного места (с запасом под `.tmp`) и inode до запуска фона | `AnimeProcessingService`, `DiskChecker` | `DiskSpaceChecker.CheckTargetSpace` | Предпроверка `remux` |
| 3.3 | `remux`: отказ при нехватке места или inode до создания каталогов и запуска фона | `AnimeProcessingService`, `DiskChecker`, `Web UI` | `ErrAnimeProcInsufficientDiskSpace`, `ErrAnimeProcInsufficientInodes` | Предпроверка `remux` |
| 3.4 | `remux`: сборка каждого эпизода через временный файл `.tmp` с заменой только при успехе | `MKVMergeRunner` | `RemuxPlanEpisode` | Фоновый воркер `remux` |
| 3.5 | `remux`: включение видео и выбранных дорожек в порядке плана с именами групп и языками | `MKVMergeRunner` | `--language`, `--track-name` | `RemuxPlanEpisode` |
| 3.6 | `remux`: конвертация не-UTF-8 текстовых субтитров в UTF-8 и вложение `.ttf`/`.otf` шрифтов | `MKVMergeRunner`, `SubtitleConverter` | `prepareUTF8Subtitle`, `--attachment-mime-type`, `--attach-file` | `RemuxPlanEpisode` |
| 3.7 | `remux`: копирование постера и перенос/сборка `extra` для Jellyfin без `.ignore` | `AnimeProcessingService` (`remux.go`), `HistoryStore` | `copyFileAtomic`, `UpsertExternalArtifact` | Фоновый воркер `remux` |
| 3.8 | `remux`: отсутствие регистрации и подмены новых MKV в исходной загрузке qBittorrent | `AnimeProcessingService` | Отсутствие `RenameFile` для `remux` | Фоновый воркер `remux` |
| 4.1 | `remux`: постановка в фон и немедленный возврат управления UI | `AnimeProcessingService`, `WebHandler` | `ProcessAnime` → `StateStarted` | Запуск `remux` |
| 4.2 | `remux`: перевод статуса записи в `processing` при старте и отображение актуального статуса | `AnimeProcessingService`, `HistoryStore` | `SaveAnime(StatusProcessing)`, `downloads.List` | Запуск `remux` |
| 4.3 | `remux`: перевод записи в `completed` (`applied = true`) после сборки всех эпизодов, постера и `extra` | `AnimeProcessingService`, `HistoryStore` | `UpdateAnimeProcessingStatus` | Завершение `remux` |
| 4.4 | `remux`: сохранение исходной категории и автоматическое создание/присвоение тега `zamazano` | `AnimeProcessingService`, `QBitAnimeProcessingAdapter`, `qBittorrent v3` | `EnsureTagAndAssign`, `CreateTags`, `AddTags` | Завершение `remux` |
| 5.1 | Зачистка временного `.tmp` при ошибке `mkvmerge` или прерывании задачи без порчи итогового MKV | `MKVMergeRunner`, `AnimeProcessingService` | `exec.CommandContext`, `os.Remove(tmpPath)` | Обработка сбоев `remux` |
| 5.2 | Статус `failed` с причиной, запрет тега и `applied=false` при ошибке обязательного этапа сборки | `AnimeProcessingService`, `HistoryStore` | `UpdateAnimeProcessingStatus(StatusFailed)` | Обработка сбоев `remux` |
| 5.3 | Остановка без статуса успеха при ошибке `RenameFile` или `SetCategory` в `flat_rename` | `AnimeProcessingService` | Отказ до `SaveAnime(completed)` | Обработка сбоев `flat_rename` |
| 5.4 | Сохранение собранных MKV и фиксация предупреждения при ошибке создания/присвоения тега в qBittorrent | `AnimeProcessingService`, `HistoryStore` | `processing_error` с предупреждением тега без удаления MKV | Завершение `remux` |
| 6.1 | `DryRun`: формирование и показ пользователю планируемых операций и путей для обеих стратегий | `AnimeProcessingService`, `WebHandler` | `AnimeProcessResult{DryRun: true}`, `anime_result.html` | Поток `DryRun` |
| 6.2 | `DryRun`: запрет запуска `mkvmerge`, изменения файлов/qBittorrent и записи в историю | `AnimeProcessingService` | Read-only ветка в `flat_rename` и `startRemux` | Поток `DryRun` |
| 7.1 | `retry`: поэпизодная проверка совпадения параметров сборки и целостности MKV на диске | `AnimeProcessingService`, `HistoryStore`, `MKVChecker` | `GetIncompleteRemux`, `CheckMKV`, сверка `TargetFilePath` | Поток `retry` |
| 7.2 | `retry`: пропуск и переиспользование готовых целых MKV-эпизодов с неизменными параметрами | `AnimeProcessingService` (`remux.go`) | `ReuseReady == true` | Поток `retry` |
| 7.3 | `retry`: расчёт требуемого места и inode только для оставшихся или пересобираемых эпизодов | `AnimeProcessingService`, `DiskChecker` | `computeRemuxSpaceRequirement` | Предпроверка `retry` |
| 7.4 | `retry`: полная атомарная пересборка эпизодов с изменёнными параметрами или битым/отсутствующим файлом | `AnimeProcessingService`, `MKVMergeRunner` | `RemuxPlanEpisode` через `.tmp` | Фоновый воркер `retry` |

## Components and Interfaces

| Component | Domain / Layer | Intent | Req Coverage | Key Dependencies | Contracts |
|---|---|---|---|---|---|
| `Domain DTOs & Errors` | `internal/domain` | Контракты процесса, операций, артефактов и sentinel-ошибок | 1.1–7.4 | stdlib | State |
| `AnimeProcessingService` | `internal/usecase/animeprocessing` | Оркестрация `flat_rename`, фонового `remux`, проверок и `retry` | 1.1–7.4 | `TorrentClient` (P0), `HistoryStore` (P0), `RemuxRunner` (P0), `DiskSpaceChecker` (P0), `RemuxArtifactChecker` (P1) | Service, Batch |
| `QBitCategoryTagClient` | `internal/infra/qbittorrent` | Чтение путей категорий, управление тегами, фикс `SetCategory`/`RenameFile` | 1.2–1.3, 2.1–2.3, 2.5, 4.4 | HTTP API qBittorrent 5 (P0) | API |
| `MKVMergeRunner & SubtitleConverter` | `internal/infra/remuxer` | Сборка `.mkv` через `.tmp` с метаданными, UTF-8 субтитрами и шрифтами | 3.1, 3.4–3.6, 5.1 | `mkvmerge` (P0), `golang.org/x/text` (P0) | Service |
| `DiskSpaceChecker` | `internal/infra/remuxer` | Платформенная проверка свободного места и inode на томе назначения | 3.2, 3.3, 7.3 | `golang.org/x/sys` (P0) | Service |
| `AnimeHistoryStore` | `internal/infra/db` | Хранение состояния, плана, контрольных точек `remux` и реестра `external_files` | 2.4–2.5, 4.2–4.3, 5.2–5.4, 7.1 | SQLite `zamazka.db` (P0) | State |
| `Web Anime Processing UI` | `internal/web` | Выбор стратегии, рендер результата `DryRun`/фона/ошибок и обработка `retry` | 1.1, 1.3–1.4, 3.3, 4.1–4.2, 6.1 | `AnimeProcessingService` (P0) | API |
| `QBitAdapter & App Wiring` | `cmd/zamazka` | Адаптация `qbtypes.Client`, старт-восстановление и graceful shutdown | 1.2–1.3, 4.1, 4.4 | `qbtypes.Client` (P0), `animeprocessing.Service` (P0) | Service |

### Domain Layer

#### Domain DTOs & Errors (`internal/domain/anime.go`, `entity.go`, `dto_anime_analysis.go`, `dto_anime_processing.go`, `errors_anime_processing.go`)

| Field | Detail |
|---|---|
| Intent | Единые доменные модели плана, артефактов диска, результата обработки и типизированных ошибок |
| Requirements | 1.1–7.4 |

**Responsibilities & Constraints**
- `StatusIdle AnimeProcessingStatus = "idle"` заменяет `StatusPending`, устраняя несоответствие с `CHECK(processing_status IN ('idle', 'processing', 'completed', 'failed'))`.
- `AnimeEnrichmentPlan` дополняется полем `SelectedStrategy AnimeStrategy` и методом `EffectiveStrategy() AnimeStrategy`.
- `Anime` в `entity.go` заменяет устаревшие `VoicePreference` и `SubsPreference` на `VoiceGroups []string`, `SubtitleGroups []string`, `CustomPattern string` и `PlanJSON string`.
- `ExternalArtifact` описывает любой созданный вне qBittorrent файл (`remux_episode`, `remux_poster`, `remux_extra`, `ignore_file`, `poster_file`, `nfo_file`).
- Sentinel-ошибки в `errors_anime_processing.go` позволяют `internal/web` переводить сбои без импорта прикладного или инфраструктурных пакетов.

**Contracts**: State [x] (точные типы приведены в разделе Data Models).

### Application Layer

#### AnimeProcessingService (`internal/usecase/animeprocessing/`)

| Field | Detail |
|---|---|
| Intent | Координация `flat_rename`, фоновой переупаковки `remux`, проверок предусловий и поэпизодного `retry` |
| Requirements | 1.1–7.4 |

**Responsibilities & Constraints**
- Владеет жизненным циклом фоновых задач `remux`: карта активных хешей `active map[string]context.CancelFunc`, карта зарезервированных нормализованных выходных путей `reservedPaths map[string]string` (освобождается по завершении, отмене или ошибке запуска), `sync.WaitGroup` для безопасного ожидания завершения при остановке сервера и привязка к фоновому контексту приложения `bgCtx`.
- Гарантирует отсутствие повторного запуска поверх активной задачи по тому же `TorrentHash` (`ErrAnimeProcAlreadyActive`), а также отсутствие одновременной или отложенной перезаписи/присвоения целевых файлов разных загрузок (`hash1 != hash2`) в общем каталоге сезона:
  - использует общие чистые доменные функции `domain.BuildEpisodeFingerprint`, `domain.SanitizePathComponent`, `domain.BuildAnimeRemuxTargetDir`, `domain.ResolveAnimeRemuxEpisodeTargetName` и `RemuxArtifactChecker.CheckDir`/`CheckMKV`;
  - сверяет принадлежность эпизодов и `extra` по активным резервациям в памяти процесса, чекпоинтам `anime_remux_episodes`, реестру `external_files` (`ListExternalArtifacts`, `ListAnimeTargetPathOwners`) и наличию файлов на диске; при конфликте путей эпизодов или `extra` с другой загрузкой либо неопознанным файлом отклоняет запуск с `ErrAnimeProcTargetPathConflict` (`409 Conflict`);
  - для общего постера сезона (`poster.<ext>`) при занятости или наличии на диске постера, не принадлежащего текущей загрузке, пропускает копирование с предупреждением (`Warnings`, шаг в факте истории), сохраняет существующий постер и не записывает его в `external_files` текущей загрузки;
  - при `retry` сверяет уже зарегистрированные для текущей загрузки в `external_files` постер и `extra` (исходный и целевой пути, размер и признаки объекта на диске) и исключает пригодные материалы из повторного копирования и расчёта места/inode, сохраняя их в итоговом реестре.
- Для `remux` проверяет: (1) доступность загрузки и непустой `SavePath`, (2) непустой `SavePath` целевой категории `EnrichedCategory` в qBittorrent, (3) отсутствие совпадения и взаимной вложенности исходного каталога с корнем целевой категории и конечным каталогом сезона (с раскрытием symlink и учётом регистра на macOS/Windows), (4) доступность `mkvmerge`, (5) переиспользование готовых MKV, постера и `extra`, отсутствие конфликтов путей и достаточность свободного места/inode для оставшихся элементов.
- При переходе от неудачного `remux` к стратегии `flat_rename` очищает устаревшие чекпоинты `anime_remux_episodes` и заменяет записи `external_files` через `ReplaceExternalArtifacts` после успешного завершения `flat_rename`; аналогично при успешном завершении `remux` вызывает `ReplaceExternalArtifacts` (внутри `StageRemuxCompletion`) с актуальным набором собранных/переиспользованных MKV, собственного постера и `extra`, исключая накопление устаревших путей после пересборок с новым названием или сезоном. В обоих сценариях (`remux` и `flat_rename`) предварительно вычисляет замещённые артефакты прошлой незавершённой переупаковки текущей загрузки (показывает предупреждение в `DryRun`) и после успешной публикации/сохранения нового результата безопасно удаляет только подтверждённо принадлежащие этой загрузке замещённые файлы и опустевшие частные подкаталоги через `ScopeCleaner` (`historyfs.Cleaner.Cleanup`, включая сценарий восстановления `RecoverRemuxFinalizations` через `SupersededScopes` в `RemuxCompletion`).

**Dependencies**
- Inbound: `internal/web` — вызов `ProcessAnime` и `RetryAnimeRemux` (P0).
- Outbound: `TorrentClient` — чтение загрузки/категории, переименования, смена категории, тегирование (P0).
- Outbound: `HistoryStore` — сохранение статуса, плана, контрольных точек эпизодов и артефактов (P0).
- Outbound: `RemuxRunner` — проверка `mkvmerge` и сборка эпизода (P0).
- Outbound: `DiskSpaceChecker` — проверка места и inode на томе назначения (P0).
- Outbound: `RemuxArtifactChecker` — проверка целостности существующих MKV при повторе (P1).

**Contracts**: Service [x] / Batch [x]

##### Service Interface
```go
type TorrentDownload struct {
	Hash     string
	Name     string
	Category string
	SavePath string
	State    string
	AutoTMM  bool
	Tags     []string
}

type TorrentClient interface {
	GetDownload(ctx context.Context, hash string) (TorrentDownload, error)
	GetCategorySavePath(ctx context.Context, category string) (string, error)
	RenameFile(ctx context.Context, hash, oldPath, newPath string) error
	SetCategory(ctx context.Context, hash, category string) error
	EnsureTagAndAssign(ctx context.Context, hash, tag string) error
}

type HistoryStore interface {
	GetAnimeByHash(ctx context.Context, hash string) (*domain.Anime, error)
	SaveAnime(ctx context.Context, anime *domain.Anime) error
	UpdateAnimeProcessingStatus(ctx context.Context, hash, status, errText string, applied bool) error
	GetIncompleteRemux(ctx context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error)
	UpsertRemuxEpisode(ctx context.Context, hash string, rec domain.AnimeCompletedEpisodeRecord) error
	DeleteRemuxEpisodes(ctx context.Context, hash string) error
	UpsertExternalArtifact(ctx context.Context, artifact domain.ExternalArtifact) error
	ReplaceExternalArtifacts(ctx context.Context, contentType domain.DownloadCategory, hash string, artifacts []domain.ExternalArtifact) error
	ListExternalArtifacts(ctx context.Context, contentType domain.DownloadCategory, hash string) ([]domain.ExternalArtifact, error)
	ListAnimeTargetPathOwners(ctx context.Context, excludeHash string) (map[string]string, error)
	RecoverStaleAnimeProcessing(ctx context.Context) (int64, error)
}

type RemuxEpisodeInput struct {
	SourceDir  string
	TargetDir  string
	TargetName string
	VideoPath  string
	Tracks     []domain.AnimeEpisodeTrackPlan
	FontPaths  []string
	TempSubDir string
}

type RemuxEpisodeOutput struct {
	FinalPath string
	FileSize  int64
}

type RemuxRunner interface {
	CheckAvailable() error
	RemuxEpisode(ctx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error)
}

type RemuxArtifactChecker interface {
	CheckDir(ctx context.Context, path string) error
	CheckMKV(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error)
}

type DiskSpaceChecker interface {
	CheckTargetSpace(ctx context.Context, targetDir string, requiredBytes, requiredInodes uint64) error
}

type Options struct {
	PendingCategory  string
	EnrichedCategory string
	DefaultStrategy  domain.AnimeStrategy
	RemuxTag         string
}
```
- Preconditions: `plan.TorrentHash != ""`, `plan.Title != ""`, `plan.SeasonCode != ""`, `len(plan.Episodes) >= 1`.
- Postconditions: при `DryRun == true` не вызываются мутирующие методы `TorrentClient`, `RemuxRunner.RemuxEpisode`, `HistoryStore` и не создаются файлы; при `flat_rename` раздача переведена в `EnrichedCategory`, невыбранные подкаталоги помечены `.ignore`, в БД `applied = true`; при `remux` запущена фоновая горутина на `bgCtx`, в БД записан статус `processing` до завершения, затем `completed` (с тегом `RemuxTag` в исходной категории) или `failed`.
- Invariants: один `TorrentHash` не может одновременно выполняться в двух фоновых задачах `remux`.

##### Batch / Job Contract
- Trigger: `ProcessAnime` (не `DryRun`, стратегия `remux`) или `RetryAnimeRemux`.
- Input / validation: сохранённый/подтверждённый `AnimeEnrichmentPlan`, актуальные пути qBittorrent, доступность `mkvmerge`, свободное место и inode.
- Output / destination: MKV-файлы `{Title} - SXXEXX.mkv`, `poster<ext>` и `extras/*` в `<CategorySavePath>/<Title>/Season <XX>/`, контрольные точки в `anime_remux_episodes`, артефакты в `external_files`, тег `RemuxTag` в qBittorrent.
- Idempotency & recovery: повторный запуск проверяет `domain.BuildEpisodeFingerprint`, актуальный целевой путь, `CheckDir`/`CheckMKV` и принадлежность в `external_files`, пропускает целые неизменившиеся эпизоды и пригодные уже скопированные постер и `extra`, пересобирает только недостающие/изменившиеся, не перезаписывает файлы других загрузок (пропуская общий занятый постер с предупреждением) и собирает MKV через уникальные временные файлы, а при старте приложения зависшие `processing` переводятся в `failed`.

### Infrastructure Layer

#### QBitCategoryTagClient (`internal/infra/qbittorrent/types/`, `internal/infra/qbittorrent/v3/categories_tags.go`)

| Field | Detail |
|---|---|
| Intent | Чтение путей сохранения категорий и создание/присвоение/снятие тегов в WebUI API qBittorrent 5 |
| Requirements | 1.2, 1.3, 2.1–2.3, 2.5, 4.4 |

**Responsibilities & Constraints**
- `GetCategories(ctx)` вызывает `GET /api/v2/torrents/categories` и декодирует `map[string]Category`.
- `CreateTags(ctx, tags)` вызывает `POST /api/v2/torrents/createTags`, `AddTags(ctx, hash, tags)` — `POST /api/v2/torrents/addTags`, `RemoveTags(ctx, hash, tags)` — `POST /api/v2/torrents/removeTags` с `application/x-www-form-urlencoded` телом запроса и обработкой `403 -> *types.AuthError`.
- Методы `SetCategory` и `RenameFile` в `v3` переводятся с query string на form body и маппинг `403 -> *types.AuthError`.

**Contracts**: API [x]

| Method | Endpoint | Request | Response | Errors |
|---|---|---|---|---|
| GET | `/api/v2/torrents/categories` | — | `map[string]Category` (`name`, `savePath`) | `AuthError`, `ConnectionError`, API error |
| POST | `/api/v2/torrents/createTags` | form `tags=a,b` | `200 OK` | `AuthError`, `ConnectionError`, API error |
| POST | `/api/v2/torrents/addTags` | form `hashes=H&tags=a,b` | `200 OK` | `AuthError`, `ConnectionError`, API error |
| POST | `/api/v2/torrents/removeTags` | form `hashes=H&tags=a,b` | `200 OK` | `AuthError`, `ConnectionError`, API error |

#### MKVMergeRunner & SubtitleConverter (`internal/infra/remuxer/mkvmerge.go`, `subtitles.go`)

| Field | Detail |
|---|---|
| Intent | Атомарная сборка MKV-эпизода через `mkvmerge` с названиями/языками дорожек, UTF-8 субтитрами и шрифтами |
| Requirements | 3.1, 3.4, 3.5, 3.6, 5.1 |

**Responsibilities & Constraints**
- `CheckAvailable()` проверяет наличие `mkvmerge` в `PATH` через `exec.LookPath("mkvmerge")` до создания каталогов.
- `prepareUTF8Subtitle` проверяет текстовые субтитры (`.ass`, `.ssa`, `.srt`, `.vtt`): при наличии BOM UTF-8 или валидном UTF-8 без NUL-байт возвращает исходный путь без копирования; UTF-16 LE/BE и однобайтовые кодировки (`Windows-1251`, `Windows-1252`, `Shift_JIS` по `Language`) перекодируются в UTF-8 во временный подкаталог `<TempSubDir>/<sanitizedGroup>+<idx>/<baseName>` (имя студии перевода + `+` + индекс дорожки как элемент уникальности при одинаковых именах файлов разных релиз-групп вроде `01.ass`) без изменения исходных файлов торрента.
- Аргументы `mkvmerge`: `-o <tmpPath> <videoAbs>` + для каждой дорожки `--language 0:<iso639_2> --track-name 0:<group> <trackAbs>` + для каждого шрифта `--attachment-mime-type <mime> --attach-file <fontAbs>`.
- При ошибке или отмене контекста `.tmp` немедленно удаляется; при коде выхода `1` результат принимается только при наличии непустого файла с валидным EBML-заголовком (и логированием предупреждения), иначе `.tmp` удаляется. При успехе выполняется `os.Rename(tmpPath, finalPath)`.

**Contracts**: Service [x]

#### DiskSpaceChecker (`internal/infra/remuxer/disk.go`, `disk_unix.go`, `disk_windows.go`)

| Field | Detail |
|---|---|
| Intent | Платформенно-корректная проверка свободного места и индексных дескрипторов до начала сборки |
| Requirements | 3.2, 3.3, 7.3 |

**Responsibilities & Constraints**
- Находит ближайшего существующего родителя `targetDir` и проверяет доступное пространство на его томе.
- На Unix (`//go:build unix`) через `unix.Statfs` проверяет `stat.Bavail * uint64(stat.Bsize) >= requiredBytes`, а при `stat.Files > 0` дополнительно проверяет `stat.Ffree >= requiredInodes` (исключая ложный сбой на ФС с динамическими файловыми узлами, где `Files == 0`).
- На Windows (`//go:build windows`) через `windows.GetDiskFreeSpaceEx` проверяет `freeBytesAvailable >= requiredBytes`.

**Contracts**: Service [x]

#### AnimeHistoryStore (`internal/infra/db/migrations/001_init.up.sql`, `internal/infra/db/repository.go`)

| Field | Detail |
|---|---|
| Intent | Персистентность статуса, плана, упорядоченных групп, контрольных точек `remux` и реестра `external_files` |
| Requirements | 2.4, 2.5, 4.2, 4.3, 5.2, 5.3, 5.4, 7.1 |

**Responsibilities & Constraints**
- Обновление стартовой схемы `001_init.up.sql` (и синхронизация [data-model.md](../../system/data-model.md)): замена `voice_preference`/`subs_preference` на `voice_groups_json`, `subtitle_groups_json`, `custom_pattern`, `plan_json` в `anime`, добавление таблицы `external_files`.
- `UpsertRemuxEpisode` фиксирует завершённый эпизод в `anime_remux_episodes` сразу после `os.Rename`.
- `DeletePendingByHash` удаляет в транзакции незавершённую запись `anime` вместе со связанными строками `anime_remux_episodes` и `external_files`.
- `RecoverStaleAnimeProcessing` при запуске переводит застрявшие `processing` в `failed` без удаления готовых чекпоинтов.

**Contracts**: State [x]

### Web & Wiring Layer

#### Web Anime Processing UI (`internal/web/anime_processing.go`, `anime_analysis.go`, `downloads.go`, `handler.go`, `templates/`)

| Field | Detail |
|---|---|
| Intent | Выбор стратегии на экране анализа и отображение результата `DryRun`, фона `remux`, `flat_rename` и ошибок |
| Requirements | 1.1, 1.3, 1.4, 3.3, 4.1, 4.2, 6.1 |

**Responsibilities & Constraints**
- В `templates/anime_analysis.html` внутри формы подтверждения добавляется выбор стратегии (`name="strategy"`: `flat_rename` / `remux`), предзаполненный значением `DefaultStrategy`.
- `handleAnimeApplyPost` валидирует `strategy` и, если `h.animeApplyHandler == nil && h.animeProcessing != nil`, вызывает `h.animeProcessing.ProcessAnime`; аналогично `handleAnimeRetryHandoff` при `POST` вызывает `h.animeProcessing.RetryAnimeRemux` (а при `GET/HEAD` перенаправляет на `/downloads?type=anime`), сохраняя `501` fallback при `h.animeProcessing == nil`.
- Шаблон `templates/anime_result.html` следует [screen-map.md](../../design/screen-map.md): вложенная шапка с `‹ Назад`, баннер состояния (`Пробный запуск (DryRun)` / `Переупаковка запущена в фоне` / `Готово` / ошибка), сводка стратегии, каталогов, тега или категории, перечень операций/дорожек/постера/`extra`/`.ignore`, кнопка «Применить» на экране `DryRun` (с полным пробросом скрытых полей `AnimeAnalysisRequest`: `manual`, `pattern`, `title`, `season`, `voice_group_*`, `sub_group_*`, `ep_num_*`, `ep_*_path_*`, `ep_*_role_*` и выбранной `strategy`) и ссылки возврата в «Загрузки → Аниме».

**Contracts**: API [x]

| Method | Endpoint | Request | Response | Errors |
|---|---|---|---|---|
| POST | `{prefix}/analysis/apply` | Форма анализа + `strategy` + `dry_run` | `anime_result.html` (`200` / `202`) | `400`, `404`, `409`, `422`, `503`, `501` (если сервис не подключён) |
| POST | `{prefix}/anime/retry` | `hash` | `anime_result.html` (`202` / ошибка) | `400`, `404`, `409`, `422`, `503`, `501` (если сервис не подключён) |
| GET / HEAD | `{prefix}/anime/retry` | `hash` | `303` → `{prefix}/downloads?type=anime` | `400` (пустой `hash`), `501` (если сервис не подключён) |

#### QBitAnimeProcessingAdapter & App Wiring (`cmd/zamazka/anime_processing_adapter.go`, `cmd/zamazka/main.go`)

| Field | Detail |
|---|---|
| Intent | Связывание клиента qBittorrent, репозитория, `MKVMergeRunner`, `DiskChecker` и graceful shutdown |
| Requirements | 1.2, 1.3, 4.1, 4.4 |

**Responsibilities & Constraints**
- Адаптер переводит ошибки `qbtypes.AuthError` / `qbtypes.ConnectionError` в `domain.ErrAnimeProcQBittorrentUnavailable`, реализует `GetDownload`, `GetCategorySavePath` (возвращает ошибку при отсутствии категории или пустом `SavePath`), `RenameFile`, `SetCategory` и `EnsureTagAndAssign` (`CreateTags` + `AddTags`).
- В `cmd/zamazka/main.go` перед запуском HTTP-сервера вызывается `animeProcessingSvc.RecoverStaleProcessing(ctx)`, а после остановки HTTP-сервера вызывается ожидание `animeProcessingSvc.Wait()` с ограниченным таймаутом до `store.Close()`.

**Contracts**: Service [x]

## Data Models

### Domain Model (`internal/domain/dto_anime_processing.go`, `entity.go`)

```go
type AnimeProcessState string

const (
	AnimeProcessStateDryRun    AnimeProcessState = "dry_run"
	AnimeProcessStateCompleted AnimeProcessState = "completed"
	AnimeProcessStateStarted   AnimeProcessState = "started"
)

type AnimePlannedFileOp struct {
	Kind       string // "episode" | "track" | "poster" | "extra" | "ignore" | "font"
	SourcePath string
	TargetPath string
	Language   string
	Group      string
	ReuseReady bool
}

type AnimeProcessRequest struct {
	Plan     AnimeEnrichmentPlan
	Strategy AnimeStrategy
	DryRun   bool
}

type AnimeProcessResult struct {
	TorrentHash         string
	Title               string
	SeasonCode          string
	Strategy            AnimeStrategy
	State               AnimeProcessState
	DryRun              bool
	SourcePath          string
	TargetPath          string
	TargetCategory      string
	RemuxTag            string
	ReusedEpisodesCount int
	BuildEpisodesCount  int
	Operations          []AnimePlannedFileOp
	Warnings            []string
}

type ExternalArtifactKind string

const (
	ArtifactRemuxEpisode ExternalArtifactKind = "remux_episode"
	ArtifactRemuxPoster  ExternalArtifactKind = "remux_poster"
	ArtifactRemuxExtra   ExternalArtifactKind = "remux_extra"
	ArtifactIgnoreFile   ExternalArtifactKind = "ignore_file"
	ArtifactPosterFile   ExternalArtifactKind = "poster_file"
	ArtifactNFOFile      ExternalArtifactKind = "nfo_file"
)

type ExternalArtifact struct {
	ContentType DownloadCategory
	TorrentHash string
	Kind        ExternalArtifactKind
	FilePath    string
	SourcePath  string
}
```

### Physical Data Model (`internal/infra/db/migrations/001_init.up.sql`)

Изменения в таблице `anime` (взамен удаляемых `voice_preference` и `subs_preference`) и новая таблица `external_files`:

```sql
CREATE TABLE anime (
    id TEXT PRIMARY KEY,
    torrent_hash TEXT NOT NULL UNIQUE,
    title TEXT NOT NULL,
    season INTEGER NOT NULL DEFAULT 1,
    detected_base TEXT,
    detected_parts TEXT,
    strategy TEXT NOT NULL CHECK(strategy IN ('remux', 'flat_rename')),
    mode TEXT NOT NULL CHECK(mode IN ('auto', 'manual')),
    processing_status TEXT NOT NULL DEFAULT 'idle' CHECK(processing_status IN ('idle', 'processing', 'completed', 'failed')),
    processing_error TEXT NOT NULL DEFAULT '',
    applied BOOLEAN NOT NULL DEFAULT 0,
    orphaned BOOLEAN NOT NULL DEFAULT 0,
    save_path TEXT NOT NULL,
    target_path TEXT,
    voice_groups_json TEXT NOT NULL DEFAULT '[]',
    subtitle_groups_json TEXT NOT NULL DEFAULT '[]',
    custom_pattern TEXT NOT NULL DEFAULT '',
    plan_json TEXT NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE external_files (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    content_type TEXT NOT NULL CHECK(content_type IN ('serial', 'kino', 'anime')),
    torrent_hash TEXT NOT NULL,
    artifact_kind TEXT NOT NULL CHECK(artifact_kind IN ('remux_episode', 'remux_poster', 'remux_extra', 'ignore_file', 'poster_file', 'nfo_file')),
    file_path TEXT NOT NULL,
    source_path TEXT NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(content_type, torrent_hash, file_path)
);

CREATE INDEX idx_external_files_lookup ON external_files(content_type, torrent_hash);
```

## Error Handling

### Error Strategy

| Sentinel-ошибка | HTTP-статус | Поведение и реакция UI |
|---|---|---|
| `ErrAnimeProcQBittorrentUnavailable` | `503 Service Unavailable` | Отказ до изменений, сообщение о недоступности qBittorrent |
| `ErrAnimeProcDownloadNotFound` | `404 Not Found` | Отказ до изменений, ссылка возврата в список загрузок |
| `ErrAnimeProcAlreadyActive` | `409 Conflict` | Блокировка дублирующего запуска поверх активного `remux` |
| `ErrAnimeProcSourcePathMissing`, `ErrAnimeProcTargetCategoryNotSet`, `ErrAnimeProcTargetOverlapsSource` | `422 Unprocessable Entity` | Отказ до создания каталогов/фона, пояснение по настройкам каталогов категорий в qBittorrent |
| `ErrAnimeProcMKVMergeUnavailable`, `ErrAnimeProcInsufficientDiskSpace`, `ErrAnimeProcInsufficientInodes` | `422 Unprocessable Entity` | Отказ до создания каталогов/фона, указание причины (отсутствует `mkvmerge` или нехватка места/inode) |
| `ErrAnimeProcNoRetryPlan`, `ErrAnimeProcInvalidStrategy` | `422 Unprocessable Entity` | Предложение выполнить повторный анализ загрузки |

- **Ошибки во время выполнения `flat_rename` (`5.3`):** немедленная остановка цикла, отсутствие `SetCategory` и отсутствие записи `completed` в истории.
- **Ошибки во время фонового `remux` (`5.1`, `5.2`):** удаление незавершённого `.tmp`, фиксация `processing_status = 'failed'` и причины в `processing_error`, сохранение уже завершённых `anime_remux_episodes` для `retry`, без присвоения тега `zamazano`.
- **Ошибка тега qBittorrent после сборки (`5.4`):** готовые MKV, постер и `extra` сохраняются, запись переводится в `completed` (`applied = true`) с предупреждением в `processing_error` и журнале `slog`.

### Monitoring

Модульные структурные JSON-логи `log/slog` (`animeprocessing`, `remuxer`, `qbittorrent`, `repository`, `web`) фиксируют старт/завершение фоновых задач, пропуски переиспользуемых эпизодов, перекодировки субтитров, предупреждения тегирования и причины сбоев без раскрытия учётных данных qBittorrent.

## Testing Strategy

- **Unit Tests (`internal/infra/remuxer/subtitles_test.go`, `disk_test.go`, `mkvmerge_test.go`):**
  - Конвертация не-UTF-8 субтитров (`Windows-1251`, `Windows-1252`, `UTF-16 LE/BE`, `Shift_JIS`) во временные файлы без модификации исходников и пропуск валидного UTF-8 (`3.6`).
  - Передача `--language`, `--track-name` (имена групп и языки вместо обезличенных номеров), `--attachment-mime-type`/`--attach-file` для `.ttf`/`.otf`, атомарное переименование `.tmp -> .mkv` и удаление `.tmp` при сбое или отмене контекста (`3.1`, `3.4–3.6`, `5.1`).
  - Проверка нехватки места и inode на существующем предке несуществующего целевого каталога (`3.2`, `3.3`).
- **Unit / Integration Tests (`internal/infra/qbittorrent/v3/categories_tags_test.go`, `internal/infra/db/db_test.go`, `repository_downloads_test.go`):**
  - Парсинг `/api/v2/torrents/categories`, вызовы `createTags`/`addTags`/`removeTags`, form body и `403 -> AuthError` (`1.2–1.3`, `4.4`).
  - Сохранение `plan_json`, `voice_groups_json`, `subtitle_groups_json`, `custom_pattern`, `UpsertRemuxEpisode`, `external_files`, `RecoverStaleAnimeProcessing` и транзакционная очистка в `DeletePendingByHash` (`2.4–2.5`, `4.2–4.3`, `7.1`).
- **Component Tests (`internal/usecase/animeprocessing/service_test.go`):**
  - Отказы до мутаций: недоступность qBittorrent, пустой `SavePath`, незаданный `savePath` целевой категории, совпадение или взаимная вложенность исходного и целевого каталогов (включая symlink и регистр на macOS/Windows), отсутствие `mkvmerge`, нехватка места/inode, дубликат активной задачи (`1.2–1.4`, `3.1–3.3`).
  - `flat_rename`: переименование видео, спецвыпусков, выбранных дорожек, постера и `extra`, `.ignore` только в невыбранных подкаталогах (без корня и `extras`), `SetCategory`, запись истории и `external_files`, защита при ошибке `RenameFile`/`SetCategory` (`2.1–2.5`, `5.3`).
  - Фоновый `remux`: немедленный возврат `started`, статус `processing` → `completed`, сохранение сырой категории, `CreateTags`+`AddTags` (`zamazano`), отсутствие `RenameFile` для готовых MKV, сохранение MKV и предупреждение при сбое тегирования, статус `failed` без тега и удаление `.tmp` при ошибке `mkvmerge` (`3.7–3.8`, `4.1–4.4`, `5.1–5.2`, `5.4`).
  - `DryRun`: возврат полного списка операций и целевых путей для обеих стратегий без запуска `mkvmerge`, записи файлов, изменения qBittorrent и истории (`6.1–6.2`).
  - `RetryAnimeRemux` и повторное применение: пропуск целых неизменившихся эпизодов, учёт только оставшихся эпизодов при проверке диска/inode, полная пересборка при изменении отпечатка/целевого пути или повреждении/удалении MKV (`7.1–7.4`).
- **Web & Wiring Tests (`internal/web/anime_processing_test.go`, `anime_analysis_test.go`, `cmd/zamazka/anime_processing_adapter_test.go`, `main_test.go`):**
  - `httptest` + `goquery`: селектор стратегии в `anime_analysis.html`, переходы `POST /analysis/apply` (`DryRun`, сквозной `DryRun -> Применить` с сохранением ручного паттерна, групп и ролей, `flat_rename`, `remux`, ошибки `409`/`422`/`503`) и `POST /anime/retry`, экран `anime_result.html`, сохранение обратной совместимости `501` при `nil` обработчике, адаптер и сборка в `cmd/zamazka`, прогон `mise run check`.
