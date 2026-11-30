package main

// dashboard_doctor_test.go guards the /api/doctor seam: the dashboard polls doctor, so
// the view must come from a run that drives no workload, and must carry only what
// needs the operator.

import (
	"errors"
	"io/fs"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/doctor"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/preflight"
	"github.com/MatrixMagician/VillaStraylight/internal/status"
	"github.com/MatrixMagician/VillaStraylight/internal/verifystate"
)

// TestPollDoctorProjectsNonPassAndDrivesNoProof runs a fake host with a CPU-fallback
// offload (a BLOCK) and an unreadable unit dir (a WARN) under a config with memory on.
// The view must carry both findings with their remediation and provenance, drop every
// PASS, count all that ran, say the proofs were skipped, and never call the embed-load
// proof that `villa doctor` would drive.
func TestPollDoctorProjectsNonPassAndDrivesNoProof(t *testing.T) {
	proofRan := false
	deps := doctor.Deps{
		Probe: func() detect.HostProfile { return detect.HostProfile{} },
		StatusReport: func() status.Report {
			return status.Report{
				LoopbackOnly: true,
				Services: []status.ServiceStatus{{
					Service: "villa-llama.service", Active: "active", Health: status.HealthReady,
					Offload:        inference.Verdict{Status: inference.StatusFail, Detail: "weights in system RAM", Remediation: "run `villa backend set rocm`"},
					OffloadApplies: true,
				}},
			}
		},
		IsActive:             func(string) (string, error) { return "inactive", nil },
		ReadVerifyState:      func() *verifystate.State { return &verifystate.State{} },
		RunLingerChecks:      func() []preflight.CheckResult { return nil },
		RunMemoryChecks:      func(detect.HostProfile, preflight.MemoryGateInput) []preflight.CheckResult { return nil },
		ResidencyUnderLoad:   func() inference.Verdict { proofRan = true; return inference.Verdict{} },
		UnitDirExists:        func() (bool, error) { return false, nil },
		ReadUnit:             func(string) ([]byte, error) { return nil, fs.ErrNotExist },
		RenderUnits:          func(config.VillaConfig, string) ([]orchestrate.Unit, error) { return nil, nil },
		RunningVilla:         func() string { return "/usr/local/bin/villa" },
		ContainerNetworks:    func() (map[string][]string, error) { return nil, errors.New("podman not reachable") },
		NetworkInternal:      func() (map[string]bool, error) { return nil, errors.New("podman not reachable") },
		ReadToolsVerifyState: func() *verifystate.State { return nil },
	}
	cfg := config.VillaConfig{Backend: "rocm", MemoryEnabled: true}

	v := pollDoctor(cfg, deps)

	if proofRan {
		t.Error("the poll drove the embed-load proof")
	}
	if !v.Available || !v.ProofsSkipped || v.Overall != "FAIL" {
		t.Errorf("view = available %v, proofs_skipped %v, overall %q; want true, true, FAIL", v.Available, v.ProofsSkipped, v.Overall)
	}
	byID := map[string]string{}
	for _, f := range v.Findings {
		if f.Status == "PASS" {
			t.Errorf("PASS finding %s reached the panel", f.ID)
		}
		if f.Remediation == "" {
			t.Errorf("finding %s lost its remediation: %+v", f.ID, f)
		}
		if f.ID == "drift" && f.Provenance == "" {
			t.Errorf("drift finding lost its provenance: %+v", f)
		}
		byID[f.ID] = f.Tier
	}
	if byID["offload:villa-llama.service"] != "BLOCK" && byID["offload"] != "BLOCK" {
		t.Errorf("no BLOCK offload finding in %v", byID)
	}
	if byID["drift"] != "WARN" {
		t.Errorf("no WARN drift finding in %v", byID)
	}
	if v.Checked <= len(v.Findings) {
		t.Errorf("Checked = %d with %d non-PASS findings; PASS findings must count", v.Checked, len(v.Findings))
	}
}
