package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// gateway_test.go covers `villa code --model <id>` (#462, ADR-0049). The choice recorded
// with it: --model renders the gateway as the provider into a crush.json of its OWN,
// never into the operator's global one, so an operator-edited ~/.config/crush/crush.json
// is neither read nor written, and the gateway file follows ADR-0019: villa rewrites only
// the values it alone derives from config, with a .bak, and reports any other edit as
// drift without writing.

func gatewayTestConfig() config.VillaConfig {
	cfg := renderTestConfig()
	cfg.Gateway = true
	cfg.GatewaySecret = "test-gateway-secret"
	cfg.Resident = []config.ResidentModel{{Model: "gemma-3-12b", Quant: "Q4", Ctx: 32768, Port: 8081}}
	return cfg
}

func parseDoc(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	return v
}

func villaProvider(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	p, _ := doc["providers"].(map[string]any)
	v, _ := p["villa"].(map[string]any)
	if v == nil {
		t.Fatalf("no providers.villa in %v", doc)
	}
	return v
}

// TestRenderGatewayPointsCrushAtTheGateway: the one provider is the gateway's loopback
// /v1 with the gateway's bearer, never the inference key, and its models are the served
// one then each resident slot, each at its own context window, with the chosen one
// selected for both roles.
func TestRenderGatewayPointsCrushAtTheGateway(t *testing.T) {
	cfg := gatewayTestConfig()
	b, _, err := RenderGateway(cfg, renderTestProbes(), "gemma-3-12b")
	if err != nil {
		t.Fatalf("RenderGateway: %v", err)
	}
	if strings.Contains(string(b), cfg.InferenceSecret) {
		t.Errorf("the gateway render carries the inference key:\n%s", b)
	}
	doc := parseDoc(t, b)
	p := villaProvider(t, doc)
	if p["base_url"] != "http://127.0.0.1:8079/v1" || p["api_key"] != "test-gateway-secret" {
		t.Errorf("provider = %v, want the gateway URL and its own bearer", p)
	}
	var ids []string
	windows := map[string]float64{}
	for _, m := range p["models"].([]any) {
		m := m.(map[string]any)
		ids = append(ids, m["id"].(string))
		windows[m["id"].(string)] = m["context_window"].(float64)
	}
	if want := []string{"villa-qwen3-coder-30b-a3b", "villa-gemma-3-12b"}; !slices.Equal(ids, want) {
		t.Errorf("model ids = %v, want %v (the served coder, then the slot)", ids, want)
	}
	if windows["villa-qwen3-coder-30b-a3b"] != 65536 || windows["villa-gemma-3-12b"] != 32768 {
		t.Errorf("context windows = %v", windows)
	}
	sel := doc["models"].(map[string]any)
	for _, role := range []string{"large", "small"} {
		ref := sel[role].(map[string]any)
		if ref["provider"] != "villa" || ref["model"] != "villa-gemma-3-12b" {
			t.Errorf("models.%s = %v, want the chosen model", role, ref)
		}
	}
	opts := doc["options"].(map[string]any)
	if opts["disable_metrics"] != true || opts["disable_provider_auto_update"] != true || opts["disable_default_providers"] != true {
		t.Errorf("the kill switches are not all on: %v", opts)
	}
	if opts["request_timeout"].(float64) != float64(RequestTimeoutSeconds(65536)) {
		t.Errorf("request_timeout = %v, want the largest window's bound", opts["request_timeout"])
	}

	cfg.GatewayPort = 8123
	b, _, _ = RenderGateway(cfg, renderTestProbes(), "gemma-3-12b")
	if got := villaProvider(t, parseDoc(t, b))["base_url"]; got != "http://127.0.0.1:8123/v1" {
		t.Errorf("base_url with gateway_port = %v", got)
	}
}

