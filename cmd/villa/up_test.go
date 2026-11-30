package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
)

// TestUpKeepsCodingModeTheWayEnterRendersIt guards #249: once `villa coding-mode
// enter` has written the coding-mode villa-llama unit, `villa up` re-renders the
// stack from the SAME persisted config and must produce the same villa-llama text.
// Before the stack-apply module every verb but coding-mode and install rendered
// villa-llama from cfg.Model with no coding descriptor and no agent ctx, so `up`
// saw a changed unit and restarted it without coding mode while config.toml still
// said coding mode was on.
//
// Both residencies are covered because they differ in what coding mode changes:
// swap serves the coder entry, shared serves the chat entry with the tool-calling
// delta and the agent ctx.
func TestUpKeepsCodingModeTheWayEnterRendersIt(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.VillaConfig
	}{
		{"swap residency", config.VillaConfig{
			Model: "qwen3.6-35b-a3b", Quant: "UD-Q4_K_M", Ctx: 8192, Backend: "rocm",
			CodingMode: true, CoderModel: "qwen3-coder-30b-a3b", CoderAgentCtx: 65536,
		}},
		{"shared residency", config.VillaConfig{
			Model: "qwen3.6-35b-a3b", Quant: "UD-Q4_K_M", Ctx: 8192, Backend: "rocm",
			CodingMode: true, CoderAgentCtx: 32768,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("XDG_DATA_HOME", t.TempDir())
			t.Setenv("HOME", t.TempDir())
			// No systemctl on PATH: the enter write still lands in the temp unit dir,
			// and its daemon-reload is refused as a missing tool instead of reaching
			// the host's user manager.
			t.Setenv("PATH", t.TempDir())
			if err := config.SaveVilla(tc.cfg); err != nil {
				t.Fatalf("SaveVilla: %v", err)
			}

			var missing orchestrate.ErrToolNotFound
			if _, err := liveCodingModeDeps(context.Background()).Tx.Apply(tc.cfg); err != nil && !errors.As(err, &missing) {
				t.Fatalf("coding-mode enter render: %v", err)
			}
			dir, err := quadletUnitDir()
			if err != nil {
				t.Fatalf("quadletUnitDir: %v", err)
			}
			entered, err := os.ReadFile(filepath.Join(dir, "villa-llama.container"))
			if err != nil {
				t.Fatalf("coding-mode enter wrote no villa-llama unit: %v", err)
			}

			units, _, err := liveLifecycleDeps().renderStack()
			if err != nil {
				t.Fatalf("up render: %v", err)
			}
			var upText string
			for _, u := range units {
				if u.Name == "villa-llama.container" {
					upText = u.Text
				}
			}
			if upText != string(entered) {
				t.Errorf("up renders a different villa-llama than coding-mode enter wrote, so up would restart it out of coding mode (#249)\n--- enter ---\n%s\n--- up ---\n%s", entered, upText)
			}
		})
	}
}

// TestUpRestartsSearxngWhenOnlySettingsChanged is #456 at the verb: units match config,
// web search is on, settings.yml differs, so up rewrites it once and restarts the
// running villa-searxng and nothing else; --dry-run reports it and writes nothing.
func TestUpRestartsSearxngWhenOnlySettingsChanged(t *testing.T) {
	units := append(twoUnitStack(), orchestrate.Unit{Name: "villa-searxng.container", Text: "[Container]\n"})
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{Unchanged: units})
	f.active = map[string]bool{"villa-llama.service": true, "villa-searxng.service": true}
	f.loadConfig = func() (config.VillaConfig, error) {
		return config.VillaConfig{Model: "qwen3.5-0.8b", Quant: "Q4", Ctx: 4096, Backend: "rocm", InferenceSecret: "s", WebSearchEnabled: true}, nil
	}
	var wrote []string
	f.stack.ReadSearxngSettings = func() (string, error) { return "stale", nil }
	f.stack.WriteSearxngSettings = func(_, text string) error { wrote = append(wrote, text); return nil }

	cmd, _, _ := lifecycleTestCmd()
	if code := runUp(cmd, upOpts{dryRun: true}, nil, f.lifecycleDeps); code != exitPass {
		t.Fatalf("dry-run exit = %d", code)
	}
	if len(wrote) != 0 || len(f.restartCalls) != 0 {
		t.Fatalf("dry-run wrote %d settings, restarted %v", len(wrote), f.restartCalls)
	}
	out := new(strings.Builder)
	cmd2, o2, _ := lifecycleTestCmd()
	runUp(cmd2, upOpts{dryRun: true}, nil, f.lifecycleDeps)
	out.WriteString(o2.String())
	if !strings.Contains(out.String(), "settings.yml would be rewritten") {
		t.Errorf("dry-run output %q does not report the pending settings", out.String())
	}

	cmd, _, _ = lifecycleTestCmd()
	if code := runUp(cmd, upOpts{}, nil, f.lifecycleDeps); code != exitPass {
		t.Fatalf("up exit = %d, want 0", code)
	}
	if len(wrote) != 1 || !reflect.DeepEqual(f.restartCalls, []string{"villa-searxng.service"}) {
		t.Errorf("settings writes = %d, restarts = %v, want one write and only villa-searxng restarted", len(wrote), f.restartCalls)
	}
}
