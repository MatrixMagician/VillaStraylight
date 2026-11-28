package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/busyguard"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// TestHandleSwitchRefusesABusyUnit guards #461: POST /api/models/switch answers a
// unit mid-request the way `villa model swap` does (the shared frame's busy guard),
// with a 409, the model and the count, and no side effect. The dashboard has no
// --force flag, so the reason points at the CLI instead.
func TestHandleSwitchRefusesABusyUnit(t *testing.T) {
	var called []string
	deps := stubSwapDeps("qwen3", true, &called)
	deps.Tx.Busy = func(cfg config.VillaConfig) busyguard.Verdict {
		return busyguard.Verdict{Model: cfg.Model, Busy: true, Active: 3}
	}
	srv := mustNewServer(t, Config{
		StatusDeps:    stubStatusDeps(t),
		ChatPort:      3000,
		DashboardAddr: "127.0.0.1",
		DashboardPort: 8888,
		SwapDeps:      deps,
	})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, jsonSwitchReq("qwen3"))

	if rec.Code != http.StatusConflict {
		t.Fatalf("busy switch code = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	for _, want := range []string{`"refused":true`, "old", "3 requests", "villa model swap --force"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("body lacks %q: %s", want, rec.Body.String())
		}
	}
	for _, c := range called {
		if c == "save" || c == "restart" || c == "capture" {
			t.Fatalf("a busy refusal must fire no side effect, got %v", called)
		}
	}
}
