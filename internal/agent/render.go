package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
)

// render.go is the PURE, DETERMINISTIC crush.json renderer (AGENT-02). crush.json
// is a DERIVED artifact of config.toml — regenerated, never hand-edited as the
// authority (config-as-source-of-truth; drift is flagged in drift.go, never
// auto-corrected). It is emitted via stdlib encoding/json with a FIXED
// indent + trailing newline so byte-output is stable (Pitfall 4 — config-drift
// compare depends on render determinism).
//
// Seam discipline: the ONLY non-config literals here are the loopback inference
// URL and the villa- model-id prefix — NEITHER is a backend marker (no image
// tags, no ROCm0, no device args, no --jinja / sampling flags), so
// TestSeamGrepGate stays green. `villa code` launches against the ALREADY-served
// endpoint; this renderer does NOT render inference units.

const (
	// crushSchema is the verified v0.76.0 schema URL (frozen, 26-RESEARCH.md).
	crushSchema = "https://charm.land/crush.json"
	// providerKey is the single villa provider's object key.
	providerKey = "villa"
	// providerBaseURL is the FIXED loopback inference endpoint (Open-Q1 option ii):
	// the inference port is the constant serverPort=8080 (internal/inference), NOT a
	// config field. Loopback-only, consistent with. Not a backend marker.
	// Drift-guarded against inference.ServerPort() by
	// cmd/villa.TestCrushProviderPortMatchesInferenceServerPort (the agent seam forbids
	// importing inference here, so the coupling is asserted from the cmd/villa test tier).
	providerBaseURL = "http://127.0.0.1:8080/v1"
	// providerAPIKey is a dummy non-secret key, used ONLY by RenderSandbox: a
	// workspace task's Crush reaches villa-inferproxy (never villa-llama
	// directly), and the proxy OVERWRITES the Authorization header with the real
	// bearer on its own outbound leg regardless of what it is handed (GHSA-qxg9,
	// GHSA-gvp9, ADR-0011), so the in-sandbox value never needs to be real. The
	// HOST-side Render() (`villa code`) and claudeEnv() connect to villa-llama's
	// own loopback port directly and use cfg.InferenceSecret instead. MUST be
	// metachar-free (Pitfall 1).
	providerAPIKey = "local"
	// modelIDPrefix namespaces the rendered model id so it cannot collide with a
	// Catwalk built-in id (#2649 shadowing fix).
	modelIDPrefix = config.ModelIDPrefix
	// defaultContextWindow is the rendered context_window when cfg.CoderAgentCtx is
	// unset (a sane local default).
	defaultContextWindow = 32768
	// maxTokensDivisor derives default_max_tokens as a fraction of the context
	// window (a sane, deterministic ratio).
	maxTokensDivisor = 4
)

// allowedTools is the Phase-27 STRIDE restrictive allowlist rendered into
// permissions.allowed_tools (TOP-LEVEL permissions block, 26-RESEARCH:192-193): the
// three tools the readiness/verify `crush run` round-trip needs (view→edit→result), so
// the agent auto-accepts them without an interactive prompt and outbound tools stay off.
// PINNED against the v0.76.0 frozen schema (do NOT re-confirm at runtime).
var allowedTools = []string{"view", "edit", "write"}

// disabledTools is the Phase-27 STRIDE outbound-tool denylist rendered into
// options.disabled_tools (under the OPTIONS block, 26-RESEARCH:158/169): the agent's
// outbound tools are off by construction (defense-in-depth for).
// Disabling these does NOT harm the readiness loop, which needs only view/edit/write.
var disabledTools = []string{"fetch", "agentic_fetch", "download", "sourcegraph"}

// LSPProbe is a resolved host-PATH probe for one LSP server, produced by the live
// Deps.LookPath seam and consumed PURELY here. Found drives whether the lsp entry
// is rendered; a not-found probe yields a WARN and an omitted entry.
type LSPProbe struct {
	// Key is the lsp object key (the language/server name, e.g. "go").
	Key string
	// Command is the fixed-literal server command rendered into the entry (e.g.
	// "gopls"). MUST be metachar-free (Pitfall 1) — it is a known binary name.
	Command string
	// Found reports whether the server was present on PATH.
	Found bool
}

