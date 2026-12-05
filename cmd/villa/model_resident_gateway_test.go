package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
)

// model_resident_gateway_test.go covers how the resident verbs meet villa-gateway
// (ADR-0049): a slot is never given the gateway's port, and a running gateway whose unit
// changed is restarted by the swap frame (stackapply.RestartChanged, ADR-0015), because its
// routing table is the resident set. The verbs carry no restart of their own; these tests
// prove the frame gives them one.

// TestAllocResidentPortNeverTakesAReservedPort: a reserved port (the gateway's) is skipped
// like a configured slot's, so no resident slot is ever allocated gateway_port.
func TestAllocResidentPortNeverTakesAReservedPort(t *testing.T) {
	for _, tc := range []struct {
		name     string
		slots    []config.ResidentModel
		reserved []int
		want     int
	}{
		{"reserved at the base", nil, []int{8081}, 8082},
		{"reserved in a run", []config.ResidentModel{{Port: 8081}}, []int{8082}, 8083},
		{"reserved below the base is moot", nil, []int{8079}, 8081},
		{"nothing reserved", []config.ResidentModel{{Port: 8081}}, nil, 8082},
	} {
		if got := allocResidentPort(8080, tc.slots, tc.reserved...); got != tc.want {
			t.Errorf("%s: allocResidentPort = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestResidentAddSkipsTheGatewayPort: with the gateway on and gateway_port in the slots'
// range, the new slot is persisted on the next free port; with the gateway off the port
// is the slot's to take.
func TestResidentAddSkipsTheGatewayPort(t *testing.T) {
	for _, tc := range []struct {
		name    string
		gateway bool
		want    int
	}{
		{"gateway on", true, 8082},
		{"gateway off", false, 8081},
	} {
		f := newResidentFixture()
		f.cfg.Gateway, f.cfg.GatewayPort, f.cfg.GatewaySecret = tc.gateway, 8081, "gateway-secret"
		d, rec := f.deps()
		cmd, _, errOut := newResidentCmd()
		if code := runResidentAdd(cmd, testCandidate, d); code != exitPass {
			t.Fatalf("%s: exit = %d (stderr %q)", tc.name, code, errOut.String())
		}
		if got := rec.saved[0].Resident[0].Port; got != tc.want {
			t.Errorf("%s: slot port = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// gatewayResidentFixture is a stack whose gateway unit changes with the resident set and
// is running, so the verbs must restart it.
func gatewayResidentFixture() *residentFixture {
	f := newResidentFixture()
	f.cfg.Gateway, f.cfg.GatewaySecret = true, "gateway-secret"
	f.rendered = append(f.rendered, orchestrate.Unit{Name: orchestrate.GatewayContainerUnitName(), Text: "new-gateway"})
	f.changed = append(f.changed, orchestrate.GatewayContainerUnitName())
	f.active[gatewayServiceName] = true
	return f
}

// TestResidentAddRestartsAChangedRunningGateway: the table is rendered into the unit, so a
// resident add that rewrites it must restart the service or the new model stays
// unroutable until something else does.
func TestResidentAddRestartsAChangedRunningGateway(t *testing.T) {
	f := gatewayResidentFixture()
	d, rec := f.deps()
	cmd, _, errOut := newResidentCmd()
	if code := runResidentAdd(cmd, testCandidate, d); code != exitPass {
		t.Fatalf("exit = %d (stderr %q)", code, errOut.String())
	}
	if !contains(rec.restarted, gatewayServiceName) {
		t.Errorf("restarted = %v, want the gateway", rec.restarted)
	}
}

// TestResidentRmRestartsAChangedRunningGateway: removal rewrites the table too.
func TestResidentRmRestartsAChangedRunningGateway(t *testing.T) {
	f := gatewayResidentFixture()
	f.cfg.Resident = []config.ResidentModel{{Model: testCandidate, Quant: "Q8", Ctx: 4096, Port: 8081}}
	d, rec := f.deps()
	cmd, _, errOut := newResidentCmd()
	if code := runResidentRm(cmd, testCandidate, d); code != exitPass {
		t.Fatalf("exit = %d (stderr %q)", code, errOut.String())
	}
	if !contains(rec.restarted, gatewayServiceName) {
		t.Errorf("restarted = %v, want the gateway", rec.restarted)
	}
}

// TestResidentVerbsLeaveTheGatewayAloneWhenTheyShould: no restart when the unit did not
// change, when the gateway was not running, or when it is not rendered at all.
func TestResidentVerbsLeaveTheGatewayAloneWhenTheyShould(t *testing.T) {
	unchanged := gatewayResidentFixture()
	unchanged.changed = []string{orchestrate.OpenWebUIContainerUnitName()}
	stopped := gatewayResidentFixture()
	stopped.active[gatewayServiceName] = false
	off := newResidentFixture()
	for name, f := range map[string]*residentFixture{"unit unchanged": unchanged, "gateway stopped": stopped, "gateway off": off} {
		d, rec := f.deps()
		cmd, _, errOut := newResidentCmd()
		if code := runResidentAdd(cmd, testCandidate, d); code != exitPass {
			t.Fatalf("%s: exit = %d (stderr %q)", name, code, errOut.String())
		}
		if contains(rec.restarted, gatewayServiceName) {
			t.Errorf("%s: touched the gateway: restarted %v", name, rec.restarted)
		}
	}
}

// TestResidentAddRollbackRestoresTheGatewayUnitAndRestartsIt: a slot that fails to start
// rolls the add back through the frame, which writes the gateway's captured unit back
// and restarts the running gateway on it, so it ends on the old table, not the new one.
func TestResidentAddRollbackRestoresTheGatewayUnitAndRestartsIt(t *testing.T) {
	f := gatewayResidentFixture()
	f.diskUnits[orchestrate.GatewayContainerUnitName()] = "old-gateway"
	f.startErr = errors.New("slot did not start")
	d, rec := f.deps()
	cmd, _, errOut := newResidentCmd()
	if code := runResidentAdd(cmd, testCandidate, d); code == exitPass || !strings.Contains(errOut.String(), "rolled back") {
		t.Fatalf("exit = %d (stderr %q), want a rollback", code, errOut.String())
	}
	if got := rec.restored[orchestrate.GatewayContainerUnitName()]; got != "old-gateway" {
		t.Errorf("restored gateway unit = %q, want the captured old-gateway", got)
	}
	n := 0
	for _, s := range rec.restarted {
		if s == gatewayServiceName {
			n++
		}
	}
	if n != 2 {
		t.Errorf("gateway restarted %d times (%v), want twice: on the new table, then on the old", n, rec.restarted)
	}
}
