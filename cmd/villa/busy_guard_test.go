package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/busyguard"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
)

// busy_guard_test.go guards #461: every verb that stops or restarts an inference unit
// asks busyguard first, and answers a request in flight the same way.

// busyResident is the resident-rm fixture with an active slot whose /slots verdict is v.
func busyResident(t *testing.T, v busyguard.Verdict, force bool) (code int, errOut string, mutated bool) {
	t.Helper()
	f := newResidentFixture()
	f.cfg.Resident = []config.ResidentModel{{Model: testCandidate, Quant: "Q8", Ctx: 4096, Port: 8081}}
	unitName, err := orchestrate.ResidentUnitName(testCandidate)
	if err != nil {
		t.Fatal(err)
	}
	f.diskUnits[unitName+".container"] = "resident"
	f.active = map[string]bool{unitName + ".service": true}
	d, rec := f.deps()
	d.Tx.Force = force
	d.Tx.BusySlot = func(_ config.VillaConfig, slot config.ResidentModel) busyguard.Verdict {
		v.Model = slot.Model
		return v
	}
	cmd, _, e := newResidentCmd()
	code = runResidentRm(cmd, testCandidate, d)
	return code, e.String(), rec.mutated()
}

// TestResidentRmRefusesABusySlot: a slot mid-request refuses, naming the model, the
// count and --force, and nothing is written or stopped.
func TestResidentRmRefusesABusySlot(t *testing.T) {
	code, errOut, mutated := busyResident(t, busyguard.Verdict{Busy: true, Active: 2}, false)
	if code != exitBlocked {
		t.Fatalf("exit = %d, want %d", code, exitBlocked)
	}
	for _, want := range []string{testCandidate, "2 requests", "--force"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr %q lacks %q", errOut, want)
		}
	}
	if mutated {
		t.Error("a busy refusal mutated the host")
	}
}

// TestResidentRmForceStopsABusySlot: --force proceeds.
func TestResidentRmForceStopsABusySlot(t *testing.T) {
	if code, errOut, _ := busyResident(t, busyguard.Verdict{Busy: true, Active: 2}, true); code != exitPass {
		t.Fatalf("--force exit = %d (stderr %q), want %d", code, errOut, exitPass)
	}
}

// TestResidentRmUnreadableSlotsWarnsAndProceeds: an unreadable /slots is a WARN.
func TestResidentRmUnreadableSlotsWarnsAndProceeds(t *testing.T) {
	code, errOut, _ := busyResident(t, busyguard.Verdict{Unknown: true}, false)
	if code != exitPass {
		t.Fatalf("exit = %d (stderr %q), want %d", code, errOut, exitPass)
	}
	if !strings.Contains(errOut, "WARN") || !strings.Contains(errOut, testCandidate) {
		t.Errorf("stderr %q must warn naming the slot", errOut)
	}
}

// TestResidentRmIdleSlotProceeds: idle proceeds with no warning.
func TestResidentRmIdleSlotProceeds(t *testing.T) {
	code, errOut, _ := busyResident(t, busyguard.Verdict{}, false)
	if code != exitPass || strings.Contains(errOut, "WARN") {
		t.Fatalf("exit = %d, stderr %q: idle must proceed silently", code, errOut)
	}
}

// TestResidentRmStoppedSlotIsNotProbed: a stopped slot has no request to cut.
func TestResidentRmStoppedSlotIsNotProbed(t *testing.T) {
	f := newResidentFixture()
	f.cfg.Resident = []config.ResidentModel{{Model: testCandidate, Quant: "Q8", Ctx: 4096, Port: 8081}}
	d, _ := f.deps()
	d.Tx.BusySlot = func(config.VillaConfig, config.ResidentModel) busyguard.Verdict {
		t.Error("a stopped slot must not be probed")
		return busyguard.Verdict{}
	}
	cmd, _, _ := newResidentCmd()
	runResidentRm(cmd, testCandidate, d)
}

// TestBusyOfFoldsTheSlotsEndpoint drives the live probe against a /slots server: a
// processing slot is Busy with its count, an all-idle list is Idle, and a server
// that errors is Unknown.
func TestBusyOfFoldsTheSlotsEndpoint(t *testing.T) {
	serve := func(status int, body string) inference.Client {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/slots" {
				t.Errorf("busy guard read %s, want /slots", r.URL.Path)
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		return inference.NewClient(srv.URL, "")
	}
	if v := busyOf(serve(200, `[{"id":0,"is_processing":true},{"id":1,"is_processing":true}]`), "m"); !v.Busy || v.Active != 2 {
		t.Errorf("two processing slots: %+v", v)
	}
	if v := busyOf(serve(200, `[{"id":0,"is_processing":false}]`), "m"); v.Busy || v.Unknown {
		t.Errorf("idle slots: %+v", v)
	}
	if v := busyOf(serve(501, `{}`), "m"); !v.Unknown {
		t.Errorf("a failing /slots must be Unknown: %+v", v)
	}
}