// crushConfig is the top-level rendered shape. Ordered struct fields give a stable
// field order (Pitfall 4). providers and lsp are maps in the schema; Go's
// encoding/json emits map keys sorted, and the golden pins the result.
type crushConfig struct {
	Schema    string                   `json:"$schema"`
	Options   crushOptions             `json:"options"`
	Providers map[string]crushProvider `json:"providers"`
	// Models is the explicit large/small role selection. Omitted by Render (the
	// host Crush picks its own default and persists it); set by RenderSandbox.
	Models map[string]crushModelRef `json:"models,omitempty"`
	LSP    map[string]crushLSPEntry `json:"lsp,omitempty"`
	// Permissions is rendered unconditionally from Phase 27 (the STRIDE pass): a
	// non-nil block carrying the restrictive allowed_tools so the readiness/verify
	// `crush run` completes without an interactive prompt (27-RESEARCH A3). It is no
	// longer omitempty — an omitted allowed_tools makes Crush prompt and blocks readiness.
	Permissions *crushPermissions `json:"permissions,omitempty"`
}

// crushOptions carries both kill switches plus the cloud-fallback /
// determinism strengtheners (Pitfall 2/5) and the Phase-27 STRIDE outbound-tool
// denylist (DisabledTools). disabled_tools is an OPTIONS field in the v0.76.0 frozen
// schema (26-RESEARCH:158/169) — NOT a top-level key.
type crushOptions struct {
	DisableMetrics            bool `json:"disable_metrics"`
	DisableProviderAutoUpdate bool `json:"disable_provider_auto_update"`
	DisableDefaultProviders   bool `json:"disable_default_providers"`
	AutoLSP                   bool `json:"auto_lsp"`
	// DisabledTools turns the agent's outbound tools OFF by construction (Phase-27
	// STRIDE /, defense-in-depth for): fetch / agentic_fetch / download
	// / sourcegraph. Rendered unconditionally — an omitted denylist leaves outbound
	// tools on (the STRIDE FAIL), so it is NEVER omitempty.
	DisabledTools []string `json:"disabled_tools"`
	// DisabledSkills hides skills by name (sandbox render only, #438). Crush
	// applies it to every discovered skill, builtin or on disk, so it cannot
	// replace the workspace refusal for project skills of any other name.
	DisabledSkills []string `json:"disabled_skills,omitempty"`
	// SkillsPaths names the directories Crush discovers skills in beyond its own
	// (sandbox render only, ADR-0051): the guest path of the staged, approved
	// skills. Omitted when a task has none, so that render is unchanged.
	SkillsPaths []string `json:"skills_paths,omitempty"`
	// RequestTimeout is Crush's idle bound on a request, in seconds (RequestTimeoutSeconds,
	// ADR-0044). Never omitempty: an omitted key is Crush's 60 s default, which a slow
	// prefill outlasts, and 0 would disable the bound.
	RequestTimeout int `json:"request_timeout"`
}

// crushModelRef selects one provider+model for a Crush model role. Rendered only
// by the workspace-task variant: `villa code` runs against a host Crush that
// resolves its own default, while a task's Crush starts on an empty tmpfs config
// dir every time and must be told outright.
type crushModelRef struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// crushProvider is the single villa openai-compat provider block.
type crushProvider struct {
	Name    string       `json:"name"`
	Type    string       `json:"type"`
	BaseURL string       `json:"base_url"`
	APIKey  string       `json:"api_key"`
	Models  []crushModel `json:"models"`
}

