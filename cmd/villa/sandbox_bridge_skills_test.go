package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// TestSandboxBridgeRendersSkillsPathsFromItsFlag guards the in-VM half of ADR-0051:
// the --skills-path the launch passes reaches crush.json as options.skills_paths,
// and the bridge started without it writes a crush.json with no such key.
func TestSandboxBridgeRendersSkillsPathsFromItsFlag(t *testing.T) {
	cfg := config.VillaConfig{Model: "m", Ctx: 4096}
	for _, tc := range []struct {
		name  string
		paths []string
		want  []string
	}{
		{"with a skills path", []string{"/skills"}, []string{"/skills"}},
		{"without one", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			d := liveSandboxBridgeDeps(cfg, "http://proxy:8080/v1", "/workspace", filepath.Join(dir, "s"), dir, filepath.Join(dir, "data"), tc.paths)
			if err := d.WriteConfig(); err != nil {
				t.Fatalf("WriteConfig: %v", err)
			}
			b, err := os.ReadFile(filepath.Join(dir, "crush.json"))
			if err != nil {
				t.Fatalf("read crush.json: %v", err)
			}
			var parsed struct {
				Options struct {
					SkillsPaths []string `json:"skills_paths"`
				} `json:"options"`
			}
			if err := json.Unmarshal(b, &parsed); err != nil {
				t.Fatalf("crush.json does not parse: %v", err)
			}
			if len(parsed.Options.SkillsPaths) != len(tc.want) || (len(tc.want) == 1 && parsed.Options.SkillsPaths[0] != tc.want[0]) {
				t.Errorf("options.skills_paths = %v, want %v", parsed.Options.SkillsPaths, tc.want)
			}
		})
	}
}
