package dashboard

// api_resident.go is the dashboard's two resident-set mutations (#466): add a model to
// the resident set and remove one. Both fold the SAME code `villa model resident add|rm`
// runs, through the Config.ResidentAdd / ResidentRemove seams the cmd tier binds; the
// handlers decide nothing about admission or busyness. What they own is the part the
// dashboard adds around a verb: the stack lock, the status mapping, and the guard
// every /api POST already sits behind (requireSameOrigin).

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/MatrixMagician/VillaStraylight/internal/stacklock"
)

// modelsSchema is GET /api/models' schema version, sent as the X-Villa-Schema header:
// the body is a bare array, so a schema key inside it would reshape the contract.
// 2 added each row's `admit`; a response without the header is schema 1.
const modelsSchema = "2"

// Outcome is how a resident change ended. The UI branches on it, never on Reason.
type Outcome string

// The outcomes of POST /api/models/resident and .../{id}/remove.
const (
	OutcomeAdded   Outcome = "added"
	OutcomeRemoved Outcome = "removed"
	// OutcomeNoOp is an add of a model already resident.
	OutcomeNoOp Outcome = "no_op"
	// OutcomeUnknown is an id the catalog does not resolve.
	OutcomeUnknown Outcome = "unknown"
	// OutcomeRefused is a clean policy refusal (admission, the primary, not a slot):
	// nothing was written.
	OutcomeRefused Outcome = "refused"
	// OutcomeBusy is a remove of a unit that is mid-request; nothing was stopped. The
	// UI asks, then repeats the request with force.
	OutcomeBusy Outcome = "busy"
	// OutcomeFailed is a step that failed after the change began; Reason says what
	// happened to the rollback.
	OutcomeFailed Outcome = "failed"
	// OutcomeConflict is another change in flight, in this process or another.
	OutcomeConflict Outcome = "conflict"
)

// ResidentResult is one resident change's outcome as the cmd tier reports it and the
// response body carries it.
type ResidentResult struct {
	Outcome Outcome `json:"outcome"`
	Model   string  `json:"model,omitempty"`
	// Port is the loopback port the added slot serves on.
	Port int `json:"port,omitempty"`
	// Reason is the refusal or failure, with its remediation where there is one.
	Reason string `json:"reason,omitempty"`
	// Active is the number of requests a busy unit was serving.
	Active int `json:"active,omitempty"`
	// Notes are warnings from a change that went through (an unreadable /slots, a
	// chat UI that lagged behind).
	Notes string `json:"notes,omitempty"`
}

// AdmitVerdict is residentset.Admit's answer for one catalog model against the live
// resident set.
type AdmitVerdict string

// The admit verdicts of a ModelView.
const (
	// AdmitFits means an add would be admitted; LeftBytes is what remains afterwards.
	AdmitFits AdmitVerdict = "fits"
	// AdmitRefused means an add would be refused; Reason and Remediation say why.
	AdmitRefused AdmitVerdict = "refused"
	// AdmitResident means the model is already resident (or is the primary).
	AdmitResident AdmitVerdict = "resident"
	// AdmitUnknown means the model could not be sized, so nothing is claimed.
	AdmitUnknown AdmitVerdict = "unknown"
)

// AdmitView is a ModelView's fit preview. LeftBytes is meaningful only for fits.
type AdmitView struct {
	Verdict     AdmitVerdict `json:"verdict"`
	LeftBytes   uint64       `json:"left_bytes"`
	Reason      string       `json:"reason,omitempty"`
	Remediation string       `json:"remediation,omitempty"`
}

// residentAddRequest is the POST /api/models/resident body.
type residentAddRequest struct {
	Model string `json:"model"`
}

// residentRemoveRequest is the optional POST .../remove body: force stops a unit that
// is mid-request anyway, which the UI sends only after the operator confirmed.
type residentRemoveRequest struct {
	Force bool `json:"force"`
}

// decodeBody reads a JSON body into v. With allowEmpty an empty body leaves v as it
// was; anything else that does not decode, or carries an unknown field, is an error.
func decodeBody(w http.ResponseWriter, r *http.Request, v any, allowEmpty bool) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if allowEmpty && errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// handleResidentAdd is POST /api/models/resident.
func (s *Server) handleResidentAdd(w http.ResponseWriter, r *http.Request) {
	if s.residentAdd == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "resident changes are not available on this dashboard"})
		return
	}
	var body residentAddRequest
	if err := decodeBody(w, r, &body, false); err != nil || body.Model == "" {
		writeJSON(w, http.StatusBadRequest, ResidentResult{
			Outcome: OutcomeRefused,
			Reason:  "invalid request: a JSON body {\"model\":\"<id>\"} is required",
		})
		return
	}
	s.changeResident(w, func() ResidentResult { return s.residentAdd(body.Model) })
}

// handleResidentRemove is POST /api/models/resident/{id}/remove.
func (s *Server) handleResidentRemove(w http.ResponseWriter, r *http.Request) {
	if s.residentRemove == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "resident changes are not available on this dashboard"})
		return
	}
	var body residentRemoveRequest
	if err := decodeBody(w, r, &body, true); err != nil {
		writeJSON(w, http.StatusBadRequest, ResidentResult{
			Outcome: OutcomeRefused,
			Reason:  "invalid request: the body is empty or {\"force\":true|false}",
		})
		return
	}
	id := r.PathValue("id")
	s.changeResident(w, func() ResidentResult { return s.residentRemove(id, body.Force) })
}

// changeResident runs one resident change under the locks every stack mutation takes:
// swapMu keeps this process to one model change at a time, and the cross-process stack
// lock (ADR-0010, non-blocking, like handleSwitch) keeps a CLI verb from interleaving.
// Either one held answers 409 conflict and runs nothing.
func (s *Server) changeResident(w http.ResponseWriter, run func() ResidentResult) {
	conflict := func() {
		writeJSON(w, http.StatusConflict, ResidentResult{
			Outcome: OutcomeConflict,
			Reason:  "another model change is already in progress",
		})
	}
	if !s.swapMu.TryLock() {
		conflict()
		return
	}
	defer s.swapMu.Unlock()
	lock, err := tryStackLock()
	if errors.Is(err, stacklock.ErrBusy) {
		conflict()
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ResidentResult{Outcome: OutcomeFailed, Reason: err.Error()})
		return
	}
	defer func() { _ = lock.Release() }()

	res := run()
	writeJSON(w, residentStatus(res.Outcome), res)
}

// residentStatus is the one outcome-to-status map.
func residentStatus(o Outcome) int {
	switch o {
	case OutcomeAdded, OutcomeRemoved, OutcomeNoOp:
		return http.StatusOK
	case OutcomeUnknown:
		return http.StatusNotFound
	case OutcomeRefused:
		return http.StatusUnprocessableEntity
	case OutcomeBusy, OutcomeConflict:
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}
