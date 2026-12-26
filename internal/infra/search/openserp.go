package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"zamazka/internal/domain"
)

const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"

	providerOpenSERP = "openserp"
	engineMega       = "mega"
	searchPathSuffix = "/search"
	healthPathSuffix = "/health"

	searchLimit        = "10"
	maxCandidates      = 8
	maxContextRunes    = 180
	maxRedirects       = 3
	maxSearchBodyBytes = 2 << 20   // 2 MiB
	maxHealthBodyBytes = 256 << 10 // 256 KiB

	asciiSpace = 0x20
	asciiDel   = 0x7f

	engineStatusReady     = "ready"
	healthStatusHealthy   = "healthy"
	healthStatusDegraded  = "degraded"
	healthStatusUnhealthy = "unhealthy"
	healthStatusOK        = "ok"

	featureTypeKnowledgePanel = "knowledge_panel"
	resultTypeAd              = "ad"
	contextSeparator          = " · "
	ellipsis                  = "…"

	errCaptchaDetected = "captcha_detected"
	errBlocked         = "blocked"
	errRateLimited     = "rate_limited"
	errSearchTimeout   = "search_timeout"
	errRequestTimeout  = "request_timeout"
	errParserFailure   = "parser_failure"

	acceptJSON = "application/json"
)

var (
	errTooManyRedirects = errors.New("too many redirects")
	errInvalidRedirect  = errors.New("invalid redirect target")
)

// OpenSERPClient реализует клиент локального/LAN-шлюза OpenSERP (v2/v1).
type OpenSERPClient struct {
	baseURL    *url.URL
	provider   string
	searchPath string
	engine     string
	language   string
	client     *http.Client
	log        *slog.Logger
}

type openSERPErrorResponse struct {
	Error  string          `json:"error"`
	Code   json.RawMessage `json:"code"`
	Reason string          `json:"reason"`
}

type openSERPEnvelope struct {
	Results      json.RawMessage `json:"results"`
	SERPFeatures json.RawMessage `json:"serp_features"`
}

