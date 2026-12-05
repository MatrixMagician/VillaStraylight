package main

// dashboard_resident_test.go guards the dashboard's side of `villa model resident`
// (#466): that the add and remove it runs are the CLI's own core and report the CLI's
// own outcome, that a refused add writes nothing, that the busy guard's answer reaches
// the caller, and that the fit preview is residentset.Admit's answer and nothing else.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/busyguard"
	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/dashboard"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/recommend"
	"github.com/MatrixMagician/VillaStraylight/internal/stacklock"
)

const gibBytes = uint64(1) << 30

// seams binds the fixture's deps the way liveResidentSeams binds the host's.
func (f *residentFixture) seams() (add func(string) dashboard.ResidentResult, rm func(string, bool) dashboard.ResidentResult, rec *residentRecorder) {
	d, rec := f.deps()
	add, rm = residentSeams(func() *residentDeps { return d })
	return add, rm, rec
}

// TestDashboardResidentAddIsTheCLIsAdd: the seam adds through the same core, so the
// slot lands in config exactly as `villa model resident add` would put it.
func TestDashboardResidentAddIsTheCLIsAdd(t *testing.T) {
	f := newResidentFixture()
	add, _, rec := f.seams()

	res := add(testCandidate)
	if res.Outcome != dashboard.OutcomeAdded || res.Model != testCandidate || res.Port != 8081 {
		t.Fatalf("result = %+v, want added on 8081", res)
	}
	if len(rec.saved) != 1 || len(rec.saved[0].Resident) != 1 || rec.saved[0].Resident[0].Model != testCandidate {
		t.Errorf("persisted = %+v, want the one new slot", rec.saved)
	}
	if !contains(rec.restarted, mustUnit(t, testCandidate)+".service") {
		t.Errorf("restarted = %v, want the new slot started", rec.restarted)
	}
}

// TestDashboardResidentAddRefusedWritesNothingAndReturnsTheRefusal is #466's
// acceptance: an add Admit refuses leaves config, units and systemd alone and hands
// the refusal, remediation included, back to the dashboard.
func TestDashboardResidentAddRefusedWritesNothingAndReturnsTheRefusal(t *testing.T) {
	f := newResidentFixture()
	f.fits[testCandidate] = recommend.Recommendation{
		Model: testCandidate, Quant: "Q8", ContextLen: 4096,
		WeightBytes: 200 * gibBytes, KVCacheBytes: gibBytes, HeadroomBytes: 2 * gibBytes,
		UsableEnvelopeBytes: 64 * gibBytes,
	}
	add, _, rec := f.seams()

	res := add(testCandidate)
	if res.Outcome != dashboard.OutcomeRefused {
		t.Fatalf("outcome = %q, want refused: %+v", res.Outcome, res)
	}
	for _, want := range []string{"exceeds_envelope", "does not fit the memory envelope"} {
		if !strings.Contains(res.Reason, want) {
			t.Errorf("reason %q lacks %q", res.Reason, want)
		}
	}
	if rec.mutated() {
		t.Errorf("a refused add mutated the host: %+v", rec)
	}
}

// TestDashboardResidentAddReportsUnknownAndNoOp: an id the catalog lacks is unknown
// (and writes nothing); a model already resident is a no-op, not a second slot.
func TestDashboardResidentAddReportsUnknownAndNoOp(t *testing.T) {
	f := newResidentFixture()
	add, _, rec := f.seams()
	if res := add("no-such-model"); res.Outcome != dashboard.OutcomeUnknown {
		t.Errorf("unknown id: outcome = %q", res.Outcome)
	}
	if rec.mutated() {
		t.Errorf("an unknown id mutated the host: %+v", rec)
	}

	f = newResidentFixture()
	f.cfg.Resident = []config.ResidentModel{{Model: testCandidate, Quant: "Q8", Ctx: 4096, Port: 8081}}
	add, _, rec = f.seams()
	if res := add(testCandidate); res.Outcome != dashboard.OutcomeNoOp {
		t.Errorf("already resident: outcome = %q, want no_op", res.Outcome)
	}
	if rec.mutated() {
		t.Errorf("a no-op add mutated the host: %+v", rec)
	}
}

