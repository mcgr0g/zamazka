# Контракт анализа и применения

## Статус

Целевая граница между анализом и применением имеет статус `proposed` (см. [ADR-001](../decisions/ADR-001-analysis-processing-boundary.md)). Текущий DTO-контракт в `internal/usecase/processor` требует доработки до соответствия этой границе.

## Целевая модель

Граница фаз строится вокруг неизменяемого снимка входа и подтверждаемого плана:

1. **`InputSnapshot`** фиксирует хеш загрузки, полный канонически отсортированный список файлов, нормализованные пути, классифицированные типы файлов, а также версии парсера и конфигурации, действовавшие при анализе.
2. **`AnalysisResult`** строится исключительно из `InputSnapshot` и содержит распознанные сведения, предупреждения и диагностику без побочных эффектов в qBittorrent, на диске и в истории (см. [movie-analysis](../../specs/movie-analysis/requirements.md), [series-analysis](../../specs/series-analysis/requirements.md), [anime-analysis](../../specs/anime-analysis/requirements.md)).
3. **`ProcessingPlan`** фиксирует ровно тот набор операций переименования, смены категории, тегирования, создания `.ignore` или переупаковки, который пользователь проверил и подтвердил.
4. **`Apply`** принимает подтверждённый `ProcessingPlan` ([apply-processing](../../specs/apply-processing/requirements.md)).

До выполнения первого побочного эффекта `Apply` пересчитывает отпечаток текущей загрузки в qBittorrent и сравнивает его с отпечатком в `InputSnapshot`. Несовпадение останавливает применение и требует повторного анализа.

Режим **`DryRun`** строит тот же `ProcessingPlan` и показывает его пользователю без изменения qBittorrent, файловой системы и истории. Дополнительное структурное JSON-логирование плана через `log/slog` рассматривается как вспомогательная диагностика проектирования (см. «Входные данные для design» в [apply-processing/brief.md](../../specs/apply-processing/brief.md)), не заменяющая пользовательский показ плана.

## Текущее расхождение

В существующем пакете `internal/usecase/processor`:

- `ProcessTorrentAnalysis` возвращает `SerialAnalysisResult`, `KinoAnalysisResult` или `AnimeAnalysisResult`;
- `processStandardPipeline` и `processAnimePipeline` повторно запрашивают список файлов у qBittorrent и формируют действия из `ApplyFixesRequest`;
- версионированные `InputSnapshot`/`ProcessingPlan` и проверка отпечатка перед применением отсутствуют.

Таким образом, гарантия неизменяемости входа из [apply-processing](../../specs/apply-processing/requirements.md) текущей реализацией не обеспечивается.

## Открытые проектные решения

Формат и сериализация версионированного плана, алгоритм канонизации и расчёта отпечатка, а также политика отображения и восстановления при частичном выполнении и повторном запуске (`retry`) уточняются в рамках [ADR-001](../decisions/ADR-001-analysis-processing-boundary.md) и `design.md` спецификации [apply-processing](../../specs/apply-processing/brief.md) до изменения кода. Эти вопросы являются проектными решениями, а не открытыми вопросами владельцу продукта.
