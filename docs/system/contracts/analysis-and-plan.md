# Контракт анализа и применения

## Статус

Граница между анализом и применением по [ADR-001](../decisions/ADR-001-analysis-processing-boundary.md) **принята и реализована** в рабочем контуре приложения (`internal/domain`, `movieanalysis`, `seriesanalysis`, `animeanalysis`, `applyprocessing`, `animeprocessing`, `internal/infra/db`, `internal/web` и `cmd/zamazka`). Устаревший пакет `internal/usecase/processor` не обновлялся и не используется при сборке приложения.

## Контракт фаз

Граница фаз строится вокруг неизменяемого снимка входа и подтверждаемого плана:

1. **`InputSnapshot` (`internal/domain/snapshot.go`)**: версионированная структура (`InputSnapshotVersion = 1`) фиксирует хеш загрузки (`TorrentHash`), канонически нормализованный (`NormalizeSnapshotPath`) и отсортированный по `(Path, Size, Kind)` список файлов (`[]InputSnapshotFile`), версии парсера и конфигурации (`ParserVersion`, `ConfigVersion`) и криптографический отпечаток `FilesFingerprint` (`ComputeFilesFingerprint` — SHA-256 с length-prefixed полями по версии, хешу и отсортированным парам `(NormalizedPath, Size)`).
2. **`AnalysisResult` (`movieanalysis`, `seriesanalysis`, `animeanalysis`)**: строится без побочных эффектов в qBittorrent, на диске и в истории и при наличии доступного плана включает `InputSnapshot` и метаданные для истории. Для аниме-загрузки пересчёт без изменения сработавшего паттерна (уточнение групп, порядка, ролей спорных видео, названия или сезона) сохраняет контекст сработавшей стратегии (`folder_pattern`, `MatchedStrategyName`) и `ModeAuto`, а явное изменение паттерна (или пересчёт при отсутствии сработавшей стратегии) переводит разбор в ручной паттерн (`ModeManual` без `folder_pattern`).
3. **Подтверждаемый план (`MovieRenamePlan`, `SeriesRenamePlan`, `AnimeEnrichmentPlan`)**: фиксирует ровно тот набор операций переименования, смены категории, исключённых элементов, тегирования или переупаковки, который пользователь проверил и подтвердил; передаётся через HTML-формы Web UI (`snapshot_json` для фильмов и сериалов, `plan_json` для аниме) без повторного анализа при применении. В `AnimeEnrichmentPlan` список `ExtraFiles` содержит только активные бонусы (бонусные звуковые дорожки и субтитры отключённых пользователем аниме-групп исключаются из `ExtraFiles` и переносятся в `SkippedFiles`).
4. **Применение (`internal/usecase/applyprocessing`)**: единый шлюз (`ApplyMovie`, `ApplySeries`, `ApplyAnime`, `RetryAnimeRemux`), проверяющий валидность плана и снимка (`ValidateInputSnapshot`) и сверяющий `ComputeFilesFingerprint` по актуальному списку файлов из qBittorrent до первого побочного эффекта:
   - при расхождении отпечатка (`ErrApplySnapshotMismatch`, HTTP `409`), отсутствии загрузки (`ErrApplyDownloadNotFound`, HTTP `404`) или недоступности qBittorrent (`ErrApplyQBittorrentUnavailable`, HTTP `503`) применение останавливается до любых изменений qBittorrent, диска и истории и предлагает повторить анализ;
   - при совпадении отпечатка фильмы и сериалы выполняют строго подтверждённые переименования, перевод категории (с ожиданием переноса при `AutoTMM`) и сохранение в SQLite (`plan_json`, `plan_digest`, `custom_pattern`, `save_path`), а сложные аниме делегируются в `animeprocessing.Service`;
   - при сбое на любом внешнем шаге или ошибке сохранения истории после успешных операций в qBittorrent возвращается структурированный `*domain.ApplyPartialError` с фактически выполненными и оставшимися шагами (`ErrApplyHistorySaveFailed` при отказе БД после внешних изменений).
