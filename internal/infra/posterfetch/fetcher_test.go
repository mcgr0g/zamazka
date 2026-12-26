package posterfetch

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"zamazka/internal/domain"
)

type stubResolver struct {
	addrs map[string][]netip.Addr
	err   error
}

func (r stubResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.addrs[host], nil
}

func makeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{G: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeTestWebP(chunk string) []byte {
	const (
		extraPayloadLen = 12
		totalLen        = webpMinHeaderLen + extraPayloadLen
		riffSize        = uint32(totalLen - webpFileSizeDelta)
	)
	buf := make([]byte, totalLen)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], riffSize)
	copy(buf[8:12], "WEBP")
	copy(buf[12:16], chunk)
	return buf
}

func TestNewDisablesInsecureSkipVerifyAndProxy(t *testing.T) {
	f := New()
	if f.allowLoopback {
		t.Fatal("production Fetcher must not allow loopback")
	}
	tr, ok := f.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", f.client.Transport)
	}
	if tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("TLS InsecureSkipVerify must be false")
	}
	if tr.Proxy != nil {
		t.Fatal("Proxy must be nil to prevent SSRF bypass via environment proxy")
	}
	if f.client.Timeout != defaultTimeout {
		t.Fatalf("expected timeout %v, got %v", defaultTimeout, f.client.Timeout)
	}
}

func TestFetchPosterInvalidURLs(t *testing.T) {
	f := New()
	cases := []struct {
		name string
		url  string
	}{
		{name: "empty", url: ""},
		{name: "whitespace", url: "   "},
		{name: "ftp scheme", url: "ftp://example.com/poster.jpg"},
		{name: "file scheme", url: "file:///etc/passwd"},
		{name: "javascript scheme", url: "javascript:alert(1)"},
		{name: "missing host", url: "https:///poster.jpg"},
		{name: "userinfo", url: "https://user:pass@example.com/poster.jpg"}, //nolint:gosec // test fixture validates UserInfo rejection
		{name: "userinfo username only", url: "http://user@example.com/poster.jpg"},
		{name: "newline control char", url: "https://example.com/poster.jpg\n"},
		{name: "tab control char", url: "https://example.com/po\tster.jpg"},
		{name: "nul control char", url: "https://example.com/poster.jpg\x00"},
		{name: "del control char", url: "https://example.com/poster.jpg\x7f"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.FetchPoster(context.Background(), tc.url)
			if !errors.Is(err, domain.ErrPostActionInvalidPosterURL) {
				t.Fatalf("url %q: expected ErrPostActionInvalidPosterURL, got %v", tc.url, err)
			}
		})
	}
}

func TestIsBlockedAddr(t *testing.T) {
	cases := []struct {
		name          string
		addr          string
		allowLoopback bool
		wantBlocked   bool
	}{
		{name: "ipv4 loopback prod", addr: "127.0.0.1", wantBlocked: true},
		{name: "ipv4 loopback test", addr: "127.0.0.1", allowLoopback: true, wantBlocked: false},
		{name: "ipv6 loopback prod", addr: "::1", wantBlocked: true},
		{name: "ipv6 loopback test", addr: "::1", allowLoopback: true, wantBlocked: false},
		{name: "mapped ipv4 loopback prod", addr: "::ffff:127.0.0.1", wantBlocked: true},
		{name: "mapped ipv4 loopback test", addr: "::ffff:127.0.0.1", allowLoopback: true, wantBlocked: false},
		{name: "private 10", addr: "10.0.0.1", wantBlocked: true},
		{name: "private 10 test mode", addr: "10.0.0.1", allowLoopback: true, wantBlocked: true},
		{name: "private 172.16", addr: "172.16.5.4", wantBlocked: true},
		{name: "private 192.168", addr: "192.168.1.10", wantBlocked: true},
		{name: "mapped private", addr: "::ffff:192.168.1.1", wantBlocked: true},
		{name: "cgnat start", addr: "100.64.0.0", wantBlocked: true},
		{name: "cgnat mid", addr: "100.100.100.100", wantBlocked: true},
		{name: "cgnat end", addr: "100.127.255.255", wantBlocked: true},
		{name: "mapped cgnat", addr: "::ffff:100.64.0.1", wantBlocked: true},
		{name: "cgnat outside low", addr: "100.63.255.255", wantBlocked: false},
		{name: "cgnat outside high", addr: "100.128.0.0", wantBlocked: false},
		{name: "link local metadata", addr: "169.254.169.254", wantBlocked: true},
		{name: "ipv6 link local", addr: "fe80::1", wantBlocked: true},
		{name: "ipv6 unique local", addr: "fc00::1", wantBlocked: true},
		{name: "multicast ipv4", addr: "224.0.0.1", wantBlocked: true},
		{name: "multicast ipv6", addr: "ff02::1", wantBlocked: true},
		{name: "unspecified ipv4", addr: "0.0.0.0", wantBlocked: true},
		{name: "unspecified ipv6", addr: "::", wantBlocked: true},
		{name: "public ipv4", addr: "93.184.216.34", wantBlocked: false},
		{name: "public ipv6", addr: "2606:2800:220:1:248:1893:25c8:1946", wantBlocked: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isBlockedAddr(netip.MustParseAddr(tc.addr), tc.allowLoopback)
			if got != tc.wantBlocked {
				t.Fatalf("addr %s (allowLoopback=%v): got blocked=%v, want %v", tc.addr, tc.allowLoopback, got, tc.wantBlocked)
			}
		})
	}
}