// crushModel mirrors the Catwalk v3 model that Crush v0.99+ reads and writes
// back (a v2 file is rewritten in place on first load; migrateLegacyModels is the
// read side of that move). Pricing is all 0 (local, no cost); id is villa-
// prefixed (#2649-safe).
type crushModel struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	ContextWindow    int               `json:"context_window"`
	DefaultMaxTokens int               `json:"default_max_tokens"`
	Pricing          crushPricing      `json:"pricing"`
	Capabilities     crushCapabilities `json:"capabilities"`
	Reasoning        crushReasoning    `json:"reasoning"`
}

// crushPricing is the v3 per-million-token price block, replacing the four
// cost_per_1m_* keys.
type crushPricing struct {
	Input       float64 `json:"input"`
	Output      float64 `json:"output"`
	CacheCreate float64 `json:"cache_create"`
	CacheHit    float64 `json:"cache_hit"`
}

// crushCapabilities replaces v2's supports_attachments with capabilities.vision.
type crushCapabilities struct {
	Vision bool `json:"vision"`
}

// crushReasoning replaces v2's can_reason; Thinking is "never" where v2 said
// false and "toggleable" where it said true. villa renders no effort levels.
type crushReasoning struct {
	Thinking string `json:"thinking"`
}

// thinkingNever is the v3 spelling of v2's can_reason=false, the only value villa renders.
const thinkingNever = "never"

// crushLSPEntry is a single detected-toolchain LSP entry. Only Command is
// rendered (a fixed literal); other fields are omitted (Crush defaults apply).
type crushLSPEntry struct {
	Command string `json:"command"`
}

// crushPermissions carries the Phase-27 STRIDE restrictive allowlist (Open-Q3): from
// Phase 27 it is rendered with allowed_tools = view/edit/write (the readiness loop's
// needs). allowed_tools is no longer omitempty — it renders unconditionally so the
// agent runs auto-accepting ONLY those three tools and never prompts (27-RESEARCH A3).
type crushPermissions struct {
	AllowedTools []string `json:"allowed_tools"`
}

// servedModelID derives the served model id from config (the source of truth,
// cfg.CoderModel when coding-mode coder is set, else cfg.Model. The
// rendered crush.json model id is this value, villa- prefixed, so it (a) cannot
// collide with a Catwalk built-in (#2649) and (b) tracks the model the unit
// advertises (llama.cpp's single-model leniency makes the request model id
// immaterial — Open-Q1 option ii). An empty base id still yields a non-empty,
// prefixed id so models[] is never empty (Pitfall 3).
func servedModelID(cfg config.VillaConfig) (id, base string) {
	base = cfg.ServedModel()
	return modelIDPrefix + base, base
}

// Render produces the DETERMINISTIC crush.json bytes from config plus the
// non-blocking LSP warnings. It is pure: same (cfg, probes) → byte-
// identical output (Pitfall 4). It never returns a blocking error for a missing
// LSP server — a missing server is a WARN, the entry is omitted.
func Render(cfg config.VillaConfig, probes []LSPProbe) ([]byte, []Warning, error) {
	id, base := servedModelID(cfg)

	ctxWindow := cfg.CoderAgentCtx
	if ctxWindow <= 0 {
		ctxWindow = defaultContextWindow
	}

	provider := crushProvider{
		Name:    "VillaStraylight (local)",
		Type:    "openai-compat", // D-08
		BaseURL: providerBaseURL, // loopback literal, not a backend marker
		// GHSA-qxg9 (ADR-0011): `villa code` connects to villa-llama's own
		// loopback port directly (bypassing villa-inferproxy), so it needs
		// the REAL bearer, not the RenderSandbox placeholder below — that
		// path goes through villa-inferproxy, which injects the real key
		// on its own outbound leg regardless of what it is handed.
		APIKey: cfg.InferenceSecret,
		Models: []crushModel{localModel(id, base, ctxWindow)}, // non-empty (Pitfall 3)
	}
	return assembleCrush(provider, nil, probes, ctxWindow)
}

