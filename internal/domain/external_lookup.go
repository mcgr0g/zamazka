package domain

import "errors"

// ExternalLookupSource задаёт источник формирования поискового запроса для внешнего поиска названия.
type ExternalLookupSource string

const (
	ExternalLookupSourceTitleField ExternalLookupSource = "title"
	ExternalLookupSourceFiles      ExternalLookupSource = "files"
	ExternalLookupSourceFolder     ExternalLookupSource = "folder"
)

// Valid проверяет, что источник запроса входит в поддерживаемый набор.
func (s ExternalLookupSource) Valid() bool {
	switch s {
	case ExternalLookupSourceTitleField, ExternalLookupSourceFiles, ExternalLookupSourceFolder:
		return true
	default:
		return false
	}
}

// ExternalLookupStatusKind отражает состояние настройки необязательного внешнего поиска.
type ExternalLookupStatusKind string

const (
	ExternalLookupDisabled      ExternalLookupStatusKind = "disabled"
	ExternalLookupMisconfigured ExternalLookupStatusKind = "misconfigured"
	ExternalLookupReady         ExternalLookupStatusKind = "ready"
)

// ExternalLookupMisconfigReason классифицирует безопасную причину недонастроенности внешнего поиска.
type ExternalLookupMisconfigReason string

const (
	ExternalLookupMisconfigNone            ExternalLookupMisconfigReason = ""
	ExternalLookupMisconfigMissingProvider ExternalLookupMisconfigReason = "missing_provider"
	ExternalLookupMisconfigUnknownProvider ExternalLookupMisconfigReason = "unknown_provider"
	ExternalLookupMisconfigMissingEndpoint ExternalLookupMisconfigReason = "missing_endpoint"
	ExternalLookupMisconfigInvalidEndpoint ExternalLookupMisconfigReason = "invalid_endpoint"
	ExternalLookupMisconfigMissingTimeout  ExternalLookupMisconfigReason = "missing_timeout"
	ExternalLookupMisconfigInvalidTimeout  ExternalLookupMisconfigReason = "invalid_timeout"
)

// ExternalLookupConfigState описывает безопасное представление состояния настройки внешнего поиска без секретов.
type ExternalLookupConfigState struct {
	Status          ExternalLookupStatusKind
	MisconfigReason ExternalLookupMisconfigReason
	Provider        string
	DisplayEndpoint string
	Language        string
}

// ExternalLookupCandidate описывает один вариант названия из внешнего источника.
type ExternalLookupCandidate struct {
	Title   string
	Context string
}

// ExternalLookupProviderRequest задаёт входные параметры запроса к адаптеру внешнего поиска.
type ExternalLookupProviderRequest struct {
	Query       string
	ContentType DownloadCategory
	Language    string
}

// ExternalLookupProviderResult возвращает фактически использованный запрос и найденные варианты.
type ExternalLookupProviderResult struct {
	AppliedQuery string
	Candidates   []ExternalLookupCandidate
}

// ExternalLookupHealthResult содержит результат разовой безопасной проверки доступности сервиса.
type ExternalLookupHealthResult struct {
	ConfigState        ExternalLookupConfigState
	Available          bool
	Degraded           bool
	ReadyEngines       []string
	UnavailableEngines []string
	StatusCode         string
	Err                error
}

// ExternalLookupTorrentInput содержит read-only сведения о загрузке из qBittorrent для построения запроса.
type ExternalLookupTorrentInput struct {
	Name      string
	FilePaths []string
}

// ExternalLookupPostActionInput содержит сведения о доступности записи истории и неизменных исходных путях файлов.
type ExternalLookupPostActionInput struct {
	ContentType   DownloadCategory
	Available     bool
	BlockedReason string
	RootFolder    string
	OriginalPaths []string
}

// ExternalLookupAnalysisRequest задаёт параметры поиска названия с экрана анализа.
type ExternalLookupAnalysisRequest struct {
	TorrentHash string
	ContentType DownloadCategory
	Source      ExternalLookupSource
	TitleField  string
}

// ExternalLookupPostActionRequest задаёт параметры поиска названия с экрана правки названия в истории.
type ExternalLookupPostActionRequest struct {
	Key        HistoryKey
	Source     ExternalLookupSource
	TitleField string
}

// ExternalLookupResult возвращает итог подбора названия для отображения на экране выбора.
type ExternalLookupResult struct {
	Source      ExternalLookupSource
	Query       string
	Candidates  []ExternalLookupCandidate
	ConfigState ExternalLookupConfigState
	Err         error
}

// Sentinel-ошибки внешнего поиска. Объявлены в домене, чтобы Web UI различал их
// через errors.Is без импорта прикладного или инфраструктурного пакета.
var (
	ErrExternalLookupDisabled      = errors.New("external lookup disabled")
	ErrExternalLookupMisconfigured = errors.New("external lookup misconfigured")
	ErrExternalLookupUnavailable   = errors.New("external lookup unavailable")
	ErrExternalLookupTimeout       = errors.New("external lookup timed out")
	ErrExternalLookupBotChallenge  = errors.New("external lookup bot challenge detected")
	ErrExternalLookupBadResponse   = errors.New("external lookup returned invalid response")
	ErrExternalLookupEmptyQuery    = errors.New("external lookup query is empty")
)
