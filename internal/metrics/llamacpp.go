// Package metrics is the VillaStraylight performance reader: the parsers for
// llama-server's /metrics (Prometheus text) and /slots (JSON) bodies that feed the
// dashboard Performance panel. The bounded, authenticated scrape that fetches those
// bodies is inference.Client's (ADR-0014); this package does no I/O.
//
// Two RESEARCH corrections are baked in:
//   - the old KV-cache-usage ratio gauge NO LONGER EXISTS in current llama.cpp
//     /metrics (Pitfall 4 / A1) — it is never queried; the KV/context signal is
//     derived from /slots instead.
//   - the tok/s gauges are last-window snapshots, NOT a live "is generating?" signal
//     (Pitfall 3) — callers gate "live?" on IsGenerating (requests_processing>0 OR an
//
// is_processing slot) and render "Idle — no active generation." otherwise.
//
// Every reading degrades to a typed-Unknown (Known=false, or ok=false from the
// client), never a fabricated zero presented as a real reading.
package metrics

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// PerfSnapshot is the subset of llama-server /metrics gauges the Performance panel
// reads. Every field is a last-window gauge value; a snapshot is only meaningful as a
// live rate when IsGenerating reports true (the gauges are stale snapshots when idle
// Pitfall 3). The removed KV-cache-usage ratio gauge is deliberately absent.
type PerfSnapshot struct {
	// PromptTokensPerSec is llamacpp:prompt_tokens_seconds — average prompt-eval
	// throughput; it backs the prompt tok/s figure and the prompt-eval latency caption.
	PromptTokensPerSec float64
	// GenTokensPerSec is llamacpp:predicted_tokens_seconds — average generation throughput.
	GenTokensPerSec float64
	// RequestsProcessing is llamacpp:requests_processing — the live "is generating?"
	// gauge folded into IsGenerating.
	RequestsProcessing float64
	// RequestsDeferred is llamacpp:requests_deferred — queue depth (informational).
	RequestsDeferred float64
	// DraftTokensTotal and AcceptedTokensTotal are the speculative-decoding counters
	// spec_decode_num_draft_tokens_total and spec_decode_num_accepted_tokens_total,
	// cumulative since the unit started. They are valid only when SpecKnown: both
	// lines present and a whole count. Read the ratio through AcceptanceRate.
	DraftTokensTotal    uint64
	AcceptedTokensTotal uint64
	SpecKnown           bool
}

// AcceptanceRate is the share of drafted tokens the target model accepted, since the
// unit started. ok=false is Unknown: a body without the counters (speculation off, or
// a build that emits none), nothing drafted yet, or counters that cannot be a ratio.
// A measured 0 (drafts made, none accepted) is known, and is not Unknown.
func (s PerfSnapshot) AcceptanceRate() (rate float64, ok bool) {
	if !s.SpecKnown || s.DraftTokensTotal == 0 || s.AcceptedTokensTotal > s.DraftTokensTotal {
		return 0, false
	}
	return float64(s.AcceptedTokensTotal) / float64(s.DraftTokensTotal), true
}

// mPromptTokensTotal and mPredictedTokensTotal are the two monotonic cumulative
// counter NAME literals (declared "Counter:" in llama.cpp's tools/server/README.md).
// These are the ONLY new metric literals introduced for the cumulative-usage feature
// and — like the existing gauge names above — are confined to this package
// per 's single-home discipline (enforced by the grep gate in 15-VALIDATION.md).
// mPromptSecondsTotal is the prompt-processing time the doctor's killed-round
// reading divides by (#318).
const (
	mPromptTokensTotal    = "llamacpp:prompt_tokens_total"
	mPredictedTokensTotal = "llamacpp:tokens_predicted_total"
	mPromptSecondsTotal   = "llamacpp:prompt_seconds_total"
)

// The speculative-decoding counter names (b11430). The server log's "draft acceptance"
// line and each completion's timings carry the same figures, but only /metrics is
// cumulative and read the way the rest of this package reads it.
const (
	mDraftTokensTotal    = "llamacpp:spec_decode_num_draft_tokens_total"
	mAcceptedTokensTotal = "llamacpp:spec_decode_num_accepted_tokens_total"
)

