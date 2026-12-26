package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"zamazka/internal/domain"
)

const testEngineGoogle = "google"

func mustNewClient(t *testing.T, provider, endpoint, language string, timeout time.Duration) *OpenSERPClient {
	t.Helper()
	client, err := NewOpenSERPClient(provider, endpoint, language, timeout, nil)
	if err != nil {
		t.Fatalf("NewOpenSERPClient(%q, %q): %v", provider, endpoint, err)
	}
	return client
}

func TestParseProviderSpec(t *testing.T) {
	tests := []struct {
		raw        string
		wantPath   string
		wantValid  bool
		wantReason domain.ExternalLookupMisconfigReason
	}{
		{"", "", false, domain.ExternalLookupMisconfigMissingProvider},
		{"   ", "", false, domain.ExternalLookupMisconfigMissingProvider},
		{"openserp", "/mega/search", true, domain.ExternalLookupMisconfigNone},
		{" OpenSERP ", "/mega/search", true, domain.ExternalLookupMisconfigNone},
		{"openserp:mega", "/mega/search", true, domain.ExternalLookupMisconfigNone},
		{"openserp:google", "/google/search", true, domain.ExternalLookupMisconfigNone},
		{"openserp:YANDEX", "/yandex/search", true, domain.ExternalLookupMisconfigNone},
		{"openserp:baidu", "/baidu/search", true, domain.ExternalLookupMisconfigNone},
		{"openserp:bing", "/bing/search", true, domain.ExternalLookupMisconfigNone},
		{"openserp:duck", "/duck/search", true, domain.ExternalLookupMisconfigNone},
		{"openserp:ecosia", "/ecosia/search", true, domain.ExternalLookupMisconfigNone},
		{"openserp:", "", false, domain.ExternalLookupMisconfigUnknownProvider},
		{"openserp:yahoo", "", false, domain.ExternalLookupMisconfigUnknownProvider},
		{"openserp:google:extra", "", false, domain.ExternalLookupMisconfigUnknownProvider},
		{"brave", "", false, domain.ExternalLookupMisconfigUnknownProvider},
	}

	for _, tc := range tests {
		gotPath, gotValid, gotReason := ParseProviderSpec(tc.raw)
		if gotPath != tc.wantPath || gotValid != tc.wantValid || gotReason != tc.wantReason {
			t.Errorf("ParseProviderSpec(%q) = (%q, %v, %q), want (%q, %v, %q)",
				tc.raw, gotPath, gotValid, gotReason, tc.wantPath, tc.wantValid, tc.wantReason)
		}
	}
}

func TestValidateEndpointURL(t *testing.T) {
	validTests := []struct {
		raw      string
		wantFull string
	}{
		{"http://127.0.0.1:7000", "http://127.0.0.1:7000"},
		{"http://127.0.0.1:7000/", "http://127.0.0.1:7000"},
		{"HTTP://192.168.1.10:7000/api/", "http://192.168.1.10:7000/api"},
		{"https://search.local:8443/v2/openserp/", "https://search.local:8443/v2/openserp"},
		{"http://localhost:7000/proxy?token=abc", "http://localhost:7000/proxy?token=abc"},
	}
	for _, tc := range validTests {
		u, reason := ValidateEndpointURL(tc.raw)
		if reason != domain.ExternalLookupMisconfigNone || u == nil {
			t.Errorf("ValidateEndpointURL(%q) failed: reason=%q, url=%v", tc.raw, reason, u)
			continue
		}
		if u.String() != tc.wantFull {
			t.Errorf("ValidateEndpointURL(%q) = %q, want %q", tc.raw, u.String(), tc.wantFull)
		}
	}

	invalidTests := []struct {
		raw        string
		wantReason domain.ExternalLookupMisconfigReason
	}{
		{"", domain.ExternalLookupMisconfigMissingEndpoint},
		{"   \t  ", domain.ExternalLookupMisconfigMissingEndpoint},
		{"ftp://127.0.0.1:21", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"http://user:pass@127.0.0.1:7000", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"http://127.0.0.1:7000/#frag", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"http://127.0.0.1:7000/#", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"http://127.0.0.1:7000/\r\nX-Test: 1", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"http://127.0.0.1:7000/\tpath", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"http://:7000", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"/relative/path", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"mailto:ops@example.com", domain.ExternalLookupMisconfigInvalidEndpoint},
	}
	for _, tc := range invalidTests {
		u, reason := ValidateEndpointURL(tc.raw)
		if u != nil || reason != tc.wantReason {
			t.Errorf("ValidateEndpointURL(%q) = (%v, %q), want (nil, %q)", tc.raw, u, reason, tc.wantReason)
		}
	}
}

