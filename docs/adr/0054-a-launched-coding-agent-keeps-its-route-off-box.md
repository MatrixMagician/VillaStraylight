---
status: accepted
---

# A launched coding agent keeps its route off-box

`villa code` starts Crush, Claude Code or Qwen Code on the host, as the operator, with
the operator's network. Each launch is one `syscall.Exec` of the agent binary
(`liveCodeDeps` in `cmd/villa/code.go`) with an environment built in `internal/agent`:
`lockdownEnv` for Crush, `claudeEnv` for Claude Code, and `qwenEnv` plus a
villa-written `settings.json` under `QWEN_HOME` for Qwen Code. Each one is the
inherited environment plus a fixed set of variables. ADR-0039 named that set the launch
contract and required a network capture on record for every vetted agent version.

ADR-0039 left one option open (#377): a launch with no route off-box, so that a missed
switch or a new upstream path cannot leave the host. That is what `villa-closed` does
for the services (ADR-0036, ADR-0043). ADR-0039 said the option needed its own design
interview. The maintainer compared the three options below on 2026-11-30.

## Options

1. **A network-less user namespace with only the inference port forwarded in.** The
   agent runs in a new user and network namespace, and the model server on
   `127.0.0.1:8080` (`providerBaseURL`) is the only address it can reach. The kernel
   holds the boundary. It holds against a switch nobody set, a project-level settings
   file and a client that ignores proxy variables. Rootless Podman already needs user
   namespaces, so every supported host has them. The costs:
   - A new network namespace has its own loopback, so the host's published port is
     not in it. The launch needs a wrapper and a port forwarder. The tree has neither
     for a host process.
   - The agent's shell tool loses the network for every protocol. `git clone`,
     `git push`, `go mod download` and `npm install` all fail. `villa code --offline`
     charges a narrower form of that cost and says so in `--help`.
   - The agent's own web tools stop, as ADR-0039 already said.

   No prototype was run.

2. **Run the agent in the task sandbox.** `orchestrate.RenderSandboxRun` renders a
   krun microVM on `villa-sandbox.network` (`Internal=true`). `villa-inferproxy`
   forwards two routes to llama-server and adds the key, so the agent would never
   hold `inference_secret`. Today every host-launched agent holds it: `claudeEnv`
   and `qwenEnv` pass it in the environment, and `crush.json` carries it. The path
   was built for a headless task, and most of it does not fit an interactive coding
   session:
   - The run line has `-i` and no terminal. Its command is `villa sandbox-bridge`,
     which speaks a stdio protocol to `taskrun`. `villa code` is a terminal UI.
   - The image (`build/sandbox/Containerfile`) is LibreOffice and Python. It has no
     Node, no Claude Code and no Qwen Code. villa installs neither Claude Code nor
     Qwen Code: `claudeBin` and `qwenBin` are PATH lookups. Only the pinned Crush is
     bind-mounted.
   - Claude Code calls `/v1/messages`. The proxy forwards `POST /v1/chat/completions`
     and `GET /v1/models` only (ADR-0011), so its allowlist would grow.
   - The VM gets one workspace grant, a read-only root and 4g of memory by default.
     The operator's compilers, language servers, module caches and git credentials
     stay on the host. An agent that cannot build or test the repository does less
     of its job.
   - `villa-inferproxy` renders only with `workspace_agent` on (`subsystem.SandboxOn`).
   - The shell tool loses the network, as in option 1.

   No prototype was run.

3. **The launch contract, and a capture on every pinned-version bump.** This is what
   the tree does. The environment variables are the control. `internal/agent/vetted.go`
   records the Claude Code and Qwen Code versions the captures ran on, and
   `checkVetted` warns at launch when the installed version differs or cannot be
   read. Crush is the binary villa pins in `internal/agent/crush-policy.json`. A
   capture is a pty-driven interactive session with a positive control. A maintainer
   runs it with `agent_capture.py` and `interactive.py` in `docs/prototype/qwen-code/`,
   by the steps in "Re-vetting a launched coding agent" in `docs/RELEASING.md`.
   `villa code --offline` (`internal/agent/offline.go`) is the opt-in fail-closed
   launch. This option costs no new code and one capture per bump. It gives evidence
   about one build. It is not a boundary.

## Decision

Option 3.

Options 1 and 2 both take the network from the agent's shell tool, which an ordinary
coding session uses. ADR-0039's claim is that a launched agent runs with its telemetry
off. The launch contract and the capture are evidence for that claim, and `--offline`
exists for an operator who wants more.

- **villa builds no structural no-route launch.** `villa code` stays one exec on the
  host with the operator's network. There is no namespace wrapper, no forwarder and
  no sandboxed `villa code`.
- **The control is the launch contract's environment plus a fresh capture on every
  pinned-version bump.** A bump is a change to Crush's version in `crush-policy.json`,
  to `VettedClaudeVersion` or `VettedQwenVersion`, or to any variable or setting a
  launch contract writes. The capture runs first, and its record lands in the same PR
  as the bump (`docs/RELEASING.md`).
- **`villa code --offline` stays opt-in.** It is an environment control too. It stops
  a client that honours the proxy variables, and no other. Its captures showed no
  host but the model server for all three agents
  (`docs/prototype/qwen-code/RESULTS.md`, #389).

## Residual risk

- **A flag proves the build it was measured on.** A capture is evidence for one
  version, one launch contract and a 185 s interactive session. It does not cover
  extension, marketplace or MCP fetches, the agents' model-callable web tools, or
  traffic that starts after a longer idle.
- **A new agent version that ignores an opt-out is caught only at the next capture.**
  Claude Code and Qwen Code are the operator's own installs and update outside villa.
  Until the new version is captured, `checkVetted` prints `agent_version_unvetted`
  and the launch goes ahead. If nobody runs the capture, nothing catches the change.
- **An operator who runs the agent outside villa gets none of it.** A plain `claude`
  or `qwen` has no launch environment and no version check, and `qwen` reads the
  operator's own `~/.qwen`, not the settings villa writes. A plain `crush` still
  reads the `crush.json` villa rendered, without the environment variables.
- **The contract bounds what the agent sends for itself, not what the model tells its
  shell tool to do.** The agent runs as the operator, with the operator's files,
  environment and inference key. A prompt-injected session can reach any host the
  operator can, behind only the agent's own approval prompt. Options 1 and 2 would
  have bounded that. Option 3 does not, and ADR-0039's claim never covered it.
- **Crush still asks `api.github.com` for a release at every default start**
  (ADR-0039, amendment #385). `--offline` removes that request.

## What reopens it

- A capture finds traffic that no environment variable removes, in an agent villa
  keeps launching. Crush's release check is the one such case so far, and it is
  disclosed. A second one is a reason to compare the options again.
- A vetted version is found sending off-box under its contract after its capture
  passed. The capture then missed a path, and it is weaker evidence than this
  decision assumed.
- A pinned or vetted version moves with no capture on record. The control was then
  not applied.
- `villa code` gains an unattended mode, or villa's claim grows to cover what a
  launched agent's shell tool can reach. The question is then containment, not
  telemetry.
- A prototype shows option 1 with the operator's toolchain still working. It must
  measure the launch, the forwarder and what the shell tool keeps. A run that only
  shows the namespace has no route does not reopen it. That part is not in doubt.

## Consequences

- No code changes. The launch, the three contracts, the vetted versions and the
  warning stay as they are.
- ADR-0039 said the no-route launch "is what would make it unnecessary", meaning the
  per-bump capture. That launch is not built, so the capture is permanent work: one
  per bump, per agent.
- #393 kept the capture as a maintainer script, not a `villa verify` step, and closed
  with "Reopen if #377 is rejected". This decision meets that condition. Whether the
  capture becomes a verb is open again, and this ADR does not decide it.
- `docs/THREAT_MODEL.md` keeps "a host-launched agent has a route off-box" as an
  accepted residual and now points here. ADR-0039 carries a note at the option it
  left open.
- The privacy wording in `README.md` and `CLAUDE.md` does not change. It claims
  telemetry off with a capture per vetted version. It does not claim a boundary.

Accepted on 2026-11-30: the maintainer compared the three options in #377 and chose
the third.
