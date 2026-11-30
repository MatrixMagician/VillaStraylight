package stackapply

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
)

// host is a fake host: it records every seam call in order, the render input it was
// handed, and what was persisted and written.
type host struct {
	calls   []string
	input   orchestrate.RenderInput
	saved   []config.VillaConfig
	envText string
	written []orchestrate.Unit

	changed    bool               // whether Reconcile reports the rendered units as changed
	removed    []orchestrate.Unit // what Reconcile reports as Removed
	active     map[string]bool    // services IsActive reports running
	unreadable map[string]bool    // services whose IsActive errors with no state
	envErr     error              // injected WriteInferenceSecretEnv failure
	reloadErr  error              // injected DaemonReload failure
	removeErr  error              // injected RemoveUnits failure
	stopErr    error              // injected Stop failure

	settingsOnDisk string // what ReadSearxngSettings returns
	settingsWrites []string
}

var testCatalog = catalog.Catalog{Models: []catalog.Model{
	{ID: "chat", Shards: []catalog.Shard{{Filename: "chat.gguf"}}},
	{ID: "slot", Shards: []catalog.Shard{{Filename: "slot.gguf"}}},
	{ID: "gemma", Shards: []catalog.Shard{{Filename: "gemma.gguf"}},
		SWA: &catalog.SlidingWindow{NLayers: 50, NKVHeads: 16, HeadDim: 256, Window: 1024}},
	{ID: "coder", Shards: []catalog.Shard{{Filename: "coder.gguf"}}, CacheReuseSafe: true,
		AgentSampling: &catalog.AgentSampling{Temperature: 0.7, TopP: 0.8, TopK: 20, RepeatPenalty: 1.05}},
}}

func (h *host) deps() Deps {
	return Deps{
		Catalog:       func() (catalog.Catalog, error) { return testCatalog, nil },
		ModelsDir:     func() string { return "/models-dir" },
		HostVillaPath: func() string { return "/bin/villa" },
		Render: func(in orchestrate.RenderInput) ([]orchestrate.Unit, error) {
			h.calls = append(h.calls, "render")
			h.input = in
			return []orchestrate.Unit{{Name: "villa-llama.container", Text: "llama"}, {Name: "villa.network", Text: "net"}}, nil
		},
		UnitDir: func() (string, error) { return "/units", nil },
		Reconcile: func(units []orchestrate.Unit, _ string) (orchestrate.Plan, error) {
			h.calls = append(h.calls, "reconcile")
			if h.changed {
				return orchestrate.Plan{Changed: units, Removed: h.removed}, nil
			}
			return orchestrate.Plan{Unchanged: units, Removed: h.removed}, nil
		},
		RemoveUnits: func(p orchestrate.Plan, _ string) error {
			h.calls = append(h.calls, "remove")
			return h.removeErr
		},
		Stop: func(svc string) error {
			h.calls = append(h.calls, "stop:"+svc)
			return h.stopErr
		},
		IsActive: func(svc string) (string, error) {
			if h.unreadable[svc] {
				return "", errors.New("systemctl --user is-active " + svc + ": no state")
			}
			if h.active[svc] {
				return "active", nil
			}
			return "inactive", nil
		},
		WriteUnits: func(p orchestrate.Plan, _ string) error {
			h.calls = append(h.calls, "write")
			h.written = append(h.written, p.Changed...)
			return nil
		},
		DaemonReload: func() error {
			h.calls = append(h.calls, "reload")
			return h.reloadErr
		},
		SaveConfig: func(c config.VillaConfig) error {
			h.calls = append(h.calls, "save")
			h.saved = append(h.saved, c)
			return nil
		},
		ReadSearxngSettings: func() (string, error) { return h.settingsOnDisk, nil },
		WriteSearxngSettings: func(name, text string) error {
			h.calls = append(h.calls, "settings:"+name)
			h.settingsWrites = append(h.settingsWrites, text)
			return nil
		},
		WriteInferenceSecretEnv: func(_, text string) error {
			h.calls = append(h.calls, "env")
			h.envText = text
			return h.envErr
		},
	}
}

