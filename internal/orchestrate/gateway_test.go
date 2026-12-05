package orchestrate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const gatewaySecretFixture = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

// gatewayFixtureInput is the minimal stack with the gateway on and no resident slot: the
// served model is the table's only row.
func gatewayFixtureInput() RenderInput {
	in := fixtureInput()
	in.Cfg.Gateway = true
	in.Cfg.GatewaySecret = gatewaySecretFixture
	in.HostVillaPath = "/home/villa/.local/bin/villa"
	return in
}

// gatewayResidentFixtureInput adds one resident slot, a second row.
func gatewayResidentFixtureInput() RenderInput {
	in := residentFixtureInput()
	in.Cfg.Gateway = true
	in.Cfg.GatewaySecret = gatewaySecretFixture
	in.HostVillaPath = "/home/villa/.local/bin/villa"
	return in
}

// TestRenderGatewayUnitGolden freezes the unit with one resident slot and with none: the
// table is rendered as fixed --route tokens, bare id to the unit that serves it.
func TestRenderGatewayUnitGolden(t *testing.T) {
	none, err := Render(gatewayFixtureInput())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	goldenCompare(t, "villa-gateway.container.golden", unitByName(t, none, "villa-gateway.container").Text)

	one, err := Render(gatewayResidentFixtureInput())
	if err != nil {
		t.Fatalf("Render with a resident slot: %v", err)
	}
	goldenCompare(t, "villa-gateway.container.resident.golden", unitByName(t, one, "villa-gateway.container").Text)
}

// TestRenderGatewayOffIsByteIdentical: with the gate off no gateway unit is rendered
// whatever stale secret or port the config still holds, so every existing golden and every
// existing install is unchanged (ADR-0049).
func TestRenderGatewayOffIsByteIdentical(t *testing.T) {
	for name, mk := range map[string]func() RenderInput{
		"minimal":  fixtureInput,
		"resident": residentFixtureInput,
		"stateful": func() RenderInput {
			in := statefulFixtureInput()
			in.Cfg.Gateway = false
			return in
		},
	} {
		base, err := Render(mk())
		if err != nil {
			t.Fatalf("%s: Render: %v", name, err)
		}
		stale := mk()
		stale.Cfg.GatewaySecret, stale.Cfg.GatewayPort = gatewaySecretFixture, 8079
		got, err := Render(stale)
		if err != nil {
			t.Fatalf("%s: Render with stale gateway fields: %v", name, err)
		}
		if !slices.EqualFunc(base, got, func(a, b Unit) bool { return a == b }) {
			t.Errorf("%s: a gate-off render changed with stale gateway fields", name)
		}
		for _, u := range got {
			if strings.Contains(u.Name, "gateway") || strings.Contains(u.Text, "gateway") {
				t.Errorf("%s: gate off but %s carries gateway wiring:\n%s", name, u.Name, u.Text)
			}
		}
	}
}

// TestGatewayJoinsOnlyTheClosedNetworkAndPublishesOneLoopbackPort: the unit joins
// villa-closed and nothing else, so it has no route off-box, and its one publish is the
// loopback address the inference unit publishes on, at gateway_port.
func TestGatewayJoinsOnlyTheClosedNetworkAndPublishesOneLoopbackPort(t *testing.T) {
	units, err := Render(gatewayResidentFixtureInput())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	gw := unitByName(t, units, "villa-gateway.container")
	if got := networkLines(gw.Text); !slices.Equal(got, []string{"villa-closed.network"}) {
		t.Errorf("villa-gateway joins %v, want [villa-closed.network] only", got)
	}
	if !strings.Contains(gw.Text, "After=villa-closed-network.service") {
		t.Errorf("villa-gateway is not ordered after the closed network:\n%s", gw.Text)
	}
	if got := lineWithPrefix(t, gw, "PublishPort="); got != "PublishPort=127.0.0.1:8079:8094" {
		t.Errorf("publish = %q, want the default loopback port 8079 onto the container port", got)
	}

	in := gatewayResidentFixtureInput()
	in.Cfg.GatewayPort = 8123
	units, err = Render(in)
	if err != nil {
		t.Fatalf("Render with gateway_port: %v", err)
	}
	if got := lineWithPrefix(t, unitByName(t, units, "villa-gateway.container"), "PublishPort="); got != "PublishPort=127.0.0.1:8123:8094" {
		t.Errorf("publish = %q, want gateway_port 8123", got)
	}
}

// TestGatewayHoldsNoSecretInTheUnit: both bearers reach the container through 0600
// EnvironmentFile= entries only. The inference key's file is the one every inference unit
// reads, so the gateway's second file is the only new path.
func TestGatewayHoldsNoSecretInTheUnit(t *testing.T) {
	in := gatewayResidentFixtureInput()
	in.Cfg.InferenceSecret = "inference-secret-fixture"
	units, err := Render(in)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	gw := unitByName(t, units, "villa-gateway.container")
	for _, secret := range []string{gatewaySecretFixture, "inference-secret-fixture"} {
		if strings.Contains(gw.Text, secret) {
			t.Errorf("the 0644 unit carries a secret:\n%s", gw.Text)
		}
	}
	got := lines(gw.Text, "EnvironmentFile=")
	want := []string{"EnvironmentFile=%h/.config/villa/inference/llama.env", "EnvironmentFile=%h/.config/villa/gateway/gateway.env"}
	if !slices.Equal(got, want) {
		t.Errorf("EnvironmentFile lines = %v, want %v", got, want)
	}
}

