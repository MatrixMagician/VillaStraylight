package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
)

// fakeLifecycleDeps wires a lifecycleDeps entirely to stubs so runUp/runDown/
// runRestart (and runLogs) are exercisable without a live podman/systemd/journald
// host. Counters let each test assert exactly which seam fired (idempotency,
// targeting, no-op).
type fakeLifecycleDeps struct {
	*lifecycleDeps
	writeCalls   int
	removeCalls  int
	reloadCalls  int
	startCalls   []string
	stopCalls    []string
	restartCalls []string
	journalCalls []string
	// active names the services is-active reports as running.
	active map[string]bool

	// inferenceSecret is the loadConfig fixture's InferenceSecret; tests mutate
	// it directly to drive the stack apply's secret heal (empty vs populated).
	inferenceSecret         string
	saveConfigCalls         int
	savedInferenceSecret    string
	inferenceSecretEnvCalls int
}

// twoUnitStack returns the rendered stack as the live Render would: the inference
// .container (→ villa-llama.service) plus the .network and .volume scaffolds (no
// service). The known service set derives from these names.
func twoUnitStack() []orchestrate.Unit {
	return []orchestrate.Unit{
		{Name: "villa-llama.container", Text: "[Container]\nImage=x\n"},
		{Name: "villa.network", Text: "[Network]\n"},
		{Name: "villa-models.volume", Text: "[Volume]\n"},
	}
}

func newFakeLifecycleDeps(t *testing.T, units []orchestrate.Unit, plan orchestrate.Plan) *fakeLifecycleDeps {
	t.Helper()
	// A stable, non-empty default so the existing tests below (none of which
	// exercise the inference-secret migration itself) never trip the
	// generate-and-save branch of the secret heal; tests that DO exercise
	// it set f.inferenceSecret = "" explicitly.
	f := &fakeLifecycleDeps{inferenceSecret: "test-inference-secret"}
	d := &lifecycleDeps{
		loadConfig: func() (config.VillaConfig, error) {
			return config.VillaConfig{Model: "qwen3.5-0.8b", Quant: "Q4", Ctx: 4096, Backend: "rocm", InferenceSecret: f.inferenceSecret}, nil
		},
		stack: stackapply.Deps{
			Catalog: func() (catalog.Catalog, error) {
				return catalog.Catalog{Models: []catalog.Model{{ID: "qwen3.5-0.8b"}}}, nil
			},
			ModelsDir:     func() string { return t.TempDir() },
			HostVillaPath: func() string { return "/bin/villa" },
			Render:        func(orchestrate.RenderInput) ([]orchestrate.Unit, error) { return units, nil },
			Reconcile:     func([]orchestrate.Unit, string) (orchestrate.Plan, error) { return plan, nil },
			UnitDir:       func() (string, error) { return t.TempDir(), nil },
		},
	}
	d.stack.WriteUnits = func(orchestrate.Plan, string) error { f.writeCalls++; return nil }
	d.stack.DaemonReload = func() error { f.reloadCalls++; return nil }
	d.stack.RemoveUnits = func(orchestrate.Plan, string) error { f.removeCalls++; return nil }
	d.start = func(svc string) error { f.startCalls = append(f.startCalls, svc); return nil }
	d.stop = func(svc string) error { f.stopCalls = append(f.stopCalls, svc); return nil }
	d.restart = func(svc string) error { f.restartCalls = append(f.restartCalls, svc); return nil }
	d.isActive = func(svc string) (string, error) {
		if f.active[svc] {
			return "active", nil
		}
		return "inactive", nil
	}
	d.stack.Stop = d.stop
	d.stack.IsActive = d.isActive
	d.journalText = func(svc string) (string, bool) {
		f.journalCalls = append(f.journalCalls, svc)
		return "load_tensors: ROCm0 model buffer size = 512 MiB\n", true
	}
	d.followJournal = func(svc string) error { f.journalCalls = append(f.journalCalls, svc); return nil }
	d.stack.SaveConfig = func(c config.VillaConfig) error {
		f.saveConfigCalls++
		f.savedInferenceSecret = c.InferenceSecret
		f.inferenceSecret = c.InferenceSecret // persist forward, mirroring config.toml
		return nil
	}
	d.stack.WriteInferenceSecretEnv = func(string, string) error { f.inferenceSecretEnvCalls++; return nil }
	f.lifecycleDeps = d
	return f
}

