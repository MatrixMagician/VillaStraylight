package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/metrics"
	"github.com/MatrixMagician/VillaStraylight/internal/modelswap"
	"github.com/MatrixMagician/VillaStraylight/internal/stacklock"
	"github.com/MatrixMagician/VillaStraylight/internal/status"
	"github.com/MatrixMagician/VillaStraylight/internal/usage"
)

// handleStatus folds the SHARED internal/status read-model and serializes the frozen
// Report (RESEARCH Pattern 2). It calls status.Run(s.statusDeps) — the SAME
// core villa status uses — and never re-implements the worst-wins aggregation; the
// json tags are the frozen --json contract, so a dashboard consumer sees byte-identical
// Report shape to `villa status --json`.
func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	report := status.Run(s.statusDeps)
	writeJSON(w, http.StatusOK, report)
}

// healthzResponse is the tiny self-reachability body the status row probes
// (Plan 05 GETs /healthz to record the dashboard's own liveness).
type healthzResponse struct {
	OK bool `json:"ok"`
}

// handleHealthz returns 200 + {"ok":true} — the dashboard's own reachability signal
// It touches no host state; reaching this handler is itself the liveness proof.
func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, healthzResponse{OK: true})
}

// metricsView is the Performance panel JSON read-model. It carries the
// gen/prompt tok/s, the A5 prompt-eval latency, the active-slot count, and the two
// honesty flags: Idle (the gauges are stale snapshots → render "Idle — no active
// generation.") and Available (the scrape failed → render "unavailable", never zeros).
// LatencyMS is a *float64 so an unavailable/idle view omits it rather than encoding 0.
type metricsView struct {
	// GenTokensPerSec / PromptTokensPerSec are the last-window throughput gauges; they
	// are only a LIVE rate when Idle==false (Pitfall 3).
	GenTokensPerSec    float64 `json:"gen_tokens_per_sec"`
	PromptTokensPerSec float64 `json:"prompt_tokens_per_sec"`
	// LatencyMS is the A5 latency definition: prompt-eval milliseconds-per-token =
	// 1000 / prompt_tokens_seconds (captioned "prompt-eval latency" in the UI). nil
	// when unavailable or unmeasurable (prompt tok/s == 0).
	LatencyMS *float64 `json:"latency_ms,omitempty"`
	// ActiveSlots is count(is_processing) from /slots; only meaningful when SlotsKnown.
	ActiveSlots int `json:"active_slots"`
	// SlotsKnown is false when the /slots scrape failed (independent of /metrics). When
	// false the active-slot count is not a real reading and ActivityKnown may be false.
	SlotsKnown bool `json:"slots_known"`
	// Idle is true ONLY when activity is confidently known to be idle (ActivityKnown &&
	// not generating) — the UI shows "Idle — no active generation." It is never a
	// confident claim when ActivityKnown is false.
	Idle bool `json:"idle"`
	// ActivityKnown reports whether the idle/generating state is a real measurement.
	// It is true when /slots was read (slot processing is authoritative) OR when
	// requests_processing>0 definitively says generating. When /slots failed AND
	// requests_processing==0, the snapshot cannot distinguish "idle" from "generating
	// between requests", so this is false and the UI renders activity as Unknown rather
	// than a fabricated "Idle".
	ActivityKnown bool `json:"activity_known"`
	// Available is false on a 404/transport-error scrape — the UI shows "unavailable"
	// and NEVER the zero-valued fields as if they were real.
	Available bool `json:"available"`
	// Schema is 3 since the draft acceptance rate (#464), 2 since the resident rail
	// (#460); an unversioned body is schema 1.
	Schema int `json:"schema"`
	// Models is the rail: one row per inference unit, the primary first, each read on
	// its own so one unreachable unit degrades only its row. Always an array.
	Models []modelRow `json:"models"`
	// DraftAcceptance is the primary's speculative-draft acceptance, accepted over
	// drafted tokens since the unit started (0..1), valid only when DraftAcceptanceKnown.
	// Unknown (false) means speculation is off, nothing has been drafted yet, or the
	// scrape failed; it is never a stand-in 0.
	DraftAcceptance      float64 `json:"draft_acceptance"`
	DraftAcceptanceKnown bool    `json:"draft_acceptance_known"`
}

