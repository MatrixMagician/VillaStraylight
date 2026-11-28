package dashboard

// api_resident_test.go guards the dashboard's two resident-set mutations (#466):
// POST /api/models/resident and POST /api/models/resident/{id}/remove. The handlers
// add no admission or busy logic of their own, so these tests pin what they DO own:
// the guard, the stack lock, the status mapping and that a refusal reaches the
// operator intact.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/stacklock"
)

// residentServer builds a server whose resident seams record their calls.
func residentServer(t *testing.T, add func(id string) ResidentResult, rm func(id string, force bool) ResidentResult) *Server {
	t.Helper()
	return mustNewServer(t, Config{
		StatusDeps:     stubStatusDeps(t),
		ChatPort:       3000,
		DashboardAddr:  "127.0.0.1",
		DashboardPort:  8888,
		ResidentAdd:    add,
		ResidentRemove: rm,
	})
}

// residentPost is a same-origin JSON POST, the headers requireSameOrigin demands.
func residentPost(path, body string) *http.Request {
	req := newAPIRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return req
}

func serve(srv *Server, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// TestResidentAddMapsEachOutcomeToItsStatus: every outcome the shared core can report
// has one HTTP status and carries the model and the reason, so the UI branches on the
// outcome and never on message text.
func TestResidentAddMapsEachOutcomeToItsStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  ResidentResult
		code int
	}{
		{"added", ResidentResult{Outcome: OutcomeAdded, Model: "m", Port: 8081}, http.StatusOK},
		{"already resident", ResidentResult{Outcome: OutcomeNoOp, Model: "m"}, http.StatusOK},
		{"unknown id", ResidentResult{Outcome: OutcomeUnknown, Reason: "unknown model"}, http.StatusNotFound},
		{"refused", ResidentResult{Outcome: OutcomeRefused, Model: "m", Reason: "exceeds envelope"}, http.StatusUnprocessableEntity},
		{"failed", ResidentResult{Outcome: OutcomeFailed, Model: "m", Reason: "start failed"}, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			srv := residentServer(t, func(id string) ResidentResult { got = id; return tc.res }, nil)
			rec := serve(srv, residentPost("/api/models/resident", `{"model":"m"}`))
			if rec.Code != tc.code {
				t.Fatalf("code = %d, want %d; body=%s", rec.Code, tc.code, rec.Body.String())
			}
			if got != "m" {
				t.Errorf("the seam got id %q, want m", got)
			}
			var body ResidentResult
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v\n%s", err, rec.Body.String())
			}
			if body.Outcome != tc.res.Outcome || body.Reason != tc.res.Reason {
				t.Errorf("body = %+v, want %+v", body, tc.res)
			}
		})
	}
}

