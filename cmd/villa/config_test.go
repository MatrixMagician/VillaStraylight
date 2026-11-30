package main

import (
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// fakeConfigDeps stubs the config show/set seams so the verbs are exercisable
// without touching the user's real XDG config. saved captures the last write.
type fakeConfigDeps struct {
	*configDeps
	loaded    config.VillaConfig
	saved     *config.VillaConfig
	saveCalls int
	loadErr   error
	saveErr   error
}

func newFakeConfigDeps(loaded config.VillaConfig) *fakeConfigDeps {
	f := &fakeConfigDeps{loaded: loaded}
	f.configDeps = &configDeps{
		load: func() (config.VillaConfig, error) { return f.loaded, f.loadErr },
		save: func(c config.VillaConfig) error {
			f.saveCalls++
			if f.saveErr != nil {
				return f.saveErr
			}
			cp := c
			f.saved = &cp
			return nil
		},
		path: func() (string, error) { return "/tmp/villa/config.toml", nil },
	}
	return f
}

func fixtureConfig() config.VillaConfig {
	return config.VillaConfig{Model: "qwen3.5-0.8b", Quant: "UD-Q4_K_M", Ctx: 4096, Backend: "rocm"}
}

// TestConfigShowPrintsEffectiveConfig: `config show` prints the loaded config in a
// readable table.
func TestConfigShowPrintsEffectiveConfig(t *testing.T) {
	f := newFakeConfigDeps(fixtureConfig())
	cmd, out, _ := lifecycleTestCmd()
	code := runConfigShow(cmd, false, f.configDeps)
	if code != exitPass {
		t.Fatalf("config show exit = %d, want 0", code)
	}
	s := out.String()
	if !strings.Contains(s, "qwen3.5-0.8b") || !strings.Contains(s, "4096") || !strings.Contains(s, "rocm") {
		t.Errorf("config show must print the effective config values, got %q", s)
	}
}

// TestConfigShowJSON: `config show --json` emits valid JSON containing the model.
func TestConfigShowJSON(t *testing.T) {
	f := newFakeConfigDeps(fixtureConfig())
	cmd, out, _ := lifecycleTestCmd()
	code := runConfigShow(cmd, true, f.configDeps)
	if code != exitPass {
		t.Fatalf("config show --json exit = %d, want 0", code)
	}
	s := out.String()
	if !strings.Contains(s, `"model"`) || !strings.Contains(s, "qwen3.5-0.8b") {
		t.Errorf("config show --json must emit the model field, got %q", s)
	}
}

// TestConfigSetValidKeyWritesViaSave: `config set model=<id>` updates the field,
// writes via the save seam exactly once, and notes it applies on next up/restart.
func TestConfigSetValidKeyWritesViaSave(t *testing.T) {
	f := newFakeConfigDeps(fixtureConfig())
	cmd, out, _ := lifecycleTestCmd()
	code := runConfigSet(cmd, "model=llama-3.1-8b", f.configDeps)
	if code != exitPass {
		t.Fatalf("config set exit = %d, want 0", code)
	}
	if f.saveCalls != 1 {
		t.Errorf("config set should save exactly once, saved %d times", f.saveCalls)
	}
	if f.saved == nil || f.saved.Model != "llama-3.1-8b" {
		t.Errorf("config set should persist model=llama-3.1-8b, saved=%+v", f.saved)
	}
	// Other fields must be preserved.
	if f.saved.Ctx != 4096 || f.saved.Backend != "rocm" {
		t.Errorf("config set must preserve untouched fields, saved=%+v", f.saved)
	}
	if !strings.Contains(strings.ToLower(out.String()), "up") && !strings.Contains(strings.ToLower(out.String()), "restart") {
		t.Errorf("config set should note it applies on next up/restart, got %q", out.String())
	}
}

// TestConfigSetCtxParsesInt: `config set ctx=8192` parses the int field.
func TestConfigSetCtxParsesInt(t *testing.T) {
	f := newFakeConfigDeps(fixtureConfig())
	cmd, _, _ := lifecycleTestCmd()
	code := runConfigSet(cmd, "ctx=8192", f.configDeps)
	if code != exitPass {
		t.Fatalf("config set ctx exit = %d, want 0", code)
	}
	if f.saved == nil || f.saved.Ctx != 8192 {
		t.Errorf("config set ctx=8192 should persist Ctx=8192, saved=%+v", f.saved)
	}
}

// TestConfigSetBackendIsNotAKey: `config set backend=...` exits 1 and never writes.
// ROCm 10.0 is the one runtime (ADR-0048), so there is no backend to set.
func TestConfigSetBackendIsNotAKey(t *testing.T) {
	for _, val := range []string{"rocm", "rocm-6.4.4"} {
		f := newFakeConfigDeps(fixtureConfig())
		cmd, _, errOut := lifecycleTestCmd()
		if code := runConfigSet(cmd, "backend="+val, f.configDeps); code != exitBlocked {
			t.Fatalf("config set backend=%s exit = %d, want 1", val, code)
		}
		if f.saveCalls != 0 {
			t.Errorf("config set backend=%s must not write, saved %d times", val, f.saveCalls)
		}
		if !strings.Contains(errOut.String(), `"backend"`) {
			t.Errorf("the refusal should name the key, got %q", errOut.String())
		}
	}
}

// TestConfigSetUnknownKeyBlocks: `config set bogus=1` exits 1 and never writes.
func TestConfigSetUnknownKeyBlocks(t *testing.T) {
	f := newFakeConfigDeps(fixtureConfig())
	cmd, _, errOut := lifecycleTestCmd()
	code := runConfigSet(cmd, "bogus=1", f.configDeps)
	if code != exitBlocked {
		t.Fatalf("config set unknown-key exit = %d, want 1", code)
	}
	if f.saveCalls != 0 {
		t.Errorf("unknown key must not write, saved %d times", f.saveCalls)
	}
	if !strings.Contains(errOut.String(), "bogus") {
		t.Errorf("unknown key should name the bad key, got %q", errOut.String())
	}
}

// TestConfigSetSpeculationPointsAtTheVerb asserts `speculation` is refused here and
// the refusal names the verb that owns it — persisting the mode without the fit
// guard and the transactional restart would let config describe a stack that was
// never proved.
func TestConfigSetSpeculationPointsAtTheVerb(t *testing.T) {
	f := newFakeConfigDeps(fixtureConfig())
	cmd, _, errOut := lifecycleTestCmd()
	code := runConfigSet(cmd, "speculation=ngram", f.configDeps)
	if code != exitBlocked {
		t.Fatalf("config set speculation exit = %d, want 1", code)
	}
	if f.saveCalls != 0 {
		t.Errorf("speculation must not write here, saved %d times", f.saveCalls)
	}
	if !strings.Contains(errOut.String(), "villa speculation set") {
		t.Errorf("refusal should name `villa speculation set`, got %q", errOut.String())
	}
}

// TestConfigSetBadCtxBlocks: a non-integer ctx value exits 1 and never writes.
func TestConfigSetBadCtxBlocks(t *testing.T) {
	f := newFakeConfigDeps(fixtureConfig())
	cmd, _, _ := lifecycleTestCmd()
	code := runConfigSet(cmd, "ctx=lots", f.configDeps)
	if code != exitBlocked {
		t.Fatalf("config set ctx=lots exit = %d, want 1", code)
	}
	if f.saveCalls != 0 {
		t.Errorf("invalid ctx must not write, saved %d times", f.saveCalls)
	}
}

// TestConfigSetMalformedArgBlocks: an arg without `=` exits 1.
func TestConfigSetMalformedArgBlocks(t *testing.T) {
	f := newFakeConfigDeps(fixtureConfig())
	cmd, _, _ := lifecycleTestCmd()
	code := runConfigSet(cmd, "modelfoo", f.configDeps)
	if code != exitBlocked {
		t.Fatalf("malformed set arg exit = %d, want 1", code)
	}
	if f.saveCalls != 0 {
		t.Errorf("malformed arg must not write, saved %d times", f.saveCalls)
	}
}

// TestConfigRegistered: the `config` noun + show/set subcommands are registered.
func TestConfigRegistered(t *testing.T) {
	root := newRoot()
	c, _, err := root.Find([]string{"config"})
	if err != nil || c.Name() != "config" {
		t.Fatalf("`config` verb not registered: %v", err)
	}
	subs := map[string]bool{}
	for _, s := range c.Commands() {
		subs[s.Name()] = true
	}
	if !subs["show"] || !subs["set"] {
		t.Errorf("config noun must have show + set subcommands, got %v", subs)
	}
}
