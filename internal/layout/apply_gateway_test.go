package layout

import (
	"maps"
	"reflect"
	"slices"
	"testing"
)

// apply_gateway_test.go guards how a layout apply meets villa-gateway (ADR-0049,
// ADR-0050): the gateway's routing table is the served model plus every resident slot,
// rendered into its unit, so a layout that changes either changes that unit. The frame's
// restart rule (stackapply.RestartChanged) must then restart a running gateway on the new
// table and leave a stopped one alone, and a rollback must put the old table back.

const gatewayService = "villa-gateway.service"

func restartsOf(calls []string, svc string) int {
	n := 0
	for _, c := range calls {
		if c == "restart:"+svc {
			n++
		}
	}
	return n
}

// TestApplyRestartsARunningGatewayWhoseTableChanged: switching to the layout rewrites the
// gateway unit (the small slot leaves, the coder joins), so the running gateway restarts
// once, after the unit changed.
func TestApplyRestartsARunningGatewayWhoseTableChanged(t *testing.T) {
	h := newHost()
	h.cfg.Gateway = true
	h.units = render(h.cfg)
	o := Apply(h.deps(), work())
	if !o.Switched {
		t.Fatalf("Outcome = %+v, want Switched", o)
	}
	if h.units["villa-gateway.container"] != "route chat coder" {
		t.Errorf("gateway unit = %q, want the new table", h.units["villa-gateway.container"])
	}
	if n := restartsOf(h.calls, gatewayService); n != 1 {
		t.Errorf("gateway restarted %d times (%v), want once", n, h.calls)
	}
}

// TestApplyLeavesAStoppedGatewayStopped: a gateway the operator stopped is not started
// by a layout, and a host with the gateway off renders no unit to restart.
func TestApplyLeavesAStoppedGatewayStopped(t *testing.T) {
	h := newHost()
	h.cfg.Gateway = true
	h.units = render(h.cfg)
	h.down = map[string]bool{gatewayService: true}
	if o := Apply(h.deps(), work()); !o.Switched {
		t.Fatalf("Outcome = %+v, want Switched", o)
	}
	if n := restartsOf(h.calls, gatewayService); n != 0 {
		t.Errorf("a stopped gateway was restarted: %v", h.calls)
	}

	off := newHost()
	if o := Apply(off.deps(), work()); !o.Switched || slices.Contains(off.calls, "restart:"+gatewayService) {
		t.Errorf("gateway off: Outcome = %+v calls %v, want no gateway call", o, off.calls)
	}
}

// TestApplyRollbackRestoresTheGatewayUnitAndRestartsIt: a failed proof writes the old
// table back and restarts the running gateway on it, so it never ends on the new one.
func TestApplyRollbackRestoresTheGatewayUnitAndRestartsIt(t *testing.T) {
	h := newHost()
	h.cfg.Gateway = true
	h.units = render(h.cfg)
	priorUnits := maps.Clone(h.units)
	h.proveErr = true
	o := Apply(h.deps(), work())
	if !o.RolledBack || o.FailedStep != "prove" {
		t.Fatalf("Outcome = %+v, want a rollback at prove", o)
	}
	if !reflect.DeepEqual(h.units, priorUnits) {
		t.Errorf("units after rollback = %v, want the prior %v", h.units, priorUnits)
	}
	if n := restartsOf(h.calls, gatewayService); n != 2 {
		t.Errorf("gateway restarted %d times (%v), want twice: on the new table, then back on the old", n, h.calls)
	}
}
