package main

// dashboard_doctor.go binds the dashboard's /api/doctor seam to doctor.Aggregate. The
// dashboard polls, so the run is a poll-safe one: Deps.SkipDrivers keeps the five
// workload proofs and the sandbox microVM probe out of it, and nothing here starts,
// stops or restarts a unit or writes a file (doctor is read-only, ADR-0017). The
// config is loaded per run, so an edit shows on the next uncached request.

import (
	"context"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/dashboard"
	"github.com/MatrixMagician/VillaStraylight/internal/doctor"
)

// liveDoctorView is the dashboard's Doctor seam. A config or host that cannot be read
// is the zero view (unavailable), which the dashboard does not cache.
func liveDoctorView(ctx context.Context) func() dashboard.DoctorView {
	return func() dashboard.DoctorView {
		cfg, err := config.LoadVilla()
		if err != nil {
			return dashboard.DoctorView{}
		}
		deps, err := liveDoctorDeps(ctx, cfg)
		if err != nil {
			return dashboard.DoctorView{}
		}
		return pollDoctor(cfg, deps)
	}
}

// pollDoctor folds one drivers-skipped doctor run into the Needs attention view: the
// non-PASS findings in doctor's order, the count of all findings, and the flag that
// says the proofs did not run.
func pollDoctor(cfg config.VillaConfig, deps doctor.Deps) dashboard.DoctorView {
	deps.SkipDrivers = true
	report := doctor.Aggregate(cfg, deps)
	view := dashboard.DoctorView{
		Available:     true,
		Overall:       report.Overall,
		Checked:       len(report.Findings),
		ProofsSkipped: true,
		Findings:      []dashboard.DoctorFinding{},
	}
	for _, f := range report.Findings {
		if f.Status == "PASS" {
			continue
		}
		view.Findings = append(view.Findings, dashboard.DoctorFinding{
			ID: f.ID, Name: f.Name, Tier: f.Tier, Status: f.Status,
			Detail: f.Detail, Remediation: f.Remediation, Provenance: f.Provenance,
		})
	}
	return view
}
