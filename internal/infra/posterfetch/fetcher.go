package posterfetch

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"

	"zamazka/internal/domain"
)

const (
	defaultTimeout             = 15 * time.Second
	defaultDialTimeout         = 10 * time.Second
	defaultKeepAlive           = 30 * time.Second
	defaultTLSHandshakeTimeout = 10 * time.Second
	defaultIdleConnTimeout     = 90 * time.Second
	defaultMaxIdleConns        = 10

	maxRedirects   = 5
	maxPosterBytes = 10 << 20 // 10 MiB

	schemeHTTP  = "http"
	schemeHTTPS = "https"

	mimeJPEG = "image/jpeg"
	mimePNG  = "image/png"
	mimeWebP = "image/webp"

	extJPEG = ".jpg"
	extPNG  = ".png"
	extWebP = ".webp"

	webpMinHeaderLen  = 16
	webpSizeOffset    = 4
	webpTypeOffset    = 8
	webpChunkOffset   = 12
	webpChunkEnd      = 16
	webpFileSizeDelta = 8
	webpMinRIFFSize   = 8

	asciiSpace = 0x20
	asciiDel   = 0x7f
)

var (
	cgnatPrefix         = netip.MustParsePrefix("100.64.0.0/10")
	errTooManyRedirects = errors.New("too many redirects")
)

type ipResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Fetcher безопасно валидирует URL и скачивает изображения постеров с защитой от SSRF.
type Fetcher struct {
	client        *http.Client
	allowLoopback bool
}

// New создаёт загрузчик постеров со стандартной проверкой TLS и блокировкой не-глобальных IP.
func New() *Fetcher {
	return newFetcher(false, net.DefaultResolver)
}

// NewForTest создаёт загрузчик постеров для тестов. При allowLoopback == true
// разрешает подключение к loopback-адресам (например, httptest.Server).
func NewForTest(allowLoopback bool) *Fetcher {
	return newFetcher(allowLoopback, net.DefaultResolver)
}

func newFetcher(allowLoopback bool, resolver ipResolver) *Fetcher {
	f := &Fetcher{
		allowLoopback: allowLoopback,
	}
	dialer := &net.Dialer{
		Timeout:   defaultDialTimeout,
		KeepAlive: defaultKeepAlive,
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           f.makeDialContext(dialer, resolver),
		ForceAttemptHTTP2:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   defaultTLSHandshakeTimeout,
		ResponseHeaderTimeout: defaultTimeout,
		IdleConnTimeout:       defaultIdleConnTimeout,
		MaxIdleConns:          defaultMaxIdleConns,
	}
	f.client = &http.Client{
		Transport:     transport,
		Timeout:       defaultTimeout,
		CheckRedirect: checkRedirect,
	}
	return f
}

// FetchPoster валидирует URL, скачивает файл с защитой от SSRF и проверяет реальный формат изображения.
func (f *Fetcher) FetchPoster(ctx context.Context, rawURL string) (*domain.DownloadedPoster, error) {
	if err := validateURL(rawURL); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(rawURL), http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("%w: build request failed", domain.ErrPostActionInvalidPosterURL)
	}
	req.Header.Set("Accept", "image/jpeg,image/png,image/webp,*/*;q=0.1")

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, classifyFetchError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: http status %d", domain.ErrPostActionPosterFetchFailed, resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPosterBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read body failed", domain.ErrPostActionPosterFetchFailed)
	}
	if len(data) > maxPosterBytes {
		return nil, domain.ErrPostActionPosterTooLarge
	}

	ext, contentType, err := detectPosterFormat(data)
	if err != nil {
		return nil, err
	}

	return &domain.DownloadedPoster{
		Content:     data,
		Extension:   ext,
		ContentType: contentType,
	}, nil
}