// TestDashboardResidentAddFailureCarriesTheRollbackReport: a step that fails after the
// config was saved reports failed, with the rollback's own words.
func TestDashboardResidentAddFailureCarriesTheRollbackReport(t *testing.T) {
	f := newResidentFixture()
	f.writeErr = errors.New("disk full")
	add, _, _ := f.seams()
	res := add(testCandidate)
	if res.Outcome != dashboard.OutcomeFailed || !strings.Contains(res.Reason, "disk full") {
		t.Errorf("result = %+v, want failed naming the disk", res)
	}
}

// residentWithSlot is a fixture whose config holds the candidate as a running slot.
func residentWithSlot(t *testing.T, verdict busyguard.Verdict) *residentFixture {
	t.Helper()
	f := newResidentFixture()
	f.cfg.Resident = []config.ResidentModel{{Model: testCandidate, Quant: "Q8", Ctx: 4096, Port: 8081}}
	unit := mustUnit(t, testCandidate)
	f.diskUnits[unit+".container"] = "resident"
	f.active[unit+".service"] = true
	f.busyVerdict = verdict
	return f
}

// TestDashboardResidentRemoveReturnsTheBusyGuardsAnswer: a slot mid-request is not
// stopped; the result says busy with the count, and nothing was written. Forced, it
// is removed through the same path.
func TestDashboardResidentRemoveReturnsTheBusyGuardsAnswer(t *testing.T) {
	f := residentWithSlot(t, busyguard.Verdict{Model: testCandidate, Busy: true, Active: 2})
	_, rm, rec := f.seams()

	res := rm(testCandidate, false)
	if res.Outcome != dashboard.OutcomeBusy || res.Active != 2 || !strings.Contains(res.Reason, "2 requests") {
		t.Fatalf("result = %+v, want busy with 2 requests", res)
	}
	if rec.mutated() {
		t.Errorf("a busy refusal mutated the host: %+v", rec)
	}

	res = rm(testCandidate, true)
	if res.Outcome != dashboard.OutcomeRemoved {
		t.Fatalf("forced result = %+v, want removed", res)
	}
	if len(rec.saved) != 1 || len(rec.saved[0].Resident) != 0 {
		t.Errorf("persisted = %+v, want the slot gone", rec.saved)
	}
}

// TestDashboardResidentRemoveRefusesThePrimaryAndANonSlot: neither is stopped, and
// each is a refusal the UI can show.
func TestDashboardResidentRemoveRefusesThePrimaryAndANonSlot(t *testing.T) {
	f := newResidentFixture()
	_, rm, rec := f.seams()
	for _, id := range []string{testPrimary, testCandidate} {
		if res := rm(id, false); res.Outcome != dashboard.OutcomeRefused || res.Reason == "" {
			t.Errorf("remove %q = %+v, want a refusal with a reason", id, res)
		}
	}
	if rec.mutated() {
		t.Errorf("a refused remove mutated the host: %+v", rec)
	}
}

// TestResidentRemoveCarriesAnUnreadableSlotsAsANote: an unreadable /slots is a warning
// that lets the remove proceed (the CLI prints it); the dashboard gets it as a note.
func TestResidentRemoveCarriesAnUnreadableSlotsAsANote(t *testing.T) {
	f := residentWithSlot(t, busyguard.Verdict{Model: testCandidate, Unknown: true})
	_, rm, _ := f.seams()
	res := rm(testCandidate, false)
	if res.Outcome != dashboard.OutcomeRemoved || !strings.Contains(res.Notes, "/slots") {
		t.Errorf("result = %+v, want removed with a /slots note", res)
	}
}

