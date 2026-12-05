package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/backendswap"
	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/prove"
	"github.com/MatrixMagician/VillaStraylight/internal/recommend"
	"github.com/MatrixMagician/VillaStraylight/internal/residency"
	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
	"github.com/MatrixMagician/VillaStraylight/internal/stacklock"
)

// acquireStackLock takes the cross-process advisory lock (ADR-0010), BLOCKING until
// any other stack mutation (another CLI invocation, or the dashboard's
// model-switch handler) releases it. The lock file lives beside config.toml, so the
// CLI and the dashboard always target the SAME file regardless of which one runs
// first.
//
// It is the CLI's binding of the swap transaction frame's lock (liveTxDeps), and
// the lock the locked flows take themselves before their first config read;
// lockRules in lock_guard_test.go is the authority on which verbs those are. Never call it from a path
// that already holds the lock: flock does not nest, so the second Acquire deadlocks.
// TestEveryStackMutationHoldsTheLock (lock_guard_test.go) fails the build when a
// stack mutation takes neither, and when a verb nests one.
//
// A package-level var (the pullFn seam's shape): tests override it so a cobra
// caller's exit-mapping test never touches the real $XDG_CONFIG_HOME/villa on
// the machine running the test.
var acquireStackLock = func() (*stacklock.Lock, error) {
	cfgPath, err := config.Path()
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	return lockConfigDir(filepath.Dir(cfgPath))
}

// tryStackLock is the non-blocking twin of acquireStackLock, the dashboard's binding of
// the frame's lock: a change while another holds it fails at once with
// stacklock.ErrBusy, which the dashboard answers 409, rather than hanging a request.
// A package-level var for the same reason acquireStackLock is one.
var tryStackLock = func() (*stacklock.Lock, error) {
	cfgPath, err := config.Path()
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	return lockIn(filepath.Dir(cfgPath), stacklock.TryAcquire)
}

// lockConfigDir takes the stack lock in dir, blocking.
func lockConfigDir(dir string) (*stacklock.Lock, error) {
	return lockIn(dir, stacklock.Acquire)
}

// lockIn takes the stack lock in dir with acquire, creating dir at SaveVilla's 0700
// first: before the first install it does not exist yet, and the lock is taken before
// the config is ever written (#450).
func lockIn(dir string, acquire func(path string) (*stacklock.Lock, error)) (*stacklock.Lock, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the villa config directory: %w", err)
	}
	return acquire(filepath.Join(dir, stacklock.FileName))
}

// liveTxDeps wires the swap transaction frame (ADR-0015) to the real host: the stack
// lock, config load/save, the capture of every unit the prior config renders, the
// apply and the restore through the live stack adapter (ADR-0013), systemd, and
// liveProve as the default cutover gate. Every swap verb's Deps carry one.
func liveTxDeps(lock func() (*stacklock.Lock, error)) stackapply.TxDeps {
	sys := orchestrate.NewSystemd()
	stack := liveStackDeps()
	return stackapply.TxDeps{
		Lock:         lock,
		LoadConfig:   config.LoadVilla,
		SaveConfig:   config.SaveVilla,
		Capture:      captureUnits(stack),
		Apply:        func(c config.VillaConfig) (stackapply.Applied, error) { return stackapply.Apply(stack, c) },
		Restore:      func(m map[string]string) error { return stackapply.Restore(stack, m) },
		DaemonReload: sys.DaemonReload,
		IsActive:     sys.IsActive,
		Restart:      sys.Restart,
		Stop:         sys.Stop,
		RemoveUnit:   removeUnitFile(stack),
		ResetFailed:  sys.ResetFailed,
		Prove:        liveProve,
		ProveSlot:    liveProveSlot,
		Service:      installServiceName,
		Busy:         servedBusy,
		BusySlot:     residentBusy,
		Warn:         warnToStderr,
	}
}

