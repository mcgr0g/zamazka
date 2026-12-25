package v3

import (
	"net/http"
	"testing"

	"zamazka/internal/infra/config"
)

func TestNewClonesDefaultTransportAndAppliesDefaultTimeout(t *testing.T) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatal("http.DefaultTransport must be *http.Transport")
	}

	raw, err := New(&config.QBittorrentConfig{
		Address:   "https://qbit.example.com/prefix/",
		Username:  "user",
		Password:  "pass",
		SSLIgnore: true,
		Timeout:   0,
	}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	c, ok := raw.(*client)
	if !ok {
		t.Fatalf("unexpected client type %T", raw)
	}
	if c.httpClient.Timeout != defaultClientTimeout {
		t.Fatalf("Timeout = %v, want %v", c.httpClient.Timeout, defaultClientTimeout)
	}
	assertClonedTransport(t, c, base)
	if c.origin != "https://qbit.example.com" || c.referer != "https://qbit.example.com/prefix" {
		t.Fatalf("origin=%q referer=%q", c.origin, c.referer)
	}
}

func assertClonedTransport(t *testing.T, c *client, base *http.Transport) {
	t.Helper()
	tr, ok := c.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport type %T", c.httpClient.Transport)
	}
	if tr == base {
		t.Fatal("client must clone http.DefaultTransport rather than reusing the shared pointer")
	}
	if tr.ForceAttemptHTTP2 != base.ForceAttemptHTTP2 || tr.MaxIdleConns != base.MaxIdleConns || tr.IdleConnTimeout != base.IdleConnTimeout {
		t.Fatal("cloned transport did not preserve http.DefaultTransport settings")
	}
	if tr.TLSClientConfig == nil || !tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("cloned transport did not apply SSLIgnore=true")
	}
	if base.TLSClientConfig != nil && base.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("New must not mutate http.DefaultTransport.TLSClientConfig")
	}
}
