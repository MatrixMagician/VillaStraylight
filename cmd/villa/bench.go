package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/backendswap"
	"github.com/MatrixMagician/VillaStraylight/internal/bench"
	"github.com/MatrixMagician/VillaStraylight/internal/benchstore"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/llm"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/pathsafe"
)

// bench.go is the cmd-tier `villa bench` noun: the live host wiring that drives the
// pure internal/bench honest-methodology core (Plan 09-02). It holds liveMeasure
// a clone of backend.go:liveProve that swaps the GenerationProbe for the new
// llm.Complete per-request timings source while keeping the residency gate — plus the
// cobra surface (--ab / -n / --warmup / --n-predict / --json), the Result→exit
// mapping, and liveBenchDeps (the seam-wiring template, --ab Switch/Restore delegating
// to backendswap.Run, LOCKED — never re-implement switching).
//
// CRITICAL — backend-marker discipline: this file must stay LITERAL-FREE of
// backend marker tokens (the per-backend residency device token, the HSA override env
// var, the GPU-fault abort string, and any image/device literal). Every such marker
// arrives ONLY through inference.BackendFor(target).ResidencyProof(); the cmd/villa-
// walking TestSeamGrepGate (internal/inference/seam_test.go) fails CI on any leak.
// Do NOT paste markers here.

// benchProveTimeout bounds a single measured run (and, by the shared deadline context,
// the whole measure). It mirrors backend.go's proveTimeout (5m, seeded from inference's
// defaultReadyTimeout) and carries the same provenance: the load_tensors-hang guard
// (Pitfall 3). A run that never completes before this deadline is a VOID run,
// NEVER an infinite wait.
const benchProveTimeout = 5 * time.Minute

// benchBusySampleInterval is how often liveMeasure re-reads detect.GPUBusyPercent()
// DURING the decode window: a single post-call read can miss a short decode's
// busy window, so the measure samples repeatedly while tokens stream and keeps the max.
const benchBusySampleInterval = 100 * time.Millisecond

// benchPrompt is the fixed prompt every measured run sends (reproducibility,
// BENCH-02). It is a neutral, deterministic instruction so pp/tg are comparable
// across runs and across --ab sides. It carries no backend marker.
const benchPrompt = "Summarize the water cycle in three concise sentences."