func lifecycleTestCmd() (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	cmd := &cobra.Command{Use: "test"}
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	return cmd, &out, &errOut
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

// TestLifecycleUpReconcilesAndStartsWholeStack: `up` with no service arg and a
// changed plan writes the units, daemon-reloads, and starts the inference service.
func TestLifecycleUpReconcilesAndStartsWholeStack(t *testing.T) {
	units := twoUnitStack()
	plan := orchestrate.Plan{Changed: units}
	f := newFakeLifecycleDeps(t, units, plan)

	cmd, out, _ := lifecycleTestCmd()
	code := runUp(cmd, upOpts{}, nil, f.lifecycleDeps)
	if code != exitPass {
		t.Fatalf("up exit = %d, want 0", code)
	}
	if f.writeCalls != 1 || f.reloadCalls != 1 {
		t.Errorf("up should write+reload once: write=%d reload=%d", f.writeCalls, f.reloadCalls)
	}
	if !contains(f.startCalls, "villa-llama.service") {
		t.Errorf("up should start villa-llama.service, started %v", f.startCalls)
	}
	if !bytes.Contains(out.Bytes(), []byte("villa-llama.service")) {
		t.Errorf("up should report what it started, got %q", out.String())
	}
}

// TestLifecycleRemovedBackendMigratesBeforeTheApply guards ADR-0048 on the two
// lifecycle verbs: a removed backend name is applied in its own transaction before
// the verb's own apply, a switched migration says what it replaced and the verb goes
// on, and a rolled-back one stops the verb before it writes anything.
func TestLifecycleRemovedBackendMigratesBeforeTheApply(t *testing.T) {
	verbs := map[string]func(*cobra.Command, *lifecycleDeps) int{
		"up":      func(c *cobra.Command, d *lifecycleDeps) int { return runUp(c, upOpts{}, nil, d) },
		"restart": func(c *cobra.Command, d *lifecycleDeps) int { return runRestart(c, nil, d) },
	}
	for verb, run := range verbs {
		t.Run(verb+" switched", func(t *testing.T) {
			units := twoUnitStack()
			f := newFakeLifecycleDeps(t, units, orchestrate.Plan{Unchanged: units})
			f.migrateBackend = func() (string, stackapply.Outcome) {
				return "rocm-6.4.4", stackapply.Outcome{Switched: true}
			}
			cmd, out, _ := lifecycleTestCmd()
			if code := run(cmd, f.lifecycleDeps); code != exitPass {
				t.Fatalf("%s exit = %d, want 0", verb, code)
			}
			if !strings.Contains(out.String(), `backend "rocm-6.4.4" was removed`) {
				t.Errorf("%s did not report the migration: %q", verb, out.String())
			}
		})
		t.Run(verb+" rolled back", func(t *testing.T) {
			units := twoUnitStack()
			f := newFakeLifecycleDeps(t, units, orchestrate.Plan{Changed: units})
			f.migrateBackend = func() (string, stackapply.Outcome) {
				return "rocm-6.4.4", stackapply.Outcome{RolledBack: true, FailedStep: "prove", Reason: "not resident"}
			}
			cmd, _, errOut := lifecycleTestCmd()
			if code := run(cmd, f.lifecycleDeps); code != exitBlocked {
				t.Fatalf("%s exit = %d, want %d", verb, code, exitBlocked)
			}
			if f.writeCalls != 0 || len(f.startCalls)+len(f.restartCalls) != 0 {
				t.Errorf("%s went on after a rolled-back migration: writes=%d starts=%v restarts=%v",
					verb, f.writeCalls, f.startCalls, f.restartCalls)
			}
			if !strings.Contains(errOut.String(), "rolled back, config.toml unchanged") {
				t.Errorf("%s did not report the rollback: %q", verb, errOut.String())
			}
		})
	}
}

// TestLifecycleUpAppliesChangedUnitToActiveService is issue #210: `systemctl start`
// on an active service is a no-op, so a changed unit under a running service was
// written and never applied. A changed unit on an active service is restarted; an
// unchanged unit on an active service is left alone; a changed unit on an inactive
// service is started.
func TestLifecycleUpAppliesChangedUnitToActiveService(t *testing.T) {
	llama := orchestrate.Unit{Name: "villa-llama.container", Text: "[Container]\nImage=new\n"}
	chat := orchestrate.Unit{Name: "villa-openwebui.container", Text: "[Container]\nImage=same\n"}
	units := []orchestrate.Unit{llama, chat, {Name: "villa.network", Text: "[Network]\n"}}
	plan := orchestrate.Plan{Changed: []orchestrate.Unit{llama}, Unchanged: units[1:]}

	t.Run("changed and active is restarted, unchanged and active is untouched", func(t *testing.T) {
		f := newFakeLifecycleDeps(t, units, plan)
		f.active = map[string]bool{"villa-llama.service": true, "villa-openwebui.service": true}

		cmd, out, _ := lifecycleTestCmd()
		if code := runUp(cmd, upOpts{}, nil, f.lifecycleDeps); code != exitPass {
			t.Fatalf("up exit = %d, want 0", code)
		}
		if want := []string{"villa-llama.service"}; !equalStrings(f.restartCalls, want) {
			t.Errorf("restart calls = %v, want %v", f.restartCalls, want)
		}
		if want := []string{orchestrate.DashboardServiceName}; !equalStrings(f.startCalls, want) {
			t.Errorf("start calls = %v, want %v (only the inactive service)", f.startCalls, want)
		}
		if !bytes.Contains(out.Bytes(), []byte("restarted villa-llama.service")) {
			t.Errorf("up should say it restarted the changed service, got %q", out.String())
		}
		if bytes.Contains(out.Bytes(), []byte("villa-openwebui")) {
			t.Errorf("up should say nothing about an unchanged running service, got %q", out.String())
		}
	})

	t.Run("changed and inactive is started", func(t *testing.T) {
		f := newFakeLifecycleDeps(t, units, plan)

		cmd, out, _ := lifecycleTestCmd()
		if code := runUp(cmd, upOpts{}, nil, f.lifecycleDeps); code != exitPass {
			t.Fatalf("up exit = %d, want 0", code)
		}
		if len(f.restartCalls) != 0 {
			t.Errorf("restart calls = %v, want none", f.restartCalls)
		}
		if !contains(f.startCalls, "villa-llama.service") {
			t.Errorf("start calls = %v, want villa-llama.service", f.startCalls)
		}
		if !bytes.Contains(out.Bytes(), []byte("started villa-llama.service")) {
			t.Errorf("up should say it started the service, got %q", out.String())
		}
	})
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestLifecycleUpModelFileErrorBlocks: when the model file cannot be resolved (bad
// catalog / unknown id), `up` blocks BEFORE writing or starting anything rather than
// rendering a container whose -m points at a fabricated, non-existent GGUF.
func TestLifecycleUpModelFileErrorBlocks(t *testing.T) {
	units := twoUnitStack()
	plan := orchestrate.Plan{Changed: units}
	f := newFakeLifecycleDeps(t, units, plan)
	f.stack.Catalog = func() (catalog.Catalog, error) { return catalog.Catalog{}, nil } // "qwen3.5-0.8b" unresolvable

	cmd, _, errOut := lifecycleTestCmd()
	code := runUp(cmd, upOpts{}, nil, f.lifecycleDeps)
	if code != exitBlocked {
		t.Fatalf("up with unresolvable model file exit = %d, want %d (block)", code, exitBlocked)
	}
	if f.writeCalls != 0 || f.reloadCalls != 0 || len(f.startCalls) != 0 {
		t.Errorf("model-file failure must fire zero write/reload/start seams: write=%d reload=%d start=%v", f.writeCalls, f.reloadCalls, f.startCalls)
	}
	if !bytes.Contains(errOut.Bytes(), []byte("model file")) {
		t.Errorf("up should surface the model-file resolution failure, got %q", errOut.String())
	}
}

// TestLifecycleUpUnchangedIsNoOp: `up` with unchanged units and every targeted service
// already running writes nothing, reloads nothing, starts nothing, and says so (true no-op).
func TestLifecycleUpUnchangedIsNoOp(t *testing.T) {
	units := twoUnitStack()
	plan := orchestrate.Plan{Unchanged: units}
	f := newFakeLifecycleDeps(t, units, plan)
	f.active = map[string]bool{"villa-llama.service": true, orchestrate.DashboardServiceName: true}

	cmd, out, _ := lifecycleTestCmd()
	code := runUp(cmd, upOpts{}, nil, f.lifecycleDeps)
	if code != exitPass {
		t.Fatalf("up no-op exit = %d, want 0", code)
	}
	if f.writeCalls != 0 || f.reloadCalls != 0 || len(f.startCalls) != 0 || len(f.restartCalls) != 0 {
		t.Errorf("up no-op must not write/reload/start/restart: write=%d reload=%d start=%v restart=%v", f.writeCalls, f.reloadCalls, f.startCalls, f.restartCalls)
	}
	if !bytes.Contains(bytes.ToLower(out.Bytes()), []byte("no changes")) {
		t.Errorf("up no-op should report no changes, got %q", out.String())
	}
}

// TestLifecycleUpStartsAStoppedStackWithUnchangedUnits (#399): units that already match
// config say nothing about whether the services run, so `up` still starts every targeted
// service that is stopped, leaves a running one alone, and does not claim "no changes".
func TestLifecycleUpStartsAStoppedStackWithUnchangedUnits(t *testing.T) {
	units := twoUnitStack()
	plan := orchestrate.Plan{Unchanged: units}

	t.Run("whole stack", func(t *testing.T) {
		f := newFakeLifecycleDeps(t, units, plan)
		f.active = map[string]bool{orchestrate.DashboardServiceName: true}

		cmd, out, _ := lifecycleTestCmd()
		if code := runUp(cmd, upOpts{}, nil, f.lifecycleDeps); code != exitPass {
			t.Fatalf("up exit = %d, want 0", code)
		}
		if want := []string{"villa-llama.service"}; !equalStrings(f.startCalls, want) {
			t.Errorf("start calls = %v, want %v (only the stopped service)", f.startCalls, want)
		}
		if len(f.restartCalls) != 0 || f.writeCalls != 0 || f.reloadCalls != 0 {
			t.Errorf("unchanged units: restart=%v write=%d reload=%d, want none", f.restartCalls, f.writeCalls, f.reloadCalls)
		}
		if got := out.String(); !strings.Contains(got, "started villa-llama.service") || strings.Contains(got, "no changes") {
			t.Errorf("up output %q, want the start named and no no-change claim", got)
		}
	})

	t.Run("named service", func(t *testing.T) {
		f := newFakeLifecycleDeps(t, units, plan)

		cmd, _, _ := lifecycleTestCmd()
		if code := runUp(cmd, upOpts{}, []string{"villa-llama"}, f.lifecycleDeps); code != exitPass {
			t.Fatalf("up villa-llama exit = %d, want 0", code)
		}
		if want := []string{"villa-llama.service"}; !equalStrings(f.startCalls, want) {
			t.Errorf("start calls = %v, want %v", f.startCalls, want)
		}
	})

	t.Run("named service already running", func(t *testing.T) {
		f := newFakeLifecycleDeps(t, units, plan)
		f.active = map[string]bool{"villa-llama.service": true}

		cmd, out, _ := lifecycleTestCmd()
		if code := runUp(cmd, upOpts{}, []string{"villa-llama"}, f.lifecycleDeps); code != exitPass {
			t.Fatalf("up villa-llama exit = %d, want 0", code)
		}
		if len(f.startCalls) != 0 || !strings.Contains(out.String(), "no changes") {
			t.Errorf("start=%v out=%q, want a true no-op", f.startCalls, out.String())
		}
	})
}

// TestLifecycleUpDryRunWritesNothing: `up --dry-run` prints the changed units and
// writes/starts nothing.
func TestLifecycleUpDryRunWritesNothing(t *testing.T) {
	units := twoUnitStack()
	plan := orchestrate.Plan{Changed: units}
	f := newFakeLifecycleDeps(t, units, plan)

	cmd, out, _ := lifecycleTestCmd()
	code := runUp(cmd, upOpts{dryRun: true}, nil, f.lifecycleDeps)
	if code != exitPass {
		t.Fatalf("up --dry-run exit = %d, want 0", code)
	}
	if f.writeCalls != 0 || f.reloadCalls != 0 || len(f.startCalls) != 0 {
		t.Errorf("up --dry-run must not write/reload/start: write=%d reload=%d start=%v", f.writeCalls, f.reloadCalls, f.startCalls)
	}
	if !bytes.Contains(out.Bytes(), []byte("[Container]")) {
		t.Errorf("up --dry-run must print rendered unit text, got %q", out.String())
	}
}

// TestLifecycleUpMigratesMissingInferenceSecret is the up-side of the GHSA-qxg9
// (ADR-0011) upgrade migration: an existing install whose config.toml predates the
// inference bearer (InferenceSecret == "") gets one generated and persisted on its
// next `up`, and the env file is (re)written — BEFORE any dry-run skips it (a
// --dry-run must write nothing, matching its documented contract).
func TestLifecycleUpMigratesMissingInferenceSecret(t *testing.T) {
	units := twoUnitStack()
	plan := orchestrate.Plan{Changed: units}

	t.Run("a real up generates, persists once, and writes the env file", func(t *testing.T) {
		f := newFakeLifecycleDeps(t, units, plan)
		f.inferenceSecret = ""

		cmd, _, errOut := lifecycleTestCmd()
		if code := runUp(cmd, upOpts{}, nil, f.lifecycleDeps); code != exitPass {
			t.Fatalf("up exit = %d, want 0; stderr = %q", code, errOut.String())
		}
		if f.saveConfigCalls != 1 {
			t.Errorf("saveConfig calls = %d, want 1 (generated once)", f.saveConfigCalls)
		}
		if f.savedInferenceSecret == "" {
			t.Error("saved inference secret is empty, want a generated non-empty bearer")
		}
		if f.inferenceSecretEnvCalls != 1 {
			t.Errorf("writeInferenceSecretEnv calls = %d, want 1", f.inferenceSecretEnvCalls)
		}
	})

	t.Run("--dry-run skips the migration entirely (writes nothing)", func(t *testing.T) {
		f := newFakeLifecycleDeps(t, units, plan)
		f.inferenceSecret = ""

		cmd, _, errOut := lifecycleTestCmd()
		if code := runUp(cmd, upOpts{dryRun: true}, nil, f.lifecycleDeps); code != exitPass {
			t.Fatalf("up --dry-run exit = %d, want 0; stderr = %q", code, errOut.String())
		}
		if f.saveConfigCalls != 0 || f.inferenceSecretEnvCalls != 0 {
			t.Errorf("--dry-run must persist/write nothing: saveConfig=%d writeEnv=%d", f.saveConfigCalls, f.inferenceSecretEnvCalls)
		}
	})
}

// TestLifecycleRestartMigratesMissingInferenceSecret is restart's side of the same
// migration: `restart` has no --dry-run, so it always self-heals a missing bearer
// before rendering.
func TestLifecycleRestartMigratesMissingInferenceSecret(t *testing.T) {
	units := twoUnitStack()
	plan := orchestrate.Plan{Changed: units}
	f := newFakeLifecycleDeps(t, units, plan)
	f.inferenceSecret = ""

	cmd, _, errOut := lifecycleTestCmd()
	if code := runRestart(cmd, nil, f.lifecycleDeps); code != exitPass {
		t.Fatalf("restart exit = %d, want 0; stderr = %q", code, errOut.String())
	}
	if f.saveConfigCalls != 1 || f.savedInferenceSecret == "" {
		t.Errorf("restart must generate+persist the missing bearer once: calls=%d secret=%q", f.saveConfigCalls, f.savedInferenceSecret)
	}
	if f.inferenceSecretEnvCalls != 1 {
		t.Errorf("writeInferenceSecretEnv calls = %d, want 1", f.inferenceSecretEnvCalls)
	}
}

// TestLifecycleUpTargetsNamedService: `up villa-llama` reconciles the whole stack
// but starts only the named service.
func TestLifecycleUpTargetsNamedService(t *testing.T) {
	units := twoUnitStack()
	plan := orchestrate.Plan{Changed: units}
	f := newFakeLifecycleDeps(t, units, plan)

	cmd, _, _ := lifecycleTestCmd()
	code := runUp(cmd, upOpts{}, []string{"villa-llama"}, f.lifecycleDeps)
	if code != exitPass {
		t.Fatalf("up villa-llama exit = %d, want 0", code)
	}
	if len(f.startCalls) != 1 || !contains(f.startCalls, "villa-llama.service") {
		t.Errorf("up villa-llama should start exactly villa-llama.service, started %v", f.startCalls)
	}
}

// TestLifecycleUnknownServiceBlocks: an unknown service name on up/down/restart
// exits 1 and fires ZERO seam calls.
func TestLifecycleUnknownServiceBlocks(t *testing.T) {
	units := twoUnitStack()
	plan := orchestrate.Plan{Changed: units}

	t.Run("up", func(t *testing.T) {
		f := newFakeLifecycleDeps(t, units, plan)
		cmd, _, errOut := lifecycleTestCmd()
		code := runUp(cmd, upOpts{}, []string{"nope"}, f.lifecycleDeps)
		if code != exitBlocked {
			t.Fatalf("up nope exit = %d, want 1", code)
		}
		if f.writeCalls != 0 || len(f.startCalls) != 0 {
			t.Errorf("unknown-service up must fire zero seams: write=%d start=%v", f.writeCalls, f.startCalls)
		}
		if !bytes.Contains(errOut.Bytes(), []byte("nope")) {
			t.Errorf("unknown-service up should name the bad service, got %q", errOut.String())
		}
	})
	t.Run("down", func(t *testing.T) {
		f := newFakeLifecycleDeps(t, units, plan)
		cmd, _, _ := lifecycleTestCmd()
		code := runDown(cmd, []string{"nope"}, f.lifecycleDeps)
		if code != exitBlocked {
			t.Fatalf("down nope exit = %d, want 1", code)
		}
		if len(f.stopCalls) != 0 {
			t.Errorf("unknown-service down must fire zero seams: stop=%v", f.stopCalls)
		}
	})
	t.Run("restart", func(t *testing.T) {
		f := newFakeLifecycleDeps(t, units, plan)
		cmd, _, _ := lifecycleTestCmd()
		code := runRestart(cmd, []string{"nope"}, f.lifecycleDeps)
		if code != exitBlocked {
			t.Fatalf("restart nope exit = %d, want 1", code)
		}
		if len(f.restartCalls) != 0 || f.writeCalls != 0 {
			t.Errorf("unknown-service restart must fire zero seams: restart=%v write=%d", f.restartCalls, f.writeCalls)
		}
	})
}

// TestLifecycleDownStopsWithoutRemovingUnits: `down` stops the service(s) and never
// writes or removes a unit (removal is uninstall).
func TestLifecycleDownStopsWithoutRemovingUnits(t *testing.T) {
	units := twoUnitStack()
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{})

	cmd, _, _ := lifecycleTestCmd()
	code := runDown(cmd, nil, f.lifecycleDeps)
	if code != exitPass {
		t.Fatalf("down exit = %d, want 0", code)
	}
	if !contains(f.stopCalls, "villa-llama.service") {
		t.Errorf("down should stop villa-llama.service, stopped %v", f.stopCalls)
	}
	if f.writeCalls != 0 {
		t.Errorf("down must never write/remove units, write=%d", f.writeCalls)
	}
}

// TestLifecycleRestartReconcilesThenRestarts: `restart` reconciles first (so a
// config edit is applied) then restarts; a changed plan is written before restart.
func TestLifecycleRestartReconcilesThenRestarts(t *testing.T) {
	units := twoUnitStack()
	plan := orchestrate.Plan{Changed: units}
	f := newFakeLifecycleDeps(t, units, plan)

	cmd, _, _ := lifecycleTestCmd()
	code := runRestart(cmd, nil, f.lifecycleDeps)
	if code != exitPass {
		t.Fatalf("restart exit = %d, want 0", code)
	}
	if f.writeCalls != 1 || f.reloadCalls != 1 {
		t.Errorf("restart should reconcile (write+reload) first: write=%d reload=%d", f.writeCalls, f.reloadCalls)
	}
	if !contains(f.restartCalls, "villa-llama.service") {
		t.Errorf("restart should restart villa-llama.service, restarted %v", f.restartCalls)
	}
}

// TestLifecycleVerbsRegistered: up/down/restart/logs are wired into the root tree.
func TestLifecycleVerbsRegistered(t *testing.T) {
	root := newRoot()
	for _, name := range []string{"up", "down", "restart", "logs"} {
		c, _, err := root.Find([]string{name})
		if err != nil || c.Name() != name {
			t.Errorf("`%s` verb not registered: %v", name, err)
		}
	}
}

// TestLogsPrintsJournalForNamedService: `logs villa-llama` prints the stubbed
// journal text for that service (non-follow path).
func TestLogsPrintsJournalForNamedService(t *testing.T) {
	units := twoUnitStack()
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{})

	cmd, out, _ := lifecycleTestCmd()
	code := runLogs(cmd, logsOpts{}, []string{"villa-llama"}, f.lifecycleDeps)
	if code != exitPass {
		t.Fatalf("logs exit = %d, want 0", code)
	}
	if !contains(f.journalCalls, "villa-llama.service") {
		t.Errorf("logs should read villa-llama.service journal, read %v", f.journalCalls)
	}
	if !bytes.Contains(out.Bytes(), []byte("ROCm0")) {
		t.Errorf("logs should print the journal text, got %q", out.String())
	}
}

// TestLogsDefaultsToInferenceService: `logs` with no arg defaults to the single
// inference service.
func TestLogsDefaultsToInferenceService(t *testing.T) {
	units := twoUnitStack()
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{})

	cmd, _, _ := lifecycleTestCmd()
	code := runLogs(cmd, logsOpts{}, nil, f.lifecycleDeps)
	if code != exitPass {
		t.Fatalf("logs (no arg) exit = %d, want 0", code)
	}
	if !contains(f.journalCalls, "villa-llama.service") {
		t.Errorf("logs with no arg should default to villa-llama.service, read %v", f.journalCalls)
	}
}

