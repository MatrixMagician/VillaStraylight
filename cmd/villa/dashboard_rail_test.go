package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// serverPort is the loopback port an httptest server listens on.
func serverPort(t *testing.T, s *httptest.Server) int {
	t.Helper()
	_, p, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// closedPort is a loopback port nothing listens on.
func closedPort(t *testing.T) int {
	t.Helper()
	s := httptest.NewServer(http.NotFoundHandler())
	p := serverPort(t, s)
	s.Close()
	return p
}

// TestRailUnitsListThePrimaryThenEveryResident pins the rail's membership and order:
// the served model first, then each configured slot, each on its own unit name.
func TestRailUnitsListThePrimaryThenEveryResident(t *testing.T) {
	cfg := config.VillaConfig{
		Model: "qwen3.6-35b-a3b", Ctx: 32768,
		Resident: []config.ResidentModel{
			{Model: "gemma-4-12b", Ctx: 16384, Port: 18081},
			{Model: "phi-5-mini", Port: 18082},
		},
	}
	d := railDeps{
		state: func(service string) string { return "active:" + service },
		size: func(model string, ctx int) (uint64, bool) {
			if model == "phi-5-mini" {
				return 0, false
			}
			return uint64(ctx), true
		},
	}
	units := railUnits(cfg, d)
	if len(units) != 3 {
		t.Fatalf("rail has %d units, want 3", len(units))
	}
	want := []struct {
		model, unit string
		primary     bool
		foot        uint64
		known       bool
	}{
		{"qwen3.6-35b-a3b", "villa-llama.service", true, 32768, true},
		{"gemma-4-12b", "villa-llama-gemma-4-12b.service", false, 16384, true},
		{"phi-5-mini", "villa-llama-phi-5-mini.service", false, 0, false},
	}
	for i, w := range want {
		u := units[i]
		if u.Model != w.model || u.Unit != w.unit || u.Primary != w.primary || u.FootprintBytes != w.foot || u.FootprintKnown != w.known {
			t.Errorf("unit %d = {%s %s primary=%v %d known=%v}, want %+v", i, u.Model, u.Unit, u.Primary, u.FootprintBytes, u.FootprintKnown, w)
		}
		if got := u.State(); got != "active:"+w.unit {
			t.Errorf("unit %d state = %q, want the state of %s", i, got, w.unit)
		}
	}
}

// TestRailResidentReadsGoThroughItsOwnKeyedClient pins ADR-0014 for the rail: a resident
// slot's /health, /metrics and /slots go to that slot's own port with the inference
// key, and a slot nothing answers on reads Unknown on every seam.
func TestRailResidentReadsGoThroughItsOwnKeyedClient(t *testing.T) {
	var mu sync.Mutex
	hit := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hit[r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
		case "/metrics":
			_, _ = w.Write([]byte("llamacpp:predicted_tokens_seconds 42\nllamacpp:spec_decode_num_draft_tokens_total 100\nllamacpp:spec_decode_num_accepted_tokens_total 25\n"))
		case "/slots":
			_, _ = w.Write([]byte(`[{"id":0,"n_ctx":4096,"is_processing":true,"next_token":{"n_decoded":3,"n_remain":-1}}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.VillaConfig{
		Model: "primary", InferenceSecret: "sekret",
		Resident: []config.ResidentModel{
			{Model: "up", Port: serverPort(t, srv)},
			{Model: "down", Port: closedPort(t)},
		},
	}
	d := railDeps{state: func(string) string { return "active" }, size: func(string, int) (uint64, bool) { return 0, false }, ctx: t.Context()}
	units := railUnits(cfg, d)

	up := units[1]
	if code, ok := up.Health(); !ok || code != http.StatusOK {
		t.Errorf("up.Health = %d, %v, want 200, true", code, ok)
	}
	snap, ok := up.Metrics()
	if !ok || snap.GenTokensPerSec != 42 {
		t.Errorf("up.Metrics = %+v, %v, want gen 42", snap, ok)
	}
	if rate, known := snap.AcceptanceRate(); !known || rate != 0.25 {
		t.Errorf("up draft acceptance = %v known=%v, want 0.25 from its own counters", rate, known)
	}
	if slots, ok := up.Slots(); !ok || len(slots) != 1 || !slots[0].IsProcessing {
		t.Errorf("up.Slots = %+v, %v, want one processing slot", slots, ok)
	}
	mu.Lock()
	for _, path := range []string{"/metrics", "/slots"} {
		if hit[path] != "Bearer sekret" {
			t.Errorf("GET %s carried %q, want the inference key", path, hit[path])
		}
	}
	mu.Unlock()

	down := units[2]
	if _, ok := down.Health(); ok {
		t.Error("down.Health ok on a closed port, want Unknown")
	}
	if _, ok := down.Metrics(); ok {
		t.Error("down.Metrics ok on a closed port, want Unknown")
	}
	if _, ok := down.Slots(); ok {
		t.Error("down.Slots ok on a closed port, want Unknown")
	}
}

// TestRailFootprintsAreSizedOncePerWindow guards the cost: sizing probes the host, so
// the poll must not repeat it for a model it sized a moment ago.
func TestRailFootprintsAreSizedOncePerWindow(t *testing.T) {
	calls := 0
	clock := time.Unix(1_000_000, 0)
	c := &footprintCache{
		size: func(model string, ctx int) (uint64, bool) { calls++; return 7, true },
		now:  func() time.Time { return clock },
	}
	for range 3 {
		if n, ok := c.bytes("m", 1); n != 7 || !ok {
			t.Fatalf("bytes = %d, %v, want 7, true", n, ok)
		}
	}
	if calls != 1 {
		t.Errorf("sized %d times inside the window, want 1", calls)
	}
	clock = clock.Add(footprintTTL)
	c.bytes("m", 1)
	if calls != 2 {
		t.Errorf("sized %d times after the window, want 2", calls)
	}
	c.bytes("m", 2)
	if calls != 3 {
		t.Errorf("a different ctx must be sized on its own, calls = %d, want 3", calls)
	}
}