func TestDialContextBlocksNonGlobalDNS(t *testing.T) {
	dialer := &net.Dialer{}
	cases := []struct {
		name  string
		host  string
		addrs []netip.Addr
	}{
		{name: "empty result", host: "empty.example", addrs: nil},
		{name: "loopback", host: "loop.example", addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}},
		{name: "private", host: "priv.example", addrs: []netip.Addr{netip.MustParseAddr("10.1.2.3")}},
		{name: "cgnat", host: "cgnat.example", addrs: []netip.Addr{netip.MustParseAddr("100.64.10.2")}},
		{
			name:  "mixed public and private",
			host:  "mixed.example",
			addrs: []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("192.168.0.1")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFetcher(false, stubResolver{addrs: map[string][]netip.Addr{tc.host: tc.addrs}})
			dialFn := f.makeDialContext(dialer, stubResolver{addrs: map[string][]netip.Addr{tc.host: tc.addrs}})
			conn, err := dialFn(context.Background(), "tcp", net.JoinHostPort(tc.host, "80"))
			if conn != nil {
				_ = conn.Close()
			}
			if !errors.Is(err, domain.ErrPostActionPosterURLBlocked) {
				t.Fatalf("expected ErrPostActionPosterURLBlocked, got %v", err)
			}
		})
	}
}

func TestFetchPosterBlocksLoopbackAndPrivateIPsInProd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(makeTestPNG(t))
	}))
	defer srv.Close()

	f := New()
	_, err := f.FetchPoster(context.Background(), srv.URL+"/poster.png")
	if !errors.Is(err, domain.ErrPostActionPosterURLBlocked) {
		t.Fatalf("expected loopback blocked in production fetcher, got %v", err)
	}

	for _, target := range []string{"http://10.0.0.1/p.jpg", "http://100.64.0.1/p.jpg", "http://169.254.169.254/latest/meta-data"} {
		_, err = f.FetchPoster(context.Background(), target)
		if !errors.Is(err, domain.ErrPostActionPosterURLBlocked) {
			t.Fatalf("target %s: expected ErrPostActionPosterURLBlocked, got %v", target, err)
		}
	}
}

func TestFetchPosterBlocksRedirectToLoopback(t *testing.T) {
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(makeTestPNG(t))
	}))
	defer targetSrv.Close()

	f := newFetcher(false, stubResolver{
		addrs: map[string][]netip.Addr{
			"public.example": {netip.MustParseAddr("127.0.0.1")},
		},
	})
	tr := f.client.Transport.(*http.Transport)
	// Симулируем публичный внешний ответ, отдающий редирект на loopback.
	f.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "public.example" {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{targetSrv.URL + "/secret.png"}},
				Body:       http.NoBody,
				Request:    req,
			}, nil
		}
		return tr.RoundTrip(req)
	})

	_, err := f.FetchPoster(context.Background(), "http://public.example/start.png")
	if !errors.Is(err, domain.ErrPostActionPosterURLBlocked) {
		t.Fatalf("expected redirect to loopback blocked, got %v", err)
	}
}

func TestFetchPosterBlocksInvalidRedirectTarget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://user:pass@example.com/p.jpg", http.StatusFound)
	}))
	defer srv.Close()

	f := NewForTest(true)
	_, err := f.FetchPoster(context.Background(), srv.URL+"/start")
	if !errors.Is(err, domain.ErrPostActionInvalidPosterURL) {
		t.Fatalf("expected ErrPostActionInvalidPosterURL on redirect with UserInfo, got %v", err)
	}
}

