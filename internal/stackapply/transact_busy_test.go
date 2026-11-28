package stackapply

import (
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/busyguard"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// transact_busy_test.go guards the busy guard in the swap frame (#461, ADR-0015): a
// unit mid-request is refused before capture, and only an operator's --force, an
// idle or unreadable /slots, or a stopped unit gets past it.

// busyFake adds a Busy probe to a txFake's deps and records its calls and warnings.
func busyFake(f *txFake, v busyguard.Verdict) (d TxDeps, probed *int, warned *[]string) {
	d = f.deps()
	probed, warned = new(int), new([]string)
	d.Busy = func(cfg config.VillaConfig) busyguard.Verdict {
		*probed++
		f.calls = append(f.calls, "busy:"+cfg.Model)
		v.Model = cfg.Model
		return v
	}
	d.Warn = func(s string) { *warned = append(*warned, s) }
	return d, probed, warned
}

// TestTransactRefusesABusyUnitBeforeCapture: a unit mid-request refuses, naming the
// served model, the count and --force, with zero side effects (nothing captured,
// saved or restarted).
func TestTransactRefusesABusyUnitBeforeCapture(t *testing.T) {
	f := newTxFake()
	d, _, _ := busyFake(f, busyguard.Verdict{Busy: true, Active: 2})
	o := Transact(d, toRocm)
	if !o.Refused || o.Switched || !o.Busy.Busy {
		t.Fatalf("expected a busy refusal, got %+v", o)
	}
	for _, want := range []string{"chat", "2 requests", "--force"} {
		if !strings.Contains(o.Reason, want) {
			t.Errorf("reason %q lacks %q", o.Reason, want)
		}
	}
	wantCalls(t, f, "lock", "load", "busy:chat")
}

// TestTransactForceProceedsWithoutProbing: --force skips the probe, so an interrupted
// request is the operator's stated choice and costs no /slots read.
func TestTransactForceProceedsWithoutProbing(t *testing.T) {
	f := newTxFake()
	d, probed, _ := busyFake(f, busyguard.Verdict{Busy: true, Active: 1})
	d.Force = true
	if o := Transact(d, toRocm); !o.Switched {
		t.Fatalf("--force must proceed, got %+v", o)
	}
	if *probed != 0 {
		t.Errorf("--force must not probe, probed %d times", *probed)
	}
}

// TestTransactUnreadableSlotsWarnsAndProceeds: typed-Unknown is a WARN, never a refusal.
func TestTransactUnreadableSlotsWarnsAndProceeds(t *testing.T) {
	f := newTxFake()
	d, _, warned := busyFake(f, busyguard.Verdict{Unknown: true})
	if o := Transact(d, toRocm); !o.Switched {
		t.Fatalf("an unreadable /slots must proceed, got %+v", o)
	}
	if len(*warned) != 1 || !strings.Contains((*warned)[0], "chat") {
		t.Errorf("expected one warning naming the model, got %v", *warned)
	}
}

// TestTransactIdleProceedsSilently: idle proceeds with no warning.
func TestTransactIdleProceedsSilently(t *testing.T) {
	f := newTxFake()
	d, probed, warned := busyFake(f, busyguard.Verdict{})
	if o := Transact(d, toRocm); !o.Switched {
		t.Fatalf("an idle unit must proceed, got %+v", o)
	}
	if *probed != 1 || len(*warned) != 0 {
		t.Errorf("probed %d, warned %v", *probed, *warned)
	}
}

// TestTransactStoppedServiceIsNotProbed: a stopped inference unit has no request to
// cut, so there is nothing to read and nothing to warn about.
func TestTransactStoppedServiceIsNotProbed(t *testing.T) {
	f := newTxFake()
	f.states[provenService] = "inactive"
	d, probed, warned := busyFake(f, busyguard.Verdict{Busy: true, Active: 1})
	if o := Transact(d, toRocm); !o.Switched {
		t.Fatalf("a stopped unit must proceed, got %+v", o)
	}
	if *probed != 0 || len(*warned) != 0 {
		t.Errorf("probed %d, warned %v", *probed, *warned)
	}
}

// TestTransactNoOpChangeIsNotProbed: a Change that stops (a no-op) never reaches the guard.
func TestTransactNoOpChangeIsNotProbed(t *testing.T) {
	f := newTxFake()
	d, probed, _ := busyFake(f, busyguard.Verdict{Busy: true, Active: 1})
	o := Transact(d, func(cfg config.VillaConfig) (config.VillaConfig, *Outcome) { return cfg, &Outcome{NoOp: true} })
	if !o.NoOp || *probed != 0 {
		t.Errorf("a no-op must not probe: %+v, probed %d", o, *probed)
	}
}
