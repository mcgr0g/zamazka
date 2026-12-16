# Модель данных

## Источник истины

Фактическая схема локальной SQLite-базы (`zamazka.db`) задаётся встроенной миграцией `001_init.up.sql` в `internal/infra/db/migrations/` и используется репозиторием `internal/infra/db` (`Repository`). При открытии хранилища `db.New` автоматически применяет встроенные миграции.

Пока в репозитории отсутствуют release-теги `v*` (и до явной стабилизации схемы для обновления существующих баз на NAS), изменения схемы вносятся непосредственно в `001_init.up.sql`. После заморозки стартовой схемы новые изменения оформляются отдельными инкрементальными миграциями `002_*.up.sql` и далее.

## Абстракция таблиц

Физическое разделение истории на таблицы `serial`, `kino`, `anime` и `anime_remux_episodes` инкапсулируется в инфраструктурном пакете `internal/infra/db`. Прикладной слой (`internal/usecase`) работает с доменными сущностями (`domain.Serial`, `domain.Kino`, `domain.Anime`, `domain.AnimeRemuxCheckpoint`) через потребительский интерфейс репозитория (например, `processor.MediaRepository`, `animeanalysis.RemuxHistoryReader`), не зная деталей SQL-схемы и имён таблиц. Это предотвращает циклические зависимости и позволяет менять раскладку хранения без переписывания сценариев.

## Таблицы и индексы

| Таблица | Состав данных | Индексы |
|---|---|---|
| `serial` | `id`, `torrent_hash` (UNIQUE), `title`, `detected_base`, `detected_parts`, `custom_pattern`, `poster_url`, `mode`, `applied`, `orphaned`, `save_path`, `created_at`, `updated_at` | `idx_serial_applied_title`, `idx_serial_torrent_hash`, `idx_serial_orphaned` (`WHERE orphaned = 1`), `idx_serial_orphaned_path` (`WHERE orphaned = 0`) |
| `kino` | `id`, `torrent_hash` (UNIQUE), `title`, `year`, `detected_base`, `detected_parts`, `poster_url`, `mode`, `applied`, `orphaned`, `save_path`, `created_at`, `updated_at` | `idx_kino_applied_title`, `idx_kino_torrent_hash`, `idx_kino_orphaned` (`WHERE orphaned = 1`), `idx_kino_orphaned_path` (`WHERE orphaned = 0`) |
| `anime` | `id`, `torrent_hash` (UNIQUE), `title`, `season`, `detected_base`, `detected_parts`, `strategy`, `mode`, `processing_status`, `processing_error`, `applied`, `orphaned`, `save_path`, `target_path`, `voice_preference`, `subs_preference`, `created_at`, `updated_at` | `idx_anime_hash`, `idx_anime_orphaned_path` (`WHERE orphaned = 0`) |
| `anime_remux_episodes` | `torrent_hash`, `episode_number`, `target_name`, `target_file_path`, `video_path`, `audio_paths_json`, `subtitle_paths_json`, `font_paths_json`, `build_fingerprint`, `file_size`, `completed_at` (PK `(torrent_hash, episode_number)`) | `idx_anime_remux_episodes_hash` |

Хеш загрузки (`torrent_hash`) уникален в основных таблицах `serial`, `kino` и `anime`, а в `anime_remux_episodes` составной первичный ключ `(torrent_hash, episode_number)` фиксирует контрольную точку каждого завершённого эпизода переупаковки. Поля `detected_parts`, `audio_paths_json`, `subtitle_paths_json` и `font_paths_json` хранятся как плоские JSON-массивы строк в текстовом поле и сериализуются/десериализуются репозиторием. Ограничения `CHECK` контролируют допустимые значения `mode` (`auto`, `manual`), `strategy` (`remux`, `flat_rename`) и `processing_status` (`idle`, `processing`, `completed`, `failed`).

## Семантика ключевых полей

