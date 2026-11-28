package dashboard

// api_doctor.go is the Needs attention panel's read-model, handler and cache. The
// handler folds the injected Doctor seam, which the live wiring (cmd/villa) binds to
// doctor.Aggregate over a poll-safe Deps (SkipDrivers: no load-generating proof, no
// microVM boot, no unit touched); this package imports neither doctor nor a store.
//
// One Aggregate run costs a host probe, a status fold and several reads, so the view
// is cached for doctorTTL and a request inside that window is answered from the
// cache: a browser tab polling every few seconds, or several tabs, run it once a
// window. The lock is held across the run, so requests that arrive while one is in
// flight wait for it and share its answer instead of starting their own.

import (
	"net/http"
	"sync"
	"time"
)

// doctorTTL is how long one doctor run answers /api/doctor. The run reads only
// (measured in the PR), and a finding changes on a human timescale, so a minute is
// fresh enough and keeps the work to one run a minute however many tabs poll.
const doctorTTL = time.Minute

// DoctorView is the Needs attention panel read-model. Findings holds the non-PASS
// findings only, worst first as doctor orders them; Checked is how many findings the
// run folded in total, so an empty Findings reads as "N checks, none need you" and
// not as "nothing ran". ProofsSkipped is true on every poll: the residency and
// tool-call proofs, and the sandbox microVM probe, run from `villa doctor`, and the
// panel says so rather than letting their silence read as a pass.
type DoctorView struct {
	Available     bool            `json:"available"`
	Overall       string          `json:"overall"`
	Findings      []DoctorFinding `json:"findings"`
	Checked       int             `json:"checked"`
	ProofsSkipped bool            `json:"proofs_skipped"`
	CheckedAt     string          `json:"checked_at"`
	Schema        int             `json:"schema"`
}

// DoctorFinding is one non-PASS doctor finding, narrowed to what the panel renders.
type DoctorFinding struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Tier        string `json:"tier"`
	Status      string `json:"status"`
	Detail      string `json:"detail"`
	Remediation string `json:"remediation"`
	Provenance  string `json:"provenance"`
}

// doctorCache holds the last available view and when it was taken.
type doctorCache struct {
	mu   sync.Mutex
	at   time.Time
	view DoctorView
	have bool
	now  func() time.Time
}

// get returns the cached view while it is younger than doctorTTL, else runs the seam
// and stamps the result. An unavailable view is returned but not kept, so the next
// request retries rather than serving a failure for a minute.
func (c *doctorCache) get(run func() DoctorView) DoctorView {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.have && now.Sub(c.at) < doctorTTL {
		return c.view
	}
	v := run()
	v.CheckedAt = now.UTC().Format(time.RFC3339)
	v.Schema = 1
	if v.Findings == nil {
		v.Findings = []DoctorFinding{}
	}
	c.view, c.at, c.have = v, now, v.Available
	return v
}

// handleDoctor serves GET /api/doctor.
func (s *Server) handleDoctor(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.doctorCache.get(s.doctor))
}