// localModel is one catalog model as Crush sees it: villa-prefixed id, no cost, no vision,
// no reasoning levels.
func localModel(id, base string, ctxWindow int) crushModel {
	return crushModel{
		ID:               id,
		Name:             base + " (local)",
		ContextWindow:    ctxWindow,
		DefaultMaxTokens: ctxWindow / maxTokensDivisor,
		Reasoning:        crushReasoning{Thinking: thinkingNever},
		// pricing defaults to 0 (local, no cost); capabilities.vision to false.
	}
}

// assembleCrush is the host crush.json both renders share: the kill switches, the one villa
// provider, the detected-only LSP entries and the restrictive tool allowlist. selection is
// the optional models block (Render omits it, the host Crush picks its own default).
// timeoutCtx is the context window the request timeout is sized from.
func assembleCrush(provider crushProvider, selection map[string]crushModelRef, probes []LSPProbe, timeoutCtx int) ([]byte, []Warning, error) {
	lsp, warns := renderLSP(probes)

	cfgOut := crushConfig{
		Schema: crushSchema,
		Options: crushOptions{
			DisableMetrics:            true,          // D-07
			DisableProviderAutoUpdate: true,          // D-04/D-07
			DisableDefaultProviders:   true,          // Pitfall 2 — only the villa provider is usable
			AutoLSP:                   false,         // Pitfall 5 — the lsp block is authoritative
			DisabledTools:             disabledTools, // Phase-27 STRIDE — outbound tools off
			RequestTimeout:            RequestTimeoutSeconds(timeoutCtx),
		},
		Providers: map[string]crushProvider{providerKey: provider},
		Models:    selection,
		LSP:       lsp,
		// Phase-27 STRIDE pass (Open-Q3): render the restrictive allowlist so the
		// readiness/verify `crush run` auto-accepts view/edit/write without a prompt.
		Permissions: &crushPermissions{AllowedTools: allowedTools},
	}

	b, err := json.MarshalIndent(cfgOut, "", "  ")
	if err != nil {
		return nil, warns, fmt.Errorf("agent: marshal crush.json: %w", err)
	}
	// FIXED trailing newline so the byte-output (and golden) is stable.
	out := append(b, '\n')
	return out, warns, nil
}

// ResolveGatewayModel turns the id `villa code --model` was given into the catalog id the
// gateway routes, accepting it bare or with the villa- prefix. It refuses, with the ids that
// would have worked, a model the gateway does not route; and refuses before looking at any
// model a gateway that is off or has no bearer (ADR-0049). The ids are config's: the served
// model first, then each resident slot.
func ResolveGatewayModel(cfg config.VillaConfig, requested string) (string, error) {
	if !subsystem.GatewayOn(cfg) {
		return "", fmt.Errorf("--model routes through villa-gateway, which is off: run `villa install --gateway` first")
	}
	if cfg.GatewaySecret == "" {
		return "", fmt.Errorf("--model needs the gateway's bearer, but gateway_secret is empty: run `villa install --gateway` or `villa up` to generate it")
	}
	ids := cfg.GatewayModels()
	for _, id := range ids {
		if requested == id || requested == modelIDPrefix+id {
			if ctx, floor := servedCtx(cfg, id), CtxFloor(); ctx > 0 && ctx < floor {
				return "", fmt.Errorf("%s is served at ctx %d, below the %d tokens the agent needs (its first request alone can exceed 18,000); pick a model served at %d or more (`villa model resident ls` shows each ctx; the gateway routes: %s), or drop the slot with `villa model resident rm %s`",
					id, ctx, floor, floor, strings.Join(ids, ", "), id)
			}
			return id, nil
		}
	}
	return "", fmt.Errorf("the gateway does not route %q; it routes: %s", requested, strings.Join(ids, ", "))
}

// CtxFloor is the smallest context window a model must be served at to take the agent's
// work: the window villa tells Crush about when nothing larger is configured
// (defaultContextWindow). It is the one number the render already uses, not a second one,
// so a model below it contradicts what the rendered file claims.
func CtxFloor() int { return defaultContextWindow }