func TestNewOpenSERPClientValidation(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		endpoint string
		timeout  time.Duration
	}{
		{"missing provider", "", "http://127.0.0.1:7000", time.Second},
		{"unknown provider", "openserp:unknown", "http://127.0.0.1:7000", time.Second},
		{"missing endpoint", "openserp", "", time.Second},
		{"invalid endpoint", "openserp", "ftp://127.0.0.1:7000", time.Second},
		{"zero timeout", "openserp", "http://127.0.0.1:7000", 0},
		{"negative timeout", "openserp", "http://127.0.0.1:7000", -time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, err := NewOpenSERPClient(tc.provider, tc.endpoint, "", tc.timeout, nil)
			if client != nil || !errors.Is(err, domain.ErrExternalLookupMisconfigured) {
				t.Fatalf("got (%v, %v), want (nil, ErrExternalLookupMisconfigured)", client, err)
			}
		})
	}
}

func TestSearchV2EnvelopePathFeaturesAdsAndBasePath(t *testing.T) {
	longTitle := "Я переродился торговым автоматом и скитаюсь по лабиринту — " + strings.Repeat("очень длинное японское название аниме ", 6)
	longDesc := strings.Repeat("Подробное описание сюжета и сезонов без обрезки заголовка. ", 6)

	var gotPath, gotText, gotLimit, gotLang, gotExtra, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotText = r.URL.Query().Get("text")
		gotLimit = r.URL.Query().Get("limit")
		gotLang = r.URL.Query().Get("lang")
		gotExtra = r.URL.Query().Get("proxy")
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"serp_features": [
				{"type": "people_also_ask", "title": "Ignored"},
				{"type": "knowledge_panel", "title": "Дюна: Часть вторая", "text": "Научно-фантастический фильм 2024 года", "description": "Запасное описание", "url": "https://www.imdb.com/title/tt15239678/"}
			],
			"results": [
				{"rank": 1, "title": "Реклама", "type": "ad", "url": "https://ads.example.com"},
				{"rank": 2, "title": "Скрытая реклама", "is_ad": true, "url": "https://ads2.example.com"},
				{"rank": 3, "title": "дюна: часть вторая", "snippet": "Дубликат по регистру", "domain": "kinopoisk.ru"},
				{"rank": 4, "title": "` + longTitle + `", "snippet": "` + longDesc + `", "domain": "shikimori.one"},
				{"rank": 5, "title": "Вариант 3", "description": "Описание 3", "url": "https://example.org/3"},
				{"rank": 6, "title": "Вариант 4", "domain": "example.org"},
				{"rank": 7, "title": "Вариант 5"},
				{"rank": 8, "title": "Вариант 6"},
				{"rank": 9, "title": "Вариант 7"},
				{"rank": 10, "title": "Вариант 8"},
				{"rank": 11, "title": "Вариант 9 (лишний)"}
			]
		}`))
	}))
	defer srv.Close()

	client := mustNewClient(t, "openserp", srv.URL+"/api/?proxy=1", "ru", 2*time.Second)
	res, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{
		Query:       "Дюна 2024",
		ContentType: domain.CategoryKino,
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}

	assertV2SearchRequest(t, gotPath, gotText, res.AppliedQuery, gotLimit, gotLang, gotExtra, gotAccept)
	assertV2SearchCandidates(t, res.Candidates, strings.TrimSpace(longTitle))
}

func assertV2SearchRequest(t *testing.T, gotPath, gotText, appliedQuery, gotLimit, gotLang, gotExtra, gotAccept string) {
	t.Helper()
	if gotPath != "/api/mega/search" {
		t.Fatalf("path = %q, want /api/mega/search", gotPath)
	}
	if gotText != "Дюна 2024 фильм" || appliedQuery != gotText {
		t.Fatalf("query = %q (applied %q), want %q", gotText, appliedQuery, "Дюна 2024 фильм")
	}
	if gotLimit != "10" || gotLang != "ru" || gotExtra != "1" || gotAccept != acceptJSON {
		t.Fatalf("unexpected params: limit=%q lang=%q proxy=%q accept=%q", gotLimit, gotLang, gotExtra, gotAccept)
	}
}

func assertV2SearchCandidates(t *testing.T, candidates []domain.ExternalLookupCandidate, wantLongTitle string) {
	t.Helper()
	if len(candidates) != maxCandidates {
		t.Fatalf("len(candidates) = %d, want %d", len(candidates), maxCandidates)
	}
	if candidates[0].Title != "Дюна: Часть вторая" {
		t.Fatalf("first candidate = %q, want knowledge_panel title", candidates[0].Title)
	}
	if candidates[0].Context != "www.imdb.com · Научно-фантастический фильм 2024 года" {
		t.Fatalf("first context = %q", candidates[0].Context)
	}
	if candidates[1].Title != wantLongTitle {
		t.Fatalf("long title was altered/truncated: len=%d want=%d", len(candidates[1].Title), len(wantLongTitle))
	}
	ctxLen := utf8.RuneCountInString(candidates[1].Context)
	if ctxLen > maxContextRunes || !utf8.ValidString(candidates[1].Context) || !strings.HasSuffix(candidates[1].Context, ellipsis) {
		t.Fatalf("unexpected context truncation: runes=%d valid=%v text=%q", ctxLen, utf8.ValidString(candidates[1].Context), candidates[1].Context)
	}
}

func TestSearchSpecificEngineAndV1ArrayAndEmpty(t *testing.T) {
	t.Run("google engine with v1 flat array", func(t *testing.T) {
		var gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			_, _ = w.Write([]byte(`[
				{"rank": 1, "title": "Ad Result", "description": "Buy now", "url": "https://ad.example", "ad": true},
				{"rank": 2, "title": "Severance", "description": "Workplace thriller", "url": "https://tv.example/show", "ad": false}
			]`))
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp:google", srv.URL, "en-US", 2*time.Second)
		res, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{
			Query:       "Severance",
			ContentType: domain.CategorySerial,
		})
		if err != nil {
			t.Fatalf("Search failed: %v", err)
		}
		if gotPath != "/google/search" {
			t.Fatalf("path = %q, want /google/search", gotPath)
		}
		if res.AppliedQuery != "Severance series" {
			t.Fatalf("appliedQuery = %q, want %q", res.AppliedQuery, "Severance series")
		}
		if len(res.Candidates) != 1 || res.Candidates[0].Title != "Severance" {
			t.Fatalf("unexpected candidates: %+v", res.Candidates)
		}
		if res.Candidates[0].Context != "tv.example · Workplace thriller" {
			t.Fatalf("unexpected context: %q", res.Candidates[0].Context)
		}
	})

	t.Run("empty v2 envelope and empty v1 array", func(t *testing.T) {
		for _, payload := range []string{`{"results": []}`, `[]`} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(payload))
			}))
			client := mustNewClient(t, "openserp", srv.URL, "", 2*time.Second)
			res, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{Query: "test"})
			srv.Close()
			if err != nil {
				t.Fatalf("payload %s returned error: %v", payload, err)
			}
			if len(res.Candidates) != 0 {
				t.Fatalf("payload %s got %d candidates, want 0", payload, len(res.Candidates))
			}
		}
	})
}

func TestSearchContentTypeHints(t *testing.T) {
	tests := []struct {
		name        string
		clientLang  string
		reqLang     string
		query       string
		contentType domain.DownloadCategory
		wantQuery   string
		wantLang    string
	}{
		{"empty lang uses ru kino", "", "", "Интерстеллар", domain.CategoryKino, "Интерстеллар фильм", ""},
		{"empty lang uses ru serial", "", "", "Клиника", domain.CategorySerial, "Клиника сериал", ""},
		{"empty lang uses ru anime", "", "", "Наруто", domain.CategoryAnime, "Наруто аниме", ""},
		{"ru hint skipped when present", "ru", "", "Лучший ФИЛЬМ про космос", domain.CategoryKino, "Лучший ФИЛЬМ про космос", "ru"},
		{"en hint added", "en", "", "Frieren", domain.CategoryAnime, "Frieren anime", "en"},
		{"en hint skipped when present", "", "en", "Dark Series", domain.CategorySerial, "Dark Series", "en"},
		{"ja does not add hint", "ja", "", "AKIRA", domain.CategoryAnime, "AKIRA", "ja"},
		{"word boundary does not match substring", "en", "", "movies", domain.CategoryKino, "movies movie", "en"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotText, gotLang string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotText = r.URL.Query().Get("text")
				gotLang = r.URL.Query().Get("lang")
				_, _ = w.Write([]byte(`{"results": []}`))
			}))
			defer srv.Close()

			client := mustNewClient(t, "openserp", srv.URL, tc.clientLang, 2*time.Second)
			res, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{
				Query:       tc.query,
				ContentType: tc.contentType,
				Language:    tc.reqLang,
			})
			if err != nil {
				t.Fatalf("Search failed: %v", err)
			}
			if gotText != tc.wantQuery || res.AppliedQuery != tc.wantQuery || gotLang != tc.wantLang {
				t.Fatalf("got (text=%q, applied=%q, lang=%q), want (%q, %q, %q)",
					gotText, res.AppliedQuery, gotLang, tc.wantQuery, tc.wantQuery, tc.wantLang)
			}
		})
	}
}

func TestSearchEmptyQuery(t *testing.T) {
	client := mustNewClient(t, "openserp", "http://127.0.0.1:1", "", time.Second)
	if _, err := client.Search(context.Background(), nil); !errors.Is(err, domain.ErrExternalLookupEmptyQuery) {
		t.Fatalf("nil req err = %v, want ErrExternalLookupEmptyQuery", err)
	}
	if _, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{Query: "   "}); !errors.Is(err, domain.ErrExternalLookupEmptyQuery) {
		t.Fatalf("blank query err = %v, want ErrExternalLookupEmptyQuery", err)
	}
}

func TestSearchErrorClassificationAndNoRawLeak(t *testing.T) {
	const secretLeak = "SENSITIVE_UPSTREAM_BODY_TOKEN_98765"
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr error
	}{
		{"403", http.StatusForbidden, `{"reason":"` + secretLeak + `"}`, domain.ErrExternalLookupBotChallenge},
		{"429", http.StatusTooManyRequests, secretLeak, domain.ErrExternalLookupBotChallenge},
		{"captcha_detected", http.StatusBadGateway, `{"error":"captcha_detected","code":502,"reason":"` + secretLeak + `"}`, domain.ErrExternalLookupBotChallenge},
		{"blocked", http.StatusServiceUnavailable, `{"error":"blocked","reason":"` + secretLeak + `"}`, domain.ErrExternalLookupBotChallenge},
		{"rate_limited", http.StatusServiceUnavailable, `{"error":"rate_limited","reason":"` + secretLeak + `"}`, domain.ErrExternalLookupBotChallenge},
		{"504", http.StatusGatewayTimeout, secretLeak, domain.ErrExternalLookupTimeout},
		{"search_timeout", http.StatusBadGateway, `{"error":"search_timeout","reason":"` + secretLeak + `"}`, domain.ErrExternalLookupTimeout},
		{"request_timeout", http.StatusBadGateway, `{"error":"request_timeout","reason":"` + secretLeak + `"}`, domain.ErrExternalLookupTimeout},
		{"parser_failure", http.StatusBadGateway, `{"error":"parser_failure","reason":"` + secretLeak + `"}`, domain.ErrExternalLookupBadResponse},
		{"502 generic", http.StatusBadGateway, `{"error":"` + secretLeak + `"}`, domain.ErrExternalLookupUnavailable},
		{"503 generic", http.StatusServiceUnavailable, secretLeak, domain.ErrExternalLookupUnavailable},
		{"malformed json", http.StatusOK, `{"results": [` + secretLeak, domain.ErrExternalLookupBadResponse},
		{"object without envelope", http.StatusOK, `{"foo":"` + secretLeak + `"}`, domain.ErrExternalLookupBadResponse},
		{"non-container json", http.StatusOK, `"` + secretLeak + `"`, domain.ErrExternalLookupBadResponse},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			client := mustNewClient(t, "openserp", srv.URL, "", 2*time.Second)
			_, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{Query: "test"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), secretLeak) {
				t.Fatalf("error leaked raw response body: %q", err.Error())
			}
		})
	}
}

func TestSearchOversizedResponseAndTimeoutAndTLS(t *testing.T) {
	t.Run("oversized body > 2 MiB", func(t *testing.T) {
		payload := bytes.Repeat([]byte("a"), maxSearchBodyBytes+1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(payload)
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp", srv.URL, "", 2*time.Second)
		_, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{Query: "test"})
		if !errors.Is(err, domain.ErrExternalLookupBadResponse) {
			t.Fatalf("err = %v, want ErrExternalLookupBadResponse", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(500 * time.Millisecond):
				_, _ = w.Write([]byte(`[]`))
			case <-r.Context().Done():
			}
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp", srv.URL, "", 80*time.Millisecond)
		_, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{Query: "test"})
		if !errors.Is(err, domain.ErrExternalLookupTimeout) {
			t.Fatalf("err = %v, want ErrExternalLookupTimeout", err)
		}
	})

	t.Run("self-signed TLS rejected", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`[]`))
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp", srv.URL, "", 2*time.Second)
		_, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{Query: "test"})
		if !errors.Is(err, domain.ErrExternalLookupUnavailable) {
			t.Fatalf("err = %v, want ErrExternalLookupUnavailable", err)
		}
	})
}

func TestSearchRedirectLimitAndSchemeCheck(t *testing.T) {
	t.Run("rejects >3 redirects", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, r.URL.Path+"x", http.StatusFound)
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp", srv.URL, "", 2*time.Second)
		_, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{Query: "test"})
		if !errors.Is(err, domain.ErrExternalLookupUnavailable) {
			t.Fatalf("err = %v, want ErrExternalLookupUnavailable", err)
		}
	})

	t.Run("rejects redirect to invalid scheme", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "ftp://127.0.0.1/secret")
			w.WriteHeader(http.StatusFound)
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp", srv.URL, "", 2*time.Second)
		_, err := client.Search(context.Background(), &domain.ExternalLookupProviderRequest{Query: "test"})
		if !errors.Is(err, domain.ErrExternalLookupUnavailable) {
			t.Fatalf("err = %v, want ErrExternalLookupUnavailable", err)
		}
	})
}

func TestCheckHealthHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "healthy",
			"engines": []map[string]any{
				{"name": testEngineGoogle, "initialized": true, "status": "ready"},
				{"name": "yandex", "initialized": true, "status": "ready"},
			},
		})
	}))
	defer srv.Close()

	client := mustNewClient(t, "openserp", srv.URL+"/api", "ru", 2*time.Second)
	res := client.CheckHealth(context.Background())
	if !res.Available || res.Degraded || res.Err != nil || res.StatusCode != "healthy" {
		t.Fatalf("unexpected health: %+v", res)
	}
	if len(res.ReadyEngines) != 2 || len(res.UnavailableEngines) != 0 {
		t.Fatalf("unexpected engines: ready=%v unavail=%v", res.ReadyEngines, res.UnavailableEngines)
	}
}

func TestCheckHealthDegradedAndEngineSpecific(t *testing.T) {
	t.Run("degraded", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{
				"status": "degraded",
				"engines": [
					{"name": "google", "initialized": true, "status": "circuit_open"},
					{"name": "yandex", "initialized": true, "status": "ready"}
				]
			}`))
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp:google", srv.URL, "", 2*time.Second)
		res := client.CheckHealth(context.Background())
		if !res.Available || !res.Degraded || res.Err != nil || res.StatusCode != "degraded" {
			t.Fatalf("unexpected health: %+v", res)
		}
		if len(res.ReadyEngines) != 1 || res.ReadyEngines[0] != "yandex" {
			t.Fatalf("ready engines = %v", res.ReadyEngines)
		}
		if len(res.UnavailableEngines) != 1 || res.UnavailableEngines[0] != testEngineGoogle {
			t.Fatalf("unavailable engines = %v", res.UnavailableEngines)
		}
	})

	t.Run("specific engine not ready even if overall healthy", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{
				"status": "healthy",
				"engines": [
					{"name": "google", "initialized": false, "status": "circuit_open"},
					{"name": "yandex", "initialized": true, "status": "ready"}
				]
			}`))
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp:google", srv.URL, "", 2*time.Second)
		res := client.CheckHealth(context.Background())
		if !res.Available || !res.Degraded || res.Err != nil {
			t.Fatalf("expected degraded when target engine is not ready, got: %+v", res)
		}
	})

	t.Run("200 without engines compat", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"status":"healthy"}`))
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp", srv.URL, "", 2*time.Second)
		res := client.CheckHealth(context.Background())
		if !res.Available || res.Degraded || res.Err != nil {
			t.Fatalf("unexpected compat health: %+v", res)
		}
	})
}

