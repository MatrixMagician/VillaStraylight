package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/status"
)

// slotOn serves /health with the given code on a loopback port and returns the port.
func slotOn(t *testing.T, code int) int {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	t.Cleanup(srv.Close)
	_, p, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(p)
	return port
}

// TestLiveResidentHealthMapsTheSlotsOwnPort guards that a resident slot's health is
// read on ITS port with the primary's mapping: 200 ready, 503 loading, any other code
// down, and no answer down (a confident fact about a service asked on its own port).
func TestLiveResidentHealthMapsTheSlotsOwnPort(t *testing.T) {
	cfg := config.VillaConfig{InferenceSecret: "k"}
	cases := map[int]status.HealthState{
		http.StatusOK:                  status.HealthReady,
		http.StatusServiceUnavailable:  status.HealthLoading,
		http.StatusInternalServerError: status.HealthDown,
	}
	for code, want := range cases {
		r := config.ResidentModel{Model: "m", Port: slotOn(t, code)}
		if got := liveResidentHealth(cfg, r); got != want {
			t.Errorf("slot answering %d = %q, want %q", code, got, want)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if got := liveResidentHealth(cfg, config.ResidentModel{Model: "m", Port: port}); got != status.HealthDown {
		t.Errorf("slot with nothing listening = %q, want down", got)
	}
}

// TestLiveStatusDepsProbesResidentSlots guards the wiring: the live status deps carry
// the resident probe, so `villa status` and doctor never see an unprobed slot.
func TestLiveStatusDepsProbesResidentSlots(t *testing.T) {
	d, err := liveStatusDeps()
	if err != nil {
		t.Skipf("live status deps unavailable: %v", err)
	}
	if d.ResidentHealth == nil {
		t.Fatal("liveStatusDeps leaves ResidentHealth unwired: every resident slot would read unknown")
	}
}