type openSERPResult struct {
	Rank        int    `json:"rank"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Snippet     string `json:"snippet"`
	Domain      string `json:"domain"`
	URL         string `json:"url"`
	Type        string `json:"type"`
	Ad          bool   `json:"ad"`
	IsAd        bool   `json:"is_ad"`
}

type openSERPSERPFeature struct {
	Type        string `json:"type"`
	Title       string `json:"title"`
	Text        string `json:"text"`
	Description string `json:"description"`
	Snippet     string `json:"snippet"`
	Domain      string `json:"domain"`
	Source      string `json:"source"`
	URL         string `json:"url"`
}

type openSERPHealthResponse struct {
	Status  string               `json:"status"`
	Engines []openSERPEngineInfo `json:"engines"`
}

type openSERPEngineInfo struct {
	Name        string `json:"name"`
	Initialized bool   `json:"initialized"`
	Status      string `json:"status"`
}

// ParseProviderSpec разбирает спецификацию провайдера и возвращает путь поискового эндпоинта OpenSERP.
func ParseProviderSpec(raw string) (searchPath string, valid bool, misconfigReason domain.ExternalLookupMisconfigReason) {
	spec := strings.ToLower(strings.TrimSpace(raw))
	if spec == "" {
		return "", false, domain.ExternalLookupMisconfigMissingProvider
	}
	if spec == providerOpenSERP {
		return "/" + engineMega + searchPathSuffix, true, domain.ExternalLookupMisconfigNone
	}
	prefix := providerOpenSERP + ":"
	if !strings.HasPrefix(spec, prefix) {
		return "", false, domain.ExternalLookupMisconfigUnknownProvider
	}
	engine := strings.TrimPrefix(spec, prefix)
	switch engine {
	case engineMega, "google", "yandex", "baidu", "bing", "duck", "ecosia":
		return "/" + engine + searchPathSuffix, true, domain.ExternalLookupMisconfigNone
	default:
		return "", false, domain.ExternalLookupMisconfigUnknownProvider
	}
}

// ValidateEndpointURL проверяет адрес шлюза OpenSERP.
// Разрешены loopback и LAN-адреса; отклоняются управляющие символы, не-HTTP(S) схемы, userinfo, opaque и fragment.
func ValidateEndpointURL(raw string) (*url.URL, domain.ExternalLookupMisconfigReason) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, domain.ExternalLookupMisconfigMissingEndpoint
	}
	if hasControlChar(raw) {
		return nil, domain.ExternalLookupMisconfigInvalidEndpoint
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, domain.ExternalLookupMisconfigInvalidEndpoint
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != schemeHTTP && scheme != schemeHTTPS {
		return nil, domain.ExternalLookupMisconfigInvalidEndpoint
	}
	if u.Opaque != "" || u.User != nil || u.Fragment != "" || u.RawFragment != "" || strings.Contains(trimmed, "#") {
		return nil, domain.ExternalLookupMisconfigInvalidEndpoint
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return nil, domain.ExternalLookupMisconfigInvalidEndpoint
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/")
	}
	return u, domain.ExternalLookupMisconfigNone
}

// NewOpenSERPClient создаёт клиент OpenSERP с собственным HTTP-транспортом и стандартной проверкой TLS.
func NewOpenSERPClient(provider, endpoint, language string, timeout time.Duration, log *slog.Logger) (*OpenSERPClient, error) {
	searchPath, valid, reason := ParseProviderSpec(provider)
	if !valid {
		return nil, fmt.Errorf("%w: %s", domain.ErrExternalLookupMisconfigured, reason)
	}
	baseURL, endpointReason := ValidateEndpointURL(endpoint)
	if endpointReason != domain.ExternalLookupMisconfigNone {
		return nil, fmt.Errorf("%w: %s", domain.ErrExternalLookupMisconfigured, endpointReason)
	}
	if timeout == 0 {
		return nil, fmt.Errorf("%w: %s", domain.ErrExternalLookupMisconfigured, domain.ExternalLookupMisconfigMissingTimeout)
	}
	if timeout < 0 {
		return nil, fmt.Errorf("%w: %s", domain.ErrExternalLookupMisconfigured, domain.ExternalLookupMisconfigInvalidTimeout)
	}

	transport := cloneDefaultTransport()
	httpClient := &http.Client{
		Transport:     transport,
		Timeout:       timeout,
		CheckRedirect: checkRedirect,
	}
	engine := strings.TrimSuffix(strings.TrimPrefix(searchPath, "/"), searchPathSuffix)

	return &OpenSERPClient{
		baseURL:    baseURL,
		provider:   strings.ToLower(strings.TrimSpace(provider)),
		searchPath: searchPath,
		engine:     engine,
		language:   strings.TrimSpace(language),
		client:     httpClient,
		log:        log,
	}, nil
}

// Search выполняет поиск кандидатов названия через OpenSERP (v2 envelope или v1 array).
func (c *OpenSERPClient) Search(ctx context.Context, req *domain.ExternalLookupProviderRequest) (*domain.ExternalLookupProviderResult, error) {
	if req == nil || strings.TrimSpace(req.Query) == "" {
		return nil, domain.ErrExternalLookupEmptyQuery
	}

	lang := strings.TrimSpace(req.Language)
	if lang == "" {
		lang = c.language
	}
	appliedQuery := applyContentTypeHint(strings.TrimSpace(req.Query), req.ContentType, lang)

	params := url.Values{}
	params.Set("text", appliedQuery)
	params.Set("limit", searchLimit)
	if lang != "" {
		params.Set("lang", lang)
	}

	targetURL := c.buildURL(c.searchPath, params)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("%w: build request failed", domain.ErrExternalLookupUnavailable)
	}
	httpReq.Header.Set("Accept", acceptJSON)

	resp, err := c.client.Do(httpReq)
	if err != nil {
		c.logDebug("external lookup search transport failure", slog.String("engine", c.engine))
		return nil, classifyTransportError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := readLimitedBody(resp.Body, maxSearchBodyBytes)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		classified := classifyOpenSERPError(resp.StatusCode, body)
		c.logDebug("external lookup search non-200", slog.String("engine", c.engine), slog.Int("status", resp.StatusCode))
		return nil, classified
	}

	candidates, err := decodeSearchResponse(body)
	if err != nil {
		c.logDebug("external lookup search invalid payload", slog.String("engine", c.engine))
		return nil, err
	}

	return &domain.ExternalLookupProviderResult{
		AppliedQuery: appliedQuery,
		Candidates:   candidates,
	}, nil
}

// CheckHealth выполняет разовую безопасную проверку GET /health без отправки поисковых запросов.
func (c *OpenSERPClient) CheckHealth(ctx context.Context) domain.ExternalLookupHealthResult {
	result := domain.ExternalLookupHealthResult{
		ConfigState: domain.ExternalLookupConfigState{
			Status:          domain.ExternalLookupReady,
			Provider:        c.provider,
			DisplayEndpoint: c.baseURL.String(),
			Language:        c.language,
		},
	}

	targetURL := c.buildURL(healthPathSuffix, nil)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, http.NoBody)
	if err != nil {
		result.Err = fmt.Errorf("%w: build health request failed", domain.ErrExternalLookupUnavailable)
		return result
	}
	httpReq.Header.Set("Accept", acceptJSON)

	resp, err := c.client.Do(httpReq)
	if err != nil {
		c.logDebug("external lookup health transport failure", slog.String("engine", c.engine))
		result.Err = classifyTransportError(err)
		return result
	}
	defer func() { _ = resp.Body.Close() }()

	result.StatusCode = strconv.Itoa(resp.StatusCode)
	body, err := readLimitedBody(resp.Body, maxHealthBodyBytes)
	if err != nil {
		result.Err = err
		return result
	}

	if resp.StatusCode != http.StatusOK {
		var health openSERPHealthResponse
		if json.Unmarshal(body, &health) == nil && len(health.Engines) > 0 {
			populateHealthEngines(&result, health.Engines)
		}
		result.Err = classifyOpenSERPError(resp.StatusCode, body)
		return result
	}

	applyHealthResponse(&result, body, c.engine)
	return result
}

func (c *OpenSERPClient) buildURL(pathSuffix string, extraQuery url.Values) string {
	u := *c.baseURL
	u.Path = strings.TrimRight(u.Path, "/") + pathSuffix
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/") + pathSuffix
	}
	if len(extraQuery) > 0 {
		q := u.Query()
		for k, vals := range extraQuery {
			q.Del(k)
			for _, v := range vals {
				q.Add(k, v)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func (c *OpenSERPClient) logDebug(msg string, attrs ...any) {
	if c.log != nil {
		c.log.Debug(msg, attrs...)
	}
}

func cloneDefaultTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		return dt.Clone()
	}
	return &http.Transport{}
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return errTooManyRedirects
	}
	if _, reason := ValidateEndpointURL(req.URL.String()); reason != domain.ExternalLookupMisconfigNone {
		return errInvalidRedirect
	}
	return nil
}

func readLimitedBody(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read body failed", domain.ErrExternalLookupUnavailable)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: response body exceeds limit", domain.ErrExternalLookupBadResponse)
	}
	return data, nil
}

func applyContentTypeHint(query string, contentType domain.DownloadCategory, lang string) string {
	hint := contentTypeHint(contentType, lang)
	if hint == "" || containsWord(query, hint) {
		return query
	}
	return query + " " + hint
}

func contentTypeHint(contentType domain.DownloadCategory, lang string) string {
	base := strings.ToLower(strings.TrimSpace(lang))
	switch {
	case base == "" || base == "ru" || strings.HasPrefix(base, "ru-"):
		switch contentType {
		case domain.CategoryKino:
			return "фильм"
		case domain.CategorySerial:
			return "сериал"
		case domain.CategoryAnime:
			return "аниме"
		}
	case base == "en" || strings.HasPrefix(base, "en-"):
		switch contentType {
		case domain.CategoryKino:
			return "movie"
		case domain.CategorySerial:
			return "series"
		case domain.CategoryAnime:
			return "anime"
		}
	}
	return ""
}

func containsWord(text, word string) bool {
	tokens := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, tok := range tokens {
		if strings.EqualFold(tok, word) {
			return true
		}
	}
	return false
}

func decodeSearchResponse(body []byte) ([]domain.ExternalLookupCandidate, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: empty body", domain.ErrExternalLookupBadResponse)
	}

	switch trimmed[0] {
	case '[':
		var items []openSERPResult
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, fmt.Errorf("%w: invalid array json", domain.ErrExternalLookupBadResponse)
		}
		return extractCandidates(nil, items), nil
	case '{':
		var env openSERPEnvelope
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return nil, fmt.Errorf("%w: invalid envelope json", domain.ErrExternalLookupBadResponse)
		}
		if len(env.Results) == 0 && len(env.SERPFeatures) == 0 {
			return nil, fmt.Errorf("%w: missing results envelope", domain.ErrExternalLookupBadResponse)
		}
		features, results, err := unmarshalEnvelopeParts(env)
		if err != nil {
			return nil, err
		}
		return extractCandidates(features, results), nil
	default:
		return nil, fmt.Errorf("%w: unexpected json root", domain.ErrExternalLookupBadResponse)
	}
}

func unmarshalEnvelopeParts(env openSERPEnvelope) ([]openSERPSERPFeature, []openSERPResult, error) {
	var features []openSERPSERPFeature
	if len(env.SERPFeatures) > 0 && !bytes.Equal(bytes.TrimSpace(env.SERPFeatures), []byte("null")) {
		if err := json.Unmarshal(env.SERPFeatures, &features); err != nil {
			return nil, nil, fmt.Errorf("%w: invalid serp_features", domain.ErrExternalLookupBadResponse)
		}
	}
	var results []openSERPResult
	if len(env.Results) > 0 && !bytes.Equal(bytes.TrimSpace(env.Results), []byte("null")) {
		if err := json.Unmarshal(env.Results, &results); err != nil {
			return nil, nil, fmt.Errorf("%w: invalid results", domain.ErrExternalLookupBadResponse)
		}
	}
	return features, results, nil
}

func extractCandidates(features []openSERPSERPFeature, results []openSERPResult) []domain.ExternalLookupCandidate {
	candidates := make([]domain.ExternalLookupCandidate, 0, maxCandidates)
	seen := make(map[string]struct{}, maxCandidates)

	for i := range features {
		f := &features[i]
		if !strings.EqualFold(strings.TrimSpace(f.Type), featureTypeKnowledgePanel) {
			continue
		}
		src := strings.TrimSpace(f.Domain)
		if src == "" {
			src = hostnameFromURL(f.URL)
		}
		if src == "" {
			src = strings.TrimSpace(f.Source)
		}
		ctxText := f.Text
		if strings.TrimSpace(ctxText) == "" {
			ctxText = f.Snippet
		}
		ctxStr := buildContext(src, ctxText, f.Description)
		if appendCandidate(&candidates, seen, f.Title, ctxStr) {
			return candidates
		}
	}

	for i := range results {
		r := &results[i]
		if strings.EqualFold(strings.TrimSpace(r.Type), resultTypeAd) || r.Ad || r.IsAd {
			continue
		}
		src := strings.TrimSpace(r.Domain)
		if src == "" {
			src = hostnameFromURL(r.URL)
		}
		ctxStr := buildContext(src, r.Snippet, r.Description)
		if appendCandidate(&candidates, seen, r.Title, ctxStr) {
			return candidates
		}
	}

	return candidates
}

// appendCandidate добавляет уникальный вариант и возвращает true при достижении лимита maxCandidates.
func appendCandidate(dst *[]domain.ExternalLookupCandidate, seen map[string]struct{}, rawTitle, ctxStr string) bool {
	title := strings.TrimSpace(rawTitle)
	if title == "" {
		return false
	}
	key := strings.ToLower(title)
	if _, exists := seen[key]; exists {
		return false
	}
	seen[key] = struct{}{}
	*dst = append(*dst, domain.ExternalLookupCandidate{
		Title:   title,
		Context: ctxStr,
	})
	return len(*dst) >= maxCandidates
}

func buildContext(source, snippet, description string) string {
	text := normalizeWhitespace(snippet)
	if text == "" {
		text = normalizeWhitespace(description)
	}
	src := normalizeWhitespace(source)

	var combined string
	switch {
	case src != "" && text != "":
		combined = src + contextSeparator + text
	case src != "":
		combined = src
	default:
		combined = text
	}
	return truncateRunes(combined, maxContextRunes)
}

func hostnameFromURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u.Hostname())
}

func normalizeWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, maxLen int) string {
	if utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	runes := []rune(s)
	head := strings.TrimRightFunc(string(runes[:maxLen-1]), unicode.IsSpace)
	return head + ellipsis
}

func classifyTransportError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: request timed out", domain.ErrExternalLookupTimeout)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("%w: request timed out", domain.ErrExternalLookupTimeout)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", domain.ErrExternalLookupUnavailable, err)
	}
	return fmt.Errorf("%w: transport error", domain.ErrExternalLookupUnavailable)
}

func classifyOpenSERPError(statusCode int, body []byte) error {
	var errResp openSERPErrorResponse
	_ = json.Unmarshal(body, &errResp)
	errKind := strings.ToLower(strings.TrimSpace(errResp.Error))

	switch {
	case statusCode == http.StatusForbidden || statusCode == http.StatusTooManyRequests:
		return fmt.Errorf("%w: status %d", domain.ErrExternalLookupBotChallenge, statusCode)
	case errKind == errCaptchaDetected || errKind == errBlocked || errKind == errRateLimited:
		return fmt.Errorf("%w: %s", domain.ErrExternalLookupBotChallenge, errKind)
	case statusCode == http.StatusGatewayTimeout:
		return fmt.Errorf("%w: status %d", domain.ErrExternalLookupTimeout, statusCode)
	case errKind == errSearchTimeout || errKind == errRequestTimeout:
		return fmt.Errorf("%w: %s", domain.ErrExternalLookupTimeout, errKind)
	case errKind == errParserFailure:
		return fmt.Errorf("%w: %s", domain.ErrExternalLookupBadResponse, errKind)
	default:
		return fmt.Errorf("%w: status %d", domain.ErrExternalLookupUnavailable, statusCode)
	}
}

func applyHealthResponse(result *domain.ExternalLookupHealthResult, body []byte, targetEngine string) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		result.Err = fmt.Errorf("%w: invalid health json", domain.ErrExternalLookupBadResponse)
		return
	}
	var health openSERPHealthResponse
	if err := json.Unmarshal(trimmed, &health); err != nil {
		result.Err = fmt.Errorf("%w: invalid health json", domain.ErrExternalLookupBadResponse)
		return
	}

	populateHealthEngines(result, health.Engines)
	status := strings.ToLower(strings.TrimSpace(health.Status))

	switch status {
	case healthStatusHealthy:
		result.Available = true
		result.StatusCode = healthStatusHealthy
	case healthStatusDegraded:
		result.Available = true
		result.Degraded = true
		result.StatusCode = healthStatusDegraded
	case healthStatusUnhealthy:
		result.Available = false
		result.StatusCode = healthStatusUnhealthy
		result.Err = fmt.Errorf("%w: unhealthy", domain.ErrExternalLookupUnavailable)
		return
	case "":
		result.Available = true
		if len(result.UnavailableEngines) > 0 {
			result.Degraded = true
		}
	case healthStatusOK:
		if len(health.Engines) > 0 {
			result.Err = fmt.Errorf("%w: unexpected health status", domain.ErrExternalLookupBadResponse)
			return
		}
		result.Available = true
		result.StatusCode = healthStatusOK
	default:
		result.Err = fmt.Errorf("%w: unexpected health status", domain.ErrExternalLookupBadResponse)
		return
	}

	if targetEngine != engineMega && containsFold(result.UnavailableEngines, targetEngine) {
		result.Degraded = true
	}
}

func populateHealthEngines(result *domain.ExternalLookupHealthResult, engines []openSERPEngineInfo) {
	for _, eng := range engines {
		name := strings.TrimSpace(eng.Name)
		if name == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(eng.Status), engineStatusReady) {
			result.ReadyEngines = append(result.ReadyEngines, name)
		} else {
			result.UnavailableEngines = append(result.UnavailableEngines, name)
		}
	}
}

func containsFold(items []string, target string) bool {
	for _, item := range items {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < asciiSpace || r == asciiDel || unicode.IsControl(r) {
			return true
		}
	}
	return false
}
