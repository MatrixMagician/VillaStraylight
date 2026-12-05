package taskrun

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/approval"
	"github.com/MatrixMagician/VillaStraylight/internal/grounding"
	"github.com/MatrixMagician/VillaStraylight/internal/taskstore"
)

// TestAGuestPathIsReadFromTheRootItIsMountedFrom guards the guest-to-host map
// (ADR-0047, ADR-0051): a path under /skills is the task's STAGED copy, never the
// workspace, so a decoy at <workspace>/skills/<name>/SKILL.md is not an audit
// source; and a guest path under neither root is not read from the workspace at all.
func TestAGuestPathIsReadFromTheRootItIsMountedFrom(t *testing.T) {
	h := newHarness(t)
	stage := t.TempDir()
	write := func(path, text string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(stage, "house-signoff", "SKILL.md"), "STAGED BODY")
	write(filepath.Join(h.ws, "skills", "house-signoff", "SKILL.md"), "DECOY")
	write(filepath.Join(h.ws, "etc", "hosts"), "WORKSPACE LOOKALIKE")
	write(filepath.Join(h.ws, "memo.md"), "the memo")
	h.deps.StageSkills = func(string) (SkillStaging, error) {
		return SkillStaging{Dir: stage, Mounted: []taskstore.SkillRef{{Name: "house-signoff", SHA256: strings.Repeat("ab", 32)}}}, nil
	}
	var mu sync.Mutex
	var sources []grounding.Source
	h.audit = func(doc grounding.Document, src []grounding.Source) grounding.DocumentReport {
		mu.Lock()
		sources = src
		mu.Unlock()
		return grounding.DocumentReport{Path: doc.Path, Checked: true}
	}
	b := newFakeBridge()
	h.bridges <- b
	h.start()
	task := h.submit(approval.ModeAuto)
	b.feed(ready(), fileEvent("/workspace/memo.md"), fileEvent("/etc/hosts"), runComplete(),
		filesRead("/skills/house-signoff/SKILL.md", "/etc/hosts"))
	b.end()
	got := h.waitState(task.ID, taskstore.Flagged)

	mu.Lock()
	defer mu.Unlock()
	if len(sources) != 1 || sources[0].Content != "STAGED BODY" {
		t.Errorf("audit sources = %+v, want the one staged skill body", sources)
	}
	log := h.logText(task.ID)
	if strings.Contains(log, "audit source unreadable: /skills") || strings.Contains(log, "DECOY") {
		t.Errorf("the skill read was resolved against the workspace:\n%s", log)
	}
	for _, o := range got.Observations {
		if o.Path == "/etc/hosts" && o.State != taskstore.Unobserved {
			t.Errorf("observation %+v: a path outside both roots must be unobserved, not read from the workspace", o)
		}
	}
}
