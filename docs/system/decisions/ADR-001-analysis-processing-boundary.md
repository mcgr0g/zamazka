# ADR-001: Граница анализа и применения

## Статус

`accepted` — реализовано в рабочем контуре приложения (`internal/domain`, `movieanalysis`, `seriesanalysis`, `animeanalysis`, `applyprocessing`, `animeprocessing`, `internal/infra/db`, `internal/web`, `cmd/zamazka`).

## Контекст

Принято продуктовое правило: применение обогащения всегда выполняется по подтверждённому результату анализа. В исходном прототипе `internal/usecase/processor` метод `ProcessTorrentAnalysis` возвращал DTO без снимка входа, а `processStandardPipeline` и `processAnimePipeline` заново читали список файлов из qBittorrent и строили действия из `ApplyFixesRequest`, из-за чего подтверждённый пользователем набор операций не был связан с неизменяемым снимком входа.

## Решение

Введена явная граница `InputSnapshot` → `AnalysisResult` → `ProcessingPlan` → `Apply` (см. [contracts/analysis-and-plan.md](../contracts/analysis-and-plan.md)):

- версионированный `InputSnapshot` (`InputSnapshotVersion = 1`) и криптографический отпечаток `ComputeFilesFingerprint` (SHA-256 по версии, хешу и канонически отсортированным парам `(NormalizedPath, Size)`) вычисляются на фазе анализа (`movieanalysis`, `seriesanalysis`, `animeanalysis`) и включаются в `MovieRenamePlan`, `SeriesRenamePlan` и `AnimeEnrichmentPlan`;
- единый прикладной шлюз `internal/usecase/applyprocessing` перед первым побочным эффектом проверяет валидность плана/снимка и сверяет `ComputeFilesFingerprint` с актуальными файлами загрузки в qBittorrent при применении фильмов, сериалов, аниме (вне `DryRun`) и при прямом повторе переупаковки (`RetryAnimeRemux`, вместе со сверкой `ComputePlanDigest` по сохранённому `plan_json`);
- несовпадение отпечатка останавливает применение без изменений внешних систем (`ErrApplySnapshotMismatch`, HTTP `409`) и предлагает пользователю повторить анализ;
- режим `DryRun` использует тот же подтверждённый план, показывает планируемые операции пользователю (с сохранением `snapshot_json`/`plan_json` для финального подтверждения) и пишет структурный JSON-лог через `log/slog` без побочных эффектов в qBittorrent, файловой системе и истории;
- частичные сбои и отказ сохранения истории после успешных операций в qBittorrent оформляются через `*domain.ApplyPartialError` и `ErrApplyHistorySaveFailed`.

## Примечания по реализации

- Утверждённые проектные решения по формату `InputSnapshot`, расчёту отпечатка, контрольной сумме плана `PlanDigest` (в таблицах `kino`, `serial`, `anime`), переносу подтверждённых планов через серверные формы Web UI (`apply_result.html` и `anime_result.html`) и делегированию сложных аниме в `animeprocessing` зафиксированы в `docs/specs/apply-processing/design.md` и `docs/system/data-model.md`.
- Устаревший пакет `internal/usecase/processor` не используется в `cmd/zamazka` и сохранён временно вне рабочего контура.

## Последствия

Пользователь получает подтверждаемую границу между анализом и применением для фильмов, сериалов и аниме; исключено молчаливое пересчитывание состава файлов после подтверждения и обеспечены прозрачные отчёты при частичных сбоях и безопасный прямой повтор переупаковки.
