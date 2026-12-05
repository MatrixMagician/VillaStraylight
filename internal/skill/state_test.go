package skill

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
)

// memDeps is a buffer-backed jsonstore seam.
func memDeps() (Deps, *[]byte) {
	var buf []byte
	return Deps{
		WriteAll: func(b []byte) error { buf = append([]byte(nil), b...); return nil },
		ReadAll:  func() ([]byte, error) { return buf, nil },
	}, &buf
}

// TestStateRoundTripsAndFailsClosed guards skills.json: an approval survives a
// save and a load, re-approving a name replaces its hash, the list stays sorted,
// and an absent or corrupt file reads as no approvals, never as an approval.
func TestStateRoundTripsAndFailsClosed(t *testing.T) {
	d, buf := memDeps()
	st, err := Load(d)
	if err != nil || len(st.Skills) != 0 {
		t.Fatalf("absent store: %+v, %v", st, err)
	}
	st = st.Approve(Approval{Name: "zeta", SHA256: "aa", ApprovedAt: "2026-12-05T10:00:00Z"})
	st = st.Approve(Approval{Name: "alpha", SHA256: "bb", ApprovedAt: "2026-12-05T10:01:00Z"})
	st = st.Approve(Approval{Name: "zeta", SHA256: "cc", ApprovedAt: "2026-12-05T10:02:00Z"})
	if err := Save(d, st); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := Load(d)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got.Skills) != 2 || got.Skills[0].Name != "alpha" || got.Skills[1].Name != "zeta" || got.Skills[1].SHA256 != "cc" {
		t.Errorf("state = %+v, want alpha then zeta@cc", got.Skills)
	}
	if a, ok := got.Get("zeta"); !ok || a.SHA256 != "cc" {
		t.Errorf("Get(zeta) = %+v, %v", a, ok)
	}
	if _, ok := got.Get("nope"); ok {
		t.Error("Get found a name that was never approved")
	}

	*buf = []byte("{not json")
	if bad, err := Load(d); err != nil || len(bad.Skills) != 0 {
		t.Errorf("corrupt store: %+v, %v, want empty", bad, err)
	}
}

type fakeHost struct {
	trees map[string]fs.FS
	names []string
	err   error
}

func (h fakeHost) deps() ListDeps {
	return ListDeps{
		Names: func() ([]string, error) { return h.names, h.err },
		Open: func(name string) (fs.FS, error) {
			t, ok := h.trees[name]
			if !ok {
				return nil, errors.New("permission denied")
			}
			return t, nil
		},
	}
}

// TestStatusesClassifiesEveryDirectory guards `villa skill ls` and the doctor
// finding: a directory whose hash is the recorded one is approved, one whose bytes
// moved is changed, one never approved is unapproved, an approved name with no
// directory is missing, and a directory that cannot be read is unreadable (with the
// cause), never approved.
func TestStatusesClassifiesEveryDirectory(t *testing.T) {
	ok := goodSkill("ok")
	was := goodSkill("edited")
	now := goodSkill("edited")
	now["SKILL.md"] = &fstest.MapFile{Data: []byte(skillMD("edited") + "more\n"), Mode: 0o644}

	st := State{}
	st = st.Approve(Approval{Name: "ok", SHA256: mustHash(t, ok).SHA256})
	st = st.Approve(Approval{Name: "edited", SHA256: mustHash(t, was).SHA256})
	st = st.Approve(Approval{Name: "gone", SHA256: "ff"})
	st = st.Approve(Approval{Name: "locked", SHA256: "ee"})

	h := fakeHost{
		trees: map[string]fs.FS{"ok": ok, "edited": now, "fresh": goodSkill("fresh")},
		names: []string{"edited", "fresh", "locked", "ok"},
	}
	got, err := Statuses(h.deps(), st)
	if err != nil {
		t.Fatalf("Statuses: %v", err)
	}
	want := map[string]Verdict{"ok": Approved, "edited": Changed, "fresh": Unapproved, "gone": Missing, "locked": Unreadable}
	if len(got) != len(want) {
		t.Fatalf("statuses = %+v", got)
	}
	for _, s := range got {
		if want[s.Name] != s.Verdict {
			t.Errorf("%s = %s, want %s", s.Name, s.Verdict, want[s.Name])
		}
		if s.Verdict == Unreadable && s.Err == "" {
			t.Errorf("%s: an unreadable skill carries no cause", s.Name)
		}
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].Name >= got[i].Name {
			t.Errorf("statuses are not sorted by name: %+v", got)
		}
	}
}

// TestStatusesWithNoSkillsDirectoryIsEmpty guards "no skills directory is no
// finding": an absent directory is an empty list, while any other listing error is
// returned so the caller can say it could not tell.
func TestStatusesWithNoSkillsDirectoryIsEmpty(t *testing.T) {
	got, err := Statuses(fakeHost{}.deps(), State{})
	if err != nil || len(got) != 0 {
		t.Errorf("empty host: %+v, %v", got, err)
	}
	if _, err := Statuses(fakeHost{err: errors.New("permission denied")}.deps(), State{}); err == nil {
		t.Error("an unreadable skills directory was reported as empty")
	}
}

// TestRevokeRemovesOneApprovalAndReportsAnUnknownName guards the withdraw path:
// the named approval is gone, the others are kept in order, and a name with no
// approval is reported, never silently accepted.
func TestRevokeRemovesOneApprovalAndReportsAnUnknownName(t *testing.T) {
	st := State{}.Approve(Approval{Name: "b", SHA256: "bb"}).Approve(Approval{Name: "a", SHA256: "aa"})
	got, removed, ok := st.Revoke("b")
	if !ok || removed.SHA256 != "bb" {
		t.Fatalf("Revoke(b) = %+v, %v", removed, ok)
	}
	if len(got.Skills) != 1 || got.Skills[0].Name != "a" {
		t.Errorf("state after revoke = %+v, want only a", got.Skills)
	}
	if len(st.Skills) != 2 {
		t.Errorf("Revoke changed its receiver: %+v", st.Skills)
	}
	if _, _, ok := got.Revoke("b"); ok {
		t.Error("Revoke found an approval it already removed")
	}
}

// TestStatusesRefusesWhatApproveWouldRefuse guards `villa skill ls` and doctor
// against suggesting an approval that cannot succeed: a directory whose name
// approve rejects, or an unapproved one whose tree it rejects, is refused with
// the reason, while an unreadable one stays the typed-Unknown.
func TestStatusesRefusesWhatApproveWouldRefuse(t *testing.T) {
	linked := goodSkill("linked")
	linked["ref.txt"] = &fstest.MapFile{Mode: fs.ModeSymlink | 0o777}
	wrong := goodSkill("other-name")
	h := fakeHost{
		trees: map[string]fs.FS{"jq": goodSkill("jq"), "Bad_Name": goodSkill("Bad_Name"), "linked": linked, "wrong": wrong, "fresh": goodSkill("fresh")},
		names: []string{"Bad_Name", "fresh", "jq", "linked", "locked", "wrong"},
	}
	got, err := Statuses(h.deps(), State{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Verdict{"Bad_Name": Refused, "fresh": Unapproved, "jq": Refused, "linked": Refused, "locked": Unreadable, "wrong": Refused}
	for _, s := range got {
		if want[s.Name] != s.Verdict {
			t.Errorf("%s = %s, want %s", s.Name, s.Verdict, want[s.Name])
		}
		if s.Verdict == Refused && s.Err == "" {
			t.Errorf("%s: a refused skill carries no reason", s.Name)
		}
	}
}
