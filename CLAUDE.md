# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Current state & source of truth

The canonical project context is in this file (Project, Technology stack,
Conventions, Architecture below) and in `docs/`:

- `docs/ARCHITECTURE.md`: layered system design and component responsibilities
- `docs/DEVELOPMENT.md`: build, test, and contribution workflow
- `docs/CONFIGURATION.md`: every `config.toml` field and its effect
- `docs/GETTING-STARTED.md`, `docs/MEMORY.md`, `docs/TESTING.md`
- `docs/RELEASING.md`: how a release is cut and how the signed pin manifest is
  published; the signing key is offline by design and must never reach CI
- `docs/spec/v1.11-workspace-agent.md`: the workspace agent (`villa work`), now
  built. Read it before touching a task, an approval, the sandbox or tools mode.
  Its status block names the open items; the gap that was not in §13 is closed by
  `villa sandbox build`
- `docs/spec/v1.8-villa-update.md`: the `villa update` design, now implemented.
  Read it before touching pins. Note §7.1's migration hazard: most
  `EmbedImage()` callers are probe helpers, NOT pins, and a mechanical rewrite of
  that accessor would drag the probe machinery into the update path
- `CONTEXT.md`: the domain glossary (ubiquitous language); use its terms in
  issues, tests and proposals, and do not drift to synonyms
- `docs/adr/`: accepted architecture decisions; read the ones touching your area
  before changing it, and surface a contradiction, never override one silently

Historical planning artifacts (milestone history, retrospectives, per-phase
research) were removed from the working tree; they remain in git history.

**In one line:** a single Go CLI (`villa`) that auto-detects an AMD Strix Halo
(gfx1151) Fedora host, recommends a memory-fitting model/quant/context, generates
rootless Podman Quadlet units, and orchestrates llama.cpp (ROCm)
inference + Open WebUI chat + a control dashboard, strictly local, with zero
telemetry. Go is the control plane only; AI services are integrated OSS
containers, not rebuilt.