// TestResidentAddRefusalIsReturnedVerbatim: a refused add reaches the operator with
// the reason the admission gave, and the response says nothing was added.
func TestResidentAddRefusalIsReturnedVerbatim(t *testing.T) {
	reason := "refused big (exceeds_envelope) — pick a smaller quant"
	srv := residentServer(t, func(string) ResidentResult {
		return ResidentResult{Outcome: OutcomeRefused, Model: "big", Reason: reason}
	}, nil)
	rec := serve(srv, residentPost("/api/models/resident", `{"model":"big"}`))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), reason) {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"outcome":"added"`) {
		t.Errorf("a refusal must not read as added: %s", rec.Body.String())
	}
}

// TestResidentAddRejectsABadBody: no model id, an unknown field or a non-JSON body is a
// 400 and never reaches the seam.
func TestResidentAddRejectsABadBody(t *testing.T) {
	called := false
	srv := residentServer(t, func(string) ResidentResult { called = true; return ResidentResult{} }, nil)
	for _, body := range []string{``, `{}`, `{"model":""}`, `{"model":"m","x":1}`, `nope`} {
		rec := serve(srv, residentPost("/api/models/resident", body))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: code = %d, want 400", body, rec.Code)
		}
	}
	if called {
		t.Error("a malformed request reached the seam")
	}
}

// TestResidentRemoveCarriesTheBusyGuardsAnswer: a unit mid-request answers 409 with
// outcome busy and the count, so the UI asks before a forced stop; the remove has
// not happened. Sent again with force, the seam is told so.
func TestResidentRemoveCarriesTheBusyGuardsAnswer(t *testing.T) {
	var forces []bool
	srv := residentServer(t, nil, func(id string, force bool) ResidentResult {
		forces = append(forces, force)
		if !force {
			return ResidentResult{Outcome: OutcomeBusy, Model: id, Active: 2, Reason: id + " is mid-request: 2 requests generating"}
		}
		return ResidentResult{Outcome: OutcomeRemoved, Model: id}
	})

	rec := serve(srv, residentPost("/api/models/resident/qwen/remove", `{}`))
	if rec.Code != http.StatusConflict {
		t.Fatalf("busy remove code = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	var busy ResidentResult
	if err := json.Unmarshal(rec.Body.Bytes(), &busy); err != nil || busy.Outcome != OutcomeBusy || busy.Active != 2 {
		t.Fatalf("busy body = %+v (%v): %s", busy, err, rec.Body.String())
	}

	rec = serve(srv, residentPost("/api/models/resident/qwen/remove", `{"force":true}`))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"outcome":"removed"`) {
		t.Fatalf("forced remove: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(forces) != 2 || forces[0] || !forces[1] {
		t.Errorf("force flags = %v, want [false true]", forces)
	}
}

// TestResidentRemoveAcceptsAnEmptyBody: a remove with no body at all is force=false.
func TestResidentRemoveAcceptsAnEmptyBody(t *testing.T) {
	var gotID string
	var gotForce = true
	srv := residentServer(t, nil, func(id string, force bool) ResidentResult {
		gotID, gotForce = id, force
		return ResidentResult{Outcome: OutcomeRemoved, Model: id}
	})
	rec := serve(srv, residentPost("/api/models/resident/qwen3.5-0.8b/remove", ``))
	if rec.Code != http.StatusOK || gotID != "qwen3.5-0.8b" || gotForce {
		t.Fatalf("code=%d id=%q force=%v body=%s", rec.Code, gotID, gotForce, rec.Body.String())
	}
}

// TestResidentPostsAreRefusedCrossOriginWithoutReachingTheSeam is #466's acceptance:
// requireSameOrigin gates both routes, so a cross-origin or form POST never touches
// the resident set.
func TestResidentPostsAreRefusedCrossOriginWithoutReachingTheSeam(t *testing.T) {
	called := false
	srv := residentServer(t,
		func(string) ResidentResult { called = true; return ResidentResult{} },
		func(string, bool) ResidentResult { called = true; return ResidentResult{} })
	for _, path := range []string{"/api/models/resident", "/api/models/resident/m/remove"} {
		cross := residentPost(path, `{"model":"m"}`)
		cross.Header.Set("Sec-Fetch-Site", "cross-site")
		form := newAPIRequest(http.MethodPost, path, strings.NewReader("model=m"))
		form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		forged := residentPost(path, `{"model":"m"}`)
		forged.Header.Set("Sec-Fetch-Site", "none")
		forged.Header.Set("Origin", "http://evil.example")
		for name, req := range map[string]*http.Request{"cross-site": cross, "form": form, "forged origin": forged} {
			if rec := serve(srv, req); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s: code = %d, want 403", name, path, rec.Code)
			}
		}
	}
	if called {
		t.Error("a refused request reached a resident seam")
	}
}

