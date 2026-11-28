package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/metrics"
)

// railUnits is the fixture stack: the primary idle, one resident generating and one
// resident whose server cannot be reached at all.
func railUnits() []Unit {
	const gib = 1 << 30
	generating := func() []metrics.Slot {
		s := []metrics.Slot{{ID: 0, NCtx: 32768, IsProcessing: true}, {ID: 1, NCtx: 32768}}
		return s
	}
	return []Unit{
		{
			Model: "qwen3.6-35b-a3b", Unit: "villa-llama.service", Primary: true,
			FootprintBytes: 24 * gib, FootprintKnown: true,
			State:  func() string { return "active" },
			Health: func() (int, bool) { return http.StatusOK, true },
		},
		{
			Model: "gemma-4-12b", Unit: "villa-llama-gemma-4-12b.service",
			FootprintBytes: 9 * gib, FootprintKnown: true,
			State:  func() string { return "active" },
			Health: func() (int, bool) { return http.StatusOK, true },
			Metrics: func() (metrics.PerfSnapshot, bool) {
				return metrics.PerfSnapshot{
					PromptTokensPerSec: 310.5, GenTokensPerSec: 52.25, RequestsProcessing: 1,
					DraftTokensTotal: 300, AcceptedTokensTotal: 240, SpecKnown: true,
				}, true
			},
			Slots: func() ([]metrics.Slot, bool) { return generating(), true },
		},
		{
			Model: "phi-5-mini", Unit: "villa-llama-phi-5-mini.service",
			State:   func() string { return "active" },
			Health:  func() (int, bool) { return 0, false },
			Metrics: func() (metrics.PerfSnapshot, bool) { return metrics.PerfSnapshot{}, false },
			Slots:   func() ([]metrics.Slot, bool) { return nil, false },
		},
	}
}

// railServer is a dashboard whose primary is idle and whose rail is railUnits.
func railServer(t *testing.T, units func() []Unit) *Server {
	t.Helper()
	cfg := metricsConfig(t)
	cfg.Metrics = func() (metrics.PerfSnapshot, bool) {
		return metrics.PerfSnapshot{
			PromptTokensPerSec: 90, GenTokensPerSec: 31,
			DraftTokensTotal: 1046, AcceptedTokensTotal: 184, SpecKnown: true,
		}, true
	}
	cfg.Slots = func() ([]metrics.Slot, bool) { return []metrics.Slot{{ID: 0, NCtx: 65536}}, true }
	cfg.Units = units
	return mustNewServer(t, cfg)
}

func metricsBody(t *testing.T, srv *Server) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, newAPIRequest(http.MethodGet, "/api/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	return rec.Body.Bytes()
}

// TestMetricsRailGolden freezes /api/metrics for a primary plus two residents, one of
// them unreachable. The unreachable row is Unknown (its own available and ready_known
// are false) while the other rows and the top-level primary view stay real.
func TestMetricsRailGolden(t *testing.T) {
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, metricsBody(t, railServer(t, railUnits)), "", "  "); err != nil {
		t.Fatal(err)
	}
	got := pretty.Bytes()
	path := filepath.Join("testdata", "metrics-rail.golden.json")
	if *update {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden: %v (run with -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("/api/metrics drifted from %s:\n got:\n%s\nwant:\n%s", path, got, want)
	}
}

// TestMetricsRailUnreachableRowDoesNotTakeThePanel pins the degradation rule: one
// failed scrape makes that row Unknown and leaves every other row, and the primary's
// own top-level reading, as measured.
func TestMetricsRailUnreachableRowDoesNotTakeThePanel(t *testing.T) {
	var v metricsView
	if err := json.Unmarshal(metricsBody(t, railServer(t, railUnits)), &v); err != nil {
		t.Fatal(err)
	}
	if !v.Available || v.GenTokensPerSec != 31 {
		t.Errorf("top-level view = %+v, want the primary's own reading", v)
	}
	if len(v.Models) != 3 {
		t.Fatalf("models = %d rows, want 3", len(v.Models))
	}
	byModel := map[string]modelRow{}
	for _, r := range v.Models {
		byModel[r.Model] = r
	}
	if r := byModel["phi-5-mini"]; r.Available || r.ReadyKnown || r.ActivityKnown || r.SlotsKnown || r.Generating {
		t.Errorf("unreachable row = %+v, want every measured flag false", r)
	}
	if r := byModel["gemma-4-12b"]; !r.Available || !r.Generating || r.ActiveSlots != 1 || r.GenTokensPerSec != 52.25 {
		t.Errorf("generating resident row = %+v, want its own live reading", r)
	}
	if r := byModel["qwen3.6-35b-a3b"]; !r.Primary || !r.Available || r.Generating || r.GenTokensPerSec != 31 {
		t.Errorf("primary row = %+v, want the reading handleMetrics already scraped", r)
	}
}

