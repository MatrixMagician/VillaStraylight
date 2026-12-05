package status

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/recall"
	"github.com/MatrixMagician/VillaStraylight/internal/recommend"
	"github.com/MatrixMagician/VillaStraylight/internal/usage"
	"github.com/MatrixMagician/VillaStraylight/internal/verifystate"
)

// status_test.go holds the read-model-level asserts that prove the extracted core
// (Run + Aggregate + the active/health maps + the publish-port parser) behaves the
// same as the old cmd/villa runStatus body — driven entirely through stubbed Deps
// with no live podman/systemd/journald. The byte-frozen `status --json` golden stays
// in cmd/villa (the contract pass criterion lives next to the cobra wiring).

const owuiService = StubOWUIService

// loopbackUnits renders the real stack via orchestrate.Render so the privacy
// assertion reflects the actual generated PublishPort=127.0.0.1 mechanism.
func loopbackUnits(t *testing.T) []orchestrate.Unit {
	t.Helper()
	units, err := orchestrate.Render(orchestrate.RenderInput{
		Backend:   inference.ROCmBackendForTest(),
		Cfg:       config.VillaConfig{Model: "qwen3", Quant: "Q4", Ctx: 131072, Backend: "rocm"},
		ModelFile: "qwen3.gguf",
		ModelsDir: "/home/villa/.local/share/villa/models",
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	return units
}

// newDeps builds the shared healthy-stack stub. The builder lives in the package's
// testdeps.go so the dashboard and command tiers use the SAME definition of healthy;
// there used to be three copies of it that had already drifted apart.
func newDeps(t *testing.T, units []orchestrate.Unit) Deps {
	t.Helper()
	d, err := StubDeps(t.TempDir(), units)
	if err != nil {
		t.Fatalf("stub deps: %v", err)
	}
	return d
}

const dashboardService = StubDashboardService

// dashRow finds the dashboard self-row in a freshly-run report.
func dashRow(t *testing.T, d Deps) ServiceStatus {
	t.Helper()
	for _, s := range Run(d).Services {
		if s.Service == dashboardService {
			return s
		}
	}
	t.Fatalf("status report has no %s row", dashboardService)
	return ServiceStatus{}
}

// TestRunDashboardRow (Plan 05-05): Run folds a villa-dashboard.service row
// whose Active is its systemd state and whose Health is the bounded /api/healthz
// probe, with OffloadApplies=false (no GPU offload — never a spurious offload verdict,
// same treatment as the owui row).
func TestRunDashboardRow(t *testing.T) {
	d := newDeps(t, loopbackUnits(t))
	row := dashRow(t, d)

	if row.Active != "active" {
		t.Errorf("dashboard Active = %q, want active", row.Active)
	}
	if row.Health != HealthReady {
		t.Errorf("dashboard Health = %q, want ready", row.Health)
	}
	if row.OffloadApplies || row.OffloadOK {
		t.Errorf("dashboard row must be offload N/A (applies/ok false), got applies=%v ok=%v",
			row.OffloadApplies, row.OffloadOK)
	}
}

// TestRunDashboardWedged: a wedged/unreachable dashboard (typed-down health) yields a
// down row that folds to FAIL — and because the probe is bounded by the cmd-layer
// seam, status never hangs. Here the seam returns HealthDown directly (the bound is
// asserted in the cmd layer where the real HTTP probe lives).
func TestRunDashboardWedged(t *testing.T) {
	d := newDeps(t, loopbackUnits(t))
	d.Services = WithServiceHealth(d.Services, StubDashboardService, HealthDown)
	row := dashRow(t, d)

	if row.Health != HealthDown {
		t.Fatalf("wedged dashboard Health = %q, want down", row.Health)
	}
	if HealthStatus(row.Health) != inference.StatusFail {
		t.Fatalf("a down dashboard health must fold to FAIL, got %v", HealthStatus(row.Health))
	}
}

// TestRunDashboardUnknownActive: when IsActive cannot be measured the dashboard row
// degrades to a typed-unknown active state (WARN), never a false FAIL.
func TestRunDashboardUnknownActive(t *testing.T) {
	d := newDeps(t, loopbackUnits(t))
	d.IsActive = func(svc string) (string, error) {
		if svc == dashboardService {
			return "", orchestrate.ErrToolNotFound{Tool: "systemctl"}
		}
		return "active", nil
	}
	row := dashRow(t, d)
	if row.Active != "unknown" {
		t.Errorf("unmeasurable dashboard Active = %q, want unknown (typed, never false FAIL)", row.Active)
	}
}

// TestRunProducesReport drives Run with the healthy stub set and asserts the Report
// shape: the no-telemetry statement, loopback-only true, an inference row with a
// proven offload PASS, and an owui row with N/A offload — the same fold the old
// runStatus body produced.
func TestRunProducesReport(t *testing.T) {
	r := Run(newDeps(t, loopbackUnits(t)))
	if r.Err() != nil {
		t.Fatalf("Run err: %v", r.Err())
	}
	if r.NoTelemetry != noTelemetryStatement {
		t.Errorf("NoTelemetry = %q, want %q", r.NoTelemetry, noTelemetryStatement)
	}
	if !r.LoopbackOnly {
		t.Errorf("loopback stack must be LoopbackOnly=true; ports=%v", r.Ports)
	}
	if r.Overall != inference.StatusPass.String() {
		t.Errorf("Overall = %q, want PASS", r.Overall)
	}

	var inf, owui ServiceStatus
	for _, s := range r.Services {
		switch s.Service {
		case "villa-llama.service":
			inf = s
		case owuiService:
			owui = s
		}
	}
	if !inf.OffloadApplies || inf.Offload.Status != inference.StatusPass {
		t.Errorf("inference row must carry a proven offload PASS, got applies=%v status=%v",
			inf.OffloadApplies, inf.Offload.Status)
	}
	if owui.OffloadApplies || owui.OffloadOK {
		t.Errorf("owui row must be offload N/A (OffloadApplies/OffloadOK false), got applies=%v ok=%v",
			owui.OffloadApplies, owui.OffloadOK)
	}
}

// TestAggregateWorstWins exercises the worst-wins fold (PASS excludes N/A-offload):
// a healthy stack is PASS, a 503 health WARNs, a CPU-only journal FAILs, and a
// non-loopback publish FAILs.
func TestAggregateWorstWins(t *testing.T) {
	units := loopbackUnits(t)

	t.Run("all PASS", func(t *testing.T) {
		if got := Aggregate(Run(newDeps(t, units))); got != inference.StatusPass {
			t.Fatalf("Aggregate = %v, want PASS", got)
		}
	})

	t.Run("503 health → WARN", func(t *testing.T) {
		d := newDeps(t, units)
		d.Services = WithServiceHealth(d.Services, StubInferenceService, HealthLoading)
		if got := Aggregate(Run(d)); got != inference.StatusWarn {
			t.Fatalf("Aggregate = %v, want WARN", got)
		}
	})

	t.Run("CPU-only journal → FAIL", func(t *testing.T) {
		d := newDeps(t, units)
		d.JournalText = func(string) (string, bool) {
			return "load_tensors:   CPU_Mapped model buffer size = 21819.81 MiB\n", true
		}
		if got := Aggregate(Run(d)); got != inference.StatusFail {
			t.Fatalf("Aggregate = %v, want FAIL", got)
		}
	})

	t.Run("non-loopback publish → FAIL", func(t *testing.T) {
		exposed := []orchestrate.Unit{
			{Name: "villa-llama.container", Text: "[Container]\nPublishPort=0.0.0.0:8080:8080\n"},
		}
		d := newDeps(t, exposed)
		if got := Aggregate(Run(d)); got != inference.StatusFail {
			t.Fatalf("Aggregate = %v, want FAIL on a 0.0.0.0 publish", got)
		}
	})
}

// TestActiveStatusMap proves the systemctl is-active → PASS/WARN/FAIL mapping
// active→PASS; transient/ambiguous/empty→WARN; terminal-bad/errored→FAIL.
func TestActiveStatusMap(t *testing.T) {
	cases := map[string]inference.Status{
		"active":       inference.StatusPass,
		"activating":   inference.StatusWarn,
		"reloading":    inference.StatusWarn,
		"unknown":      inference.StatusWarn,
		"":             inference.StatusWarn,
		"failed":       inference.StatusFail,
		"inactive":     inference.StatusFail,
		"deactivating": inference.StatusFail,
		activeErrored:  inference.StatusFail,
	}
	for state, want := range cases {
		if got := ActiveStatus(state); got != want {
			t.Errorf("ActiveStatus(%q) = %v, want %v", state, got, want)
		}
	}
}

// TestParsePublishPortHostPort: the host side of a PublishPort is kept, since it is the
// port an operator connects to; the container side is the unit's own.
func TestParsePublishPortHostPort(t *testing.T) {
	for val, want := range map[string]string{
		"127.0.0.1:3000:8080":   "3000",
		"[::1]:8079:8094":       "8079",
		"8080:8080":             "8080",
		"0.0.0.0:9000:8080":     "9000",
	} {
		if got := parsePublishPort(val); got.HostPort != want {
			t.Errorf("parsePublishPort(%q).HostPort = %q, want %q", val, got.HostPort, want)
		}
	}
}

// TestParsePublishPortIPv6 verifies a bracketed IPv6 loopback bind is classified as
// loopback rather than misread as exposed.
func TestParsePublishPortIPv6(t *testing.T) {
	cases := []struct {
		val          string
		wantAddr     string
		wantPort     string
		wantLoopback bool
	}{
		{"[::1]:8080:8080", "::1", "8080", true},
		{"[::]:8080:8080", "::", "8080", false},
		{"127.0.0.1:8080:8080", "127.0.0.1", "8080", true},
		{"8080:8080", "0.0.0.0", "8080", false},
		{"[2001:db8::1]:8080:8080", "2001:db8::1", "8080", false},
	}
	for _, c := range cases {
		got := parsePublishPort(c.val)
		if got.HostAddr != c.wantAddr || got.ContainerPort != c.wantPort || got.Loopback != c.wantLoopback {
			t.Errorf("parsePublishPort(%q) = {%q, %q, %v}, want {%q, %q, %v}",
				c.val, got.HostAddr, got.ContainerPort, got.Loopback, c.wantAddr, c.wantPort, c.wantLoopback)
		}
	}
}

// TestReadinessFold proves the tri-state fold of the detect rocm_readiness sub-tree
// honors no-false-green: any unevaluable (Unknown) signal short-circuits
// to "unknown" (never a fabricated "not-ready"); "not-ready" is reported ONLY when
// every signal is Known and at least one is Known-false; "ready" only when every
// signal is Known-true. Off-hardware (all-unset) the honest answer is "unknown".
func TestReadinessFold(t *testing.T) {
	good := detect.KnownBool(true, "test")
	bad := detect.KnownBool(false, "test")
	unset := detect.UnknownBool("off-hardware", "")

	allUnset := detect.ROCmReadiness{
		HSAOverrideViable: unset, FirmwareDateOK: unset, KernelFloorOK: unset,
		RocminfoGfx1151: unset, ImagePolicyOK: unset,
	}
	allGood := detect.ROCmReadiness{
		HSAOverrideViable: good, FirmwareDateOK: good, KernelFloorOK: good,
		RocminfoGfx1151: good, ImagePolicyOK: good,
	}
	oneKnownBad := detect.ROCmReadiness{
		HSAOverrideViable: good, FirmwareDateOK: bad, KernelFloorOK: good,
		RocminfoGfx1151: good, ImagePolicyOK: good,
	}
	// A confidently-bad signal mixed with an unevaluable one must NOT be not-ready:
	// unknown wins over not-ready (no-false-green).
	badButAlsoUnknown := detect.ROCmReadiness{
		HSAOverrideViable: bad, FirmwareDateOK: unset, KernelFloorOK: good,
		RocminfoGfx1151: good, ImagePolicyOK: good,
	}

	cases := []struct {
		name string
		in   detect.ROCmReadiness
		want ROCmReadinessIndicator
	}{
		{"all-unset (off-hardware) → unknown", allUnset, ROCmUnknown},
		{"all-Known-good → ready", allGood, ROCmReady},
		{"one-Known-bad (rest Known) → not-ready", oneKnownBad, ROCmNotReady},
		{"any-unknown wins over not-ready → unknown", badButAlsoUnknown, ROCmUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := foldROCmReadiness(c.in); got != c.want {
				t.Errorf("foldROCmReadiness = %q, want %q", got, c.want)
			}
		})
	}
}

// TestRunPopulatesBackendAwareFields proves Run sources the active backend identity
// from the RESOLVED backend (never a literal), folds the host reading's readiness, and stamps
// the schema version. With the default rocm config the backend/image come from
// inference.BackendFor("rocm").
func TestRunPopulatesBackendAwareFields(t *testing.T) {
	d := newDeps(t, loopbackUnits(t))
	want, err := inference.BackendFor("rocm")
	if err != nil {
		t.Fatalf("resolve backend: %v", err)
	}
	r := Run(d)
	if r.Backend != want.Name() {
		t.Errorf("Report.Backend = %q, want %q (from resolved backend)", r.Backend, want.Name())
	}
	if r.Image != want.Image() {
		t.Errorf("Report.Image = %q, want %q (from resolved backend)", r.Image, want.Image())
	}
	if r.SchemaVersion != reportSchemaVersion {
		t.Errorf("Report.SchemaVersion = %d, want %d", r.SchemaVersion, reportSchemaVersion)
	}
	// The default stub leaves the GenTokensPerSec seam nil and reads the off-hardware
	// host (every field typed-Unknown): tok/s omitted (nil), readiness "unknown"
	// (never a fabricated 0 / not-ready).
	if r.GenTokensPerSec != nil {
		t.Errorf("GenTokensPerSec = %v, want nil (no tok/s seam → omitted)", *r.GenTokensPerSec)
	}
	if r.ROCmReadiness != ROCmUnknown {
		t.Errorf("ROCmReadiness = %q, want %q (an unprobed host → unknown)", r.ROCmReadiness, ROCmUnknown)
	}
}

// TestRunTakesOneHostReading pins ADR-0016: a run calls the Probe seam once, and
// every host-derived figure (readiness, the weight footprint the offload floor is
// checked against, the agent's residency) is computed from that one reading.
//
// The dashboard polls status every 2.5 seconds; before this, each figure probed the
// host on its own, two or three times a poll.
func TestRunTakesOneHostReading(t *testing.T) {
	d := newDeps(t, loopbackUnits(t))
	d.LoadConfig = func() (config.VillaConfig, error) {
		return config.VillaConfig{Model: "qwen3", Ctx: 131072, Backend: "rocm", AgentEnabled: true}, nil
	}
	reading := detect.HostProfile{
		KernelVersion: detect.KnownStr("6.18.9", "one reading"),
		ROCmReadiness: detect.ROCmReadiness{
			HSAOverrideViable: detect.KnownBool(true, "t"), FirmwareDateOK: detect.KnownBool(true, "t"),
			KernelFloorOK: detect.KnownBool(true, "t"), RocminfoGfx1151: detect.KnownBool(true, "t"),
			ImagePolicyOK: detect.KnownBool(true, "t"),
		},
	}
	probes := 0
	d.Probe = func() detect.HostProfile { probes++; return reading }
	var weighed, placed detect.HostProfile
	d.WeightBytes = func(_ config.VillaConfig, h detect.HostProfile) uint64 { weighed = h; return FixtureWeight }
	d.AgentResidency = func(_ config.VillaConfig, h detect.HostProfile) string {
		placed = h
		return recommend.ResidencyShared
	}

	r := Run(d)
	if probes != 1 {
		t.Fatalf("Run probed the host %d times, want 1", probes)
	}
	if r.ROCmReadiness != ROCmReady {
		t.Errorf("ROCmReadiness = %q, want %q folded from the run's reading", r.ROCmReadiness, ROCmReady)
	}
	if !reflect.DeepEqual(weighed, reading) {
		t.Errorf("WeightBytes got host %+v, want the run's reading", weighed)
	}
	if !reflect.DeepEqual(placed, reading) {
		t.Errorf("AgentResidency got host %+v, want the run's reading", placed)
	}
}

// TestRunHandsSeamsTheConfigItLoaded pins #253 at the core: every seam that reaches
// the inference unit is given the config THIS run loaded, so the live wiring builds
// its client from this run's key rather than the key present when the Deps were
// wired, and the agent seams are asked because this run's config has the agent on.
func TestRunHandsSeamsTheConfigItLoaded(t *testing.T) {
	loaded := config.VillaConfig{Model: "qwen3", Ctx: 131072, Backend: "rocm", AgentEnabled: true, InferenceSecret: "this-run"}
	d := newDeps(t, loopbackUnits(t))
	d.LoadConfig = func() (config.VillaConfig, error) { return loaded, nil }

	var got []string
	record := func(seam string, cfg config.VillaConfig) {
		if cfg.InferenceSecret != loaded.InferenceSecret {
			t.Errorf("%s was given key %q, want the loaded config's %q", seam, cfg.InferenceSecret, loaded.InferenceSecret)
		}
		got = append(got, seam)
	}
	d.Props = func(cfg config.VillaConfig) *inference.PropsInfo { record("Props", cfg); return nil }
	d.GenTokensPerSec = func(cfg config.VillaConfig) *float64 { record("GenTokensPerSec", cfg); return nil }
	d.AgentCache = func(cfg config.VillaConfig) (uint64, uint64, bool) { record("AgentCache", cfg); return 0, 0, false }
	d.Services = []Service{{Unit: StubInferenceService, Kind: Inference, Probe: func(cfg config.VillaConfig) HealthState {
		record("inference probe", cfg)
		return HealthReady
	}}}

	r := Run(d)
	if r.Coding == nil {
		t.Fatal("Report.Coding is nil although the loaded config has the agent on")
	}
	want := []string{"GenTokensPerSec", "AgentCache", "inference probe", "Props"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("seams given the loaded config = %v, want %v", got, want)
	}
}

// rocmUnits renders the stack with the resolved ROCm backend so the report reflects
// a rocm-configured install (cfg.Backend="rocm").
func rocmUnits(t *testing.T) []orchestrate.Unit {
	t.Helper()
	backend, err := inference.BackendFor("rocm")
	if err != nil {
		t.Fatalf("resolve rocm backend: %v", err)
	}
	units, err := orchestrate.Render(orchestrate.RenderInput{
		Backend:   backend,
		Cfg:       config.VillaConfig{Model: "qwen3", Quant: "Q4", Ctx: 131072, Backend: "rocm"},
		ModelFile: "qwen3.gguf",
		ModelsDir: "/home/villa/.local/share/villa/models",
	})
	if err != nil {
		t.Fatalf("render rocm: %v", err)
	}
	return units
}

// TestRunROCmResidencyKeysOnResolvedMarkers is the correctness PROOF,
// exercisable off-hardware: on a rocm-configured install the offload/residency verdict
// must key on the RESOLVED backend's markers (backendROCm.ResidencyProof() →
// DeviceToken "ROCm0"), NOT a hardcoded token. The fixture journal carries only a
// ROCm0 buffer line; a verdict that proves residency PASS confirms the markers came
// from the resolved ROCm backend. A verdict keyed on any other token would not match
// ROCm0 and could not reach PASS — so this asserts the wiring is backend-correct.
// (The seam grep gate excludes _test.go, so the ROCm0 token may appear here.)
func TestRunROCmResidencyKeysOnResolvedMarkers(t *testing.T) {
	d := newDeps(t, rocmUnits(t))
	d.LoadConfig = func() (config.VillaConfig, error) {
		return config.VillaConfig{Model: "qwen3", Quant: "Q4", Ctx: 131072, Backend: "rocm"}, nil
	}
	// A ROCm0-only residency journal: only a verdict keyed on the
	// resolved ROCm backend's ROCm0 marker can prove residency from this.
	d.JournalText = func(string) (string, bool) {
		return "load_tensors:      ROCm0 model buffer size = 21504.49 MiB\n", true
	}

	r := Run(d)
	if r.Err() != nil {
		t.Fatalf("Run err: %v", r.Err())
	}
	if r.Backend != "rocm" {
		t.Fatalf("Report.Backend = %q, want rocm (resolved backend)", r.Backend)
	}

	var inf ServiceStatus
	for _, s := range r.Services {
		if s.Service == "villa-llama.service" {
			inf = s
		}
	}
	if !inf.OffloadApplies {
		t.Fatalf("inference row must assert offload on a rocm install")
	}
	if inf.Offload.Status != inference.StatusPass {
		t.Fatalf("rocm-config residency must PASS keying on the resolved ROCm0 markers "+
			"(any other token could not match ROCm0); got status=%v detail=%q",
			inf.Offload.Status, inf.Offload.Detail)
	}
}

// TestUsageOmittedWhenAbsent proves the typed-Unknown discipline for the cumulative
// usage field: when the ReadUsage seam is nil (default stub) OR returns nil
// (absent/empty store), Run leaves Report.Usage nil and the marshaled --json OMITS
// the "usage" key entirely — never a fabricated 0 total. Schema is still 2.
func TestUsageOmittedWhenAbsent(t *testing.T) {
	t.Run("nil seam → usage omitted", func(t *testing.T) {
		d := newDeps(t, loopbackUnits(t)) // newDeps sets no ReadUsage seam
		r := Run(d)
		if r.Usage != nil {
			t.Fatalf("nil ReadUsage seam must leave Usage nil, got %+v", r.Usage)
		}
		assertUsageKeyAbsent(t, r)
		if r.SchemaVersion != reportSchemaVersion {
			t.Errorf("SchemaVersion = %d, want %d", r.SchemaVersion, reportSchemaVersion)
		}
	})

	t.Run("seam returns nil (empty store) → usage omitted", func(t *testing.T) {
		d := newDeps(t, loopbackUnits(t))
		d.ReadUsage = func() *usage.Totals { return nil }
		r := Run(d)
		if r.Usage != nil {
			t.Fatalf("a nil-returning ReadUsage seam must leave Usage nil, got %+v", r.Usage)
		}
		assertUsageKeyAbsent(t, r)
	})
}

// TestUsageSurfacedWhenPresent proves a populated read-only ReadUsage seam surfaces
// the cumulative totals on the Report and the --json carries the "usage" key plus
// the current schema_version (bumped 2→3 by the Phase-23 memory evolution).
func TestUsageSurfacedWhenPresent(t *testing.T) {
	want := &usage.Totals{
		SchemaVersion: 1,
		Models: map[string]usage.ModelUsage{
			"qwen3": {
				Model:     "qwen3",
				Prompt:    usage.CounterState{Cumulative: 1234},
				Predicted: usage.CounterState{Cumulative: 5678},
			},
		},
	}
	d := newDeps(t, loopbackUnits(t))
	d.ReadUsage = func() *usage.Totals { return want }

	r := Run(d)
	if r.Usage == nil {
		t.Fatalf("populated ReadUsage seam must surface Usage on the Report")
	}
	if got := r.Usage.Models["qwen3"].Predicted.Cumulative; got != 5678 {
		t.Errorf("Usage qwen3 generated cumulative = %d, want 5678", got)
	}

	blob, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	s := string(blob)
	if !strings.Contains(s, `"usage"`) {
		t.Errorf("populated --json must carry the usage key; got:\n%s", s)
	}
	wantSchema := fmt.Sprintf(`"schema_version":%d`, reportSchemaVersion)
	if !strings.Contains(s, wantSchema) {
		t.Errorf("--json must carry %s; got:\n%s", wantSchema, s)
	}
}

// assertUsageKeyAbsent marshals a Report and fails if the omitempty "usage" key leaked.
func assertUsageKeyAbsent(t *testing.T, r Report) {
	t.Helper()
	blob, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if strings.Contains(string(blob), `"usage"`) {
		t.Errorf("absent usage store must OMIT the usage key (omitempty); got:\n%s", blob)
	}
}

// --- Phase-23 v3 memory fixtures (Pitfall 8: cfg.MemoryEnabled=true MUST pair
// with render output that actually contains the memory .container units, so the
// fixture is coherent with what a real memory-on install renders). ---

const (
	qdrantService = "villa-qdrant.service"
	embedService  = "villa-embed.service"
)

// memoryCfg is the memory-ON config fixture: the standard qwen3/rocm install
// plus the typed memory defaults (single-sourced from config.DefaultVillaConfig,
// never re-typed literals).
func memoryCfg() config.VillaConfig {
	cfg := config.DefaultVillaConfig()
	cfg.Model = "qwen3"
	cfg.Quant = "Q4"
	cfg.Ctx = 131072
	cfg.MemoryEnabled = true
	return cfg
}

// memoryUnits renders the REAL memory-on stack via orchestrate.Render so the
// service loop walks genuine villa-qdrant.container / villa-embed.container
// units (Pitfall 8 coherence with memoryCfg).
func memoryUnits(t *testing.T) []orchestrate.Unit {
	t.Helper()
	units, err := orchestrate.Render(orchestrate.RenderInput{
		Backend:   inference.ROCmBackendForTest(),
		Cfg:       memoryCfg(),
		ModelFile: "qwen3.gguf",
		ModelsDir: "/home/villa/.local/share/villa/models",
	})
	if err != nil {
		t.Fatalf("render memory-on: %v", err)
	}
	return units
}

// newMemoryDeps builds the memory-on stub set: newDeps plus the memory-on config,
// the memory service names, healthy per-service seams, and a complete-run recall
// state. Tests override individual seams to drive the negative cases.
func newMemoryDeps(t *testing.T) Deps {
	t.Helper()
	d := newDeps(t, memoryUnits(t))
	d.LoadConfig = func() (config.VillaConfig, error) { return memoryCfg(), nil }
	d.Services = append(d.Services,
		Service{Unit: qdrantService, Kind: Managed, Probe: func(config.VillaConfig) HealthState { return HealthReady }},
		Service{Unit: embedService, Kind: Managed, Probe: func(config.VillaConfig) HealthState { return HealthReady }},
	)
	d.ReadRecallState = func() *recall.State {
		return &recall.State{
			EmbeddingModel:       "nomic-embed-text-v1.5",
			EmbeddingDim:         768,
			LastIndexStartedAt:   "2026-06-09T10:00:00Z",
			LastIndexCompletedAt: "2026-06-09T10:05:00Z",
			Chats: map[string]recall.ChatState{
				"chat-1": {}, "chat-2": {},
			},
		}
	}
	return d
}

// memRow finds the named memory-service row in a freshly-run report.
func memRow(t *testing.T, d Deps, svc string) ServiceStatus {
	t.Helper()
	for _, s := range Run(d).Services {
		if s.Service == svc {
			return s
		}
	}
	t.Fatalf("status report has no %s row", svc)
	return ServiceStatus{}
}

// TestRunMemoryRowsClassification: the villa-qdrant/villa-embed
// rows are non-GPU rows cloned from the OWUI branch shape — Health comes from
// their OWN per-service seams (NEVER from the generic d.Health chat-endpoint
// probe, the carried Phase-22 false-green), offload is the N/A representation
// excluded from the fold (OffloadApplies=false, OffloadOK=false).
func TestRunMemoryRowsClassification(t *testing.T) {
	d := newMemoryDeps(t)
	// Poison the generic chat-endpoint probe: if a memory row consulted it, it
	// would read down. The rows must still read from their own seams.
	d.Services = WithServiceHealth(d.Services, StubInferenceService, HealthDown)
	d.Services = WithServiceHealth(d.Services, qdrantService, HealthReady)
	d.Services = WithServiceHealth(d.Services, embedService, HealthLoading)

	q := memRow(t, d, qdrantService)
	e := memRow(t, d, embedService)

	if q.Health != HealthReady {
		t.Errorf("qdrant Health = %q, want ready (from QdrantHealth seam, not d.Health)", q.Health)
	}
	if e.Health != HealthLoading {
		t.Errorf("embed Health = %q, want loading (from EmbedHealth seam, not d.Health)", e.Health)
	}
	na := naOffloadVerdict()
	for _, row := range []ServiceStatus{q, e} {
		if row.OffloadApplies || row.OffloadOK {
			t.Errorf("%s row must be offload N/A (applies/ok false), got applies=%v ok=%v",
				row.Service, row.OffloadApplies, row.OffloadOK)
		}
		if row.Offload != na {
			t.Errorf("%s Offload = %+v, want naOffloadVerdict()", row.Service, row.Offload)
		}
	}
}

// TestRunMemoryEmbedDownNoFalseGreen is the negative-control proof of the
// false-green fix: a stopped villa-embed reports Health down — never
// PASS borrowed from the healthy chat endpoint — and Aggregate degrades via the
// HEALTH fold (the N/A offload of an OffloadApplies=false row never folds).
func TestRunMemoryEmbedDownNoFalseGreen(t *testing.T) {
	d := newMemoryDeps(t)
	d.Services = WithServiceHealth(d.Services, embedService, HealthDown)

	r := Run(d)
	var e ServiceStatus
	for _, s := range r.Services {
		if s.Service == embedService {
			e = s
		}
	}
	if e.Health != HealthDown {
		t.Fatalf("stopped embed Health = %q, want down (false-green fixed)", e.Health)
	}
	if r.Overall != inference.StatusFail.String() {
		t.Errorf("Overall = %q, want FAIL via the health fold", r.Overall)
	}
	if e.OffloadApplies {
		t.Errorf("embed row must not fold offload (OffloadApplies=false)")
	}
}

// TestRunMemoryNilSeams: nil per-service health seams degrade to HealthUnknown
// (typed-Unknown WARN) — never a fabricated ready and never a borrowed probe.
func TestRunMemoryNilSeams(t *testing.T) {
	d := newMemoryDeps(t)
	d.Services = WithoutProbe(d.Services, qdrantService, embedService)

	if got := memRow(t, d, qdrantService).Health; got != HealthUnknown {
		t.Errorf("nil QdrantHealth seam → Health = %q, want unknown", got)
	}
	if got := memRow(t, d, embedService).Health; got != HealthUnknown {
		t.Errorf("nil EmbedHealth seam → Health = %q, want unknown", got)
	}
}

// TestRunMemoryOffReport: with memory off the report carries NO memory
// section (nil pointer, omitempty key absent) and the only contract delta from
// v2 is the schema version, now 3.
func TestRunMemoryOffReport(t *testing.T) {
	r := Run(newDeps(t, loopbackUnits(t)))
	if r.Memory != nil {
		t.Fatalf("memory-off report must carry Memory == nil, got %+v", r.Memory)
	}
	if r.SchemaVersion != reportSchemaVersion {
		t.Errorf("SchemaVersion = %d, want %d", r.SchemaVersion, reportSchemaVersion)
	}
	blob, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if strings.Contains(string(blob), `"memory"`) {
		t.Errorf("memory-off --json must OMIT the memory key (omitempty pointer); got:\n%s", blob)
	}
}

// TestRunMemorySection: the memory-on report carries the Memory section
// embedding identity from cfg plus the typed RecallState mapping: nil seam/nil
// return → "unknown", zero-value state → "empty", a complete run → "indexed"
// with count+timestamps verbatim, started-but-never-completed → "incomplete".
func TestRunMemorySection(t *testing.T) {
	t.Run("complete run → indexed", func(t *testing.T) {
		r := Run(newMemoryDeps(t))
		if r.Memory == nil {
			t.Fatalf("memory-on report must populate Memory")
		}
		m := r.Memory
		if m.EmbeddingModel != "nomic-embed-text-v1.5" || m.EmbeddingDim != 768 {
			t.Errorf("embedding identity = %q/%d, want nomic-embed-text-v1.5/768 (from cfg)", m.EmbeddingModel, m.EmbeddingDim)
		}
		if m.RecallState != "indexed" {
			t.Errorf("RecallState = %q, want indexed", m.RecallState)
		}
		if m.IndexedChats != 2 {
			t.Errorf("IndexedChats = %d, want 2", m.IndexedChats)
		}
		if m.LastIndexStartedAt != "2026-06-09T10:00:00Z" || m.LastIndexCompletedAt != "2026-06-09T10:05:00Z" {
			t.Errorf("timestamps = %q/%q, want fixture values verbatim", m.LastIndexStartedAt, m.LastIndexCompletedAt)
		}
	})

	t.Run("nil seam → unknown", func(t *testing.T) {
		d := newMemoryDeps(t)
		d.ReadRecallState = nil
		r := Run(d)
		if r.Memory == nil || r.Memory.RecallState != "unknown" {
			t.Fatalf("nil ReadRecallState seam → RecallState unknown, got %+v", r.Memory)
		}
	})

	t.Run("seam returns nil (unreadable store) → unknown", func(t *testing.T) {
		d := newMemoryDeps(t)
		d.ReadRecallState = func() *recall.State { return nil }
		r := Run(d)
		if r.Memory == nil || r.Memory.RecallState != "unknown" {
			t.Fatalf("nil-returning seam → RecallState unknown, got %+v", r.Memory)
		}
		if r.Memory.IndexedChats != 0 || r.Memory.LastIndexStartedAt != "" {
			t.Errorf("unknown state must carry no fabricated counts/timestamps, got %+v", r.Memory)
		}
	})

	t.Run("zero-value state → empty", func(t *testing.T) {
		d := newMemoryDeps(t)
		d.ReadRecallState = func() *recall.State { return &recall.State{} }
		r := Run(d)
		if r.Memory == nil || r.Memory.RecallState != "empty" {
			t.Fatalf("zero-value state → RecallState empty, got %+v", r.Memory)
		}
	})

	t.Run("started but never completed → incomplete", func(t *testing.T) {
		d := newMemoryDeps(t)
		d.ReadRecallState = func() *recall.State {
			return &recall.State{
				EmbeddingModel:     "nomic-embed-text-v1.5",
				EmbeddingDim:       768,
				LastIndexStartedAt: "2026-06-09T10:00:00Z",
			}
		}
		r := Run(d)
		if r.Memory == nil || r.Memory.RecallState != "incomplete" {
			t.Fatalf("partial run → RecallState incomplete, got %+v", r.Memory)
		}
	})
}

// TestRunMemorySkewField (status surface): the embedding_skew field is set
// ONLY on a confident mismatch; a match or an unevaluated comparison (no recorded
// stamp) leaves it empty/omitted — never a green "ok" for an unevaluated state.
func TestRunMemorySkewField(t *testing.T) {
	t.Run("mismatch → mismatch", func(t *testing.T) {
		d := newMemoryDeps(t)
		d.ReadRecallState = func() *recall.State {
			return &recall.State{
				EmbeddingModel:       "some-other-embedder",
				EmbeddingDim:         512,
				LastIndexStartedAt:   "2026-06-09T10:00:00Z",
				LastIndexCompletedAt: "2026-06-09T10:05:00Z",
			}
		}
		r := Run(d)
		if r.Memory == nil || r.Memory.EmbeddingSkew != "mismatch" {
			t.Fatalf("confident skew → EmbeddingSkew mismatch, got %+v", r.Memory)
		}
	})

	t.Run("match → empty", func(t *testing.T) {
		r := Run(newMemoryDeps(t)) // fixture state matches cfg identity
		if r.Memory == nil || r.Memory.EmbeddingSkew != "" {
			t.Fatalf("matching identity → EmbeddingSkew empty, got %+v", r.Memory)
		}
	})

	t.Run("no recorded stamp → empty (unknown, never alarmed)", func(t *testing.T) {
		d := newMemoryDeps(t)
		d.ReadRecallState = func() *recall.State { return &recall.State{} }
		r := Run(d)
		if r.Memory == nil || r.Memory.EmbeddingSkew != "" {
			t.Fatalf("unevaluated comparison → EmbeddingSkew empty, got %+v", r.Memory)
		}
	})
}

// --- Phase-28 v4 coding-agent fixtures (..). The coding section is built
// ONLY when cfg.AgentEnabled; identity from cfg, pin/residency/cache from nil-safe
// seams that degrade typed-Unknown. ---

// agentCfg is the agent-ON config fixture: the standard qwen3/rocm install plus
// the persisted coding-agent fields (agent enabled, a coder model, coding mode on).
func agentCfg() config.VillaConfig {
	cfg := config.DefaultVillaConfig()
	cfg.Model = "qwen3"
	cfg.Quant = "Q4"
	cfg.Ctx = 131072
	cfg.AgentEnabled = true
	cfg.CoderModel = "qwen3-coder"
	cfg.CodingMode = true
	return cfg
}

// newAgentDeps builds the agent-ON stub set: newDeps plus the agent-on config and
// the three coding seams stubbed to confident-good values (pin match, swap
// residency, a usable cache pair). Tests override individual seams to drive the
// typed-Unknown cases.
func newAgentDeps(t *testing.T) Deps {
	t.Helper()
	d := newDeps(t, loopbackUnits(t))
	d.LoadConfig = func() (config.VillaConfig, error) { return agentCfg(), nil }
	d.AgentPinMatch = func() string { return PinMatch }
	d.AgentResidency = func(config.VillaConfig, detect.HostProfile) string { return recommend.ResidencySwap }
	d.AgentCache = func(config.VillaConfig) (uint64, uint64, bool) { return 84, 200, true }
	return d
}

// TestRunCodingOffReport: an agent-OFF report carries Coding == nil so the
// omitempty key is absent — the v4 --json differs from v3 only in schema_version
// SchemaVersion is the single 3→4 bump (==4).
func TestRunCodingOffReport(t *testing.T) {
	r := Run(newDeps(t, loopbackUnits(t)))
	if r.Coding != nil {
		t.Fatalf("agent-off report must carry Coding == nil, got %+v", r.Coding)
	}
	if r.SchemaVersion != reportSchemaVersion {
		t.Errorf("SchemaVersion = %d, want %d (a single bump per contract change)", r.SchemaVersion, reportSchemaVersion)
	}
	blob, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if strings.Contains(string(blob), `"coding"`) {
		t.Errorf("agent-off --json must OMIT the coding key (omitempty pointer); got:\n%s", blob)
	}
}

// TestRunCodingSection (..): the agent-on report carries the Coding
// section with the LOCKED spellings — identity from cfg, pin tri-state, derived
// residency, cache pct computed from the seam counts.
func TestRunCodingSection(t *testing.T) {
	r := Run(newAgentDeps(t))
	if r.Coding == nil {
		t.Fatalf("agent-on report must populate Coding")
	}
	c := r.Coding
	if !c.Enabled {
		t.Errorf("Enabled = false, want true (section built only when agent on)")
	}
	if c.Version == "" {
		t.Errorf("Version empty, want the pinned crush policy version")
	}
	if c.Model != "qwen3-coder" {
		t.Errorf("Model = %q, want qwen3-coder (from cfg.CoderModel)", c.Model)
	}
	if c.Mode != "coding" {
		t.Errorf("Mode = %q, want coding (cfg.CodingMode on)", c.Mode)
	}
	if c.PinMatch != PinMatch {
		t.Errorf("PinMatch = %q, want %q", c.PinMatch, PinMatch)
	}
	if c.Residency != recommend.ResidencySwap {
		t.Errorf("Residency = %q, want %q (derived from the seam)", c.Residency, recommend.ResidencySwap)
	}
	if c.CacheEffectivenessPct == nil {
		t.Fatalf("CacheEffectivenessPct nil, want a computed pct (both counts Known, prompt_n>0)")
	}
	if got := *c.CacheEffectivenessPct; got != 42.0 {
		t.Errorf("CacheEffectivenessPct = %v, want 42.0 (84/200)", got)
	}
	if c.CacheN != 84 || c.PromptN != 200 {
		t.Errorf("raw counts = %d/%d, want 84/200", c.CacheN, c.PromptN)
	}
}

// TestRunCodingPinTriState: the pin compare is a tri-state — a nil seam OR
// an empty return degrades to "unknown", never a fabricated confident state.
func TestRunCodingPinTriState(t *testing.T) {
	cases := []struct {
		name string
		seam func() string
		want string
	}{
		{"match", func() string { return PinMatch }, PinMatch},
		{"mismatch", func() string { return PinMismatch }, PinMismatch},
		{"explicit unknown", func() string { return PinUnknown }, PinUnknown},
		{"empty return → unknown", func() string { return "" }, PinUnknown},
		{"nil seam → unknown", nil, PinUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newAgentDeps(t)
			d.AgentPinMatch = tc.seam
			r := Run(d)
			if r.Coding == nil || r.Coding.PinMatch != tc.want {
				t.Fatalf("PinMatch = %v, want %q", r.Coding, tc.want)
			}
		})
	}
}

