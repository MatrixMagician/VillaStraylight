package doctor

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
)

// TestBuiltImagesFindingNamesTheMissingBuild: a villa-built image is built on each
// host (ADR-0052), so after an upgrade the image a rendered unit names can be
// absent, and every stack apply refuses until it is built. Doctor says which unit,
// which reference, and the command that builds it: a BLOCK FAIL while one is
// absent, a PASS once every one is held, a WARN when the store cannot be read, and
// nothing at all when no rendered unit names a villa-built image.
func TestBuiltImagesFindingNamesTheMissingBuild(t *testing.T) {
	const ref = "localhost/villa-stt:v1.9.6@sha256:a7"
	stt := orchestrate.Unit{Name: "villa-stt.container", Text: "[Container]\nImage=" + ref + "\n"}
	cases := []struct {
		name       string
		images     []BuiltImage
		err        error
		wantStatus string
		wantTier   string
		wantIn     []string
	}{
		{"absent", []BuiltImage{{Unit: stt.Name, Ref: ref, Build: "villa build voice"}}, nil, statusFail, tierBlock,
			[]string{"villa-stt.container", ref, "villa build voice"}},
		{"held", []BuiltImage{{Unit: stt.Name, Ref: ref, Build: "villa build voice", Held: true}}, nil, statusPass, tierBlock,
			[]string{"villa-stt.container"}},
		{"unreadable store", nil, errors.New("podman: no socket"), statusWarn, tierWarn, []string{"no socket"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newDoctorDeps()
			d.render(orchestrate.Unit{Name: inferenceUnitName(), Text: servedUnit}, stt)
			d.units[stt.Name] = stt.Text
			var handed []string
			d.BuiltImages = func(units []orchestrate.Unit) ([]BuiltImage, error) {
				for _, u := range units {
					handed = append(handed, u.Name)
				}
				return tc.images, tc.err
			}
			r := d.aggregate()
			f, ok := findingByID(r, "built-images")
			if !ok {
				t.Fatalf("no built-images finding; findings: %+v", r.Findings)
			}
			if f.Status != tc.wantStatus || f.Tier != tc.wantTier {
				t.Errorf("(status, tier) = (%s, %s), want (%s, %s): %+v", f.Status, f.Tier, tc.wantStatus, tc.wantTier, f)
			}
			for _, want := range tc.wantIn {
				if !strings.Contains(f.Detail+" "+f.Remediation, want) {
					t.Errorf("finding does not name %q: %+v", want, f)
				}
			}
			if f.Status != statusPass && f.Remediation == "" {
				t.Errorf("a non-PASS finding carries no remediation: %+v", f)
			}
			if !slices.Contains(handed, stt.Name) {
				t.Errorf("BuiltImages was handed %v, want the rendered units", handed)
			}
			if tc.wantStatus == statusFail && r.Overall != statusFail {
				t.Errorf("Overall = %s, want FAIL while a villa-built image is absent", r.Overall)
			}
		})
	}

	d := newDoctorDeps()
	d.BuiltImages = func([]orchestrate.Unit) ([]BuiltImage, error) { return nil, nil }
	if f, ok := findingByID(d.aggregate(), "built-images"); ok {
		t.Errorf("a render naming no villa-built image emitted %+v", f)
	}
}