- **`detected_base`**: общая неизменяемая часть имени файлов/каталога загрузки, выделенная при анализе.
- **`detected_parts`**: плоский JSON-массив исходных переменных частиц файлов (например, фрагменты серий для сериалов и аниме или метаданные версии для фильмов), используемый для вычисления дельты при перезагрузке.
- **`custom_pattern`**: сохранённый пользовательский паттерн разбора для ручного режима, переиспользуемый в [post-actions](../specs/post-actions/requirements.md) и [redownload](../specs/redownload/requirements.md). В текущей схеме поле присутствует только в `serial`.
- **`mode`**: режим разбора загрузки (`auto` или `manual`).
- **`applied`**: признак того, что обогащение было применено к загрузке.
- **`orphaned`**: признак потеряшки (`0` — загрузка присутствует в qBittorrent, `1` — торрент отсутствует в qBittorrent по сохранённому хешу).
- **`save_path`**: исходный каталог загрузки в qBittorrent; используется для сопоставления перезагруженных раздач и поиска остатков на диске.
- **`strategy`** (`anime`): применённая стратегия обработки аниме (`flat_rename` или `remux`).
- **`processing_status`** (`anime`): состояние обработки/переупаковки (`idle`, `processing`, `completed`, `failed`).
- **`processing_error`** (`anime`): текст причины последнего сбоя фоновой переупаковки (по умолчанию пустая строка).
- **`target_path`** (`anime`): каталог готовых файлов `remux` (по актуальным требованиям [anime-processing](../specs/anime-processing/requirements.md) определяется по пути целевой категории qBittorrent).
- **`season`, `voice_preference`, `subs_preference`** (`anime`): унаследованные поля, помеченные в `001_init.up.sql` к удалению/пересмотру. Одиночные строковые поля `voice_preference` и `subs_preference` не позволяют сохранить упорядоченный список нескольких выбранных групп озвучки и субтитров, требуемый в [anime-analysis](../specs/anime-analysis/requirements.md), [anime-processing](../specs/anime-processing/requirements.md) и [redownload](../specs/redownload/requirements.md); при проектировании этих спецификаций они подлежат замене на структуру упорядоченного списка групп.
- **`anime_remux_episodes`** (`target_name`, `target_file_path`, `video_path`, `audio_paths_json`, `subtitle_paths_json`, `font_paths_json`, `build_fingerprint`, `file_size`, `completed_at`): контрольные точки завершённых эпизодов переупаковки для определения готовности к переиспользованию при повторном анализе сбойного или незавершённого `remux` (`GetIncompleteRemux`); `build_fingerprint` фиксирует детерминированный отпечаток сборки, а `target_file_path` и `file_size` используются для проверки целостности готового MKV на диске.

## Флаг `orphaned` в основных таблицах

Признак потеряшки хранится непосредственно в таблицах `serial`, `kino` и `anime`, а не в отдельной таблице:

- не требуются перенос строк между таблицами и каскадные операции при изменении статуса;
- сохраняется единая точка управления жизненным циклом записи (включая автоматическое снятие `orphaned = 0`, если торрент снова появился в qBittorrent или запись обновлена новым хешем при перезагрузке);
- выборка раздела «Потеряшки» сводится к простому предикату `orphaned = 1`, ускоряемому частичными индексами.

## Ограничения текущей схемы и направления развития

Текущая схема `001_init.up.sql` отражает только базовую структуру и имеет известные ограничения, которые закрываются на этапе проектирования и реализации соответствующих спецификаций (до заморозки схемы — правками в `001_init.up.sql`, после — инкрементальными миграциями):

- **Граница анализа и применения**: нет полей `InputSnapshot`, отпечатка и сериализованного `ProcessingPlan`; формат хранения и версионирование плана — открытые проектные решения в [ADR-001](decisions/ADR-001-analysis-processing-boundary.md) (`proposed`).
- **Единый реестр внешних файлов приложения**: в схеме нет отдельного учёта путей, созданных `zamazka` на диске (`.nfo`, `.ignore`, скачанный файл постера, готовые MKV и сопутствующие файлы `remux`), необходимого для согласованного отображения и очистки в [processing-history](../specs/processing-history/requirements.md), [post-actions](../specs/post-actions/requirements.md) и [orphan-handling](../specs/orphan-handling/requirements.md).
- **Исходные имена и размеры файлов**: для повторного переименования по новому паттерну в [post-actions](../specs/post-actions/requirements.md), выгрузки подробного отчёта в [processing-history](../specs/processing-history/requirements.md) и проверки сходства состава файлов в [redownload](../specs/redownload/requirements.md) требуется хранить неизменные исходные имена (и размеры) отдельно от текущих итоговых имён.
- **Выравнивание полей и индексов**:
  - `custom_pattern` отсутствует в `kino` и `anime`, а `poster_url` — в `anime`;
  - в таблице `anime` отсутствует частичный индекс `WHERE orphaned = 1`;
  - индексы `idx_*_orphaned_path` и текущие запросы `Find*ByPath` фильтруют `WHERE orphaned = 0`, тогда как [redownload](../specs/redownload/requirements.md) требует сопоставлять перезагрузки также с записями в статусе `orphaned = 1`;
  - в текущем коде `processor` при сохранении записи в `SavePath` по ошибке попадает хеш торрента — это известное отклонение реализации, подлежащее исправлению при проектировании и реализации конвейеров.