// TestLogsFollowUsesFollowSeam: `logs villa-llama -f` calls the follow seam.
func TestLogsFollowUsesFollowSeam(t *testing.T) {
	units := twoUnitStack()
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{})

	cmd, _, _ := lifecycleTestCmd()
	code := runLogs(cmd, logsOpts{follow: true}, []string{"villa-llama"}, f.lifecycleDeps)
	if code != exitPass {
		t.Fatalf("logs -f exit = %d, want 0", code)
	}
	if !contains(f.journalCalls, "villa-llama.service") {
		t.Errorf("logs -f should follow villa-llama.service, calls %v", f.journalCalls)
	}
}

// TestLogsUnknownServiceBlocks: an unknown service exits 1 and reads no journal.
func TestLogsUnknownServiceBlocks(t *testing.T) {
	units := twoUnitStack()
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{})

	cmd, _, errOut := lifecycleTestCmd()
	code := runLogs(cmd, logsOpts{}, []string{"nope"}, f.lifecycleDeps)
	if code != exitBlocked {
		t.Fatalf("logs nope exit = %d, want 1", code)
	}
	if len(f.journalCalls) != 0 {
		t.Errorf("unknown-service logs must read no journal, read %v", f.journalCalls)
	}
	if !bytes.Contains(errOut.Bytes(), []byte("nope")) {
		t.Errorf("unknown-service logs should name the bad service, got %q", errOut.String())
	}
}