// TestResidentPreviewIsAdmitsAnswerPerModel: every catalog model gets the verdict
// `resident add` would give, with the bytes left for a fit, and nothing is written.
func TestResidentPreviewIsAdmitsAnswerPerModel(t *testing.T) {
	f := newResidentFixture()
	// primary 8+1 GiB + its prompt cache; envelope 64, headroom 2.
	f.fits["big-model"] = recommend.Recommendation{
		Model: "big-model", Quant: "Q8", ContextLen: 4096,
		WeightBytes: 200 * gibBytes, HeadroomBytes: 2 * gibBytes, UsableEnvelopeBytes: 64 * gibBytes,
	}
	f.models["big-model"] = catalog.Model{ID: "big-model", Quant: "Q8", DefaultCtx: 4096}
	f.models["unsizable"] = catalog.Model{ID: "unsizable", Quant: "Q8"}
	d, rec := f.deps()

	preview := d.admitPreviewer(f.cfg)
	primaryBytes := slotBytes(f.fits[testPrimary])
	candBytes := slotBytes(f.fits[testCandidate])

	got := preview(f.models[testCandidate])
	wantLeft := 64*gibBytes - 2*gibBytes - primaryBytes - candBytes
	if got.Verdict != dashboard.AdmitFits || got.LeftBytes != wantLeft {
		t.Errorf("candidate = %+v, want fits with %d left", got, wantLeft)
	}
	if got := preview(f.models["big-model"]); got.Verdict != dashboard.AdmitRefused ||
		got.Reason != "exceeds_envelope" || !strings.Contains(got.Remediation, "does not fit") {
		t.Errorf("big = %+v, want refused exceeds_envelope with remediation", got)
	}
	if got := preview(f.models[testPrimary]); got.Verdict != dashboard.AdmitResident {
		t.Errorf("primary = %+v, want resident", got)
	}
	if got := preview(f.models["unsizable"]); got.Verdict != dashboard.AdmitUnknown {
		t.Errorf("unsizable = %+v, want unknown", got)
	}
	if rec.mutated() {
		t.Errorf("a preview mutated the host: %+v", rec)
	}
}

// TestResidentPreviewAgreesWithTheAddItPreviews: the preview and the add reach their
// verdict through one function, so a model the preview says fits is a model the add
// admits, and a refused one is refused with the preview's reason.
func TestResidentPreviewAgreesWithTheAddItPreviews(t *testing.T) {
	for _, weight := range []uint64{4, 55, 200} {
		f := newResidentFixture()
		f.fits[testCandidate] = recommend.Recommendation{
			Model: testCandidate, Quant: "Q8", ContextLen: 4096,
			WeightBytes: weight * gibBytes, HeadroomBytes: 2 * gibBytes, UsableEnvelopeBytes: 64 * gibBytes,
		}
		d, _ := f.deps()
		pv := d.admitPreviewer(f.cfg)(f.models[testCandidate])

		add, _, _ := f.seams()
		res := add(testCandidate)
		switch pv.Verdict {
		case dashboard.AdmitFits:
			if res.Outcome != dashboard.OutcomeAdded {
				t.Errorf("weight %d: preview fits, add = %+v", weight, res)
			}
		case dashboard.AdmitRefused:
			if res.Outcome != dashboard.OutcomeRefused || !strings.Contains(res.Reason, pv.Reason) {
				t.Errorf("weight %d: preview refused (%s), add = %+v", weight, pv.Reason, res)
			}
		default:
			t.Errorf("weight %d: preview = %+v", weight, pv)
		}
	}
}

// TestDashboardResidentChangeIsAConflictWhileTheStackLockIsHeld: the dashboard's frame
// takes the stack lock non-blocking (ADR-0010), so a change while a CLI verb holds it
// answers conflict and writes nothing, and the lock is free again for the next one.
func TestDashboardResidentChangeIsAConflictWhileTheStackLockIsHeld(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "villa"), 0o700); err != nil {
		t.Fatal(err)
	}
	held, err := stacklock.Acquire(filepath.Join(dir, "villa", stacklock.FileName))
	if err != nil {
		t.Fatal(err)
	}
	f := residentWithSlot(t, busyguard.Verdict{})
	add, rm, rec := f.seams()
	if res := add("third-model"); res.Outcome != dashboard.OutcomeConflict {
		t.Errorf("add while the lock is held = %+v, want conflict", res)
	}
	if res := rm(testCandidate, false); res.Outcome != dashboard.OutcomeConflict {
		t.Errorf("remove while the lock is held = %+v, want conflict", res)
	}
	if rec.mutated() {
		t.Errorf("a change ran while another process held the stack lock: %+v", rec)
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	if res := rm(testCandidate, false); res.Outcome != dashboard.OutcomeRemoved {
		t.Errorf("remove once the lock is free = %+v, want removed", res)
	}
}

// mustUnit is the slot's unit name.
func mustUnit(t *testing.T, id string) string {
	t.Helper()
	name, err := orchestrate.ResidentUnitName(id)
	if err != nil {
		t.Fatalf("ResidentUnitName(%q): %v", id, err)
	}
	return name
}