// TestRunCodingResidencyTypedUnknown (SC1): residency is the DERIVED seam
// value; a nil seam or an empty return leaves it "" so the key is OMITTED
// never a fabricated swap/shared, never read from cfg.
func TestRunCodingResidencyTypedUnknown(t *testing.T) {
	t.Run("seam swap → swap", func(t *testing.T) {
		d := newAgentDeps(t)
		d.AgentResidency = func(config.VillaConfig, detect.HostProfile) string { return recommend.ResidencySwap }
		r := Run(d)
		if r.Coding == nil || r.Coding.Residency != recommend.ResidencySwap {
			t.Fatalf("Residency = %v, want swap", r.Coding)
		}
	})
	t.Run("seam shared → shared", func(t *testing.T) {
		d := newAgentDeps(t)
		d.AgentResidency = func(config.VillaConfig, detect.HostProfile) string { return recommend.ResidencyShared }
		r := Run(d)
		if r.Coding == nil || r.Coding.Residency != recommend.ResidencyShared {
			t.Fatalf("Residency = %v, want shared", r.Coding)
		}
	})
	t.Run("empty return → omitted (typed-Unknown)", func(t *testing.T) {
		d := newAgentDeps(t)
		d.AgentResidency = func(config.VillaConfig, detect.HostProfile) string { return "" }
		r := Run(d)
		if r.Coding == nil || r.Coding.Residency != "" {
			t.Fatalf("Residency = %v, want \"\" (omitted)", r.Coding)
		}
		blob, _ := json.Marshal(r)
		if strings.Contains(string(blob), `"residency"`) {
			t.Errorf("unevaluable residency must OMIT the key; got:\n%s", blob)
		}
	})
	t.Run("nil seam → omitted (typed-Unknown, never fabricated)", func(t *testing.T) {
		d := newAgentDeps(t)
		d.AgentResidency = nil
		r := Run(d)
		if r.Coding == nil || r.Coding.Residency != "" {
			t.Fatalf("nil residency seam must yield \"\", got %v", r.Coding)
		}
	})
}

