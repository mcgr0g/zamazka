package v3_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/infra/config"
	"zamazka/internal/infra/qbittorrent/types"
	v3 "zamazka/internal/infra/qbittorrent/v3"
)

func TestAPIStatusErrorTypedAndBounded(t *testing.T) {
	const (
		secretMarker   = "secret-upstream-payload"
		oversizedBytes = 16 * 1024
	)

	t.Run("all operations return typed APIStatusError without leaking body", func(t *testing.T) {
		ops := []struct {
			name   string
			status int
			call   func(context.Context, types.Client) error
		}{
			{
				name:   "GetDownloads",
				status: http.StatusInternalServerError,
				call:   func(ctx context.Context, c types.Client) error { _, err := c.GetDownloads(ctx, ""); return err },
			},
			{
				name:   "GetDownloadsByHashes",
				status: http.StatusBadGateway,
				call: func(ctx context.Context, c types.Client) error {
					_, err := c.GetDownloadsByHashes(ctx, []string{"h1"})
					return err
				},
			},
			{
				name:   "GetFiles",
				status: http.StatusNotFound,
				call:   func(ctx context.Context, c types.Client) error { _, err := c.GetFiles(ctx, "h1"); return err },
			},
			{
				name:   "GetProperties",
				status: http.StatusNotFound,
				call:   func(ctx context.Context, c types.Client) error { _, err := c.GetProperties(ctx, "h1"); return err },
			},
			{
				name:   "GetCategories",
				status: http.StatusInternalServerError,
				call:   func(ctx context.Context, c types.Client) error { _, err := c.GetCategories(ctx); return err },
			},
			{
				name:   "Delete",
				status: http.StatusNotFound,
				call:   func(ctx context.Context, c types.Client) error { return c.Delete(ctx, "h1", false) },
			},
			{
				name:   "SetCategory",
				status: http.StatusConflict,
				call:   func(ctx context.Context, c types.Client) error { return c.SetCategory(ctx, "h1", "cat") },
			},
			{
				name:   "RenameFile",
				status: http.StatusConflict,
				call:   func(ctx context.Context, c types.Client) error { return c.RenameFile(ctx, "h1", "a", "b") },
			},
			{
				name:   "CreateTags",
				status: http.StatusBadRequest,
				call:   func(ctx context.Context, c types.Client) error { return c.CreateTags(ctx, []string{"tag"}) },
			},
			{
				name:   "AddTags",
				status: http.StatusBadRequest,
				call:   func(ctx context.Context, c types.Client) error { return c.AddTags(ctx, "h1", []string{"tag"}) },
			},
			{
				name:   "RemoveTags",
				status: http.StatusBadRequest,
				call:   func(ctx context.Context, c types.Client) error { return c.RemoveTags(ctx, "h1", []string{"tag"}) },
			},
		}

		for _, tc := range ops {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, secretMarker)
				}))
				defer srv.Close()

				cli := newTestClient(t, srv.URL)
				err := tc.call(t.Context(), cli)
				require.Error(t, err)

				var apiErr *types.APIStatusError
				require.ErrorAs(t, err, &apiErr)
				require.Equal(t, tc.status, apiErr.StatusCode)
				require.Equal(t, secretMarker, apiErr.Body)
				require.NotContains(t, err.Error(), secretMarker)
			})
		}
	})

	t.Run("GetFiles and GetCategories cap error body to 4096 bytes", func(t *testing.T) {
		largeBody := strings.Repeat("x", oversizedBytes)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, largeBody)
		}))
		defer srv.Close()

		cli := newTestClient(t, srv.URL)

		_, err := cli.GetFiles(t.Context(), "h1")
		var apiErr *types.APIStatusError
		require.ErrorAs(t, err, &apiErr)
		require.Len(t, apiErr.Body, 4096)

		_, err = cli.GetCategories(t.Context())
		apiErr = nil
		require.ErrorAs(t, err, &apiErr)
		require.Len(t, apiErr.Body, 4096)
	})
}

