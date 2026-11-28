package dashboard

import (
	"net/http"
	"sync"

	"github.com/MatrixMagician/VillaStraylight/internal/metrics"
)

// Unit is one inference unit on the Models rail (#460): the primary villa-llama and
// every resident slot. The live wiring (cmd/villa) builds one per request from the
// config, so a slot added or removed after the dashboard started shows up without a
// restart, and each unit's reads go through its own inference client (ADR-0014).
//
// Every read is a typed-Unknown seam: a nil seam, or one that reports false, makes
// that field of that row Unknown and touches no other row.
type Unit struct {
	// Model is the served model id the row is keyed by.
	Model string
	// Unit is the systemd service name, for the row's title.
	Unit string
	// Primary marks villa-llama. Its /metrics and /slots are Config.Metrics and
	// Config.Slots, which handleMetrics reads once for the top-level view and the
	// row alike, so Metrics and Slots below are not consulted for it.
	Primary bool
	// FootprintBytes is the unit's weights, KV cache and prompt cache as the resident
	// admission sizes them (residentset.Slot.Bytes). FootprintKnown is false when the
	// model could not be sized, which renders as Unknown, never 0 bytes.
	FootprintBytes uint64
	FootprintKnown bool

	// State is the systemd active-state ("active", "inactive", "failed", ...).
	State func() string
	// Health is one GET /health: the status code, ok=false on a transport error.
	Health func() (code int, ok bool)
	// Metrics and Slots are this unit's own /metrics and /slots reads.
	Metrics func() (metrics.PerfSnapshot, bool)
	Slots   func() ([]metrics.Slot, bool)
}

// modelRow is one rail row of /api/metrics. Each measured field has a known/available
// flag beside it: false means Unknown, and the number next to it is not a reading.
type modelRow struct {
	Model   string `json:"model"`
	Unit    string `json:"unit"`
	Primary bool   `json:"primary"`
	// State is the systemd active-state, "unknown" when it could not be read.
	State string `json:"state"`
	// Ready is /health 200; ReadyKnown is false when /health could not be reached.
	// A 503 is known and not ready: the model is still loading.
	Ready      bool `json:"ready"`
	ReadyKnown bool `json:"ready_known"`
	// Available is false when the /metrics scrape failed; the rates are then absent.
	Available bool `json:"available"`
	// Generating and ActivityKnown follow metricsView.Idle / ActivityKnown: a rate is
	// live only while Generating, and ActivityKnown false means idle is not claimable.
	Generating         bool    `json:"generating"`
	ActivityKnown      bool    `json:"activity_known"`
	GenTokensPerSec    float64 `json:"gen_tokens_per_sec"`
	PromptTokensPerSec float64 `json:"prompt_tokens_per_sec"`
	ActiveSlots        int     `json:"active_slots"`
	SlotsKnown         bool    `json:"slots_known"`
	FootprintBytes     uint64  `json:"footprint_bytes"`
	FootprintKnown     bool    `json:"footprint_known"`
	// DraftAcceptance is accepted over drafted speculative tokens since the unit
	// started (0..1), valid only when DraftAcceptanceKnown. Unknown covers speculation
	// off, nothing drafted yet and a failed scrape.
	DraftAcceptance      float64 `json:"draft_acceptance"`
	DraftAcceptanceKnown bool    `json:"draft_acceptance_known"`
}

// unitReading is one unit's /metrics and /slots read, each with its own ok flag.
type unitReading struct {
	snap      metrics.PerfSnapshot
	metricsOK bool
	slots     []metrics.Slot
	slotsOK   bool
}

// readUnit runs a unit's two scrapes; a nil seam reads as unavailable.
func readUnit(perf func() (metrics.PerfSnapshot, bool), slots func() ([]metrics.Slot, bool)) unitReading {
	var r unitReading
	if perf != nil {
		r.snap, r.metricsOK = perf()
	}
	if slots != nil {
		r.slots, r.slotsOK = slots()
	}
	return r
}

// railRows builds the rail, one row per unit in the order Config.Units gave, reading
// the non-primary units concurrently so a slow one costs a poll its own timeout, not
// the sum. primary is the reading handleMetrics already took.
func (s *Server) railRows(primary unitReading) []modelRow {
	if s.units == nil {
		return []modelRow{}
	}
	units := s.units()
	rows := make([]modelRow, len(units))
	var wg sync.WaitGroup
	for i := range units {
		wg.Go(func() { rows[i] = rowOf(units[i], primary) })
	}
	wg.Wait()
	return rows
}

// rowOf folds one unit's reads into its row. primary is used for the primary unit.
func rowOf(u Unit, primary unitReading) modelRow {
	r := primary
	if !u.Primary {
		r = readUnit(u.Metrics, u.Slots)
	}
	row := modelRow{
		Model:          u.Model,
		Unit:           u.Unit,
		Primary:        u.Primary,
		State:          "unknown",
		FootprintBytes: u.FootprintBytes,
		FootprintKnown: u.FootprintKnown,
	}
	if !u.FootprintKnown {
		row.FootprintBytes = 0
	}
	if u.State != nil {
		if st := u.State(); st != "" {
			row.State = st
		}
	}
	if u.Health != nil {
		if code, ok := u.Health(); ok {
			row.ReadyKnown = true
			row.Ready = code == http.StatusOK
		}
	}
	generating := metrics.IsGenerating(r.snap, r.slots)
	row.Available = r.metricsOK
	row.SlotsKnown = r.slotsOK
	row.ActiveSlots = metrics.ActiveSlots(r.slots)
	row.ActivityKnown = r.slotsOK || generating
	row.Generating = row.ActivityKnown && generating
	if r.metricsOK {
		row.GenTokensPerSec = r.snap.GenTokensPerSec
		row.PromptTokensPerSec = r.snap.PromptTokensPerSec
		row.DraftAcceptance, row.DraftAcceptanceKnown = r.snap.AcceptanceRate()
	}
	return row
}