// metricsSchema is metricsView's schema version. Fields are added, never changed.
const metricsSchema = 3

// handleMetrics folds the metrics collector (/metrics + /slots) into the Performance
// read-model. A failed /metrics scrape marks the panel unavailable with NO
// fabricated zeros; a successful-but-not-generating snapshot sets Idle so the UI
// renders "Idle — no active generation." (Pitfall 3) rather than a stale rate.
func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	// SOLE-WRITER hook: fold the cumulative _total counters into
	// usage.json on every scrape. This is done FIRST and independently of the live-view
	// scrape result so the cumulative store accumulates from the monotonic counters even
	// when the rate-gauge view is idle (the counters and gauges share the same scrape, but
	// the counters are meaningful regardless of generation activity). It is loud-but-non-
	// fatal: a write error never changes the live metrics response.
	s.foldUsage()

	// The primary is scraped once; the top-level view and its rail row both fold it.
	primary := readUnit(s.scrapeMetrics, s.scrapeSlots)
	view := perfView(primary)
	view.Schema = metricsSchema
	view.Models = s.railRows(primary)
	writeJSON(w, http.StatusOK, view)
}

// perfView folds one unit's /metrics + /slots read into the Performance read-model.
func perfView(r unitReading) metricsView {
	if !r.metricsOK {
		// /metrics 404 (--metrics absent) or transport error → typed-Unknown panel.
		return metricsView{Available: false}
	}
	snap, slots := r.snap, r.slots
	generating := metrics.IsGenerating(snap, slots)
	// Activity is a real measurement only when /slots was read (slot processing is
	// authoritative) OR when requests_processing>0 definitively says generating. With
	// /slots unavailable AND requests_processing==0 the snapshot cannot tell idle from
	// "between requests mid-generation", so we report ActivityKnown=false.
	activityKnown := r.slotsOK || generating
	view := metricsView{
		GenTokensPerSec:    snap.GenTokensPerSec,
		PromptTokensPerSec: snap.PromptTokensPerSec,
		ActiveSlots:        metrics.ActiveSlots(slots),
		SlotsKnown:         r.slotsOK,
		Idle:               activityKnown && !generating,
		ActivityKnown:      activityKnown,
		Available:          true,
	}
	view.DraftAcceptance, view.DraftAcceptanceKnown = snap.AcceptanceRate()
	// A5 latency: prompt-eval ms/token derived from the available prompt-throughput
	// gauge (no dedicated latency metric exists). Only meaningful when measurable.
	if snap.PromptTokensPerSec > 0 {
		ms := 1000.0 / snap.PromptTokensPerSec
		view.LatencyMS = &ms
	}
	return view
}

// foldUsage is the SOLE, usageMu-guarded writer of usage.json. On each
// /api/metrics scrape it scrapes the two monotonic _total counters (the SAME loopback
// endpoint as the live tok/s view — no new outbound), folds them into the persisted
// per-model store via the reset-aware pure usage.Fold core (Plan 01), and atomically
// writes the result.
//
// The model identity is captured INSIDE the locked section (Pitfall 2) so the
// per-model fold key cannot drift if config changes between scrapes. A typed-Unknown
// counter (Known=false) is carried through to usage.Sample so the pure fold skips it,
// never writing a fabricated 0. The whole read-modify-write is serialized by
// usageMu so concurrent scrapes cannot tear the store.
//
// It is loud-but-non-fatal: an unavailable counter scrape simply folds nothing, and a
// WriteUsage error is intentionally discarded so a write failure NEVER changes the live
// api/metrics response (mirroring the benchstore non-fatal-write discipline).
func (s *Server) foldUsage() {
	sample, ok := s.counterSample()
	if !ok {
		// The whole counter scrape was unavailable (404 / transport error) — no fold, no
		// write (typed-Unknown, never a fabricated 0)..
		return
	}

	s.usageMu.Lock()
	defer s.usageMu.Unlock()

	// Capture identity INSIDE the critical section (Pitfall 2): the per-model
	// fold key is read here, not at handler entry, so a concurrent config change cannot
	// mis-key the fold mid-write.
	model := s.modelID()
	prior := s.readUsage()

	next := usage.Fold(prior, usage.Sample{
		Model:                model,
		PromptTokensTotal:    sample.PromptTokensTotal,
		PromptTokensKnown:    sample.PromptTokensKnown,
		PredictedTokensTotal: sample.PredictedTokensTotal,
		PredictedTokensKnown: sample.PredictedTokensKnown,
		CapturedAt:           time.Now(),
	})
	// Loud-but-non-fatal: a write error must NOT change the live metrics view.
	_ = s.writeUsage(next)
}

