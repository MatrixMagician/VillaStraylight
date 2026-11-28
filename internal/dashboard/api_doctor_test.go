package dashboard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// doctorFixture is a run with one BLOCK and one WARN among four checks.
func doctorFixture() DoctorView {
	return DoctorView{
		Available:     true,
		Overall:       "FAIL",
		Checked:       4,
		ProofsSkipped: true,
		Findings: []DoctorFinding{
			{ID: "offload", Name: "GPU offload", Tier: "BLOCK", Status: "FAIL",
				Detail: "villa-llama.service: weights are in system RAM", Remediation: "run `villa backend set rocm`, then `villa restart`", Provenance: "status.Report.Services[villa-llama.service].Offload"},
			{ID: "drift", Name: "Config-vs-disk drift", Tier: "WARN", Status: "WARN",
				Detail: "on-disk Quadlet units no longer match: villa-llama.container", Remediation: "re-run `villa install` to reconcile config-vs-disk drift", Provenance: "orchestrate.Reconcile (non-empty Plan.Changed)"},
		},
	}
}

func doctorServer(t *testing.T, run func() DoctorView, clock *time.Time) *Server {
	t.Helper()
	srv := mustNewServer(t, Config{StatusDeps: stubStatusDeps(t), ChatPort: 3000, DashboardAddr: "127.0.0.1", DashboardPort: 8888, Doctor: run})
	srv.doctorCache.now = func() time.Time { return *clock }
	return srv
}

func getDoctor(t *testing.T, srv *Server) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, newAPIRequest(http.MethodGet, "/api/doctor", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/doctor = %d; body=%s", rec.Code, rec.Body.String())
	}
	return rec.Body.Bytes()
}

// TestDoctorGolden freezes the /api/doctor contract for a run with one BLOCK and one
// WARN: the fields the panel renders, in the order it lists them, and the cache stamp.
func TestDoctorGolden(t *testing.T) {
	clock := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	srv := doctorServer(t, doctorFixture, &clock)
	got := getDoctor(t, srv)
	path := filepath.Join("testdata", "doctor.golden.json")
	if *update {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden: %v (run with -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("/api/doctor drifted from %s:\n got:\n%s\nwant:\n%s", path, got, want)
	}
}

// TestDoctorCacheServesWithinTTL: a second request inside doctorTTL does not run the
// seam again; one after it does. Polling must not rerun doctor on every tick.
func TestDoctorCacheServesWithinTTL(t *testing.T) {
	clock := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	runs := 0
	srv := doctorServer(t, func() DoctorView { runs++; return doctorFixture() }, &clock)

	first := getDoctor(t, srv)
	clock = clock.Add(doctorTTL - time.Second)
	second := getDoctor(t, srv)
	if runs != 1 {
		t.Fatalf("seam ran %d times inside the TTL, want 1", runs)
	}
	if !bytes.Equal(first, second) {
		t.Errorf("cached answer changed:\n%s\n%s", first, second)
	}

	clock = clock.Add(2 * time.Second)
	getDoctor(t, srv)
	if runs != 2 {
		t.Errorf("seam ran %d times after the TTL, want 2", runs)
	}
}

// TestDoctorUnavailableIsNotCached: a run that could not be evaluated is answered
// honestly and retried on the next request, not served from cache for a minute.
func TestDoctorUnavailableIsNotCached(t *testing.T) {
	clock := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	runs := 0
	srv := doctorServer(t, func() DoctorView { runs++; return DoctorView{} }, &clock)
	getDoctor(t, srv)
	getDoctor(t, srv)
	if runs != 2 {
		t.Errorf("an unavailable view was cached: %d runs for 2 requests", runs)
	}
}

// TestDoctorNilSeamIsUnavailable: a Server built without Config.Doctor answers an
// unavailable view with an empty findings array, never a null.
func TestDoctorNilSeamIsUnavailable(t *testing.T) {
	clock := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	srv := doctorServer(t, nil, &clock)
	body := getDoctor(t, srv)
	if !bytes.Contains(body, []byte(`"available":false`)) || !bytes.Contains(body, []byte(`"findings":[]`)) {
		t.Errorf("nil seam body = %s", body)
	}
}
