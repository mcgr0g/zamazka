package v3_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/infra/config"
	"zamazka/internal/infra/qbittorrent/types"
	v3 "zamazka/internal/infra/qbittorrent/v3"
)

func newTestClient(t *testing.T, address string) types.Client {
	t.Helper()
	client, err := v3.New(&config.QBittorrentConfig{
		Address:    address,
		Username:   "test-user",
		Password:   "test-password",
		Timeout:    2 * time.Second,
		MaxRetries: 0,
	}, slog.Default())
	require.NoError(t, err)
	return client
}

func TestGetDownloadsDecodesAutoTMM(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/api/v2/torrents/info", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[
			{"hash":"h1","name":"Auto","category":"ani-raw","save_path":"/dl/auto","auto_tmm":true},
			{"hash":"h2","name":"Manual","category":"ani-raw","save_path":"/dl/manual","auto_tmm":false}
		]`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	downloads, err := client.GetDownloads(t.Context(), "ani-raw")
	require.NoError(t, err)
	require.Len(t, downloads, 2)
	require.True(t, downloads[0].AutoTMM)
	require.False(t, downloads[1].AutoTMM)
}

func TestGetCategories(t *testing.T) {
	t.Run("decodes categories with savePath and required headers", func(t *testing.T) {
		var gotMethod, gotPath, gotOrigin, gotReferer string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotOrigin = r.Header.Get("Origin")
			gotReferer = r.Header.Get("Referer")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"ani-raw":{"name":"ani-raw","savePath":"/downloads/ani-raw"},
				"ani-ready":{"name":"ani-ready","savePath":"/media/Anime"},
				"empty-cat":{"name":"empty-cat","savePath":""}
			}`)
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		cats, err := client.GetCategories(t.Context())
		require.NoError(t, err)
		require.Equal(t, http.MethodGet, gotMethod)
		require.Equal(t, "/api/v2/torrents/categories", gotPath)
		require.Equal(t, server.URL, gotOrigin)
		require.Equal(t, server.URL, gotReferer)
		require.Equal(t, map[string]types.Category{
			"ani-raw":   {Name: "ani-raw", SavePath: "/downloads/ani-raw"},
			"ani-ready": {Name: "ani-ready", SavePath: "/media/Anime"},
			"empty-cat": {Name: "empty-cat", SavePath: ""},
		}, cats)
	})

	t.Run("maps 403 to AuthError", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		_, err := client.GetCategories(t.Context())
		var authErr *types.AuthError
		require.ErrorAs(t, err, &authErr)
	})

	t.Run("returns API error on non-200 status", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "categories failed")
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		_, err := client.GetCategories(t.Context())
		require.Error(t, err)
		require.Contains(t, err.Error(), "500")
	})

	t.Run("returns error on invalid JSON", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "{broken")
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		_, err := client.GetCategories(t.Context())
		require.Error(t, err)
	})
}