// mCacheTokensTotal and mPromptCacheTokensTotal are the cache-effectiveness counter
// NAME literals (core half): the llama.cpp prompt-cache reuse pair
// surfaced for the agent-speed signal. cache_n is the count of prompt tokens served
// from the KV cache (a cache HIT — the work llama.cpp skipped by reusing a prior
// prefix); prompt_n is the total prompt tokens the request carried. The Plan-03
// surfacing layer computes the ratio cache_n/prompt_n (shown ONLY when BOTH are Known
// AND prompt_n>0) — NEVER a fabricated 0% here. These NAMEs are confined to this
// package per 's single-home metric-literal discipline (grep gate). An absent
// line (a llama.cpp build that does not emit the pair) degrades to typed-Unknown via
// counterFromMap — never a fabricated count.
const (
	mPromptCacheTokensTotal = "llamacpp:prompt_tokens_cache_n_total"
	mCacheTokensTotal       = "llamacpp:tokens_cache_n_total"
)

// CounterSample is the cumulative-usage counterpart to PerfSnapshot: the two monotonic
// _total counters the fold (Plan 01) accumulates from. Counters are a DIFFERENT category
// from the rate gauges (those are last-window snapshots, Pitfall 3), so they live in a
// sibling struct rather than widening PerfSnapshot.
//
// Each value carries its own typed-Unknown bool: an absent or unparseable _total line
// yields Known=false with the total left at its zero value — the caller MUST gate
// on Known and never present the bare 0 as a real reading. Values are uint64 (counts are
// exact integers; the float64→uint64 narrowing is lossless below 2^53, Pitfall 3).
type CounterSample struct {
	// PromptTokensTotal is llamacpp:prompt_tokens_total; valid only when PromptTokensKnown.
	PromptTokensTotal uint64
	// PromptTokensKnown is the typed-Unknown signal for PromptTokensTotal.
	PromptTokensKnown bool
	// PredictedTokensTotal is llamacpp:tokens_predicted_total; valid only when PredictedTokensKnown.
	PredictedTokensTotal uint64
	// PredictedTokensKnown is the typed-Unknown signal for PredictedTokensTotal.
	PredictedTokensKnown bool
	// PromptSecondsTotal is llamacpp:prompt_seconds_total, the time spent in prompt
	// processing; valid only when PromptSecondsKnown.
	PromptSecondsTotal float64
	// PromptSecondsKnown is the typed-Unknown signal for PromptSecondsTotal.
	PromptSecondsKnown bool
}

// CacheSample is the cache-effectiveness counterpart to CounterSample (
// core half): the prompt-cache reuse pair (cache_n / prompt_n) the Plan-03
// surfacing layer turns into the agent-speed cache-hit ratio. Like CounterSample
// each value carries its OWN typed-Unknown bool — an absent or unparseable line
// yields Known=false with the count left at zero, and the caller MUST gate
// on Known and never present the bare 0 as a real reading. The RATIO is NOT
// computed here: Plan 03 shows cache_n/prompt_n ONLY when BOTH are Known AND
// prompt_n>0, else the gray Unknown badge — never a fabricated 0%.
type CacheSample struct {
	// CacheN is llamacpp cache_n — prompt tokens served from the KV cache (a hit);
	// valid only when CacheKnown.
	CacheN uint64
	// CacheKnown is the typed-Unknown signal for CacheN.
	CacheKnown bool
	// PromptN is llamacpp prompt_n — total prompt tokens the request carried; valid
	// only when PromptKnown. The ratio's denominator (Plan 03 gates on PromptN>0).
	PromptN uint64
	// PromptKnown is the typed-Unknown signal for PromptN.
	PromptKnown bool
}