// TestResidentRoutesAnswer503WhenNotWired: a server built without the seams never
// pretends to change the resident set.
func TestResidentRoutesAnswer503WhenNotWired(t *testing.T) {
	srv := residentServer(t, nil, nil)
	for _, tc := range []struct{ path, body string }{
		{"/api/models/resident", `{"model":"m"}`},
		{"/api/models/resident/m/remove", `{}`},
	} {
		if rec := serve(srv, residentPost(tc.path, tc.body)); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: code = %d, want 503", tc.path, rec.Code)
		}
	}
}

// TestResidentChangeRefusesWhileTheStackLockIsHeld: the handlers take the stack lock
// (ADR-0010) non-blocking, so a CLI verb mid-mutation yields a 409 and the seam never
// runs.
func TestResidentChangeRefusesWhileTheStackLockIsHeld(t *testing.T) {
	called := false
	srv := residentServer(t,
		func(string) ResidentResult { called = true; return ResidentResult{} },
		func(string, bool) ResidentResult { called = true; return ResidentResult{} })

	path, err := stackLockPath()
	if err != nil {
		t.Fatal(err)
	}
	held, err := stacklock.TryAcquire(path)
	if err != nil {
		t.Fatalf("hold the lock: %v", err)
	}
	defer func() { _ = held.Release() }()

	for _, tc := range []struct{ path, body string }{
		{"/api/models/resident", `{"model":"m"}`},
		{"/api/models/resident/m/remove", `{}`},
	} {
		rec := serve(srv, residentPost(tc.path, tc.body))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"outcome":"conflict"`) {
			t.Errorf("%s: code=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
	}
	if called {
		t.Error("a change ran while another process held the stack lock")
	}
}

// TestResidentChangeReleasesTheStackLock: the lock is free again once a change ends,
// whatever its outcome, so one refusal does not wedge the next request.
func TestResidentChangeReleasesTheStackLock(t *testing.T) {
	srv := residentServer(t, func(string) ResidentResult { return ResidentResult{Outcome: OutcomeRefused} }, nil)
	serve(srv, residentPost("/api/models/resident", `{"model":"m"}`))
	path, _ := stackLockPath()
	l, err := stacklock.TryAcquire(path)
	if err != nil {
		t.Fatalf("the lock was still held after the request: %v", err)
	}
	_ = l.Release()
}

// TestModelsListCarriesTheAdmitVerdictAndSchema: GET /api/models gains the per-model
// admit verdict as an appended key, and the response names its schema in a header (the
// body is a bare array, so a schema key cannot be added without reshaping it).
func TestModelsListCarriesTheAdmitVerdictAndSchema(t *testing.T) {
	want := []ModelView{
		{ID: "a", Admit: AdmitView{Verdict: AdmitFits, LeftBytes: 7 << 30}},
		{ID: "b", Admit: AdmitView{Verdict: AdmitRefused, Reason: "exceeds_envelope", Remediation: "pick a smaller quant"}},
		{ID: "c", Admit: AdmitView{Verdict: AdmitResident}},
	}
	srv := mustNewServer(t, Config{
		StatusDeps: stubStatusDeps(t), ChatPort: 3000, DashboardAddr: "127.0.0.1", DashboardPort: 8888,
		Models: func() ([]ModelView, bool) { return want, true },
	})
	rec := serve(srv, newAPIRequest(http.MethodGet, "/api/models", nil))
	if got := rec.Header().Get("X-Villa-Schema"); got != "2" {
		t.Errorf("X-Villa-Schema = %q, want 2", got)
	}
	var got []ModelView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, rec.Body.String())
	}
	if len(got) != 3 || got[0].Admit != want[0].Admit || got[1].Admit != want[1].Admit || got[2].Admit != want[2].Admit {
		t.Errorf("admit verdicts changed in flight: %+v", got)
	}
	for _, key := range []string{`"verdict":"fits"`, `"left_bytes":7516192768`, `"verdict":"refused"`, `"remediation":"pick a smaller quant"`, `"verdict":"resident"`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Errorf("body lacks %s: %s", key, rec.Body.String())
		}
	}
}