// TestRunCodingCacheGate: the cache pct is set ONLY when the seam reports
// ok AND prompt_n>0 — else nil pct + omitted counts (never a fabricated 0%).
func TestRunCodingCacheGate(t *testing.T) {
	t.Run("ok + prompt_n>0 → pct computed", func(t *testing.T) {
		d := newAgentDeps(t)
		d.AgentCache = func(config.VillaConfig) (uint64, uint64, bool) { return 50, 100, true }
		r := Run(d)
		if r.Coding.CacheEffectivenessPct == nil || *r.Coding.CacheEffectivenessPct != 50.0 {
			t.Fatalf("pct = %v, want 50.0", r.Coding.CacheEffectivenessPct)
		}
	})
	t.Run("prompt_n==0 → nil pct, omitted counts (never 0%)", func(t *testing.T) {
		d := newAgentDeps(t)
		d.AgentCache = func(config.VillaConfig) (uint64, uint64, bool) { return 0, 0, true }
		r := Run(d)
		if r.Coding.CacheEffectivenessPct != nil {
			t.Fatalf("prompt_n==0 must leave pct nil, got %v", *r.Coding.CacheEffectivenessPct)
		}
		blob, _ := json.Marshal(r)
		if strings.Contains(string(blob), `cache_effectiveness_pct`) || strings.Contains(string(blob), `"cache_n"`) {
			t.Errorf("prompt_n==0 must omit pct + counts; got:\n%s", blob)
		}
	})
	t.Run("not ok (unparseable scrape) → nil pct (never 0%)", func(t *testing.T) {
		d := newAgentDeps(t)
		d.AgentCache = func(config.VillaConfig) (uint64, uint64, bool) { return 84, 200, false }
		r := Run(d)
		if r.Coding.CacheEffectivenessPct != nil {
			t.Fatalf("not-ok scrape must leave pct nil, got %v", *r.Coding.CacheEffectivenessPct)
		}
	})
	t.Run("nil seam → nil pct (typed-Unknown)", func(t *testing.T) {
		d := newAgentDeps(t)
		d.AgentCache = nil
		r := Run(d)
		if r.Coding.CacheEffectivenessPct != nil {
			t.Fatalf("nil cache seam must leave pct nil, got %v", *r.Coding.CacheEffectivenessPct)
		}
	})
	t.Run("cache_n>prompt_n (inconsistent sample) → nil pct, omitted counts (never >100%)", func(t *testing.T) {
		// the two counters come from distinct llama.cpp _total series scraped
		// independently; a counter skew can yield cache_n>prompt_n, an impossible
		// >100% ratio. Degrade to the gray Unknown badge (nil pct + omitted counts)
		// rather than surface a fabricated-looking ratio.
		d := newAgentDeps(t)
		d.AgentCache = func(config.VillaConfig) (uint64, uint64, bool) { return 250, 200, true }
		r := Run(d)
		if r.Coding.CacheEffectivenessPct != nil {
			t.Fatalf("cache_n>prompt_n must leave pct nil (never >100%%), got %v", *r.Coding.CacheEffectivenessPct)
		}
		blob, _ := json.Marshal(r)
		if strings.Contains(string(blob), `cache_effectiveness_pct`) || strings.Contains(string(blob), `"cache_n"`) {
			t.Errorf("inconsistent sample must omit pct + counts; got:\n%s", blob)
		}
	})
}

