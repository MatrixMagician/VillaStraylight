package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/skill"
)

// writeSkill lays one skill directory down under dir for the staging tests.
func writeSkill(t *testing.T, dir, name, body string) {
	t.Helper()
	root := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nname: " + name + "\ndescription: d\n---\n" + body
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "scripts", "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func approveOnDisk(t *testing.T, skillsDir string, st skill.State, name string) skill.State {
	t.Helper()
	tr, err := skill.Check(name, os.DirFS(filepath.Join(skillsDir, name)))
	if err != nil {
		t.Fatalf("Check %s: %v", name, err)
	}
	return st.Approve(skill.Approval{Name: name, SHA256: tr.SHA256})
}

// TestStageSkillsOnDiskCopiesApprovedAndDropsEdited guards the live staging
// (ADR-0051): the staged directory sits beside the task record, holds the approved
// skill's bytes with its executable bit, leaves the edited skill out and names it,
// and an edit to the source afterwards does not reach the staged copy.
func TestStageSkillsOnDiskCopiesApprovedAndDropsEdited(t *testing.T) {
	data := t.TempDir()
	skills := filepath.Join(t.TempDir(), "skills")
	writeSkill(t, skills, "notes", "v1")
	writeSkill(t, skills, "edited", "v1")
	var st skill.State
	st = approveOnDisk(t, skills, st, "notes")
	st = approveOnDisk(t, skills, st, "edited")
	writeSkill(t, skills, "edited", "TAMPERED")

	stageRoot := filepath.Join(data, "tasks", "20260910-120115-4f2a.skills")
	got, err := stageSkillsOnDisk(st, liveOpenSkillAt(skills), data, stageRoot)
	if err != nil {
		t.Fatalf("stageSkillsOnDisk: %v", err)
	}
	if got.Dir != stageRoot || len(got.Mounted) != 1 || got.Mounted[0].Name != "notes" {
		t.Fatalf("staging = %+v", got)
	}
	if len(got.Skipped) != 1 || !strings.HasPrefix(got.Skipped[0], "edited: ") {
		t.Errorf("skipped = %v, want edited named first", got.Skipped)
	}
	info, err := os.Stat(filepath.Join(stageRoot, "notes", "scripts", "run.sh"))
	if err != nil || info.Mode()&0o111 == 0 {
		t.Errorf("staged script: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(stageRoot, "edited")); !os.IsNotExist(err) {
		t.Errorf("the edited skill was left staged: %v", err)
	}

	writeSkill(t, skills, "notes", "TAMPERED AFTER STAGING")
	b, err := os.ReadFile(filepath.Join(stageRoot, "notes", "SKILL.md"))
	if err != nil || strings.Contains(string(b), "TAMPERED") {
		t.Errorf("the staged bytes followed the source: %q, %v", b, err)
	}
}

// TestStageSkillsOnDiskWithNothingMountedLeavesNoDirectory guards the no-skills
// launch: no approval stages nothing, and approvals that all dropped remove the
// directory, so the render sees an empty path and adds no mount.
func TestStageSkillsOnDiskWithNothingMountedLeavesNoDirectory(t *testing.T) {
	data := t.TempDir()
	skills := filepath.Join(t.TempDir(), "skills")
	stageRoot := filepath.Join(data, "tasks", "20260910-120115-4f2a.skills")

	got, err := stageSkillsOnDisk(skill.State{}, liveOpenSkillAt(skills), data, stageRoot)
	if err != nil || got.Dir != "" || len(got.Mounted) != 0 {
		t.Fatalf("nothing approved: %+v, %v", got, err)
	}
	if _, err := os.Stat(stageRoot); !os.IsNotExist(err) {
		t.Errorf("a staging directory exists with nothing approved: %v", err)
	}

	st := skill.State{}.Approve(skill.Approval{Name: "gone", SHA256: "ff"})
	got, err = stageSkillsOnDisk(st, liveOpenSkillAt(skills), data, stageRoot)
	if err != nil || got.Dir != "" || len(got.Skipped) != 1 {
		t.Fatalf("approval with no directory: %+v, %v", got, err)
	}
	if _, err := os.Stat(stageRoot); !os.IsNotExist(err) {
		t.Errorf("an empty staging directory was left behind: %v", err)
	}
}

// TestStageSkillsOnDiskLeavesPathsOutsideTheStageRootAlone guards the fail-closed
// rule for a hand-edited skills.json: an approval named "../.." must not make the
// discard remove anything above the stage root.
func TestStageSkillsOnDiskLeavesPathsOutsideTheStageRootAlone(t *testing.T) {
	data := t.TempDir()
	sentinel := filepath.Join(data, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := skill.State{Skills: []skill.Approval{{Name: "../..", SHA256: "x"}, {Name: "..", SHA256: "x"}}}
	stageRoot := filepath.Join(data, "tasks", "t1.skills")
	got, err := stageSkillsOnDisk(st, liveOpenSkillAt(t.TempDir()), data, stageRoot)
	if err != nil {
		t.Fatalf("stageSkillsOnDisk: %v", err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("sentinel outside the stage root is gone: %v", err)
	}
	if len(got.Mounted) != 0 || len(got.Skipped) != 2 {
		t.Errorf("staging = %+v, want both skipped", got)
	}
}
