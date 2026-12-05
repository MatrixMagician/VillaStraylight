package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/agent"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/pathsafe"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
)

// code.go is the cmd-tier `villa code` agent launcher: the live host wiring that drives
// the pure internal/agent core (Plan 26-01). It holds the cobra surface (a single
// NoArgs verb), the Result→exit mapping, liveAgentDeps (the host seams), and the XDG
// path helpers (agentBinPath / crushConfigPath).
//
// CRITICAL — discipline this file MUST honor:
// - backend-marker-free (TestSeamGrepGate walks cmd/villa): no container
//     image/device literal, no GPU residency/HSA/fault marker, no coding-mode llama
//     flags. `villa code` launches against the ALREADY-served loopback endpoint; it
//     renders no inference units and resolves no backend.
//   - NO coding-flag literal: this file assigns the coding toggle NOWHERE — neither a
//     boolean assignment nor a struct-literal field for it appears here (the
//     no-auto-flip structural guard anchors on those boolean-literal forms
// `villa code` NEVER mutates the coding toggle; a coding-mode-OFF
//     config (read-only) is a WARN (pointing at `villa coding-mode enter`), never a
//     flip — the launch still proceeds.
// - explicit villa-owned exec: Launch execs the EXPLICIT agentBinPath,
//     NEVER a PATH lookup, so a user-installed `crush` on PATH cannot be hijacked.
//
// Decisions realized: AGENT-03 (belt-and-braces env lockdown before exec),
// (explicit villa-owned binary), (binary-absent + present-but-differs drift
// remediation, never a crash, never auto-correct), (no auto-flip; coding-off WARN).

// newCode builds the `villa code` launcher verb. It is a sibling of `villa coding-mode`
// (NOT a subcommand): `villa coding-mode enter|exit` flips the running stack; `villa
// code` launches a strictly-local terminal coding agent against the served endpoint —
// Crush by default, or Claude Code with `--agent claude`. RunE returns the mapped exit
// code via os.Exit (runCodeDispatch returns the int so tests assert output+code).
func newCode() *cobra.Command {
	var agentFlag string
	var offline bool
	var model string
	cmd := &cobra.Command{
		Use:   "code [-- args...]",
		Short: "Launch a strictly-local terminal coding agent (Crush, or Claude Code / Qwen Code via --agent)",
		Long: "Launch a strictly-local terminal coding agent against the already-served local inference endpoint. " +
			"By default it launches the villa-owned Crush agent, with a belt-and-braces telemetry/autoupdate " +
			"lockdown env (CRUSH_DISABLE_METRICS / DO_NOT_TRACK / CRUSH_DISABLE_PROVIDER_AUTO_UPDATE) applied " +
			"before exec. It execs the EXPLICIT villa-owned binary (never a PATH lookup), renders the reference " +
			"crush.json from your config.toml on first run, and surfaces a drifted binary or hand-edited " +
			"crush.json with remediation (never silently auto-corrects). It NEVER flips coding mode — if coding " +
			"mode is off it warns (pointing at `villa coding-mode enter`) but still launches against the current " +
			"endpoint.\n\n" +
			"With `--agent claude`, it execs a PATH-resolved `claude` binary instead (villa never installs it — " +
			"missing from PATH is a refusal naming the install docs), wired with ANTHROPIC_BASE_URL / " +
			"ANTHROPIC_MODEL / ANTHROPIC_AUTH_TOKEN against the same served endpoint. Coding mode is a HARD gate " +
			"for this target (refuses rather than warns): Claude Code's tool calls need the coder unit's --jinja " +
			"tool-call template, which villa renders only in coding mode. Any trailing args are forwarded to " +
			"`claude` verbatim.\n\n" +
			"With `--agent qwen`, it execs a PATH-resolved `qwen` (Qwen Code; villa never installs it) with the " +
			"same hard coding-mode gate. villa owns Qwen Code's configuration: it rewrites settings.json under " +
			"<user config dir>/villa/qwen on every launch and points QWEN_HOME there, so your own ~/.qwen is not " +
			"read, and it sets the telemetry opt-outs (QWEN_USAGE_STATISTICS_ENABLED=false, " +
			"QWEN_CODE_MODELS_DEV_REFRESH=off) in the environment. Approval mode stays at Qwen Code's default; " +
			"villa never passes --approval-mode yolo. Trailing args are forwarded verbatim; forwarding args is " +
			"valid only with `--agent claude` or `--agent qwen`.\n\n" +
			"With `--offline`, the launch also fails closed: HTTPS_PROXY / HTTP_PROXY (and the lowercase forms) " +
			"point at a closed loopback port, and NO_PROXY / no_proxy name only the model server, so a request " +
			"an agent makes to anywhere else cannot connect (the default launch has Crush's one disclosed " +
			"release check, ADR-0039). The cost: the agent's own shell inherits these variables, so `git clone` " +
			"or `go mod download` over HTTPS fails in that mode, and an operator-set proxy is overridden, not merged.\n\n" +
			"With `--model <id>`, Crush talks to villa-gateway (ADR-0049) instead of villa-llama directly, and starts " +
			"on that model: the id is the catalog id of the served model or any resident model, bare or villa- " +
			"prefixed. It needs `villa install --gateway`, uses the gateway's own bearer and never the inference key. " +
			"It is valid only with the default Crush agent. villa renders a crush.json of its own for it, under its " +
			"config dir, and points Crush at it with CRUSH_GLOBAL_CONFIG: your own ~/.config/crush/crush.json is " +
			"neither read nor written. That file is healed only where villa derived the value (the bearer, the URL, " +
			"the model list and selection) and a .bak is kept; any other edit of it is reported and never overwritten.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			code := runCodeDispatch(cmd, args, agentFlag, liveCodeDeps(offline, model))
			os.Exit(code)
			return nil
		},
	}
	cmd.Flags().StringVar(&agentFlag, "agent", "crush", "coding agent to launch (crush|claude|qwen)")
	cmd.Flags().StringVar(&model, "model", "", "start on this model through villa-gateway: the catalog id of the served model or a resident model, bare or villa- prefixed (Crush only; needs `villa install --gateway`)")
	cmd.Flags().BoolVar(&offline, "offline", false, "fail closed: point HTTP(S)_PROXY at a closed port, exempting only the model server; the agent's shell inherits it, so git clone / go mod download over HTTPS fail")
	return cmd
}

