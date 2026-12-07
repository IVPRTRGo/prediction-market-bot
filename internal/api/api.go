// Package api is the HTTP control plane: status, positions, the shadow
// dataset and the kill switch.
package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/engine"
)

// Handler returns the control API.
func Handler(e *engine.Engine) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		dayStart := time.Now().UTC().Truncate(24 * time.Hour)
		writeJSON(w, http.StatusOK, map[string]any{
			"risk":              e.Risk.State(),
			"adaptive":          e.LearnedState(),
			"realized_today":    e.Ledger.RealizedSince(dayStart),
			"strategies":        e.Ledger.Stats(),
			"shadow":            e.ShadowBook.Stats(),
			"counters":          e.Metrics.Snapshot(),
			"execution":         "paper",
			"open_exposure_usd": e.Ledger.OpenExposure(),
		})
	})
	mux.HandleFunc("GET /positions", func(w http.ResponseWriter, r *http.Request) {
		book := e.Ledger
		if r.URL.Query().Get("shadow") == "true" {
			book = e.ShadowBook
		}
		writeJSON(w, http.StatusOK, book.Positions())
	})
	mux.HandleFunc("GET /shadow/dataset.csv", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", `attachment; filename="shadow-dataset.csv"`)
		if err := e.ShadowBook.WriteDataset(w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	control := func(action func()) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			action()
			writeJSON(w, http.StatusOK, e.Risk.State())
		}
	}
	mux.HandleFunc("POST /control/kill", control(e.Risk.Kill))
	mux.HandleFunc("POST /control/pause", control(e.Risk.Pause))
	mux.HandleFunc("POST /control/resume", control(e.Risk.Resume))
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
