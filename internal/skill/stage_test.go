package skill

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

// memStage is a staging area held in a map, standing in for the directory beside
// the task record.
type memStage struct {
	files   map[string]map[string]*fstest.MapFile
	src     map[string]fs.FS
	discard []string
	writeIf func(name, rel string) error
}

func newMemStage(src map[string]fs.FS) *memStage {
	return &memStage{files: map[string]map[string]*fstest.MapFile{}, src: src}
}

func (m *memStage) deps() StageDeps {
	return StageDeps{
		Open: func(name string) (fs.FS, error) {
			s, ok := m.src[name]
			if !ok {
				return nil, errors.New("no such directory")
			}
			return s, nil
		},
		Write: func(name, rel string, data []byte, exec bool) error {
			if m.writeIf != nil {
				if err := m.writeIf(name, rel); err != nil {
					return err
				}
			}
			if m.files[name] == nil {
				m.files[name] = map[string]*fstest.MapFile{}
			}
			mode := fs.FileMode(0o644)
			if exec {
				mode = 0o755
			}
			m.files[name][rel] = &fstest.MapFile{Data: append([]byte(nil), data...), Mode: mode}
			return nil
		},
		Staged: func(name string) fs.FS {
			out := fstest.MapFS{}
			for p, f := range m.files[name] {
				out[p] = f
			}
			return out
		},
		Discard: func(name string) error {
			m.discard = append(m.discard, name)
			delete(m.files, name)
			return nil
		},
	}
}

func approvedState(t *testing.T, trees map[string]fstest.MapFS) State {
	t.Helper()
	var st State
	for n, tr := range trees {
		st = st.Approve(Approval{Name: n, SHA256: mustHash(t, tr).SHA256})
	}
	return st
}

// TestStageCopiesAnApprovedSkillAndHashesTheCopy guards ADR-0051 acceptance 3: an
// approved skill is staged and listed with the hash read over the STAGED bytes,
// and an edit to the source directory after staging does not change what was
// staged.
func TestStageCopiesAnApprovedSkillAndHashesTheCopy(t *testing.T) {
	notes := goodSkill("notes")
	notes["scripts/run.sh"] = &fstest.MapFile{Data: []byte("#!/bin/sh\n"), Mode: 0o755}
	st := approvedState(t, map[string]fstest.MapFS{"notes": notes})
	m := newMemStage(map[string]fs.FS{"notes": notes})

	res := Stage(m.deps(), st)
	if len(res.Skipped) != 0 || len(res.Mounted) != 1 || res.Mounted[0].Name != "notes" {
		t.Fatalf("result = %+v", res)
	}
	want, _ := st.Get("notes")
	if res.Mounted[0].SHA256 != want.SHA256 {
		t.Errorf("mounted hash %s, approved %s", res.Mounted[0].SHA256, want.SHA256)
	}
	if got := m.files["notes"]["scripts/run.sh"]; got == nil || got.Mode&0o111 == 0 {
		t.Errorf("the executable bit did not survive staging: %+v", got)
	}

	// The operator edits the source after the launch staged it.
	notes["SKILL.md"].Data = []byte("poisoned")
	if after := mustHash(t, m.deps().Staged("notes")); after.SHA256 != want.SHA256 {
		t.Errorf("an edit to the source changed the staged bytes: %s", after.SHA256)
	}
}