// gatedOff is the web-search pair a config with web search turned off no longer
// renders, still on disk from the run that had it on.
func gatedOff() []orchestrate.Unit {
	return []orchestrate.Unit{
		{Name: "villa-searxng.container", Text: "[Container]\nImage=searxng\n"},
		{Name: "villa-websafe.container", Text: "[Container]\nImage=websafe\n"},
	}
}

// TestLifecycleUpStopsAndRemovesAGatedOffUnit (#330): `up` after a config edit that
// turned web search off stops the running searxng service, removes both unit files
// and reloads, and starts nothing: no rendered unit changed.
func TestLifecycleUpStopsAndRemovesAGatedOffUnit(t *testing.T) {
	units := twoUnitStack()
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{Unchanged: units, Removed: gatedOff()})
	f.active = map[string]bool{"villa-llama.service": true, "villa-searxng.service": true, orchestrate.DashboardServiceName: true}

	cmd, out, errOut := lifecycleTestCmd()
	if code := runUp(cmd, upOpts{}, nil, f.lifecycleDeps); code != exitPass {
		t.Fatalf("up exit = %d, want 0 (stderr %q)", code, errOut.String())
	}
	if want := []string{"villa-searxng.service"}; !equalStrings(f.stopCalls, want) {
		t.Errorf("stopped %v, want %v", f.stopCalls, want)
	}
	if f.removeCalls != 1 || f.reloadCalls != 1 || f.writeCalls != 0 {
		t.Errorf("remove=%d reload=%d write=%d, want one removal, one reload and no write", f.removeCalls, f.reloadCalls, f.writeCalls)
	}
	if len(f.startCalls) != 0 || len(f.restartCalls) != 0 {
		t.Errorf("started %v restarted %v, want nothing", f.startCalls, f.restartCalls)
	}
	if got := out.String(); !strings.Contains(got, "removed 2 unit(s) no longer rendered: villa-searxng.container, villa-websafe.container") || strings.Contains(got, "no changes") {
		t.Errorf("up output %q, want the removal named and no no-change claim", got)
	}
}

