// Package agent is the pure, Deps-injected core for VillaStraylight's strictly-
// local terminal coding agent (Crush v0.101.0): the agent-delivery spine behind
// the `villa code` launcher verb. It owns four pure concerns:
//
//   - policy.go : the go:embed Crush pin policy (version + per-platform asset +
//     tarball/binary SHA-256 + URL template) and the pure VerifyTarball install
//     gate (AGENT-01).
//   - render.go : Render(cfg, probes) → a DETERMINISTIC crush.json derived from
//     config.toml (both kill switches, exactly one loopback openai-compat
//     provider, a villa- prefixed non-empty models[], detected-only LSP entries)
//     (AGENT-02..).
//   - version.go: a verbatim clone of preflight's dotted-version comparator.
//   - drift.go  : DetectDrift(in) → a report-only DriftReport (binary + config
//     drift, plus the config-absent first-run signal). villa never overwrites the
//     operator's edits (AGENT-04); the one config drift a caller heals is a stale
//     inference key and request_timeout, villa's own values (VillaOwnedDrift,
//     ADR-0019, ADR-0044).
//
// Seam discipline (CLAUDE.md / TestSeamGrepGate, which walks internal/):
// internal/agent imports NEITHER internal/inference NOR internal/detect, and it
// holds NO backend marker tokens (image tags, ROCm0, HSA_OVERRIDE…,
// device args, --jinja / sampling flags). The ONLY non-config literals the core
// may carry are the loopback inference URL (http://127.0.0.1:8080/v1) and the
// villa- model-id prefix — neither is a backend marker. Backend literals live
// behind internal/inference + internal/orchestrate (Phase 25), and `villa code`
// launches the agent against the ALREADY-served endpoint; it renders no units.
//
// Pure-core + injected-seam (clones internal/codingmode's Deps/Result ergonomics,
// NOT its transactional state machine — Phase 26 has no capture/prove/rollback):
// every host-touching action is an injected func field on Deps so the whole flow
// is driven from agent_test.go without a live host. The live wiring is a
// liveAgentDeps() closure in cmd/villa (Plan 02). The cores return typed values
// (Result / DriftReport / render bytes), NEVER os.Exit, NEVER print.
package agent

import (
	"fmt"
	"os"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
)

// osEnviron is the inherited-environment source for lockdownEnv, a package var seam
// so agent_test.go can assert the lockdown vars are APPENDED to (not replacing) the
// process env without depending on the live os.Environ. Defaults to os.Environ.
var osEnviron = os.Environ

// lockdown env vars: the belt-and-braces telemetry/autoupdate kill switches
// set in the launch env BEFORE exec, redundant with the config kill switches (Plan
// 01 render). They are CONSTANT literals — no user-controlled string is interpolated
// DO_NOT_TRACK is the cross-tool privacy convention; the two CRUSH_*
// vars disable Crush's metrics + provider auto-update at the process level.
const (
	envCrushDisableMetrics    = "CRUSH_DISABLE_METRICS=1"
	envDoNotTrack             = "DO_NOT_TRACK=1"
	envCrushDisableAutoUpdate = "CRUSH_DISABLE_PROVIDER_AUTO_UPDATE=1"
)

// targetPlatformKey is the policy.Assets key for the supported install target. Phase
// 26 targets linux/amd64 (Fedora/Strix Halo); the policy table is structured to allow
// a future darwin/arm64 without a code change here. Kept as a fixed constant (NOT a
// compile-time platform branch) so cmd/villa/code.go and this core stay seam-clean
// the seam gate forbids a platform branch outside the inference seam.
const targetPlatformKey = "linux/amd64"