// removeUnitFile removes one unit file from the unit dir, refusing a name that would
// resolve outside it. An absent file is already removed.
func removeUnitFile(stack stackapply.Deps) func(name string) error {
	return func(name string) error {
		dir, err := stack.UnitDir()
		if err != nil {
			return err
		}
		path := filepath.Join(dir, name)
		if err := assertWithinDir(path, dir); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
}

// captureUnits reads the verbatim prior bytes of EVERY unit the prior config
// renders — the main inference unit and every resident unit (#232) — through the
// same stackapply.Plan the apply uses, plus every registry unit on disk the prior
// config does not render, which the apply may remove (ADR-0035). A unit render names
// but has never written is simply absent, which Restore then has nothing to do for.
//
// A prior config the render refuses (vision on for an entry without a projector,
// #299) is the state a swap exists to leave, so capture then takes every villa unit
// on disk instead of refusing the way out.
func captureUnits(stack stackapply.Deps) func(config.VillaConfig) (map[string]string, error) {
	return func(cfg config.VillaConfig) (map[string]string, error) {
		dir, err := stack.UnitDir()
		if err != nil {
			return nil, err
		}
		var names []string
		if plan, err := stackapply.Plan(stack, cfg); err == nil {
			for _, units := range [][]orchestrate.Unit{plan.Changed, plan.Unchanged, plan.Removed} {
				for _, u := range units {
					names = append(names, u.Name)
				}
			}
		} else if names, err = filepath.Glob(filepath.Join(dir, "villa*")); err != nil {
			return nil, err
		}
		captured := map[string]string{}
		for _, name := range names {
			text, err := os.ReadFile(filepath.Join(dir, filepath.Base(name)))
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return nil, err
			}
			captured[filepath.Base(name)] = string(text)
		}
		return captured, nil
	}
}

// backend.go is the cmd-tier `villa backend` noun and the live host wiring of the
// swap transaction frame: liveTxDeps, liveProve, and liveBackendSwapDeps, which drive
// the internal/backendswap cores (speculation set, tools-mode). `villa backend set`
// is gone (ADR-0048): ROCm 10.0 is the one runtime, so `show` is all the noun keeps.
//
// CRITICAL — backend-marker discipline (T-8-11): this file must stay LITERAL-FREE of
// backend marker tokens (the per-backend residency device token, the HSA override env
// var, the GPU-fault abort string, and any image/device literal). Every such marker
// arrives ONLY through inference.BackendFor(target).ResidencyProof(); the
// 08-01-03-extended TestSeamGrepGate now WALKS cmd/villa and fails CI on any such leak.
// Do NOT paste markers here.

// liveResidencyDeps wires the residency drive protocol to the real host. It is the
// ONE binding of internal/residency's seams to the live primitives, shared by every
// caller that proves residency, so no two proofs can drift onto different readers.
// The readiness poll and the generation probe run through c, the authenticated
// inference client, which owns the unit's address and key (ADR-0014).
func liveResidencyDeps(c inference.Client) residency.Deps {
	return residency.Deps{
		PollHealth: c.PollHealth,
		Generate:   c.GenerationProbe,
		GPUBusy:    detect.GPUBusyPercent,
		GTTUsed:    detect.GTTUsedBytes,
		// The INVOCATION-scoped journal (ResidencyJournal), never the whole-unit
		// journal, whose oldest bytes are stale prior-start output.
		Journal: orchestrate.NewSystemd().ResidencyJournal,
		// A crashed or crash-looping unit ends the ready wait as a FAIL naming its
		// last journal line, rather than a full-window timeout (#446).
		UnitState: orchestrate.NewSystemd().UnitState,
		Fold:      inference.RunningOffloadVerdict,
	}
}

// liveProve is the default cutover gate (stackapply.TxDeps.Prove). It resolves what
// is being proven — the target backend and the served model, file and ctx — and
// hands it to the shared residency drive protocol, which owns the three gates
// (bounded readiness, a real generation probe, the residency fold) and the
// Unknown-versus-negative rule.
//
// Resolution failures are prove FAILs, never a silent fallback: an unknown backend,
// an unreadable config or an unresolvable model file each refuse here, before the
// protocol runs.
//
// All ROCm/HSA/fault markers stay behind BackendFor(target).ResidencyProof() — this
// function is literal-free of them (T-8-11).
func liveProve(ctx context.Context, target string) prove.Verdict {
	backend, err := inference.BackendFor(target)
	if err != nil {
		return prove.Verdict{Status: prove.StatusFail, Detail: err.Error()}
	}

	// The source of truth for the residency seams (ConfigModel/ConfigContext) and the
	// probe's model id.
	cfg, err := config.LoadVilla()
	if err != nil {
		return prove.Verdict{Status: prove.StatusFail, Detail: "load config: " + err.Error()}
	}

	proven, err := proveTarget(cfg, backend, detect.Probe(), serviceUp)
	if err != nil {
		return prove.Verdict{Status: prove.StatusFail, Detail: err.Error()}
	}

	// liveProve is the SHARED cutover gate — speculation set, model swap, `villa
	// update`'s proveInference, tools-mode and restore all route through this ONE
	// call, so the authenticated client bound here covers all of them at once.
	return residency.ProveCutover(ctx, liveResidencyDeps(inferenceClient(cfg)), proven)
}