// runCodeDispatch parses --agent and routes to the Crush, Claude or Qwen launch path.
// An unrecognized --agent value refuses without touching any Deps seam. Extra args are
// valid only for the Claude and Qwen targets (forwarded verbatim); the Crush target
// refuses rather than silently discarding them.
func runCodeDispatch(cmd *cobra.Command, args []string, agentFlag string, d *agent.Deps) int {
	target, err := agent.ParseTarget(agentFlag)
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "villa code: %v\n", err)
		return exitBlocked
	}
	if d.Model != "" && target != agent.TargetCrush {
		fmt.Fprintf(cmd.ErrOrStderr(), "villa code: --model applies only to the default Crush agent; --agent %s takes its endpoint from villa's launch environment\n", agentFlag)
		return exitBlocked
	}
	switch target {
	case agent.TargetClaude:
		return runCodeClaude(cmd, d, args)
	case agent.TargetQwen:
		return runCodeQwen(cmd, d, args)
	}
	if len(args) > 0 {
		fmt.Fprintln(cmd.ErrOrStderr(), "villa code: extra args are forwarded only with --agent claude or --agent qwen")
		return exitBlocked
	}
	return runCode(cmd, d)
}

// runCodeClaude delegates to agent.RunClaude and maps the typed Result to exit codes +
// messages (the Claude-target twin of runCode). Coding-mode-off and binary-absent are
// both refusals here (unlike Crush's coding-mode-off WARN), because Claude Code's tool
// calls need the --jinja template coding mode renders.
func runCodeClaude(cmd *cobra.Command, d *agent.Deps, args []string) int {
	return launchPathAgent(cmd, d, agent.RunClaude(*d, args), "claude", "Claude Code")
}

// runCodeQwen is the Qwen Code twin of runCodeClaude: the same refusals and the same
// exec seam, behind agent.RunQwen (which has already written villa's settings.json).
func runCodeQwen(cmd *cobra.Command, d *agent.Deps, args []string) int {
	return launchPathAgent(cmd, d, agent.RunQwen(*d, args), "qwen", "Qwen Code")
}