// liveMeasure is the injected per-run measurement (bench.Deps.Measure). It is a clone
// of backend.go:liveProve: it probes the ALREADY-running villa-llama.service (no --rm
// container) and returns the run's pp/tg timings plus a residency verdict the pure
// bench core gates on. It composes the same residency gate as liveProve, swapping the
// boolean GenerationProbe for the new llm.Complete call that returns the server-
// computed per-request Timings (pp/tg already separated):
//
//	(a) the run is bounded by spec.Timeout (the load_tensors-hang guard),
//	(b) the measurement is a real non-streaming completion via llm.Complete,
//	(c) residency is proven via inference.RunningOffloadVerdict over the target
//	    backend's BackendFor(target).ResidencyProof() markers + the SAME concrete
//	    liveWeightBytes / liveModelFile seams status.go uses, with
//
// detect.GPUBusyPercent sampled DURING the decode.
//
// resident is reported true ONLY for inference.StatusPass; any other verdict (incl. a
// fast-but-CPU-fallback completion) marks the run VOID so the core excludes it from the
// band (offload asserted, not assumed). All backend markers stay behind ResidencyProof()
// — this function is literal-free of them.
func liveMeasure(ctx context.Context, target string, spec bench.Spec) (bench.RunTimings, bool, string, error) {
	// Resolve the backend fail-closed: an unknown target is a measure failure,
	// never a silent fallback. backend.ResidencyProof() is the ONLY source of markers.
	backend, err := inference.BackendFor(target)
	if err != nil {
		return bench.RunTimings{}, false, "", fmt.Errorf("resolve backend %q: %w", target, err)
	}

	// Load the source of truth for the residency seams (ConfigModel/ConfigContext) and
	// the completion's model id.
	cfg, err := config.LoadVilla()
	if err != nil {
		return bench.RunTimings{}, false, "", fmt.Errorf("load config: %w", err)
	}

	// Resolve the catalog-resolved GGUF filename ONCE for ConfigModel — the SAME
	// concrete seam status.go/liveProve use (cmd/villa/lifecycle.go liveModelFile).
	modelFile, err := liveModelFile(cfg)
	if err != nil {
		return bench.RunTimings{}, false, "", fmt.Errorf("resolve model file: %w", err)
	}

	// Bound the WHOLE measure by spec.Timeout. A wedged/CPU-fallback server
	// that never returns trips this deadline and is a VOID run, not an infinite wait.
	deadlineCtx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()

	// (b) REAL completion via llm.Complete, with the live gpu_busy_percent sampled
	// DURING the decode window. Start the completion in a goroutine and poll
	// detect.GPUBusyPercent() repeatedly while tokens stream, keeping the max — a single
	// post-call read can miss a short decode's busy window.
	client := inferenceClient(cfg).Chat(spec.Timeout)
	req := llm.ChatRequest{
		Model:    cfg.Model,
		Messages: []llm.Message{{Role: llm.RoleUser, Content: spec.Prompt}},
	}

	type completeResult struct {
		t   llm.Timings
		err error
	}
	doneCh := make(chan completeResult, 1)
	go func() {
		t, err := client.Complete(deadlineCtx, req, spec.NPredict, spec.Seed, spec.Temp)
		doneCh <- completeResult{t: t, err: err}
	}()

	maxBusy := detect.UnknownInt("gpu_busy_percent not sampled during completion", "")
	ticker := time.NewTicker(benchBusySampleInterval)
	defer ticker.Stop()

	var timings llm.Timings
sampleLoop:
	for {
		// Sample once up front and on every tick so even a very short decode gets at
		// least one in-flight read.
		if b := detect.GPUBusyPercent(); b.Known && (!maxBusy.Known || b.Value > maxBusy.Value) {
			maxBusy = b
		}
		select {
		case res := <-doneCh:
			// One last read at completion, then stop sampling.
			if b := detect.GPUBusyPercent(); b.Known && (!maxBusy.Known || b.Value > maxBusy.Value) {
				maxBusy = b
			}
			if res.err != nil {
				// A missing/empty `timings` block is a measurement failure, NOT a 0 tok/s
				// pass: void the run so it never pollutes the honest band (A1).
				if errors.Is(res.err, llm.ErrNoTimings) {
					return bench.RunTimings{}, false,
						"server returned no `timings` block (or zero predicted tokens) — " +
							"this build may not expose /v1 timings; cannot honestly measure tg",
						res.err
				}
				return bench.RunTimings{}, false, "completion failed: " + res.err.Error(), res.err
			}
			timings = res.t
			break sampleLoop
		case <-ticker.C:
			// keep sampling
		case <-deadlineCtx.Done():
			return bench.RunTimings{}, false,
				"completion did not finish before timeout (possible load_tensors hang or CPU-fallback stall)",
				deadlineCtx.Err()
		}
	}

	// (c) Residency proof. Read the INVOCATION-scoped journal (F-3 — ResidencyJournal),
	// then fold journal + GTT floor + the DURING-decode gpu_busy reading + the target
	// backend's markers into one Verdict. WeightBytes/ConfigModel/ConfigContext mirror
	// status.go exactly via the concrete liveWeightBytes(cfg)/liveModelFile(cfg)/cfg.Ctx
	// seams. Markers come ONLY from backend.ResidencyProof (literal-free).
	journal, _ := orchestrate.NewSystemd().ResidencyJournal(installServiceName)
	v := inference.RunningOffloadVerdict(inference.RunningOffloadInput{
		JournalText:    journal,
		GTTUsedBytes:   detect.GTTUsedBytes(),
		GPUBusyPercent: maxBusy,
		WeightBytes:    liveWeightBytes(cfg),
		ConfigModel:    modelFile,
		ConfigContext:  cfg.Ctx,
		Markers:        backend.ResidencyProof(),
		DraftExpected:  liveDraftExpected(cfg),
	})

	rt := bench.RunTimings{
		PromptPerSec:    timings.PromptPerSecond,
		PredictedPerSec: timings.PredictedPerSec,
		PromptN:         timings.PromptN,
		PredictedN:      timings.PredictedN,
		DraftN:          timings.DraftN,
		DraftAccepted:   timings.DraftNAccepted,
	}
	// resident ONLY for a true StatusPass; anything else (incl. ready+200-but-residency-
	// FAIL, the silent CPU fallback) marks this run VOID (offload asserted, not assumed).
	return rt, v.Status == inference.StatusPass, v.Detail, nil
}

// liveBenchDeps wires the pure bench core to the real host. Measure is always set
// (the single-backend, non-disruptive path benches ONLY the running backend).
// The spec is captured in the Measure closure (the run's flags ride the closure); the
// caller's SIGINT-cancellable context is threaded through bench.Run into every
// Measure/Switch/Restore call so a Ctrl-C aborts an in-flight bench, while liveMeasure
// still derives the per-run load_tensors-hang timeout from it. For --ab ONLY,
// Switch/Restore/LoadConfig are wired so the flip DELEGATES to
// backendswap.Run (the LOCKED Phase-8 transactional core, never re-implemented) and
// the original backend is restored on every exit path. For plain `villa bench`,
// Switch/Restore/LoadConfig stay nil so the core takes the single-backend branch.
func liveBenchDeps(ab bool, spec bench.Spec) *bench.Deps {
	d := &bench.Deps{
		// Measure benches the currently-configured (running) backend. liveMeasure
		// re-loads cfg each call so an --ab flip is observed on the next side.
		Measure: func(ctx context.Context) (bench.RunTimings, bool, string, error) {
			cfg, err := config.LoadVilla()
			if err != nil {
				return bench.RunTimings{}, false, "", fmt.Errorf("load config: %w", err)
			}
			return liveMeasure(ctx, cfg.Backend, spec)
		},
	}
	if !ab {
		return d
	}

	// --ab: the flip path. LoadConfig supplies the original backend (the restore
	// target); Switch/Restore delegate to backendswap.Run (LOCKED). A non-Switched/
	// non-NoOp Result is surfaced as an error so the core records the side as failed
	// and the deferred Restore still fires.
	d.LoadConfig = config.LoadVilla
	d.Switch = func(_ context.Context, target string) error {
		return benchBackendSwap(target)
	}
	d.Restore = func(_ context.Context, original string) error {
		// The pure core's deferred Restore is errcheck-suppressed (best-effort), so a
		// failed restore-to-original would otherwise be SILENT — leaving the user on the
		// non-default backend with no indication (RESEARCH Pitfall 4). Make it LOUD here,
		// the only layer that can print, then still return the error for the record.
		if err := benchBackendSwap(original); err != nil {
			fmt.Fprintf(os.Stderr,
				"bench: WARNING — failed to restore original backend %q: %v\n"+
					"  the stack may still be on the other backend — run `villa backend show` "+
					"and `villa backend set %s` to recover\n", original, err, original)
			return err
		}
		return nil
	}
	return d
}

