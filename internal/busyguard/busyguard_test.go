package busyguard

import (
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/metrics"
)

// TestVerdictFromSlots guards the three answers the guard gives: a processing slot is
// Busy with its count, an all-idle read is Idle, and an unreadable /slots is Unknown,
// never a refusal.
func TestVerdictFromSlots(t *testing.T) {
	busy := []metrics.Slot{{ID: 0, IsProcessing: true}, {ID: 1}, {ID: 2, IsProcessing: true}}
	idle := []metrics.Slot{{ID: 0}, {ID: 1}}
	for _, tc := range []struct {
		name  string
		slots []metrics.Slot
		ok    bool
		want  Verdict
	}{
		{"busy", busy, true, Verdict{Model: "qwen", Busy: true, Active: 2}},
		{"idle", idle, true, Verdict{Model: "qwen"}},
		{"no slots at all", nil, true, Verdict{Model: "qwen"}},
		{"unreadable", nil, false, Verdict{Model: "qwen", Unknown: true}},
		{"unreadable ignores slots", busy, false, Verdict{Model: "qwen", Unknown: true}},
	} {
		if got := Check("qwen", tc.slots, tc.ok); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// TestRefusalNamesTheModelTheCountAndTheWayOut: the refusal says which model and how
// many requests, and offers --force only where there is a flag to give.
func TestRefusalNamesTheModelTheCountAndTheWayOut(t *testing.T) {
	v := Check("qwen", []metrics.Slot{{IsProcessing: true}, {IsProcessing: true}}, true)
	cli := v.Refusal(true)
	for _, want := range []string{"qwen", "2 requests", "--force"} {
		if !strings.Contains(cli, want) {
			t.Errorf("CLI refusal %q lacks %q", cli, want)
		}
	}
	if dash := v.Refusal(false); strings.Contains(dash, "--force") || !strings.Contains(dash, "qwen") {
		t.Errorf("a refusal with no flag to offer must not name --force: %q", dash)
	}
	if !strings.Contains(Check("m", []metrics.Slot{{IsProcessing: true}}, true).Refusal(true), "1 request ") {
		t.Error("a single request reads singular")
	}
}

// TestGuard: busy stops, force skips the probe, unknown warns and proceeds, idle
// proceeds silently.
func TestGuard(t *testing.T) {
	var warned []string
	warn := func(s string) { warned = append(warned, s) }
	probed := 0
	probe := func(v Verdict) func() Verdict {
		return func() Verdict { probed++; return v }
	}
	if v, ok := Guard(false, probe(Check("m", []metrics.Slot{{IsProcessing: true}}, true)), warn); ok || !v.Busy {
		t.Errorf("busy must stop: %+v %v", v, ok)
	}
	if _, ok := Guard(true, probe(Verdict{Busy: true}), warn); !ok || probed != 1 {
		t.Errorf("force must proceed without probing (probed %d)", probed)
	}
	if _, ok := Guard(false, probe(Check("m", nil, false)), warn); !ok || len(warned) != 1 {
		t.Errorf("unknown must warn once and proceed, warned %v", warned)
	}
	if _, ok := Guard(false, probe(Check("m", nil, true)), warn); !ok || len(warned) != 1 {
		t.Errorf("idle must proceed silently, warned %v", warned)
	}
}

// TestWarningOnlyForUnknown: only an unreadable /slots warns, and the warning names
// the model.
func TestWarningOnlyForUnknown(t *testing.T) {
	if w := Check("qwen", nil, false).Warning(); !strings.Contains(w, "qwen") {
		t.Errorf("unknown must warn naming the model, got %q", w)
	}
	if w := Check("qwen", nil, true).Warning(); w != "" {
		t.Errorf("idle must not warn, got %q", w)
	}
}