// servedCtx is the context the gateway serves id at: the served model's cfg.Ctx, or the
// resident slot's own. 0 is "unknown" (a slot with no ctx recorded), never a refusal.
func servedCtx(cfg config.VillaConfig, id string) int {
	if id == cfg.ServedModel() {
		if cfg.CoderModel != "" {
			return cfg.CoderAgentCtx
		}
		return cfg.Ctx
	}
	for _, r := range cfg.Resident {
		if r.Model == id {
			return r.Ctx
		}
	}
	return 0
}

// RenderGateway produces the crush.json `villa code --model` launches Crush with: the
// gateway as the one provider (its loopback /v1 and its own bearer, never the inference
// key), every model it routes as a model, and the requested one selected for both roles. It
// is a file of its own, written beside villa's config and read through CRUSH_GLOBAL_CONFIG,
// so the operator's own crush.json is never part of it. Pure and deterministic.
func RenderGateway(cfg config.VillaConfig, probes []LSPProbe, requested string) ([]byte, []Warning, error) {
	chosen, err := ResolveGatewayModel(cfg, requested)
	if err != nil {
		return nil, nil, err
	}
	servedCtx := cfg.CoderAgentCtx
	if servedCtx <= 0 {
		servedCtx = defaultContextWindow
	}
	models := []crushModel{localModel(modelIDPrefix+cfg.ServedModel(), cfg.ServedModel(), servedCtx)}
	widest := servedCtx
	for _, r := range cfg.Resident {
		ctxWindow := r.Ctx
		if ctxWindow <= 0 {
			ctxWindow = defaultContextWindow
		}
		widest = max(widest, ctxWindow)
		models = append(models, localModel(modelIDPrefix+r.Model, r.Model, ctxWindow))
	}
	provider := crushProvider{
		Name:    "VillaStraylight gateway (local)",
		Type:    "openai-compat",
		BaseURL: fmt.Sprintf("http://127.0.0.1:%d/v1", cfg.GatewayHostPort()),
		APIKey:  cfg.GatewaySecret,
		Models:  models,
	}
	ref := crushModelRef{Provider: providerKey, Model: modelIDPrefix + chosen}
	return assembleCrush(provider, map[string]crushModelRef{"large": ref, "small": ref}, probes, widest)
}

// renderLSP emits an lsp entry for each FOUND probe (a fixed-literal command, no
// $() — Pitfall 1) and a WARN-with-remediation for each not-found probe, OMITTING
// the entry (typed-Unknown degradation, never a BLOCK). Returns a nil map
// when no server is found so the omitempty `lsp` key disappears (still
// deterministic).
func renderLSP(probes []LSPProbe) (map[string]crushLSPEntry, []Warning) {
	var out map[string]crushLSPEntry
	var warns []Warning
	for _, pr := range probes {
		if pr.Found {
			if out == nil {
				out = map[string]crushLSPEntry{}
			}
			out[pr.Key] = crushLSPEntry{Command: pr.Command}
			continue
		}
		warns = append(warns, Warning{
			Code: "lsp_missing",
			Msg: fmt.Sprintf(
				"%s not found on PATH — code navigation degraded; install it to enable LSP (e.g. `go install golang.org/x/tools/gopls@latest` for gopls)",
				pr.Command,
			),
		})
	}
	return out, warns
}

// canonicalize re-marshals rendered crush.json bytes into a stable, semantic form
// for the config-drift compare (Pitfall 4): it unmarshals into a generic value and
// re-marshals so whitespace-only differences normalize away while semantic edits
// survive. Returns the input unchanged on a parse error (a non-JSON on-disk file
// is, semantically, a drift the byte path will catch). Used by drift.go.
//
// It also reads a Catwalk v2 model as the v3 one Crush rewrites it to
// (migrateLegacyModels), on BOTH sides of the compare, so DetectDrift,
// VillaOwnedDrift and doctor's finding all see it. Villa never writes the
// migrated form; this is the comparison path only.
func canonicalize(b []byte) []byte {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return bytes.TrimSpace(b)
	}
	migrateLegacyModels(v)
	out, err := json.Marshal(v)
	if err != nil {
		return bytes.TrimSpace(b)
	}
	return out
}