// maxCounterValue is the inclusive upper bound a parsed counter may take before it is
// rejected as typed-Unknown. It is 2^53, the largest integer a float64 represents
// EXACTLY: above it the strconv.ParseFloat → uint64 narrowing has already silently lost
// integer precision (two distinct counts could fold identically), so a value over this
// bound is not a trustworthy count and is dropped rather than folded into the durable
// total (defends the CounterSample "lossless below 2^53" claim).
const maxCounterValue = 1 << 53

// counterFromMap reads one cumulative counter out of a parsePromText map via its presence
// signal: ok=false (absent / unparseable line) ⇒ Known=false with a zero total, never a
// fabricated 0 presented as a real count. It then EXPLICITLY rejects every value
// that cannot be a trustworthy non-negative exact integer — NaN, ±Inf, negative, and any
// value above maxCounterValue (2^53) — by returning the typed-Unknown branch. This matters
// because `NaN < 0` and `+Inf < 0` are both false, so a bare `v < 0` guard would narrow
// uint64(NaN)/uint64(+Inf) (implementation-specific garbage) into a fabricated durable
// count that the additive, reset-aware fold would then make permanent. Only a finite,
// non-negative, exactly-representable value is narrowed to uint64 and returned Known.
func counterFromMap(m map[string]float64, name string) (uint64, bool) {
	v, ok := m[name]
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > maxCounterValue {
		return 0, false // typed-Unknown, never a fabricated count
	}
	return uint64(v), true
}

// Slot is the NARROW view of one /slots element. It deliberately reads ONLY
// non-sensitive fields — id, n_ctx, is_processing, and next_token.{n_decoded,n_remain}
// — and NEVER the prompt or sampling params, which /slots may include (
// no prompt leakage into the perf panel). Adding a prompt/params field here would be a
// security regression; a structural test asserts the field set.
type Slot struct {
	ID           int       `json:"id"`
	NCtx         int       `json:"n_ctx"`
	IsProcessing bool      `json:"is_processing"`
	NextToken    NextToken `json:"next_token"`
}

// NextToken is the decode progress of one slot. llama-server emits it as an object
// on older builds and as a one-element array on b11430 and later; UnmarshalJSON reads
// both, and an empty array or null is a zero reading. Any other shape is an error, so
// the body stays typed-Unknown rather than fabricating progress.
type NextToken struct {
	NDecoded int `json:"n_decoded"`
	NRemain  int `json:"n_remain"`
}

// UnmarshalJSON accepts the object shape and the one-element array shape.
func (n *NextToken) UnmarshalJSON(b []byte) error {
	type plain NextToken
	if trimmed := bytes.TrimSpace(b); len(trimmed) > 0 && trimmed[0] == '[' {
		var arr []plain
		if err := json.Unmarshal(b, &arr); err != nil {
			return err
		}
		*n = NextToken{}
		if len(arr) > 0 {
			*n = NextToken(arr[0])
		}
		return nil
	}
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*n = NextToken(p)
	return nil
}

// parsePromText is the ~stdlib Prometheus-text parser (RESEARCH Pattern 3, no
// prometheus/common dependency). It splits on newlines, skips blank and #-prefixed
// (HELP/TYPE) lines, cuts "name value" on the first space, and ParseFloats the value.
// Unparseable lines are silently skipped — a malformed gauge never panics.
//
// Any Prometheus label block ("{slot=\"0\",…}") is stripped from the metric name before
// keying so a labeled series (e.g. `llamacpp:foo{slot="0"} 1`) is keyed under the bare
// metric name `llamacpp:foo` and found by the unlabeled lookup — rather than silently
// missed and presented as a real 0.0 rate. The targeted llama.cpp gauges
// are unlabeled in practice; this only hardens against a labeled emission.
func parsePromText(body string) map[string]float64 {
	out := map[string]float64{}
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, valStr, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		// Strip any "{label=...}" block so a labeled series keys on the bare metric name.
		if i := strings.IndexByte(name, '{'); i >= 0 {
			name = name[:i]
		}
		if name == "" {
			continue
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(valStr), 64); err == nil {
			out[name] = v
		}
	}
	return out
}