func classifyFetchError(err error) error {
	if errors.Is(err, domain.ErrPostActionPosterURLBlocked) {
		return domain.ErrPostActionPosterURLBlocked
	}
	if errors.Is(err, domain.ErrPostActionInvalidPosterURL) {
		return domain.ErrPostActionInvalidPosterURL
	}
	if errors.Is(err, errTooManyRedirects) {
		return fmt.Errorf("%w: too many redirects", domain.ErrPostActionPosterFetchFailed)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: request timed out", domain.ErrPostActionPosterFetchFailed)
	}
	return fmt.Errorf("%w: request failed", domain.ErrPostActionPosterFetchFailed)
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return errTooManyRedirects
	}
	return validateURL(req.URL.String())
}

func (f *Fetcher) makeDialContext(dialer *net.Dialer, resolver ipResolver) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil || host == "" || port == "" {
			return nil, domain.ErrPostActionInvalidPosterURL
		}

		ips, err := resolveAddresses(ctx, resolver, host)
		if err != nil {
			return nil, fmt.Errorf("%w: resolve host failed", domain.ErrPostActionPosterFetchFailed)
		}
		if len(ips) == 0 {
			return nil, domain.ErrPostActionPosterURLBlocked
		}

		checked := make([]netip.Addr, 0, len(ips))
		for _, ip := range ips {
			if isBlockedAddr(ip, f.allowLoopback) {
				return nil, domain.ErrPostActionPosterURLBlocked
			}
			checked = append(checked, ip.Unmap())
		}

		var lastErr error
		for _, ip := range checked {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, fmt.Errorf("%w: %w", domain.ErrPostActionPosterFetchFailed, lastErr)
	}
}

func resolveAddresses(ctx context.Context, resolver ipResolver, host string) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr}, nil
	}
	return resolver.LookupNetIP(ctx, "ip", host)
}

func validateURL(rawURL string) error {
	if hasControlChar(rawURL) {
		return domain.ErrPostActionInvalidPosterURL
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return domain.ErrPostActionInvalidPosterURL
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return domain.ErrPostActionInvalidPosterURL
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme != schemeHTTP && scheme != schemeHTTPS {
		return domain.ErrPostActionInvalidPosterURL
	}
	if u.User != nil {
		return domain.ErrPostActionInvalidPosterURL
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return domain.ErrPostActionInvalidPosterURL
	}
	return nil
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < asciiSpace || r == asciiDel || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func isBlockedAddr(raw netip.Addr, allowLoopback bool) bool {
	if !raw.IsValid() {
		return true
	}
	addr := raw.Unmap()
	if addr.IsLoopback() && allowLoopback {
		return false
	}
	return !addr.IsGlobalUnicast() ||
		addr.IsPrivate() ||
		addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		cgnatPrefix.Contains(addr)
}

func detectPosterFormat(data []byte) (ext, contentType string, err error) {
	if cfg, decodeErr := jpeg.DecodeConfig(bytes.NewReader(data)); decodeErr == nil && cfg.Width > 0 && cfg.Height > 0 {
		return extJPEG, mimeJPEG, nil
	}
	if cfg, decodeErr := png.DecodeConfig(bytes.NewReader(data)); decodeErr == nil && cfg.Width > 0 && cfg.Height > 0 {
		return extPNG, mimePNG, nil
	}
	if http.DetectContentType(data) == mimeWebP && isValidWebP(data) {
		return extWebP, mimeWebP, nil
	}
	return "", "", domain.ErrPostActionPosterInvalidImage
}

func isValidWebP(data []byte) bool {
	if len(data) < webpMinHeaderLen {
		return false
	}
	if string(data[:webpSizeOffset]) != "RIFF" {
		return false
	}
	if string(data[webpTypeOffset:webpChunkOffset]) != "WEBP" {
		return false
	}
	chunk := string(data[webpChunkOffset:webpChunkEnd])
	if chunk != "VP8 " && chunk != "VP8L" && chunk != "VP8X" {
		return false
	}
	riffSize := binary.LittleEndian.Uint32(data[webpSizeOffset:webpTypeOffset])
	return riffSize >= webpMinRIFFSize && uint64(riffSize)+webpFileSizeDelta == uint64(len(data))
}
