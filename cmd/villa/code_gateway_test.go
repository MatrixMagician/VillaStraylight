package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// code_gateway_test.go covers `villa code --model <id>` at the command tier (#462,
// ADR-0049). The choice it holds: the gateway render lives in a crush.json of its own,
// reached through CRUSH_GLOBAL_CONFIG, so the operator's ~/.config/crush/crush.json is
// never read or written by --model, and the gateway file follows ADR-0019.

func gatewayCodeConfig() config.VillaConfig {
	return config.VillaConfig{
		Model: "qwen3", Gateway: true, GatewaySecret: "gw-secret", InferenceSecret: "inf-secret",
		Resident: []config.ResidentModel{{Model: "gemma-3-12b", Ctx: 32768, Port: 8081}},
	}
}

// TestCodeModelFlag: --model exists, and defaults to plain `villa code`.
func TestCodeModelFlag(t *testing.T) {
	f := newCode().Flags().Lookup("model")
	if f == nil || f.DefValue != "" {
		t.Fatalf("villa code --model = %+v, want a string flag defaulting to empty", f)
	}
}

// TestCodeModelOnlyForCrush: Claude Code and Qwen Code take their endpoint from villa's
// launch env, not a crush.json, so --model with either is refused before any seam is
// driven, rather than silently ignored.
func TestCodeModelOnlyForCrush(t *testing.T) {
	for _, target := range []string{"claude", "qwen"} {
		rec := &codeRecorder{cfg: gatewayCodeConfig(), binPresent: true, lookFound: map[string]bool{"claude": true, "qwen": true}}
		d := rec.deps()
		d.Model = "gemma-3-12b"
		cmd, _, errOut := newCodeCmd()
		if code := runCodeDispatch(cmd, nil, target, d); code != exitBlocked {
			t.Errorf("--agent %s --model: exit = %d, want %d", target, code, exitBlocked)
		}
		if !strings.Contains(errOut.String(), "--model") || len(rec.launchClaudeCalls) != 0 || len(rec.qwenWrites) != 0 {
			t.Errorf("--agent %s --model: stderr %q, launches %d, qwen writes %d", target, errOut.String(), len(rec.launchClaudeCalls), len(rec.qwenWrites))
		}
	}
}

// TestCodeModelRefusalIsReported: a model the gateway does not route exits blocked with the
// ids that would have worked, and nothing is written or launched.
func TestCodeModelRefusalIsReported(t *testing.T) {
	rec := &codeRecorder{cfg: gatewayCodeConfig(), binPresent: true, binSHA: pinnedPolicyBinSHA}
	d := rec.deps()
	d.Model = "nope"
	cmd, _, errOut := newCodeCmd()
	if code := runCode(cmd, d); code != exitBlocked {
		t.Fatalf("exit = %d, want %d", code, exitBlocked)
	}
	for _, want := range []string{"refusing", "nope", "qwen3", "gemma-3-12b"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("stderr %q does not mention %q", errOut.String(), want)
		}
	}
	if len(rec.writeCalls) != 0 || len(rec.launchCalls) != 0 {
		t.Errorf("writes %d launches %d, want none", len(rec.writeCalls), len(rec.launchCalls))
	}
}

// TestCodeModelDriftNamesTheGatewayFile: an operator edit to the gateway's crush.json is
// refused without a write (ADR-0019), and the remedy names that file and says the global
// crush.json is not involved, so the operator edits the right one.
func TestCodeModelDriftNamesTheGatewayFile(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	rec := &codeRecorder{
		cfg: gatewayCodeConfig(), binPresent: true, binSHA: pinnedPolicyBinSHA, configPresent: true,
		onDisk: []byte(`{"$schema":"hand-edited"}`),
	}
	d := rec.deps()
	d.Model = "gemma-3-12b"
	cmd, _, errOut := newCodeCmd()
	if code := runCode(cmd, d); code != exitBlocked {
		t.Fatalf("exit = %d, want %d", code, exitBlocked)
	}
	path, err := crushGatewayConfigPath()
	if err != nil {
		t.Fatalf("crushGatewayConfigPath: %v", err)
	}
	if !strings.Contains(errOut.String(), path) || !strings.Contains(errOut.String(), "never overwrites") {
		t.Errorf("stderr %q does not name %s and the no-overwrite rule", errOut.String(), path)
	}
	if len(rec.writeCalls) != 0 || len(rec.launchCalls) != 0 {
		t.Errorf("writes %d launches %d, want none", len(rec.writeCalls), len(rec.launchCalls))
	}
}

// TestCodeModelNeverTouchesTheGlobalCrushJSON: with --model the live seams address the
// gateway's own file. The operator's crush.json, here with a hand edit, is byte-identical
// after the first-run render and a heal backup, and the gateway file lands under villa's
// own config dir with its .bak beside it.
func TestCodeModelNeverTouchesTheGlobalCrushJSON(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	global, err := crushConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(global), 0o700); err != nil {
		t.Fatal(err)
	}
	edited := []byte(`{"operator":"edit"}`)
	if err := os.WriteFile(global, edited, 0o600); err != nil {
		t.Fatal(err)
	}

	d := liveCodeDeps(false, "gemma-3-12b")
	if d.Model != "gemma-3-12b" {
		t.Fatalf("Deps.Model = %q", d.Model)
	}
	if _, present, err := d.ReadConfig(); err != nil || present {
		t.Fatalf("ReadConfig read the global file or failed: present=%v err=%v", present, err)
	}
	if err := d.WriteConfig([]byte("one")); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	if err := d.BackupConfig([]byte("one")); err != nil {
		t.Fatalf("BackupConfig: %v", err)
	}
	gw, err := crushGatewayConfigPath()
	if err != nil || gw == global {
		t.Fatalf("gateway path %q (err %v) must differ from the global %q", gw, err, global)
	}
	if !strings.HasPrefix(gw, filepath.Join(cfgDir, "villa")+string(filepath.Separator)) {
		t.Errorf("gateway crush.json %q is not under villa's own config dir", gw)
	}
	for _, p := range []string{gw, gw + ".bak"} {
		if b, err := os.ReadFile(p); err != nil || string(b) != "one" {
			t.Errorf("%s = %q, %v", p, b, err)
		}
	}
	if b, _ := os.ReadFile(global); string(b) != string(edited) {
		t.Errorf("the operator's crush.json changed: %q", b)
	}
	if _, err := os.Stat(global + ".bak"); err == nil {
		t.Error("a backup was written beside the operator's crush.json")
	}
}

// TestCodeModelLaunchPointsCrushAtTheGatewayFile: the launch env gains CRUSH_GLOBAL_CONFIG
// naming the directory that holds the gateway file, and plain launches gain nothing.
func TestCodeModelLaunchPointsCrushAtTheGatewayFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	gw, _ := crushGatewayConfigPath()
	env := gatewayLaunchEnv([]string{"A=1"}, filepath.Dir(gw))
	if want := "CRUSH_GLOBAL_CONFIG=" + filepath.Dir(gw); !slices.Contains(env, want) || !slices.Contains(env, "A=1") {
		t.Errorf("env = %v, want %q appended", env, want)
	}
	if got := liveCodeDeps(false, "").Model; got != "" {
		t.Errorf("plain villa code carries Model %q", got)
	}
}
