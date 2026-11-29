package main

import (
	"context"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/backendswap"
	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/prove"
	"github.com/MatrixMagician/VillaStraylight/internal/recommend"
	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
	"github.com/MatrixMagician/VillaStraylight/internal/stacklock"
)

// backendRecorder records the side-effecting backendswap.Deps seam calls so the
// cmd-layer tests assert the cobra/exit-mapping wiring + the dry-run-mutates-nothing
// property, for the speculation and tools-mode verbs. The verbatim
// capture→mutate→prove→rollback ORDERING is asserted on the frame; here we only check
// the exit codes + messages the cobra caller maps backendswap.Result to, and that
// --dry-run fires ZERO mutate seams.
type backendRecorder struct {
	saved       []config.VillaConfig // SaveConfig calls
	written     int                  // ReconcileAndWrite calls
	restarted   []string             // Restart calls
	captured    int                  // CaptureUnits calls
	restored    int                  // RestoreUnits calls
	reloaded    int                  // DaemonReload calls
	proved      []string             // Prove targets
	curBackend  string               // LoadConfig's current backend
	fits        bool                 // FitsModel result
	fitReason   string               // FitsModel reason on !fits
	captureErr  error                // CaptureUnits error (refuse path)
	writeErr    error                // ReconcileAndWrite error (rollback path)
	proveStatus string               // Prove verdict status
	proveDetail string               // Prove verdict detail
}

// newBackendStub builds a fake *backendswap.Deps over a recorder so a swap verb is
// driven without a live host. Sensible pass-through defaults (fits, prove-pass) are
// overridden per-subtest via the recorder fields.
func newBackendStub(rec *backendRecorder) *backendswap.Deps {
	return &backendswap.Deps{
		Tx: stackapply.TxDeps{
			// Late-bound, so a test that overrides acquireStackLock reaches the frame.
			Lock: func() (*stacklock.Lock, error) { return acquireStackLock() },
			LoadConfig: func() (config.VillaConfig, error) {
				return config.VillaConfig{Model: "current-model", Backend: rec.curBackend}, nil
			},
			Capture: func(config.VillaConfig) (map[string]string, error) {
				if rec.captureErr != nil {
					return nil, rec.captureErr
				}
				rec.captured++
				return map[string]string{"villa-llama.container": "PRIOR-UNIT"}, nil
			},
			SaveConfig: func(c config.VillaConfig) error {
				rec.saved = append(rec.saved, c)
				return nil
			},
			Apply: func(config.VillaConfig) (stackapply.Applied, error) {
				rec.written++
				if rec.writeErr != nil {
					return stackapply.Applied{}, rec.writeErr
				}
				return stackapply.Applied{Changed: []orchestrate.Unit{{Name: "villa-llama.container"}}}, nil
			},
			Restore: func(map[string]string) error {
				rec.restored++
				return nil
			},
			DaemonReload: func() error {
				rec.reloaded++
				return nil
			},
			IsActive: func(string) (string, error) { return "active", nil },
			Restart: func(service string) error {
				rec.restarted = append(rec.restarted, service)
				return nil
			},
			Prove: func(_ context.Context, target string) prove.Verdict {
				rec.proved = append(rec.proved, target)
				return prove.Verdict{Status: rec.proveStatus, Detail: rec.proveDetail}
			},
			Service: installServiceName,
		},
		FitsModel: func(_ config.VillaConfig) (bool, string) {
			return rec.fits, rec.fitReason
		},
	}
}

// TestBackendRegistered: the `backend` noun and its show subcommand are wired into
// the command tree, and `set` is gone (ADR-0048): there is one runtime to show.
func TestBackendRegistered(t *testing.T) {
	root := newRoot()
	backend, _, err := root.Find([]string{"backend"})
	if err != nil || backend.Name() != "backend" {
		t.Fatalf("`backend` noun not registered: %v", err)
	}
	if c, _, err := root.Find([]string{"backend", "show"}); err != nil || c.Name() != "show" {
		t.Fatalf("`backend show` subcommand not registered: %v", err)
	}
	for _, c := range backend.Commands() {
		if c.Name() == "set" {
			t.Error("`backend set` is still registered")
		}
	}
}

// TestBackendShow: `backend show` reports the active backend (cfg.Backend) plus its
// resolved image tag, and --json emits the {backend,image} shape. The empty-config
// default resolves to rocm with its pinned image.
func TestBackendShow(t *testing.T) {
	// Point config at an empty temp dir so LoadVilla returns the defaults (backend
	// "rocm"); no real XDG config is touched.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	t.Run("human table shows backend + image", func(t *testing.T) {
		cmd, out, _ := newTestCmd()
		code := runBackendShow(cmd, false)
		if code != exitPass {
			t.Fatalf("expected exit 0, got %d", code)
		}
		s := out.String()
		if !strings.Contains(s, "rocm") {
			t.Errorf("show output missing the active backend, got %q", s)
		}
		if !strings.Contains(s, "image") || !strings.Contains(s, "@sha256:") {
			t.Errorf("show output missing the resolved image tag, got %q", s)
		}
	})

	t.Run("--json emits {backend,image}", func(t *testing.T) {
		cmd, out, _ := newTestCmd()
		code := runBackendShow(cmd, true)
		if code != exitPass {
			t.Fatalf("expected exit 0, got %d", code)
		}
		s := out.String()
		if !strings.Contains(s, `"backend"`) || !strings.Contains(s, `"image"`) {
			t.Errorf("json output missing backend/image keys, got %q", s)
		}
		if !strings.Contains(s, "rocm") {
			t.Errorf("json output missing the active backend value, got %q", s)
		}
	})
}

// TestProveTargetIsTheServedCoder guards #261. In swap-residency coding mode
// villa-llama serves the coder at the agent ctx, so the cutover proof after a backend,
// speculation, tools-mode or model swap must drive the coder's file, ctx and weight
// footprint. Proving the chat model computes the GTT floor from weights that are not
// resident, and a failure there rolls the swap back for the wrong reason.
func TestProveTargetIsTheServedCoder(t *testing.T) {
	const chat, coder = "qwen3.6-35b-a3b", "qwen3-coder-30b-a3b"
	cfg := config.VillaConfig{
		Model: chat, Ctx: 32768, Backend: "rocm",
		CodingMode: true, CoderModel: coder, CoderAgentCtx: 65536,
	}
	cat, _, err := catalog.Load("")
	if err != nil {
		t.Fatal(err)
	}
	weight := func(id string) uint64 {
		return recommend.Pick(fixtureProfile(), cat, recommend.Overrides{Model: id, Speculation: config.SpeculationOff},
			nil).WeightBytes
	}
	if weight(chat) == weight(coder) {
		t.Fatalf("fixture needs a chat and a coder whose weights differ, both are %d", weight(chat))
	}
	m, _ := cat.FindByID(coder)

	got, err := proveTarget(cfg, inference.ROCmBackendForTest(), fixtureProfile())
	if err != nil {
		t.Fatalf("proveTarget: %v", err)
	}
	if got.ModelID != coder || got.ModelFile != m.PrimaryFile() || got.ContextLen != cfg.CoderAgentCtx {
		t.Errorf("proof target = %q %q ctx %d, want the served coder %q %q ctx %d",
			got.ModelID, got.ModelFile, got.ContextLen, coder, m.PrimaryFile(), cfg.CoderAgentCtx)
	}
	if got.WeightBytes != weight(coder) {
		t.Errorf("proof weight footprint = %d, want the served coder's %d (the chat model's is %d)",
			got.WeightBytes, weight(coder), weight(chat))
	}
}