// KnownLSPServers is the fixed probe list and the SINGLE source of truth for
// the set of LSP servers villa probes and renders an lsp entry for WHEN found on PATH.
// Each pair is {crush.json lsp key, server command}. A missing server is a WARN +
// omitted entry, never a BLOCK (renderLSP / Render owns that degradation).
//
// Exported so the install/doctor live probe seam (cmd/villa liveLSPProbes) consumes the
// SAME list — the launcher (villa code) and the install render MUST agree by
// construction, or every install would render a crush.json that villa code then refuses
// as ConfigDrift (is report-only; it assumes the install path is authoritative).
// The python entry is pyright-langserver (the LSP entry point), NOT pyright (the
// standalone CLI type-checker — a different binary the Pyright distribution also ships).
var KnownLSPServers = []struct{ Key, Command string }{
	{"go", "gopls"},
	{"python", "pyright-langserver"},
	{"rust", "rust-analyzer"},
	{"typescript", "typescript-language-server"},
}

// Run is the orchestration for `villa code` (AGENT-03/AGENT-04 live half). It mirrors
// codingmode.Run's load-then-guard-then-act SHAPE but carries NO transactional
// capture/prove/rollback: `villa code` only reads host state, optionally renders a
// first-run config when ABSENT, and reports ready-to-launch. It composes the Plan-01
// pure cores (Render + DetectDrift) and the injected Deps host seams, returning a typed
// Result — it NEVER os.Exit, NEVER prints, and NEVER execs (the cobra caller maps Result
// → exit + messages, prints Warnings, THEN performs the single d.Launch).
//
// Ordering (each step helper returns stop=true to end Run with res as it stands):
//  1. LoadConfig (source of truth) — on error, a non-refusal Err Result.
//     [prepareReference, steps 1-3]
//  2. Probe LSP servers via LookPath (references only, never installs).
//  3. Render(cfg, probes) → the reference bytes (BOTH the drift-compare target AND
//     the first-run write payload) + LSP warnings.
//  4. HashBinary + ReadConfig → DetectDrift. [readDrift]
//  5. BinaryAbsent → graceful remediation, return WITHOUT writing or launching.
//     [resolveDrift, steps 5-7]
//  6. Settle the config (settleConfig). ConfigAbsent (first-run) →
//     WriteConfig(reference) then PROCEED to launch (NOT drift). ConfigVillaOwned →
//     BackupConfig(onDisk), WriteConfig(reference), a warning, then PROCEED
//     (ADR-0019, ADR-0044: the key and request_timeout are villa's own values, the operator edited nothing). These
//     are the ONLY write paths.
//  7. BinaryDrift || any other ConfigDrift (present-but-differs) → surface +
//     remediation, return WITHOUT launching, WITHOUT writing: villa never overwrites
//     the operator's edits (AGENT-04, narrowed by ADR-0019).
//     BinaryDriftUnknown (unpinned sentinel) → carry a WARN, do NOT block (Pitfall 6).
//  8. Clean / first-run-rendered → build the lockdown env into res.LaunchEnv and
//     set res.ReadyToLaunch. The caller prints Warnings then performs the SINGLE
//     d.Launch — so a coding-mode-OFF WARN (caller surfaces it; this core NEVER mutates
//     the toggle) is shown BEFORE the exec replaces the process. [readyToLaunch]
func Run(d Deps) Result {
	var res Result
	cfg, reference, stop := prepareReference(d, &res)
	if stop {
		return res
	}
	report, onDisk, stop := readDrift(d, reference, &res)
	if stop {
		return res
	}
	if stop := resolveDrift(d, report, onDisk, reference, &res); stop {
		return res
	}
	readyToLaunch(cfg, d.Offline, &res)
	return res
}

