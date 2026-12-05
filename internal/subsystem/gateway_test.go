package subsystem

import (
	"reflect"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// TestGatewayUnitFollowsItsGate: villa-gateway is the Gateway kind's one unit, rendered
// only while `gateway` is on, so a stack apply that finds the gate off stops and removes
// it through the registry (ADR-0035) and `villa update`-style callers never name a unit
// systemd has not seen.
func TestGatewayUnitFollowsItsGate(t *testing.T) {
	every, svcs := Gateway.EveryUnit()
	if want := []string{"villa-gateway.container"}; !reflect.DeepEqual(every, want) {
		t.Errorf("Gateway.EveryUnit() = %v, want %v", every, want)
	}
	if want := []string{"villa-gateway.service"}; !reflect.DeepEqual(svcs, want) {
		t.Errorf("services = %v, want %v", svcs, want)
	}
	if got, _ := Gateway.Units(config.VillaConfig{}); got != nil {
		t.Errorf("gate off: Units = %v, want none", got)
	}
	if got, _ := Gateway.Units(config.VillaConfig{Gateway: true}); !reflect.DeepEqual(got, every) {
		t.Errorf("gate on: Units = %v, want %v", got, every)
	}
	if Gateway.AlwaysOn() || Gateway.String() != "gateway" {
		t.Errorf("Gateway is a gated addon named %q", Gateway.String())
	}
	if Gateway.OwnsPersistentState() {
		t.Error("the gateway owns no state: its table is rendered from config")
	}
}