// gpuView is the GPU & Memory panel JSON read-model, MEMORY-FIRST: the
// unified-memory used-vs-envelope headline is always the lead, and the iGPU busy% is a
// best-effort overlay that degrades to BusyAvailable=false ("Unavailable" badge) when
// the sysfs reader returns typed-Unknown — never a fabricated number. Each
// memory figure carries its own Known flag so an undetected envelope renders honestly
// rather than as 0 bytes.
type gpuView struct {
	MemUsedBytes     uint64 `json:"mem_used_bytes"`
	MemUsedKnown     bool   `json:"mem_used_known"`
	MemEnvelopeBytes uint64 `json:"mem_envelope_bytes"`
	MemEnvelopeKnown bool   `json:"mem_envelope_known"`
	// BusyPercent is the iGPU utilization 0..100; only meaningful when BusyAvailable.
	BusyPercent int `json:"busy_percent"`
	// BusyAvailable is false when gpu_busy_percent is missing/garbage — the UI
	// shows the gray "Unavailable" badge + "GPU utilization isn't reliably reported on
	// this hardware." rather than a confident wrong number.
	BusyAvailable bool `json:"busy_available"`
	// BusyReason is why the reading is unavailable (append-only, omitted when
	// available), e.g. a second ROCm process pinning the sensor at 100% (#491).
	BusyReason string `json:"busy_reason,omitempty"`
	// TempC is the amdgpu edge temperature in degrees Celsius (one decimal); only
	// meaningful when TempAvailable. PowerW is the average socket power in watts and
	// ClockMHz the shader clock; each has its own availability flag so an unreadable
	// sensor never renders as 0.
	TempC          float64 `json:"temp_c"`
	TempAvailable  bool    `json:"temp_available"`
	PowerW         float64 `json:"power_w"`
	PowerAvailable bool    `json:"power_available"`
	ClockMHz       int     `json:"clock_mhz"`
	ClockAvailable bool    `json:"clock_available"`
}

// handleGPU folds the existing memory readers (GTT-used headline + usable envelope) and
// the best-effort detect.GPUBusyPercent into the memory-first GPU read-model.
// Busy% degrades to a typed-Unknown "unavailable" overlay; the memory headline is the
// lead and carries per-figure Known flags so an undetected value never renders as 0.
func (s *Server) handleGPU(w http.ResponseWriter, _ *http.Request) {
	used := s.memUsed()
	env := s.memEnvelope()
	busy := s.gpuBusy()
	hw := s.gpuHwmon()

	view := gpuView{
		MemUsedBytes:     used.Value,
		MemUsedKnown:     used.Known,
		MemEnvelopeBytes: env.Value,
		MemEnvelopeKnown: env.Known,
		BusyPercent:      busy.Value,
		BusyAvailable:    busy.Known,
	}
	if !busy.Known {
		view.BusyReason = busy.Source
	}
	if hw.TempMilliC.Known {
		view.TempC, view.TempAvailable = math.Round(float64(hw.TempMilliC.Value)/100)/10, true
	}
	if hw.PowerMicroW.Known {
		view.PowerW, view.PowerAvailable = math.Round(float64(hw.PowerMicroW.Value)/1e5)/10, true
	}
	if hw.ClockHz.Known {
		view.ClockMHz, view.ClockAvailable = hw.ClockHz.Value/1_000_000, true
	}
	writeJSON(w, http.StatusOK, view)
}

