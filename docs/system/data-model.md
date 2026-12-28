# Модель данных

## Источник истины

Фактическая схема локальной SQLite-базы (`zamazka.db`) задаётся встроенной миграцией `001_init.up.sql` в `internal/infra/db/migrations/` и используется репозиторием `internal/infra/db` (`Repository`). При открытии хранилища `db.New` автоматически применяет встроенные миграции.

Пока в репозитории отсутствуют release-теги `v*` (и до явной стабилизации схемы для обновления существующих баз на NAS), изменения схемы вносятся непосредственно в `001_init.up.sql`. После заморозки стартовой схемы новые изменения оформляются отдельными инкрементальными миграциями `002_*.up.sql` и далее.

## Абстракция таблиц

Физическое разделение истории на таблицы `serial`, `kino`, `anime`, `anime_remux_episodes` и `external_files` инкапсулируется в инфраструктурном пакете `internal/infra/db`. Прикладной слой (`internal/usecase`) работает с доменными сущностями (`domain.Serial`, `domain.Kino`, `domain.Anime`, `domain.AnimeRemuxCheckpoint`, `domain.ExternalArtifact`) через потребительский интерфейс репозитория (например, `processinghistory.Repository`, `animeanalysis.RemuxHistoryReader`), не зная деталей SQL-схемы и имён таблиц. Это предотвращает циклические зависимости и позволяет менять раскладку хранения без переписывания сценариев.

## Таблицы и индексы

| Таблица | Состав данных | Индексы |
|---|---|---|
| `serial` | `id`, `torrent_hash` (UNIQUE), `title`, `detected_base`, `detected_parts`, `custom_pattern`, `poster_url`, `mode`, `applied`, `orphaned`, `save_path`, `plan_json`, `plan_digest`, `completed_at`, `history_revision`, `history_summary_json`, `history_result_json`, `created_at`, `updated_at` | `idx_serial_applied_title`, `idx_serial_torrent_hash`, `idx_serial_orphaned` (`WHERE orphaned = 1`), `idx_serial_orphaned_path` (`WHERE applied = 1 AND completed_at IS NOT NULL AND history_revision <> ''`), `idx_serial_history_completed` (`WHERE applied = 1 AND completed_at IS NOT NULL AND history_revision <> ''`) |
| `kino` | `id`, `torrent_hash` (UNIQUE), `title`, `year`, `detected_base`, `detected_parts`, `custom_pattern`, `poster_url`, `mode`, `applied`, `orphaned`, `save_path`, `plan_json`, `plan_digest`, `completed_at`, `history_revision`, `history_summary_json`, `history_result_json`, `created_at`, `updated_at` | `idx_kino_applied_title`, `idx_kino_torrent_hash`, `idx_kino_orphaned` (`WHERE orphaned = 1`), `idx_kino_orphaned_path` (`WHERE applied = 1 AND completed_at IS NOT NULL AND history_revision <> ''`), `idx_kino_history_completed` (`WHERE applied = 1 AND completed_at IS NOT NULL AND history_revision <> ''`) |
| `anime` | `id`, `torrent_hash` (UNIQUE), `title`, `season`, `detected_base`, `detected_parts`, `strategy`, `mode`, `processing_status`, `processing_error`, `applied`, `orphaned`, `save_path`, `target_path`, `voice_groups_json`, `subtitle_groups_json`, `custom_pattern`, `poster_url`, `plan_json`, `plan_digest`, `completed_at`, `history_revision`, `history_summary_json`, `history_result_json`, `remux_finalization_json`, `created_at`, `updated_at` | `idx_anime_hash`, `idx_anime_orphaned` (`WHERE orphaned = 1`), `idx_anime_orphaned_path` (`WHERE applied = 1 AND processing_status = 'completed' AND completed_at IS NOT NULL AND history_revision <> '' AND remux_finalization_json IS NULL`), `idx_anime_history_completed` (`WHERE applied = 1 AND processing_status = 'completed' AND completed_at IS NOT NULL AND history_revision <> '' AND remux_finalization_json IS NULL`) |
| `anime_remux_episodes` | `torrent_hash`, `episode_number`, `target_name`, `target_file_path`, `video_path`, `audio_paths_json`, `subtitle_paths_json`, `font_paths_json`, `build_fingerprint`, `file_size`, `completed_at` (PK `(torrent_hash, episode_number)`) | `idx_anime_remux_episodes_hash` |
| `external_files` | `id`, `content_type`, `torrent_hash`, `artifact_kind`, `file_path`, `source_path`, `device_id`, `inode`, `file_size`, `mtime_unix_nano`, `created_at` (`UNIQUE(content_type, torrent_hash, file_path)`) | `idx_external_files_lookup` |