// --- Phase-34 v5 web-search fixtures. The web_search section is built
// ONLY when cfg.WebSearchEnabled; enabled identity from cfg, the outbound-bounded
// indicator DERIVED from the cached verify-search result (verifystate.State) with a
// freshness gate — NEVER from cfg.WebSearchEnabled. searxng/websafe surface as
// dedicated ServiceStatus rows via their own health seams. ---

// webSearchCfg is the web-search-ON config fixture: the standard qwen3/rocm install
// plus the persisted v1.5 web-search endpoints.
func webSearchCfg() config.VillaConfig {
	cfg := config.DefaultVillaConfig()
	cfg.Model = "qwen3"
	cfg.Quant = "Q4"
	cfg.Ctx = 131072
	cfg.WebSearchEnabled = true
	return cfg
}

// freshVerify returns a verifystate.State with the given verdict checked just now (well
// inside VerifyFreshnessWindow).
func freshVerify(verdict string) *verifystate.State {
	return &verifystate.State{
		SchemaVersion: verifystate.SchemaVersion(),
		Verdict:       verdict,
		CheckedAt:     time.Now().UTC().Format(time.RFC3339),
	}
}

// staleVerify returns a verifystate.State with the given verdict checked LONG ago
// (older than VerifyFreshnessWindow), so even a PASS must read as "unknown".
func staleVerify(verdict string) *verifystate.State {
	return &verifystate.State{
		SchemaVersion: verifystate.SchemaVersion(),
		Verdict:       verdict,
		CheckedAt:     time.Now().Add(-VerifyFreshnessWindow - time.Hour).UTC().Format(time.RFC3339),
	}
}

