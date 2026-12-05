package stackapply

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/busyguard"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/prove"
)

// transact_resident_test.go guards the frame's resident delta (ADR-0050): a slot the
// target adds is started and proven, a slot it drops is stopped and its unit removed,
// a rollback removes the added unit, restores the dropped one and restarts what ran,
// and a dropped slot that is mid-request refuses the change before anything is
// written. The resident verbs and `villa layout apply` reach the stack only this way.

var (
	slotSmall = config.ResidentModel{Model: "small", Quant: "Q8", Ctx: 4096, Port: 8081}
	slotBig   = config.ResidentModel{Model: "big", Quant: "Q4", Ctx: 8192, Port: 8082}
)

const (
	smallUnit = "villa-llama-small.container"
	smallSvc  = "villa-llama-small.service"
	bigUnit   = "villa-llama-big.container"
	bigSvc    = "villa-llama-big.service"
)

// residentDeps adds the slot seams to a txFake's deps and records their calls.
func residentDeps(f *txFake, slotStatus map[string]string) TxDeps {
	d := f.deps()
	d.Stop = func(svc string) error {
		f.calls = append(f.calls, "stop:"+svc)
		return nil
	}
	d.RemoveUnit = func(name string) error {
		f.calls = append(f.calls, "remove:"+name)
		return nil
	}
	d.ProveSlot = func(_ context.Context, _ config.VillaConfig, s config.ResidentModel) prove.Verdict {
		f.calls = append(f.calls, "prove-slot:"+s.Model)
		if st := slotStatus[s.Model]; st != "" {
			return prove.Verdict{Status: st, Detail: "slot not resident"}
		}
		return prove.Verdict{Status: prove.StatusPass}
	}
	return d
}

// withResident is a Change that sets the target's resident list.
func withResident(slots ...config.ResidentModel) Change {
	return func(cfg config.VillaConfig) (config.VillaConfig, *Outcome) {
		cfg.Resident = slots
		return cfg, nil
	}
}

// TestTransactStartsAndProvesAnAddedSlot: a slot the target adds has never run, so
// the frame starts it after the proven service and proves it after the primary. The
// apply wrote its unit, but the changed-unit rule alone would leave it stopped.
func TestTransactStartsAndProvesAnAddedSlot(t *testing.T) {
	f := newTxFake()
	f.changed = []string{"villa-llama.container", bigUnit}
	f.states = map[string]string{bigSvc: "inactive"}
	o := Transact(residentDeps(f, nil), withResident(slotBig))
	if !o.Switched {
		t.Fatalf("Outcome = %+v, want Switched", o)
	}
	wantCalls(t, f, "lock", "load", "capture:rocm-10.0", "save:rocm-10.0", "apply:rocm-10.0",
		"restart:villa-llama.service", "restart:"+bigSvc, "prove", "prove-slot:big")
}

// TestTransactStopsADroppedSlotAndRemovesItsUnit: a slot the target drops is outside
// the registry, so no apply removes it (ADR-0035). The frame stops it, removes its
// unit and reloads, after the apply and before anything restarts, and never proves it.
func TestTransactStopsADroppedSlotAndRemovesItsUnit(t *testing.T) {
	f := newTxFake()
	f.prior.Resident = []config.ResidentModel{slotSmall}
	f.changed = []string{"villa-openwebui.container"}
	o := Transact(residentDeps(f, nil), withResident())
	if !o.Switched {
		t.Fatalf("Outcome = %+v, want Switched", o)
	}
	wantCalls(t, f, "lock", "load", "capture:rocm-10.0", "save:rocm-10.0", "apply:rocm-10.0",
		"stop:"+smallSvc, "remove:"+smallUnit, "reload",
		"restart:villa-openwebui.service", "restart:villa-llama.service", "prove")
}

// TestTransactADroppedSlotAloneIsNotANoOp: dropping a slot changes the stack even when
// no unit file the render owns changed, so the frame does not stop at NoOp.
func TestTransactADroppedSlotAloneIsNotANoOp(t *testing.T) {
	f := newTxFake()
	f.prior.Resident = []config.ResidentModel{slotSmall}
	f.changed = nil
	o := Transact(residentDeps(f, nil), withResident())
	if o.NoOp || !o.Switched || !slices.Contains(f.calls, "stop:"+smallSvc) {
		t.Fatalf("Outcome = %+v calls %v, want the slot stopped and the change proven", o, f.calls)
	}
}

