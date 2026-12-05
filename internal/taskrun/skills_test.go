package taskrun

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/approval"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/crushapi"
	"github.com/MatrixMagician/VillaStraylight/internal/taskstore"
)

// renderSpy records what the runner handed RenderArgs for the skills directory.
type renderSpy struct {
	mu   sync.Mutex
	dirs []string
}

func (s *renderSpy) hook(h *harness) {
	h.deps.RenderArgs = func(_ config.VillaConfig, workspace, id, skillsDir string) ([]string, error) {
		s.mu.Lock()
		s.dirs = append(s.dirs, skillsDir)
		s.mu.Unlock()
		return []string{"run", workspace, id}, nil
	}
}

// TestApprovedSkillsAreStagedMountedAndRecorded guards ADR-0051 end to end through
// the runner: the staged directory reaches the render, the record lists exactly the
// skills the launch mounted, a skill the staging dropped is named in the task log,
// and an approved skill taints nothing (T1: approval.Taint keeps web as its only
// source), so --auto still allows a write without asking.
func TestApprovedSkillsAreStagedMountedAndRecorded(t *testing.T) {
	h := newHarness(t)
	var spy renderSpy
	spy.hook(h)
	var staged []string
	h.deps.StageSkills = func(id string) (SkillStaging, error) {
		staged = append(staged, id)
		return SkillStaging{
			Dir:     "/data/tasks/" + id + ".skills",
			Mounted: []taskstore.SkillRef{{Name: "notes", SHA256: strings.Repeat("ab", 32)}},
			Skipped: []string{"edited: changed since it was approved"},
		}, nil
	}
	b := newFakeBridge()
	h.bridges <- b
	h.start()
	task := h.submit(approval.ModeAuto)
	b.feed(ready(), permission("p1", "edit", "write", "/workspace/a.md", `{}`))
	cmds := h.waitCommands(b, 2)
	if cmds[1].Answer != crushapi.Allow {
		t.Errorf("an approved skill must not taint the task; the auto-mode write got %+v", cmds[1])
	}
	b.feed(runComplete(), filesRead())
	b.end()
	got := h.waitState(task.ID, taskstore.Done)

	if len(staged) != 1 || staged[0] != task.ID {
		t.Errorf("StageSkills calls = %v, want one for %s", staged, task.ID)
	}
	if len(spy.dirs) != 1 || spy.dirs[0] != "/data/tasks/"+task.ID+".skills" {
		t.Errorf("RenderArgs skills dir = %v", spy.dirs)
	}
	if len(got.Skills) != 1 || got.Skills[0].Name != "notes" || got.Skills[0].SHA256 != strings.Repeat("ab", 32) {
		t.Errorf("record skills = %+v", got.Skills)
	}
	if got.Taint.Tainted() {
		t.Errorf("record tainted by %q after mounting an approved skill", got.Taint)
	}
	log := h.logText(task.ID)
	for _, want := range []string{"edited", "not mounted", "notes"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

// TestNoApprovedSkillMeansNoSkillsDirAndNoRecordedSkills guards "byte-identical to
// today": with nothing staged the render is handed an empty directory and the
// record carries no skills, whether the seam is nil or answers with nothing.
func TestNoApprovedSkillMeansNoSkillsDirAndNoRecordedSkills(t *testing.T) {
	for name, stage := range map[string]func(string) (SkillStaging, error){
		"nil seam":         nil,
		"nothing approved": func(string) (SkillStaging, error) { return SkillStaging{}, nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			var spy renderSpy
			spy.hook(h)
			h.deps.StageSkills = stage
			b := newFakeBridge()
			h.bridges <- b
			h.start()
			task := h.submit(approval.ModeAsk)
			b.feed(ready(), runComplete(), filesRead())
			b.end()
			got := h.waitState(task.ID, taskstore.Done)
			if len(spy.dirs) != 1 || spy.dirs[0] != "" {
				t.Errorf("RenderArgs skills dir = %q, want empty", spy.dirs)
			}
			if len(got.Skills) != 0 {
				t.Errorf("record skills = %+v, want none", got.Skills)
			}
		})
	}
}

// TestAStagingFailureRefusesTheTaskBeforeTheSandboxStarts guards fail-closed: if
// villa cannot stage what the operator approved, the task is refused with the cause
// and no sandbox launches, rather than starting without the skills it was promised.
func TestAStagingFailureRefusesTheTaskBeforeTheSandboxStarts(t *testing.T) {
	h := newHarness(t)
	h.deps.StageSkills = func(string) (SkillStaging, error) { return SkillStaging{}, errors.New("disk full") }
	h.start()
	task := h.submit(approval.ModeAsk)
	got := h.waitState(task.ID, taskstore.Refused)
	if !strings.Contains(h.logText(got.ID), "disk full") {
		t.Errorf("log does not name the cause:\n%s", h.logText(got.ID))
	}
	h.mu.Lock()
	launches := h.launches
	h.mu.Unlock()
	if launches != 0 {
		t.Errorf("%d sandboxes launched after a staging failure", launches)
	}
}