**Shipped:** v1.0 through v1.24 (v1.24: layouts, `villa layout save|apply|ls`, a named snapshot of the six model fields applied in one swap transaction, with `model resident add|rm` moved onto the frame, a residency proof for every resident slot the frame starts and a GTT floor summed over every loaded server (ADR-0050, #463); approved skills, `villa skill approve|ls|revoke`, which a workspace task mounts read-only only when its staged copy matches the approved hash (ADR-0051, #438); the gateway, `villa install --gateway`, one loopback `/v1` endpoint that routes by the request's `model` to the served model and every resident slot behind its own bearer, with `villa code --model` (ADR-0049, #462); no pin moved; v1.23.2: the ROCm 10.0 pin moves to llama.cpp build 13000, because build 12881 still stalled a slot under ngram-mod at temperature 0 (#523), and the stall sequence in `docs/prototype/ngram-stall/` joins the re-vet of a ROCm image; v1.23.1: the ROCm 10.0 pin moves to llama.cpp build 12881, ending the ngram-mod stall (#459), shipped by release because `backend-rocm-10.0` is in no signed manifest (ADR-0053); v1.23: ROCm 10.0 as the only GPU runtime with the legacy backends removed, villa-built ROCm images for image and STT through `villa build` (ADR-0052), the last Vulkan code removed behind a build gate, `villa-manifest-sign build --from` (ADR-0053), ADR-0054, and the bug backlog (#446, #456, #458, #488, #491, #498, #499, #500, #514); v1.22: the dashboard resident rail with add/remove and an Admit fit preview, Needs attention (doctor), Benchmarks and Journal filters panels, amdgpu hwmon readings, the draft acceptance rate, the mid-request busy guard (`--force`), a CI/release gate on the published pin manifest, ADR-0048 ROCm 10.0 as the only GPU runtime; v1.21: villa's own tool server, `villa-tools-web` and `villa-tools-recall` (ADR-0042) with `verify tools`, `villa research` (ADR-0045), per-source taint (ADR-0040), `villa catalog add` (ADR-0041), fresh-host install fixed (#450), mwmbl as a third SearXNG result engine (#454)), each tagged on `main`, the v1.18.1 patch (every catalog-reading verb honors `catalog_path`; Go 1.26.10 for GO-2026-6809) the v1.18.2 patch (uninstall removes a gated-off state volume, install restarts a rewritten dashboard, the voice proof honors its deadline, update proofs wait for restarted services) and the v1.18.3 patch (opt-in `villa code --agent qwen`, ADR-0039 launched-agent telemetry captures, a vetted-version launch warning); the tags, their GitHub
release notes and `docs/adr/` are the history. The compiled-in pins were re-vetted on hardware on 2026-09-11 (#205; the rebuilt `rocm-7.2.4` tag was refused, see `docs/RELEASING.md`) and the first signed pin manifest is published (#207: serial 2, valid until 2027-09-11, first attached to the v1.11 release and carried forward by the release workflow), so `--check` returns a real verdict. The fetch URL names the *latest* release, so the release workflow carries `pins.json` and `pins.json.sig` forward to each new tag (`docs/RELEASING.md` § 2); a new manifest is signed offline and uploaded over that copy only when a pin moved. The `villa` control plane is implemented under `cmd/villa/` + `internal/`.

## Build, run & test

```bash
make build         # go build -o ./villa ./cmd/villa (version-stamped)
make build-static  # CGO-free static build — the SC#4 gate CI enforces
make run           # go run ./cmd/villa
make test          # go test ./...
make test-race     # go test -race ./... (cgo test-only; the binary stays CGO-free)
make check         # fmt-check + vet + test + test-race (pre-commit gate)
make dev-deploy    # dev host only: build-static, restart villa-dashboard.service, villa doctor
make lint          # pinned golangci-lint on THIS branch's new issues (LINT_ALL=1 for the whole tree)
```

CI runs `make check`'s equivalents plus `CGO_ENABLED=0 go build`, `go mod verify`,
and a grep asserting no TUI dependency returns. `make check` alone does NOT cover
the CGO-free build; run `make build-static` before pushing if you touched imports.

Go 1.26+. Single module, single static binary built from `./cmd/villa`.

## Working in this codebase

**Code map** (Go is the control plane only; AI services are OSS containers):

- `cmd/villa/`: cobra CLI, one file per subcommand. The tree is assembled in one
  place, `newRoot` in `root.go`: detect, recommend, preflight, model, inference,
  install (`--coding-agent`, `--web-search`, `--workspace-agent`, `--voice`, `--image`,
  `--tool-server`, `--gateway`),
  up/down/restart/logs, config, status, doctor, verify, recall, dashboard,
  websafe, inferproxy (the hidden `inferproxy-serve` subcommand mirrors websafe-serve's
  bind-mounted-binary shape, GHSA-gvp9, ADR-0011), gateway-serve (hidden, the same shape:
  the `villa-gateway` process, ADR-0049), tools-serve (hidden, the same shape:
  the tool-server process, ADR-0042), backend (`show` only, ADR-0048), speculation, coding-mode,
  code (Crush, or Claude Code / Qwen Code via --agent claude / qwen; opt-in --offline;
  `--model <id>` starts Crush on the served model or a resident model through the gateway, ADR-0049),
  layout (`save|apply|ls`: a saved layout applied in one swap transaction, ADR-0050),
  tools-mode, workspace, skill (`approve|ls|revoke`: the skills a task may mount, ADR-0051), work, research
  (a bounded host-side research task, ADR-0045), task,
  build (builds a villa-built service image on this host and moves the subsystem onto
  it through the update transaction, ADR-0052),
  sandbox build (builds the task image on this host and records its digest as the
  effective pin), sandbox-bridge (the in-VM half of a task; never run by hand), bench,
  eval (the capability suite against the served model's eval baseline, ADR-0018),
  backup, restore, update, uninstall, catalog add (an entry from a commit-pinned
  Hugging Face GGUF URL, ADR-0041).
  Host effects live behind injectable `live*Deps` seams (`grep -rn "func live" cmd/villa`).

- `internal/`: `detect` (host probe -> typed-Unknown HostProfile; AMD seam in `gpu_amd.go`),
  `recommend` (pure memory-fit `Pick`), `preflight` (reusable BLOCK/WARN gate + `go:embed`
  `rocm-policy.json`), `inference` (`BackendFor` resolver + Backend/Runner/ResidencyProof
  seam; ROCm 10.0 is the one backend, ADR-0048; and `GatewayTable.Decide`, the gateway's pure
  route decision beside `ProxyAllowed`, ADR-0049), `orchestrate` (Quadlet Render/Reconcile/WriteUnits, the
  `podman`/`systemctl` seam), `stackapply` (the one path from a target config to written units:
  every render input, the inference-secret heal, the gateway bearer and its 0600 env file while
  that gate is on (ADR-0049), then crush.json's stale copy of the inference key through
  `HealAgentConfig` (ADR-0019), write, stop and remove the orphaned units + reload, ADR-0013,
  ADR-0035; and `Transact`,
  the swap transaction frame that owns the stack lock, the resident delta (it stops and removes
  a resident slot the target drops and starts one it adds, ADR-0050), the restart set, the proof
  of the served unit and of every resident slot it started or restarted, and the rollback,
  ADR-0015), `backendswap` (the speculation / tools-mode swap changes), `bench` (pure throughput core for the running backend),
  `residentset` (pure admission control for holding several models loaded at once),
  `layout` (the saved layouts in `layouts.json` and the one Change `layout apply` runs in the
  frame, ADR-0050), plus `status`,
  `dashboard`, `metrics`, `config`, `catalog`, `download`, `modelswap`, `llm`, and `inprobe` (the one
  home for the in-network curl-probe doctrine, that is exit-code mapping and typed-Unknown health mapping,
  shared by `status`'s memory/web-search health checks and `install`'s memory probe).
  `eval` (ADR-0018) is the pure capability-suite core: embedded capability cases
  (`cases.json`, sha256 pinned beside `SuiteVersion`), a grader table keyed by kind,
  and `Compare` onto `verify.Status`; `evalstore` holds the eval baselines in
  `eval-baselines.json` (jsonstore, one per model + quant + suite version); it is a
  backup entry, restored verbatim with a WARN naming the baselines that drops (ADR-0020).
  `catalogadd` (ADR-0041) is `villa catalog add`'s pure core: it accepts only a
  `resolve/<40-hex commit>/<file>.gguf` URL, builds the entry from the GGUF header and
  the pulled file's sha256 (trust on first use at that commit), with
  `unified_memory_safe: false` so nothing auto-selects it, and extends `catalog_path` or
  creates the managed `catalog-local.json` (a backup entry). `operator-supplied` /
  `operator-edited` is derived against the embedded seed, never stored.

  The v1.3–v1.5 packages follow the same pure-core shape: `memory` + `recall`
  (memory-stack decision spine and the chat-index plan/diff algebra), `agent` +
  `codingmode` (the `villa code` delivery spine and the enter/exit swap
  change; crush.json drift is reported and never written over the operator's edits, AGENT-04,
  except a drift that is only the values villa alone writes, its inference key and
  `options.request_timeout` (sized from the served ctx, ADR-0044), which `villa code` and every
  stack apply rewrite after keeping `crush.json.bak`, ADR-0019; `villa code --model` never reads
  or writes that file: it renders the gateway provider into a file of villa's own,
  `~/.config/villa/crush-gateway/crush.json`, where a drift in only the values villa derives,
  the gateway bearer, the URL, the model list, the selection and `request_timeout`, is healed
  the same way, ADR-0049), `websafe` (the web-search injection guard:
  sanitize/normalize/fence/classify; it reduces and FLAGS, and never claims safe),
  `doctor` (read-only runtime twin of preflight; it decides from the loaded config,
  ADR-0017, and its seams are raw reads), `backup` (the one ordered entry
  registry, ADR-0020, and the pure manifest-skew comparison), `usage` (reset-aware Fold over llama.cpp's monotonic token totals),
  and the persistence trio `pathsafe` / `jsonstore` / `benchstore` + `verifystate`.
  `voice` (ADR-0030) is the voice subsystem's pure core: the two reservation
  footprints, the two services' network identities (every voice URL villa composes
  comes from `voice.STT` / `voice.TTS`), and the round-trip proof `voice.Prove`
  (`voice.ProveOnGPU` folds where whisper ran, ADR-0037, and reads a crash-looping
  villa-stt, last exit 139, as a Fail rather than a still-starting Reject, #475)
  shared by `install --voice`, `verify voice` and `update voice`; the curl legs live
  in `cmd/villa/voice.go`.

  The v1.11 workspace-agent packages: `workspace` (the grant list and its
  refusals), `approval` (the Action × Mode table; deletion asks in every mode, as a
  pattern, not a proof; a task tainted by web content, ADR-0040, asks for every write
  and execute, `--auto` included), `taskstore` (the record, its state machine, the log; never
  deletes; record schema 5 lists the skills the task mounted), `crushapi` (the Crush server client + the bridge's stdio protocol),
  `grounding` (the post-run claim audit; it flags, never edits, and a clean audit is
  "the auditor found none") and `taskrun` (the runner, hosted by the dashboard service;
  `villa work` and `villa task` are its loopback HTTP clients; the dashboard answers the
  workspace-agent gate per request, `Config.TasksOn`, so turning `workspace_agent` on or
  off needs no dashboard restart).
  `skill` (ADR-0051, #438) is the approved-skill core: the tree hash an approval records
  (each regular file's path, executable bit and bytes; a symlink is refused), the refusals
  `villa skill approve` applies, `skills.json` (jsonstore, fail-closed to no approvals, not
  a backup entry), `Statuses` (approved, changed, unapproved, missing, refused, unreadable)
  and `Stage`. Skills live under `$XDG_CONFIG_HOME/villa/skills/<name>/`. A launch copies
  each approved skill beside the task record, hashes the copy, and mounts read-only at
  `/skills` only a copy that matches; a changed skill is left out, named in the task log,
  and a doctor `skills` WARN. A name in `skills.json` that fails `ValidName` is skipped
  before it reaches a path. The runner reads a guest path under `/skills` from the staged
  copy for the observations and the grounding audit, never from the workspace. An approved
  skill does not taint the task, and the workspace refusal of project skill directories
  stands.
  `research` (ADR-0045) is `villa research`'s round loop, a pure core the same runner
  hosts as a `kind: research` task: no sandbox, no file tool, no shell and no tool
  call. It plans queries, searches through SearXNG, reads pages only inside the websafe
  fence, taints the task `web` before the first fetch, and writes a plain-text report
  whose source list sits behind a per-report token; grounding audits it. Its gate is
  web search, per request.

  Image generation (#312, ADR-0032) is `subsystem.Image`: `catalog.Image(id)` over the
  compiled-in image table (`internal/catalog/images.json`, never `catalog_path`),
  the `image` reservation row, `stackapply.ImageServe` (the one catalog-to-renderer
  translation), `orchestrate/image.go` + `image.container.tmpl` (the `villa-image`
  sd-server unit and Open WebUI's `automatic1111` env group), and in `inference`
  `ImageServerArgs` (the sd-server flags; explicit `--backend/--params-backend` on the
  ROCm device token, `--eager-load`), `ImageGPUAccess` (the ROCm device pair, `/dev/kfd` and
  `/dev/dri`, with no group, env or seccomp override: measured unnecessary) and
  `ImageOffloadVerdict` (the placement-line fold: RAM > 0 is a FAIL, no ROCm device is
  a FAIL). The sd-server image is villa-built on ROCm 10.0 (ADR-0052): `build/sdserver`
  is its embedded context, and `villa build image` (`cmd/villa/build.go`) builds it on
  the resolved `backend-rocm-10.0` pin and moves a running subsystem onto it through
  `updateflow`; `install --image` builds it first when the host lacks it. Each build
  gets its own `<tag>-<digest12>` tag, the recorded pin, so a rebuild never orphans
  the rollback target, and every stack apply refuses a unit naming a villa-built image
  the host lacks (`stackapply.Deps.CheckImages`, wired to `checkBuiltImages`). `cmd/villa/install_image.go` holds the
  pre-stage and THE image proof install, doctor (`IMG-DOC-residency`) and
  `update image` share.

  The tool server (#313, ADR-0042) is `toolserver`: one Go tool table yields the
  routes, the dispatcher and the OpenAPI document, so a tool cannot be served without
  being documented. One process serves one set (`tools-serve --set web|recall`), every
  route is a GET that requires a bearer, and every returned text goes through `websafe.Guard`.
  Recall needs the `X-Villa-User-Id` header Open WebUI fills and filters to the
  caller's files through `recall.ScopeOf`. `subsystem.ToolServer` is the gate
  (`tool_server`), with derived gates `ToolWebOn` (needs web search) and `ToolRecallOn`
  (needs memory); the two bearers and the Open WebUI connection reach their containers
  only through 0600 env files under `~/.config/villa/tools/`.
  `toolproof` is the pure core of `villa verify tools`: seven named legs (`contract`,
  `refusals`, `registration`, `web`, `scope`, `closed-network`, `chat`), recorded in
  `verify-tools-state.json` and read back by doctor's `tool-server-proof` finding; a
  leg it could not conduct is a REJECT, never a pass.

  Layouts (#463, ADR-0050) are `layout`: `layouts.json` (jsonstore, schema 1, a backup
  entry, which moved the backup manifest to schema 7) holds each named snapshot of the
  six fields `model`, `quant`, `ctx`, `speculation`, `vision` and the whole `resident`
  list, ports included. `layout.Apply` is one Change in `stackapply.Transact`: it refuses
  coding mode, an id the catalog lacks and a layout that does not fit (the primary as the
  render serves it, then each slot through `residentset.Admit` in saved order with
  eviction off), pulls missing weights, and never changes a saved value. `layout save`
  takes the stack lock for its config read, and `layout ls` marks a layout whose six
  fields equal the live config. `model resident add|rm` (CLI and dashboard) are Changes
  on the same frame, with no capture or rollback of their own: each restarts and proves
  `villa-llama`, because the frame always restarts the proven service (#251), and `add`
  also proves the slot it started (`TxDeps.ProveSlot`, wired to `liveProveSlot`: the
  residency proof on the slot's own service, journal and loopback port). Every proof's
  GTT floor is `loadedWeightBytes`, the weights of every server that is up, because
  GTT-used is one counter for the whole GPU; with a resident slot configured, status's
  offload row, doctor's residency findings and bench compare against the same sum
  (`weightBytesFor`). Each rendered resident slot has its own health probe
  (`status.Deps.ResidentHealth`).

  The gateway (#462, ADR-0049) is `subsystem.Gateway` (gate `gateway`, written by
  `install --gateway`): the `villa-gateway` unit (`orchestrate/gateway.go` +
  `gateway.container.tmpl`) runs the hidden `villa gateway-serve` (`cmd/villa/gateway.go`)
  from the bind-mounted binary on the websafe pin. Its routing table is rendered into the
  unit as one `--route <id>=<unit>` token per model, the served model to `villa-llama`
  and each `resident` entry to its slot, and `inference.GatewayTable.Decide` is the one
  pure route decision: the proxy's two routes, each id bare and `villa-` prefixed, the
  model list answered from the table, and an id the table lacks a 404 that lists the ids,
  never a fallback. Every request needs the gateway's own bearer (`gateway_secret`, which
  every stack apply heals together with the 0600 `~/.config/villa/gateway/gateway.env`),
  and the gateway injects the inference key on the upstream leg; as a relay it holds one
  `TestInferenceReachedOnlyThroughClient` entry. A change to the served model or the
  resident set changes the unit's text, so the swap transaction restarts a running
  gateway. `villa code --model <id>` (Crush only) launches Crush with
  `CRUSH_GLOBAL_CONFIG` on `~/.config/villa/crush-gateway/`, and refuses an id the table
  lacks and a model served below `agent.CtxFloor` (32768 tokens). A task stays on
  `villa-inferproxy` and the primary. `status --json` is schema 16: it gained the
  `villa-gateway.service` row and `ports[].host_port`.
  Deeper detail: `docs/ARCHITECTURE.md`, `docs/DEVELOPMENT.md`.

**Conventions & gotchas (non-obvious; read before editing):**

- Config is the single source of truth. Quadlet units are regenerated from config,
  never hand-edited.

- A new `.container` unit joins the subsystem unit registry (`internal/subsystem/units.go`)
  under the subsystem it moves with. `TestSubsystemUnitsMatchTheRenderedUnits` fails the build
  on a rendered `.container` the registry does not name, and the registry is also the removal
  set: a stack apply stops and removes a registry unit the config no longer renders, and only
  those (`orchestrate.Orphans`, ADR-0035).

- Dynamic binary trap: `make build` links `./villa` dynamically, and `villa-websafe`,
  `villa-inferproxy`, `villa-gateway`, the two tool-server units and every task VM
  bind-mount that file into a distroless image, so
  after a plain `make build` a restart of one of them crash-loops with "No such file
  or directory". On the dev host build with `make build-static`; it is the same gate CI
  enforces.

- Dashboard binary trap: `villa status`/`recommend` run fresh from `./villa`, but
  `villa-dashboard.service` is long-lived: after `make build` you MUST
  `systemctl --user restart villa-dashboard.service` for dashboard code changes to take effect.
  The unit's `ExecStart` is this working tree's `./villa`, so a `git checkout` plus a rebuild
  silently changes what the live stack serves: know which branch is checked out before you
  rebuild. `make dev-deploy` runs the whole sequence (static build, dashboard restart, doctor).

- After a kernel or linux-firmware upgrade, run `villa bench` once. The report fingerprints
  `kernel_version`, so `bench-reports.jsonl` carries one comparable datapoint per kernel.

- Inference seam grep-gate (`TestSeamGrepGate`): backend marker strings (`ROCm0`,
  `HSA_OVERRIDE…`, image tags) must stay behind `internal/inference` +
  `internal/detect/gpu_amd.go`; a managed-service image literal in `internal/orchestrate`
  is allowed only in the files the gate's allowlist names. The gate walks both `internal/`
  and `cmd/villa`; a leaked literal fails the build.

- No Vulkan anywhere (`TestNoRemovedGPURuntimeMarker`, ADR-0048, #476): no unit runs
  Vulkan, so any `vulkan` or `radv` spelling, in any case, in any file under `internal/` or
  `cmd/villa` (tests and testdata included) fails the build. A line passes if it
  cites `ADR-0048` (history, and the removed backend names that still migrate) or is
  the embedder's exact pinned reference. `villa-embed` and `villa-rerank` run llama-server
  on the CPU, with no device, from the kyuz0 `vulkan-radv` toolbox image: that pin stays
  as a CPU runtime because moving it needs a signed manifest, and a move to any other
  digest fails the gate until the gate's `keptCPURuntimePin` moves with it.

- Inference client gate (`TestInferenceReachedOnlyThroughClient`, ADR-0014): call
  llama-server only through `inferenceClient(cfg)` / `inNetworkInferenceClient(cfg)`
  (`cmd/villa/inference.go`). A read of `InferenceSecret`, an address accessor or a
  route literal elsewhere fails the build unless the gate lists the file with a reason.

- `--json`/dashboard contracts are byte-frozen by golden tests (`testdata/*.golden*`).
  Evolve append-only + schema-bump; refreeze intentionally with `go test … -update`, and read
  the diff: a golden that changed in a way you cannot explain is a regression. `internal/status`
  (the read-model the CLI and dashboard both fold) must not import a store package; projection
  from a store into a `status` type happens in `cmd/villa` and is wired through `Deps`.

- Offload is offload-asserting, never liveness: a silent/partial CPU fallback is a FAIL
  (`ResidencyProof`), never a false-green.

- ROCm 10.0 is the only inference backend (ADR-0048). `inference.BackendFor` resolves `""`, `"rocm"` and `"rocm-10.0"`, and every other name fails closed. `"rocm"` is the default's name, not a version (ADR-0022). `config.LoadVilla` reads a removed name (`rocm-7.2.4`, `rocm-6.4.4`, `rocm-6.4.4-rocwmma`, `vulkan`) as `rocm` and records it in `VillaConfig.RemovedBackend`. A save keeps writing the removed name until a `stackapply.Transact` commits the migration: it saves `backend = "rocm"`, restarts `villa-llama` and runs the residency proof even when no unit file changed, and a failed proof rolls back and re-saves the removed name. `villa up` and `villa restart` run that migration first (`stackapply.MigrateRemovedBackend`), a swap verb that applies a change commits it too, and doctor's `backend` finding WARNs until then. There is no `villa backend set`, no `villa bench --ab` and no `config set backend=`. No unit runs Vulkan: `villa-image` and `villa-stt` moved to villa-built ROCm 10.0 images (#474, #475, ADR-0052), and #476 removed the offload scrapes' Vulkan branches.

## Project

**VillaStraylight**

VillaStraylight is a self-hosted, local AI server stack for privacy-conscious power users who want a ChatGPT/Claude-class experience running entirely on their own hardware. A single Go CLI (`villa`) auto-detects the host hardware, recommends suitable models and configuration, generates Podman Quadlet units, and orchestrates a stack of OSS AI services (local inference, chat UI, and a control dashboard). It is initially tuned for AMD Strix Halo on Fedora Workstation 44 and 45, with macOS/Apple Silicon planned later.

Core value: run a capable local AI workspace that works after install. Hardware-aware setup picks the right models and config so inference, chat, and the control dashboard come up healthy on the user's machine, with zero data leaving the box.

### Constraints

- Tech stack: the `villa` binary is Go (CLI, detection, orchestration, dashboard server, and the bind-mounted `websafe-serve` / `inferproxy-serve` / `tools-serve` / `gateway-serve` helpers): one static, CGO-free binary, easy self-hosted distribution. Other first-party code may be any language when it integrates through that binary: villa ships it (embedded or sha256-pinned), runs it, renders its config from `config.toml`, proves it, and runs it on a pinned runtime (ADR-0046).
- Orchestration: Podman (rootless) via Quadlet/systemd units, native to Fedora; no Docker dependency.
- Platform (v1): Fedora Workstation 44 and 45 (the tested set) on AMD Strix Halo only. Architecture must not hard-code assumptions that block a later macOS/Apple-Silicon/Metal inference backend.
- Inference: llama.cpp `llama-server` on ROCm 10.0, the only inference backend (ADR-0048), with the OpenAI-compatible API as the integration contract.
- Privacy/Security: Strictly local by default; no telemetry from first-party components; outbound limited to image/model pulls and the on-command image builds (`villa sandbox build`, `villa build`, ADR-0052); the coding agents villa launches run with their telemetry off, shown by a capture per vetted version (ADR-0039), with one disclosed exception: Crush's release check against `api.github.com` (#389), or none with `villa code --offline` (captured for all three agents).
- Performance: Setup must produce a configuration that runs on the detected hardware (right model size/quant/context for the memory envelope); "runs healthy after install" is the bar.
- Integration-first: Reuse mature OSS (Open WebUI, llama.cpp, Qdrant, SearXNG); build only the control plane.

## Technology stack

### Languages

- Go 1.26.11 - All first-party code: the `villa` CLI (`cmd/villa/`), hardware detection, recommendation engine, Podman/Quadlet orchestration, dashboard server, and the OpenAI-compatible inference client. The binary stays Go and static; first-party code in another language is allowed only on ADR-0046's terms.
- HTML / CSS / JavaScript - The no-build, embedded control-dashboard single-page UI (`internal/dashboard/assets/dashboard.html`, `dashboard.css`, `dashboard.js`). Served verbatim via `go:embed`; there is no JS toolchain/bundler in the `villa` path.
- TOML - Persisted CLI configuration format (`$XDG_CONFIG_HOME/villa/config.toml`).
- JSON - The embedded model catalog (`internal/catalog/seed.json`), the ROCm pin policy (`internal/preflight/rocm-policy.json`), and golden test fixtures.

### Runtime

- Go 1.26.11 (from `go.mod`). Compiles to a single static binary `villa`.
- Target host OS: Fedora Workstation 44 and 45 (Linux kernel >= 6.18.4) on AMD Strix Halo (gfx1151). The binary is the control plane; AI workloads run as rootless Podman containers under the user systemd manager.
- Go modules (`go.mod` / `go.sum`).
- Lockfile: present (`go.sum`).
- Module path: `github.com/MatrixMagician/VillaStraylight`.

### Frameworks

- `github.com/spf13/cobra` v1.10.2 - CLI command tree for `villa` (`cmd/villa/root.go` + per-verb files). Subcommands: see the code map above; `newRoot` in `cmd/villa/root.go` is the single authoritative list.
- Go standard `testing` package - The only test framework. Table-driven tests, `httptest` servers, and byte-for-byte golden fixtures (`cmd/villa/testdata/*.golden*`, `internal/orchestrate` rendered-unit goldens, `internal/metrics/testdata/slots.json`). No third-party assertion or mocking library; seams are injected `func` fields.
- `go build` / `go test` / `go vet` / `gofmt` via `Makefile`.
- `golangci-lint` v2 (config `.golangci.yml`, v2 format) - run by CI on PULL REQUESTS ONLY, limited to NEW issues. Keep the pull_request restriction: `only-new-issues` has no base to diff against on a push event, silently degrades to linting the whole tree, and then fails on that same backlog. `make lint` mirrors that gate locally at the SAME pinned version (`.golangci-version`), diffing against `LINT_BASE` (default `origin/main`); `make LINT_ALL=1 lint` lints the whole tree, and the tree is clean, so the
  new-issues gate is a floor to hold and there is no backlog behind it. Do not reintroduce a backlog.

### Key dependencies

Four direct dependencies, and five indirect. Everything else the control plane
needs comes from the standard library: the dashboard routes on `net/http`'s mux,
host detection reads procfs and sysfs, and the guided install is a stdin prompt
loop. The count is deliberate: a fifth direct dependency needs an argument beyond
convenience.

- `github.com/spf13/cobra` v1.10.2 - CLI framework (see above).
- `github.com/BurntSushi/toml` v1.6.0 - Marshal/unmarshal of `config.toml` (`internal/config/villaconfig.go`). No string interpolation (mitigates injection on write).
- `github.com/microcosm-cc/bluemonday` v1.0.27 - HTML sanitiser for the web-search guard layer (`internal/websafe/sanitize.go`): strips all markup from fetched, untrusted page content before it reaches the model.
- `golang.org/x/text` v0.39.0 - Unicode normalisation (NFKC) in the same guard layer, so an injection cannot hide behind confusable or zero-width characters.
- Indirect: `spf13/pflag` (via cobra), `inconshreveable/mousetrap` (cobra Windows helper), `aymerick/douceur` + `gorilla/css` + `golang.org/x/net` (via bluemonday).

### Configuration

- TOML file at `$XDG_CONFIG_HOME/villa/config.toml` (resolved via `os.UserConfigDir`). Defined by `VillaConfig` in `internal/config/villaconfig.go`.
- Core fields: `model`, `quant`, `ctx` (a `model swap` resets it to the target's `default_ctx` when the target does not fit at it, ADR-0024), `speculation` (`off`/`ngram`/`draft`, unset renders
  off; written by `villa speculation set`, never `config set`), `vision` (bool,
  absent renders no projector flag; written by `recommend --save`/`install` and by
  `model swap` for its target, ADR-0023, each of which pulls the projector first), `backend` (default `rocm`, which is ROCm 10.0; `rocm-10.0` names the same image and nothing else resolves, ADR-0048. A removed name loads as `rocm` with `RemovedBackend` set and is rewritten by the next transaction. No `config set` key writes it. `internal/catalog/seed.json`'s per-entry `backend_default` OVERRIDES `recommend.defaultBackend`, so the two must be kept in step), `catalog_path`, `dashboard_port` (default `8888`), `chat_port` (default `3000`). The subsystem fields (`memory_enabled`/`embedding_*`/`reranker` (the memory stack's reranker gate, read as `subsystem.RerankOn`, written by `install` once the weights are staged, ADR-0028), `coding_mode`/`coder_*`, `agent_enabled`, `web_search_*`), `resident []ResidentModel`, and the v1.11 fields (`tools_mode` written by `tools-mode enter|exit` and `install --workspace-agent`; `workspace_agent` by `install --workspace-agent`; `workspace []string` by `workspace add|remove`; `sandbox_memory` default `4g` and `sandbox_cpus` default `4`, hand-edited, read at task launch) are all `omitempty`; `VillaConfig` in `internal/config/villaconfig.go` is the list, not this line. The gateway fields (ADR-0049) are `gateway` (the gate, written by `install --gateway`, never self-healed), `gateway_secret` (the gateway's own bearer, never the inference key, generated with the gate by `install` or the next stack apply) and `gateway_port` (default `8079`, hand-edited; while the gate is on the resident port allocator skips it and the render refuses it on the primary's or a slot's port); the secret and the port are dropped from the file while the gate is off. No `config.toml` key holds a layout or a skill approval: `layouts.json` and `skills.json` are jsonstore documents under the data root, and the skills themselves sit under `$XDG_CONFIG_HOME/villa/skills/`. `inference_secret` (GHSA-qxg9, ADR-0011) is the one exception to "opt-in only": it is generated once via `config.GenerateInferenceSecret` and persisted UNCONDITIONALLY (inference has no opt-in gate, unlike `web_loader_secret`/`searxng_secret`), on `install`'s first render and self-healed, before the render, by every stack apply (`internal/stackapply`, ADR-0013) for an existing config.toml that predates it (see `internal/orchestrate.InferenceSecretEnvFilePath`).
- Read-only by default: `LoadVilla` returns typed defaults when the file is absent; `SaveVilla` (invoked by `recommend --save` / model swap) writes strictly under the XDG dir with mode `0600`, dir `0700`, and a path-traversal guard. Self-heals zeroed dashboard/chat fields on load (never widens the bind off loopback).
- `internal/catalog/seed.json` - the seed model catalog (`//go:embed seed.json` in `internal/catalog/load.go`). Catalog has a schema version window; an external override path may be supplied via `catalog_path`.
- `internal/preflight/rocm-policy.json` - ROCm pin policy: image-tag allow/deny, kernel floor, firmware floor/deny, required `HSA_OVERRIDE_GFX_VERSION` (`//go:embed rocm-policy.json` in `internal/preflight/floors.go`).
- `internal/orchestrate/quadlet/*.tmpl` - Quadlet unit `text/template`s (`//go:embed quadlet/*.tmpl` in `internal/orchestrate/render.go`): one per service; `ls internal/orchestrate/quadlet/` is the list, not this line.
- `internal/dashboard/assets/` - embedded dashboard UI (`//go:embed all:assets` in `internal/dashboard/embed.go`); `dashboard.html` is parsed as an `html/template` shell (chat-link port injected), css/js served verbatim.
- `Makefile` targets: `help`, `run`, `build` (-> `./villa`), `build-static` (SC#4 CGO-free gate), `test`, `test-race`, `vet`, `fmt`, `fmt-check` (the gofmt gate), `lint`, `check` (fmt-check+vet+test+test-race), `dev-deploy` (dev host only: build-static, dashboard restart, doctor), `govulncheck`, `ci`, `tidy`, `clean`.
- `.golangci.yml` - linter config (used by `make lint`).

### Platform requirements

- Go 1.26.11 toolchain.
- For end-to-end runtime testing: a Fedora host with rootless Podman, `systemctl --user`, and the AMD GPU stack (`/dev/dri` and `/dev/kfd`). Host probe tools used when present: `rocminfo`, `rpm`, `setsebool`, `loginctl`, `journalctl`.
- Fedora Workstation 44 and 45 on AMD Strix Halo (gfx1151), kernel >= 6.18.4, linux-firmware >= 20260110 (firmware 20251125 explicitly denied for ROCm).
- Rootless Podman v5 or v6 (the tested majors; PRE-02 warns on a newer one) with the user socket/manager; user lingering enabled (`loginctl enable-linger`) so Quadlet services survive logout/reboot.
- Strictly local; no telemetry from first-party components.

### Container images standardized on

| Purpose | Image | Source file |
|---------|-------|-------------|
| Inference (ROCm 10.0, the only backend, ADR-0048) | `docker.io/kyuz0/amd-strix-halo-toolboxes:rocm-10.0@sha256:7f6a1a4a…9529453` | `internal/inference/backend_rocm.go` |
| Chat UI (Open WebUI) | `ghcr.io/open-webui/open-webui:main@sha256:1a6399d2…8dc8b924` | `internal/orchestrate/openwebui.go` |
| Speech-to-text (whisper.cpp v1.9.6, ROCm 10.0, villa-built; ADR-0030, ADR-0052) | `localhost/villa-stt:v1.9.6@sha256:a7779821…2c63129` (this host's build; `villa build voice`) | `internal/orchestrate/voice.go`, `build/whisper/` |
| Text-to-speech (Kokoro-FastAPI, CPU; ADR-0030) | `ghcr.io/remsky/kokoro-fastapi-cpu:v0.9.0@sha256:7f9a2569…7d9f2985` | `internal/orchestrate/voice.go` |

The table is not exhaustive: the memory, web-search, extractor and image units pin their
images in `internal/orchestrate/{memory,searxng,websafe,extract,image}.go`, and
`pins.Table()` (`internal/pins/pins.go`) is the enumerable list of every pinned component.

## Conventions

### Naming patterns

- Tests mirror their source file: `backend.go` -> `backend_test.go`. Topic-grouped
  check files in `internal/preflight`: `checks_gpu.go`, `checks_memory.go`,
  `checks_podman.go`, `checks_linger.go`, `checks_resources.go`.
- `live*Deps` constructors wire a pure core's `Deps` struct to the real host;
  they live in `cmd/villa` and are the only place host I/O is bound.
- `fake*Deps` types are test doubles for those same `Deps` structs.
- `*ForTest` helpers (`GTTUsedBytesForTest`, `rocmMarkersForTest`) expose one
  internal seam to tests in another package without widening the real API.
- Typed `Optional` wrappers instead of bare zero values: `detect.Bytes`/`Str`/`Int`/
  `Bool` are aliases of `Optional[T]` (`internal/detect/value.go`), so "unknown" is
  a distinct state from "zero". Typed-Unknown degradation depends on that.
- The golden `-update` flag is a package-level `var update = flag.Bool("update", …)`
  per test package (`cmd/villa/detect_test.go`, `internal/orchestrate/render_test.go`).

### Code style

- `gofmt` (`make fmt` runs `gofmt -w .`). Tabs, standard Go layout.
- `goimports` enforced via `.golangci.yml`: imports are grouped and ordered.
- Linters: the golangci-lint v2 defaults (`errcheck`, `govet`, `ineffassign`,
  `staticcheck`, `unused`) plus `misspell` and `revive`. `revive` is the noisiest
  of them; the tree is currently clean, and new code is expected to satisfy it.
- The exclusion rules are both scoped to `_test.go`: `errcheck` is disabled there,
  and so is `revive`'s `unused-parameter` (test doubles must keep the seam's
  parameter names to satisfy a fixed `Deps` signature).
- `make lint` runs the pinned linter via `go run …@$(GOLANGCI_VERSION)`, where the
  version comes from `.golangci-version`. That file is the single place the pin lives,
  and the CI workflow reads it too, so a contributor's distro package cannot disagree
  with CI about what is clean. There is deliberately NO fall back to `go vet`: the old
  target was `command -v … && golangci-lint run || (echo "not found" && go vet)`,
  and in `A && B || C` a FAILURE of B runs C, so any finding printed "golangci-lint
  not found" and exited 0 behind a passing vet. The gate could never fail and it
  misreported why, which is worse than having no gate.
  Do not reintroduce that shape.

### Core architectural conventions

#### Pure-core + injectable-seam

- Pure logic lives in `internal/*` cores that do no host I/O of their own: they
  take typed input and return typed values, never printing and never calling `os.Exit`.
- Host effects (exec, Unix sockets, `/sys`, filesystem) are injected via a `Deps`
  struct of `func` fields, wired to the real host by a `live*Deps()` closure in `cmd/villa`.
- `internal/orchestrate` is the intentionally impure orchestration module: it
  shells to `podman`/`systemctl` and writes Quadlet units. It is no longer the only
  first-party code that touches the filesystem: `internal/pathsafe` is the shared
  filesystem seam (path containment, XDG data-root resolution, atomic writes) and
  `internal/jsonstore` the JSON-document persistence layer on top of it, used by
  `benchstore`, `verifystate` and the memory stores. Everything else routes through
  those two and does not call `os` directly.
- Consequence: every command is testable off-hardware by passing a `fake*Deps`.

### Error handling

- Return errors up; wrap with context using `fmt.Errorf("...: %w", err)`. Only the
  command tier turns an error into an exit code.
- Fail closed on untrusted input (a hand-edited config, an unknown backend
  string): return an actionable error, never a silent default or fallback.
- Refuse-with-remediation in preflight: every non-PASS `CheckResult` carries a
  `Remediation` hint and a `Provenance` string, so a refusal always tells the user
  what to do next and where the finding came from.

### Comments

- Every file opens with a package- or file-level doc comment stating its role and
  the invariant it upholds. Match that density when adding a file.
- Decision/requirement IDs (`D-NN`, `REQ-*`, `SC#N`, `GUARD-NN`, `PRIV-NN`) are the
  canonical cross-reference between code, tests and docs; carry them through.
- Test functions carry a doc comment naming the invariant being guarded, so a
  failure names the promise that broke.

### Function & module design

- `Deps` struct injection: a command's host dependencies are a struct of `func`
  fields, not an interface hierarchy: one implementation live, one fake in tests.
- Thin cobra callers: `cmd/villa/*.go` commands parse flags, call one core, and
  render. Decision logic in a cobra `RunE` is a smell.
- Single polymorphism point: choose a concrete backend only via `BackendFor`.
- Exports: package APIs are deliberately narrow; test-only access goes through a
  `*ForTest` helper rather than exporting the real symbol.

## Architecture

> Full layered system diagram: `docs/ARCHITECTURE.md`.

### Component responsibilities

| Component | Responsibility | File |
|-----------|----------------|------|
| Command tier | Cobra surface, flag parsing, exit codes, rendering, `live*Deps` wiring | `cmd/villa/*.go` |
| detect | Probe host -> typed-Unknown `HostProfile` (CPU, memory envelope, iGPU, kernel, ROCm readiness) | `internal/detect/detect.go` |
| recommend | Pure `Pick()` -> memory-fitting `Recommendation` (model/quant/ctx/backend) | `internal/recommend/recommend.go` |
| catalog | Embedded model catalog (`go:embed seed.json`) + external override w/ fallback | `internal/catalog/catalog.go`, `load.go` |
| gguf | The GGUF header + KV section reader, never the tensors: the witness the catalog's fit dimensions are cross-checked against (ADR-0007) | `internal/gguf/gguf.go` |
| preflight | Reusable host-prep gate -> `[]CheckResult` (BLOCK/WARN tiers, fail-soft) | `internal/preflight/preflight.go` |
| inference | Backend-neutral seam: `BackendFor`, `Backend` iface, offload/residency proof; `Client`, the one authenticated caller of llama-server (address, api key, every route; ADR-0014); `ProxyAllowed` and `GatewayTable.Decide`, the route decisions of the two relays | `internal/inference/*.go`, `client.go`, `proxy.go` |
| orchestrate | Render Quadlet units (pure) + reconcile + host-touching systemd seam | `internal/orchestrate/*.go` |
| stackapply | Stack apply: derive every render input from the config (served model, coding descriptor, resident slots), heal the inference secret, the gateway bearer while its gate is on (ADR-0049), and then crush.json's stale copy of the inference key (`HealAgentConfig`, ADR-0019), render, write what changed, stop and remove the registry units it no longer renders (`orchestrate.Orphans`, ADR-0035), reload; every unit-writing verb but install goes through it (ADR-0013). `Transact` is the swap transaction frame: stack lock, the resident delta and the busy guard, capture, apply, stop and removal of each dropped resident slot, restart of every changed running unit, the proven service and each added slot, proof of the served unit and of every slot it started or restarted, rollback (ADR-0015, ADR-0050) | `internal/stackapply/stackapply.go`, `transact.go` |
| backendswap | The `speculation set` / `tools-mode` swap changes: no-op test, guards, the field written; run through `stackapply.Transact` | `internal/backendswap/backendswap.go` |
| layout | Saved layouts (ADR-0050): the `layouts.json` store, `List`'s match marking, and `Apply`, one Change in `stackapply.Transact` that resolves and fit-checks the whole layout before anything is saved | `internal/layout/*.go` |
| bench | Pure throughput core: warmup, residency-checked runs, pp and tg kept separate; it measures the running backend and never switches it | `internal/bench/bench.go` |
| residentset | Pure `Admit()` -> `Plan`/`Refusal` for the resident model set (LRU evict, no host I/O); `model resident add|rm` run as Changes in `stackapply.Transact` (ADR-0050) | `internal/residentset/admit.go`, `cmd/villa/model_resident.go` |
| modelswap | Guarded `villa model swap` ordering core (shared by CLI + dashboard) | `internal/modelswap/modelswap.go` |
| status | Read-model aggregation -> frozen `Report` (shared by CLI + dashboard) | `internal/status/status.go` |
| doctor | Read-only health verdict: `Aggregate(cfg, Deps)` decides from the loaded config which subsystems it reports on, the unit drift plan, SBX-02 and tools/agent drift; its seams are raw reads plus the four proofs and the preflight gates (ADR-0017) | `internal/doctor/doctor.go`, `decide.go` |
| dashboard | Loopback-only stdlib-mux server folding `status` core + embedded SPA | `internal/dashboard/server.go`, `api.go` |
| metrics | Parsers for llama.cpp `/metrics` + `/slots` (pp/tg gauges, usage counters); the keyed scrape is `inference.Client`'s | `internal/metrics/llamacpp.go` |
| inprobe | The in-network curl-probe doctrine: exit-code mapping, typed-Unknown health mapping, TTL-bounded pair cache | `internal/inprobe/inprobe.go` |
| download | Model weight pull + shard handling | `internal/download/download.go` |
| config | Single source of truth: XDG `config.toml` load/save (`VillaConfig`) | `internal/config/villaconfig.go` |
| prove | The ONE cutover verdict the three transactional cores gate on | `internal/prove/prove.go` |
| residency | The residency-proof drive protocol (idle + under-load), seamed for tests | `internal/residency/residency.go`, `underload.go` |
| openwebui | The Open WebUI HTTP protocol, seamed at the transport; endpoint paths live here and nowhere else | `internal/openwebui/*.go` |
| subsystem | The optional-subsystem gates (`On` and its named `*On` accessors): is this subsystem on? Also the unit registry (`units.go`) | `internal/subsystem/subsystem.go` |
| verify | The verify family's shape: gate -> drive -> resolve -> exit code | `internal/verify/verify.go` |
| install | The whole install flow behind `Run(ctx, Deps, Opts) Result`: decisions, ordering, transaction, narration via `Emit` | `internal/install/*.go` |
| pins | The compiled-in, enumerable pin registry: schema, allowlist, fallback, serial floor | `internal/pins/pins.go` |
| pinstate | What THIS host runs: effective pins, retained tuples, serial, CheckedAt | `internal/pinstate/store.go` |
| pinresolve | The one answer to "what should this component run?": effective, else vetted | `internal/pinresolve/resolve.go` |
| manifest | The signed pin-manifest wire format; signature over VERBATIM published bytes | `internal/manifest/manifest.go` |
| manifestverify | Signature + monotonic serial + expiry: a signature proves authorship, not currency | `internal/manifestverify/*.go` |
| updatecheck | The read-only report, and the Reject that must not read as up-to-date | `internal/updatecheck/check.go` |
| updatefetch | The ONE outbound request a check makes; strictly on-command | `internal/updatefetch/fetch.go` |
| updateflow | The per-subsystem transaction: prove current -> capture -> mutate -> prove -> commit | `internal/updateflow/updateflow.go` |
| prune | Reference-counted image removal, the only image deletion in this project | `internal/prune/prune.go` |
| snapshotprune | Data-snapshot retention, the only snapshot deletion in this project | `internal/snapshotprune/snapshotprune.go` |
| workspace | The registered grant list: `Register`/`Remove`/`Registered`, typed refusals, fail-closed at registration | `internal/workspace/workspace.go` |
| approval | Pure Action × Mode × Taint table for a task's tool call: allow, ask, deny; deletion asks in every mode, and a tainted task's write or execute asks (ADR-0040); a pattern, not a proof | `internal/approval/approval.go` |
| taskstore | The task record, its state machine (`Exit(State)` is the one state -> exit-code map), the append-only log; never deletes | `internal/taskstore/*.go` |
| crushapi | The Crush server client + the bridge's one-object-per-line stdio protocol | `internal/crushapi/*.go` |
| grounding | The post-run claim audit: one completion per document, reports, never edits; a clean audit is "the auditor found none" | `internal/grounding/grounding.go` |
| backendswap.RunTools | The `tools-mode enter` / `exit` swap: a boolean axis, the ctx-floor fit guard, one real tool call in the proof (`liveToolsProve`) | `internal/backendswap/backendswap.go` |
| taskrun | The runner: one task at a time, hosted by the dashboard service; every decision through `approval`, every terminal state through `taskstore`; it stages the approved skills before the sandbox starts | `internal/taskrun/*.go` |
| skill | Approved skills (ADR-0051): the tree hash, `approve`'s refusals, `skills.json`, `Statuses`, and `Stage`, which copies each approved skill and keeps only a copy that matches its approved hash | `internal/skill/*.go` |
| inference.GatewayTable + orchestrate/gateway.go | The gateway (ADR-0049): the pure route decision (two routes, each id in two spellings, a 404 for an unknown id, no fallback), the `villa-gateway` unit with its table rendered as `--route` tokens, and the `gateway-serve` relay, which requires the gateway bearer and injects the inference key upstream | `internal/inference/proxy.go`, `internal/orchestrate/gateway.go`, `cmd/villa/gateway.go` |
| catalog.Image + inference.ImageOffloadVerdict | Image generation (ADR-0032): the compiled-in image table, the eager-loaded `villa-image` sd-server unit rendered from the seam's flags and device access, and the two-signal placement proof (any param byte in RAM is a FAIL) | `internal/catalog/image.go`, `internal/orchestrate/image.go`, `internal/inference/image_server.go`, `internal/inference/image_offload.go` |

Packages missing from the table (`memory`, `recall`, `agent`, `codingmode`, `websafe`,
`backup`, `usage`, `pathsafe`, `jsonstore`, `benchstore`, `verifystate`, `voice`, `eval`,
`evalstore`, `llm`, `stacklock`, `uninstall`, `busyguard`, `catalogadd`, `research`,
`toolserver`, `toolproof`) follow the same pure-core + `Deps` shape; see the code map above and `docs/ARCHITECTURE.md`.

### Pattern overview

- Pure cores, impure edges. Cores never call `os.Exit` and never print. They return typed values (`Recommendation`, `[]CheckResult`, `Verdict`, `Result`, `Report`); the command tier maps those to exit codes and tables/JSON.
- Single polymorphism point for inference backends. `inference.BackendFor(name)` is the only place a config `backend` string becomes a concrete implementation; everything else depends on the `Backend` interface.
- Config is the single source of truth. `config.toml` drives recommend -> orchestrate; Quadlet units are regenerated from config, never hand-edited as the authority.
- Honesty-by-construction. Every probe degrades to a typed `Unknown` (`detect.Bool`/`detect.Bytes`) -> WARN, which is DISTINCT from a confident negative -> FAIL. CPU fallback is never reported as success.
- Composition over re-implementation. `dashboard` composes `status` and `modelswap`; nothing forks a proven core. The residency proof, the Open WebUI protocol, the subsystem gates, the verify shape and install's decisions each have one home; extend it rather than copying it.
- A gate is answered once. The `subsystem` package's `*On` predicates (`MemoryOn`, `WebSearchOn`, `ImageOn`, …) are the only places a subsystem flag is read as a predicate; a test fails the build if that is bypassed. Enablement is a pure function of an already-loaded config, so one command cannot observe two answers in a single run.
- Every stack-mutating flow is transactional and holds the stack lock. Every swap runs in one frame, `stackapply.Transact` (ADR-0015), which takes the lock (ADR-0010) and restarts every changed running unit; `model resident add|rm` and `layout apply` run in it too (ADR-0050), so the frame also stops, starts and proves resident slots, and no verb carries a capture and rollback of its own for them; `villa install` (ADR-0003) AND `villa update` capture before mutating and restore on failure, reporting honestly when a rollback could not complete. `update` adds a step the swaps never needed: it proves the CURRENT state first, so a pre-existing failure is a refusal rather than an update failure villa did not cause.

- The image is not always the state being changed. Chat and memory own a mutable data volume (`subsystem.OwnsPersistentState`), so their update is a stopped window (stop -> snapshot -> mutate -> start) and their rollback restores the data as well as the pin. The stop is required: a volume exported from under a running service is a torn copy. A failed capture REFUSES, unlike the failed prune/cleanup that WARNs, because a capture failure happens before any mutation while cleanup happens after the update already succeeded.

- A pin has a vetted value and an effective value. The VETTED pin is compiled into `pins.Table`, a build-time fact that cannot be absent. The EFFECTIVE pin is in `pinstate`: what this host runs, a runtime fact that routinely is absent. They are separate packages because they FAIL differently; `pinresolve` is where they meet. Rendered units derive their image through `livePinnedRender`, never a constant; a test fails the build if any cmd verb calls `orchestrate.Render` directly.

- Checks are strictly on-command. Nothing polls for updates and no other verb checks opportunistically; `status` and `doctor` read the LAST RECORDED check and its age. This keeps "zero telemetry" unqualified. If checks ever become automatic, that claim must change with them.

### Layers, data flow & key abstractions

`docs/ARCHITECTURE.md` carries these in full: component diagram, data flow, key
abstractions, and the directory-structure rationale. The one-line shape: command
tier (`cmd/villa/*.go`) -> pure cores (`internal/*`) -> orchestration
(`internal/orchestrate`) -> the running OSS containers plus
`villa-dashboard.service`, networked over `villa.network` with models on
`villa-models.volume`. The unit set is `villa-llama` (plus one `villa-llama-<slug>`
per resident model, named by `orchestrate.ResidentUnitName`), `villa-openwebui`,
`villa-qdrant` + `villa-embed` (v1.3 RAG) + `villa-rerank` (the reranker on the embedder's pin, only with `reranker = true`, ADR-0028) + `villa-extract` (Apache Tika with OCR on its own `extractor` pin, only with `extractor = true`, ADR-0033), `villa-searxng` + `villa-websafe`
(v1.5 web search), and `villa-stt` + `villa-tts` (voice, ADR-0030: whisper-server on
ROCm 10.0, villa-built (ADR-0052), with `/dev/kfd` and `/dev/dri` only and its model
pre-staged in the models volume, and Kokoro on the CPU; one
gate, `voice_enabled`, one round-trip proof). The web-search pair bind-mounts the `villa` binary into a
distroless container, so those units need the CGO-free build the gate enforces. When
`subsystem.ImageOn`, the set also has `villa-image` (sd-server on ROCm 10.0, villa-built, ADR-0032, ADR-0052),
rendered after the web-search block and before `villa-inferproxy`. The tool server
(ADR-0042) adds `villa-tools-web` on `villa.network` only and `villa-tools-recall` on
`villa-closed.network` only, each under its derived gate, after the voice units; both
bind-mount the `villa` binary on the websafe pin and publish no host port. The gateway
(ADR-0049) adds `villa-gateway` under `subsystem.GatewayOn`, rendered after the tool
units and before `villa-sandbox.network`: it joins `villa-closed.network` only,
bind-mounts the `villa` binary on the websafe pin, and publishes one loopback port,
`127.0.0.1:<gateway_port>` (default 8079), onto its container port 8094. The
v1.11 workspace agent adds one long-lived unit, `villa-sandbox.network`
(`Internal=true`), rendered UNCONDITIONALLY like `villa.network`, and, when
`subsystem.SandboxOn`, a managed `villa-inferproxy` unit (issue #199 / GHSA-gvp9,
ADR-0011): `villa-llama` and every resident slot join `villa-closed.network` ONLY
(ADR-0043), keeping their loopback publish, so inference has no route off-box and
never joins the sandbox network; `villa-inferproxy` joins `villa-closed.network` and
`villa-sandbox.network`, both `Internal=true`, forwarding ONLY `POST
/v1/chat/completions` and `GET /v1/models` to `villa-llama`'s bare root and
injecting the real `LLAMA_API_KEY` bearer on that leg, so a task's
own request never needs a valid key of its own. `villa-closed.network`
(`Internal=true`, ADR-0036) also renders unconditionally, last: `villa-llama`, the
resident slots, `villa-qdrant`, `villa-embed`, `villa-rerank`, `villa-extract`,
`villa-stt`, `villa-tts`, `villa-image`, `villa-tools-recall` and `villa-gateway` join it and nothing else, so they have no
route off-box; Open WebUI joins both it and `villa.network`. An in-network probe runs
on its target's network (`probeCurl` takes it; inference and the proxy are probed on
`villa-closed`, while `verify agent`'s egress control stays routed and uses Open
WebUI's `/health` as its sanity target), and doctor's `networks` finding compares the
running containers and networks with the rendered units. `villa-image` carries no
security option (#343, re-measured on ROCm in #474); the ROCm chat units keep
`seccomp=unconfined`. No container unit for the task
itself: each task is one `podman run --runtime=krun` named `villa-task-<id>`,
rendered by `orchestrate.RenderSandboxRun`, which bind-mounts the `villa` binary
the same way (the second thing that needs the CGO-free build) and, when the launch
staged an approved skill, adds one read-only volume at `/skills` and passes the bridge
`--skills-path /skills` (ADR-0051); with none staged it adds neither.

Persistent state lives in `config.toml` (the single source of truth) and in on-disk
Quadlet units regenerated from it. Cores hold no global mutable state; the dashboard
server holds `sync` mutexes: `swapMu` serializes model switches and `usageMu` guards
the cumulative-usage write.

### Entry points

- Location: `cmd/villa/main.go` -> `newRoot().Execute()`.
- Triggers: user CLI invocation.
- Responsibilities: build the cobra tree (`cmd/villa/root.go`), dispatch to the per-subcommand `run*` function, map returned error to exit 1.
- Location: `internal/dashboard/server.go` (`NewServer`), launched as a user systemd unit (`villa-dashboard.service`).
- Triggers: `villa dashboard` / boot via systemd.
- Responsibilities: loopback-only `net/http` server folding the shared `status` read-model + embedded SPA.

### Architectural constraints

- Backend literals are seam-locked. Container image/device/`podman`/marker literals MUST live in `internal/inference/` (and `internal/detect/gpu_amd.go`), except in the files the gate's allowlist names (managed-service image literals in `internal/orchestrate`, fixed-arg podman lifecycle calls). Enforced by `TestSeamGrepGate` (`internal/inference/seam_test.go`) over both `internal/` and `cmd/villa`.
- Impurity is confined to named seams. Host commands run through the `Deps` seams wired in `cmd/villa` and the few internal edges that own one (`orchestrate/systemd.go`, `inference/runner_podman.go`, `detect/gpu_amd.go`, `preflight/exec.go`, `inprobe`); a pure core never imports `os/exec`. Unit writing in `WriteUnits`; all other filesystem access goes through `internal/pathsafe` (containment + atomic writes) and `internal/jsonstore`. Render/Reconcile must stay pure, and a core must not reach for `os` directly.
- No silent CPU fallback. Offload assert requires BOTH log-scrape AND sysfs GTT-delta; an unevaluable signal -> WARN, a confident absence -> FAIL.
- Loopback-only binds. Dashboard binds `127.0.0.1` via `net.JoinHostPort`; never `:port`/`0.0.0.0` (PRIV-01, `internal/dashboard/server.go`).
- No shell interpolation. All host commands are fixed-arg `exec.Command`; model names are catalog-resolved, never shell-interpolated.
- `--json`/dashboard contracts are byte-frozen. Evolve append-only + bump schema version; golden tests guard them (`cmd/villa/testdata/*.golden*`: most end `.golden`, a couple `.golden.json`; nothing ends `.json.golden`).
- No telemetry. First-party components emit none; outbound limited to image/model pulls (asserted in `status`). A coding agent villa launches gets a launch contract in code (`internal/agent`): the environment variables are the control that holds, since a project-level settings file can loosen a settings-only opt-out. A change to an agent's pinned version or launch env needs a fresh interactive capture (`docs/prototype/qwen-code/`, `agent_capture.py`).
- Single static binary. No Podman full-bindings dependency; Podman is controlled only through its fixed-arg CLI.

### Error handling

- Typed-Unknown degradation: missing tool / unparseable output -> `Unknown` -> WARN, never a false hard block (`internal/preflight`, `internal/detect`).
- Typed tool errors: `orchestrate.ErrToolNotFound` (missing binary -> soft) vs `ErrCommandFailed` (ran non-zero with no output -> hard) (`internal/orchestrate/systemd.go`).
- Transactional rollback: any mutate error or non-pass prove -> verbatim restore, plus the stop and removal of every resident slot the change added, with honest rollback-incomplete reporting (`internal/stackapply/transact.go`).

## Agent skills

### Issue tracker

GitHub Issues on `MatrixMagician/VillaStraylight`, via the `gh` CLI. See `docs/agents/issue-tracker.md`.

### Triage labels

The five canonical roles, each label string equal to its name. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: one `CONTEXT.md` + `docs/adr/` at the repo root. See `docs/agents/domain.md`.