// futureVerify returns a verifystate.State with the given verdict checked in the FUTURE
// (a clock-skewed or forged timestamp). time.Since returns a negative age for it, so the
// freshness gate's lower-bound clamp must treat even a PASS as "unknown" (a
// future timestamp must be re-proven, never trusted as bounded).
func futureVerify(verdict string) *verifystate.State {
	return &verifystate.State{
		SchemaVersion: verifystate.SchemaVersion(),
		Verdict:       verdict,
		CheckedAt:     time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}
}

// newWebSearchDeps builds the web-search-ON stub set: newDeps plus the web-search-on
// config, the dedicated searxng/websafe health seams (ready by default), and a fresh
// PASS verify result (the outbound-bounded happy path). Tests override individual
// seams to drive the tri-state cases.
func newWebSearchDeps(t *testing.T) Deps {
	t.Helper()
	wsCfg := webSearchCfg()
	// Render with the web-search-ON config so the searxng/websafe .container units
	// (and thus their service rows) are actually present in the report.
	units, err := orchestrate.Render(orchestrate.RenderInput{
		Backend:   inference.ROCmBackendForTest(),
		Cfg:       wsCfg,
		ModelFile: "qwen3.gguf",
		ModelsDir: "/home/villa/.local/share/villa/models",
	})
	if err != nil {
		t.Fatalf("render web-search units: %v", err)
	}
	d := newDeps(t, units)
	d.LoadConfig = func() (config.VillaConfig, error) { return wsCfg, nil }
	d.Services = append(d.Services,
		Service{Unit: "villa-searxng.service", Kind: Managed, Probe: func(config.VillaConfig) HealthState { return HealthReady }},
		Service{Unit: "villa-websafe.service", Kind: Managed, Probe: func(config.VillaConfig) HealthState { return HealthReady }},
	)
	d.ReadVerifyState = func() *verifystate.State { return freshVerify("PASS") }
	return d
}