func TestTagOperations(t *testing.T) {
	t.Run("CreateTags sends form body with comma-separated tags", func(t *testing.T) {
		var gotMethod, gotPath, gotQuery, gotContentType, gotOrigin, gotReferer, gotTags string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			gotContentType = r.Header.Get("Content-Type")
			gotOrigin = r.Header.Get("Origin")
			gotReferer = r.Header.Get("Referer")
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			require.NoError(t, r.ParseForm())
			gotTags = r.PostForm.Get("tags")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		err := client.CreateTags(t.Context(), []string{" zamazano ", "", "anime-done"})
		require.NoError(t, err)
		require.Equal(t, http.MethodPost, gotMethod)
		require.Equal(t, "/api/v2/torrents/createTags", gotPath)
		require.Empty(t, gotQuery)
		require.Equal(t, "application/x-www-form-urlencoded", gotContentType)
		require.Equal(t, server.URL, gotOrigin)
		require.Equal(t, server.URL, gotReferer)
		require.Equal(t, "zamazano,anime-done", gotTags)
	})

	t.Run("AddTags sends hashes and tags in form body", func(t *testing.T) {
		var gotMethod, gotPath, gotQuery, gotContentType, gotHashes, gotTags string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			gotContentType = r.Header.Get("Content-Type")
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			require.NoError(t, r.ParseForm())
			gotHashes = r.PostForm.Get("hashes")
			gotTags = r.PostForm.Get("tags")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		err := client.AddTags(t.Context(), "hash-1", []string{"zamazano", "extra"})
		require.NoError(t, err)
		require.Equal(t, http.MethodPost, gotMethod)
		require.Equal(t, "/api/v2/torrents/addTags", gotPath)
		require.Empty(t, gotQuery)
		require.Equal(t, "application/x-www-form-urlencoded", gotContentType)
		require.Equal(t, "hash-1", gotHashes)
		require.Equal(t, "zamazano,extra", gotTags)
	})

	t.Run("RemoveTags sends hashes and tags in form body", func(t *testing.T) {
		var gotMethod, gotPath, gotQuery, gotContentType, gotHashes, gotTags string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			gotContentType = r.Header.Get("Content-Type")
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			require.NoError(t, r.ParseForm())
			gotHashes = r.PostForm.Get("hashes")
			gotTags = r.PostForm.Get("tags")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		err := client.RemoveTags(t.Context(), "hash-2", []string{"zamazano"})
		require.NoError(t, err)
		require.Equal(t, http.MethodPost, gotMethod)
		require.Equal(t, "/api/v2/torrents/removeTags", gotPath)
		require.Empty(t, gotQuery)
		require.Equal(t, "application/x-www-form-urlencoded", gotContentType)
		require.Equal(t, "hash-2", gotHashes)
		require.Equal(t, "zamazano", gotTags)
	})

	t.Run("empty tag list is a no-op without HTTP requests", func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		require.NoError(t, client.CreateTags(t.Context(), []string{"", "  "}))
		require.NoError(t, client.AddTags(t.Context(), "hash-1", nil))
		require.NoError(t, client.RemoveTags(t.Context(), "hash-1", []string{}))
		require.Zero(t, calls.Load())
	})

	t.Run("tag operations map 403 to AuthError and non-200 to API error", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			isAuth bool
		}{
			{name: "forbidden", status: http.StatusForbidden, isAuth: true},
			{name: "bad request", status: http.StatusBadRequest},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, "tag error")
				}))
				defer server.Close()

				client := newTestClient(t, server.URL)
				for _, err := range []error{
					client.CreateTags(t.Context(), []string{"zamazano"}),
					client.AddTags(t.Context(), "hash-1", []string{"zamazano"}),
					client.RemoveTags(t.Context(), "hash-1", []string{"zamazano"}),
				} {
					require.Error(t, err)
					var authErr *types.AuthError
					if tc.isAuth {
						require.True(t, errors.As(err, &authErr), "expected AuthError, got %v", err)
					} else {
						require.False(t, errors.As(err, &authErr))
					}
				}
			})
		}
	})
}