func TestGetDownloadsByHashes(t *testing.T) {
	t.Run("empty or blank input performs no HTTP request", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		cli := newTestClient(t, srv.URL)

		res, err := cli.GetDownloadsByHashes(t.Context(), nil)
		require.NoError(t, err)
		require.Empty(t, res)

		res, err = cli.GetDownloadsByHashes(t.Context(), []string{"", "   ", "\t"})
		require.NoError(t, err)
		require.Empty(t, res)
		require.Zero(t, calls.Load())
	})

	t.Run("trims deduplicates joins hashes and sends Origin and Referer", func(t *testing.T) {
		var gotPath, gotHashes, gotOrigin, gotReferer string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotHashes = r.URL.Query().Get("hashes")
			gotOrigin = r.Header.Get("Origin")
			gotReferer = r.Header.Get("Referer")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"hash":"h1","name":"One"},{"hash":"h2","name":"Two"}]`)
		}))
		defer srv.Close()

		cli := newTestClient(t, srv.URL)
		res, err := cli.GetDownloadsByHashes(t.Context(), []string{" h1 ", "", "h2", "h1"})
		require.NoError(t, err)
		require.Equal(t, "/api/v2/torrents/info", gotPath)
		require.Equal(t, "h1|h2", gotHashes)
		require.Equal(t, srv.URL, gotOrigin)
		require.Equal(t, srv.URL, gotReferer)
		require.Len(t, res, 2)
		require.Equal(t, "h1", res[0].Hash)
		require.Equal(t, "h2", res[1].Hash)
	})

	t.Run("decodes empty JSON array", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		}))
		defer srv.Close()

		cli := newTestClient(t, srv.URL)
		res, err := cli.GetDownloadsByHashes(t.Context(), []string{"missing"})
		require.NoError(t, err)
		require.Empty(t, res)
	})
}

const reloginSessionV2 = "v2"

func newReauthTestServer(
	t *testing.T,
	loginCount *atomic.Int32,
	apiHandler func(w http.ResponseWriter, r *http.Request, sid string),
) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == testLoginPath {
			if r.Header.Get("Cookie") != "" {
				t.Error("relogin request must not send stale cookies")
			}
			n := loginCount.Add(1)
			val := "v1"
			if n >= 2 {
				val = reloginSessionV2
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: val, Path: "/"})
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "Ok.")
			return
		}
		sid := ""
		if c, err := r.Cookie("SID"); err == nil {
			sid = c.Value
		}
		apiHandler(w, r, sid)
	}))
}

func TestAutoReloginOn403GET(t *testing.T) {
	ops := []struct {
		name string
		call func(context.Context, types.Client) error
	}{
		{
			name: "GetDownloads",
			call: func(ctx context.Context, c types.Client) error {
				items, err := c.GetDownloads(ctx, "movies")
				if err == nil && len(items) != 1 {
					return errors.New("unexpected downloads count")
				}
				return err
			},
		},
		{
			name: "GetDownloadsByHashes",
			call: func(ctx context.Context, c types.Client) error {
				items, err := c.GetDownloadsByHashes(ctx, []string{"h1"})
				if err == nil && len(items) != 1 {
					return errors.New("unexpected downloads count")
				}
				return err
			},
		},
		{
			name: "GetFiles",
			call: func(ctx context.Context, c types.Client) error {
				files, err := c.GetFiles(ctx, "h1")
				if err == nil && len(files) != 1 {
					return errors.New("unexpected files count")
				}
				return err
			},
		},
		{
			name: "GetCategories",
			call: func(ctx context.Context, c types.Client) error {
				cats, err := c.GetCategories(ctx)
				if err == nil && len(cats) != 1 {
					return errors.New("unexpected categories count")
				}
				return err
			},
		},
	}

	for _, tc := range ops {
		t.Run(tc.name, func(t *testing.T) {
			var logins atomic.Int32
			srv := newReauthTestServer(t, &logins, func(w http.ResponseWriter, r *http.Request, sid string) {
				if sid != reloginSessionV2 {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v2/torrents/info":
					_, _ = io.WriteString(w, `[{"hash":"h1"}]`)
				case "/api/v2/torrents/files":
					_, _ = io.WriteString(w, `[{"name":"ep01.mkv","size":10}]`)
				case "/api/v2/torrents/categories":
					_, _ = io.WriteString(w, `{"movies":{"name":"movies","savePath":"/m"}}`)
				}
			})
			defer srv.Close()

			cli := newTestClient(t, srv.URL)
			require.NoError(t, cli.Login(t.Context()))
			require.NoError(t, tc.call(t.Context(), cli))
			require.Equal(t, int32(2), logins.Load())
		})
	}
}

func TestAutoReloginOn403POSTPreservesFormBody(t *testing.T) {
	ops := []struct {
		name   string
		call   func(context.Context, types.Client) error
		expect map[string]string
	}{
		{
			name:   "RenameFile",
			call:   func(ctx context.Context, c types.Client) error { return c.RenameFile(ctx, "h1", "old.mkv", "new.mkv") },
			expect: map[string]string{"hash": "h1", "oldPath": "old.mkv", "newPath": "new.mkv"},
		},
		{
			name:   "SetCategory",
			call:   func(ctx context.Context, c types.Client) error { return c.SetCategory(ctx, "h1", "movies-ready") },
			expect: map[string]string{"hashes": "h1", "category": "movies-ready"},
		},
		{
			name:   "Delete",
			call:   func(ctx context.Context, c types.Client) error { return c.Delete(ctx, "h1", true) },
			expect: map[string]string{"hashes": "h1", "deleteFiles": "true"},
		},
		{
			name:   "AddTags",
			call:   func(ctx context.Context, c types.Client) error { return c.AddTags(ctx, "h1", []string{"zamazano"}) },
			expect: map[string]string{"hashes": "h1", "tags": "zamazano"},
		},
	}

	for _, tc := range ops {
		t.Run(tc.name, func(t *testing.T) {
			var logins atomic.Int32
			var retryForm map[string]string
			srv := newReauthTestServer(t, &logins, func(w http.ResponseWriter, r *http.Request, sid string) {
				r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
				require.NoError(t, r.ParseForm())
				if sid != reloginSessionV2 {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				retryForm = make(map[string]string, len(tc.expect))
				for k := range tc.expect {
					retryForm[k] = r.PostForm.Get(k)
				}
				w.WriteHeader(http.StatusNoContent)
			})
			defer srv.Close()

			cli := newTestClient(t, srv.URL)
			require.NoError(t, cli.Login(t.Context()))
			require.NoError(t, tc.call(t.Context(), cli))
			require.Equal(t, int32(2), logins.Load())
			require.Equal(t, tc.expect, retryForm)
		})
	}
}

func TestAutoReloginOn403LimitsAndFailures(t *testing.T) {
	t.Run("persistent 403 performs at most one relogin and two API attempts", func(t *testing.T) {
		var logins, apiCalls atomic.Int32
		srv := newReauthTestServer(t, &logins, func(w http.ResponseWriter, _ *http.Request, _ string) {
			apiCalls.Add(1)
			w.WriteHeader(http.StatusForbidden)
		})
		defer srv.Close()

		cli := newTestClient(t, srv.URL)
		require.NoError(t, cli.Login(t.Context()))

		_, err := cli.GetDownloads(t.Context(), "")
		var authErr *types.AuthError
		require.ErrorAs(t, err, &authErr)
		require.Equal(t, int32(2), logins.Load())
		require.Equal(t, int32(2), apiCalls.Load())
	})

	t.Run("rejected relogin returns AuthError and clears stale session", func(t *testing.T) {
		var logins atomic.Int32
		var sawCookieAfterFail atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == testLoginPath {
				if logins.Add(1) == 1 {
					http.SetCookie(w, &http.Cookie{Name: "SID", Value: "v1", Path: "/"})
					w.WriteHeader(http.StatusOK)
					return
				}
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if logins.Load() == 1 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if r.Header.Get("Cookie") != "" {
				sawCookieAfterFail.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		}))
		defer srv.Close()

		cli := newTestClient(t, srv.URL)
		require.NoError(t, cli.Login(t.Context()))

		_, err := cli.GetDownloads(t.Context(), "")
		var authErr *types.AuthError
		require.ErrorAs(t, err, &authErr)

		_, err = cli.GetDownloads(t.Context(), "")
		require.NoError(t, err)
		require.False(t, sawCookieAfterFail.Load())
	})
}

func TestAutoReloginOn403CoalescesConcurrentRequests(t *testing.T) {
	const workers = 10
	var (
		logins      atomic.Int32
		initialHits atomic.Int32
		allInitial  = make(chan struct{})
		closeOnce   sync.Once
	)
	srv := newReauthTestServer(t, &logins, func(w http.ResponseWriter, _ *http.Request, sid string) {
		if sid != reloginSessionV2 {
			if initialHits.Add(1) == workers {
				closeOnce.Do(func() { close(allInitial) })
			}
			<-allInitial
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"hash":"ok"}]`)
	})
	defer srv.Close()

	cli, err := v3.New(&config.QBittorrentConfig{
		Address:    srv.URL,
		Username:   "test-user",
		Password:   "test-password",
		Timeout:    5 * time.Second,
		MaxRetries: 0,
	}, slog.Default())
	require.NoError(t, err)
	require.NoError(t, cli.Login(t.Context()))

	var wg sync.WaitGroup
	errs := make([]error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			items, reqErr := cli.GetDownloads(t.Context(), "")
			if reqErr != nil {
				errs[idx] = reqErr
				return
			}
			if len(items) != 1 || items[0].Hash != "ok" {
				errs[idx] = errors.New("unexpected response after coalesced relogin")
			}
		}(i)
	}
	wg.Wait()

	for _, reqErr := range errs {
		require.NoError(t, reqErr)
	}
	require.Equal(t, int32(2), logins.Load(), "expected 1 initial login plus 1 coalesced relogin")
}

func TestHTTPKeepAliveConnectionReuse(t *testing.T) {
	var newConns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/renameFile":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "Ok.")
		case "/api/v2/torrents/files":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "[]\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	cli := newTestClient(t, srv.URL)
	require.NoError(t, cli.RenameFile(t.Context(), "h1", "a.mkv", "b.mkv"))
	require.NoError(t, cli.RenameFile(t.Context(), "h1", "b.mkv", "c.mkv"))
	_, err := cli.GetFiles(t.Context(), "h1")
	require.NoError(t, err)
	_, err = cli.GetFiles(t.Context(), "h1")
	require.NoError(t, err)
	require.Equal(t, int32(1), newConns.Load(), "expected HTTP keep-alive connection reuse across requests")
}
