// transact.go is the swap transaction frame (ADR-0015): the one capture → mutate →
// prove → rollback a change to the RUNNING stack goes through, so a failed or
// unproven change is a no-op to it. `speculation set`, `tools-mode`, `coding-mode`,
// `model swap` (CLI and dashboard) and a removed backend name's migration (ADR-0048)
// and the resident verbs and `layout apply` (ADR-0050) each supply only a Change: read
// the locked config, refuse or return the target. The frame owns the rest:
//
//   - the stack lock (ADR-0010), taken before the config is read, so a Change and
//     the rollback see one config no other stack mutation can write underneath;
//   - the capture of the prior config, of every unit the prior config renders and of
//     every registry unit on disk;
//   - the apply through this module (Apply), which reports the units it changed and
//     removed and the services it stopped;
//   - the resident delta (ADR-0050): a slot the target drops is outside the unit
//     registry, so no apply removes it; the frame stops it and removes its unit. A
//     slot the target adds has never run; the frame starts it;
//   - the restart of every changed service that is running, plus the proven
//     service whether or not it was, since the proof needs it serving (#251);
//   - the proof of the served unit, then of every resident slot the cutover started
//     or restarted, and a rollback that stops and removes the added slots, restores
//     every captured unit and the prior config, reloads, restarts what the cutover
//     restarted and what the apply and the delta stopped, and says so when a step
//     of it failed.
//
// Before this frame each of backendswap, codingmode and modelswap carried a copy of
// it, the lock was taken by five cobra callers only (bench --ab ran unlocked, #250),
// and the restart set was villa-llama alone (#251).
package stackapply

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/MatrixMagician/VillaStraylight/internal/busyguard"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/prove"
	"github.com/MatrixMagician/VillaStraylight/internal/stacklock"
)

// TxDeps is the host a swap transaction runs against. cmd/villa wires one live set
// over this module's Apply and Restore; tests wire fakes. Every field is required.
type TxDeps struct {
	// Lock takes the stack lock: stacklock.Acquire (blocking) for a CLI verb,
	// stacklock.TryAcquire (ErrBusy at once) for the dashboard.
	Lock       func() (*stacklock.Lock, error)
	LoadConfig func() (config.VillaConfig, error)
	SaveConfig func(config.VillaConfig) error
	// Capture returns the on-disk bytes of every unit cfg renders and every registry
	// unit on disk, keyed by unit filename. A unit never written is absent.
	Capture func(cfg config.VillaConfig) (map[string]string, error)
	// Apply makes the unit files match the target config (Apply in this package),
	// reporting what it wrote, removed and stopped.
	Apply func(cfg config.VillaConfig) (Applied, error)
	// Restore writes captured unit bytes back verbatim (Restore in this package).
	Restore      func(units map[string]string) error
	DaemonReload func() error
	IsActive     func(service string) (string, error)
	Restart      func(service string) error
	// Prove is the cutover gate for the target config's backend. The frame switches
	// only on prove.StatusPass.
	Prove func(ctx context.Context, backend string) prove.Verdict
	// Service is the service Prove drives (villa-llama.service).
	Service string
	// ProveSlot is the cutover gate for one resident slot of cfg that the transaction
	// started or restarted (ADR-0050). A slot started and not proven could be a CPU
	// fallback reported as working.
	ProveSlot func(ctx context.Context, cfg config.VillaConfig, slot config.ResidentModel) prove.Verdict
	// Stop stops a service: a slot the target drops, and on a rollback one it added.
	Stop func(service string) error
	// RemoveUnit removes one unit file by name; an absent file is not an error.
	RemoveUnit func(name string) error
	// ResetFailed clears a service's failed state (`systemctl --user reset-failed`).
	// A rollback calls it for each added slot it started and removed, because systemd
	// keeps listing the removed unit as `not-found failed` until it next starts. The
	// reset is cosmetic: an error is dropped, and nil skips it.
	ResetFailed func(service string) error
	// Busy reads the served unit's /slots (through the inference client, ADR-0014) for
	// the config the transaction is about to change, and says whether it is
	// mid-request (#461). nil skips the guard.
	Busy func(prior config.VillaConfig) busyguard.Verdict
	// BusySlot is the same read for one resident slot of the prior config, asked of
	// every running slot the change stops or restarts. nil skips it.
	BusySlot func(prior config.VillaConfig, slot config.ResidentModel) busyguard.Verdict
	// Force is the operator's --force: restart a busy unit anyway. The probe is
	// not made at all.
	Force bool
	// Warn tells the operator a non-blocking guard finding. nil drops it.
	Warn func(msg string)
}