// ModelView is one row of the Models panel read-model: a catalog entry marked
// loaded / on-disk / catalog-only plus a Fits flag from the SHARED modelswap fit seam so
// the UI can disable the Switch button on a non-fitting target, and a FitDetail
// string the confirm dialog shows (the fit-verdict line). The shape mirrors
// cmd/villa/model.go modelListEntry ({ID,Quant,Loaded}) extended with the on-disk/fit
// fields; the values are computed in the live Models seam (cmd/villa), never here.
type ModelView struct {
	ID    string `json:"id"`
	Quant string `json:"quant"`
	// Loaded is true for the model the inference unit was generated with (== cfg.Model).
	Loaded bool `json:"loaded"`
	// OnDisk is true when the weights are already downloaded (no pull needed to switch).
	OnDisk bool `json:"on_disk"`
	// Fits is the SHARED fit-seam verdict; false → the UI renders Switch disabled
	// ("Won't fit") so the dashboard never fires a swap the core would reject.
	Fits bool `json:"fits"`
	// FitDetail is the human fit-verdict line the confirm dialog shows (headroom at the
	// configured context when fitting; the won't-fit reason otherwise).
	FitDetail string `json:"fit_detail"`
	// Admit is the resident-set fit preview (schema 2, #466): what `villa model resident
	// add` would answer for this model against the live resident set, from the SHARED
	// residentset.Admit. It claims nothing the add would not do.
	Admit AdmitView `json:"admit"`
}

// handleModels serves the full catalog marked loaded/on-disk/catalog-only with a per-row
// fit flag, folding the injected Models seam — it does NOT re-implement the
// catalog/config read or the fit-math (those live in the shared cmd/villa wiring reusing
// runModelList's shape + recommend.Pick). An unavailable seam (catalog load failed)
// degrades to an empty list so the UI shows the "No models in catalog" empty state rather
// than a 500. The list is always a non-nil slice so it serializes as [] not null.
func (s *Server) handleModels(w http.ResponseWriter, _ *http.Request) {
	models, ok := s.listModels()
	if !ok || models == nil {
		models = []ModelView{}
	}
	w.Header().Set("X-Villa-Schema", modelsSchema)
	writeJSON(w, http.StatusOK, models)
}

// switchRequest is the narrow POST /api/models/switch body: only the catalog model id.
// modelswap.Run resolves it THROUGH the catalog and refuses unknown/non-fitting ids
// before any side effect (Security V5) — the handler never treats it as a path.
type switchRequest struct {
	Model string `json:"model"`
}

// switchResponse is the typed modelswap.Result mapped to the dashboard JSON contract.
// The UI branches on switched/no_op/refused to drive the Switching…→ready transition and
// to surface the refusal reason; it carries no swap logic of its own.
type switchResponse struct {
	Switched bool `json:"switched"`
	// NoOp is true when config was persisted but the units were already up to date
	// (no restart needed) — the UI treats it as a successful switch.
	NoOp bool `json:"no_op"`
	// Refused is true on a clean policy rejection (unknown id or won't-fit) — the UI
	// shows reason without entering the Switching… state.
	Refused bool `json:"refused"`
	// Unknown distinguishes an unresolved id from a won't-fit refusal.
	Unknown bool `json:"unknown,omitempty"`
	// Pulled is true when the weights were auto-downloaded during the swap.
	Pulled bool `json:"pulled,omitempty"`
	// From / To are the previous and new model ids.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Reason is the refusal/error explanation (empty on success).
	Reason string `json:"reason,omitempty"`
}

// stackLockPath resolves the cross-process lock file (ADR-0010, internal/stacklock)
// beside config.toml, so this handler and every CLI stack-mutating verb always
// target the SAME file regardless of which one runs first.
//
// A package-level var so api_test.go can point it at a temp-dir path instead of
// the developer's real $XDG_CONFIG_HOME/villa — handleSwitch is exercised with a
// live host untouched, exactly like statusDeps/swapDeps already are.
var stackLockPath = func() (string, error) {
	cfgPath, err := config.Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(cfgPath), stacklock.FileName), nil
}

// tryStackLock is the dashboard's binding of the swap transaction frame's lock
// (ADR-0015): non-blocking, so a switch while a CLI verb holds the lock fails fast
// with stacklock.ErrBusy (→ 409) instead of hanging a request whose client may
// already have given up.
func tryStackLock() (*stacklock.Lock, error) {
	path, err := stackLockPath()
	if err != nil {
		return nil, fmt.Errorf("resolve stack lock: %w", err)
	}
	return stacklock.TryAcquire(path)
}