func TestFetchPosterRedirectLimit(t *testing.T) {
	pngData := makeTestPNG(t)

	mux := http.NewServeMux()
	for i := range 7 {
		idx := i
		mux.HandleFunc(fmt.Sprintf("/hop/%d", idx), func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, fmt.Sprintf("/hop/%d", idx+1), http.StatusFound)
		})
	}
	mux.HandleFunc("/hop/7", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(pngData)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	f := NewForTest(true)

	// 5 редиректов (hop/2 -> hop/7) должны пройти.
	poster, err := f.FetchPoster(context.Background(), srv.URL+"/hop/2")
	if err != nil {
		t.Fatalf("expected 5 redirects to succeed, got %v", err)
	}
	if poster.Extension != extPNG {
		t.Fatalf("expected .png, got %s", poster.Extension)
	}

	// 6 редиректов (hop/1 -> hop/7) должны быть отклонены.
	_, err = f.FetchPoster(context.Background(), srv.URL+"/hop/1")
	if !errors.Is(err, domain.ErrPostActionPosterFetchFailed) {
		t.Fatalf("expected ErrPostActionPosterFetchFailed for >5 redirects, got %v", err)
	}
}

func TestFetchPosterSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		buf := make([]byte, maxPosterBytes+1)
		_, _ = w.Write(buf)
	}))
	defer srv.Close()

	f := NewForTest(true)
	_, err := f.FetchPoster(context.Background(), srv.URL+"/big.jpg")
	if !errors.Is(err, domain.ErrPostActionPosterTooLarge) {
		t.Fatalf("expected ErrPostActionPosterTooLarge, got %v", err)
	}
}

func TestFetchPosterValidFormats(t *testing.T) {
	jpegBytes := makeTestJPEG(t)
	pngBytes := makeTestPNG(t)
	webpVP8 := makeTestWebP("VP8 ")
	webpVP8L := makeTestWebP("VP8L")
	webpVP8X := makeTestWebP("VP8X")

	cases := []struct {
		name     string
		body     []byte
		wantExt  string
		wantMIME string
	}{
		{name: "jpeg", body: jpegBytes, wantExt: ".jpg", wantMIME: "image/jpeg"},
		{name: "png", body: pngBytes, wantExt: ".png", wantMIME: "image/png"},
		{name: "webp VP8", body: webpVP8, wantExt: ".webp", wantMIME: "image/webp"},
		{name: "webp VP8L", body: webpVP8L, wantExt: ".webp", wantMIME: "image/webp"},
		{name: "webp VP8X", body: webpVP8X, wantExt: ".webp", wantMIME: "image/webp"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// Намеренно отдаём неверный Content-Type, чтобы проверялись реальные байты.
				w.Header().Set("Content-Type", "application/octet-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(tc.body)
			}))
			defer srv.Close()

			f := NewForTest(true)
			poster, err := f.FetchPoster(context.Background(), srv.URL+"/poster")
			if err != nil {
				t.Fatalf("FetchPoster failed: %v", err)
			}
			if poster.Extension != tc.wantExt {
				t.Fatalf("extension: got %q, want %q", poster.Extension, tc.wantExt)
			}
			if poster.ContentType != tc.wantMIME {
				t.Fatalf("content type: got %q, want %q", poster.ContentType, tc.wantMIME)
			}
			if !bytes.Equal(poster.Content, tc.body) {
				t.Fatal("poster bytes were modified")
			}
		})
	}
}

func TestFetchPosterRejectsInvalidImages(t *testing.T) {
	badWebPSize := makeTestWebP("VP8 ")
	binary.LittleEndian.PutUint32(badWebPSize[4:8], 999)

	cases := []struct {
		name string
		body []byte
	}{
		{name: "empty", body: nil},
		{name: "html", body: []byte("<html><body>not an image</body></html>")},
		{name: "svg", body: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
		{name: "corrupt jpeg", body: []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10}},
		{name: "corrupt png", body: []byte("\x89PNG\r\n\x1a\nbad")},
		{name: "bad webp chunk", body: makeTestWebP("XXXX")},
		{name: "bad webp riff size", body: badWebPSize},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "image/jpeg")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(tc.body)
			}))
			defer srv.Close()

			f := NewForTest(true)
			_, err := f.FetchPoster(context.Background(), srv.URL+"/poster.jpg")
			if !errors.Is(err, domain.ErrPostActionPosterInvalidImage) {
				t.Fatalf("expected ErrPostActionPosterInvalidImage, got %v", err)
			}
		})
	}
}

func TestFetchPosterNonOKStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	f := NewForTest(true)
	_, err := f.FetchPoster(context.Background(), srv.URL+"/missing.jpg")
	if !errors.Is(err, domain.ErrPostActionPosterFetchFailed) {
		t.Fatalf("expected ErrPostActionPosterFetchFailed, got %v", err)
	}
}

func TestFetchPosterTLSConfigDefaultRejectsSelfSigned(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(makeTestPNG(t))
	}))
	defer srv.Close()

	f := NewForTest(true)
	_, err := f.FetchPoster(context.Background(), srv.URL+"/poster.png")
	if !errors.Is(err, domain.ErrPostActionPosterFetchFailed) {
		t.Fatalf("expected self-signed TLS cert to be rejected, got %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}