// prepareReference runs steps 1-3: it loads the config (the source of truth feeding
// Render), probes the LSP servers (references only, never installs) and freshly
// renders the reference — BOTH the drift-compare target AND the bytes written on the
// first-run config-absent path — appending the LSP warnings to res.
func prepareReference(d Deps, res *Result) (cfg config.VillaConfig, reference []byte, stop bool) {
	cfg, err := d.LoadConfig()
	if err != nil {
		res.Err = fmt.Errorf("agent: load config: %w", err)
		res.Reason = "could not load villa config — fix config.toml and retry"
		return cfg, nil, true
	}

	probes := make([]LSPProbe, 0, len(KnownLSPServers))
	for _, srv := range KnownLSPServers {
		_, found := d.LookPath(srv.Command)
		probes = append(probes, LSPProbe{Key: srv.Key, Command: srv.Command, Found: found})
	}

	var warns []Warning
	if d.Model != "" {
		chosen, rerr := ResolveGatewayModel(cfg, d.Model)
		if rerr != nil {
			res.ModelRefused = true
			res.Reason = rerr.Error()
			return cfg, nil, true
		}
		reference, warns, err = RenderGateway(cfg, probes, chosen)
	} else {
		reference, warns, err = Render(cfg, probes)
	}
	if err != nil {
		res.Err = fmt.Errorf("agent: render crush.json: %w", err)
		res.Reason = "could not render the Crush config from your config.toml"
		return cfg, nil, true
	}
	res.Warnings = append(res.Warnings, warns...)
	return cfg, reference, false
}

// readDrift runs step 4: it probes the installed binary and the on-disk config, then
// detects drift (report-only). It returns the on-disk bytes for the config settle.
func readDrift(d Deps, reference []byte, res *Result) (report DriftReport, onDisk []byte, stop bool) {
	binSHA, binPresent, err := d.HashBinary()
	if err != nil {
		res.Err = fmt.Errorf("agent: hash villa-owned Crush binary: %w", err)
		res.Reason = "could not read the villa-owned Crush binary"
		return report, nil, true
	}
	onDisk, configPresent, err := d.ReadConfig()
	if err != nil {
		res.Err = fmt.Errorf("agent: read on-disk crush.json: %w", err)
		res.Reason = "could not read the on-disk crush.json"
		return report, nil, true
	}
	report = DetectDrift(DriftInput{
		BinaryPresent:   binPresent,
		InstalledBinSHA: binSHA,
		PolicyBinSHA:    pinnedBinarySHA(),
		ConfigPresent:   configPresent,
		OnDiskConfig:    onDisk,
		RenderedConfig:  reference,
		Gateway:         d.Model != "",
	})
	return report, onDisk, false
}

// pinnedBinarySHA is the compiled-in policy's binary SHA-256 for the supported
// install target, or "" when the policy carries no asset for it.
func pinnedBinarySHA() string {
	asset, ok := loadCrushPolicy().Assets[targetPlatformKey]
	if !ok {
		return ""
	}
	return asset.BinarySHA256
}

// resolveDrift runs steps 5-7 over the drift report: refuse an absent or drifted
// binary (never writing, never launching), carry a WARN for an unpinned one, then
// settle the on-disk config.
func resolveDrift(d Deps, report DriftReport, onDisk, reference []byte, res *Result) (stop bool) {
	// (5) BinaryAbsent → graceful Phase-27 install remediation; never crash, never
	// write, never launch.
	if report.BinaryAbsent {
		res.BinaryAbsent = true
		res.Reason = report.Reason
		return true
	}

	// (7a) Present-but-differs binary drift → surface + remediation, never auto-correct
	// A BinaryDriftUnknown sentinel is NOT a block — it carries a WARN below.
	if report.BinaryDrift {
		res.BinaryDrift = true
		res.Reason = report.Reason
		return true
	}
	if report.BinaryDriftUnknown {
		res.Warnings = append(res.Warnings, Warning{
			Code: "binary_drift_unknown",
			Msg:  report.Reason,
		})
	}

	// (6/7b) Settle the on-disk config: refuse an operator's drift, heal a villa-owned
	// drift, render a first-run config.
	return settleConfig(d, report, onDisk, reference, res)
}