// TestRenderDerivesTheServedModelFromTheConfig is #249's invariant at its root: the
// served model file, the coding descriptor and the agent ctx come from the config
// alone, so every verb that renders gets coding mode without remembering it.
func TestRenderDerivesTheServedModelFromTheConfig(t *testing.T) {
	coderSpec := &inference.CodingModeSpec{CacheReuseSafe: true,
		Sampling: &inference.Sampling{Temperature: 0.7, TopP: 0.8, TopK: 20, RepeatPenalty: 1.05}}
	cases := []struct {
		name      string
		cfg       config.VillaConfig
		wantFile  string
		wantSpec  *inference.CodingModeSpec
		wantAgent int
	}{
		{"chat mode serves the chat entry at the chat ctx",
			config.VillaConfig{Model: "chat", Ctx: 8192, Backend: "rocm", CoderModel: "coder", CoderAgentCtx: 65536},
			"chat.gguf", nil, 0},
		{"swap residency serves the coder with its descriptor at the agent ctx",
			config.VillaConfig{Model: "chat", Ctx: 8192, Backend: "rocm", CodingMode: true, CoderModel: "coder", CoderAgentCtx: 65536},
			"coder.gguf", coderSpec, 65536},
		{"shared residency serves the chat entry with ITS descriptor at the agent ctx",
			config.VillaConfig{Model: "chat", Ctx: 8192, Backend: "rocm", CodingMode: true, CoderAgentCtx: 32768},
			"chat.gguf", &inference.CodingModeSpec{}, 32768},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &host{}
			if _, err := Render(h.deps(), tc.cfg); err != nil {
				t.Fatalf("Render: %v", err)
			}
			in := h.input
			if in.ModelFile != tc.wantFile {
				t.Errorf("ModelFile = %q, want %q", in.ModelFile, tc.wantFile)
			}
			if !reflect.DeepEqual(in.CodingMode, tc.wantSpec) {
				t.Errorf("CodingMode = %+v, want %+v", in.CodingMode, tc.wantSpec)
			}
			if in.AgentCtx != tc.wantAgent {
				t.Errorf("AgentCtx = %d, want %d", in.AgentCtx, tc.wantAgent)
			}
			if in.ModelsDir != "/models-dir" || in.HostVillaPath != "/bin/villa" || in.Backend.Name() != "rocm" {
				t.Errorf("ModelsDir/HostVillaPath/Backend = %q/%q/%q, want the Deps values and the config's backend",
					in.ModelsDir, in.HostVillaPath, in.Backend.Name())
			}
			if !reflect.DeepEqual(in.Cfg, tc.cfg) {
				t.Errorf("Cfg was altered by a read-only render")
			}
		})
	}
}

// TestRenderResolvesTheResidentSet: the resident slots reach the render input, so a
// re-render never drops them from the chat UI's endpoint list.
func TestRenderResolvesTheResidentSet(t *testing.T) {
	h := &host{}
	cfg := config.VillaConfig{Model: "chat", Backend: "rocm", Resident: []config.ResidentModel{{Model: "slot", Ctx: 4096, Port: 8081}}}
	if _, err := Render(h.deps(), cfg); err != nil {
		t.Fatalf("Render: %v", err)
	}
	want := []orchestrate.ResidentUnit{{Model: "slot", ModelFile: "slot.gguf", Ctx: 4096, Port: 8081}}
	if !reflect.DeepEqual(h.input.Resident, want) {
		t.Errorf("Resident = %+v, want %+v", h.input.Resident, want)
	}
}