// Outcome is the frame's typed result; each swap core embeds it in its own Result.
type Outcome struct {
	// Refused: rejected with zero side effects, by the Change or because the prior
	// units could not be captured.
	Refused bool
	// Switched: config persisted, changed units restarted, and the proof passed.
	Switched bool
	// RolledBack: a mutate error or a failed proof restored the captured units and
	// config. It stays true when a rollback step failed; Reason then says so.
	RolledBack bool
	// NoOp: nothing to change, either because the Change said so or because the
	// persisted target renders the units already on disk (nothing restarted or proven).
	NoOp bool
	// Reason is the refusal, the failed proof's detail, or the rollback-incomplete note.
	Reason string
	// Err is a failure that is not a policy refusal.
	Err error
	// FailedStep names the step that failed: "lock", "load config", a Change's own
	// step, "resident", "busy", "capture", "save", "write", "stop", "restart" or
	// "prove".
	FailedStep string
	// Prove is the cutover verdict, on a switch and on a proof-triggered rollback.
	Prove prove.Verdict
	// Busy is the busy guard's verdict when it refused the change (#461); its Busy
	// field is false on every other outcome.
	Busy busyguard.Verdict
}

// A Change reads the locked config and returns the target config, or an Outcome that
// stops the transaction before anything is captured (a refusal, a no-op, a failed
// pull).
type Change func(cfg config.VillaConfig) (next config.VillaConfig, stop *Outcome)

// MigrateRemovedBackend is the Change that applies a removed backend name's
// migration to rocm (ADR-0048), and a NoOp when the config names none.
func MigrateRemovedBackend(cfg config.VillaConfig) (config.VillaConfig, *Outcome) {
	if cfg.RemovedBackend == "" {
		return cfg, &Outcome{NoOp: true}
	}
	return cfg, nil
}