// ---------------------------------------------------------------------------
// BENCH-03 persistence: live benchstore append seam + cmd-tier fingerprint capture.
// The pure internal/benchstore core (Plan 14-01) owns the on-disk record contract and
// imports NEITHER inference NOR detect (TestSeamGrepGate). The host fingerprint is
// captured HERE, at the cmd tier, from config + .Known-guarded detect.Probe(), and
// passed into benchstore as plain strings — benchstore stays detect-free.
// ---------------------------------------------------------------------------

// benchStoreLocation resolves BOTH the single append-only JSONL store path the live
// writer targets AND the trusted ROOT it must stay under:
//   - root = the villa data root ($XDG_DATA_HOME/villa, then ~/.local/share/villa,
//     then /var/tmp/villa)
//   - store = <root>/bench-reports.jsonl
//
// Returning the root separately is what makes the traversal guard MEANINGFUL:
// the untrusted vector is $XDG_DATA_HOME itself (an attacker-controlled env var could
// contain `..` or be a relative value and point the store anywhere). The guard
// (benchAssertStoreUnderRoot) validates the resolved store against this resolved root
// — NOT against its own parent dir, which by construction can never escape.
//
// The root is now the villa data root rather than the bare data home one level up.
// The store path is byte-identical either way; the guard is strictly tighter, since a
// path escaping into a sibling of villa/ is now also refused.
func benchStoreLocation() (store, root string) {
	root = pathsafe.DataRoot()
	return filepath.Join(root, "bench-reports.jsonl"), root
}

// benchReportsStorePath returns just the resolved store path (for WARN messages). It
// is the path half of benchStoreLocation.
func benchReportsStorePath() string {
	store, _ := benchStoreLocation()
	return store
}

// benchAssertStoreUnderRoot is the MEANINGFUL traversal guard. Unlike a check
// of the store against its own parent dir (which can never escape and is defense-
// theater), this validates the resolved store against the TRUSTED data-home root — the
// actual untrusted vector being $XDG_DATA_HOME. It rejects:
//   - an empty or NON-ABSOLUTE root (a relative $XDG_DATA_HOME — the spec requires an
//     absolute path; a relative one resolves against an unpredictable CWD), and
//   - a store that, after Clean/Abs, escapes the resolved root (a `..` injected into
//     $XDG_DATA_HOME).
//
// On rejection the caller skips persistence with a loud-but-non-fatal WARN (bench still
// exits normally) — consistent with the existing write-failure handling.
func benchAssertStoreUnderRoot(store, root string) error {
	if err := pathsafe.AssertRoot(root); err != nil {
		return fmt.Errorf("bench: refusing to write store "+
			"(set XDG_DATA_HOME to an absolute path): %w", err)
	}
	if err := pathsafe.Inside(store, root); err != nil {
		return fmt.Errorf("bench: refusing to write outside the data root: %w", err)
	}
	return nil
}

// liveBenchstoreDeps wires the pure benchstore core (Plan 14-01) to the real host
// filesystem under XDG. It mirrors liveBenchDeps's func-field seam shape. AppendLine is
// the loud-but-non-fatal write path: assert-inside-dir guard → MkdirAll 0700 →
// O_APPEND|O_CREATE|O_WRONLY 0600 → append the already-'\n'-terminated line (NEVER a
// write-whole-file/truncate). ReadAll returns the store bytes, or (nil,nil) when absent
// (no reports ≠ error; wired now so the seam is complete for Plan 03). Now supplies the
// capture timestamp.
func liveBenchstoreDeps() benchstore.Deps {
	store, root := benchStoreLocation()
	dir := filepath.Dir(store)
	return benchstore.Deps{
		AppendLine: func(line []byte) error {
			// MEANINGFUL guard: assert the resolved store stays under the
			// trusted data-home root (rejecting a `..` or non-absolute $XDG_DATA_HOME),
			// not against its own parent dir (which can never escape). On rejection the
			// caller surfaces a loud-but-non-fatal WARN; the measurement is unaffected.
			if err := benchAssertStoreUnderRoot(store, root); err != nil {
				return err
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return fmt.Errorf("bench: create store dir: %w", err)
			}
			f, err := os.OpenFile(store, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				return fmt.Errorf("bench: open store: %w", err)
			}
			defer f.Close()
			if _, err := f.Write(line); err != nil {
				return fmt.Errorf("bench: append store line: %w", err)
			}
			return nil
		},
		ReadAll: storeReader(store), // no reports yet ≠ error; benchstore.Load wraps a real read error
		Now:     time.Now,
	}
}

