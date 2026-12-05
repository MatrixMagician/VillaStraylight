package install

import (
	"slices"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/preflight"
	"github.com/MatrixMagician/VillaStraylight/internal/recommend"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
)

// gateway_test.go covers `villa install --gateway` (ADR-0049): the gate it resolves and
// persists, the bearer it generates apart from the inference key, the file written before
// any start, the start gated on the rendered unit, and the liveness wait that refuses and
// rolls back.

var gatewayServiceName = DefaultUnits().Gateway

// gatewayUnits is a plan that carries the gateway unit, as Render does while the gate is on.
func gatewayFake(t *testing.T) *fakeDeps {
	unit := func(name string) orchestrate.Unit { return orchestrate.Unit{Name: name, Text: "[Container]\n"} }
	units := []orchestrate.Unit{unit("villa-llama.container"), unit(orchestrate.GatewayContainerUnitName())}
	return newFakeDeps(t, units, orchestrate.Plan{Changed: units}, passChecks())
}

// TestGatewayUnitStartsAfterTheServicesItRoutesToAndBeforeTheImageServer: the gateway
// needs inference up and renders after the tool units, and the image server's load keeps
// its place last, so the start order matches the render order.
func TestGatewayUnitStartsAfterTheServicesItRoutesToAndBeforeTheImageServer(t *testing.T) {
	s := BuildSequence(Gates{Memory: true, WebSearch: true, Voice: true, Image: true, ToolServer: true, Gateway: true}, units(), true)
	before(t, s, StepStart, units().Inference, StepStart, units().Gateway, "the gateway routes to inference")
	before(t, s, StepStart, units().ToolsRecall, StepStart, units().Gateway, "the gateway renders after the tool units")
	before(t, s, StepStart, units().Gateway, StepStart, units().Image, "the image server's load stays last")
	before(t, s, StepStart, units().Gateway, StepProve, units().Gateway, "the liveness wait follows the start")
	if i := s.IndexOf(StepStart, units().Gateway); s.Steps[i].RequiresUnit != units().Gateway {
		t.Errorf("the start is not gated on its unit: %+v", s.Steps[i])
	}
}

// TestGatewayWritesItsFileBeforeItsStart: the unit names a 0600 file, so it lands before
// the unit starts, and a gate-off sequence plans nothing for the gateway.
func TestGatewayWritesItsFileBeforeItsStart(t *testing.T) {
	s := BuildSequence(Gates{Gateway: true}, units(), true)
	file := -1
	for i, st := range s.Steps {
		if st.Kind == StepWriteSecretFile && st.Secret == "gateway-bearer" {
			file = i
		}
	}
	if file < 0 || file > s.IndexOf(StepStart, units().Gateway) {
		t.Errorf("the gateway file step is missing or after the start: %v", describe(s))
	}
	off := BuildSequence(Gates{Memory: true, WebSearch: true}, units(), true)
	if off.IndexOf(StepStart, units().Gateway) != -1 || off.IndexOf(StepProve, units().Gateway) != -1 {
		t.Errorf("gate off still planned a gateway step: %v", describe(off))
	}
}

// TestGatewayGateResolvesFromTheFlagAndPersists: the flag raises the gate for the run and
// it is persisted, a persisted gate holds with no flag, and no flag turns it off.
func TestGatewayGateResolvesFromTheFlagAndPersists(t *testing.T) {
	rec := recommend.Recommendation{}
	if g := ResolveGates(config.VillaConfig{}, Opts{Gateway: true}, rec); !g.Gateway || !g.On(subsystem.Gateway) {
		t.Errorf("--gateway did not raise the gate: %+v", g)
	}
	if g := ResolveGates(config.VillaConfig{Gateway: true}, Opts{}, rec); !g.Gateway {
		t.Error("a persisted gateway gate was dropped by a bare install")
	}
	if g := ResolveGates(config.VillaConfig{}, Opts{}, rec); g.Gateway {
		t.Error("the gateway resolved on with neither the flag nor the config")
	}
	if cfg := (Gates{Gateway: true}).Persist(config.VillaConfig{}); !cfg.Gateway {
		t.Error("Persist did not write the gate")
	}
}