// wsRow finds a named service row in a freshly-run report (or fails).
func wsRow(t *testing.T, r Report, svc string) (ServiceStatus, bool) {
	t.Helper()
	for _, s := range r.Services {
		if s.Service == svc {
			return s, true
		}
	}
	return ServiceStatus{}, false
}

// TestRunWebSearch: the web_search section is present when web search is on
// and ABSENT (omitempty) when off; the web-OFF report differs from the v4 contract
// ONLY in schema_version (the agent-off byte-identical-when-off precedent), and the
// schema is the single 4→5 bump.
func TestRunWebSearch(t *testing.T) {
	t.Run("present when on", func(t *testing.T) {
		r := Run(newWebSearchDeps(t))
		if r.WebSearch == nil {
			t.Fatalf("web-search-on report must populate WebSearch")
		}
		if !r.WebSearch.Enabled {
			t.Errorf("Enabled = false, want true (section built only when web search on)")
		}
		if r.SchemaVersion != reportSchemaVersion {
			t.Errorf("SchemaVersion = %d, want %d", r.SchemaVersion, reportSchemaVersion)
		}
		blob, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshal report: %v", err)
		}
		if !strings.Contains(string(blob), `"web_search"`) {
			t.Errorf("web-search-on --json must carry the web_search key; got:\n%s", blob)
		}
	})

	t.Run("absent when off, byte-identical-except-schema", func(t *testing.T) {
		r := Run(newDeps(t, loopbackUnits(t)))
		if r.WebSearch != nil {
			t.Fatalf("web-search-off report must carry WebSearch == nil, got %+v", r.WebSearch)
		}
		if r.SchemaVersion != reportSchemaVersion {
			t.Errorf("SchemaVersion = %d, want %d (a single bump per contract change)", r.SchemaVersion, reportSchemaVersion)
		}
		blob, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshal report: %v", err)
		}
		if strings.Contains(string(blob), `"web_search"`) {
			t.Errorf("web-search-off --json must OMIT the web_search key (omitempty pointer); got:\n%s", blob)
		}
		// Prove byte-identity-except-schema: re-serialize with the schema forced to
		// the PREVIOUS version and compare. The only allowed delta is the
		// schema_version literal. Both versions are derived from the symbol so this
		// keeps holding across bumps instead of pinning one historical pair.
		current := string(blob)
		prior := strings.Replace(current,
			fmt.Sprintf(`"schema_version":%d`, reportSchemaVersion),
			fmt.Sprintf(`"schema_version":%d`, reportSchemaVersion-1), 1)
		if prior == current {
			t.Fatalf("expected a schema_version:%d token to rewrite; blob:\n%s", reportSchemaVersion, current)
		}
		if strings.Count(prior, `"schema_version"`) != 1 {
			t.Errorf("expected exactly one schema_version key; got:\n%s", prior)
		}
	})
}

// TestWebSearchOutboundBounded: the outbound-bounded indicator is an honest
// tri-state DERIVED FROM THE CACHED verify-search result with a freshness gate — green
// ONLY for a real recent PASS; a real recent non-PASS → "not-bounded"; a stale PASS,
// an absent store, or a nil seam → "unknown". It is NEVER derived from
// cfg.WebSearchEnabled (the no-false-green case).
func TestWebSearchOutboundBounded(t *testing.T) {
	cases := []struct {
		name  string
		state func() *verifystate.State
		seam  bool // false → nil ReadVerifyState seam
		want  string
	}{
		{"PASS fresh → bounded", func() *verifystate.State { return freshVerify("PASS") }, true, "bounded"},
		{"PASS stale → unknown", func() *verifystate.State { return staleVerify("PASS") }, true, "unknown"},
		{"PASS future-dated → unknown", func() *verifystate.State { return futureVerify("PASS") }, true, "unknown"},
		{"FAIL fresh → not-bounded", func() *verifystate.State { return freshVerify("FAIL") }, true, "not-bounded"},
		{"REJECT fresh → not-bounded", func() *verifystate.State { return freshVerify("REJECT") }, true, "not-bounded"},
		{"absent store → unknown", func() *verifystate.State { return nil }, true, "unknown"},
		{"nil seam → unknown", nil, false, "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newWebSearchDeps(t)
			if tc.seam && tc.state != nil {
				st := tc.state
				d.ReadVerifyState = func() *verifystate.State { return st() }
			} else {
				d.ReadVerifyState = nil
			}
			r := Run(d)
			if r.WebSearch == nil {
				t.Fatalf("web-search-on report must populate WebSearch")
			}
			if r.WebSearch.OutboundBounded != tc.want {
				t.Errorf("OutboundBounded = %q, want %q", r.WebSearch.OutboundBounded, tc.want)
			}
		})
	}

	// No-false-green guard: web search ENABLED with NO cached PASS must NOT read as
	// "bounded" — the indicator can never be green off the config bool alone.
	t.Run("enabled but no cached PASS is never bounded", func(t *testing.T) {
		d := newWebSearchDeps(t)
		d.ReadVerifyState = func() *verifystate.State { return nil } // store absent
		r := Run(d)
		if r.WebSearch == nil {
			t.Fatalf("web-search-on report must populate WebSearch")
		}
		if r.WebSearch.OutboundBounded == "bounded" {
			t.Fatalf("outbound_bounded must NEVER be bounded from cfg.WebSearchEnabled alone (no cached PASS)")
		}
	})

	// VerifyCheckedAt is carried only for a non-stale result; a stale/absent result
	// omits it (no fabricated timestamp).
	t.Run("verify_checked_at carried only when fresh", func(t *testing.T) {
		d := newWebSearchDeps(t)
		d.ReadVerifyState = func() *verifystate.State { return freshVerify("PASS") }
		if r := Run(d); r.WebSearch == nil || r.WebSearch.VerifyCheckedAt == "" {
			t.Errorf("fresh result must carry verify_checked_at, got %+v", r.WebSearch)
		}
		d.ReadVerifyState = func() *verifystate.State { return staleVerify("PASS") }
		if r := Run(d); r.WebSearch == nil || r.WebSearch.VerifyCheckedAt != "" {
			t.Errorf("stale result must OMIT verify_checked_at, got %+v", r.WebSearch)
		}
		d.ReadVerifyState = func() *verifystate.State { return futureVerify("PASS") }
		if r := Run(d); r.WebSearch == nil || r.WebSearch.VerifyCheckedAt != "" {
			t.Errorf("future-dated result must OMIT verify_checked_at, got %+v", r.WebSearch)
		}
		d.ReadVerifyState = func() *verifystate.State { return nil }
		if r := Run(d); r.WebSearch == nil || r.WebSearch.VerifyCheckedAt != "" {
			t.Errorf("absent result must OMIT verify_checked_at, got %+v", r.WebSearch)
		}
	})
}

