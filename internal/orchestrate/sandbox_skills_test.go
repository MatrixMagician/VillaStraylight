package orchestrate

import (
	"slices"
	"strings"
	"testing"
)

// TestRenderSandboxRunMountsStagedSkillsReadOnly guards ADR-0051 acceptance 4: with a
// staged directory the launch adds exactly one read-only volume at /skills and
// tells the bridge where the skills are; removing those additions gives back the
// frozen line TestRenderSandboxRunArgs holds, byte for byte.
func TestRenderSandboxRunMountsStagedSkillsReadOnly(t *testing.T) {
	plain, err := RenderSandboxRun(sandboxFixtureInput())
	if err != nil {
		t.Fatalf("RenderSandboxRun: %v", err)
	}
	in := sandboxFixtureInput()
	in.SkillsDir = "/home/villa/.local/share/villa/tasks/20260910-120000-ab12.skills"
	got, err := RenderSandboxRun(in)
	if err != nil {
		t.Fatalf("RenderSandboxRun: %v", err)
	}

	mount := in.SkillsDir + ":/skills:ro,Z"
	var vols []string
	for i, a := range got {
		if a == "--volume" {
			vols = append(vols, got[i+1])
		}
	}
	if !slices.Contains(vols, mount) || len(vols) != 4 {
		t.Errorf("volumes = %v, want the three fixed mounts and %q", vols, mount)
	}
	if v := valueAfter(got, "--skills-path"); v != "/skills" {
		t.Errorf("--skills-path = %q, want /skills", v)
	}

	var stripped []string
	for i := 0; i < len(got); i++ {
		if (got[i] == "--volume" && got[i+1] == mount) || got[i] == "--skills-path" {
			i++
			continue
		}
		stripped = append(stripped, got[i])
	}
	if !slices.Equal(stripped, plain) {
		t.Errorf("a skills launch differs from the plain one by more than the mount:\n%s\nvs\n%s",
			strings.Join(stripped, " "), strings.Join(plain, " "))
	}
}

// TestRenderSandboxRunWithoutSkillsNamesNone is the control: no staged directory,
// no /skills mount and no --skills-path anywhere in the line.
func TestRenderSandboxRunWithoutSkillsNamesNone(t *testing.T) {
	got, err := RenderSandboxRun(sandboxFixtureInput())
	if err != nil {
		t.Fatalf("RenderSandboxRun: %v", err)
	}
	if line := strings.Join(got, " "); strings.Contains(line, "skills") {
		t.Errorf("a launch with no skills mentions them: %s", line)
	}
}

// TestRenderSandboxRunRefusesARelativeSkillsDir guards the same fail-closed rule
// the other mounts have.
func TestRenderSandboxRunRefusesARelativeSkillsDir(t *testing.T) {
	in := sandboxFixtureInput()
	in.SkillsDir = "tasks/x.skills"
	if _, err := RenderSandboxRun(in); err == nil {
		t.Error("RenderSandboxRun accepted a relative skills directory")
	}
}