// TestInstallGatewayGeneratesItsOwnBearerAndWritesItBeforeTheStarts: the run persists the
// gate, generates one 64-hex bearer that is not the inference key, hands the render the
// config that carries it, and writes gateway.env before any unit starts.
func TestInstallGatewayGeneratesItsOwnBearerAndWritesItBeforeTheStarts(t *testing.T) {
	f := gatewayFake(t)
	code, out, errOut := f.run(Opts{Gateway: true})
	if code != exitPass {
		t.Fatalf("exit = %d, want exitPass; stderr = %q", code, errOut.String())
	}
	saved := f.savedCfg
	if !saved.Gateway || len(saved.GatewaySecret) != 64 || saved.GatewaySecret == saved.InferenceSecret {
		t.Errorf("saved gateway=%v secret=%q inference=%q", saved.Gateway, saved.GatewaySecret, saved.InferenceSecret)
	}
	if !f.renderedCfg.Gateway || f.renderedCfg.GatewaySecret != saved.GatewaySecret {
		t.Errorf("the render did not see the persisted gate and bearer: %+v", f.renderedCfg)
	}
	if !slices.Equal(f.gatewayEnvNames, []string{"gateway.env"}) {
		t.Errorf("gateway env files written = %v, want [gateway.env]", f.gatewayEnvNames)
	}
	write := slices.Index(f.callOrder, "writeGatewayEnv:gateway.env")
	if write < 0 || write > slices.Index(f.callOrder, "start:"+DefaultUnits().Inference) {
		t.Errorf("gateway.env must land before the first start; callOrder = %v", f.callOrder)
	}
	if i, j := slices.Index(f.startOrder, DefaultUnits().Inference), slices.Index(f.startOrder, gatewayServiceName); i < 0 || j <= i {
		t.Errorf("the gateway must start after inference; startOrder = %v", f.startOrder)
	}
	if f.gatewayProofCalls != 1 || !strings.Contains(out.String(), "gateway ready") {
		t.Errorf("liveness wait ran %d times, narrated %q", f.gatewayProofCalls, out.String())
	}
}

// TestInstallGatewayReusesAnExistingBearer: a re-install keeps the bearer it finds, so a
// client already holding it keeps working.
func TestInstallGatewayReusesAnExistingBearer(t *testing.T) {
	f := gatewayFake(t)
	f.persistedConfig = &config.VillaConfig{Gateway: true, GatewaySecret: "kept"}
	if code, _, errOut := f.run(Opts{}); code != exitPass {
		t.Fatalf("exit = %d; stderr = %q", code, errOut.String())
	}
	if f.savedCfg.GatewaySecret != "kept" {
		t.Errorf("bearer rotated: %q", f.savedCfg.GatewaySecret)
	}
}

// TestInstallGatewayStartIsGatedOnItsUnit: a plan with no gateway unit fails closed
// instead of starting a service systemd has never seen, and the run rolls back.
func TestInstallGatewayStartIsGatedOnItsUnit(t *testing.T) {
	unit := orchestrate.Unit{Name: "villa-llama.container", Text: "[Container]\n"}
	f := newFakeDeps(t, []orchestrate.Unit{unit}, orchestrate.Plan{Changed: []orchestrate.Unit{unit}}, passChecks())
	code, _, errOut := f.run(Opts{Gateway: true})
	if code != exitBlocked || !strings.Contains(errOut.String(), orchestrate.GatewayContainerUnitName()) {
		t.Fatalf("exit = %d, stderr = %q; want a refusal naming the absent unit", code, errOut.String())
	}
	if slices.Contains(f.startOrder, gatewayServiceName) {
		t.Error("a unit absent from the plan was started")
	}
}

// TestInstallGatewayLivenessFailureRollsBack: a gateway that never answers is a refusal
// that stops what this run started, never a green install.
func TestInstallGatewayLivenessFailureRollsBack(t *testing.T) {
	f := gatewayFake(t)
	f.gatewayProofStatus = preflight.StatusFail
	f.gatewayProofDetail = "villa-gateway did not answer in villa-closed"
	code, _, errOut := f.run(Opts{Gateway: true})
	if code != exitBlocked || !strings.Contains(errOut.String(), "gateway not ready") || !strings.Contains(errOut.String(), "did not answer") {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if !slices.Contains(f.stopOrder, gatewayServiceName) {
		t.Errorf("rollback must stop what this run started; stopOrder = %v", f.stopOrder)
	}
}

// TestInstallGatewayOffTouchesNothing: with the gate off a run writes no gateway file,
// starts no unit, waits on nothing, and persists no gateway field.
func TestInstallGatewayOffTouchesNothing(t *testing.T) {
	f := gatewayFake(t)
	if code, _, errOut := f.run(Opts{}); code != exitPass {
		t.Fatalf("exit = %d; stderr = %q", code, errOut.String())
	}
	if len(f.gatewayEnvNames) != 0 || f.gatewayProofCalls != 0 || slices.Contains(f.startOrder, gatewayServiceName) {
		t.Errorf("a gate-off install touched the gateway: env %v proof %d starts %v", f.gatewayEnvNames, f.gatewayProofCalls, f.startOrder)
	}
	if f.savedCfg.Gateway || f.savedCfg.GatewaySecret != "" {
		t.Errorf("a gate-off install persisted gateway fields: %+v", f.savedCfg)
	}
}