// launchPathAgent maps a PATH-agent Result (Claude Code or Qwen Code) to exit codes +
// messages and performs the single exec through d.LaunchClaude, the generic PATH-agent
// exec seam.
func launchPathAgent(cmd *cobra.Command, d *agent.Deps, res agent.Result, bin, label string) int {
	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()

	// Advisory warnings (an unvetted or unreadable agent version) print before the
	// exec replaces the process, and never block it.
	for _, w := range res.Warnings {
		fmt.Fprintf(errOut, "villa code: warning [%s]: %s\n", w.Code, w.Msg)
	}

	switch {
	case res.CodingModeOff:
		fmt.Fprintf(errOut, "villa code: refusing — %s\n", res.Reason)
		return exitBlocked
	case res.BinaryAbsent:
		fmt.Fprintf(errOut, "villa code: refusing — %s\n", res.Reason)
		return exitBlocked
	case res.Err != nil:
		fmt.Fprintf(errOut, "villa code: failed — %s: %v\n", res.Reason, res.Err)
		return exitBlocked
	case res.ReadyToLaunch:
		if err := d.LaunchClaude(res.LaunchBin, res.LaunchArgs, res.LaunchEnv); err != nil {
			fmt.Fprintf(errOut, "villa code: failed — could not exec %s: %v\n", bin, err)
			return exitBlocked
		}
		fmt.Fprintf(out, "villa code: launched %s against the local endpoint\n", label)
		return exitPass
	default:
		return exitPass
	}
}

// runCode delegates to agent.Run and maps the typed Result to exit codes + messages
// (clone of runCodingMode's body-returns-int shape so tests assert output+code without
// a subprocess). The first-run config-absent render is handled INSIDE agent.Run (it
// writes via Deps.WriteConfig then launches); runCode only reports the typed outcome.
// LSP warnings (and the first-run-rendered / binary-drift-unknown / coding-off WARNs)
// print to stderr as advisory, never blocking the launch.
func runCode(cmd *cobra.Command, d *agent.Deps) int {
	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()

	res := agent.Run(*d)

	// Advisory warnings first (LSP-missing, coding-mode-off, first-run-rendered,
	// binary-drift-unknown) — surfaced regardless of the outcome, never blocking.
	for _, w := range res.Warnings {
		fmt.Fprintf(errOut, "villa code: warning [%s]: %s\n", w.Code, w.Msg)
	}

	switch {
	case res.ModelRefused:
		fmt.Fprintf(errOut, "villa code: refusing — %s\n", res.Reason)
		return exitBlocked
	case res.BinaryAbsent:
		fmt.Fprintf(errOut, "villa code: refusing — %s\n", res.Reason)
		fmt.Fprintf(errOut, "  remediation: install the pinned Crush binary via the Phase-27 `villa install` agent addon\n")
		return exitBlocked
	case res.BinaryDrift:
		fmt.Fprintf(errOut, "villa code: refusing — %s\n", res.Reason)
		fmt.Fprintf(errOut, "  remediation: re-install the pinned Crush binary; villa does not auto-correct a drifted binary\n")
		return exitBlocked
	case res.ConfigDrift:
		fmt.Fprintf(errOut, "villa code: refusing — %s\n", res.Reason)
		if d.Model != "" {
			path, _ := crushGatewayConfigPath()
			fmt.Fprintf(errOut, "  remediation: this is the gateway's own crush.json (%s); your ~/.config/crush/crush.json is not involved. Review your edits there, or delete the file to re-render it; villa never overwrites it automatically\n", path)
			return exitBlocked
		}
		fmt.Fprintf(errOut, "  remediation: review your crush.json edits or re-render; villa never overwrites your file automatically\n")
		return exitBlocked
	case res.Err != nil:
		fmt.Fprintf(errOut, "villa code: failed — %s: %v\n", res.Reason, res.Err)
		return exitBlocked
	case res.ReadyToLaunch:
		// Warnings were printed above — NOW perform the single launch (the
		// coding-mode-off / first-run-rendered / lsp-missing WARNs are surfaced BEFORE
		// the process is replaced). d.Launch is the SINGLE launch point; on a real exec
		// it replaces the process and never returns, so the lines below are reached only
		// via the test seam (injected Launch returns nil) or a launch failure.
		if err := d.Launch(res.LaunchEnv); err != nil {
			fmt.Fprintf(errOut, "villa code: failed — could not exec the villa-owned Crush binary: %v\n", err)
			return exitBlocked
		}
		fmt.Fprintf(out, "villa code: launched Crush against the local endpoint\n")
		return exitPass
	default:
		// A non-launching clean success (defensive; the clean path always launches).
		return exitPass
	}
}

// liveCodeDeps is liveAgentDeps plus the launch-time --offline switch and the --model
// request. With a model, the config seams address the gateway's own crush.json and the
// launch points Crush at its directory (code_gateway.go), so the global crush.json is out
// of the picture.
func liveCodeDeps(offline bool, model string) *agent.Deps {
	d := liveAgentDeps()
	d.Offline = offline
	if model == "" {
		return d
	}
	d.Model = model
	d.ReadConfig = readGatewayCrushConfig
	d.WriteConfig = writeGatewayCrushConfig
	d.BackupConfig = backupGatewayCrushConfig
	launch := d.Launch
	d.Launch = func(env []string) error {
		path, err := crushGatewayConfigPath()
		if err != nil {
			return err
		}
		return launch(gatewayLaunchEnv(env, filepath.Dir(path)))
	}
	return d
}

