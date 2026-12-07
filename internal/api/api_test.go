package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IVPRTRGo/prediction-market-bot/internal/engine"
	"github.com/IVPRTRGo/prediction-market-bot/internal/exec"
	"github.com/IVPRTRGo/prediction-market-bot/internal/ledger"
	"github.com/IVPRTRGo/prediction-market-bot/internal/risk"
)

func TestControlAPI(t *testing.T) {
	book := ledger.New()
	e := &engine.Engine{
		Risk: risk.NewManager(risk.DefaultConfig(), book), Exec: exec.NewPaper(),
		Ledger: book, ShadowBook: ledger.New(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(Handler(e))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/control/kill", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var st risk.State
	_ = json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	if !st.Killed {
		t.Fatal("kill switch not set")
	}

	resp, err = http.Get(srv.URL + "/status")
	if err != nil {
		t.Fatal(err)
	}
	var status map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&status)
	resp.Body.Close()
	if status["execution"] != "paper" || !status["risk"].(map[string]any)["killed"].(bool) {
		t.Fatalf("status = %v", status)
	}

	resp, err = http.Get(srv.URL + "/shadow/dataset.csv")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.HasPrefix(string(body), "market_id,opened_at,") {
		t.Fatalf("csv = %q", body)
	}

	if resp, _ := http.Get(srv.URL + "/control/kill"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET on a control endpoint must be rejected, got %d", resp.StatusCode)
	}
}