5. **Прямой повтор (`RetryAnimeRemux`)**: загружает `Anime` из SQLite, сверяет `PlanDigest` (`ComputePlanDigest(plan_json)`) и валидность `InputSnapshot`, проверяет актуальный отпечаток файлов загрузки в qBittorrent и только при полном совпадении передаёт продолжение переупаковки в `animeprocessing.Service.RetryAnimeRemux`.

Режим **`DryRun`** формирует точный перечень операций подтверждённого плана, показывает его пользователю (со скрытыми полями для перехода к реальному подтверждению с тем же `InputSnapshot`) и пишет диагностический структурный JSON-лог через `log/slog`, не изменяя qBittorrent, файловую систему и историю.

## Отпечаток сборки и расчётный целевой путь эпизода аниме

Для согласованной сверки переиспользования MKV при незавершённой переупаковке используются общие чистые функции `internal/domain/anime_remux.go`:

1. **`BuildEpisodeFingerprint(targetName, videoPath, tracks, fontPaths)`**: вычисляет детерминированный SHA-256 отпечаток (версия `anime-episode-fp/v2`) с length-prefixed полями по:
   - итоговому имени MKV-файла (`targetName`);
   - каноническому относительному пути основного видео (`NormalizeSnapshotPath`);
   - упорядоченному срезу выбранных дорожек в точном порядке передачи в `mkvmerge` — для каждой дорожки фиксируются тип (`Kind`), канонический путь (`NormalizeSnapshotPath`), фактическая языковая метка ISO 639-2 (`NormalizeRemuxTrackLanguage`: `rus`, `eng`, `jpn`, 3-буквенный код или `und`) и очищенное имя группы (`Group`);
   - лексикографически отсортированным каноническим путям шрифтов (`FontFiles`).
2. **Расчётный целевой путь**: `SanitizePathComponent`, `AnimeSeasonFolderName`, `BuildAnimeRemuxTargetDir`, `ResolveAnimeRemuxEpisodeTargetName` и `BuildAnimeRemuxEpisodeTargetPath` определяют единое правило построения пути `<categorySavePath>/<SanitizedTitle>/Season XX/<TargetName.mkv>` как для анализа (`animeanalysis`), так и для исполнения переупаковки (`animeprocessing`).
3. **Сверка переиспользования MKV при анализе**: проверка готового MKV выполняется по текущему расчётному пути на основе актуального пути сохранения целевой категории из qBittorrent (а не только по прежнему пути из контрольной точки). Недоступность пути категории или каталога на диске отделяется от отсутствия или повреждения файла: при ошибке чтения каталога/категории пропуск сборки не обещается, файлы не объявляются повреждёнными, а пользователю выводится нейтральное предупреждение без блокировки редактирования и подтверждения плана.
4. **Двустороннее непересечение каталогов при `remux` (`internal/usecase/animeprocessing/paths.go`)**: до запуска переупаковки и в режиме `DryRun` проверяется отсутствие пересечения исходного каталога загрузки (`SavePath`) как с корнем целевой категории (`catSavePath`), так и с конечным каталогом сезона (`targetDir`): запрещены совпадение и взаимная вложенность в любую сторону, с предварительным раскрытием символических ссылок по существующим предкам (включая относительные и висячие ссылки на несуществующие цели) и регистронезависимым сравнением на macOS и Windows.

## Legacy-расхождение

В неиспользуемом пакете `internal/usecase/processor`:

- `ProcessTorrentAnalysis` возвращает DTO без `InputSnapshot`;
- `processStandardPipeline` и `processAnimePipeline` повторно запрашивают список файлов у qBittorrent и формируют действия из `ApplyFixesRequest`;
- проверка отпечатка, `PlanDigest` и отчётность о частичном выполнении отсутствуют.

Этот пакет сохранён временно и в `cmd/zamazka` не вызывается.