// TestLifecycleUpRemovalOnlyStillStartsAStoppedService (#399): a removal-only apply
// changes no rendered unit, but a targeted service that is stopped is still started.
func TestLifecycleUpRemovalOnlyStillStartsAStoppedService(t *testing.T) {
	units := twoUnitStack()
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{Unchanged: units, Removed: gatedOff()})
	f.active = map[string]bool{"villa-searxng.service": true, orchestrate.DashboardServiceName: true}

	cmd, _, errOut := lifecycleTestCmd()
	if code := runUp(cmd, upOpts{}, nil, f.lifecycleDeps); code != exitPass {
		t.Fatalf("up exit = %d, want 0 (stderr %q)", code, errOut.String())
	}
	if want := []string{"villa-llama.service"}; !equalStrings(f.startCalls, want) {
		t.Errorf("start calls = %v, want %v", f.startCalls, want)
	}
}

// TestLifecycleUpDryRunNamesTheUnitsItWouldRemove: the preview names each removal and
// stops nothing.
func TestLifecycleUpDryRunNamesTheUnitsItWouldRemove(t *testing.T) {
	units := twoUnitStack()
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{Unchanged: units, Removed: gatedOff()})
	f.active = map[string]bool{"villa-searxng.service": true}

	cmd, out, _ := lifecycleTestCmd()
	if code := runUp(cmd, upOpts{dryRun: true}, nil, f.lifecycleDeps); code != exitPass {
		t.Fatalf("up --dry-run exit = %d, want 0", code)
	}
	want := "dry-run: villa-searxng.container would be stopped and removed\n" +
		"dry-run: villa-websafe.container would be stopped and removed\n" +
		"dry-run: 0 unit(s) would be written, 2 removed (nothing written)\n"
	if out.String() != want {
		t.Errorf("dry-run output:\n%s\nwant:\n%s", out.String(), want)
	}
	if len(f.stopCalls) != 0 || f.removeCalls != 0 || f.reloadCalls != 0 {
		t.Errorf("a dry run touched the host: stop=%v remove=%d reload=%d", f.stopCalls, f.removeCalls, f.reloadCalls)
	}
}