// proveTarget resolves what a cutover proof drives for cfg on backend, from the same
// served target the render used (stackapply.ServedTarget, #261): the coder at the
// agent ctx in swap-residency coding mode, the chat model otherwise. It returns the
// model id, its catalog-resolved GGUF file (the /props drift overlay compares
// against the FILE, never the id), the context, the GTT floor (loadedWeightBytes),
// and whether a draft sidecar loads. host sizes the footprint the way the
// recommendation does; up says which resident slots are loaded.
func proveTarget(cfg config.VillaConfig, backend inference.Backend, host detect.HostProfile, up func(service string) bool) (residency.Target, error) {
	served, ctx := stackapply.ServedTarget(cfg)
	cat, _, err := loadCatalog()
	if err != nil {
		return residency.Target{}, fmt.Errorf("resolve model file: load model catalog: %w", err)
	}
	m, ok := cat.FindByID(served)
	if !ok {
		return residency.Target{}, fmt.Errorf("resolve model file: model %q is not in the catalog — cannot resolve its weight file", served)
	}
	floor, err := loadedWeightBytes(cfg, cat, host, up)
	if err != nil {
		return residency.Target{}, err
	}
	return residency.Target{
		Service:       installServiceName,
		ModelID:       served,
		ModelFile:     m.PrimaryFile(),
		ContextLen:    ctx,
		WeightBytes:   floor,
		Markers:       backend.ResidencyProof(),
		DraftExpected: liveDraftExpected(cfg),
	}, nil
}

// loadedWeightBytes is the GTT floor every proof of cfg's stack compares against
// (ADR-0050). GTT-used is one counter for the whole GPU, so the floor is the weights
// of every server that is loaded: the served model, its draft exactly when the render
// serves one, and each resident slot that is up. A floor of one model's weights would
// be met by the other servers' memory while the proven one ran on the CPU.
func loadedWeightBytes(cfg config.VillaConfig, cat catalog.Catalog, host detect.HostProfile, up func(service string) bool) (uint64, error) {
	served, _ := stackapply.ServedTarget(cfg)
	spec := config.SpeculationOff
	if liveDraftExpected(cfg) {
		spec = config.SpeculationDraft
	}
	rec := recommend.Pick(host, cat, recommend.Overrides{Model: served, Speculation: spec}, nil)
	total := rec.WeightBytes + rec.DraftBytes
	for _, r := range cfg.Resident {
		service, err := residentServiceName(r.Model, false)
		if err != nil {
			return 0, err
		}
		if !up(service) {
			continue
		}
		total += recommend.Pick(host, cat, recommend.Overrides{Model: r.Model, Ctx: r.Ctx, Speculation: config.SpeculationOff}, nil).WeightBytes
	}
	return total, nil
}

// serviceUp reports whether a service is up. An unreadable state counts as down: a
// slot whose weights are not counted can only make a floor easier to meet, never
// fail a proof that should pass.
func serviceUp(service string) bool {
	state, err := orchestrate.NewSystemd().IsActive(service)
	return err == nil && (state == "active" || state == "activating" || state == "reloading")
}

// liveProveSlot is the cutover gate for one resident slot the transaction started or
// restarted (stackapply.TxDeps.ProveSlot, ADR-0050): the same residency protocol
// liveProve drives, on the slot's own service, journal and loopback port. A slot that
// started and was never proven could be a CPU fallback reported as a working layout.
// Resolution failures are FAILs, as in liveProve.
func liveProveSlot(ctx context.Context, cfg config.VillaConfig, slot config.ResidentModel) prove.Verdict {
	backend, err := inference.BackendFor(cfg.Backend)
	if err != nil {
		return prove.Verdict{Status: prove.StatusFail, Detail: err.Error()}
	}
	proven, err := slotTarget(cfg, slot, backend, detect.Probe(), serviceUp)
	if err != nil {
		return prove.Verdict{Status: prove.StatusFail, Detail: err.Error()}
	}
	return residency.ProveCutover(ctx, liveResidencyDeps(residentClient(cfg, slot)), proven)
}

// slotTarget resolves what a slot's proof drives: its service, model id and catalog
// file, the ctx its unit serves, and the same GTT floor as the primary's proof
// (loadedWeightBytes). A resident unit serves no draft and no projector.
func slotTarget(cfg config.VillaConfig, slot config.ResidentModel, backend inference.Backend, host detect.HostProfile, up func(service string) bool) (residency.Target, error) {
	cat, _, err := loadCatalog()
	if err != nil {
		return residency.Target{}, fmt.Errorf("resolve model file: load model catalog: %w", err)
	}
	m, ok := cat.FindByID(slot.Model)
	if !ok {
		return residency.Target{}, fmt.Errorf("resolve model file: resident model %q is not in the catalog — cannot resolve its weight file", slot.Model)
	}
	service, err := residentServiceName(slot.Model, false)
	if err != nil {
		return residency.Target{}, err
	}
	floor, err := loadedWeightBytes(cfg, cat, host, up)
	if err != nil {
		return residency.Target{}, err
	}
	return residency.Target{
		Service:     service,
		ModelID:     slot.Model,
		ModelFile:   m.PrimaryFile(),
		ContextLen:  slot.Ctx,
		WeightBytes: floor,
		Markers:     backend.ResidencyProof(),
	}, nil
}