// TestGatewayTableFollowsTheServedModel: the first row is the served model, so in
// swap-residency coding mode it is the coder and never the chat model villa-llama is not
// serving.
func TestGatewayTableFollowsTheServedModel(t *testing.T) {
	in := gatewayResidentFixtureInput()
	in.Cfg.CoderModel = "coder-model-1"
	units, err := Render(in)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	exec := lineWithPrefix(t, unitByName(t, units, "villa-gateway.container"), "Exec=")
	if !strings.Contains(exec, " --route coder-model-1=villa-llama ") || strings.Contains(exec, "qwen3-35b-a3b-moe-64=villa-llama ") {
		t.Errorf("the primary row is not the served coder:\n%s", exec)
	}
}

// TestGatewayRefusesATableItCannotRoute: an id outside [A-Za-z0-9._-] (the ids are one
// Exec token each) and an id two rows would answer to are refused at render, never
// rendered into a unit that splits on whitespace or routes ambiguously.
func TestGatewayRefusesATableItCannotRoute(t *testing.T) {
	bad := gatewayFixtureInput()
	bad.Cfg.Model = "evil model --route x=y"
	if _, err := Render(bad); err == nil {
		t.Error("Render accepted a served model id with whitespace")
	}
	dup := gatewayResidentFixtureInput()
	dup.Cfg.Resident[0].Model = dup.Cfg.Model
	dup.Resident[0].Model = dup.Cfg.Model
	if _, err := Render(dup); err == nil {
		t.Error("Render accepted a resident slot that repeats the served model")
	}
}

// TestGatewayPortCannotCollideWithASlot: a resident slot is never allocated gateway_port,
// and a config that hands a slot, or the primary, that port is refused at render rather
// than rendering units podman starts and kills with an address-in-use error. With the
// gate off the port is not published, so there is nothing to collide with.
func TestGatewayPortCannotCollideWithASlot(t *testing.T) {
	slot := gatewayResidentFixtureInput()
	slot.Cfg.GatewayPort = slot.Resident[0].Port
	if _, err := Render(slot); err == nil || !strings.Contains(err.Error(), "gateway") {
		t.Errorf("Render with gateway_port = a slot's port: err = %v, want a gateway refusal", err)
	}
	primary := gatewayFixtureInput()
	primary.Cfg.GatewayPort = 8080
	if _, err := Render(primary); err == nil || !strings.Contains(err.Error(), "gateway") {
		t.Errorf("Render with gateway_port = the primary's port: err = %v, want a gateway refusal", err)
	}
	off := gatewayResidentFixtureInput()
	off.Cfg.Gateway = false
	off.Cfg.GatewayPort = off.Resident[0].Port
	if _, err := Render(off); err != nil {
		t.Errorf("a gate-off render refused a stale gateway_port: %v", err)
	}
}

// TestGatewayUnitSitsAfterTheToolUnitsAndBeforeTheNetworks pins the unit order, so every
// existing unit keeps its position and the sandbox and closed networks stay last.
func TestGatewayUnitSitsAfterTheToolUnitsAndBeforeTheNetworks(t *testing.T) {
	in := statefulFixtureInput()
	units, err := Render(in)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	idx := func(name string) int {
		for i, u := range units {
			if u.Name == name {
				return i
			}
		}
		t.Fatalf("no %s in %v", name, unitNames(units))
		return -1
	}
	if !(idx("villa-tools-recall.container") < idx("villa-gateway.container") && idx("villa-gateway.container") < idx(sandboxNetworkUnitName)) {
		t.Errorf("unit order wrong: %v", unitNames(units))
	}
}

// TestRenderGatewayEnvFile: the gateway's own bearer is one 0600 file named by the unit,
// rendered by one function so the file and the reader cannot drift, and refused empty
// while the gate is on, because an env file with no key would start a server the core
// then refuses. A gate-off config renders none.
func TestRenderGatewayEnvFile(t *testing.T) {
	on := gatewayFixtureInput().Cfg
	f, ok, err := RenderGatewayEnvFile(on)
	if err != nil || !ok {
		t.Fatalf("RenderGatewayEnvFile = %v, %v, %v", f, ok, err)
	}
	if f.Name != "gateway.env" || f.Text != GatewayKeyEnv+"="+gatewaySecretFixture+"\n" {
		t.Errorf("env file = %+v", f)
	}
	on.GatewaySecret = ""
	if _, _, err := RenderGatewayEnvFile(on); err == nil {
		t.Error("RenderGatewayEnvFile accepted an empty gateway_secret")
	}
	off := gatewayFixtureInput().Cfg
	off.Gateway = false
	if _, ok, err := RenderGatewayEnvFile(off); ok || err != nil {
		t.Errorf("gate off rendered a file: ok=%v err=%v", ok, err)
	}
}

// TestWriteGatewayEnvFileToIs0600: the file lands atomically under its own 0700 directory
// and is rewritten with the same bytes, never rotated.
func TestWriteGatewayEnvFileToIs0600(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gateway")
	for range 2 {
		if err := WriteGatewayEnvFileTo(dir, "gateway.env", "VILLA_GATEWAY_KEY=x\n"); err != nil {
			t.Fatalf("WriteGatewayEnvFileTo: %v", err)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "gateway.env"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("env file: %v, %v", info, err)
	}
	if err := WriteGatewayEnvFileTo(dir, "../escape.env", "x"); err == nil {
		t.Error("WriteGatewayEnvFileTo wrote outside its directory")
	}
}