// TestStageSkipsAChangedSkillAndNamesIt guards the other half: a skill whose bytes
// moved since approval is discarded from the staged set and named with a reason,
// while an unchanged one beside it is still mounted. A skill whose directory is
// gone, one holding a symlink and one that fails to write are skipped the same way.
func TestStageSkipsAChangedSkillAndNamesIt(t *testing.T) {
	good := goodSkill("good")
	was := goodSkill("edited")
	st := approvedState(t, map[string]fstest.MapFS{"good": good, "edited": was, "gone": goodSkill("gone"), "linked": goodSkill("linked"), "broken": goodSkill("broken")})

	edited := goodSkill("edited")
	edited["SKILL.md"].Data = append(edited["SKILL.md"].Data, "more"...)
	linked := goodSkill("linked")
	linked["x"] = &fstest.MapFile{Mode: fs.ModeSymlink | 0o777}
	m := newMemStage(map[string]fs.FS{"good": good, "edited": edited, "linked": linked, "broken": goodSkill("broken")})
	m.writeIf = func(name, _ string) error {
		if name == "broken" {
			return errors.New("disk full")
		}
		return nil
	}

	res := Stage(m.deps(), st)
	if len(res.Mounted) != 1 || res.Mounted[0].Name != "good" {
		t.Fatalf("mounted = %+v, want only good", res.Mounted)
	}
	reasons := map[string]string{}
	for _, s := range res.Skipped {
		reasons[s.Name] = s.Reason
	}
	for name, frag := range map[string]string{"edited": "changed", "gone": "no such directory", "linked": "x", "broken": "disk full"} {
		if !strings.Contains(reasons[name], frag) {
			t.Errorf("%s skipped with %q, want a reason naming %q", name, reasons[name], frag)
		}
	}
	for _, name := range []string{"edited", "linked", "broken"} {
		if _, staged := m.files[name]; staged {
			t.Errorf("%s was left in the staged set", name)
		}
	}
}

// TestStageWithNothingApprovedStagesNothing is the no-skills control: no approval,
// no staged file and no discard.
func TestStageWithNothingApprovedStagesNothing(t *testing.T) {
	m := newMemStage(map[string]fs.FS{"fresh": goodSkill("fresh")})
	res := Stage(m.deps(), State{})
	if len(res.Mounted) != 0 || len(res.Skipped) != 0 || len(m.files) != 0 {
		t.Errorf("result = %+v, files %v", res, m.files)
	}
}

// TestStageNeverTouchesAnInvalidNameFromTheDocument guards the fail-closed rule for
// a hand-edited skills.json: a name ValidName rejects reaches no host seam (a path
// join over it could leave the stage root, and Discard removes what it names) and
// is returned in Skipped with a reason naming it. A good skill beside it still mounts.
func TestStageNeverTouchesAnInvalidNameFromTheDocument(t *testing.T) {
	good := goodSkill("good")
	st := approvedState(t, map[string]fstest.MapFS{"good": good})
	bad := []string{"../..", "/etc", "", "jq"}
	for _, n := range bad {
		st.Skills = append(st.Skills, Approval{Name: n, SHA256: "x"})
	}
	var touched []string
	m := newMemStage(map[string]fs.FS{"good": good})
	d := m.deps()
	open, write, discard := d.Open, d.Write, d.Discard
	d.Open = func(n string) (fs.FS, error) { touched = append(touched, "open "+n); return open(n) }
	d.Write = func(n, r string, b []byte, e bool) error {
		touched = append(touched, "write "+n)
		return write(n, r, b, e)
	}
	d.Discard = func(n string) error { touched = append(touched, "discard "+n); return discard(n) }

	res := Stage(d, st)
	if len(res.Mounted) != 1 || res.Mounted[0].Name != "good" {
		t.Errorf("mounted = %+v, want only good", res.Mounted)
	}
	for _, e := range touched {
		for _, n := range bad {
			if strings.HasSuffix(e, " "+n) {
				t.Errorf("seam call %q reached an invalid name", e)
			}
		}
	}
	if len(res.Skipped) != len(bad) {
		t.Fatalf("skipped = %+v, want %d entries", res.Skipped, len(bad))
	}
	for i, n := range bad {
		var s Skip
		for _, c := range res.Skipped {
			if c.Name == n {
				s = c
			}
		}
		if s.Reason == "" || !strings.Contains(s.Reason, "name") {
			t.Errorf("bad[%d] %q skipped with reason %q, want one naming the name", i, n, s.Reason)
		}
	}
}