Хеш загрузки (`torrent_hash`) уникален в основных таблицах `serial`, `kino` и `anime`, в `anime_remux_episodes` составной первичный ключ `(torrent_hash, episode_number)` фиксирует контрольную точку каждого завершённого эпизода переупаковки, а в `external_files` уникальность `(content_type, torrent_hash, file_path)` защищает реестр от дублирования созданных на диске файлов. Поля `detected_parts`, `voice_groups_json`, `subtitle_groups_json`, `audio_paths_json`, `subtitle_paths_json` и `font_paths_json` хранятся как плоские JSON-массивы строк в текстовом поле и сериализуются/десериализуются репозиторием, а `plan_json` и `plan_digest` хранят сериализованный подтверждённый план обогащения (включая `InputSnapshot`) и его контрольную сумму SHA-256 в таблицах `kino`, `serial` и `anime`. Ограничения `CHECK` контролируют допустимые значения `mode` (`auto`, `manual`), `strategy` (`remux`, `flat_rename`), `processing_status` (`idle`, `processing`, `completed`, `failed`), `content_type` (`serial`, `kino`, `anime`) и `artifact_kind` (`remux_episode`, `remux_poster`, `remux_extra`, `ignore_file`, `poster_file`, `nfo_file`).

## Семантика ключевых полей

- **`detected_base`**: общая неизменяемая часть имени файлов/каталога загрузки, выделенная при анализе.
- **`detected_parts`**: плоский JSON-массив исходных переменных частиц файлов (например, фрагменты серий для сериалов и аниме или метаданные версии для фильмов), используемый для вычисления дельты при перезагрузке.
- **`custom_pattern`**: сохранённый пользовательский паттерн разбора для ручного режима в таблицах `kino`, `serial` и `anime`, переиспользуемый в [post-actions](../specs/post-actions/requirements.md) и [redownload](../specs/redownload/requirements.md).
- **`mode`**: режим разбора загрузки (`auto` или `manual`).
- **`applied`**: признак того, что обогащение было применено к загрузке.
- **`orphaned`**: признак потеряшки (`0` — загрузка присутствует в qBittorrent, `1` — торрент отсутствует в qBittorrent по сохранённому хешу).
- **`save_path`**: исходный каталог загрузки в qBittorrent; используется для сопоставления перезагруженных раздач и поиска остатков на диске.
- **`plan_json`, `plan_digest`**: сериализованный подтверждённый план обогащения (вместе со снимком входных файлов `InputSnapshot`) и его детерминированная контрольная сумма SHA-256 в таблицах `kino`, `serial` и `anime`, используемые для проверки неизменности сохранённого плана при прямом повторе (`retry`) и переиспользования в смежных сценариях.
- **`completed_at`, `history_revision`, `history_summary_json`, `history_result_json`** (`kino`, `serial`, `anime`): опубликованный факт завершённого обогащения. `history_revision` — непрозрачная версия конкретной публикации (не выводится из времени или дайджеста плана) для проверки подтверждаемого действия; `history_summary_json` хранит компактную проекцию для списков и карточки, `history_result_json` — полный факт для отчёта и области очистки. Предикат завершения: `applied = 1`, `completed_at IS NOT NULL`, `history_revision <> ''`, а для аниме также `processing_status = 'completed'` и отсутствие подготовленной стадии.
- **`remux_finalization_json`** (`anime`): nullable-стадия подготовленной финализации переупаковки с идентификатором попытки, предназначенным тегом и подготовленным фактом. Запись не попадает в завершённые проекции до публикации; сбрасывается в `failed` при возврате к сборке.
- **`strategy`** (`anime`): применённая стратегия обработки аниме (`flat_rename` или `remux`).
- **`processing_status`** (`anime`): состояние обработки/переупаковки (`idle`, `processing`, `completed`, `failed`).
- **`processing_error`** (`anime`): текст причины последнего сбоя фоновой переупаковки или предупреждения завершённого этапа отметки в qBittorrent (по умолчанию пустая строка).
- **`target_path`** (`anime`): каталог готовых файлов `remux`, определяемый на основании пути целевой категории qBittorrent в [anime-processing](../specs/anime-processing/requirements.md).
- **`voice_groups_json`, `subtitle_groups_json`** (`anime`): упорядоченные списки выбранных групп озвучки и субтитров (JSON-массивы строк) для повторной попытки (`retry`) и переиспользования в смежных сценариях; устаревшее поле `season` остаётся в схеме до отдельной ревизии.
- **`anime_remux_episodes`** (`target_name`, `target_file_path`, `video_path`, `audio_paths_json`, `subtitle_paths_json`, `font_paths_json`, `build_fingerprint`, `file_size`, `completed_at`): контрольные точки завершённых эпизодов переупаковки для определения готовности к переиспользованию при повторном анализе сбойного или незавершённого `remux` (`GetIncompleteRemux`); `build_fingerprint` фиксирует детерминированный отпечаток сборки, а `target_file_path` и `file_size` используются для проверки целостности готового MKV на диске. Эти контрольные точки носят временный характер: они штатно очищаются при публикации завершённой переупаковки (`PublishRemuxCompletion` и замена хеша в `redownload`) и не читаются и не изменяются сценариями `post-actions` и `redownload`.
- **`external_files`** (`content_type`, `torrent_hash`, `artifact_kind`, `file_path`, `source_path`, `device_id`, `inode`, `file_size`, `mtime_unix_nano`, `created_at`): единый реестр внешних файлов, созданных приложением на диске вне qBittorrent (готовые MKV-эпизоды, постеры и `extra` после `remux`, файлы `.ignore`, скачанные постеры и `.nfo`), используемый для согласованного отображения, очистки и отката в [anime-processing](../specs/anime-processing/requirements.md), [processing-history](../specs/processing-history/requirements.md), [post-actions](../specs/post-actions/requirements.md) и [orphan-handling](../specs/orphan-handling/requirements.md). Поля `device_id`, `inode`, `file_size`, `mtime_unix_nano` фиксируют идентичность объекта при публикации: на Unix сверяются все четыре, на платформах без `dev`/`ino` — размер и время изменения.