// Transact runs change as one transaction under the stack lock:
//
//	(1) Lock, then LoadConfig; change decides the target or stops.
//	(2) Name the resident delta, ask every unit the change stops whether it is busy,
//	    and capture the prior units strictly before any mutation. A failure refuses.
//	(3) SaveConfig, Apply; nothing changed on disk and no slot dropped or added is a
//	    NoOp with no restart. Stop each dropped slot and remove its unit.
//	(4) Restart every changed service that is running, the proven service, and each
//	    added slot.
//	(5) Prove the served unit, then each slot (4) started or restarted; switch only
//	    when every proof passes.
//
// Any error in (3)-(4), or a failed proof, rolls back.
func Transact(d TxDeps, change Change) Outcome {
	lock, err := d.Lock()
	if err != nil {
		return Outcome{FailedStep: "lock", Err: err}
	}
	defer func() { _ = lock.Release() }()

	prior, err := d.LoadConfig()
	if err != nil {
		return Outcome{FailedStep: "load config", Err: err}
	}
	next, stop := change(prior)
	if stop != nil {
		return *stop
	}

	delta, err := residentDelta(prior.Resident, next.Resident)
	if err != nil {
		return Outcome{Refused: true, FailedStep: "resident", Err: err}
	}
	if stop := busyRefusal(d, prior, delta.stopped); stop != nil {
		return *stop
	}

	units, err := d.Capture(prior)
	if err != nil {
		return Outcome{Refused: true, FailedStep: "capture", Err: err}
	}

	// restarted is every service the cutover restarted or tried to, plus every service
	// the apply stopped, which is the set the rollback re-readies: a service never
	// restarted still runs its prior unit.
	var restarted []string
	rollback := func(step, reason string, cause error, v prove.Verdict) Outcome {
		var fails []string
		// An added slot the cutover started is stopped while its unit is still loaded,
		// and its unit file is removed: the prior config never rendered it.
		for _, s := range delta.added {
			if slices.Contains(restarted, s.service) {
				if err := d.Stop(s.service); err != nil {
					fails = append(fails, "Stop("+s.service+") failed: "+err.Error())
				}
			}
		}
		if err := d.Restore(units); err != nil {
			fails = append(fails, "RestoreUnits failed: "+err.Error())
		}
		for _, s := range delta.added {
			if err := d.RemoveUnit(s.unit); err != nil {
				fails = append(fails, "RemoveUnit("+s.unit+") failed: "+err.Error())
			}
		}
		if err := d.SaveConfig(prior); err != nil {
			fails = append(fails, "SaveConfig(prior) failed: "+err.Error())
		}
		if err := d.DaemonReload(); err != nil {
			fails = append(fails, "DaemonReload failed: "+err.Error())
		}
		if d.ResetFailed != nil {
			for _, s := range delta.added {
				if slices.Contains(restarted, s.service) {
					_ = d.ResetFailed(s.service)
				}
			}
		}
		for _, svc := range restarted {
			if delta.adds(svc) {
				continue
			}
			if err := d.Restart(svc); err != nil {
				fails = append(fails, "Restart("+svc+") failed: "+err.Error())
			}
		}
		o := Outcome{RolledBack: true, FailedStep: step, Reason: reason, Err: cause, Prove: v}
		if len(fails) > 0 {
			// Never present a half-restored stack as a clean no-op.
			o.Reason = "rolled back, but the restore did not fully complete (" + strings.Join(fails, "; ") +
				") — run `villa status` and inspect the changed units"
		}
		return o
	}

	// Every transaction commits a pending backend migration (ADR-0048): the target is
	// saved as rocm, and the proof below gates it.
	next.RemovedBackend = ""
	if err := d.SaveConfig(next); err != nil {
		return rollback("save", "", err, prove.Verdict{})
	}
	applied, err := d.Apply(next)
	restarted = append(restarted, applied.Stopped...)
	if err != nil {
		return rollback("write", "", err, prove.Verdict{})
	}
	// A removal alone changes nothing the proof drives: it is housekeeping the
	// config already demanded. A migration is proven even with no unit changed, and so
	// is a resident delta.
	if len(applied.Changed) == 0 && !applied.SettingsChanged && prior.RemovedBackend == "" && delta.empty() {
		return Outcome{NoOp: true}
	}
	if err := dropSlots(d, delta.dropped, &restarted); err != nil {
		return rollback("stop", "", err, prove.Verdict{})
	}
	// The proven service is restarted whether or not its own unit changed or it was
	// running: the proof drives it, so it must be freshly serving the applied stack.
	// An added slot has never run, so restarting it is its start.
	always := []string{d.Service}
	for _, s := range delta.added {
		always = append(always, s.service)
	}
	cutover, err := RestartChanged(applied, always, d.IsActive, d.Restart)
	restarted = append(restarted, cutover...)
	if err != nil {
		return rollback("restart", "", err, prove.Verdict{})
	}

	v := d.Prove(context.Background(), next.Backend)
	if !v.Pass() {
		return rollback("prove", v.Detail, nil, v)
	}
	for _, slot := range next.Resident {
		if !slices.Contains(cutover, slotService(slot.Model)) {
			continue
		}
		if sv := d.ProveSlot(context.Background(), next, slot); !sv.Pass() {
			return rollback("prove", slot.Model+": "+sv.Detail, nil, sv)
		}
	}
	return Outcome{Switched: true, Prove: v}
}

// dropSlots stops each dropped slot's service and removes its unit, then reloads so
// the manager forgets it. A slot that was running is recorded before its stop, so the
// rollback starts it again even when the stop half-succeeded.
func dropSlots(d TxDeps, dropped []slotUnit, restarted *[]string) error {
	for _, s := range dropped {
		if running(d.IsActive, s.service) {
			*restarted = append(*restarted, s.service)
		}
		if err := d.Stop(s.service); err != nil {
			return fmt.Errorf("stop %s: %w", s.service, err)
		}
		if err := d.RemoveUnit(s.unit); err != nil {
			return fmt.Errorf("remove %s: %w", s.unit, err)
		}
	}
	if len(dropped) == 0 {
		return nil
	}
	if err := d.DaemonReload(); err != nil {
		return fmt.Errorf("daemon-reload: %w", err)
	}
	return nil
}

// slotUnit is one resident slot with its unit file and service.
type slotUnit struct {
	slot          config.ResidentModel
	unit, service string
}

// residentChange is what a change does to the resident set: the slots the target adds,
// the slots it drops, and the slots it stops or restarts (every dropped slot and every
// kept slot whose entry changed), which the busy guard asks.
type residentChange struct {
	added, dropped, stopped []slotUnit
}

func (x residentChange) empty() bool { return len(x.added) == 0 && len(x.dropped) == 0 }

// adds reports whether svc is a slot the target adds.
func (x residentChange) adds(svc string) bool {
	return slices.ContainsFunc(x.added, func(s slotUnit) bool { return s.service == svc })
}

