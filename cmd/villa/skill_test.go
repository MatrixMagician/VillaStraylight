package main

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/skill"
)

// fakeSkillDeps is an in-memory skills directory and skills.json.
func fakeSkillDeps(trees map[string]fs.FS) (*skillDeps, *skill.State) {
	var saved skill.State
	var names []string
	for n := range trees {
		names = append(names, n)
	}
	return &skillDeps{
		load: func() (skill.State, error) { return saved, nil },
		save: func(s skill.State) error { saved = s; return nil },
		list: skill.ListDeps{
			Names: func() ([]string, error) { return names, nil },
			Open: func(n string) (fs.FS, error) {
				if t, ok := trees[n]; ok {
					return t, nil
				}
				return nil, errors.New("no such skill directory")
			},
		},
		now: func() time.Time { return time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC) },
	}, &saved
}

func skillTree(name, body string) fstest.MapFS {
	return fstest.MapFS{
		"SKILL.md":   &fstest.MapFile{Data: []byte("---\nname: " + name + "\ndescription: d\n---\n" + body), Mode: 0o644},
		"scripts/go": &fstest.MapFile{Data: []byte("#!/bin/sh\n"), Mode: 0o755},
	}
}

// TestSkillApproveRecordsTheHashAndPrintsWhatItCovers guards ADR-0051's approve
// verb: it prints the file list and the hash it recorded, and skills.json then
// holds that hash for the name.
func TestSkillApproveRecordsTheHashAndPrintsWhatItCovers(t *testing.T) {
	d, saved := fakeSkillDeps(map[string]fs.FS{"notes": skillTree("notes", "v1")})
	cmd, out, errOut := lifecycleTestCmd()

	if code := runSkillApprove(cmd, "notes", d); code != exitPass {
		t.Fatalf("exit = %d, stderr %q", code, errOut.String())
	}
	rec, ok := saved.Get("notes")
	if !ok || len(rec.SHA256) != 64 || rec.ApprovedAt != "2026-12-05T10:00:00Z" {
		t.Fatalf("recorded %+v, %v", rec, ok)
	}
	for _, want := range []string{"SKILL.md", "scripts/go", "executable", rec.SHA256} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output does not show %q:\n%s", want, out.String())
		}
	}
}

// TestSkillApproveRefusesAndRecordsNothing guards the refusal path: a skill with a
// symlink exits blocked, names the path on stderr and leaves skills.json empty.
func TestSkillApproveRefusesAndRecordsNothing(t *testing.T) {
	tree := skillTree("notes", "v1")
	tree["scripts/link"] = &fstest.MapFile{Mode: fs.ModeSymlink | 0o777}
	d, saved := fakeSkillDeps(map[string]fs.FS{"notes": tree})
	cmd, _, errOut := lifecycleTestCmd()

	if code := runSkillApprove(cmd, "notes", d); code != exitBlocked {
		t.Fatalf("exit = %d, want %d", code, exitBlocked)
	}
	if !strings.Contains(errOut.String(), "scripts/link") {
		t.Errorf("stderr %q does not name the symlink", errOut.String())
	}
	if len(saved.Skills) != 0 {
		t.Errorf("a refused skill was recorded: %+v", saved.Skills)
	}
	if code := runSkillApprove(cmd, "ghost", d); code != exitBlocked {
		t.Errorf("approving a name with no directory exited %d", code)
	}
}

// TestSkillLsShowsApprovedChangedAndUnapproved guards ls: each directory with its
// state, and the command that resolves a changed or unapproved one.
func TestSkillLsShowsApprovedChangedAndUnapproved(t *testing.T) {
	d, saved := fakeSkillDeps(map[string]fs.FS{"notes": skillTree("notes", "v1"), "other": skillTree("other", "v1")})
	cmd, _, _ := lifecycleTestCmd()
	for _, n := range []string{"notes", "other"} {
		if code := runSkillApprove(cmd, n, d); code != exitPass {
			t.Fatalf("approve %s: %d", n, code)
		}
	}
	trees := map[string]fs.FS{"notes": skillTree("notes", "v1"), "other": skillTree("other", "EDITED"), "new": skillTree("new", "v1")}
	d.list.Names = func() ([]string, error) { return []string{"new", "notes", "other"}, nil }
	d.list.Open = func(n string) (fs.FS, error) { return trees[n], nil }
	_ = saved

	lsCmd, out, _ := lifecycleTestCmd()
	if code := runSkillLs(lsCmd, false, d); code != exitPass {
		t.Fatalf("ls exit = %d", code)
	}
	got := out.String()
	for _, want := range []string{"notes", "approved", "other", "changed", "new", "unapproved", "villa skill approve"} {
		if !strings.Contains(got, want) {
			t.Errorf("ls output lacks %q:\n%s", want, got)
		}
	}

	empty, _ := fakeSkillDeps(nil)
	emptyCmd, emptyOut, _ := lifecycleTestCmd()
	if code := runSkillLs(emptyCmd, false, empty); code != exitPass || !strings.Contains(emptyOut.String(), "no skills") {
		t.Errorf("empty ls: exit %d, %q", code, emptyOut.String())
	}
}