// TestTransactRollbackUndoesTheResidentDelta: a failed proof stops and removes the
// slot the target added, writes the dropped slot's captured unit back, and restarts
// what ran before, the dropped slot included, and never the added one.
func TestTransactRollbackUndoesTheResidentDelta(t *testing.T) {
	f := newTxFake()
	f.prior.Resident = []config.ResidentModel{slotSmall}
	f.units = map[string]string{"villa-llama.container": "PRIOR-LLAMA", smallUnit: "PRIOR-SMALL"}
	f.changed = []string{"villa-llama.container", bigUnit}
	f.states = map[string]string{bigSvc: "inactive"}
	f.proveStatus = prove.StatusFail
	o := Transact(residentDeps(f, nil), withResident(slotBig))
	if !o.RolledBack || o.FailedStep != "prove" || strings.Contains(o.Reason, "did not fully complete") {
		t.Fatalf("Outcome = %+v, want a clean rollback at prove", o)
	}
	wantCalls(t, f, "lock", "load", "capture:rocm-10.0", "save:rocm-10.0", "apply:rocm-10.0",
		"stop:"+smallSvc, "remove:"+smallUnit, "reload",
		"restart:villa-llama.service", "restart:"+bigSvc, "prove",
		"stop:"+bigSvc, "restore", "remove:"+bigUnit, "save:rocm-10.0", "reload",
		"restart:"+smallSvc, "restart:villa-llama.service")
	if last := f.saved[len(f.saved)-1]; !reflect.DeepEqual(last, f.prior) {
		t.Errorf("rollback must re-save the prior config, saved %+v", last)
	}
}

// TestTransactRollbackClearsTheFailedStateOfAnAddedSlot: a slot the cutover started and
// the rollback removed leaves a not-found unit that systemd still lists as failed (a
// start that died on a taken port, say), so the rollback resets that service after the
// reload. A slot that was never started has no state to clear, and a reset that fails
// is cosmetic: it never turns a clean rollback into an incomplete one.
func TestTransactRollbackClearsTheFailedStateOfAnAddedSlot(t *testing.T) {
	f := newTxFake()
	f.changed = []string{"villa-llama.container", bigUnit}
	f.states = map[string]string{bigSvc: "inactive"}
	d := residentDeps(f, map[string]string{"big": prove.StatusFail})
	d.ResetFailed = func(svc string) error {
		f.calls = append(f.calls, "reset-failed:"+svc)
		return errors.New("systemctl exploded")
	}
	o := Transact(d, withResident(slotBig))
	if !o.RolledBack || strings.Contains(o.Reason, "did not fully complete") {
		t.Fatalf("Outcome = %+v, want a clean rollback even when the reset fails", o)
	}
	iRemove, iReload, iReset := -1, -1, -1
	for i, c := range f.calls {
		switch c {
		case "remove:" + bigUnit:
			iRemove = i
		case "reset-failed:" + bigSvc:
			iReset = i
		case "reload":
			iReload = i
		}
	}
	if iReset < 0 || iReset < iRemove || iReset < iReload {
		t.Errorf("reset-failed must follow the unit removal and the reload, calls %v", f.calls)
	}
}

// TestTransactAFailedSlotProofRollsBack: a slot started and not proven could be a CPU
// fallback, so its failed proof rolls the whole change back and names the slot.
func TestTransactAFailedSlotProofRollsBack(t *testing.T) {
	f := newTxFake()
	f.changed = []string{"villa-llama.container", bigUnit}
	f.states = map[string]string{bigSvc: "inactive"}
	o := Transact(residentDeps(f, map[string]string{"big": prove.StatusFail}), withResident(slotBig))
	if !o.RolledBack || o.FailedStep != "prove" || !strings.Contains(o.Reason, "big") || o.Prove.Status != prove.StatusFail {
		t.Fatalf("Outcome = %+v, want a rollback at prove naming the slot", o)
	}
	if !slices.Contains(f.calls, "remove:"+bigUnit) {
		t.Errorf("the added unit must be removed on rollback, calls %v", f.calls)
	}
}