func TestCheckHealthUnhealthyAnd503(t *testing.T) {
	t.Run("200 unhealthy", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"status":"unhealthy","engines":[{"name":"google","initialized":false,"status":"not_initialized"}]}`))
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp", srv.URL, "", 2*time.Second)
		res := client.CheckHealth(context.Background())
		if res.Available || !errors.Is(res.Err, domain.ErrExternalLookupUnavailable) || res.StatusCode != "unhealthy" {
			t.Fatalf("unexpected unhealthy result: %+v", res)
		}
	})

	t.Run("503 service unavailable", func(t *testing.T) {
		const rawBodyMarker = "HEALTH_RAW_MARKER_123"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unhealthy","error":"` + rawBodyMarker + `","engines":[{"name":"google","status":"circuit_open"}]}`))
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp", srv.URL, "", 2*time.Second)
		res := client.CheckHealth(context.Background())
		if res.Available || !errors.Is(res.Err, domain.ErrExternalLookupUnavailable) || res.StatusCode != "503" {
			t.Fatalf("unexpected 503 result: %+v", res)
		}
		if strings.Contains(res.Err.Error(), rawBodyMarker) {
			t.Fatalf("health error leaked raw body: %q", res.Err.Error())
		}
		if len(res.UnavailableEngines) != 1 || res.UnavailableEngines[0] != testEngineGoogle {
			t.Fatalf("expected engines populated on 503, got: %v", res.UnavailableEngines)
		}
	})
}

func TestCheckHealthTransportAndPayloadErrors(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(500 * time.Millisecond):
				_, _ = w.Write([]byte(`{"status":"healthy"}`))
			case <-r.Context().Done():
			}
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp", srv.URL, "", 80*time.Millisecond)
		res := client.CheckHealth(context.Background())
		if res.Available || !errors.Is(res.Err, domain.ErrExternalLookupTimeout) {
			t.Fatalf("unexpected timeout health: %+v", res)
		}
	})

	t.Run("network error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		endpoint := srv.URL
		srv.Close()

		client := mustNewClient(t, "openserp", endpoint, "", time.Second)
		res := client.CheckHealth(context.Background())
		if res.Available || !errors.Is(res.Err, domain.ErrExternalLookupUnavailable) {
			t.Fatalf("unexpected network error health: %+v", res)
		}
	})

	t.Run("bad json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`not json`))
		}))
		defer srv.Close()

		client := mustNewClient(t, "openserp", srv.URL, "", 2*time.Second)
		res := client.CheckHealth(context.Background())
		if res.Available || !errors.Is(res.Err, domain.ErrExternalLookupBadResponse) {
			t.Fatalf("unexpected bad json health: %+v", res)
		}
	})
}
