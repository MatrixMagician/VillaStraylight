package doctor

// skills.go is the skills finding (ADR-0051): a skill the operator approved whose
// bytes have since changed is not mounted into a task, and nothing else says so
// until a task runs without it. Doctor reads and never writes, and the check is
// the same hash the launch compares, so the two cannot disagree.

import (
	"fmt"
	"strings"

	"github.com/MatrixMagician/VillaStraylight/internal/skill"
)

// skillsFinding folds the skills directory against the approvals. No approved
// skill and no problem is no finding, never a PASS-by-default.
func (d Deps) skillsFinding() (Finding, bool) {
	if d.ApprovedSkills == nil {
		return Finding{}, false
	}
	f := Finding{
		ID:         "skills",
		Name:       "Approved skills",
		Tier:       tierWarn,
		Provenance: "skills.json against the skills directory (ADR-0051)",
	}
	rows, err := d.ApprovedSkills()
	if err != nil {
		f.Status = statusWarn
		f.Detail = "could not read whether the approved skills still match what was approved: " + err.Error()
		f.Remediation = "check the permissions of the skills directory under the villa config directory, then re-run `villa doctor`"
		f.Raw = err.Error()
		return f, true
	}
	var changed, unreadable, ok []string
	var fixes []string
	for _, r := range rows {
		switch r.Verdict {
		case skill.Changed:
			changed = append(changed, r.Name+" (changed since it was approved)")
			fixes = append(fixes, "run `villa skill approve "+r.Name+"` if the edit is intended")
		case skill.Missing:
			changed = append(changed, r.Name+" (approved, but its directory is gone)")
			fixes = append(fixes, "run `villa skill revoke "+r.Name+"`, or restore the directory")
		case skill.Unreadable:
			unreadable = append(unreadable, fmt.Sprintf("%s (%s)", r.Name, r.Err))
			fixes = append(fixes, "fix the permissions of the "+r.Name+" skill directory")
		case skill.Approved:
			ok = append(ok, r.Name)
		}
	}
	switch {
	case len(changed) == 0 && len(unreadable) == 0 && len(ok) == 0:
		return Finding{}, false
	case len(changed) == 0 && len(unreadable) == 0:
		f.Status = statusPass
		f.Detail = "every approved skill matches its approval: " + strings.Join(ok, ", ")
		return f, true
	}
	f.Status = statusWarn
	var detail []string
	if len(changed) > 0 {
		detail = append(detail, "not mounted into tasks: "+strings.Join(changed, "; "))
	}
	if len(unreadable) > 0 {
		detail = append(detail, "could not be read: "+strings.Join(unreadable, "; "))
	}
	f.Detail = strings.Join(detail, ". ")
	f.Remediation = strings.Join(fixes, "; ")
	return f, true
}