// TestRenderResolvesTheImageModel: with image generation on, the render input
// carries the image table's entry translated into the renderer's ImageServe, so
// every verb that renders carries villa-image without a per-site field; with it
// off the field stays nil and the render is what it always was.
func TestRenderResolvesTheImageModel(t *testing.T) {
	h := &host{}
	cfg := config.VillaConfig{Model: "chat", Backend: "rocm", ImageEnabled: true, ImageModel: "z-image-turbo-q4"}
	if _, err := Render(h.deps(), cfg); err != nil {
		t.Fatalf("Render: %v", err)
	}
	want := &orchestrate.ImageServe{
		DiffusionFile: "z_image_turbo-Q4_K.gguf", TextEncoderFile: "Qwen3-4B-Instruct-2507-Q4_K_M.gguf", VAEFile: "z-image-turbo-ae.safetensors",
		Steps: 8, CfgScale: 1, Width: 1024, Height: 1024,
	}
	if !reflect.DeepEqual(h.input.Image, want) {
		t.Errorf("Image = %+v, want %+v", h.input.Image, want)
	}

	off := &host{}
	if _, err := Render(off.deps(), config.VillaConfig{Model: "chat", Backend: "rocm", ImageModel: "z-image-turbo"}); err != nil {
		t.Fatalf("Render: %v", err)
	}
	if off.input.Image != nil {
		t.Errorf("image off: Image = %+v, want nil", off.input.Image)
	}
}

// TestRenderMarksSlidingWindowModels guards the derivation ADR-0034 depends on:
// the primary unit and each resident slot are marked by their OWN catalog entry,
// so the unit serving a model with sliding-window layers is the one that caps its
// checkpoints, and a slot never takes the primary's answer.
func TestRenderMarksSlidingWindowModels(t *testing.T) {
	cases := []struct {
		name        string
		model       string
		slot        string
		wantPrimary bool
		wantSlot    bool
	}{
		{"a sliding-window primary with a plain slot", "gemma", "slot", true, false},
		{"a plain primary with a sliding-window slot", "chat", "gemma", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &host{}
			cfg := config.VillaConfig{Model: tc.model, Backend: "rocm",
				Resident: []config.ResidentModel{{Model: tc.slot, Ctx: 4096, Port: 8081}}}
			if _, err := Render(h.deps(), cfg); err != nil {
				t.Fatalf("Render: %v", err)
			}
			if h.input.SlidingWindow != tc.wantPrimary {
				t.Errorf("primary SlidingWindow = %v, want %v", h.input.SlidingWindow, tc.wantPrimary)
			}
			if got := h.input.Resident[0].SlidingWindow; got != tc.wantSlot {
				t.Errorf("slot SlidingWindow = %v, want %v", got, tc.wantSlot)
			}
		})
	}
}

// TestRenderRefusesWhatItCannotResolve: an unknown backend, served model, resident
// slot or image model is an error before the render, never a unit whose -m names a
// fabricated file.
func TestRenderRefusesWhatItCannotResolve(t *testing.T) {
	cases := map[string]struct {
		cfg  config.VillaConfig
		want string
	}{
		"unknown backend":  {config.VillaConfig{Model: "chat", Backend: "cuda"}, "resolve backend"},
		"unknown model":    {config.VillaConfig{Model: "ghost", Backend: "rocm"}, "resolve model file"},
		"unknown coder":    {config.VillaConfig{Model: "chat", Backend: "rocm", CodingMode: true, CoderModel: "ghost"}, "resolve model file"},
		"unknown resident": {config.VillaConfig{Model: "chat", Backend: "rocm", Resident: []config.ResidentModel{{Model: "ghost"}}}, "resident model"},
		"unknown image":    {config.VillaConfig{Model: "chat", Backend: "rocm", ImageEnabled: true, ImageModel: "ghost"}, "image model"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := &host{}
			_, err := Render(h.deps(), tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Render error = %v, want one naming %q", err, tc.want)
			}
			if len(h.calls) != 0 {
				t.Errorf("seams fired before the refusal: %v", h.calls)
			}
		})
	}
}