// captureBenchFingerprint builds the comparability Fingerprint at the cmd tier. Model /
// Quant / Ctx come from config (the single source of truth — never re-derived). The host
// facts come from detect.Probe(), .Known-guarded: an UNKNOWN gfx id / kernel serializes
// to the empty sentinel so the Plan-01 Comparable guard treats the pair as NOT comparable
// (never fabricate host identity). The benched backend is RECORDED for
// presentation but is DELIBERATELY not a comparability blocker (Comparable excludes it).
// NO detect type crosses into benchstore — only plain strings/ints.
func captureBenchFingerprint(cfg config.VillaConfig, backend string) benchstore.Fingerprint {
	hp := detect.Probe()
	gfx := ""
	if hp.IGPUGfxID.Known {
		gfx = hp.IGPUGfxID.Value
	}
	kver := ""
	if hp.KernelVersion.Known {
		kver = hp.KernelVersion.Value
	}
	// Normalize "off" to "" so an off v2 fingerprint matches a pre-#119b v1 record
	// (whose Speculation key was simply absent, decoding to "") — see
	// benchstore.Fingerprint.Speculation.
	spec := cfg.Speculation
	if spec == config.SpeculationOff {
		spec = ""
	}
	fp := benchstore.Fingerprint{
		Model:         cfg.Model,
		Quant:         cfg.Quant,
		Ctx:           cfg.Ctx,
		Backend:       backend,
		HostGfxID:     gfx,
		KernelVersion: kver,
		Speculation:   spec,
	}
	// The GPU's state when the report was recorded: context for the throughput
	// figures, read once here (after the measured runs), nil per Unknown sensor.
	hw := benchGPUHwmon()
	if hw.TempMilliC.Known {
		c := float64(hw.TempMilliC.Value) / 1000
		fp.GPUTempC = &c
	}
	if hw.PowerMicroW.Known {
		w := float64(hw.PowerMicroW.Value) / 1e6
		fp.GPUPowerW = &w
	}
	if hw.ClockHz.Known {
		mhz := hw.ClockHz.Value / 1_000_000
		fp.GPUClockMHz = &mhz
	}
	return fp
}

// benchGPUHwmon is the hwmon read captureBenchFingerprint uses; a var so tests
// need no sysfs.
var benchGPUHwmon = detect.GPUHwmon

// benchstoreWrite is the package-level indirection runBench fires AFTER a successful
// measurement to persist one saved report (BENCH-03). It mirrors benchBackendSwap/benchRun
// so bench_test.go can drive the write-hook (and its loud-but-non-fatal error path)
// without touching XDG or a live host. The default appends via benchstore.Append.
var benchstoreWrite = func(d benchstore.Deps, r benchstore.SavedReport) error {
	return benchstore.Append(d, r)
}

// runBackendSwap delegates a single --ab flip to backendswap.Run via the SAME live
// seam wiring `villa backend set` uses (liveBackendSwapDeps), mapping the typed Result
// to an error. This is the LOCKED composition (RESEARCH Pattern 4) — bench MUST NOT
// touch quadlet/systemd directly — and the swap transaction frame under it takes the
// stack lock, so a flip waits for a concurrent stack mutation (#250). A clean NoOp
// (already on target) or a proven Switch is success; any Refused/RolledBack/Err is an
// error.
// benchBackendSwap is the package-level indirection the --ab Switch/Restore closures
// call so bench_test.go can drive the failed-restore WARNING path without a
// live host. The default is the real runBackendSwap.
var benchBackendSwap = runBackendSwap

func runBackendSwap(target string) error {
	res := backendswap.Run(*liveBackendSwapDeps(), target)
	switch {
	case res.NoOp, res.Switched:
		return nil
	case res.Reason != "":
		return fmt.Errorf("switch to %s failed at %q: %s", target, res.FailedStep, res.Reason)
	case res.Err != nil:
		return fmt.Errorf("switch to %s failed at %q: %w", target, res.FailedStep, res.Err)
	default:
		return fmt.Errorf("switch to %s did not complete", target)
	}
}

// ---------------------------------------------------------------------------
// bench noun (BENCH-01/02): `villa bench [--ab] [-n N] [--warmup W] [--n-predict M]
// [--json]`. Cloned from the backend noun: RunE returns the mapped exit code (body
// RETURNS the int so tests assert output+code without a subprocess), the Result→exit
// mapping mirrors runBackendSet, and the live Deps wire every host seam to the proven
// in-repo primitives.
// ---------------------------------------------------------------------------

