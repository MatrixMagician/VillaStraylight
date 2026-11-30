// Package bench is the pure, Deps-injected benchmarking core for `villa bench`:
// the honest-methodology state-machine a throughput measurement must go through so
// a printed pp/tg band is trustworthy. It benches the running backend only: the
// `--ab` flip to a second backend went with the backends (ADR-0048).
//
// The methodology this core enforces:
//   - a Warmup run is measured then DISCARDED (never counted in stats);
//   - each measured run is residency-checked through the injected Measure verdict
//     a run with resident==false is VOID (excluded from Kept, counted in Void),
//     never substituted as a slow pass (offload asserted, not assumed);
//   - the measured loop is bounded by an attempt cap so an all-void host can never
//     loop forever; if fewer than spec.MinResident resident runs are collected the
//     Result is an honest void-exhaustion WARN (VoidExhausted), not a confident band;
//   - prompt-processing (pp) and token-generation (tg) are carried SEPARATELY
//     end-to-end — two median+stddev figures, never blended into one slice or number.
//
// Every host-touching action is an injected Deps field so the whole flow is driven
// from bench_test.go without a live host. The package is print-free and exit-free
// (the cobra layer in Plan 03 owns presentation), and deliberately imports NEITHER
// `internal/inference` NOR `internal/detect` so it stays literal-free of backend
// marker tokens — markers arrive ONLY through the injected Measure verdict (the
// TestSeamGrepGate invariant).
package bench

import (
	"context"
	"time"
)

// Spec is the identical, reproducible benchmark configuration every run applies.
type Spec struct {
	// Reps is the number of RESIDENT (counted) runs to collect per side.
	Reps int
	// Warmup is the number of leading runs measured then discarded (caches/JIT
	// warm). Warmup runs are not residency-gated and never enter the stats.
	Warmup int
	// Prompt is the fixed prompt every run sends (reproducibility).
	Prompt string
	// NPredict is the fixed max_tokens every run requests (reproducibility).
	NPredict int
	// Seed is the fixed sampling seed (reproducibility).
	Seed int
	// Temp is the fixed sampling temperature (reproducibility; 0 = greedy).
	Temp float64
	// Timeout bounds a single Measure call (the load_tensors-hang guard lives in the
	// live Measure wiring, Plan 03; carried here so the spec is self-describing).
	Timeout time.Duration
	// MinResident is the floor of resident runs below which the Result is an honest
	// void-exhaustion WARN rather than a confident delta.
	MinResident int
}

// RunTimings is one run's server-computed throughput, pp and tg ALREADY separated
// (the llm.Timings shape the live Measure maps in). pp and tg never share a field.
type RunTimings struct {
	// PromptPerSec is the prompt-processing (pp) rate for this run.
	PromptPerSec float64
	// PredictedPerSec is the token-generation (tg) rate for this run.
	PredictedPerSec float64
	// PromptN / PredictedN are the token counts (carried for provenance, not folded
	// into the median — the rates are what the delta compares).
	PromptN    int
	PredictedN int
	// DraftN / DraftAccepted are the pinned server's per-request speculative-decoding
	// counters (llm.Timings.DraftN/DraftNAccepted). DraftN==0 means this run drafted
	// nothing (speculation off, or the draft cache never fired) — DISTINCT from a
	// drafted-but-0%-accepted run, so statsOf must gate on DraftN>0, never divide
	// unconditionally (#119).
	DraftN        int
	DraftAccepted int
}

// Deps is the injectable seam set. Every field is a func so bench_test.go drives the
// whole flow without a live host.
type Deps struct {
	// Measure runs ONE bounded completion and returns its pp/tg timings plus the
	// residency verdict. resident==false marks a VOID run (excluded from stats); a
	// non-nil err is likewise void/error per the bounded live Measure. All backend
	// markers live behind this seam — never in this package.
	Measure func(ctx context.Context) (t RunTimings, resident bool, detail string, err error)
	// OnSideStart, if set, is invoked once at the start of the measured loop with the
	// side label and the EXACT spec it will run. It is purely observational — it fires
	// no host action and may be nil.
	OnSideStart func(side string, spec Spec)
}

// Stats are the per-side, per-metric aggregates over the KEPT (resident) runs. pp
// and tg figures are computed from separate slices — there is deliberately NO
// blended tok/s field.
type Stats struct {
	// MedianPP / StddevPP are the prompt-processing median and sample stddev.
	MedianPP float64
	StddevPP float64
	// MedianTG / StddevTG are the token-generation median and sample stddev.
	MedianTG float64
	StddevTG float64
	// Kept is the number of resident runs that entered these figures; Void is the
	// number of non-resident/error runs excluded.
	Kept int
	Void int
	// MedianAcceptance is the median per-run draft acceptance (accepted/drafted)
	// over ONLY the runs that drafted (DraftN > 0); a run that never drafted is
	// excluded rather than counted as a fabricated 0%. Meaningless when Drafted==0.
	MedianAcceptance float64
	// Drafted is the number of kept runs with DraftN > 0 — the denominator
	// MedianAcceptance was computed over.
	Drafted int
	// WarmupFailed is how many warmup runs errored (timed out or failed); a warmup is
	// never counted in the figures, but its failure is evidence about the host.
	// WarmupDetail is the first failure's detail (or error text), empty when none.
	WarmupFailed int
	WarmupDetail string
}