// TestSkillRevokeWithdrawsAnApprovalAndSaysWhat guards the withdraw verb: it
// removes the approval of a skill whose directory is gone, prints the name and the
// hash it removed, and refuses a name that has no approval without writing.
func TestSkillRevokeWithdrawsAnApprovalAndSaysWhat(t *testing.T) {
	d, saved := fakeSkillDeps(map[string]fs.FS{"notes": skillTree("notes", "v1"), "other": skillTree("other", "v1")})
	cmd, _, _ := lifecycleTestCmd()
	for _, n := range []string{"notes", "other"} {
		runSkillApprove(cmd, n, d)
	}
	hash := saved.Skills[0].SHA256
	d.list.Names = func() ([]string, error) { return []string{"other"}, nil } // notes is deleted

	revCmd, out, errOut := lifecycleTestCmd()
	if code := runSkillRevoke(revCmd, "notes", d); code != exitPass {
		t.Fatalf("exit = %d, stderr %q", code, errOut.String())
	}
	for _, want := range []string{"revoked notes", hash} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if len(saved.Skills) != 1 || saved.Skills[0].Name != "other" {
		t.Errorf("skills.json after revoke = %+v, want only other", saved.Skills)
	}

	before := len(saved.Skills)
	nopeCmd, _, nopeErr := lifecycleTestCmd()
	if code := runSkillRevoke(nopeCmd, "notes", d); code != exitBlocked {
		t.Errorf("revoking an unapproved name exited %d, want %d", code, exitBlocked)
	}
	if !strings.Contains(nopeErr.String(), "no approval") || len(saved.Skills) != before {
		t.Errorf("stderr %q, skills %+v: want a refusal that names the missing approval and writes nothing", nopeErr.String(), saved.Skills)
	}
}

// TestSkillLsDoesNotOfferToApproveWhatApproveRefuses guards ls: a directory named
// jq is listed as refused with the reason and no suggested command.
func TestSkillLsDoesNotOfferToApproveWhatApproveRefuses(t *testing.T) {
	d, _ := fakeSkillDeps(map[string]fs.FS{"jq": skillTree("jq", "v1"), "fresh": skillTree("fresh", "v1")})
	cmd, out, _ := lifecycleTestCmd()
	if code := runSkillLs(cmd, false, d); code != exitPass {
		t.Fatalf("exit = %d", code)
	}
	var jqLine string
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(l, "jq") {
			jqLine = l
		}
	}
	if !strings.Contains(jqLine, "refused") || !strings.Contains(jqLine, "embedded") || strings.Contains(jqLine, "villa skill approve") {
		t.Errorf("jq line = %q, want refused with the reason and no approve suggestion", jqLine)
	}
	if !strings.Contains(out.String(), "villa skill approve fresh") {
		t.Errorf("a valid unapproved skill lost its suggestion:\n%s", out.String())
	}
}

// TestSkillLsJSONGolden freezes `villa skill ls --json` (schema 1): every verdict,
// the reason only where there is one, and an empty list as [] rather than null.
// --json is a persistent root flag, so ls accepts it and must honor it.
func TestSkillLsJSONGolden(t *testing.T) {
	d, _ := fakeSkillDeps(map[string]fs.FS{"notes": skillTree("notes", "v1"), "other": skillTree("other", "v1"), "jq": skillTree("jq", "v1"), "fresh": skillTree("fresh", "v1")})
	cmd, _, _ := lifecycleTestCmd()
	runSkillApprove(cmd, "notes", d)
	runSkillApprove(cmd, "other", d)
	d.list.Names = func() ([]string, error) { return []string{"fresh", "jq", "notes", "other"}, nil }
	edited := map[string]fs.FS{"notes": skillTree("notes", "v1"), "other": skillTree("other", "EDITED"), "jq": skillTree("jq", "v1"), "fresh": skillTree("fresh", "v1")}
	d.list.Open = func(n string) (fs.FS, error) { return edited[n], nil }

	lsCmd, out, errOut := lifecycleTestCmd()
	if code := runSkillLs(lsCmd, true, d); code != exitPass {
		t.Fatalf("exit = %d, stderr %q", code, errOut.String())
	}
	assertGolden(t, "skill-ls.golden.json", out.Bytes())

	empty, _ := fakeSkillDeps(nil)
	emptyCmd, emptyOut, _ := lifecycleTestCmd()
	if code := runSkillLs(emptyCmd, true, empty); code != exitPass || !strings.Contains(emptyOut.String(), `"skills": []`) {
		t.Errorf("empty --json: exit %d, %q", code, emptyOut.String())
	}
}