// TestRenderGatewayGolden freezes the file and shows it is byte-deterministic, which the
// drift compare depends on.
func TestRenderGatewayGolden(t *testing.T) {
	got, _, err := RenderGateway(gatewayTestConfig(), renderTestProbes(), "qwen3-coder-30b-a3b")
	if err != nil {
		t.Fatalf("RenderGateway: %v", err)
	}
	again, _, _ := RenderGateway(gatewayTestConfig(), renderTestProbes(), "qwen3-coder-30b-a3b")
	if string(got) != string(again) {
		t.Fatal("RenderGateway is not byte-deterministic")
	}
	golden := filepath.Join("testdata", "crush-gateway.json.golden")
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run with -update to create): %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("gateway crush.json != golden\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

// TestResolveGatewayModel: the id is the catalog id in either spelling, and everything
// else is refused with the ids that would have worked, so the typo is fixed from the
// message. A gateway that is off, or has no bearer, refuses before any model is looked at.
func TestResolveGatewayModel(t *testing.T) {
	cfg := gatewayTestConfig()
	for _, in := range []string{"gemma-3-12b", "villa-gemma-3-12b"} {
		if got, err := ResolveGatewayModel(cfg, in); err != nil || got != "gemma-3-12b" {
			t.Errorf("ResolveGatewayModel(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "nope", "villa-villa-gemma-3-12b", "qwen3-30b"} { // the chat model is not served in coding mode
		_, err := ResolveGatewayModel(cfg, in)
		if err == nil || !strings.Contains(err.Error(), "qwen3-coder-30b-a3b") || !strings.Contains(err.Error(), "gemma-3-12b") {
			t.Errorf("ResolveGatewayModel(%q) err = %v, want a refusal listing the ids", in, err)
		}
	}
	off := cfg
	off.Gateway = false
	if _, err := ResolveGatewayModel(off, "gemma-3-12b"); err == nil || !strings.Contains(err.Error(), "villa install --gateway") {
		t.Errorf("gateway off: err = %v, want the install remedy", err)
	}
	noKey := cfg
	noKey.GatewaySecret = ""
	if _, err := ResolveGatewayModel(noKey, "gemma-3-12b"); err == nil || !strings.Contains(err.Error(), "gateway_secret") {
		t.Errorf("no bearer: err = %v", err)
	}
}

// TestResolveGatewayModelRefusesACtxBelowTheAgentFloor: a slot whose served ctx cannot hold
// the agent's first request is refused before launch, naming the model, its ctx, the floor
// and the way out (measured: Crush's first request was 18,408 tokens against a slot at
// 8192, and the slot answered 400). The floor is the window villa tells Crush about
// (CtxFloor); a ctx villa does not know (0) is typed-unknown and never refused.
func TestResolveGatewayModelRefusesACtxBelowTheAgentFloor(t *testing.T) {
	cfg := gatewayTestConfig()
	cfg.Resident = append(cfg.Resident, config.ResidentModel{Model: "qwen3.5-2b", Quant: "Q8_0", Ctx: 8192, Port: 8082})
	_, err := ResolveGatewayModel(cfg, "qwen3.5-2b")
	if err == nil {
		t.Fatal("a slot at ctx 8192 was accepted; want a refusal")
	}
	for _, want := range []string{"qwen3.5-2b", "8192", "32768", "villa model resident ls"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not name %q", err, want)
		}
	}
	if _, err := ResolveGatewayModel(cfg, "villa-qwen3.5-2b"); err == nil {
		t.Error("the villa- spelling slipped past the floor")
	}
	// At the floor, and with an unknown ctx, the model is accepted.
	cfg.Resident[1].Ctx = CtxFloor()
	if _, err := ResolveGatewayModel(cfg, "qwen3.5-2b"); err != nil {
		t.Errorf("a slot at the floor was refused: %v", err)
	}
	cfg.Resident[1].Ctx = 0
	if _, err := ResolveGatewayModel(cfg, "qwen3.5-2b"); err != nil {
		t.Errorf("an unknown ctx was refused: %v", err)
	}
	// The served model is held to the same floor.
	cfg.CoderModel, cfg.Ctx = "", 8192
	if _, err := ResolveGatewayModel(cfg, cfg.ServedModel()); err == nil {
		t.Error("a served model at ctx 8192 was accepted")
	}
}

// gatewayRunHarness drives Run with Model set over an in-memory gateway crush.json.
type gatewayRunHarness struct {
	onDisk   []byte
	present  bool
	writes   [][]byte
	backups  [][]byte
	launches int
	cfg      config.VillaConfig
	model    string
}

func (h *gatewayRunHarness) run() Result {
	return Run(Deps{
		Model:      h.model,
		LoadConfig: func() (config.VillaConfig, error) { return h.cfg, nil },
		LookPath: func(bin string) (string, bool) {
			return "", bin == "gopls" // matches renderTestProbes: gopls found, the rest missing
		},
		HashBinary:   func() (string, bool, error) { return pinnedBinarySHA(), true, nil },
		ReadConfig:   func() ([]byte, bool, error) { return h.onDisk, h.present, nil },
		WriteConfig:  func(b []byte) error { h.writes = append(h.writes, b); return nil },
		BackupConfig: func(b []byte) error { h.backups = append(h.backups, b); return nil },
		Launch:       func([]string) error { h.launches++; return nil },
	})
}

func newGatewayHarness(t *testing.T) *gatewayRunHarness {
	t.Helper()
	return &gatewayRunHarness{cfg: gatewayTestConfig(), model: "gemma-3-12b"}
}

// gatewayReference is what Run renders for the harness config, with every probe missing
// but gopls (the harness's LookPath), so a test can hand it back as the on-disk file.
func gatewayReference(t *testing.T, cfg config.VillaConfig, model string) []byte {
	t.Helper()
	probes := make([]LSPProbe, 0, len(KnownLSPServers))
	for _, s := range KnownLSPServers {
		probes = append(probes, LSPProbe{Key: s.Key, Command: s.Command, Found: s.Command == "gopls"})
	}
	b, _, err := RenderGateway(cfg, probes, model)
	if err != nil {
		t.Fatalf("RenderGateway: %v", err)
	}
	return b
}

// TestRunWithModelRendersTheGatewayFileOnFirstRun: with no gateway crush.json yet, Run
// writes the gateway render once and launches, exactly as the first run of plain `villa code`.
func TestRunWithModelRendersTheGatewayFileOnFirstRun(t *testing.T) {
	h := newGatewayHarness(t)
	res := h.run()
	if !res.ReadyToLaunch || res.Err != nil || !res.ConfigAbsent {
		t.Fatalf("result = %+v, want a first-run launch", res)
	}
	if len(h.writes) != 1 || string(h.writes[0]) != string(gatewayReference(t, h.cfg, "gemma-3-12b")) || len(h.backups) != 0 {
		t.Errorf("writes %d backups %d, want one write of the gateway render", len(h.writes), len(h.backups))
	}
}

// TestRunWithModelLeavesACleanFileAlone: an on-disk file that already matches writes nothing.
func TestRunWithModelLeavesACleanFileAlone(t *testing.T) {
	h := newGatewayHarness(t)
	h.onDisk, h.present = gatewayReference(t, h.cfg, "gemma-3-12b"), true
	res := h.run()
	if !res.ReadyToLaunch || len(h.writes) != 0 || len(h.backups) != 0 {
		t.Errorf("result %+v writes %d backups %d, want a silent launch", res, len(h.writes), len(h.backups))
	}
}

// TestRunWithModelNeverWritesOverAnOperatorEdit is the ADR-0019 choice for --model: an edit
// to anything villa does not derive from config (here a re-enabled outbound tool) is
// reported as drift, nothing is backed up or written, and nothing launches.
func TestRunWithModelNeverWritesOverAnOperatorEdit(t *testing.T) {
	h := newGatewayHarness(t)
	h.present = true
	h.onDisk = editDoc(t, gatewayReference(t, h.cfg, "gemma-3-12b"), func(v map[string]any) {
		v["options"].(map[string]any)["disabled_tools"] = []any{}
	})
	res := h.run()
	if !res.ConfigDrift || res.ReadyToLaunch || len(h.writes) != 0 || len(h.backups) != 0 || h.launches != 0 {
		t.Errorf("result %+v writes %d backups %d launches %d, want drift reported and nothing written", res, len(h.writes), len(h.backups), h.launches)
	}
}

// TestRunWithModelHealsOnlyWhatVillaDerives: a resident add or remove changes the model
// list, a model choice changes the selection, a port change the URL: the operator edited
// none of them, so villa rewrites the file after keeping a .bak. An operator edit beside
// a stale value is still the operator's.
func TestRunWithModelHealsOnlyWhatVillaDerives(t *testing.T) {
	h := newGatewayHarness(t)
	h.present = true
	h.onDisk = gatewayReference(t, config.VillaConfig{
		Model: h.cfg.Model, CoderModel: h.cfg.CoderModel, CoderAgentCtx: h.cfg.CoderAgentCtx,
		Gateway: true, GatewaySecret: "an-older-secret", GatewayPort: 8123,
	}, "qwen3-coder-30b-a3b") // no slot, another model chosen, another port and key
	stale := h.onDisk
	res := h.run()
	if !res.ReadyToLaunch || res.ConfigDrift {
		t.Fatalf("result = %+v, want a healed launch", res)
	}
	if len(h.backups) != 1 || string(h.backups[0]) != string(stale) || len(h.writes) != 1 {
		t.Fatalf("backups %d writes %d, want the stale file kept then one write", len(h.backups), len(h.writes))
	}
	if !slices.ContainsFunc(res.Warnings, func(w Warning) bool { return w.Code == "config_key_healed" }) {
		t.Errorf("warnings = %v, want the heal named", res.Warnings)
	}
	// The warning names what VillaOwnedGatewayDrift covers for this file, and not the
	// inference key, which the gateway file never holds.
	for _, w := range res.Warnings {
		if w.Code != "config_key_healed" {
			continue
		}
		for _, want := range []string{"gateway bearer", "gateway URL", "model list", "model selection", "request_timeout"} {
			if !strings.Contains(w.Msg, want) {
				t.Errorf("heal warning %q does not name %q", w.Msg, want)
			}
		}
		if strings.Contains(w.Msg, "inference key") {
			t.Errorf("heal warning %q names the inference key, which this file never holds", w.Msg)
		}
	}

	edited := newGatewayHarness(t)
	edited.present = true
	edited.onDisk = editDoc(t, stale, func(v map[string]any) { v["options"].(map[string]any)["disabled_tools"] = []any{} })
	if res := edited.run(); !res.ConfigDrift || len(edited.writes) != 0 {
		t.Errorf("an operator edit beside stale values was written over: %+v writes %d", res, len(edited.writes))
	}
}

// TestRunWithModelRefusesWhatItCannotRender: a model the gateway does not route, a
// gateway that is off and a missing bearer are refusals with their remedy, before the
// binary or the file on disk is touched and with nothing written or launched.
func TestRunWithModelRefusesWhatItCannotRender(t *testing.T) {
	for name, mutate := range map[string]func(*gatewayRunHarness){
		"unknown model": func(h *gatewayRunHarness) { h.model = "nope" },
		"gateway off":   func(h *gatewayRunHarness) { h.cfg.Gateway = false },
		"no bearer":     func(h *gatewayRunHarness) { h.cfg.GatewaySecret = "" },
	} {
		h := newGatewayHarness(t)
		mutate(h)
		res := h.run()
		if !res.ModelRefused || res.Reason == "" || res.ReadyToLaunch || len(h.writes) != 0 || len(h.backups) != 0 {
			t.Errorf("%s: result %+v writes %d backups %d, want a refusal", name, res, len(h.writes), len(h.backups))
		}
	}
}

// TestVillaOwnedGatewayDriftIsNarrow: the wider owned set is for the gateway file alone.
// Plain `villa code`'s crush.json keeps the two values it always healed, so a model-list
// difference there is still an operator edit (AGENT-04).
func TestVillaOwnedGatewayDriftIsNarrow(t *testing.T) {
	cfg := gatewayTestConfig()
	rendered := gatewayReference(t, cfg, "gemma-3-12b")
	noSlot := cfg
	noSlot.Resident = nil
	stale := gatewayReference(t, noSlot, "qwen3-coder-30b-a3b")
	if !VillaOwnedGatewayDrift(stale, rendered) {
		t.Error("a stale model list and selection is villa-derived drift in the gateway file")
	}
	if VillaOwnedDrift(stale, rendered) {
		t.Error("the plain crush.json heal widened to the model list")
	}
	if VillaOwnedGatewayDrift(editDoc(t, stale, func(v map[string]any) { v["$schema"] = "x" }), rendered) {
		t.Error("an edit to a key villa does not derive was treated as villa-owned")
	}
	if VillaOwnedGatewayDrift([]byte("not json"), rendered) || VillaOwnedGatewayDrift(rendered, rendered) {
		t.Error("unparseable or identical bytes are not drift to heal")
	}
}