// newBench builds the `villa bench` noun. Plain `villa bench` measures ONLY the running
// backend non-disruptively; --ab is the only path that flips, via backendswap.Run,
// and restores the original.
func newBench() *cobra.Command {
	var (
		ab        bool
		abTarget  string
		reps      int
		warmup    int
		nPredict  int
		asJSON    bool
		asCompare bool
		asList    bool
	)
	cmd := &cobra.Command{
		Use:   "bench",
		Short: "Benchmark inference throughput (pp/tg) of the running backend, honestly",
		Long: "Measure prompt-processing (pp) and token-generation (tg) throughput of the " +
			"currently-running inference backend over N residency-checked runs (warmup discarded, " +
			"median ± stddev, identical reproducible spec). pp and tg are reported SEPARATELY — never " +
			"blended. A run whose GPU residency cannot be proven is VOID (excluded), never a slow pass; " +
			"too few resident runs is an honest WARN, not a confident band. Plain `bench` is non-disruptive " +
			"(zero backend flips). --ab additionally flips to the other backend (via the transactional " +
			"`backend set` core), benches it with the IDENTICAL spec, and ALWAYS restores the original for " +
			"a per-metric Vulkan-vs-ROCm delta. --json emits the machine-readable contract.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// BENCH-04 read-only --compare/--list dispatch. These paths NEVER run a
			// benchmark and NEVER touch the backend, so they reject combination with the
			// live-measurement flags at the cobra boundary (clone of the --ab-target-requires
			// --ab precedent shape below). Validate BEFORE building the bench.Spec.
			if asCompare || asList {
				if asCompare && asList {
					return fmt.Errorf("bench: --compare and --list are mutually exclusive — pick one")
				}
				if ab || abTarget != "" || cmd.Flags().Changed("reps") || cmd.Flags().Changed("warmup") || cmd.Flags().Changed("n-predict") {
					return fmt.Errorf("bench: --compare/--list are READ-ONLY (they never run a benchmark or " +
						"touch the backend) — they cannot be combined with --ab/--ab-target/--reps/--warmup/--n-predict")
				}
				benchCompareRun(cmd, asList, asCompare, asJSON, liveBenchstoreDeps())
				return nil
			}
			// Validate the bounded-int flags at the cobra boundary (RESEARCH Security
			// Domain V5: "-n/--n-predict are bounded ints"). Reject nonsensical values
			// up front with a clear usage error rather than letting -n 0/-n -5 fall
			// through to a confusing void-exhaustion WARN (cap := 2*reps) or sending an
			// out-of-contract negative max_tokens on the wire.
			if reps < 1 || warmup < 0 || nPredict < 1 {
				return fmt.Errorf("bench: --reps and --n-predict must be >= 1 and --warmup must be >= 0 "+
					"(got --reps=%d --warmup=%d --n-predict=%d)", reps, warmup, nPredict)
			}
			// --ab-target plumbing (Option A). The explicit target is only
			// meaningful for the --ab flip path: reject it without --ab as a usage error
			// (clearer UX than silently ignoring it).
			if abTarget != "" && !ab {
				return fmt.Errorf("bench: --ab-target requires --ab (the explicit comparison " +
					"backend is only used by the --ab flip)")
			}
			// Fail-closed validation: resolve a non-empty --ab-target via
			// the SINGLE BackendFor resolver BEFORE any switch — a typo is an actionable
			// error, never a silent flip to a wrong/missing backend.
			if abTarget != "" {
				tb, err := inference.BackendFor(abTarget)
				if err != nil {
					return fmt.Errorf("bench: invalid --ab-target %q: %w", abTarget, err)
				}
				// Reject a target that resolves to the CURRENT backend: backendswap NoOps a
				// same-backend flip, so side B would measure the SAME backend as side A and the
				// A/B would report From==To with a meaningless ~run-to-run-noise delta. Compare by
				// resolved image so a name alias (e.g. "" vs "vulkan") is caught, not just an exact
				// string match.
				if cb, cerr := inference.BackendFor(benchConfiguredBackend()); cerr == nil && cb.Image() == tb.Image() {
					return fmt.Errorf("bench: --ab-target %q resolves to the current backend; --ab compares two "+
						"DIFFERENT backends (omit --ab-target to compare against the default, or name a different backend)", abTarget)
				}
			}
			spec := bench.Spec{
				Reps:        reps,
				Warmup:      warmup,
				Prompt:      benchPrompt,
				NPredict:    nPredict,
				Seed:        benchSeed,
				Temp:        benchTemp,
				Timeout:     benchProveTimeout,
				MinResident: benchMinResident(reps),
				ABTarget:    abTarget,
			}
			benchRun(cmd, spec, ab, asJSON, liveBenchDeps(ab, spec))
			return nil
		},
	}
	cmd.Flags().BoolVar(&ab, "ab", false, "also flip to the other backend (via the transactional backend-set core), bench it with the identical spec, and restore the original — for a per-metric A/B delta")
	cmd.Flags().StringVar(&abTarget, "ab-target", "", "explicit backend the --ab flip measures against (e.g. rocm-6.4.4, rocm-6.4.4-rocwmma, vulkan) for an arbitrary-pair A/B; requires --ab; empty uses the rocm<->vulkan default flip")
	cmd.Flags().IntVarP(&reps, "reps", "n", 5, "number of residency-checked (counted) runs per side")
	cmd.Flags().IntVar(&warmup, "warmup", 1, "number of leading runs measured then discarded (cache/JIT warm)")
	cmd.Flags().IntVar(&nPredict, "n-predict", 128, "fixed max_tokens every run requests (reproducibility)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the bench result as JSON (the frozen pp/tg-separate contract)")
	cmd.Flags().BoolVar(&asCompare, "compare", false, "compare saved bench reports (read-only; pp/tg deltas, comparability-guarded) — does NOT run a benchmark or touch the backend; auto-selects the two most-recent comparable reports")
	cmd.Flags().BoolVar(&asList, "list", false, "list saved bench reports (read-only)")
	return cmd
}

// benchSeed / benchTemp are the fixed sampling params every run uses so the band is
// reproducible (BENCH-02 / RESEARCH Open Questions 2): a stable seed and greedy
// (temp 0) decoding. They are plain numeric constants, no backend marker.
const (
	benchSeed = 42
	benchTemp = 0.0
)

// benchMinResident is the residency floor below which the band is an honest void-
// exhaustion WARN (Pitfall 5). It is at least 1 and never more than the requested reps:
// require a clear majority of the requested runs to be resident before reporting a band.
func benchMinResident(reps int) int {
	if reps <= 1 {
		return 1
	}
	floor := (reps + 1) / 2
	if floor < 1 {
		floor = 1
	}
	return floor
}