// TestApplyHealsTheSecretBeforeRendering is the one secret-heal route, ordered
// before the render: a resident set bakes the secret into the chat UI unit, so the
// render must already see the persisted secret, and the env file the units point at
// must exist before any unit is written.
func TestApplyHealsTheSecretBeforeRendering(t *testing.T) {
	h := &host{changed: true}
	cfg := config.VillaConfig{Model: "chat", Backend: "rocm"}
	changed, err := Apply(h.deps(), cfg)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	wantCalls := []string{"save", "env", "render", "reconcile", "write", "reload"}
	if !reflect.DeepEqual(h.calls, wantCalls) {
		t.Errorf("seam order = %v, want %v", h.calls, wantCalls)
	}
	if len(h.saved) != 1 || h.saved[0].InferenceSecret == "" {
		t.Fatalf("saved = %+v, want one save carrying a generated secret", h.saved)
	}
	secret := h.saved[0].InferenceSecret
	if h.input.Cfg.InferenceSecret != secret {
		t.Errorf("render saw secret %q, want the persisted %q", h.input.Cfg.InferenceSecret, secret)
	}
	if !strings.Contains(h.envText, secret) {
		t.Errorf("env file text %q does not carry the persisted secret", h.envText)
	}
	if len(changed.Changed) != 2 {
		t.Errorf("Apply returned %d changed units, want the 2 written", len(changed.Changed))
	}
}

// TestApplyReusesTheSecretAndWritesNothingUnchanged: an existing secret is never
// rotated or re-saved, its env file is still rewritten (self-healing a deleted one),
// and an unchanged stack is a true no-op for units and systemd.
func TestApplyReusesTheSecretAndWritesNothingUnchanged(t *testing.T) {
	h := &host{}
	cfg := config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "kept"}
	changed, err := Apply(h.deps(), cfg)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if want := []string{"env", "render", "reconcile"}; !reflect.DeepEqual(h.calls, want) {
		t.Errorf("seam order = %v, want %v (no save, no write, no reload)", h.calls, want)
	}
	if !strings.Contains(h.envText, "kept") || !changed.Empty() {
		t.Errorf("env text %q / changed %v, want the kept secret and no changed units", h.envText, changed)
	}
}

// TestApplyRefusesBeforeRenderingWhenTheHealFails: no unit is written that points at
// an env file villa could not write.
func TestApplyRefusesBeforeRenderingWhenTheHealFails(t *testing.T) {
	h := &host{changed: true, envErr: errors.New("disk full")}
	_, err := Apply(h.deps(), config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "kept"})
	if err == nil || !strings.Contains(err.Error(), "inference secret") {
		t.Fatalf("Apply error = %v, want an inference-secret refusal", err)
	}
	if want := []string{"env"}; !reflect.DeepEqual(h.calls, want) {
		t.Errorf("seam order = %v, want %v", h.calls, want)
	}
}