// sandboxDisabledSkills names the three skills Crush v0.101.0 embeds
// (internal/skills/builtin). A task needs none of them, and a skill is a
// procedure the model is told to follow (#438).
var sandboxDisabledSkills = []string{"crush-config", "crush-hooks", "jq"}

// sandboxDisabledTools is the workspace-task denylist (spec v1.11 3.3): the four
// the coding agent already disables, plus web_fetch and web_search, plus the four
// subagent tools Crush added in v0.100.0. A subagent runs in a child Crush session
// that the bridge, the approval table and the grounding audit's filetracker do not
// follow, so a task must not fork one (`villa code` keeps them). A task's
// network reaches llama-server and nothing else, so this render is defense in
// depth rather than the boundary — but a model that can SEE a web tool will try
// it, and a tool call that fails is a wasted turn the operator pays for.
var sandboxDisabledTools = []string{
	"fetch", "agentic_fetch", "download", "sourcegraph", "web_fetch", "web_search",
	"agent_dispatch", "agent_send", "agent_status", "agent_stop",
}

// RenderSandbox produces the crush.json a workspace task's in-sandbox Crush runs
// under. It is Render's sibling, not its caller: same struct types, three
// deliberate differences.
//
//   - The provider's base_url is baseURL, the sandbox-network address of the
//     inference server, resolved by the caller. This package holds no host or
//     port of its own.
//
//   - The six web-class tools and the four subagent tools are disabled
//     (sandboxDisabledTools says why), and no lsp block is rendered
//     (auto_lsp stays false): the office image ships no language servers, and
//     probing for them inside a microVM buys nothing.
//
//   - No permissions block. Render's allowed_tools exists so villa's own
//     readiness round-trip does not prompt; a workspace task is the opposite
//     case — every tool call MUST arrive as a permission request, because
//     villa's approval table is the thing answering it (spec 3.3).
//
//   - skillsPaths, when given, becomes options.skills_paths: the guest directories
//     holding the skills the operator approved (ADR-0051). With none the key is
//     absent and the document is what it was before the feature.
//
// Pure and deterministic: same (cfg, baseURL, skillsPaths) gives byte-identical output.
func RenderSandbox(cfg config.VillaConfig, baseURL string, skillsPaths ...string) ([]byte, error) {
	if baseURL == "" {
		return nil, fmt.Errorf("agent: RenderSandbox: no inference base URL")
	}

	id, base := servedModelID(cfg)
	ctxWindow := cfg.Ctx
	if ctxWindow <= 0 {
		ctxWindow = defaultContextWindow
	}

	cfgOut := crushConfig{
		Schema: crushSchema,
		Options: crushOptions{
			DisableMetrics:            true,
			DisableProviderAutoUpdate: true,
			DisableDefaultProviders:   true,
			AutoLSP:                   false,
			DisabledTools:             sandboxDisabledTools,
			DisabledSkills:            sandboxDisabledSkills,
			SkillsPaths:               skillsPaths,
			RequestTimeout:            RequestTimeoutSeconds(ctxWindow),
		},
		Providers: map[string]crushProvider{
			providerKey: {
				Name:    "VillaStraylight (workspace task)",
				Type:    "openai-compat",
				BaseURL: baseURL,
				APIKey:  providerAPIKey,
				Models: []crushModel{{
					ID:               id,
					Name:             base + " (local)",
					ContextWindow:    ctxWindow,
					DefaultMaxTokens: ctxWindow / maxTokensDivisor,
					Reasoning:        crushReasoning{Thinking: thinkingNever},
				}},
			},
		},
		Models: map[string]crushModelRef{
			"large": {Provider: providerKey, Model: id},
			"small": {Provider: providerKey, Model: id},
		},
	}

	b, err := json.MarshalIndent(cfgOut, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("agent: marshal sandbox crush.json: %w", err)
	}
	return append(b, '\n'), nil
}
