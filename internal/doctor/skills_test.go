package doctor

import (
	"errors"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/skill"
)

func skillsDeps(statuses []skill.Status, err error) *run {
	d := newDoctorDeps()
	d.cfg.WorkspaceAgent = true
	d.ApprovedSkills = func() ([]skill.Status, error) { return statuses, err }
	return d
}

// TestChangedSkillIsAWarnNamingItAndTheFix guards ADR-0051 acceptance 6: a skill
// edited after approval is not mounted, so doctor WARNs naming it and the command
// that approves the new bytes. A skill that was approved and has no directory
// is named the same way, and Overall is no longer PASS.
func TestChangedSkillIsAWarnNamingItAndTheFix(t *testing.T) {
	d := skillsDeps([]skill.Status{
		{Name: "notes", Verdict: skill.Approved},
		{Name: "ledger", Verdict: skill.Changed},
		{Name: "gone", Verdict: skill.Missing},
		{Name: "fresh", Verdict: skill.Unapproved},
	}, nil)
	r := d.aggregate()
	f, ok := findingByID(r, "skills")
	if !ok || f.Status != statusWarn || f.Tier != tierWarn {
		t.Fatalf("finding %+v (present %v), want a WARN", f, ok)
	}
	for _, want := range []string{"ledger", "gone", "villa skill approve ledger"} {
		if !strings.Contains(f.Detail+" "+f.Remediation, want) {
			t.Errorf("finding does not name %q: %+v", want, f)
		}
	}
	for _, not := range []string{"notes", "fresh"} {
		if strings.Contains(f.Detail, not) {
			t.Errorf("finding names %q, which is not a problem: %+v", not, f)
		}
	}
	if r.Overall == statusPass {
		t.Error("Overall = PASS with a changed skill")
	}
}

// TestUnreadableSkillsAreATypedUnknownWarn guards the typed-Unknown rule: a skills
// directory doctor could not list, or one skill it could not read, is a WARN that
// says so, never a PASS.
func TestUnreadableSkillsAreATypedUnknownWarn(t *testing.T) {
	for name, d := range map[string]*run{
		"the directory": skillsDeps(nil, errors.New("permission denied")),
		"one skill":     skillsDeps([]skill.Status{{Name: "notes", Verdict: skill.Unreadable, Err: "permission denied"}}, nil),
	} {
		t.Run(name, func(t *testing.T) {
			f, ok := findingByID(d.aggregate(), "skills")
			if !ok || f.Status != statusWarn {
				t.Fatalf("finding %+v (present %v), want a WARN", f, ok)
			}
			if !strings.Contains(f.Detail, "permission denied") || f.Remediation == "" {
				t.Errorf("finding does not carry the cause and a remediation: %+v", f)
			}
		})
	}
}

// TestApprovedSkillsThatMatchPassAndNoSkillsIsNoFinding guards the quiet cases: every
// approval matching is a PASS, and no skills at all, no seam, or the workspace
// agent off emits no finding.
func TestApprovedSkillsThatMatchPassAndNoSkillsIsNoFinding(t *testing.T) {
	ok := skillsDeps([]skill.Status{{Name: "notes", Verdict: skill.Approved}, {Name: "fresh", Verdict: skill.Unapproved}}, nil)
	if f, present := findingByID(ok.aggregate(), "skills"); !present || f.Status != statusPass {
		t.Errorf("matching approvals: %+v (present %v), want a PASS", f, present)
	}
	for name, d := range map[string]*run{
		"no skills":  skillsDeps(nil, nil),
		"only fresh": skillsDeps([]skill.Status{{Name: "fresh", Verdict: skill.Unapproved}}, nil),
		"no seam":    func() *run { d := skillsDeps(nil, nil); d.ApprovedSkills = nil; return d }(),
		"agent off": func() *run {
			d := skillsDeps([]skill.Status{{Name: "x", Verdict: skill.Changed}}, nil)
			d.cfg.WorkspaceAgent = false
			return d
		}(),
		"empty list": skillsDeps([]skill.Status{}, nil),
	} {
		if f, present := findingByID(d.aggregate(), "skills"); present {
			t.Errorf("%s: emitted %+v", name, f)
		}
	}
}

// TestSkillRemediationsEachSayOneThing guards the remediation text: a missing skill
// names the verb that withdraws the approval or restoring the directory, an
// unreadable one names the directory to fix, and neither reads as one run-on
// "run restore ..." sentence.
func TestSkillRemediationsEachSayOneThing(t *testing.T) {
	missing := skillsDeps([]skill.Status{{Name: "gone", Verdict: skill.Missing}}, nil)
	f, _ := findingByID(missing.aggregate(), "skills")
	if want := "run `villa skill revoke gone`, or restore the directory"; !strings.Contains(f.Remediation, want) {
		t.Errorf("missing remediation = %q, want it to contain %q", f.Remediation, want)
	}
	if strings.Contains(f.Remediation, "run restore") || strings.Contains(f.Remediation, "approve a skill of another name") {
		t.Errorf("missing remediation is the old run-on text: %q", f.Remediation)
	}

	unreadable := skillsDeps([]skill.Status{{Name: "notes", Verdict: skill.Unreadable, Err: "permission denied"}}, nil)
	f, _ = findingByID(unreadable.aggregate(), "skills")
	if want := "fix the permissions of the notes skill directory"; f.Remediation != want {
		t.Errorf("unreadable remediation = %q, want %q", f.Remediation, want)
	}
}