// readyToLaunch runs step 8, the clean / first-run-rendered path. Coding-mode-OFF is a
// WARN, never a mutation (this core holds no toggle write). The caller surfaces it;
// the launch still proceeds.
//
// The lockdown env is built in the pure core (unit-testable) and handed back as
// ReadyToLaunch — the caller prints Warnings, THEN performs the single
// d.Launch(LaunchEnv) exec (the single launch point). The core does NOT exec here:
// doing so replaces the process before the command tier can surface the
// coding-mode-off / first-run-rendered / lsp-missing Warnings, and cores never print
// or exec (architecture invariant). On a normal exec the caller's d.Launch never
// returns; a returned error there is a launch failure it maps.
func readyToLaunch(cfg config.VillaConfig, offline bool, res *Result) {
	if !subsystem.CodingModeOn(cfg) {
		res.Warnings = append(res.Warnings, Warning{
			Code: "coding_mode_off",
			Msg:  "coding mode is OFF — the running stack may not be serving the coder model; run `villa coding-mode enter` to flip it. Launching against the current endpoint anyway.",
		})
	}
	res.LaunchEnv = withOffline(lockdownEnv(), offline)
	res.ReadyToLaunch = true
}

// settleConfig acts on the config half of the drift report and reports whether Run
// must stop and return res as it stands. The villa-owned case is checked before the
// general drift it is a subset of; an operator's drift is refused and never
// written (AGENT-04, narrowed by ADR-0019).
func settleConfig(d Deps, report DriftReport, onDisk, reference []byte, res *Result) (stop bool) {
	switch {
	case report.ConfigVillaOwned:
		return healConfig(d, onDisk, reference, res)
	case report.ConfigDrift:
		res.ConfigDrift = true
		res.Reason = report.Reason
		return true
	case report.ConfigAbsent:
		return writeFirstRunConfig(d, reference, res)
	}
	return false
}

// healConfig rewrites a crush.json whose only drift is villa's own values, its
// inference key and request_timeout (ADR-0019, ADR-0044): the on-disk bytes go to the backup first, so a failed backup writes
// nothing over the file and a completed heal can be undone by hand.
func healConfig(d Deps, onDisk, reference []byte, res *Result) (stop bool) {
	if err := d.BackupConfig(onDisk); err != nil {
		res.Err = fmt.Errorf("agent: back up crush.json before healing it: %w", err)
		res.Reason = "could not back up crush.json, so its stale villa-written values were left in place"
		return true
	}
	if err := d.WriteConfig(reference); err != nil {
		res.Err = fmt.Errorf("agent: write healed crush.json: %w", err)
		res.Reason = "could not write the healed crush.json (the old file is in crush.json.bak)"
		return true
	}
	msg := "rewrote the stale inference key or request_timeout in crush.json (nothing else differed); the previous file is kept as crush.json.bak beside it"
	if d.Model != "" {
		msg = "rewrote the values villa derives from config.toml in the gateway's crush.json (the gateway bearer, request_timeout, the gateway URL, the model list and the model selection; nothing else differed); the previous file is kept as crush.json.bak beside it"
	}
	res.Warnings = append(res.Warnings, Warning{Code: "config_key_healed", Msg: msg})
	return false
}

// writeFirstRunConfig is the FIRST-RUN config-absent render (NOT drift): write the
// freshly-rendered reference, then let Run PROCEED to launch.
func writeFirstRunConfig(d Deps, reference []byte, res *Result) (stop bool) {
	if err := d.WriteConfig(reference); err != nil {
		res.Err = fmt.Errorf("agent: write first-run crush.json: %w", err)
		res.Reason = "could not write the first-run crush.json"
		return true
	}
	res.ConfigAbsent = true
	res.Warnings = append(res.Warnings, Warning{
		Code: "config_rendered",
		Msg:  "rendered a fresh crush.json from your config.toml (first run)",
	})
	return false
}