// TestApplyHealsCrushJSONAfterTheSecret guards ADR-0019's stack-apply heal: the
// HealAgentConfig seam runs after the inference-secret heal, so it sees the
// persisted secret it must write into crush.json, and before the render; a nil
// seam is skipped; a failed heal stops the apply before any unit is written.
func TestApplyHealsCrushJSONAfterTheSecret(t *testing.T) {
	t.Run("called with the healed secret before the render", func(t *testing.T) {
		h := &host{changed: true}
		d := h.deps()
		var healed []config.VillaConfig
		d.HealAgentConfig = func(c config.VillaConfig) error {
			h.calls = append(h.calls, "agent")
			healed = append(healed, c)
			return nil
		}
		if _, err := Apply(d, config.VillaConfig{Model: "chat", Backend: "rocm"}); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		want := []string{"save", "env", "agent", "render", "reconcile", "write", "reload"}
		if !reflect.DeepEqual(h.calls, want) {
			t.Errorf("seam order = %v, want %v", h.calls, want)
		}
		if len(healed) != 1 || healed[0].InferenceSecret == "" || healed[0].InferenceSecret != h.saved[0].InferenceSecret {
			t.Errorf("HealAgentConfig did not see the persisted secret (healed %d configs)", len(healed))
		}
	})

	t.Run("nil seam is skipped", func(t *testing.T) {
		h := &host{changed: true}
		d := h.deps()
		d.HealAgentConfig = nil
		if _, err := Apply(d, config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "kept"}); err != nil {
			t.Fatalf("Apply with no agent heal: %v", err)
		}
		if want := []string{"env", "render", "reconcile", "write", "reload"}; !reflect.DeepEqual(h.calls, want) {
			t.Errorf("seam order = %v, want %v", h.calls, want)
		}
	})

	t.Run("a failed heal writes no unit", func(t *testing.T) {
		h := &host{changed: true}
		d := h.deps()
		d.HealAgentConfig = func(config.VillaConfig) error {
			h.calls = append(h.calls, "agent")
			return errors.New("read-only file system")
		}
		_, err := Apply(d, config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "kept"})
		if err == nil || !strings.Contains(err.Error(), "heal crush.json") || !strings.Contains(err.Error(), "read-only file system") {
			t.Fatalf("Apply error = %v, want the wrapped crush.json heal failure", err)
		}
		if want := []string{"env", "agent"}; !reflect.DeepEqual(h.calls, want) {
			t.Errorf("seam order = %v, want %v (nothing rendered or written)", h.calls, want)
		}
	})
}

// TestApplyReportsWrittenUnitsWhenTheReloadFails: the caller's rollback must know
// what is already on disk.
func TestApplyReportsWrittenUnitsWhenTheReloadFails(t *testing.T) {
	h := &host{changed: true, reloadErr: errors.New("no manager")}
	changed, err := Apply(h.deps(), config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "kept"})
	if err == nil || !strings.Contains(err.Error(), "daemon-reload") {
		t.Fatalf("Apply error = %v, want a daemon-reload failure", err)
	}
	if len(changed.Changed) != 2 {
		t.Errorf("Apply returned %d units, want the 2 it wrote before the reload failed", len(changed.Changed))
	}
}

// orphans is a web-search pair the target config no longer renders.
var orphans = []orchestrate.Unit{
	{Name: "villa-searxng.container", Text: "SEARXNG"},
	{Name: "villa-websafe.container", Text: "WEBSAFE"},
}

// TestApplyStopsRemovesAndReloadsTheUnitsItNoLongerRenders (#330): a registry unit
// on disk that the target config no longer renders has its running service stopped,
// its file removed and systemd reloaded, inside the one apply. Only the services that
// were running are reported as stopped, so a rollback restarts exactly those.
func TestApplyStopsRemovesAndReloadsTheUnitsItNoLongerRenders(t *testing.T) {
	h := &host{removed: orphans, active: map[string]bool{"villa-searxng.service": true}}
	applied, err := Apply(h.deps(), config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "kept"})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	want := []string{"env", "render", "reconcile", "stop:villa-searxng.service", "remove", "reload"}
	if !reflect.DeepEqual(h.calls, want) {
		t.Errorf("seam order = %v, want %v", h.calls, want)
	}
	if !reflect.DeepEqual(applied.Removed, orphans) || !reflect.DeepEqual(applied.Stopped, []string{"villa-searxng.service"}) {
		t.Errorf("applied = %+v, want both orphans removed and villa-searxng.service stopped", applied)
	}
	if applied.Empty() {
		t.Error("an apply that removed units reports Empty")
	}
}

// TestApplyStopsBeforeItWritesAndReloadsOnce: a change and a removal in one apply
// stop first, write, remove, then reload once.
func TestApplyStopsBeforeItWritesAndReloadsOnce(t *testing.T) {
	h := &host{changed: true, removed: orphans, active: map[string]bool{"villa-searxng.service": true, "villa-websafe.service": true}}
	if _, err := Apply(h.deps(), config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "kept"}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	want := []string{"env", "render", "reconcile", "stop:villa-searxng.service", "stop:villa-websafe.service", "write", "remove", "reload"}
	if !reflect.DeepEqual(h.calls, want) {
		t.Errorf("seam order = %v, want %v", h.calls, want)
	}
}