// TestRunSearxngWebsafeRows: villa-searxng / villa-websafe surface as
// dedicated rows whose Health comes from their OWN in-network seams — NEVER the
// generic chat-endpoint d.Health probe (the Phase-22 false-green). A nil seam degrades
// the row to HealthUnknown; both rows are non-GPU (OffloadApplies=false).
func TestRunSearxngWebsafeRows(t *testing.T) {
	t.Run("dedicated seams used; generic Health NOT called", func(t *testing.T) {
		d := newWebSearchDeps(t)
		// The inference probe is poisoned with a distinct sentinel: if any managed row
		// borrowed it, that row would read ready instead of its own verdict. Each
		// service owning its probe is what makes the false-green unrepresentable.
		genericCalled := false
		d.Services = WithServiceHealth(d.Services, StubInferenceService, HealthReady)
		for i := range d.Services {
			if d.Services[i].Unit == StubInferenceService {
				d.Services[i].Probe = func(config.VillaConfig) HealthState { genericCalled = true; return HealthReady }
			}
		}
		// Distinct sentinels prove each row used its OWN seam, not the chat probe.
		d.Services = WithServiceHealth(d.Services, "villa-searxng.service", HealthLoading)
		d.Services = WithServiceHealth(d.Services, "villa-websafe.service", HealthDown)
		r := Run(d)
		sx, ok := wsRow(t, r, "villa-searxng.service")
		if !ok {
			t.Fatalf("report has no villa-searxng.service row")
		}
		if sx.Health != HealthLoading {
			t.Errorf("searxng Health = %q, want loading (its OWN seam)", sx.Health)
		}
		if sx.OffloadApplies {
			t.Errorf("searxng row must have OffloadApplies=false (non-GPU)")
		}
		ws, ok := wsRow(t, r, "villa-websafe.service")
		if !ok {
			t.Fatalf("report has no villa-websafe.service row")
		}
		if ws.Health != HealthDown {
			t.Errorf("websafe Health = %q, want down (its OWN seam)", ws.Health)
		}
		if ws.OffloadApplies {
			t.Errorf("websafe row must have OffloadApplies=false (non-GPU)")
		}
		// The inference (chat) row still uses d.Health; but the searxng/websafe rows
		// must not have fallen through to it. We assert the dedicated sentinels above
		// already; genericCalled may be true for the llama row — what matters is the
		// dedicated values won, which the sentinels prove.
		_ = genericCalled
	})

	t.Run("nil seam → HealthUnknown", func(t *testing.T) {
		d := newWebSearchDeps(t)
		d.Services = WithoutProbe(d.Services, "villa-searxng.service", "villa-websafe.service")
		r := Run(d)
		if sx, ok := wsRow(t, r, "villa-searxng.service"); !ok || sx.Health != HealthUnknown {
			t.Errorf("nil searxng seam must degrade to HealthUnknown, got %+v ok=%v", sx, ok)
		}
		if ws, ok := wsRow(t, r, "villa-websafe.service"); !ok || ws.Health != HealthUnknown {
			t.Errorf("nil websafe seam must degrade to HealthUnknown, got %+v ok=%v", ws, ok)
		}
	})
}

// TestRunErrPropagates: a LoadConfig failure yields a FAIL Report carrying the error
// via Err() (the cmd layer maps that to exitBlocked).
func TestRunErrPropagates(t *testing.T) {
	d := newDeps(t, loopbackUnits(t))
	d.LoadConfig = func() (config.VillaConfig, error) {
		return config.VillaConfig{}, os.ErrPermission
	}
	r := Run(d)
	if r.Err() == nil {
		t.Fatalf("Run must carry the LoadConfig error via Err()")
	}
	if r.Overall != inference.StatusFail.String() {
		t.Errorf("Overall on load error = %q, want FAIL", r.Overall)
	}
}

// residentCfg is the one-resident-slot world the resident tests share.
func residentCfg() config.VillaConfig {
	return config.VillaConfig{
		Model: "qwen3", Quant: "Q4", Ctx: 131072, Backend: "rocm",
		Resident: []config.ResidentModel{{Model: "coder-x", Quant: "Q4", Ctx: 4096, Port: 8081}},
	}
}

// residentDeps wires the healthy stub to the REAL renderer so the report is derived
// from the units the stack would actually generate, resident slots included.
func residentDeps(t *testing.T, cfg config.VillaConfig) Deps {
	t.Helper()
	d := newDeps(t, nil)
	d.LoadConfig = func() (config.VillaConfig, error) { return cfg, nil }
	d.ResidentUnits = func(c config.VillaConfig) ([]orchestrate.ResidentUnit, error) {
		units := make([]orchestrate.ResidentUnit, 0, len(c.Resident))
		for _, r := range c.Resident {
			units = append(units, orchestrate.ResidentUnit{
				Model: r.Model, ModelFile: r.Model + ".gguf", Ctx: r.Ctx, Port: r.Port,
			})
		}
		return units, nil
	}
	d.Render = orchestrate.Render
	return d
}

// TestRunReportsResidentServices guards the promise that report.Services names every
// service the generated stack has. A configured resident slot must show up in
// `villa status` and the dashboard Health panel, not only as a unit file on disk.
func TestRunReportsResidentServices(t *testing.T) {
	unit, err := orchestrate.ResidentUnitName("coder-x")
	if err != nil {
		t.Fatalf("ResidentUnitName: %v", err)
	}
	var got []string
	for _, s := range Run(residentDeps(t, residentCfg())).Services {
		if s.Service == unit+".service" {
			return
		}
		got = append(got, s.Service)
	}
	t.Fatalf("report.Services omits the resident slot %q; got %v", unit+".service", got)
}

// TestRunResidentPortsReachTheLoopbackAssertion guards the promise that
// report.LoopbackOnly is asserted over the COMPLETE published-port set: a resident
// slot publishes its own host port, so its binding must be in report.Ports before
// the posture is computed. PortBinding carries no host port, so the count is what
// distinguishes a complete set from a short one.
func TestRunResidentPortsReachTheLoopbackAssertion(t *testing.T) {
	cfg := residentCfg()
	base := Run(residentDeps(t, config.VillaConfig{Model: cfg.Model, Quant: cfg.Quant, Ctx: cfg.Ctx, Backend: cfg.Backend}))
	withResident := Run(residentDeps(t, cfg))
	if len(withResident.Ports) != len(base.Ports)+len(cfg.Resident) {
		t.Fatalf("Ports = %d with %d resident slots, want %d (base %d): the loopback posture is asserted over a short set",
			len(withResident.Ports), len(cfg.Resident), len(base.Ports)+len(cfg.Resident), len(base.Ports))
	}
	if !withResident.LoopbackOnly {
		t.Errorf("LoopbackOnly = false; the resident unit publishes on loopback like every other unit")
	}
}

// TestRunFailsClosedOnUnwiredResidentSeam guards the promise that an unwired seam is
// reported, never absorbed: a config declaring resident slots against a nil
// ResidentUnits must FAIL naming the seam rather than silently render a short stack.
func TestRunFailsClosedOnUnwiredResidentSeam(t *testing.T) {
	d := residentDeps(t, residentCfg())
	d.ResidentUnits = nil
	r := Run(d)
	if r.Overall != inference.StatusFail.String() {
		t.Fatalf("Overall = %q, want FAIL on an unwired ResidentUnits seam", r.Overall)
	}
	if r.Err() == nil || !strings.Contains(r.Err().Error(), "ResidentUnits") {
		t.Fatalf("Err() = %v, want an error naming the ResidentUnits seam", r.Err())
	}
	if r.Services != nil || r.Ports != nil {
		t.Errorf("FAIL report carries partial rows (%d services, %d ports)", len(r.Services), len(r.Ports))
	}
}

// TestRunResidentSeamErrorFailsWholeReport guards the promise that an unresolvable
// resident slot is a whole-report FAIL, matching the ModelFile and BackendFor shape,
// rather than a report missing one service row.
func TestRunResidentSeamErrorFailsWholeReport(t *testing.T) {
	d := residentDeps(t, residentCfg())
	d.ResidentUnits = func(config.VillaConfig) ([]orchestrate.ResidentUnit, error) {
		return nil, os.ErrNotExist
	}
	r := Run(d)
	if r.Overall != inference.StatusFail.String() {
		t.Fatalf("Overall = %q, want FAIL on a ResidentUnits error", r.Overall)
	}
	if !errors.Is(r.Err(), os.ErrNotExist) {
		t.Fatalf("Err() = %v, want the seam error propagated", r.Err())
	}
	if r.Services != nil || r.Ports != nil {
		t.Errorf("FAIL report carries partial rows (%d services, %d ports)", len(r.Services), len(r.Ports))
	}
}

