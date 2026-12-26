# Контракт qBittorrent

## Назначение

Пакет `internal/infra/qbittorrent` изолирует взаимодействие с HTTP WebUI API qBittorrent от прикладного и доменного слоёв.

## Источник параметров и TLS

- Адрес сервера, учётные данные (`username`, `password`), таймаут, вариант адаптера (`api_version`) и флаг `ssl_ignore` поступают из конфигурации `internal/infra/config` (секция `[qbittorrent]` выбранного TOML с поддержкой переопределений окружения `QBIT_ADDRESS`, `QBIT_USERNAME`, `QBIT_PASSWORD`; см. [configuration](../../specs/configuration/requirements.md) и эксплуатационное описание конфигурации в `docs/operations/configuration.md`).
- Флаг **`qbittorrent.ssl_ignore`** управляет проверкой TLS-сертификата (`InsecureSkipVerify`) **исключительно** в HTTP-транспорте клиента qBittorrent. Он не распространяется на иные внешние HTTP-запросы приложения (например, скачивание постера или внешний поиск).
- Успешная загрузка и валидация настроек в `internal/infra/config` **не подтверждают** доступность qBittorrent, валидность учётных данных или корректность TLS-соединения. Реальное подключение проверяется только при выполнении сетевых запросов адаптера (в частности, на старте приложения в [first-run](../../specs/first-run/requirements.md) при единственной нефатальной попытке `Login`).

## Выбор адаптера и версионирование

Адаптер поддерживает версионирование через фабрику и автономные подпакеты:

- общие типы данных (`Download`, `File`, `Properties`, `Category`), ошибки и базовый интерфейс `Client` вынесены в `internal/infra/qbittorrent/types`, что исключает циклические зависимости между версиями;
- фабрика `qbittorrent.New` в `internal/infra/qbittorrent` выбирает реализацию по `qbittorrent.api_version`; для неподдерживаемых значений возвращается `types.AdapterError`;
- текущая реализация располагается в `internal/infra/qbittorrent/v3` и используется для `api_version = "v3"` (а также `"v2"` для обратной совместимости).

Важно различать три понятия:

- **`v3`** — внутреннее имя варианта адаптера в `zamazka`, а не номер версии HTTP-эндпоинта;
- **qBittorrent 5** — целевая версия сервера, для которой адаптер `v3` передаёт обязательные заголовки `Origin` (для всех запросов) и `Referer` (для всех запросов, кроме входа), принимает ответы `200 OK` и `204 No Content` для входа и мутирующих POST-команд без тела (совместимость с qBittorrent 5.2+) и не привязывается к фиксированному имени сессионной cookie (`SID` / `QBT_SID_<port>`);
- **`/api/v2/...`** — фактические HTTP-пути WebUI API qBittorrent, к которым обращается адаптер `v3`.

## Операции и ошибки

Базовый интерфейс `types.Client` определяет 11 операций:

- `Login(ctx)` — аутентификация (без автоматического повтора редиректа, чтобы не пересылать учётные данные повторно; на уровне `DEBUG` логирует только безопасные метаданные — `status_code` и счётчики cookie — без URL, учётных данных, значений cookie и тела ответа);
- `GetDownloads(ctx, category)` — получение списка загрузок (по категории или всех при пустой категории), включая признак автоматического управления путями (`AutoTMM`) и путь к содержимому загрузки (`content_path` → `Download.ContentPath`);
- `GetFiles(ctx, hash)` — получение списка файлов загрузки;
- `GetProperties(ctx, hash)` — получение свойств загрузки;
- `GetCategories(ctx)` — получение словаря настроенных категорий qBittorrent (`Category.Name`, `Category.SavePath`) через `GET /api/v2/torrents/categories`;
- `Delete(ctx, hash, deleteFiles)` — удаление торрента (с файлами или без);
- `RenameFile(ctx, hash, oldPath, newPath)` — переименование файла внутри загрузки (POST form body `/api/v2/torrents/renameFile`, с маппингом `403` в `AuthError`);
- `SetCategory(ctx, hash, category)` — смена категории загрузки (POST form body `/api/v2/torrents/setCategory`, с маппингом `403` в `AuthError`);
- `CreateTags(ctx, tags)` — создание тегов в qBittorrent (`POST /api/v2/torrents/createTags`, form body `tags=a,b`);
- `AddTags(ctx, hash, tags)` — присвоение тегов загрузке (`POST /api/v2/torrents/addTags`, form body `hashes=H&tags=a,b`);
- `RemoveTags(ctx, hash, tags)` — снятие тегов с загрузки (`POST /api/v2/torrents/removeTags`, form body `hashes=H&tags=a,b`).

### Потребительские контракты и обработка ошибок

- Прикладные пакеты (`internal/usecase`) должны объявлять минимальные локальные интерфейсы (микроконтракты) только с нужными им методами, а не встраивать общий `types.Client` напрямую (см. [structure.md](../../steering/structure.md)).
- Адаптер возвращает типизированные ошибки из `internal/infra/qbittorrent/types`:
  - `AdapterError` — неподдерживаемая версия адаптера или некорректные базовые параметры создания клиента;
  - `AuthError` — отказ сервера в аутентификации или отсутствие валидной сессионной cookie;
  - `ConnectionError` с категорией `network`, `tls` или `timeout` — безопасное текстовое описание без раскрытия учётных данных и URL, с сохранением первопричины через `Unwrap`.
- Каждый адаптер сборки в `cmd/zamazka` обязан пропускать ошибки всех вызовов `types.Client` (включая чтение, `Delete`, `CreateTags`, `AddTags` и `RemoveTags`) через единый классификатор ошибок адаптера, различающий недоступность (`AuthError`, `ConnectionError` с `network`/`tls`, `context.Canceled`), таймаут с неизвестным исходом (`ConnectionError` с `timeout`, `context.DeadlineExceeded`) и отказ сервера (HTTP 4xx/5xx без раскрытия сырого тела ответа), сохраняя оба уровня в цепочке через `%w` (сначала доменная причина, затем контекст шага вроде `ErrHistoryTagRemoveFailed`). Табличные тесты адаптера должны покрывать все ветки классификации для каждого мутирующего метода.

### Направления расширения контракта

В соответствии с утверждёнными требованиями следующих спецификаций контракт адаптера расширяется на этапе их проектирования:

- переименование корневого каталога (`renameFolder`) при необходимости — для [post-actions](../../specs/post-actions/requirements.md).

## Границы ответственности

- Адаптер не строит план обогащения, не хранит снимок анализа и не принимает решений о судьбе записей истории.
- Политика повторных попыток (`max_retries`, `retry_delay`) не закреплена как обязательное поведение текущего адаптера и подлежит отдельному определению при проектировании.
- Безопасная передача результата анализа в применение без повторного толкования списка файлов относится к [contracts/analysis-and-plan.md](analysis-and-plan.md) и [ADR-001](../decisions/ADR-001-analysis-processing-boundary.md).