// TestApplyRefusesToRemoveAUnitWhoseStateCannotBeRead (#344): an IsActive that errors
// with no state does not mean stopped. Removing the file then would leave the
// container running with nothing naming it, so the apply refuses before it stops,
// writes, removes or reloads anything, and names the service and the way out. A
// readable inactive orphan is still removed.
func TestApplyRefusesToRemoveAUnitWhoseStateCannotBeRead(t *testing.T) {
	h := &host{changed: true, removed: orphans, unreadable: map[string]bool{"villa-searxng.service": true}}
	applied, err := Apply(h.deps(), config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "kept"})
	if err == nil {
		t.Fatal("Apply removed a unit whose running state it could not read")
	}
	for _, want := range []string{"villa-searxng.service", "systemctl --user"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q (service and remediation)", err, want)
		}
	}
	for _, c := range h.calls {
		if c == "write" || c == "remove" || c == "reload" || strings.HasPrefix(c, "stop:") {
			t.Errorf("seam call %q happened before the refusal; calls %v", c, h.calls)
		}
	}
	if !applied.Empty() || len(applied.Stopped) != 0 {
		t.Errorf("applied = %+v, want nothing touched", applied)
	}
}

// TestApplyReportsWhatItStoppedWhenItFails: a failed stop or removal still names the
// services it stopped and the units it set out to remove, so the rollback brings them
// back.
func TestApplyReportsWhatItStoppedWhenItFails(t *testing.T) {
	for name, h := range map[string]*host{
		"removal fails": {removed: orphans, active: map[string]bool{"villa-searxng.service": true}, removeErr: errors.New("busy")},
		"stop fails":    {removed: orphans, active: map[string]bool{"villa-searxng.service": true}, stopErr: errors.New("timeout")},
	} {
		t.Run(name, func(t *testing.T) {
			applied, err := Apply(h.deps(), config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "kept"})
			if err == nil {
				t.Fatal("Apply swallowed the failure")
			}
			if !reflect.DeepEqual(applied.Stopped, []string{"villa-searxng.service"}) {
				t.Errorf("Stopped = %v, want the service it stopped or tried to", applied.Stopped)
			}
		})
	}
}

// TestApplyReportsTheChangedUnitsWhenTheWriteFails: a write that failed partway may
// have written some units, so the caller's rollback must be told every one it tried.
func TestApplyReportsTheChangedUnitsWhenTheWriteFails(t *testing.T) {
	h := &host{changed: true}
	d := h.deps()
	d.WriteUnits = func(orchestrate.Plan, string) error { return errors.New("no space left") }
	applied, err := Apply(d, config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "kept"})
	if err == nil || !strings.Contains(err.Error(), "write units") {
		t.Fatalf("Apply error = %v, want a write failure", err)
	}
	if len(applied.Changed) != 2 {
		t.Errorf("Apply reported %d changed units, want the 2 it tried to write", len(applied.Changed))
	}
}

// TestPlanWritesNothing: the --dry-run preview and a transaction's capture render and
// reconcile only — no secret, no env file, no unit, no reload.
func TestPlanWritesNothing(t *testing.T) {
	h := &host{changed: true}
	plan, err := Plan(h.deps(), config.VillaConfig{Model: "chat", Backend: "rocm"})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if want := []string{"render", "reconcile"}; !reflect.DeepEqual(h.calls, want) {
		t.Errorf("seam order = %v, want %v", h.calls, want)
	}
	if len(plan.Changed) != 2 {
		t.Errorf("Plan.Changed = %d units, want 2", len(plan.Changed))
	}
}

