package stackapply

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
)

// gatewayCfg is a stack with the gateway on and no bearer yet, the state
// `villa install --gateway` or a hand edit of config.toml leaves behind.
func gatewayCfg() config.VillaConfig {
	return config.VillaConfig{
		Model: "chat", Quant: "q", Ctx: 8192, Backend: "rocm",
		Gateway:         true,
		InferenceSecret: "inference-secret",
	}
}

// gatewayDeps wires the host fake's seams plus the gateway env writer into a temp dir.
func (h *toolHost) gatewayDeps() (Deps, string) {
	dir := filepath.Join(h.t.TempDir(), "gateway")
	d := h.deps()
	d.WriteGatewayEnv = func(name, text string) error {
		h.calls = append(h.calls, "gateway-env:"+name)
		return orchestrate.WriteGatewayEnvFileTo(dir, name, text)
	}
	return d, dir
}

// TestHealGeneratesTheGatewaySecret: a gateway with no bearer gets one, distinct from the
// inference key, persisted in ONE save before anything renders, and gateway.env is
// written from it. An existing bearer is reused verbatim and saved again by nobody
// (ADR-0049, the tool-bearer discipline).
func TestHealGeneratesTheGatewaySecret(t *testing.T) {
	h := newToolHost(t)
	d, dir := h.gatewayDeps()
	got, err := heal(d, gatewayCfg())
	if err != nil {
		t.Fatalf("heal: %v", err)
	}
	if !hex64.MatchString(got.GatewaySecret) || got.GatewaySecret == got.InferenceSecret {
		t.Errorf("gateway_secret = %q, want a fresh 64-hex bearer that is not the inference key", got.GatewaySecret)
	}
	if n := countOf(h.calls, "save"); n != 1 || h.saved[0].GatewaySecret != got.GatewaySecret {
		t.Errorf("saves = %d (%v), want one carrying the new secret", n, h.calls)
	}
	body, err := os.ReadFile(filepath.Join(dir, "gateway.env"))
	if err != nil || string(body) != orchestrate.GatewayKeyEnv+"="+got.GatewaySecret+"\n" {
		t.Errorf("gateway.env = %q, %v", body, err)
	}

	again := gatewayCfg()
	again.GatewaySecret = strings.Repeat("a", 64)
	h2 := newToolHost(t)
	d2, _ := h2.gatewayDeps()
	got2, err := heal(d2, again)
	if err != nil || got2.GatewaySecret != again.GatewaySecret {
		t.Fatalf("heal rotated an existing bearer: %q, %v", got2.GatewaySecret, err)
	}
	if n := countOf(h2.calls, "save"); n != 0 {
		t.Errorf("an existing bearer was saved %d time(s), want none: %v", n, h2.calls)
	}
	if countOf(h2.calls, "gateway-env:gateway.env") != 1 {
		t.Errorf("gateway.env was not rewritten on a healthy apply: %v", h2.calls)
	}
}

// TestHealIsInertWhileTheGatewayIsOff: a gate-off apply generates no bearer, writes no
// file and needs no writer wired, so a host that never turned the gateway on is untouched.
func TestHealIsInertWhileTheGatewayIsOff(t *testing.T) {
	h := newToolHost(t)
	cfg := gatewayCfg()
	cfg.Gateway = false
	got, err := heal(h.deps(), cfg) // WriteGatewayEnv deliberately nil
	if err != nil {
		t.Fatalf("heal: %v", err)
	}
	if got.GatewaySecret != "" || countOf(h.calls, "save") != 0 {
		t.Errorf("gate off generated or saved something: %q, %v", got.GatewaySecret, h.calls)
	}
}

// TestHealRefusesAGatewayItCannotWrite: the gate on with no env writer wired, or a failing
// write, is an error before any unit is written, because a unit naming a missing
// EnvironmentFile= never starts.
func TestHealRefusesAGatewayItCannotWrite(t *testing.T) {
	h := newToolHost(t)
	cfg := gatewayCfg()
	cfg.GatewaySecret = strings.Repeat("b", 64)
	if _, err := heal(h.deps(), cfg); err == nil {
		t.Error("heal accepted a gateway with no env writer")
	}
	d, _ := h.gatewayDeps()
	d.WriteGatewayEnv = func(string, string) error { return errors.New("disk full") }
	if _, err := heal(d, cfg); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("heal swallowed a failed gateway env write: %v", err)
	}
}