// lockdownEnv builds the belt-and-braces launch env: the three constant
// telemetry/autoupdate kill switches APPENDED to the inherited process env so Crush
// still sees PATH/HOME/etc. The values are constant literals — nothing user-controlled
// is interpolated. Extracted from Run so it is independently unit-testable.
func lockdownEnv() []string {
	base := osEnviron()
	return append(base,
		envCrushDisableMetrics,
		envDoNotTrack,
		envCrushDisableAutoUpdate,
	)
}

// Warning is a non-blocking, surfaced-with-remediation signal (typed-Unknown
// degradation → WARN, never BLOCK). The primary producer is the LSP render: a
// toolchain server missing from PATH yields a Warning, never an error.
type Warning struct {
	// Code is a stable machine token (e.g. "lsp_missing", "coding_mode_off").
	Code string
	// Msg is the human-readable WARN line carrying an actionable install/remediation hint.
	Msg string
}

// Deps is the injectable seam set for the agent flow. Every host-touching action
// is a func field so agent_test.go drives the flow without a live host; the live
// wiring (liveAgentDeps) lives in cmd/villa (Plan 02). It clones the
// codingmode.Deps shape (func-field-per-host-effect), not its state machine.
//
// Run() — the orchestration that consumes these — lands with the live wiring in
// Plan 02. Plan 01 defines ONLY the types so Plan 02 has the contract.
type Deps struct {
	// LoadConfig loads the current persisted config (the source of truth feeding
	// Render — Model / CoderModel / CoderAgentCtx).
	LoadConfig func() (config.VillaConfig, error)
	// LookPath probes the host PATH for an LSP server — exec.LookPath in the
	// live wiring; references only, NEVER auto-installs. Returns (path, found).
	LookPath func(bin string) (string, bool)
	// ReadConfig reads the on-disk ~/.config/crush/crush.json (the config-drift
	// input). Used by the live flow to populate DriftInput.OnDiskConfig /
	// ConfigPresent; a not-exist read maps to ConfigPresent=false (first-run).
	ReadConfig func() ([]byte, bool, error)
	// HashBinary returns the SHA-256 of the villa-owned binary at
	// $XDG_DATA_HOME/villa/bin/crush (binary-drift input). Returns
	// (hexSum, present, err); present=false → BinaryAbsent (Phase-27 install remediation).
	HashBinary func() (string, bool, error)
	// WriteConfig persists the freshly-rendered crush.json to
	// ~/.config/crush/crush.json (MkdirAll 0700 + an atomic 0600 write in the live
	// wiring). The render output, written on the first-run absent case and over a
	// villa-owned drift (ADR-0019, ADR-0044).
	WriteConfig func(b []byte) error
	// BackupConfig keeps the on-disk crush.json bytes as crush.json.bak beside it
	// (0600) before a villa-owned heal overwrites the file (ADR-0019).
	BackupConfig func(onDisk []byte) error
	// Launch execs the villa-owned crush binary with the belt-and-braces lockdown
	// env — syscall.Exec in the live wiring (fixed-arg, no shell). It is
	// reached ONLY on a clean presence+drift check.
	Launch func(env []string) error
	// LaunchClaude execs a PATH-resolved binary (bin, from LookPath) with args and
	// env — fixed-arg, no shell. It is the generic PATH-agent exec seam: the
	// caller launches claude and qwen through it; Run (Crush) never calls it.
	LaunchClaude func(bin string, args, env []string) error
	// Model is the `villa code --model <id>` request: when set, Run renders the gateway
	// provider (RenderGateway) instead of the direct loopback one, and ReadConfig,
	// WriteConfig and BackupConfig address the gateway's own crush.json (ADR-0049). Empty is
	// plain `villa code`.
	Model string
	// Offline is the `villa code --offline` switch, not a host seam: every Run* adds the
	// shared fail-closed proxy environment (offline.go) to its launch env when set.
	Offline bool
	// QwenHome resolves the villa-owned directory QWEN_HOME points Qwen Code at
	// (<user config dir>/villa/qwen in the live wiring). Used only by RunQwen.
	QwenHome func() (string, error)
	// WriteQwenSettings writes b as settings.json inside home (dir 0700, file
	// 0600, atomic in the live wiring). RunQwen calls it on every launch.
	WriteQwenSettings func(home string, b []byte) error
	// AgentVersion runs `<bin> --version` and returns its raw output — fixed-arg, no
	// shell, a short timeout in the live wiring. env is the launch env, so the probe
	// runs under the same telemetry contract as the launch. RunClaude and RunQwen call
	// it only after every refusal gate and turn the answer into a Warning (vetted.go).
	AgentVersion func(bin string, env []string) (string, error)
}