// benchEntry is the `bench --json` shape — the FROZEN Phase-10 read contract. pp and tg
// tok/s are TWO SEPARATE keys per side (prompt_per_sec / predicted_per_sec with their
// stddevs), never a blended figure. The AB block (and its per-metric deltas) is present
// only for --ab. It carries ONLY numeric timings + Kept/Void + the stated conditions
// never the prompt or sampling internals beyond the reproducible spec.
type benchEntry struct {
	Mode       string          `json:"mode"` // "single" or "ab"
	Conditions benchConditions `json:"conditions"`
	Single     *benchSide      `json:"single,omitempty"`
	AB         *benchAB        `json:"ab,omitempty"`
}

// benchConditions are the stated, reproducible run conditions (BENCH-02).
type benchConditions struct {
	Warmup   int     `json:"warmup"`
	Reps     int     `json:"reps"`
	NPredict int     `json:"n_predict"`
	Seed     int     `json:"seed"`
	Temp     float64 `json:"temp"`
}

// benchSide is one backend's per-metric band: pp and tg as separate median+stddev
// figures plus the resident/void run counts.
type benchSide struct {
	Backend         string  `json:"backend"`
	PromptPerSec    float64 `json:"prompt_per_sec"`
	PromptStddev    float64 `json:"prompt_per_sec_stddev"`
	PredictedPerSec float64 `json:"predicted_per_sec"`
	PredictedStddev float64 `json:"predicted_per_sec_stddev"`
	Kept            int     `json:"kept"`
	Void            int     `json:"void"`
	// DraftAcceptance is the median draft acceptance (accepted/drafted), present
	// ONLY when Drafted > 0 — nil on the off path so the existing bench.json.golden/
	// bench-compare.json.golden stay byte-identical (append-only, #119).
	DraftAcceptance *float64 `json:"draft_acceptance,omitempty"`
	// Drafted is the number of runs that actually drafted; omitted (zero value) on
	// the off path for the same byte-identical reason.
	Drafted int `json:"drafted,omitempty"`
}

// benchAB is the two-sided comparison: each side's band + the per-metric deltas (B − A,
// positive = the To backend is faster). pp and tg deltas are SEPARATE keys.
type benchAB struct {
	From                 string    `json:"from"`
	To                   string    `json:"to"`
	A                    benchSide `json:"a"`
	B                    benchSide `json:"b"`
	DeltaPromptPerSec    float64   `json:"delta_prompt_per_sec"`
	DeltaPredictedPerSec float64   `json:"delta_predicted_per_sec"`
}

// benchRun is the package-level indirection RunE calls so bench_test.go can capture the
// constructed bench.Spec (asserting --ab-target plumbing) and assert the fail-closed
// validation NEVER reaches the run — all without firing os.Exit or touching a live host.
// The default runs the real runBench and os.Exit(code)s (the bench noun maps its result to
// a process exit code); a test override returns the captured code without exiting.
var benchRun = func(cmd *cobra.Command, spec bench.Spec, ab, asJSON bool, d *bench.Deps) int {
	code := runBench(cmd, spec, ab, asJSON, d)
	os.Exit(code)
	return code // unreachable in the default; satisfies the signature for test overrides
}

// runBench builds the bench.Spec from flags, pre-checks a reachable endpoint
// (refuse-with-remediation if none), runs the pure bench core, and maps the typed
// Result to an exit code + rendered output. The body RETURNS the int (no os.Exit) so
// tests assert output+code without a subprocess. Exit mapping: no running endpoint →
// exitBlocked (1); void-exhaustion → exitWarn (2); clean delta → exitPass (0); a
// non-methodology Err (e.g. an --ab LoadConfig/flip error) → exitBlocked.
func runBench(cmd *cobra.Command, spec bench.Spec, ab, asJSON bool, d *bench.Deps) int {
	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()

	// Pre-check a reachable inference endpoint: bench is a read-only client over the
	// already-running server. No endpoint → refuse-with-remediation (exitBlocked), never
	// a fabricated zero band.
	if !benchEndpointReachable() {
		fmt.Fprintln(errOut, "bench: no running inference endpoint — start the stack with `villa up` first")
		return exitBlocked
	}

	res := bench.Run(cmd.Context(), *d, spec)

	// A non-methodology failure (distinct from a void-exhaustion WARN): surface and block.
	if res.Err != nil {
		fmt.Fprintf(errOut, "bench: %v\n", res.Err)
		return exitBlocked
	}

	// Single-mode label: the pure core leaves res.Backend empty (it is config-unaware),
	// so the single-side header/`--json single.backend` would read `backend ():` / "".
	// Name the measured backend from the configured-backend seam here, in the cmd layer.
	// Single path ONLY (`!ab`): the --ab branch labels its sides from res.AB.From/To and
	// must not read res.Backend, so leave it untouched there.
	if !ab {
		res.Backend = benchConfiguredBackend()
	}

	entry := benchEntryFromResult(res, ab, spec)

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(entry); err != nil {
			fmt.Fprintf(errOut, "bench: encode json: %v\n", err)
			return exitBlocked
		}
	} else {
		renderBench(out, entry)
	}

	// BENCH-03: persist the run as one saved report AFTER the measurement is rendered and
	// BEFORE returning the exit code. Persist ALWAYS (A5) — including a void-exhausted run
	// (VoidExhausted=true is recorded) — so the hook fires on BOTH the exitPass and
	// exitWarn paths below. The write is loud-but-non-fatal: a failure is a stderr WARN
	// that NEVER changes the measurement's exit code (the band is the load-bearing output).
	persistBenchReport(errOut, res, ab, spec)

	// Void-exhaustion → honest WARN (exitWarn), not a confident band.
	if res.VoidExhausted {
		fmt.Fprintln(errOut, "bench: WARN — insufficient residency-checked runs to compute an honest band; "+
			"check SELinux /dev/kfd / container_use_devices on the ROCm side")
		return exitWarn
	}
	return exitPass
}