// handleSwitch is the ONE sanctioned dashboard mutation. It decodes the narrow
// {model} body and calls modelswap.Run(s.swapDeps, body.Model) VERBATIM — the SAME guarded
// path `villa model swap` uses — then maps the typed Result to HTTP. It performs NO swap
// logic itself (no resolve/fit/pull/save/restart): modelswap.Run resolves the id THROUGH
// the catalog and refuses unknown/non-fitting targets before any side effect (Security
// V5). The same-origin + JSON-content-type middleware (Plan 02) already gated
// this non-GET request, so a cross-origin POST never reaches here.
func (s *Server) handleSwitch(w http.ResponseWriter, r *http.Request) {
	// Serialize swaps: net/http serves handlers concurrently, and modelswap.Run is a
	// non-atomic read-modify-write of the config↔units source of truth. A second
	// switch arriving while one is in flight is refused with 409 Conflict rather than
	// allowed to interleave — matching the UI's single in-flight `switching` model.
	if !s.swapMu.TryLock() {
		writeJSON(w, http.StatusConflict, switchResponse{
			Refused: true,
			Reason:  "a model switch is already in progress",
		})
		return
	}
	defer s.swapMu.Unlock()

	var body switchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Model == "" {
		writeJSON(w, http.StatusBadRequest, switchResponse{
			Refused: true,
			Reason:  "invalid request: a JSON body {\"model\":\"<id>\"} is required",
		})
		return
	}

	// The verbatim shared core. The handler adds one thing: the frame's cross-process
	// lock (ADR-0010) is taken non-blocking. swapMu only excludes a second in-process
	// request; a CLI verb runs as a SEPARATE process and could persist a config change
	// or roll one back inside this switch's mutate+prove window.
	d := s.swapDeps
	d.Tx.Lock = tryStackLock
	res := modelswap.Run(d, body.Model)
	if errors.Is(res.Err, stacklock.ErrBusy) {
		writeJSON(w, http.StatusConflict, switchResponse{
			Refused: true,
			Reason:  "a model switch is already in progress",
		})
		return
	}

	if res.Busy.Busy {
		// The unit is mid-request (#461). The dashboard has no --force: the operator
		// waits, or forces from the CLI.
		writeJSON(w, http.StatusConflict, switchResponse{
			Refused: true,
			From:    res.FromModel,
			To:      res.ToModel,
			Reason:  res.Busy.Refusal(false) + " (or run `villa model swap --force`)",
		})
		return
	}

	resp := switchResponse{
		Switched: res.Switched,
		NoOp:     res.NoOp,
		Refused:  res.Refused,
		Unknown:  res.Unknown,
		Pulled:   res.Pulled,
		From:     res.FromModel,
		To:       res.ToModel,
		Reason:   res.Reason,
	}

	switch {
	case res.Refused && res.Unknown:
		// Unresolved id (resolve-through-catalog guard) — no side effect.
		resp.Reason = "unknown model"
		writeJSON(w, http.StatusNotFound, resp)
	case res.Refused:
		// Won't fit the envelope — refused before any side effect.
		writeJSON(w, http.StatusUnprocessableEntity, resp)
	case res.Err != nil:
		// A step failed (pull/save/write/restart) — surface it as a server error with
		// the FailedStep in the reason.
		resp.Reason = res.FailedStep + ": " + res.Err.Error()
		writeJSON(w, http.StatusInternalServerError, resp)
	case res.RolledBack:
		// The proof failed and the prior model was restored: not a switch.
		resp.Reason = res.FailedStep + ": " + res.Reason
		writeJSON(w, http.StatusInternalServerError, resp)
	default:
		// Switched or NoOp — a successful switch the UI drives to ready via polling.
		writeJSON(w, http.StatusOK, resp)
	}
}

// writeJSON sets the application/json content type and encodes v. On an encode error
// it has already written the status header, so it can only log via the response state;
// the read-model values here always marshal cleanly.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