// newBackend builds the `villa backend` noun. Its one subcommand reports the backend;
// there is nothing to switch to since ADR-0048.
func newBackend() *cobra.Command {
	backend := &cobra.Command{
		Use:   "backend",
		Short: "Show the inference GPU backend (ROCm 10.0)",
		Long:  "Show the active inference backend and its pinned image. ROCm 10.0 is the one GPU runtime villa ships (ADR-0048).",
		Args:  cobra.NoArgs,
	}
	backend.AddCommand(newBackendShow())
	return backend
}

// newBackendShow builds `villa backend show [--json]`: report the active backend
// (cfg.Backend — the source of truth) and its resolved image tag via
// inference.BackendFor(cfg.Backend).Image() (mirror status.go's BackendFor usage).
func newBackendShow() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show the active inference backend and its resolved image tag",
		Long: "Print the active inference backend read from config.toml (the source of truth) and its " +
			"resolved container image tag. --json emits the machine-readable form.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			code := runBackendShow(cmd, asJSON)
			os.Exit(code)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the backend info as JSON")
	return cmd
}

// backendShowEntry is the `backend show --json` shape: the active backend and its
// resolved image tag.
type backendShowEntry struct {
	Backend string `json:"backend"`
	Image   string `json:"image"`
}

// runBackendShow loads config, resolves the active backend's image, and renders the
// view, RETURNING the exit code (no os.Exit) so tests assert output + code.
func runBackendShow(cmd *cobra.Command, asJSON bool) int {
	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()

	cfg, err := config.LoadVilla()
	if err != nil {
		fmt.Fprintf(errOut, "backend show: load config: %v\n", err)
		return exitBlocked
	}
	// Active backend = cfg.Backend (source of truth); resolve fail-closed. The
	// resolver normalizes the empty string to the default ROCm backend; report the
	// resolved Name() so the empty-config default surfaces as "rocm".
	backend, err := inference.BackendFor(cfg.Backend)
	if err != nil {
		fmt.Fprintf(errOut, "backend show: resolve backend %q: %v\n", cfg.Backend, err)
		return exitBlocked
	}
	entry := backendShowEntry{Backend: backend.Name(), Image: backend.Image()}

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(entry); err != nil {
			fmt.Fprintf(errOut, "backend show: encode json: %v\n", err)
			return exitBlocked
		}
		return exitPass
	}
	fmt.Fprintf(out, "%-10s %s\n", "backend", entry.Backend)
	fmt.Fprintf(out, "%-10s %s\n", "image", entry.Image)
	return exitPass
}

// liveBackendSwapDeps wires the swap guards to the real host — the recommend
// fit-math against the PRESERVED model — over the live transaction frame, whose lock
// blocks (acquireStackLock) and whose proof is liveProve.
func liveBackendSwapDeps() *backendswap.Deps {
	return &backendswap.Deps{
		Tx: liveTxDeps(acquireStackLock),
		// FitsModel: reuse the recommend fit-math against the PRESERVED config model
		// (model = config, never re-pick) — the liveSwapDeps Fits closure keyed on
		// cfg.Model. A non-fit returns the bytes-needed-vs-usable remediation.
		FitsModel: func(cfg config.VillaConfig) (bool, string) {
			cat, _, err := loadCatalog()
			if err != nil {
				return false, "catalog load failed"
			}
			// Memory inputs from the PRESERVED config threaded into the closure
			// the swap fit gate sees the same shrunken envelope.
			// The speculation mode is threaded from the SAME config, so
			// `speculation set` gets ResolveSpeculation's refusal for an unqualified
			// entry back through this gate as a non-fit with the note as the reason.
			rec := recommend.Pick(detect.Probe(), cat, recommend.Overrides{Model: cfg.Model, Speculation: cfg.Speculation},
				recommend.ReservationsFor(cfg))
			if rec.Fits {
				return true, ""
			}
			// A speculation refusal is a non-fit with no memory shortfall, so report
			// its note rather than a byte count that is not the problem.
			for _, n := range rec.Notes {
				if strings.HasPrefix(n, "speculation: ") && strings.HasSuffix(n, "refusing") {
					return false, n
				}
			}
			return false, fmt.Sprintf("needs %d bytes vs %d usable", rec.TotalBytes, rec.UsableEnvelopeBytes)
		},
	}
}
