package main

// dashboard_bench.go projects the bench-report and eval-baseline stores into the
// dashboard's BenchView. The stores are read here, in the command tier, so
// internal/dashboard imports neither (CLAUDE.md). Reads only: nothing here writes.

import (
	"github.com/MatrixMagician/VillaStraylight/internal/benchstore"
	"github.com/MatrixMagician/VillaStraylight/internal/dashboard"
	"github.com/MatrixMagician/VillaStraylight/internal/eval"
	"github.com/MatrixMagician/VillaStraylight/internal/evalstore"
)

// benchPanelReports is how many of the most recent bench reports the panel shows.
const benchPanelReports = 20

// liveBenchView reads the two stores on this host.
func liveBenchView() dashboard.BenchView {
	return projectBench(liveBenchstoreDeps(), liveEvalDeps().store, benchPanelReports)
}

// projectBench folds the stores into the panel's read-model: the last n reports,
// newest first, and every eval baseline. An absent or unreadable store projects to
// an empty list, so the panel shows its empty state and never an error.
func projectBench(bd benchstore.Deps, ed evalstore.Deps, n int) dashboard.BenchView {
	view := dashboard.BenchView{Reports: []dashboard.BenchRow{}, Evals: []dashboard.EvalRow{}}
	if bd.ReadAll != nil {
		reports, _ := benchstore.Load(bd)
		for i := len(reports) - 1; i >= 0 && len(view.Reports) < n; i-- {
			view.Reports = append(view.Reports, benchRow(reports[i]))
		}
	}
	if ed.ReadAll != nil {
		doc, _ := evalstore.Load(ed)
		for _, b := range doc.Baselines {
			view.Evals = append(view.Evals, evalRow(b))
		}
	}
	return view
}

// benchRow narrows one saved report. An ab report shows its B side, the same side
// benchstore.Compare reads.
func benchRow(r benchstore.SavedReport) dashboard.BenchRow {
	var side benchstore.SavedSide
	switch {
	case r.Single != nil:
		side = *r.Single
	case r.AB != nil:
		side = r.AB.B
	}
	backend := side.Backend
	if backend == "" {
		backend = r.Fingerprint.Backend
	}
	return dashboard.BenchRow{
		CapturedAt:  r.CapturedAt,
		Model:       r.Fingerprint.Model,
		Quant:       r.Fingerprint.Quant,
		Backend:     backend,
		Speculation: r.Fingerprint.Speculation,
		PP:          side.PromptPerSec,
		TG:          side.PredictedPerSec,
		Kernel:      r.Fingerprint.KernelVersion,
		Void:        r.VoidExhausted,
	}
}

// evalRow narrows one baseline: the verdict is "fail" when any case failed,
// "incomplete" when a case got no reply (an unconducted case is never a pass),
// else "pass".
func evalRow(b eval.Baseline) dashboard.EvalRow {
	row := dashboard.EvalRow{
		Model:        b.Key.Model,
		Quant:        b.Key.Quant,
		SuiteVersion: b.Key.SuiteVersion,
		Backend:      b.Provenance.Backend,
	}
	for _, res := range b.Results {
		switch res.Status {
		case eval.Passed:
			row.Passed++
		case eval.Failed:
			row.Failed++
		case eval.Unconducted:
			row.Unconducted++
		case eval.Skipped:
			row.Skipped++
		}
	}
	switch {
	case row.Failed > 0:
		row.Verdict = "fail"
	case row.Unconducted > 0:
		row.Verdict = "incomplete"
	default:
		row.Verdict = "pass"
	}
	return row
}