// residentDelta compares two resident lists by model id. A model id that names no unit
// is an error: its slot could be neither started nor stopped.
func residentDelta(prior, next []config.ResidentModel) (residentChange, error) {
	var x residentChange
	byModel := func(list []config.ResidentModel, model string) (config.ResidentModel, bool) {
		i := slices.IndexFunc(list, func(r config.ResidentModel) bool { return r.Model == model })
		if i < 0 {
			return config.ResidentModel{}, false
		}
		return list[i], true
	}
	for _, r := range next {
		s, err := newSlotUnit(r)
		if err != nil {
			return residentChange{}, err
		}
		if _, kept := byModel(prior, r.Model); !kept {
			x.added = append(x.added, s)
		}
	}
	for _, r := range prior {
		s, err := newSlotUnit(r)
		if err != nil {
			return residentChange{}, err
		}
		target, kept := byModel(next, r.Model)
		if !kept {
			x.dropped = append(x.dropped, s)
		}
		if !kept || target != r {
			x.stopped = append(x.stopped, s)
		}
	}
	return x, nil
}

func newSlotUnit(r config.ResidentModel) (slotUnit, error) {
	name, err := orchestrate.ResidentUnitName(r.Model)
	if err != nil {
		return slotUnit{}, err
	}
	return slotUnit{slot: r, unit: name + ".container", service: name + ".service"}, nil
}

// slotService is a resident model's service, or "" for an id that names no unit
// (residentDelta has already refused one).
func slotService(model string) string {
	name, err := orchestrate.ResidentUnitName(model)
	if err != nil {
		return ""
	}
	return name + ".service"
}

// busyRefusal is the busy guard (#461): the change is about to restart the served unit
// and stop or restart each slot in stopped, so a request in flight on any of them
// refuses the change, with nothing yet captured or written. A stopped unit has no
// request to cut, an unreadable /slots warns and proceeds, and Force skips the read.
func busyRefusal(d TxDeps, prior config.VillaConfig, stopped []slotUnit) *Outcome {
	refuse := func(v busyguard.Verdict) *Outcome {
		return &Outcome{Refused: true, FailedStep: "busy", Reason: v.Refusal(true), Busy: v}
	}
	if d.Busy != nil && running(d.IsActive, d.Service) {
		if v, proceed := busyguard.Guard(d.Force, func() busyguard.Verdict { return d.Busy(prior) }, d.Warn); !proceed {
			return refuse(v)
		}
	}
	if d.BusySlot == nil {
		return nil
	}
	for _, s := range stopped {
		if !running(d.IsActive, s.service) {
			continue
		}
		if v, proceed := busyguard.Guard(d.Force, func() busyguard.Verdict { return d.BusySlot(prior, s.slot) }, d.Warn); !proceed {
			return refuse(v)
		}
	}
	return nil
}

// RestartChanged is the restart rule of every apply that runs under a transaction
// (ADR-0015, ADR-0038): restart each service whose unit applied changed and that is
// running, in render order, then each service in always that is not yet restarted,
// whether or not its unit changed or it runs. It returns every service it restarted
// or tried to, including the one that failed, which is the set a rollback restarts.
func RestartChanged(applied Applied, always []string, isActive func(string) (string, error), restart func(string) error) ([]string, error) {
	var restarted []string
	try := func(svc string) error {
		restarted = append(restarted, svc)
		return restart(svc)
	}
	for _, u := range applied.Changed {
		svc, ok := service(u.Name)
		if !ok || (!slices.Contains(always, svc) && !running(isActive, svc)) {
			continue
		}
		if err := try(svc); err != nil {
			return restarted, err
		}
	}
	// A rewritten settings.yml follows the changed-unit rule for villa-searxng (#456).
	if applied.SettingsChanged && !slices.Contains(restarted, searxngService) &&
		(slices.Contains(always, searxngService) || running(isActive, searxngService)) {
		if err := try(searxngService); err != nil {
			return restarted, err
		}
	}
	for _, svc := range always {
		if slices.Contains(restarted, svc) {
			continue
		}
		if err := try(svc); err != nil {
			return restarted, err
		}
	}
	return restarted, nil
}

// running reports whether svc is up. A state that cannot be read counts as NOT
// running: restarting a stopped unit starts it, and an unreadable state must never
// start a service the operator stopped. (The proven service is restarted regardless,
// so this only ever gates the other changed units.)
func running(isActive func(string) (string, error), svc string) bool {
	state, err := isActive(svc)
	return err == nil && isUp(state)
}

// isUp reports whether a systemd active-state word means the service is up.
func isUp(state string) bool {
	return state == "active" || state == "activating" || state == "reloading"
}
