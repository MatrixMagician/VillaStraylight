package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// TestRenderSandboxNamesSkillsPathsOnlyWhenGiven guards ADR-0051 acceptance 4 on the
// crush.json side: with no skills path the document has no skills_paths key at
// all, and with one it carries options.skills_paths while disabled_skills still
// names the three embedded skills. The two renders differ by that one key.
func TestRenderSandboxNamesSkillsPathsOnlyWhenGiven(t *testing.T) {
	cfg := config.VillaConfig{Model: "m", Ctx: 4096}
	plain, err := RenderSandbox(cfg, "http://h:8080/v1")
	if err != nil {
		t.Fatalf("RenderSandbox: %v", err)
	}
	if strings.Contains(string(plain), "skills_paths") {
		t.Errorf("a render with no skills names skills_paths:\n%s", plain)
	}

	with, err := RenderSandbox(cfg, "http://h:8080/v1", "/skills")
	if err != nil {
		t.Fatalf("RenderSandbox: %v", err)
	}
	var parsed struct {
		Options struct {
			SkillsPaths    []string `json:"skills_paths"`
			DisabledSkills []string `json:"disabled_skills"`
		} `json:"options"`
	}
	if err := json.Unmarshal(with, &parsed); err != nil {
		t.Fatalf("rendered crush.json does not parse: %v", err)
	}
	if !equalStrings(parsed.Options.SkillsPaths, []string{"/skills"}) {
		t.Errorf("options.skills_paths = %v, want [/skills]", parsed.Options.SkillsPaths)
	}
	if !equalStrings(parsed.Options.DisabledSkills, wantSandboxDisabledSkills) {
		t.Errorf("options.disabled_skills = %v, want %v", parsed.Options.DisabledSkills, wantSandboxDisabledSkills)
	}
	stripped := strings.Replace(string(with), "    \"skills_paths\": [\n      \"/skills\"\n    ],\n", "", 1)
	if stripped != string(plain) {
		t.Errorf("a render with skills differs from the plain one by more than skills_paths:\n%s", with)
	}
}