// liveAgentDeps wires the agent core to the real host (clone of liveCodingModeDeps):
// config load, the LSP PATH probe (references only — never installs), the on-disk
// crush.json read with the configPresent flag DetectDrift uses to distinguish absent
// from drift, the villa-owned binary hash, the first-run config writer (the ONLY
// auto-write path —, only when ABSENT), and the syscall.Exec launcher of the
// EXPLICIT villa-owned path (fixed-arg, no shell). Every host action is a seam so
// code_test.go drives runCode without a live host.
func liveAgentDeps() *agent.Deps {
	return &agent.Deps{
		LoadConfig: config.LoadVilla,
		// LookPath references the host PATH; it NEVER installs.
		LookPath: func(bin string) (string, bool) {
			p, err := exec.LookPath(bin)
			return p, err == nil
		},
		// ReadConfig reads ~/.config/crush/crush.json; a not-exist read maps to
		// configPresent=false (the first-run trigger), distinct from a real read error.
		ReadConfig: func() ([]byte, bool, error) {
			path, err := crushConfigPath()
			if err != nil {
				return nil, false, err
			}
			b, err := os.ReadFile(path) //nolint:gosec // path is the XDG-resolved crush config, not user input
			if os.IsNotExist(err) {
				return nil, false, nil
			}
			if err != nil {
				return nil, false, err
			}
			return b, true, nil
		},
		// HashBinary returns the SHA-256 of the villa-owned binary; present=false when
		// it is absent (feeds BinaryAbsent → Phase-27 remediation).
		HashBinary: func() (string, bool, error) {
			sum, present, err := hashFileSHA256(agentBinPath())
			return sum, present, err
		},
		// WriteConfig persists the rendered crush.json. agent.Run invokes it on the
		// config-absent path and over a villa-owned drift (ADR-0019), never over an
		// operator's edit.
		WriteConfig: writeCrushConfig,
		// BackupConfig keeps the on-disk crush.json before a villa-owned heal.
		BackupConfig: backupCrushConfig,
		// Launch execs the EXPLICIT villa-owned binary with the lockdown env:
		// fixed-arg, no shell, NEVER a PATH lookup — a user-installed crush on PATH cannot
		// be hijacked. On success the process image is replaced and this never
		// returns; a returned error is a launch failure.
		Launch: func(env []string) error {
			bin := agentBinPath()
			if err := syscall.Exec(bin, []string{filepath.Base(bin)}, env); err != nil {
				return fmt.Errorf("villa code: exec %q: %w", bin, err)
			}
			return nil
		},
		// LaunchClaude execs a PATH-resolved binary (bin, from LookPath) — fixed-arg,
		// no shell. On success the process image is replaced and this never returns; a
		// returned error is a launch failure.
		LaunchClaude: func(bin string, args, env []string) error {
			if err := syscall.Exec(bin, append([]string{filepath.Base(bin)}, args...), env); err != nil {
				return fmt.Errorf("villa code: exec %q: %w", bin, err)
			}
			return nil
		},
		QwenHome:          qwenHome,
		WriteQwenSettings: writeQwenSettings,
		AgentVersion: func(bin string, env []string) (string, error) {
			return runVersionProbe(bin, env, versionProbeTimeout)
		},
	}
}

// versionProbeTimeout bounds `<agent> --version`: a hung binary must not hold up a launch.
const versionProbeTimeout = 5 * time.Second

// runVersionProbe runs `<bin> --version` with a fixed argument (no shell) under env and
// returns stdout followed by stderr, so a version printed to either stream is found and
// stdout's wins when both carry one. A non-zero exit or a timeout is an error.
func runVersionProbe(bin string, env []string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c := exec.CommandContext(ctx, bin, "--version") //nolint:gosec // bin is the LookPath result, the arg is fixed
	c.Env = env
	c.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("%s --version: %w", filepath.Base(bin), err)
	}
	return stdout.String() + "\n" + stderr.String(), nil
}

// qwenHome resolves villa's own Qwen Code config directory, the QWEN_HOME the agent
// is launched with: <os.UserConfigDir>/villa/qwen. The user's ~/.qwen is never read.
func qwenHome() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("villa code: cannot resolve user config dir: %w", err)
	}
	return filepath.Join(base, "villa", "qwen"), nil
}

