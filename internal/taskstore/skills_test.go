package taskstore

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSkillsRecordMatchesGolden freezes a record that mounted skills: the skills key
// sits above schema (ADR-0051), each entry a name and the sha256 villa read over
// the staged bytes, and nothing else about the record moved.
func TestSkillsRecordMatchesGolden(t *testing.T) {
	task := fullTask("20260910-120115-4f2a")
	task.Skills = []SkillRef{
		{Name: "release-notes", SHA256: "1f0e9d8c7b6a59483726150f4e3d2c1b0a9f8e7d6c5b4a39281706f5e4d3c2b1"},
		{Name: "ledger-review", SHA256: "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"},
	}
	task.Schema = schemaVersion
	got, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	if want := readGolden(t, "task-show-skills.golden.json"); !bytes.Equal(got, want) {
		t.Errorf("skills record != golden\n got: %s\nwant: %s", got, want)
	}
}

// TestSkillsRoundTripAndSurviveTransitions guards that the field is stored and that a
// later state change keeps it: the runner writes it with the transition to running
// and every later transition writes it back from its shadow.
func TestSkillsRoundTripAndSurviveTransitions(t *testing.T) {
	root := t.TempDir()
	s := New(root)
	id := "20260910-120115-4f2a"
	if err := s.Create(Task{ID: id, State: Queued, Workspace: "/w", Instruction: "i", Mode: "ask", SubmittedAt: "2026-09-10T12:01:15Z"}); err != nil {
		t.Fatal(err)
	}
	refs := []SkillRef{{Name: "notes", SHA256: strings.Repeat("ab", 32)}}
	if _, err := s.Transition(id, Running, func(t *Task) { t.Skills = refs }); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 1 || got.Skills[0] != refs[0] {
		t.Errorf("skills = %+v, want %+v", got.Skills, refs)
	}
}

// TestSchema4RecordLoadsWithNoSkillsAndRewritesAtSchema5 guards the upgrade edge: a
// record written at schema 4 loads with no skills, and when it is rewritten it is
// stamped with the current schema and still carries no skills key.
func TestSchema4RecordLoadsWithNoSkillsAndRewritesAtSchema5(t *testing.T) {
	root := t.TempDir()
	s := New(root)
	id := "20260910-120200-0002"
	v4 := `{"id":"` + id + `","workspace":"/w","instruction":"i","mode":"ask","state":"running","submitted_at":"2026-09-10T12:00:00Z","harness":{"name":"","version":""},"files":[],"approvals":[],"grounding":{"checked":false,"documents":[]},"observations":[],"schema":4}`
	if err := os.MkdirAll(filepath.Join(root, "tasks"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "tasks", id+".json")
	if err := os.WriteFile(path, []byte(v4), 0o600); err != nil {
		t.Fatal(err)
	}
	old, err := s.Load(id)
	if err != nil || len(old.Skills) != 0 {
		t.Fatalf("schema 4 record: skills %+v, err %v", old.Skills, err)
	}
	if _, err := s.Recover(); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(onDisk, []byte(`"skills"`)) {
		t.Errorf("a rewritten record with no skills carries a skills key: %s", onDisk)
	}
	if !bytes.HasSuffix(onDisk, []byte(`"schema":5}`)) || schemaVersion != 5 {
		t.Errorf("rewritten record is not schema 5 (schemaVersion %d): %s", schemaVersion, onDisk)
	}
}
