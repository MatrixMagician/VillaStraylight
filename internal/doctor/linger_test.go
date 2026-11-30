package doctor

import (
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/preflight"
)

// TestLingerFindingFollowsTheBoundCheck guards ADR-0017's PRE-03 binding: doctor
// folds the preflight lingering check verbatim, so a WARN stays a WARN carrying
// preflight's remediation text, and a PASS stays a PASS. It is unconditional: the
// default config (no subsystem on) still carries it.
func TestLingerFindingFollowsTheBoundCheck(t *testing.T) {
	const remediation = "Enable lingering so services survive logout/reboot: `loginctl enable-linger me`."
	cases := []struct {
		name       string
		result     preflight.CheckResult
		wantStatus string
	}{
		{"warn", preflight.CheckResult{ID: "PRE-03", Name: "User lingering enabled", Tier: preflight.TierWarn,
			Status: preflight.StatusWarn, Detail: "Linger=no", Remediation: remediation}, statusWarn},
		{"pass", preflight.CheckResult{ID: "PRE-03", Name: "User lingering enabled", Tier: preflight.TierWarn,
			Status: preflight.StatusPass, Detail: "Linger=yes"}, statusPass},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newDoctorDeps()
			r.RunLingerChecks = func() []preflight.CheckResult { return []preflight.CheckResult{tc.result} }
			f, ok := findingByID(r.aggregate(), "PRE-03")
			if !ok {
				t.Fatal("no PRE-03 finding with the default config")
			}
			if f.Status != tc.wantStatus {
				t.Errorf("status = %s, want %s", f.Status, tc.wantStatus)
			}
			if f.Remediation != tc.result.Remediation {
				t.Errorf("remediation = %q, want preflight's %q", f.Remediation, tc.result.Remediation)
			}
		})
	}
}