// writeQwenSettings writes b as settings.json inside home atomically at 0600, creating
// home at 0700. It runs on every Qwen launch, so a crash leaves the old file or the new
// one, never a truncated one, and a hand edit does not outlive the next launch.
func writeQwenSettings(home string, b []byte) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("create qwen config dir: %w", err)
	}
	if err := pathsafe.WriteFileAtomic(home, filepath.Join(home, "settings.json"), b, 0o600); err != nil {
		return fmt.Errorf("write qwen settings.json: %w", err)
	}
	return nil
}

// crushConfigPath resolves ~/.config/crush/crush.json (os.UserConfigDir honors XDG
// safely). This is the global Crush config Crush itself reads — NOT under the villa
// config dir — so the rendered reference lands where Crush expects it.
func crushConfigPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("villa code: cannot resolve user config dir: %w", err)
	}
	return filepath.Join(base, "crush", "crush.json"), nil
}

// writeCrushConfig writes b over crush.json atomically at 0600, creating its dir at
// 0700. It is the one writer for the first-run render and both heals (ADR-0019),
// so a crash mid-heal leaves the old file or the new one, never a truncated one.
func writeCrushConfig(b []byte) error {
	path, err := crushConfigPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create crush config dir: %w", err)
	}
	if err := pathsafe.WriteFileAtomic(dir, path, b, 0o600); err != nil {
		return fmt.Errorf("write crush.json: %w", err)
	}
	return nil
}

// backupCrushConfig keeps onDisk as crush.json.bak beside crush.json, 0600, so a key
// heal can be undone by hand (ADR-0019). A later heal replaces an earlier backup.
func backupCrushConfig(onDisk []byte) error {
	path, err := crushConfigPath()
	if err != nil {
		return err
	}
	if err := pathsafe.WriteFileAtomic(filepath.Dir(path), path+".bak", onDisk, 0o600); err != nil {
		return fmt.Errorf("back up crush.json: %w", err)
	}
	return nil
}

// liveHealAgentConfig is the stack apply's HealAgentConfig seam (ADR-0019): with the
// coding agent on and a crush.json present, it renders cfg the way `villa code` and
// doctor do and, when the ONLY drift is villa's own values (the inference key and
// request_timeout, ADR-0044), backs the file up and writes the rendering. Every other state is left alone: the first-run render is
// `villa code`'s, and an operator's edit is never overwritten (AGENT-04).
func liveHealAgentConfig(cfg config.VillaConfig) error {
	if !subsystem.AgentOn(cfg) {
		return nil
	}
	onDisk, present, err := readCrushConfig()
	if !present { // readCrushConfig reports present=false on every error too
		return err
	}
	rendered, _, err := agent.Render(cfg, liveLSPProbes())
	if err != nil || !agent.VillaOwnedDrift(onDisk, rendered) {
		return err
	}
	return replaceCrushConfig(onDisk, rendered)
}

// replaceCrushConfig backs onDisk up, then writes rendered over crush.json; a failed
// backup writes nothing over the file.
func replaceCrushConfig(onDisk, rendered []byte) error {
	if err := backupCrushConfig(onDisk); err != nil {
		return err
	}
	return writeCrushConfig(rendered)
}

// agentBinDir resolves the villa-owned bin dir for the Crush binary:
// $XDG_DATA_HOME/villa/bin → ~/.local/share/villa/bin → /var/tmp/villa/bin.
// The binary is exec'd from EXACTLY this path.
func agentBinDir() string {
	return filepath.Join(pathsafe.DataRoot(), "bin")
}

// agentBinPath is the EXPLICIT villa-owned Crush binary path — the only path Launch
// ever execs.
func agentBinPath() string {
	return filepath.Join(agentBinDir(), "crush")
}

// hashFileSHA256 returns the lowercase hex SHA-256 of the file at path. present is
// false (with no error) when the file does not exist — the BinaryAbsent signal.
func hashFileSHA256(path string) (sum string, present bool, err error) {
	f, err := os.Open(path) //nolint:gosec // path is the XDG-resolved villa-owned binary, not user input
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false, err
	}
	return hex.EncodeToString(h.Sum(nil)), true, nil
}

// assertWithinDir confirms path resolves inside dir, rejecting traversal escapes — the
// first-run write guard (sibling).
//
// The message is deliberately verb-neutral: this guard is shared by the crush-config
// write, the agent-config write and both restore paths, so a "villa code:" prefix
// would misattribute three of its four callers.
func assertWithinDir(path, dir string) error {
	if err := pathsafe.Inside(path, dir); err != nil {
		return fmt.Errorf("refusing to write outside %q: %w", dir, err)
	}
	return nil
}