// TestTransactProvesOnlyTheSlotsItRestarted: a kept slot whose unit did not change
// keeps running untouched and is not proven again; a kept slot the apply rewrote and
// restarted is.
func TestTransactProvesOnlyTheSlotsItRestarted(t *testing.T) {
	f := newTxFake()
	f.prior.Resident = []config.ResidentModel{slotSmall, slotBig}
	f.changed = []string{"villa-llama.container", bigUnit}
	o := Transact(residentDeps(f, nil), withResident(slotSmall, slotBig))
	if !o.Switched {
		t.Fatalf("Outcome = %+v, want Switched", o)
	}
	if slices.Contains(f.calls, "prove-slot:small") || !slices.Contains(f.calls, "prove-slot:big") {
		t.Errorf("calls %v, want only the restarted slot proven", f.calls)
	}
}

// TestTransactRefusesABusyDroppedSlotWithNothingWritten (#461): the busy guard asks
// every slot the change stops, not only the served unit. A dropped slot mid-request
// refuses before the capture, naming the slot.
func TestTransactRefusesABusyDroppedSlotWithNothingWritten(t *testing.T) {
	f := newTxFake()
	f.prior.Resident = []config.ResidentModel{slotSmall, slotBig}
	d := residentDeps(f, nil)
	d.BusySlot = func(_ config.VillaConfig, s config.ResidentModel) busyguard.Verdict {
		f.calls = append(f.calls, "busy-slot:"+s.Model)
		return busyguard.Verdict{Model: s.Model, Busy: s.Model == "small", Active: 1}
	}
	o := Transact(d, withResident(slotBig))
	if !o.Refused || !o.Busy.Busy || !strings.Contains(o.Reason, "small") {
		t.Fatalf("Outcome = %+v, want a busy refusal naming the dropped slot", o)
	}
	wantCalls(t, f, "lock", "load", "busy-slot:small")

	f = newTxFake()
	f.prior.Resident = []config.ResidentModel{slotSmall}
	f.states = map[string]string{smallSvc: "inactive"}
	d = residentDeps(f, nil)
	d.BusySlot = func(config.VillaConfig, config.ResidentModel) busyguard.Verdict {
		t.Error("a stopped slot has no request to cut and must not be probed")
		return busyguard.Verdict{}
	}
	if o := Transact(d, withResident()); !o.Switched {
		t.Fatalf("Outcome = %+v, want Switched", o)
	}
}

// TestTransactBusyGuardAsksAChangedSlot: a kept slot whose entry changes is restarted,
// which cuts its request as surely as a stop, so it is asked too; --force skips it.
func TestTransactBusyGuardAsksAChangedSlot(t *testing.T) {
	bigger := slotSmall
	bigger.Ctx = 16384
	for _, force := range []bool{false, true} {
		f := newTxFake()
		f.prior.Resident = []config.ResidentModel{slotSmall}
		d := residentDeps(f, nil)
		d.Force = force
		d.BusySlot = func(_ config.VillaConfig, s config.ResidentModel) busyguard.Verdict {
			return busyguard.Verdict{Model: s.Model, Busy: true, Active: 1}
		}
		o := Transact(d, withResident(bigger))
		if o.Refused == force {
			t.Errorf("force=%v: Outcome = %+v", force, o)
		}
	}
}

// TestTransactRefusesAnUnnameableSlot: a target slot whose model id cannot name a unit
// is refused before the capture, so nothing is written.
func TestTransactRefusesAnUnnameableSlot(t *testing.T) {
	f := newTxFake()
	o := Transact(residentDeps(f, nil), withResident(config.ResidentModel{Model: "...", Port: 8081}))
	if !o.Refused || o.Err == nil {
		t.Fatalf("Outcome = %+v, want a refusal", o)
	}
	wantCalls(t, f, "lock", "load")
}
