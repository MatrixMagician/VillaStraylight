package main

// dashboard_resident.go binds the dashboard's resident-set controls (#466) to the code
// `villa model resident add|rm` runs. It adds no decision: residentDeps.add and .remove
// are the CLI's own cores, and the fit preview is residentset.Admit through the same
// admitCandidate the add calls. What lives here is the translation of the cmd tier's
// outcome into the dashboard's, and the preview's fold of one Admit answer per model.

import (
	"bytes"
	"context"
	"io"
	"strings"

	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/dashboard"
)

// residentSeams returns Config.ResidentAdd and Config.ResidentRemove over build, which
// yields the deps for one change. The frame takes the stack lock non-blocking here
// (tryStackLock, ADR-0010), as a dashboard model switch does, so a change while a CLI
// verb holds it is a conflict rather than a request left hanging.
func residentSeams(build func() *residentDeps) (
	add func(id string) dashboard.ResidentResult,
	remove func(id string, force bool) dashboard.ResidentResult,
) {
	run := func(do func(out, errOut io.Writer) residentResult) dashboard.ResidentResult {
		var out, errOut bytes.Buffer
		return residentOutcome(do(&out, &errOut), strings.TrimSpace(errOut.String()))
	}
	add = func(id string) dashboard.ResidentResult {
		d := build()
		d.Tx.Lock = tryStackLock
		return run(func(out, errOut io.Writer) residentResult { return d.add(out, errOut, id) })
	}
	remove = func(id string, force bool) dashboard.ResidentResult {
		d := build()
		d.Tx.Lock = tryStackLock
		d.Tx.Force = force
		return run(func(out, errOut io.Writer) residentResult { return d.remove(out, errOut, id) })
	}
	return add, remove
}

// residentOutcome folds one change's result into the dashboard's. stderr is what the
// change wrote to its error stream: a failure's report when the result carries no
// reason of its own, and otherwise the warnings of a change that went through.
func residentOutcome(r residentResult, stderr string) dashboard.ResidentResult {
	res := dashboard.ResidentResult{Model: r.model, Port: r.port, Reason: r.reason}
	switch r.kind {
	case resAdded:
		res.Outcome, res.Notes = dashboard.OutcomeAdded, stderr
	case resRemoved:
		res.Outcome, res.Notes = dashboard.OutcomeRemoved, stderr
	case resNoOp:
		res.Outcome = dashboard.OutcomeNoOp
	case resUnknown:
		res.Outcome = dashboard.OutcomeUnknown
	case resRefused:
		res.Outcome = dashboard.OutcomeRefused
	case resBusy:
		res.Outcome = dashboard.OutcomeBusy
		res.Active = r.busy.Active
		res.Reason = r.busy.Refusal(false)
	case resConflict:
		res.Outcome = dashboard.OutcomeConflict
	default:
		res.Outcome = dashboard.OutcomeFailed
		if res.Reason == "" {
			res.Reason = stderr
		}
	}
	return res
}

// liveResidentSeams is the dashboard's resident add and remove over the real host. The
// deps are built per change, so each one reads the config as it is then, and the pull
// an add may start is bound to the process context, like a switch's.
func liveResidentSeams(ctx context.Context) (
	add func(id string) dashboard.ResidentResult,
	remove func(id string, force bool) dashboard.ResidentResult,
) {
	return residentSeams(func() *residentDeps { return liveResidentDeps(ctx) })
}

// admitPreviewer sizes the resident set once for cfg and returns the fit preview for any
// catalog model: the verdict `villa model resident add <id>` would give right now.
// Nothing is written. A set that cannot be sized (a slot whose model left the catalog)
// answers unknown for every model rather than a verdict it cannot vouch for.
func (d *residentDeps) admitPreviewer(cfg config.VillaConfig) func(m catalog.Model) dashboard.AdmitView {
	unknown := dashboard.AdmitView{Verdict: dashboard.AdmitUnknown}
	base, err := d.residentBase(cfg)
	if err != nil {
		return func(catalog.Model) dashboard.AdmitView { return unknown }
	}
	return func(m catalog.Model) dashboard.AdmitView {
		rec := d.fit(m, 0)
		if rec.Model == "" {
			return unknown
		}
		adm, err := d.admitCandidate(cfg, base, m, rec)
		switch {
		case err != nil:
			return unknown
		case adm.refusal.Reason != "":
			return dashboard.AdmitView{
				Verdict:     dashboard.AdmitRefused,
				Reason:      string(adm.refusal.Reason),
				Remediation: adm.refusal.Remediation,
			}
		case adm.plan.NoOp:
			return dashboard.AdmitView{Verdict: dashboard.AdmitResident}
		}
		return dashboard.AdmitView{Verdict: dashboard.AdmitFits, LeftBytes: adm.left}
	}
}