func TestSetCategoryAndRenameFileFormBodyAndAuthError(t *testing.T) {
	t.Run("SetCategory sends form body without query string", func(t *testing.T) {
		var gotMethod, gotPath, gotQuery, gotContentType, gotOrigin, gotReferer, gotHashes, gotCategory string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			gotContentType = r.Header.Get("Content-Type")
			gotOrigin = r.Header.Get("Origin")
			gotReferer = r.Header.Get("Referer")
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			require.NoError(t, r.ParseForm())
			gotHashes = r.PostForm.Get("hashes")
			gotCategory = r.PostForm.Get("category")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		err := client.SetCategory(t.Context(), "h1", "ani-ready")
		require.NoError(t, err)
		require.Equal(t, http.MethodPost, gotMethod)
		require.Equal(t, "/api/v2/torrents/setCategory", gotPath)
		require.Empty(t, gotQuery)
		require.Equal(t, "application/x-www-form-urlencoded", gotContentType)
		require.Equal(t, server.URL, gotOrigin)
		require.Equal(t, server.URL, gotReferer)
		require.Equal(t, "h1", gotHashes)
		require.Equal(t, "ani-ready", gotCategory)
	})

	t.Run("RenameFile sends form body without query string", func(t *testing.T) {
		var gotMethod, gotPath, gotQuery, gotContentType, gotOrigin, gotReferer, gotHash, gotOld, gotNew string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			gotContentType = r.Header.Get("Content-Type")
			gotOrigin = r.Header.Get("Origin")
			gotReferer = r.Header.Get("Referer")
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			require.NoError(t, r.ParseForm())
			gotHash = r.PostForm.Get("hash")
			gotOld = r.PostForm.Get("oldPath")
			gotNew = r.PostForm.Get("newPath")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)
		err := client.RenameFile(t.Context(), "h1", "Show/01.mkv", "Show/Title - S01E01.mkv")
		require.NoError(t, err)
		require.Equal(t, http.MethodPost, gotMethod)
		require.Equal(t, "/api/v2/torrents/renameFile", gotPath)
		require.Empty(t, gotQuery)
		require.Equal(t, "application/x-www-form-urlencoded", gotContentType)
		require.Equal(t, server.URL, gotOrigin)
		require.Equal(t, server.URL, gotReferer)
		require.Equal(t, "h1", gotHash)
		require.Equal(t, "Show/01.mkv", gotOld)
		require.Equal(t, "Show/Title - S01E01.mkv", gotNew)
	})

	t.Run("SetCategory and RenameFile map 403 to AuthError", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)

		err := client.SetCategory(t.Context(), "h1", "ani-ready")
		var authErr *types.AuthError
		require.ErrorAs(t, err, &authErr)

		err = client.RenameFile(t.Context(), "h1", "a.mkv", "b.mkv")
		require.ErrorAs(t, err, &authErr)
	})

	t.Run("SetCategory and RenameFile return error on non-200 status", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, "conflict")
		}))
		defer server.Close()

		client := newTestClient(t, server.URL)

		err := client.SetCategory(t.Context(), "h1", "ani-ready")
		require.Error(t, err)
		require.Contains(t, err.Error(), "409")

		err = client.RenameFile(t.Context(), "h1", "a.mkv", "b.mkv")
		require.Error(t, err)
		require.Contains(t, err.Error(), "409")
	})

	t.Run("mutating POST operations accept 204 No Content and reject 202 Accepted", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			status  int
			wantErr bool
		}{
			{name: "no content", status: http.StatusNoContent},
			{name: "accepted rejected", status: http.StatusAccepted, wantErr: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.status)
				}))
				defer server.Close()

				client := newTestClient(t, server.URL)
				errs := []error{
					client.CreateTags(t.Context(), []string{"zamazano"}),
					client.AddTags(t.Context(), "h1", []string{"zamazano"}),
					client.RemoveTags(t.Context(), "h1", []string{"zamazano"}),
					client.SetCategory(t.Context(), "h1", "ani-ready"),
					client.RenameFile(t.Context(), "h1", "a.mkv", "b.mkv"),
					client.Delete(t.Context(), "h1", false),
				}
				for _, err := range errs {
					if tc.wantErr {
						require.Error(t, err)
					} else {
						require.NoError(t, err)
					}
				}
			})
		}
	})
}

func TestGetDownloadsDecodesContentPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/api/v2/torrents/info", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"hash":"h1","name":"Movie","category":"ani-raw","save_path":"/dl/movie","content_path":"/dl/movie/Movie.mkv","tags":"zamazano"}]`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	downloads, err := client.GetDownloads(t.Context(), "")
	require.NoError(t, err)
	require.Len(t, downloads, 1)
	require.Equal(t, "/dl/movie/Movie.mkv", downloads[0].ContentPath)
	require.Equal(t, "/dl/movie", downloads[0].SavePath)
}