// benchConfiguredBackend names the currently-configured backend for the single-mode
// result label. It is a package-level indirection mirroring benchEndpointReachable so
// bench_test.go can drive the single-mode label without a live host (runBench stays
// drivable with a stubbed bench.Deps and no live config). The default reads
// config.LoadVilla().Backend, returning "" on a load error — it NEVER panics and NEVER
// fabricates a backend name. Single-mode-only: runBench guards the assignment with
// `if !ab` so the --ab branch (which labels sides from res.AB.From/To) is untouched.
var benchConfiguredBackend = func() string {
	cfg, err := config.LoadVilla()
	if err != nil {
		return ""
	}
	return cfg.Backend
}

// benchEndpointReachable is the read-only reachability pre-check. It is a package-level
// indirection (not a field on the LOCKED bench.Deps) so bench_test.go overrides it to
// drive the no-endpoint refusal without a live host; the default fails closed on an
// unresolvable backend and bounds a health poll through the inference client (no --rm
// container).
var benchEndpointReachable = func() bool {
	cfg, err := config.LoadVilla()
	if err != nil {
		return false
	}
	if _, err := inference.BackendFor(cfg.Backend); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ready := inferenceClient(cfg).PollHealth(ctx, 5*time.Second)
	return ready.Known && ready.Value
}

// benchEntryFromResult maps the pure bench.Result into the typed --json/render entry,
// carrying pp and tg SEPARATELY end-to-end.
func benchEntryFromResult(res bench.Result, ab bool, spec bench.Spec) benchEntry {
	conds := benchConditions{
		Warmup:   spec.Warmup,
		Reps:     spec.Reps,
		NPredict: spec.NPredict,
		Seed:     spec.Seed,
		Temp:     spec.Temp,
	}
	if ab && res.AB != nil {
		a := sideFromStats(res.AB.From, res.AB.A)
		b := sideFromStats(res.AB.To, res.AB.B)
		return benchEntry{
			Mode:       "ab",
			Conditions: conds,
			AB: &benchAB{
				From:                 res.AB.From,
				To:                   res.AB.To,
				A:                    a,
				B:                    b,
				DeltaPromptPerSec:    res.AB.DeltaPP,
				DeltaPredictedPerSec: res.AB.DeltaTG,
			},
		}
	}
	side := sideFromStats(res.Backend, res.Single)
	return benchEntry{
		Mode:       "single",
		Conditions: conds,
		Single:     &side,
	}
}

// sideFromStats folds one side's pure Stats into the typed benchSide (pp/tg separate).
// DraftAcceptance is populated ONLY when s.Drafted > 0 — a nil pointer (and the
// omitempty "drafted" key) on the off path keeps the frozen goldens byte-identical.
func sideFromStats(backend string, s bench.Stats) benchSide {
	side := benchSide{
		Backend:         backend,
		PromptPerSec:    s.MedianPP,
		PromptStddev:    s.StddevPP,
		PredictedPerSec: s.MedianTG,
		PredictedStddev: s.StddevTG,
		Kept:            s.Kept,
		Void:            s.Void,
		Drafted:         s.Drafted,
	}
	if s.Drafted > 0 {
		acc := s.MedianAcceptance
		side.DraftAcceptance = &acc
	}
	return side
}

// savedReportFromResult folds the SAME pure bench.Result data benchEntryFromResult maps
// into the benchstore on-disk types (Plan 14-01): Mode single/ab, the reproducible
// SavedSpec, the per-side SavedSide(s) with pp/tg SEPARATE (cloning sideFromStats), the
// SavedAB per-metric deltas, the VoidExhausted/Reason residency-void state, and the
// cmd-tier-captured Fingerprint. The benched backend is carried via fp.Backend (set by the
// caller) and the side labels; no backend marker literal is introduced here.
func savedReportFromResult(res bench.Result, ab bool, spec bench.Spec, fp benchstore.Fingerprint) benchstore.SavedReport {
	savedSpec := benchstore.SavedSpec{
		Prompt:   spec.Prompt,
		Reps:     spec.Reps,
		Warmup:   spec.Warmup,
		NPredict: spec.NPredict,
		Seed:     spec.Seed,
		Temp:     spec.Temp,
		ABTarget: spec.ABTarget,
	}
	report := benchstore.SavedReport{
		Spec:          savedSpec,
		VoidExhausted: res.VoidExhausted,
		Reason:        res.Reason,
		Fingerprint:   fp,
	}
	if ab && res.AB != nil {
		a := savedSideFromStats(res.AB.From, res.AB.A)
		b := savedSideFromStats(res.AB.To, res.AB.B)
		report.Mode = "ab"
		report.AB = &benchstore.SavedAB{
			From:                 res.AB.From,
			To:                   res.AB.To,
			A:                    a,
			B:                    b,
			DeltaPromptPerSec:    res.AB.DeltaPP,
			DeltaPredictedPerSec: res.AB.DeltaTG,
		}
		return report
	}
	side := savedSideFromStats(res.Backend, res.Single)
	report.Mode = "single"
	report.Single = &side
	return report
}

