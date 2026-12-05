package main

import (
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
)

// model_resident_gateway_test.go covers how the resident verbs meet villa-gateway
// (ADR-0049): a slot is never given the gateway's port, and the gateway restarts when its
// unit changes, as the chat UI does, because its routing table is the resident set.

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
		f.cfg.Gateway, f.cfg.GatewayPort = tc.gateway, 8081
		d, rec := f.gatewayDeps()
		cmd, _, errOut := newResidentCmd()
		if code := runResidentAdd(cmd, testCandidate, d); code != exitPass {
			t.Fatalf("%s: exit = %d (stderr %q)", tc.name, code, errOut.String())
		}
		if got := rec.saved[0].Resident[0].Port; got != tc.want {
			t.Errorf("%s: slot port = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// gatewayDeps is deps() with the gateway heal's two inputs a healthy host has: the bearer
// in config (so the heal saves nothing) and the env writer wired (so it can rewrite the file).
func (f *residentFixture) gatewayDeps() (*residentDeps, *residentRecorder) {
	f.cfg.GatewaySecret = "gateway-secret"
	d, rec := f.deps()
	d.stack.WriteGatewayEnv = func(string, string) error { return nil }
	return d, rec
}

// gatewayResidentFixture is a stack whose gateway unit changes with the resident set and
// is running, so the verbs must restart it.
func gatewayResidentFixture() *residentFixture {
	f := newResidentFixture()
	f.cfg.Gateway = true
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
	d, rec := f.gatewayDeps()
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
	d, rec := f.gatewayDeps()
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
		d, rec := f.gatewayDeps()
		cmd, _, errOut := newResidentCmd()
		if code := runResidentAdd(cmd, testCandidate, d); code != exitPass {
			t.Fatalf("%s: exit = %d (stderr %q)", name, code, errOut.String())
		}
		if contains(rec.restarted, gatewayServiceName) || contains(rec.started, gatewayServiceName) {
			t.Errorf("%s: touched the gateway: restarted %v started %v", name, rec.restarted, rec.started)
		}
	}
}