// TestRestoreWritesCapturedBytesVerbatim: a restore is the captured text, not a
// re-render; nothing captured is nothing written.
func TestRestoreWritesCapturedBytesVerbatim(t *testing.T) {
	h := &host{}
	if err := Restore(h.deps(), nil); err != nil || len(h.calls) != 0 {
		t.Fatalf("Restore(nil) = %v with calls %v, want a silent no-op", err, h.calls)
	}
	if err := Restore(h.deps(), map[string]string{"villa-llama.container": "prior bytes"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	want := []orchestrate.Unit{{Name: "villa-llama.container", Text: "prior bytes"}}
	if !reflect.DeepEqual(h.written, want) || !reflect.DeepEqual(h.calls, []string{"write"}) {
		t.Errorf("written %+v with calls %v, want %+v and one write", h.written, h.calls, want)
	}
}

// TestAnApplyNamingAnAbsentImageWritesNothing: a rendered unit that names an image
// the host cannot start (a villa-built image this host never built, ADR-0052)
// refuses the apply before any unit is stopped, written, removed or reloaded, and
// the refusal is CheckImages' own words. The check is handed every rendered unit.
func TestAnApplyNamingAnAbsentImageWritesNothing(t *testing.T) {
	h := &host{changed: true, removed: []orchestrate.Unit{{Name: "villa-image.container"}}, active: map[string]bool{"villa-image.service": true}}
	d := h.deps()
	var checked []string
	d.CheckImages = func(units []orchestrate.Unit) error {
		for _, u := range units {
			checked = append(checked, u.Name)
		}
		return errors.New("villa-stt.container names an absent image; run `villa build voice`")
	}

	applied, err := Apply(d, config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "s"})
	if err == nil || !strings.Contains(err.Error(), "villa build voice") {
		t.Fatalf("Apply err = %v, want the check's refusal", err)
	}
	if !applied.Empty() || len(applied.Stopped) != 0 {
		t.Errorf("applied = %+v, want nothing", applied)
	}
	for _, c := range h.calls {
		if c == "write" || c == "remove" || c == "reload" || strings.HasPrefix(c, "stop:") {
			t.Errorf("seam %q ran after the check refused (calls %v)", c, h.calls)
		}
	}
	if !reflect.DeepEqual(checked, []string{"villa-llama.container", "villa.network"}) {
		t.Errorf("CheckImages saw %v, want every rendered unit", checked)
	}
}

// TestPlanRunsTheImageCheckApplyRuns: the --dry-run preview refuses exactly what Apply
// refuses (#498), so `villa up --dry-run` cannot exit 0 on a stack the real `villa up`
// would refuse. The check is handed every rendered unit and nothing is written.
func TestPlanRunsTheImageCheckApplyRuns(t *testing.T) {
	h := &host{changed: true}
	d := h.deps()
	d.CheckImages = func([]orchestrate.Unit) error { return errors.New("absent image; run `villa build voice`") }

	_, err := Plan(d, config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "s"})
	if err == nil || !strings.Contains(err.Error(), "villa build voice") {
		t.Fatalf("Plan err = %v, want the check's refusal", err)
	}
	for _, c := range h.calls {
		if c == "write" || c == "remove" || c == "reload" {
			t.Errorf("seam %q ran during a preview (calls %v)", c, h.calls)
		}
	}
}

// searxngSettingsText is the settings.yml the config renders, the bytes a host's file is
// compared against.
func searxngSettingsText(t *testing.T, cfg config.VillaConfig) string {
	t.Helper()
	_, text, err := orchestrate.RenderSearxngSettings(cfg)
	if err != nil {
		t.Fatalf("RenderSearxngSettings: %v", err)
	}
	return text
}

