package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestGatewayOffSaveWritesNoGatewayKeys: `gateway` is the gate, and its secret and port
// are zeroed by marshalVilla while it is off, so an off install is byte-identical on
// disk even if a stale value is still in memory (ADR-0049).
func TestGatewayOffSaveWritesNoGatewayKeys(t *testing.T) {
	off := DefaultVillaConfig()
	off.Model = "qwen3-35b-a3b-moe-64"
	off.GatewaySecret = "stale-secret"
	off.GatewayPort = 9000
	data, err := marshalVilla(off)
	if err != nil {
		t.Fatalf("marshalVilla: %v", err)
	}
	for _, k := range []string{"gateway", "stale-secret", "9000"} {
		if strings.Contains(string(data), k) {
			t.Errorf("gateway-off save wrote %q:\n%s", k, data)
		}
	}
}

// TestGatewayOnRoundTrips: the gate, the secret and an explicit port survive a save and
// load, and the loader heals neither the secret (a generated value has no default) nor
// the port (an unset port is the default's to answer, GatewayHostPort, not a stored value).
func TestGatewayOnRoundTrips(t *testing.T) {
	on := DefaultVillaConfig()
	on.Model = "qwen3-35b-a3b-moe-64"
	on.Gateway = true
	on.GatewaySecret = "gateway-secret"
	on.GatewayPort = 8077
	dir := filepath.Join(t.TempDir(), "villa")
	if err := SaveVillaTo(dir, on); err != nil {
		t.Fatalf("SaveVillaTo: %v", err)
	}
	got, err := LoadVillaFrom(dir)
	if err != nil {
		t.Fatalf("LoadVillaFrom: %v", err)
	}
	if !reflect.DeepEqual(got, on) {
		t.Errorf("gateway round-trip mismatch:\n got %+v\nwant %+v", got, on)
	}
	healed := normalizeVilla(VillaConfig{Gateway: true})
	if healed.GatewaySecret != "" || healed.GatewayPort != 0 {
		t.Errorf("normalizeVilla self-healed a gateway value: %+v", healed)
	}
	if normalizeVilla(VillaConfig{}).Gateway {
		t.Error("normalizeVilla widened Gateway to true")
	}
}

// TestGatewayHostPortDefaultsBelowTheSlots: an unset gateway_port is 8079, which is
// below the first resident port, so the slot allocator cannot reach it.
func TestGatewayHostPortDefaultsBelowTheSlots(t *testing.T) {
	if got := (VillaConfig{}).GatewayHostPort(); got != 8079 {
		t.Errorf("GatewayHostPort() = %d, want 8079", got)
	}
	if got := (VillaConfig{GatewayPort: 8123}).GatewayHostPort(); got != 8123 {
		t.Errorf("GatewayHostPort() = %d, want the configured 8123", got)
	}
}

// TestGatewayPortOutOfRangeIsRefusedOnLoad: a hand-edited gateway_port that is not a
// port fails closed at the boundary instead of rendering a publish podman rejects.
func TestGatewayPortOutOfRangeIsRefusedOnLoad(t *testing.T) {
	for _, port := range []int{-1, 65536, 100000} {
		if err := validateVilla(VillaConfig{GatewayPort: port}); err == nil {
			t.Errorf("validateVilla accepted gateway_port = %d", port)
		}
	}
	for _, port := range []int{0, 1024, 8079, 65535} {
		if err := validateVilla(VillaConfig{GatewayPort: port}); err != nil {
			t.Errorf("validateVilla refused gateway_port = %d: %v", port, err)
		}
	}
}

// TestServedModelAndGatewayModels: the served model is the coder in swap-residency coding
// mode and the chat model otherwise (CONTEXT.md, Served model), and the gateway's models
// are that one first, then every resident slot in config order.
func TestServedModelAndGatewayModels(t *testing.T) {
	cfg := VillaConfig{Model: "chat-model", Resident: []ResidentModel{{Model: "slot-a"}, {Model: "slot-b"}}}
	if got := cfg.ServedModel(); got != "chat-model" {
		t.Errorf("ServedModel() = %q, want chat-model", got)
	}
	if got, want := cfg.GatewayModels(), []string{"chat-model", "slot-a", "slot-b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("GatewayModels() = %v, want %v", got, want)
	}
	cfg.CoderModel = "coder-model"
	if got := cfg.ServedModel(); got != "coder-model" {
		t.Errorf("ServedModel() with a coder = %q, want coder-model", got)
	}
	if got := cfg.GatewayModels()[0]; got != "coder-model" {
		t.Errorf("GatewayModels()[0] = %q, want the served coder", got)
	}
}

// TestGenerateGatewaySecret: 32 bytes of crypto/rand as 64 hex characters, never repeated.
func TestGenerateGatewaySecret(t *testing.T) {
	a, err := GenerateGatewaySecret()
	if err != nil {
		t.Fatalf("GenerateGatewaySecret: %v", err)
	}
	b, _ := GenerateGatewaySecret()
	if len(a) != 64 || a == b {
		t.Errorf("secret %q (len %d) must be 64 hex chars and differ from %q", a, len(a), b)
	}
}