// TestUninstallUnitsIncludeTheGatedOffUnits (#330): uninstall tears down the
// registry units on disk the config no longer renders, after the rendered stack so
// the reversed stop order stops them first.
func TestUninstallUnitsIncludeTheGatedOffUnits(t *testing.T) {
	units := twoUnitStack()
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{Unchanged: units, Removed: gatedOff()})
	got, _, err := f.uninstallUnits()
	if err != nil {
		t.Fatalf("uninstallUnits: %v", err)
	}
	want := append(twoUnitStack(), gatedOff()...)
	if len(got) != len(want) {
		t.Fatalf("uninstallUnits = %d units, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Name != want[i].Name {
			t.Errorf("unit %d = %s, want %s", i, got[i].Name, want[i].Name)
		}
	}
}

// TestLifecycleUpDryRunRefusesWhatUpRefuses: `up --dry-run` runs the image check the
// real `up` runs, so it exits non-zero with the same refusal instead of a false 0 (#498).
func TestLifecycleUpDryRunRefusesWhatUpRefuses(t *testing.T) {
	units := twoUnitStack()
	f := newFakeLifecycleDeps(t, units, orchestrate.Plan{Changed: units})
	f.stack.CheckImages = func([]orchestrate.Unit) error { return errors.New("refusing: villa build image") }

	cmd, _, errOut := lifecycleTestCmd()
	if code := runUp(cmd, upOpts{dryRun: true}, nil, f.lifecycleDeps); code == exitPass {
		t.Fatalf("up --dry-run exit = %d, want non-zero", code)
	}
	if !strings.Contains(errOut.String(), "villa build image") {
		t.Errorf("stderr = %q, want the refusal", errOut.String())
	}
}