// Result is the typed outcome of a bench Run (not an exit code) so the cobra caller
// (Plan 03) can branch on it. pp and tg are carried SEPARATELY end-to-end.
type Result struct {
	// Backend is the benchmarked backend.
	Backend string
	// Single is the benchmarked backend's stats.
	Single Stats
	// VoidExhausted is true when fewer than spec.MinResident resident runs were
	// collected on a side — the band must NOT be presented as authoritative.
	VoidExhausted bool
	// Reason is the human explanation on a void-exhaustion WARN (empty on a clean run).
	Reason string
}

// statsOf folds a slice of kept (resident) RunTimings into per-metric Stats. pp and
// tg values are gathered into SEPARATE slices and never concatenated; Kept is the
// slice length. This is the only place the two metrics are aggregated, so the
// separation is structural.
func statsOf(kept []RunTimings) Stats {
	pp := make([]float64, 0, len(kept))
	tg := make([]float64, 0, len(kept))
	// acceptance is gathered ONLY from runs with DraftN>0: a run the ngram cache
	// never fired on is not a 0% acceptance and must not pull the median down (#119).
	acceptance := make([]float64, 0, len(kept))
	for _, r := range kept {
		pp = append(pp, r.PromptPerSec)
		tg = append(tg, r.PredictedPerSec)
		if r.DraftN > 0 {
			acceptance = append(acceptance, float64(r.DraftAccepted)/float64(r.DraftN))
		}
	}
	return Stats{
		MedianPP:         median(pp),
		StddevPP:         stddev(pp),
		MedianTG:         median(tg),
		StddevTG:         stddev(tg),
		Kept:             len(kept),
		MedianAcceptance: median(acceptance),
		Drafted:          len(acceptance),
	}
}

// benchN runs the methodology for ONE side against the current backend: spec.Warmup
// discarded Measure calls, then measured runs until spec.Reps RESIDENT runs are
// collected OR a bounded attempt cap is hit (an all-void host can never loop
// forever). resident==false (or a Measure error) increments Void and is excluded;
// kept runs are folded into per-metric Stats. The boolean reports whether the floor
// (spec.MinResident) was met.
func benchN(ctx context.Context, d Deps, spec Spec, side string) (Stats, bool) {
	if d.OnSideStart != nil {
		d.OnSideStart(side, spec)
	}
	// Warmup: measure then discard (not residency-gated, never counted). Its
	// outcome is kept: a warmup that errors is recorded, not silently dropped.
	warmupFailed, warmupDetail := 0, ""
	for range spec.Warmup {
		if ctx.Err() != nil {
			return statsOf(nil), false
		}
		_, _, detail, err := d.Measure(ctx)
		if err != nil {
			warmupFailed++
			if warmupDetail == "" {
				warmupDetail = detail
				if warmupDetail == "" {
					warmupDetail = err.Error()
				}
			}
		}
	}

	kept := make([]RunTimings, 0, spec.Reps)
	void := 0
	// Bounded attempt budget so all-void runs terminate (Pitfall 5): allow up to one
	// retry per requested rep before declaring void-exhaustion.
	attemptBudget := 2 * spec.Reps
	for attempts := 0; len(kept) < spec.Reps && attempts < attemptBudget; attempts++ {
		// Stop as soon as the caller cancels (Ctrl-C). Without this check a
		// cancelled run keeps calling Measure until the whole attempt budget is
		// burned: each call fails fast on the dead context and counts as VOID, so
		// an interrupt was reported as a residency problem ("insufficient
		// residency-checked runs") rather than as the interrupt it was.
		if ctx.Err() != nil {
			break
		}
		t, resident, _, err := d.Measure(ctx)
		if err != nil || !resident {
			void++
			continue
		}
		kept = append(kept, t)
	}

	st := statsOf(kept)
	st.Void = void
	st.WarmupFailed, st.WarmupDetail = warmupFailed, warmupDetail
	enough := len(kept) >= spec.MinResident
	return st, enough
}

// Run executes the honest benchmark and returns a typed Result. It is print-free
// and exit-free.
//
// ctx is the caller's context. main wires it to a SIGINT/SIGTERM-cancelled one and
// passes it via ExecuteContext, so cmd.Context() carries the cancellation into the
// in-flight Measure and aborts the loop. (Cobra's plain Execute() would fill an
// un-cancellable context.Background(); the cancellation is main's doing, not
// cobra's.) The per-run load_tensors-hang timeout is still derived inside the live
// Measure wiring (context.WithTimeout over this ctx), so caller cancellation and the
// per-run deadline compose rather than conflict.
func Run(ctx context.Context, d Deps, spec Spec) Result {
	// Normalize a nil context at the boundary. cobra's cmd.Context() returns nil
	// for a Command that was never Execute()d, which is exactly how the cmd-tier
	// tests construct one, so a nil can reach here from an otherwise valid caller.
	// Treating it as "no cancellation" keeps the cancellation checks below a simple
	// ctx.Err() rather than a nil-guard repeated at every use.
	if ctx == nil {
		ctx = context.Background()
	}
	st, enough := benchN(ctx, d, spec, "single")
	res := Result{Single: st}
	if !enough {
		res.VoidExhausted = true
		res.Reason = "insufficient residency-checked runs " +
			"(collected fewer than the MinResident floor) — the throughput band is not authoritative"
	}
	return res
}
