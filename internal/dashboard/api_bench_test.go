package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHandleBenchFoldsInjectedSeam guards that GET /api/bench serves exactly what
// the injected Bench seam returns: the handler holds no store logic.
func TestHandleBenchFoldsInjectedSeam(t *testing.T) {
	want := BenchView{
		Reports: []BenchRow{{Model: "m", Quant: "Q4", Backend: "rocm", Kernel: "6.18.4", PP: 100.5, TG: 20.25}},
		Evals:   []EvalRow{{Model: "m", Quant: "Q4", Verdict: "pass", Passed: 3}},
	}
	srv := mustNewServer(t, Config{StatusDeps: stubStatusDeps(t), ChatPort: 3000, DashboardAddr: "127.0.0.1", DashboardPort: 8888,
		Bench: func() BenchView { return want }})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, newAPIRequest(http.MethodGet, "/api/bench", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, s := range []string{`"model":"m"`, `"kernel":"6.18.4"`, `"pp":100.5`, `"verdict":"pass"`} {
		if !strings.Contains(body, s) {
			t.Errorf("body missing %s: %s", s, body)
		}
	}
}

// TestHandleBenchAbsentStoreIsEmptyNotError guards the empty state: a Server with
// no Bench seam (or an empty view) answers 200 with empty arrays, never null and
// never an error status.
func TestHandleBenchAbsentStoreIsEmptyNotError(t *testing.T) {
	for name, cfg := range map[string]Config{
		"nil seam":   {},
		"empty view": {Bench: func() BenchView { return BenchView{} }},
	} {
		t.Run(name, func(t *testing.T) {
			cfg.StatusDeps, cfg.ChatPort, cfg.DashboardAddr, cfg.DashboardPort = stubStatusDeps(t), 3000, "127.0.0.1", 8888
			rec := httptest.NewRecorder()
			mustNewServer(t, cfg).Handler().ServeHTTP(rec, newAPIRequest(http.MethodGet, "/api/bench", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("code = %d, want 200", rec.Code)
			}
			if got, want := strings.TrimSpace(rec.Body.String()), `{"reports":[],"evals":[]}`; got != want {
				t.Fatalf("body = %s, want %s", got, want)
			}
		})
	}
}