// TestMetricsRailDraftAcceptance pins the per-row draft acceptance: each unit reports
// its own counters' ratio, a unit whose scrape failed is Unknown, and a unit with no
// speculation counters (off) is Unknown on its row and at the top level, never 0.
func TestMetricsRailDraftAcceptance(t *testing.T) {
	var v metricsView
	if err := json.Unmarshal(metricsBody(t, railServer(t, railUnits)), &v); err != nil {
		t.Fatal(err)
	}
	if !v.DraftAcceptanceKnown || v.DraftAcceptance != 184.0/1046.0 {
		t.Errorf("top-level draft acceptance = %v known=%v, want the primary's 184/1046", v.DraftAcceptance, v.DraftAcceptanceKnown)
	}
	byModel := map[string]modelRow{}
	for _, r := range v.Models {
		byModel[r.Model] = r
	}
	if r := byModel["gemma-4-12b"]; !r.DraftAcceptanceKnown || r.DraftAcceptance != 0.8 {
		t.Errorf("resident row draft acceptance = %v known=%v, want its own 240/300", r.DraftAcceptance, r.DraftAcceptanceKnown)
	}
	if r := byModel["phi-5-mini"]; r.DraftAcceptanceKnown || r.DraftAcceptance != 0 {
		t.Errorf("unreachable row draft acceptance = %v known=%v, want Unknown", r.DraftAcceptance, r.DraftAcceptanceKnown)
	}

	off := railServer(t, railUnits)
	off.scrapeMetrics = func() (metrics.PerfSnapshot, bool) {
		return metrics.PerfSnapshot{GenTokensPerSec: 31}, true // speculation off: no counters
	}
	var o metricsView
	if err := json.Unmarshal(metricsBody(t, off), &o); err != nil {
		t.Fatal(err)
	}
	if o.DraftAcceptanceKnown || o.Models[0].DraftAcceptanceKnown {
		t.Errorf("a primary without speculation counters read as known: top=%v row=%v", o.DraftAcceptanceKnown, o.Models[0].DraftAcceptanceKnown)
	}
}

// TestMetricsRailPrimaryIsScrapedOnce guards the cost: the primary's /metrics and
// /slots are read once per poll and feed both the top-level view and its rail row.
func TestMetricsRailPrimaryIsScrapedOnce(t *testing.T) {
	cfg := metricsConfig(t)
	var perf, slots int
	cfg.Metrics = func() (metrics.PerfSnapshot, bool) { perf++; return metrics.PerfSnapshot{}, true }
	cfg.Slots = func() ([]metrics.Slot, bool) { slots++; return nil, true }
	cfg.Units = func() []Unit {
		return []Unit{{
			Model: "m", Primary: true,
			Metrics: func() (metrics.PerfSnapshot, bool) { perf += 100; return metrics.PerfSnapshot{}, true },
			Slots:   func() ([]metrics.Slot, bool) { slots += 100; return nil, true },
		}}
	}
	metricsBody(t, mustNewServer(t, cfg))
	if perf != 1 || slots != 1 {
		t.Errorf("primary scraped /metrics %d and /slots %d times, want 1 each", perf, slots)
	}
}

// TestMetricsWithoutUnitsHasAnEmptyRail keeps models a JSON array, never null, so a
// client can iterate it, and bumps the schema so it can tell the rail exists.
func TestMetricsWithoutUnitsHasAnEmptyRail(t *testing.T) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(metricsBody(t, mustNewServer(t, metricsConfig(t))), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["models"]) != "[]" {
		t.Errorf("models = %s, want []", raw["models"])
	}
	if string(raw["schema"]) != "3" {
		t.Errorf("schema = %s, want 3", raw["schema"])
	}
}

// TestMetricsRailRowState covers the unit-state edge: a unit systemd says is down is
// reported as such even though nothing answers on its port, and an unreadable state
// is "unknown", never a confident "active".
func TestMetricsRailRowState(t *testing.T) {
	units := func() []Unit {
		return []Unit{
			{Model: "a", State: func() string { return "inactive" }, Health: func() (int, bool) { return 0, false }},
			{Model: "b", Health: func() (int, bool) { return http.StatusServiceUnavailable, true }},
		}
	}
	var v metricsView
	if err := json.Unmarshal(metricsBody(t, railServer(t, units)), &v); err != nil {
		t.Fatal(err)
	}
	a, b := v.Models[0], v.Models[1]
	if a.State != "inactive" || a.ReadyKnown {
		t.Errorf("stopped unit = %+v, want state inactive and readiness unknown", a)
	}
	if b.State != "unknown" || !b.ReadyKnown || b.Ready {
		t.Errorf("loading unit with no state seam = %+v, want state unknown, known, not ready", b)
	}
}