// TestApplyWritesChangedSearxngSettingsOnce is #456: with web search on, a stack apply
// whose rendered settings.yml differs from the file on disk writes it exactly once and
// reports it, so the caller restarts villa-searxng.
func TestApplyWritesChangedSearxngSettingsOnce(t *testing.T) {
	h := &host{settingsOnDisk: "engines: [stale]"}
	cfg := config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "k", WebSearchEnabled: true}
	applied, err := Apply(h.deps(), cfg)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !applied.SettingsChanged || applied.Empty() {
		t.Errorf("Applied = %+v, want SettingsChanged and not Empty", applied)
	}
	if len(h.settingsWrites) != 1 || h.settingsWrites[0] != searxngSettingsText(t, cfg) {
		t.Errorf("settings writes = %q, want exactly the rendered settings.yml", h.settingsWrites)
	}
}

// TestApplyWritesNothingWhenSearxngSettingsMatch: a file already carrying the rendered
// bytes is left alone, so an unchanged host restarts nothing.
func TestApplyWritesNothingWhenSearxngSettingsMatch(t *testing.T) {
	cfg := config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "k", WebSearchEnabled: true}
	h := &host{settingsOnDisk: searxngSettingsText(t, cfg)}
	applied, err := Apply(h.deps(), cfg)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if applied.SettingsChanged || len(h.settingsWrites) != 0 {
		t.Errorf("SettingsChanged=%v writes=%d, want neither", applied.SettingsChanged, len(h.settingsWrites))
	}
}

// TestApplyLeavesSearxngSettingsAloneWithWebSearchOff: the gate is answered once; a
// stack without web search neither reads, writes nor deletes the file.
func TestApplyLeavesSearxngSettingsAloneWithWebSearchOff(t *testing.T) {
	h := &host{settingsOnDisk: "engines: [stale]"}
	d := h.deps()
	d.ReadSearxngSettings = func() (string, error) { t.Error("settings read with web search off"); return "", nil }
	applied, err := Apply(d, config.VillaConfig{Model: "chat", Backend: "rocm", InferenceSecret: "k"})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if applied.SettingsChanged || len(h.settingsWrites) != 0 {
		t.Errorf("web search off must touch no settings, got %+v / %d writes", applied, len(h.settingsWrites))
	}
}

// TestSettingsPendingReportsWithoutWriting is the --dry-run half: it says the file
// would change and writes nothing.
func TestSettingsPendingReportsWithoutWriting(t *testing.T) {
	h := &host{settingsOnDisk: "engines: [stale]"}
	cfg := config.VillaConfig{Model: "chat", Backend: "rocm", WebSearchEnabled: true}
	pending, err := SettingsPending(h.deps(), cfg)
	if err != nil || !pending {
		t.Fatalf("SettingsPending = %v, %v, want true", pending, err)
	}
	if len(h.settingsWrites) != 0 {
		t.Errorf("dry-run wrote settings: %q", h.settingsWrites)
	}
	if pending, _ := SettingsPending(h.deps(), config.VillaConfig{Model: "chat", Backend: "rocm"}); pending {
		t.Error("web search off must report nothing pending")
	}
}

// TestRestartChangedRestartsSearxngForChangedSettings: the same rule a changed unit
// follows. A running villa-searxng is restarted once, a stopped one is not started.
func TestRestartChangedRestartsSearxngForChangedSettings(t *testing.T) {
	applied := Applied{SettingsChanged: true}
	var restarted []string
	restart := func(s string) error { restarted = append(restarted, s); return nil }
	up := func(string) (string, error) { return "active", nil }
	got, err := RestartChanged(applied, nil, up, restart)
	if err != nil || !reflect.DeepEqual(got, []string{"villa-searxng.service"}) {
		t.Fatalf("RestartChanged = %v, %v, want villa-searxng.service", got, err)
	}
	down := func(string) (string, error) { return "inactive", nil }
	restarted = nil
	if got, _ := RestartChanged(applied, nil, down, restart); len(got) != 0 || len(restarted) != 0 {
		t.Errorf("a stopped villa-searxng must not be started, got %v", got)
	}
}