// ParsePerf maps a /metrics body onto the CONFIRMED current rate gauges. It never
// reads the removed KV-cache-usage gauge (Pitfall 4). An absent gauge reads as 0,
// which is why the snapshot is only ever presented as a live rate behind
// IsGenerating.
func ParsePerf(body []byte) PerfSnapshot {
	m := parsePromText(string(body))
	drafted, draftedKnown := counterFromMap(m, mDraftTokensTotal)
	accepted, acceptedKnown := counterFromMap(m, mAcceptedTokensTotal)
	return PerfSnapshot{
		PromptTokensPerSec:  m["llamacpp:prompt_tokens_seconds"],
		GenTokensPerSec:     m["llamacpp:predicted_tokens_seconds"],
		RequestsProcessing:  m["llamacpp:requests_processing"],
		RequestsDeferred:    m["llamacpp:requests_deferred"],
		DraftTokensTotal:    drafted,
		AcceptedTokensTotal: accepted,
		SpecKnown:           draftedKnown && acceptedKnown,
	}
}

// ParseCounters surfaces the three monotonic _total counters of a /metrics body as a
// typed-Unknown CounterSample: each counter's Known flag reflects its presence and
// finiteness, so an absent counter is Known=false, never a fabricated 0. The body
// must be whole: the client refuses an over-cap or errored read, because a counter
// line severed mid-value (`...predicted_total 1305` from `130572`) would fold as a
// counter reset and durably corrupt the cumulative total.
func ParseCounters(body []byte) CounterSample {
	m := parsePromText(string(body))
	prompt, promptKnown := counterFromMap(m, mPromptTokensTotal)
	predicted, predictedKnown := counterFromMap(m, mPredictedTokensTotal)
	seconds, secondsKnown := m[mPromptSecondsTotal]
	secondsKnown = secondsKnown && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) && seconds >= 0
	if !secondsKnown {
		seconds = 0
	}
	return CounterSample{
		PromptTokensTotal:    prompt,
		PromptTokensKnown:    promptKnown,
		PredictedTokensTotal: predicted,
		PredictedTokensKnown: predictedKnown,
		PromptSecondsTotal:   seconds,
		PromptSecondsKnown:   secondsKnown,
	}
}

// ParseCacheCounters surfaces the prompt-cache reuse pair (cache_n / prompt_n) of a
// /metrics body as a typed-Unknown CacheSample, each with its own Known flag. The
// RATIO is computed by the surfacing layer, not here, and only when both are Known
// and prompt_n>0 — never a fabricated 0%.
func ParseCacheCounters(body []byte) CacheSample {
	m := parsePromText(string(body))
	cacheN, cacheKnown := counterFromMap(m, mCacheTokensTotal)
	promptN, promptKnown := counterFromMap(m, mPromptCacheTokensTotal)
	return CacheSample{
		CacheN:      cacheN,
		CacheKnown:  cacheKnown,
		PromptN:     promptN,
		PromptKnown: promptKnown,
	}
}

// ParseSlots unmarshals a /slots body into the narrow []Slot view. Because Slot only
// declares the non-sensitive fields, json.Unmarshal discards prompt/params even when
// the wire body includes them. next_token is read in both its object and array shapes
// (#328). A malformed body yields (nil, false).
func ParseSlots(body []byte) ([]Slot, bool) {
	var slots []Slot
	if err := json.Unmarshal(body, &slots); err != nil {
		return nil, false
	}
	return slots, true
}

// ActiveSlots counts the processing slots (the active-generation count the panel shows).
func ActiveSlots(slots []Slot) int {
	n := 0
	for _, s := range slots {
		if s.IsProcessing {
			n++
		}
	}
	return n
}

// IsGenerating folds the metrics + slots into the single "is anything generating?" gate
// the dashboard uses to choose between live tok/s and "Idle — no active generation."
// (Pitfall 3). It is true when requests_processing>0 OR any slot is processing;
// when false the tok/s gauges are stale snapshots and MUST NOT be presented as a live rate.
func IsGenerating(snap PerfSnapshot, slots []Slot) bool {
	if snap.RequestsProcessing > 0 {
		return true
	}
	return ActiveSlots(slots) > 0
}