## Флаг `orphaned` в основных таблицах

Признак потеряшки хранится непосредственно в таблицах `serial`, `kino` и `anime`, а не в отдельной таблице:

- не требуются перенос строк между таблицами и каскадные операции при изменении статуса;
- сохраняется единая точка управления жизненным циклом записи (включая автоматическое снятие `orphaned = 0`, если торрент снова появился в qBittorrent или запись обновлена новым хешем при перезагрузке);
- выборка раздела «Потеряшки» сводится к простому предикату `orphaned = 1`, ускоряемому частичными индексами.

## Ограничения текущей схемы и направления развития

Текущая схема `001_init.up.sql` сохраняет ряд известных ограничений, которые закрываются на этапе проектирования и реализации соответствующих спецификаций (до заморозки схемы — правками в `001_init.up.sql`, после — инкрементальными миграциями):

- **Граница анализа и применения (`InputSnapshot`)**: поля `plan_json` и `plan_digest` добавлены в таблицы `kino`, `serial` и `anime` (см. [ADR-001](decisions/ADR-001-analysis-processing-boundary.md)), что обеспечивает хранение сериализованного снимка входа и контрольной суммы плана во всех категориях для [apply-processing](../specs/apply-processing/requirements.md).
- **Исходные имена и размеры файлов**: для повторного переименования по новому паттерну в [post-actions](../specs/post-actions/requirements.md), выгрузки подробного отчёта в [processing-history](../specs/processing-history/requirements.md) и проверки сходства состава файлов в [redownload](../specs/redownload/requirements.md) требуется хранить неизменные исходные имена (и размеры) отдельно от текущих итоговых имён.
- **Выравнивание полей и индексов**: индексы `idx_*_orphaned_path` обновлены на все завершённые записи (включая `orphaned = 1`), устаревшие `Find*ByPath` удалены в пользу `ListCompletedForRedownload`.