// savedSideFromStats folds one side's pure Stats into the benchstore SavedSide (pp/tg
// separate). It mirrors sideFromStats exactly so the on-disk numbers match `bench --json`,
// including DraftAcceptance populated ONLY when s.Drafted > 0.
func savedSideFromStats(backend string, s bench.Stats) benchstore.SavedSide {
	side := benchstore.SavedSide{
		Backend:         backend,
		PromptPerSec:    s.MedianPP,
		PromptStddev:    s.StddevPP,
		PredictedPerSec: s.MedianTG,
		PredictedStddev: s.StddevTG,
		Kept:            s.Kept,
		Void:            s.Void,
		Drafted:         s.Drafted,
	}
	if s.Drafted > 0 {
		acc := s.MedianAcceptance
		side.DraftAcceptance = &acc
	}
	return side
}

// persistBenchReport fires the BENCH-03 write-hook AFTER a successful measurement: it
// loads config (the single source of truth), captures the .Known-guarded fingerprint with
// the benched backend (single: res.Backend; ab: res.AB.From — the original), folds the
// Result into a SavedReport, and appends it via the live benchstore seam. A config-load
// failure OR a write failure is LOUD-but-NON-FATAL: a stderr WARN, NEVER a
// changed exit code (cloned from liveBenchDeps.Restore). It is called on BOTH the clean
// and void-exhaustion paths (A5 — persist always, including void runs).
//
// A config-load error must SKIP persistence (not swallow): a zero VillaConfig would make
// captureBenchFingerprint stamp Model=""/Quant=""/Ctx=0, durably persisting a zeroed
// fingerprint that later auto-selects/compares against another empty-fingerprint record
// — a quieter "fabricate identity". Skip-with-WARN instead of polluting the store.
func persistBenchReport(errOut io.Writer, res bench.Result, ab bool, spec bench.Spec) {
	cfg, err := config.LoadVilla()
	if err != nil {
		fmt.Fprintf(errOut,
			"bench: WARNING — skipping saved report: cannot load config for fingerprint: %v\n"+
				"  the measurement is unaffected; a record with an empty model/quant fingerprint "+
				"would not be honestly comparable, so it was NOT persisted\n", err)
		return
	}
	backend := res.Backend
	if ab && res.AB != nil {
		// Record the original backend as the fingerprint axis for an --ab run (the
		// from-side); Backend is presentation-only and never a comparability blocker.
		backend = res.AB.From
	}
	fp := captureBenchFingerprint(cfg, backend)
	report := savedReportFromResult(res, ab, spec, fp)
	if err := benchstoreWrite(liveBenchstoreDeps(), report); err != nil {
		fmt.Fprintf(errOut,
			"bench: WARNING — failed to persist saved report: %v\n"+
				"  the measurement is unaffected; check %s perms\n", err, benchReportsStorePath())
	}
}

// renderBench writes the human table: per side, pp tok/s (median ± stddev) and tg tok/s
// (median ± stddev) as TWO SEPARATE figures (never one blended number), plus Kept/Void
// and the stated conditions. For --ab it also shows Δpp and Δtg, each its own figure.
func renderBench(w io.Writer, e benchEntry) {
	fmt.Fprintf(w, "conditions: warmup=%d reps=%d n_predict=%d seed=%d temp=%g\n\n",
		e.Conditions.Warmup, e.Conditions.Reps, e.Conditions.NPredict, e.Conditions.Seed, e.Conditions.Temp)

	writeSide := func(label string, s benchSide) {
		fmt.Fprintf(w, "%s (%s):\n", label, s.Backend)
		fmt.Fprintf(w, "  pp tok/s: %8.2f ± %.2f\n", s.PromptPerSec, s.PromptStddev)
		fmt.Fprintf(w, "  tg tok/s: %8.2f ± %.2f\n", s.PredictedPerSec, s.PredictedStddev)
		fmt.Fprintf(w, "  kept=%d void=%d\n", s.Kept, s.Void)
		// The acceptance line only appears for a side that actually drafted — a tg
		// number without it cannot be compared across prompts (#119), but printing
		// it unconditionally would break the off-path byte-identical goldens.
		if s.DraftAcceptance != nil {
			fmt.Fprintf(w, "  acceptance: %.1f%% (drafted=%d)\n", *s.DraftAcceptance*100, s.Drafted)
		}
	}

	if e.Mode == "ab" && e.AB != nil {
		writeSide("A", e.AB.A)
		fmt.Fprintln(w)
		writeSide("B", e.AB.B)
		fmt.Fprintf(w, "\ndelta (%s -> %s):\n", e.AB.From, e.AB.To)
		fmt.Fprintf(w, "  Δpp tok/s: %+8.2f\n", e.AB.DeltaPromptPerSec)
		fmt.Fprintf(w, "  Δtg tok/s: %+8.2f\n", e.AB.DeltaPredictedPerSec)
		return
	}
	if e.Single != nil {
		writeSide("backend", *e.Single)
	}
}
