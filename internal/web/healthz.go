package web

import (
	"encoding/json"
	"net/http"
	"strconv"
)

const (
	healthzSuffix           = "/healthz"
	healthzStatusOK         = "ok"
	healthzStatusDegraded   = "degraded"
	healthzModeConnected    = "connected"
	healthzModeOverviewOnly = "overview_only"
)

type healthzResponse struct {
	Status  string `json:"status"`
	Mode    string `json:"mode"`
	Reason  string `json:"reason,omitempty"`
	Version string `json:"version,omitempty"`
}

func (h *appHandler) handleHealthz(w http.ResponseWriter, r *http.Request) {
	statusCode := http.StatusOK
	payload := healthzResponse{
		Status:  healthzStatusOK,
		Mode:    healthzModeConnected,
		Version: h.overview.Version,
	}
	if h.overviewOnly {
		statusCode = http.StatusServiceUnavailable
		payload.Status = healthzStatusDegraded
		payload.Mode = healthzModeOverviewOnly
		payload.Reason = string(h.overviewOnlyReason)
	}

	body, err := json.Marshal(payload)
	if err != nil {
		h.logger.Error("failed to encode healthz response", "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(statusCode)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