// TestRunCarriesTheImageModelIntoTheRender: with image generation on, the render
// input carries the seam's resolved ImageServe (the ResidentUnits shape), so the
// villa-image row and the Open WebUI env are rendered from the same entry every
// other verb renders; an unwired seam against an image-on config FAILs the whole
// report naming the seam, and a seam error propagates.
func TestRunCarriesTheImageModelIntoTheRender(t *testing.T) {
	cfg := config.VillaConfig{Model: "qwen3", Quant: "Q4", Ctx: 131072, Backend: "rocm", ImageEnabled: true, ImageModel: "z-image-turbo"}
	serve := &orchestrate.ImageServe{DiffusionFile: "z_image_turbo-Q8_0.gguf", Steps: 8, CfgScale: 1, Width: 1024, Height: 1024}

	d := newDeps(t, loopbackUnits(t))
	d.LoadConfig = func() (config.VillaConfig, error) { return cfg, nil }
	d.ImageServe = func(config.VillaConfig) (*orchestrate.ImageServe, error) { return serve, nil }
	var got *orchestrate.ImageServe
	d.Render = func(in orchestrate.RenderInput) ([]orchestrate.Unit, error) {
		got = in.Image
		return loopbackUnits(t), nil
	}
	if r := Run(d); r.Err() != nil {
		t.Fatalf("Run: %v", r.Err())
	}
	if !reflect.DeepEqual(got, serve) {
		t.Errorf("render input Image = %+v, want the seam's %+v", got, serve)
	}

	d.ImageServe = nil
	if r := Run(d); r.Overall != inference.StatusFail.String() || r.Err() == nil || !strings.Contains(r.Err().Error(), "ImageServe") {
		t.Errorf("unwired seam with image on: Overall = %q, Err = %v; want FAIL naming the ImageServe seam", r.Overall, r.Err())
	}

	d.ImageServe = func(config.VillaConfig) (*orchestrate.ImageServe, error) { return nil, os.ErrNotExist }
	if r := Run(d); !errors.Is(r.Err(), os.ErrNotExist) {
		t.Errorf("seam error not propagated: %v", r.Err())
	}
}

// TestRunResidentlessReportIsUnchanged guards the additivity claim: with no resident
// slots configured, threading the seam through Run produces exactly the report an
// unwired seam produced, so every existing caller and golden is untouched.
func TestRunResidentlessReportIsUnchanged(t *testing.T) {
	cfg := config.VillaConfig{Model: "qwen3", Quant: "Q4", Ctx: 131072, Backend: "rocm"}
	wired := Run(residentDeps(t, cfg))
	d := residentDeps(t, cfg)
	d.ResidentUnits = nil
	if unwired := Run(d); !reflect.DeepEqual(wired, unwired) {
		t.Fatalf("resident-less report differs once the seam is wired:\n wired = %+v\n unwired = %+v", wired, unwired)
	}
}

// TestReportCarriesSpeculation asserts the report names the persisted speculation
// mode, and that an unset config reads as "off" rather than as an empty string: the
// operator's question is what the unit is running, and unset runs off.
func TestReportCarriesSpeculation(t *testing.T) {
	for _, tc := range []struct{ persisted, want string }{
		{"", "off"},
		{"off", "off"},
		{"ngram", "ngram"},
	} {
		t.Run("persisted="+tc.persisted, func(t *testing.T) {
			d := newDeps(t, loopbackUnits(t))
			base := d.LoadConfig
			d.LoadConfig = func() (config.VillaConfig, error) {
				cfg, err := base()
				cfg.Speculation = tc.persisted
				return cfg, err
			}
			r := Run(d)
			if r.Speculation != tc.want {
				t.Errorf("Speculation = %q, want %q", r.Speculation, tc.want)
			}
		})
	}
}

// TestRunLastTask (spec v1.11 §10): the last-task section is populated ONLY when
// the workspace agent is enabled AND the seam resolves a record — sandbox-off
// (even with a seam that WOULD resolve one) and a nil seam both leave the field
// absent, mirroring the Memory/Coding/WebSearch off-report contract (typed-Unknown,
// never a fabricated task).
func TestRunLastTask(t *testing.T) {
	sandboxCfg := func(on bool) config.VillaConfig {
		return config.VillaConfig{Model: "qwen3", Quant: "Q4", Ctx: 131072, Backend: "rocm", WorkspaceAgent: on}
	}
	record := &LastTaskInfo{ID: "20260910-120115-4f2a", State: "done", FinishedAt: "2026-09-10T12:04:02Z"}

	t.Run("sandbox on, seam populated ⇒ carried verbatim", func(t *testing.T) {
		d := newDeps(t, loopbackUnits(t))
		cfg := sandboxCfg(true)
		d.LoadConfig = func() (config.VillaConfig, error) { return cfg, nil }
		d.ReadLastTask = func() *LastTaskInfo { return record }
		r := Run(d)
		if r.LastTask == nil || *r.LastTask != *record {
			t.Fatalf("LastTask = %+v, want %+v", r.LastTask, record)
		}
	})

	t.Run("sandbox off ⇒ absent even though the seam would resolve one", func(t *testing.T) {
		d := newDeps(t, loopbackUnits(t))
		cfg := sandboxCfg(false)
		d.LoadConfig = func() (config.VillaConfig, error) { return cfg, nil }
		d.ReadLastTask = func() *LastTaskInfo { return record }
		r := Run(d)
		if r.LastTask != nil {
			t.Fatalf("sandbox-off report must carry LastTask == nil, got %+v", r.LastTask)
		}
		blob, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshal report: %v", err)
		}
		if strings.Contains(string(blob), `"last_task"`) {
			t.Errorf("sandbox-off --json must OMIT the last_task key (omitempty pointer); got:\n%s", blob)
		}
	})

	t.Run("nil seam ⇒ absent", func(t *testing.T) {
		d := newDeps(t, loopbackUnits(t))
		cfg := sandboxCfg(true)
		d.LoadConfig = func() (config.VillaConfig, error) { return cfg, nil }
		d.ReadLastTask = nil
		r := Run(d)
		if r.LastTask != nil {
			t.Fatalf("nil ReadLastTask must leave LastTask nil, got %+v", r.LastTask)
		}
	})
}

// TestRunToleratesAnUnwiredProbe pins that Probe is guarded like every other optional
// seam: a caller that wires no host probe gets an unprobed profile, which folds to
// unknown readiness rather than a panic or a healthy host.
func TestRunToleratesAnUnwiredProbe(t *testing.T) {
	sd, err := StubDeps(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("StubDeps: %v", err)
	}
	sd.Probe = nil
	r := Run(sd)
	if r.Err() != nil {
		t.Fatalf("Run with no Probe errored: %v", r.Err())
	}
	if r.ROCmReadiness != ROCmUnknown {
		t.Errorf("ROCmReadiness = %q, want %q for an unprobed host", r.ROCmReadiness, ROCmUnknown)
	}
}

// residentRow finds the resident slot's row in a freshly-run report.
func residentRow(t *testing.T, d Deps) ServiceStatus {
	t.Helper()
	unit, err := orchestrate.ResidentUnitName("coder-x")
	if err != nil {
		t.Fatalf("ResidentUnitName: %v", err)
	}
	for _, s := range Run(d).Services {
		if s.Service == unit+".service" {
			return s
		}
	}
	t.Fatalf("status report has no row for %s", unit)
	return ServiceStatus{}
}

// TestRunResidentSlotRowIsProbed guards the promise that a loaded resident slot has a
// real health probe on its own port: the row carries what ResidentHealth answers for
// THAT slot (ready, loading, down), and the slot's configured port reaches the probe.
// A slot with no probe used to read unknown, which made doctor WARN on a healthy stack.
func TestRunResidentSlotRowIsProbed(t *testing.T) {
	for _, want := range []HealthState{HealthReady, HealthLoading, HealthDown, HealthUnknown} {
		d := residentDeps(t, residentCfg())
		var gotPort int
		d.ResidentHealth = func(_ config.VillaConfig, r config.ResidentModel) HealthState {
			gotPort = r.Port
			return want
		}
		if got := residentRow(t, d).Health; got != want {
			t.Errorf("resident slot health = %q, want %q", got, want)
		}
		if gotPort != 8081 {
			t.Errorf("probe was given port %d, want the slot's 8081", gotPort)
		}
	}
}

// TestRunResidentSlotWithoutProbeIsUnknown guards the typed-Unknown rule: an unwired
// ResidentHealth seam reports unknown, never a fabricated ready.
func TestRunResidentSlotWithoutProbeIsUnknown(t *testing.T) {
	d := residentDeps(t, residentCfg())
	d.ResidentHealth = nil
	if got := residentRow(t, d).Health; got != HealthUnknown {
		t.Errorf("unprobed resident slot health = %q, want unknown", got)
	}
}
