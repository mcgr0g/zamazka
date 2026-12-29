package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/usecase/environment"
)

const testHealthzVersion = "v0.2.0-test"

type healthzPanicCategoryReader struct {
	t *testing.T
}

func (r *healthzPanicCategoryReader) GetCategorySavePaths(context.Context) (map[string]string, error) {
	r.t.Helper()
	r.t.Fatal("CategoryPathsReader must not be called by /healthz")
	return nil, nil
}

func TestHealthz_ConnectedAndOverviewOnly(t *testing.T) {
	for _, basePath := range []string{"/", "/zamazka"} {
		prefix := strings.TrimRight(basePath, "/")

		t.Run("connected basePath="+basePath, func(t *testing.T) {
			info := sampleWelcomeInfo()
			info.Version = testHealthzVersion
			info.ConnectionStatus = environment.ConnectionConnected

			h, err := NewHandler(basePath, Dependencies{
				Overview:       info,
				CategoryPaths:  &healthzPanicCategoryReader{t: t},
				ExternalLookup: &overviewOnlyExternalLookupService{t: t},
				Downloads:      &panicOnCallServices{t: t},
			})
			require.NoError(t, err)

			getRec := doWelcomeRequest(t, h, http.MethodGet, prefix+"/healthz")
			require.Equal(t, http.StatusOK, getRec.Code)
			assertHealthzHeaders(t, getRec)

			var payload map[string]string
			require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &payload))
			require.Equal(t, map[string]string{
				"status":  "ok",
				"mode":    "connected",
				"version": testHealthzVersion,
			}, payload)

			headRec := doWelcomeRequest(t, h, http.MethodHead, prefix+"/healthz")
			require.Equal(t, http.StatusOK, headRec.Code)
			assertHealthzHeaders(t, headRec)
			require.Empty(t, headRec.Body.Bytes())
			require.Equal(t, strconv.Itoa(len(getRec.Body.Bytes())), headRec.Header().Get("Content-Length"))
		})

		t.Run("overview_only qbittorrent_failed hides detail basePath="+basePath, func(t *testing.T) {
			info := sampleWelcomeInfo()
			info.Version = testHealthzVersion
			info.ConnectionStatus = environment.ConnectionFailed
			info.ConnectionFailure = "secret-failure-detail http://10.0.0.5:8080"

			h, err := NewHandler(basePath, Dependencies{
				Overview:           info,
				OverviewOnly:       true,
				OverviewOnlyReason: OverviewOnlyReasonQBittorrentFailed,
				OverviewOnlyDetail: "raw-detail-secret",
				CategoryPaths:      &healthzPanicCategoryReader{t: t},
				ExternalLookup:     &overviewOnlyExternalLookupService{t: t},
				Downloads:          &panicOnCallServices{t: t},
			})
			require.NoError(t, err)

			getRec := doWelcomeRequest(t, h, http.MethodGet, prefix+"/healthz")
			require.Equal(t, http.StatusServiceUnavailable, getRec.Code)
			assertHealthzHeaders(t, getRec)

			body := getRec.Body.String()
			require.NotContains(t, body, "raw-detail-secret")
			require.NotContains(t, body, "secret-failure-detail")
			require.NotContains(t, body, "10.0.0.5")

			var payload map[string]string
			require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &payload))
			require.Equal(t, map[string]string{
				"status":  "degraded",
				"mode":    "overview_only",
				"reason":  "qbittorrent_failed",
				"version": testHealthzVersion,
			}, payload)

			headRec := doWelcomeRequest(t, h, http.MethodHead, prefix+"/healthz")
			require.Equal(t, http.StatusServiceUnavailable, headRec.Code)
			assertHealthzHeaders(t, headRec)
			require.Empty(t, headRec.Body.Bytes())
		})
	}

	t.Run("overview_only restricted reason", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.Version = testHealthzVersion
		h, err := NewHandler("/zamazka", Dependencies{
			Overview:           info,
			OverviewOnly:       true,
			OverviewOnlyReason: OverviewOnlyReasonRestricted,
			OverviewOnlyDetail: "internal-restricted-detail",
		})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/healthz")
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.NotContains(t, rec.Body.String(), "internal-restricted-detail")
		var payload map[string]string
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		require.Equal(t, "restricted", payload["reason"])
	})

	t.Run("method not allowed and unprefixed 404", func(t *testing.T) {
		h, err := NewHandler("/zamazka", Dependencies{Overview: sampleWelcomeInfo()})
		require.NoError(t, err)

		postRec := doWelcomeRequest(t, h, http.MethodPost, "/zamazka/healthz")
		require.Equal(t, http.StatusMethodNotAllowed, postRec.Code)

		unprefixedRec := doWelcomeRequest(t, h, http.MethodGet, "/healthz")
		require.Equal(t, http.StatusNotFound, unprefixedRec.Code)
	})
}

func assertHealthzHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
}