// Result is the typed outcome of the `villa code` flow (NOT an exit code) so the
// cobra caller (Plan 02) can branch on it and map it to an exit code + messages.
// It clones the codingmode.Result shape: discrete bools + a Reason +
// Warnings []Warning, never os.Exit / print.
type Result struct {
	// ModelRefused is true when `villa code --model` named a model the gateway does not
	// route, or the gateway is off or has no bearer: Reason carries the remedy, and nothing
	// was read from or written to disk.
	ModelRefused bool
	// BinaryAbsent is true when the villa-owned crush binary is not installed →
	// remediation pointing at the Phase-27 install addon (graceful, not a crash,
	// Parallels ConfigAbsent.
	BinaryAbsent bool
	// BinaryDrift is true when the installed binary SHA-256 != the policy
	// binarySha256 → surface + remediation, NEVER auto-correct.
	BinaryDrift bool
	// ConfigAbsent is true on the FIRST-RUN case: no on-disk crush.json yet. This
	// is the render-then-launch trigger — DISTINCT from ConfigDrift (it parallels
	// BinaryAbsent). The caller renders the reference then launches; it does NOT
	// refuse.
	ConfigAbsent bool
	// ConfigDrift is true when an on-disk crush.json is PRESENT but differs
	// semantically from the freshly-rendered reference (hand-edit / staleness,
	// → surface + remediation, never written. A villa-owned drift is healed instead
	// (ADR-0019) and leaves this false.
	ConfigDrift bool
	// ReadyToLaunch is true when the presence+drift check was clean (and any
	// first-run render completed): the caller should print Warnings, then exec via
	// the SINGLE launch point d.Launch(LaunchEnv). The core does NOT exec itself
	// the exec is the caller's final action so advisory Warnings (coding-mode-off,
	// first-run-rendered, lsp-missing) are surfaced BEFORE the process is replaced
	// (surfacing; cores never print or exec — that is the command tier's job).
	ReadyToLaunch bool
	// LaunchEnv is the resolved belt-and-braces lockdown env the caller passes
	// to d.Launch. Populated only when ReadyToLaunch is true.
	LaunchEnv []string
	// Reason is the human refusal/remediation explanation (empty on a clean launch).
	Reason string
	// Warnings carries non-blocking signals (LSP-missing, coding-mode-off) for the
	// caller to print without blocking the launch.
	Warnings []Warning
	// Err is a non-refusal failure (config load / render / write / hash).
	Err error
	// CodingModeOff is true when RunClaude refused because coding mode is off
	// (Claude Code's tool calls need the --jinja template villa renders only in
	// coding mode). Populated only by RunClaude / RunQwen — Run (Crush) only warns on this
	// case, it never refuses.
	CodingModeOff bool
	// LaunchBin is the PATH-resolved claude or qwen binary RunClaude / RunQwen found. Populated only
	// by those two; Run (Crush) leaves it empty (it launches the explicit
	// villa-owned binary via Launch, not LaunchBin/LaunchClaude).
	LaunchBin string
	// LaunchArgs are the extra args RunClaude / RunQwen forward verbatim to LaunchClaude.
	// Populated only by those two; Run (Crush) ignores it.
	LaunchArgs []string
}
