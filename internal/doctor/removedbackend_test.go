package doctor

import (
	"strings"
	"testing"
)

// TestRemovedBackendWarnsUntilApplied guards ADR-0048's doctor half: while
// config.toml still names a removed backend, doctor WARNs naming it and the command
// that applies rocm; once the apply has written rocm, the finding is gone and the
// verdict is the clean run's.
func TestRemovedBackendWarnsUntilApplied(t *testing.T) {
	clean := rocmDoctorDeps().aggregate()
	for _, name := range []string{"rocm-7.2.4", "rocm-6.4.4", "rocm-6.4.4-rocwmma", "vulkan"} { // ADR-0048
		t.Run(name, func(t *testing.T) {
			before := rocmDoctorDeps()
			before.cfg.RemovedBackend = name
			r := before.aggregate()
			f, ok := findingByID(r, "backend")
			if !ok || f.Status != statusWarn {
				t.Fatalf("finding %+v (present %v), want a WARN", f, ok)
			}
			if !strings.Contains(f.Detail, `"`+name+`"`) || !strings.Contains(f.Remediation, "villa up") {
				t.Errorf("finding must name %q and `villa up`: %+v", name, f)
			}
			if r.Overall == statusPass {
				t.Errorf("Overall = PASS with an unapplied migration")
			}

			after := rocmDoctorDeps().aggregate()
			if hasFinding(after, "backend") || after.Overall != clean.Overall {
				t.Errorf("after the apply: backend finding %v, Overall %s, want none and %s",
					hasFinding(after, "backend"), after.Overall, clean.Overall)
			}
		})
	}
}
