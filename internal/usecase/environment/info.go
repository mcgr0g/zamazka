package environment

import (
	"net/url"
	"strings"

	"zamazka/internal/domain"
)

// UnavailableAddressText is displayed when a configured service address
// cannot be safely normalized for read-only overview output.
const UnavailableAddressText = "Адрес недоступен для отображения"

// ConnectionStatus represents the outcome of the single startup qBittorrent login attempt.
type ConnectionStatus uint8

const (
	// ConnectionUnknown indicates that startup connection status is unknown or was canceled before completion.
	ConnectionUnknown ConnectionStatus = iota
	// ConnectionConnected indicates a confirmed initial login with an initialized client.
	ConnectionConnected
	// ConnectionFailed indicates that the initial login attempt failed with a safe reason.
	ConnectionFailed
)

// CategoryPair holds qBittorrent category names for pending analysis and enriched content.
type CategoryPair struct {
	ForAnalysis     string
	AfterEnrichment string
}

// Info is an immutable value snapshot of active configuration and startup diagnostics for the welcome overview.
type Info struct {
	Version                       string
	QBittorrentAddress            string
	QBittorrentTLSIgnore          bool
	SeriesCategories              CategoryPair
	MovieCategories               CategoryPair
	AnimeCategories               CategoryPair
	AnimeStrategy                 domain.AnimeStrategy
	AnimeRemuxTag                 string
	RedownloadStrategy            domain.RedownloadStrategy
	RedownloadScanMin             int
	ExternalLookupEnabled         bool
	ExternalLookupStatus          domain.ExternalLookupStatusKind
	ExternalLookupMisconfigReason domain.ExternalLookupMisconfigReason
	ExternalLookupProvider        string
	ExternalLookupEndpoint        string
	ExternalLookupLanguage        string
	ConnectionStatus              ConnectionStatus
	ConnectionFailure             string
	ConfigWriteFailure            string
}

// FormatDisplayAddress returns the scheme, host, port, and path of an HTTP(S) URL
// without userinfo, query parameters, or fragments. Invalid or unsafe inputs yield UnavailableAddressText.
func FormatDisplayAddress(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return UnavailableAddressText
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return UnavailableAddressText
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return UnavailableAddressText
	}
	if parsed.Host == "" || parsed.Hostname() == "" || parsed.Opaque != "" {
		return UnavailableAddressText
	}
	clean := url.URL{
		Scheme: scheme,
		Host:   parsed.Host,
		Path:   parsed.Path,
	}
	return clean.String()
}
