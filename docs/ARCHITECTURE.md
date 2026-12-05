# Architecture

## System overview

VillaStraylight is a single static Go CLI, `villa` (`cmd/villa`), that is the
**control plane** for a strictly-local AI stack on an AMD Strix Halo (gfx1151) /
Fedora host. It detects the host hardware, recommends a memory-fitting
model/quant/context from a versioned catalog, runs a host-readiness preflight before
an install, renders rootless **Podman Quadlet** units from a single config source of
truth, and orchestrates two integrated OSS containers, **llama.cpp `llama-server`**
(OpenAI-compatible inference on **ROCm 10.0**, the only inference backend,
ADR-0048) and **Open WebUI** (chat), plus a native, loopback-only Go **control
dashboard**. The Go code is the orchestrator only; the AI services are integrated
upstream images, never rebuilt. The architectural style is a **layered pipeline of pure
cores behind injectable host seams**: every package that makes a decision (`detect`,
`recommend`, `preflight`, `inference.BackendFor`, `orchestrate.Render`,
`orchestrate.Reconcile`, `stackapply`, `status`, `modelswap`, `backendswap`, `bench`,
`residentset`) is a pure, table-testable library that returns a typed value; all
host-touching effects (sysfs reads, `podman`, `systemctl`, HTTP probes, downloads,
file writes) are injected as function seams or confined to a small number of
clearly-marked impure files. The command layer (`cmd/villa`) is the only place that
prints, maps verdicts to exit codes, and calls `os.Exit`.

Since **v1.1**, the backend is a first-class seam. A single resolver,
`inference.BackendFor(cfg.Backend)`, maps the persisted `backend` string to a
`Backend` implementation and is the **only** place a concrete backend is chosen.
`""`, `"rocm"` and `"rocm-10.0"` all resolve to ROCm 10.0, the only inference backend
(ADR-0048). The resolver **fails closed**: any other value returns an actionable
error, never a silent default. Every inference call site depends on the `Backend`
interface, so the image, the device-passthrough args, the runtime flags, and the
offload-residency markers each have one home.

A backend name that ADR-0048 removed (`rocm-7.2.4`, `rocm-6.4.4`,
`rocm-6.4.4-rocwmma`, `vulkan`) never reaches the resolver. `config.LoadVilla` reads
it as `rocm` and records it in `VillaConfig.RemovedBackend`, and a save keeps writing
the removed name until a swap transaction commits the migration (see
[Data flow](#data-flow)).

**Typed-Unknown** is a contract every package shares: every detected signal is a
`detect.Bytes`/`detect.Bool`/`detect.Int`/`detect.Str` carrying a `Known` flag and
provenance, so "could not measure" is always distinct from a legitimate zero. This
propagates into the PASS / WARN / FAIL verdict vocabulary shared by `preflight`,
`inference`, `status`, `backendswap`, and `bench`: an unevaluable check degrades to
WARN rather than a false pass or a false hard-block. Since v1.1 this verdict is also
**backend-neutral**: offload-assert keys on the active backend's
`ResidencyProof()` markers, so CPU fallback is classified FAIL regardless of
backend, never a false-green.

As of **v1.8**, a pin is two values. Every component the
stack runs is pinned by digest, and those pins used to be compile-time constants, so
"what villa vetted" and "what this host runs" could not differ and could not be
distinguished. They are now separate: the **vetted** pin is compiled into `pins.Table`
and cannot be absent, the **effective** pin lives in `pinstate` on the host and
routinely is, and `pinresolve` is the single place they meet. `villa update` is the
verb that moves one to the other, transactionally, proving each subsystem before and
after it changes it. The same typed-Unknown discipline governs its report: a check
that could not be conducted is a `Reject`, which is a different claim from "you are up
to date" and is never rendered as one.

As of **v1.11**, the stack also does work on files. A **task** is one
instruction run against one registered **workspace** inside a per-task libkrun
microVM (`podman --runtime=krun`) that mounts that folder read-write and joins an
internal network reaching the served model and nothing else. These packages carry
it, all pure-core: `workspace` (the grant list and its refusals), `approval` (the
Action × Mode table, the deletion pattern, the auto-mode allowlist), `taskstore`
(the record, its state machine, the log), `crushapi` (the Crush server client and
the bridge's stdio protocol), `grounding` (the post-run claim audit) and `taskrun`
(the runner). `tools-mode enter|exit` needed no package of its own: it is
a swap with a boolean axis (`backendswap.RunTools`). The runner lives inside
`villa-dashboard.service`, not in a unit of its own: it is already the long-lived
villa process, the dashboard's Tasks panel needs the task state in-process, and a
separate unit would need an approve/deny IPC between two villa processes. `villa
work` and `villa task` are HTTP clients of that runner over the loopback API and
never a second copy of it. The task's exit code comes from the record's terminal
state alone: `done` is `0`, `flagged` is `2`, everything else is `1`.

The trust boundary, each control with the test that holds it, and the known gaps are in [THREAT_MODEL.md](THREAT_MODEL.md). Vulnerability reporting is in [SECURITY.md](../SECURITY.md).

## Component diagram

```mermaid
graph TD
    CLI["cmd/villa (cobra CLI)<br/>detect · recommend · preflight · model · install<br/>up · down · restart · logs · status · dashboard<br/>backend · bench · eval · update · uninstall"]

    CLI --> detect["internal/detect<br/>HostProfile probe (typed-Unknown)<br/>+ ROCm readiness"]
    CLI --> catalog["internal/catalog<br/>embedded model catalog + fit dims"]
    CLI --> recommend["internal/recommend<br/>Pick: memory-fitting model (pure)"]
    CLI --> preflight["internal/preflight<br/>host-readiness checks (pure)<br/>+ ROCm gate (rocm-policy.json)"]
    CLI --> download["internal/download<br/>verified resumable GGUF pull<br/>+ Fetch (checksum learned, ADR-0041)"]
    CLI --> catalogadd["internal/catalogadd<br/>catalog add: pinned URL → entry (pure, ADR-0041)"]
    catalogadd --> catalog
    catalogadd --> gguf
    CLI --> config["internal/config<br/>config.toml store (0600)"]
    CLI --> orchestrate["internal/orchestrate<br/>Render → Reconcile → WriteUnits + systemd seam"]
    CLI --> stackapply["internal/stackapply<br/>stack apply: config → render input → heal secret<br/>→ render → stop + remove orphans → write changed → reload (ADR-0013, ADR-0035)<br/>+ swap transaction frame Transact (ADR-0015)"]
    stackapply --> orchestrate
    stackapply --> catalog
    CLI --> modelswap["internal/modelswap<br/>guarded swap core"]
    CLI --> residentset["internal/residentset<br/>resident-set admission control (pure)"]
    CLI --> backendswap["internal/backendswap<br/>speculation / tools swap changes"]
    CLI --> bench["internal/bench<br/>honest throughput core (pure)"]
    CLI --> status["internal/status<br/>read-model aggregation"]
    CLI --> dashboard["internal/dashboard<br/>loopback dashboard"]
    CLI --> updateflow["internal/updateflow<br/>per-subsystem transaction (pure)<br/>prove current → capture → mutate → prove → commit"]
    CLI --> updatecheck["internal/updatecheck<br/>the read-only report (pure)"]
    CLI --> pinresolve["internal/pinresolve<br/>vetted vs effective, resolved"]

    recommend --> detect
    recommend --> catalog
    preflight --> detect
    preflight --> gguf["internal/gguf<br/>header + KV section only<br/>the catalog's witness (ADR-0007)"]
    download --> gguf
    catalog --> gguf
    CLI --> resolver["inference.BackendFor(name)<br/>single fail-closed resolver"]
    resolver --> brc["backendROCm<br/>(ROCm 10.0)"]
    brc -.implements.-> inference["internal/inference<br/>Backend / Runner / ResidencyProof seam"]
    orchestrate --> inference
    orchestrate --> config
    modelswap --> catalog
    modelswap --> config
    modelswap --> download
    modelswap --> orchestrate
    residentset -.cmd composes.-> recommend
    residentset -.cmd composes.-> orchestrate
    backendswap -.cmd composes.-> orchestrate
    backendswap -.cmd composes.-> config
    status --> orchestrate
    status --> inference
    status --> detect
    dashboard --> status
    dashboard --> modelswap
    dashboard --> metrics["internal/metrics<br/>llama-server /metrics + /slots parsers"]
    CLI --> infclient["inference.Client<br/>the one authenticated caller of llama-server<br/>(address + api key + every route, ADR-0014)"]
    infclient --> metrics
    infclient --> llm["internal/llm<br/>OpenAI wire protocol (chat route)"]
    infclient -.health, models, props, metrics, slots, chat.-> llama
    dashboard --> taskrun["internal/taskrun<br/>the runner: one task at a time<br/>(lives in villa-dashboard.service)"]
    CLI -.loopback task API.-> dashboard
    CLI --> workspace["internal/workspace<br/>the grant list + its refusals (pure)"]
    taskrun --> taskstore["internal/taskstore<br/>task record + state machine + log"]
    taskrun --> approval["internal/approval<br/>Action × Mode table (pure)"]
    taskrun --> grounding["internal/grounding<br/>post-run claim audit (pure)"]
    taskrun --> crushapi["internal/crushapi<br/>Crush server client + bridge stdio protocol"]
    taskrun -.podman run --runtime=krun.-> sandbox["villa-task-&lt;id&gt; microVM<br/>villa sandbox-bridge → crush server"]
    sandbox -.villa-sandbox network.-> inferproxy["villa-inferproxy<br/>forwards 2 routes only, injects the real<br/>LLAMA_API_KEY bearer (GHSA-gvp9, ADR-0011)"]
    inferproxy -.villa-closed.network.-> llama
    gateway["villa-gateway<br/>routes /v1 by the request's model, own bearer,<br/>loopback publish (ADR-0049)"] -.villa-closed.network.-> llama
    gateway -.villa-closed.network, per resident model.-> resident["villa-llama-&lt;slug&gt;"]
    stackapply["internal/stackapply<br/>the one stack apply (ADR-0013)"] --> catalog
    stackapply -.catalog.Image → ImageServe.-> orchestrate
    orchestrate -.image.container.tmpl, ImageServerArgs + ImageGPUAccess from the seam.-> image["villa-image<br/>sd-server (stable-diffusion.cpp, ROCm 10.0, villa-built)<br/>eager-loaded, proven by inference.ImageOffloadVerdict (ADR-0032, ADR-0052)"]
    owui -.automatic1111 engine, villa-closed.-> image
    orchestrate -.tools.container.tmpl, the villa-websafe base image, villa binary bind-mounted.-> toolsweb["villa-tools-web<br/>villa tools-serve --set web: GET /web/search<br/>on villa.network only (ADR-0042)"]
    orchestrate -.tools.container.tmpl.-> toolsrecall["villa-tools-recall<br/>villa tools-serve --set recall: GET /recall/search<br/>on villa-closed.network only, scoped by X-Villa-User-Id (ADR-0042)"]
    owui -.TOOL_SERVER_CONNECTIONS in a 0600 env file.-> toolsweb
    owui -.TOOL_SERVER_CONNECTIONS in a 0600 env file.-> toolsrecall
    stackapply -.heal: bearers, tools/*.env, recall scope.-> toolsrecall

    pinresolve --> pins["internal/pins<br/>VETTED pins, compiled in"]
    pinresolve --> pinstate["internal/pinstate<br/>EFFECTIVE pins + retained previous"]
    updatecheck --> pinresolve
    updatecheck --> manifestverify["internal/manifestverify<br/>ed25519 + serial + expiry + allowlist"]
    manifestverify --> manifest["internal/manifest<br/>pin-manifest wire format"]
    updatecheck -.composes.-> updatefetch["internal/updatefetch<br/>the ONE outbound GET"]
    updateflow --> pinstate
    updateflow -.cmd composes.-> orchestrate
    updateflow -.cmd composes.-> prune["internal/prune<br/>reference-counted image removal"]
    updateflow -.cmd composes.-> snapshotprune["internal/snapshotprune<br/>data-snapshot retention"]
    orchestrate --> pinresolve

    orchestrate -.writes.-> quadlet["~/.config/containers/systemd<br/>*.container/.network/.volume"]
    orchestrate -.systemctl --user.-> systemd["rootless user systemd"]
    inference -.podman run.-> llama["llama-server (ROCm 10.0, gfx1151)"]
    systemd -.-> owui["Open WebUI"]
    systemd -.-> dashsvc["villa dashboard service"]
```

Backend resolution goes through the single
`inference.BackendFor(name)` resolver (`internal/inference/backend.go`), which is
fail-closed; every other site depends on the `Backend` interface, never on the concrete
`backendROCm`. The only files permitted to hold imperative backend
literals (the container image digest, `/dev/kfd` and `/dev/dri` device passthrough,
`--group-add keep-groups`, the loopback publish, the mandatory `llama-server` flags, and
the ROCm `HSA_OVERRIDE_GFX_VERSION` override) are the files of `internal/inference`
(`backend_rocm.go` for the ROCm backend, `llama_server.go` for the shared
`llama-server` flags), plus
the AMD detection seam `internal/detect/gpu_amd.go`. A future Metal backend slots in as
a sibling `Backend` implementation behind `BackendFor` without touching callers.

ROCm 10.0 is the only GPU runtime (ADR-0048), and no unit runs Vulkan: `villa-image`
and `villa-stt` run on villa-built ROCm 10.0 images (ADR-0052) and read their device
pair and markers from `inference.ImageGPUAccess()` / `ImageResidencyMarkers()` and
`inference.STTGPUAccess()` / `STTResidencyMarkers()`. `villa-embed` and `villa-rerank`
run llama-server on the CPU with no device, from the kyuz0 `vulkan-radv` toolbox
image; that pin is kept as a CPU runtime because moving it needs a signed manifest.
`TestNoRemovedGPURuntimeMarker` (`internal/inference/seam_test.go`) fails the build on
any Vulkan or RADV spelling under `internal/` or `cmd/villa`, except a line citing
ADR-0048 and that exact pinned reference.

## Data flow

The canonical flow is the `villa install` lifecycle, `install.Run` in
`internal/install/flow.go`, which composes the pure cores in order and returns a
typed `Result` (ADR-0005). Since v1.6 install is **transactional** (ADR-0003): it
captures the prior state before the first mutation and restores it if a mutation
or a proof fails, so a failed install never leaves a running-but-unproven stack.
The whole flow, gate resolution, plan assembly, the mutate-and-start ORDER and the
transaction, lives in `internal/install`; the command tier (`cmd/villa/install.go`)
wires the live host into `install.Deps` and renders the narration lines the flow
emits through its `Emit` seam.

1. **Detect**: `detect.Probe()` reads `/proc/meminfo`, `/sys/class/drm`,
   `/sys/module/ttm/parameters/pages_limit`, `/proc/sys/kernel/osrelease`, and the AMD
   GPU seam to assemble a `detect.HostProfile` (CPU/arch, iGPU name + gfx id from
   `rocminfo` when the host has it, DRI nodes, ROCm presence, total RAM, and the usable
   GTT/unified-memory envelope). It never errors and never panics: every field degrades to a typed
   Unknown.
2. **Recommend**: `recommend.Pick(profile, catalog, overrides)` (a pure function)
   chooses the largest auto-eligible model whose `weight_bytes + kv_cache@ctx +
   headroom + prompt_cache ≤ usable_envelope`. The prompt cache is the
   `--cache-ram` cap villa renders into every chat llama-server unit
   (`inference.PromptCacheBytes`, 8 GiB, ADR-0021); a resident slot carries its own.
   It skips bootstrap and `unified_memory_safe:false`
   entries, sets the backend to `rocm` (a host that is confidently not ROCm-ready
   keeps `rocm` and gets a note that names the blocker), re-validates manual overrides, and
   degrades to a conservative RAM-fraction floor (or refuses) when the envelope is
   Unknown. Every term of the fit inequality is surfaced on the `Recommendation`.
3. **Preflight gate**: `preflight.RunWithResources(profile, req)` runs the
   host-readiness checks against the concrete model's `weights + KV + headroom`
   requirement: iGPU enumerated under `/dev/dri`, podman rootless ready, user lingering, SELinux
   container-device boolean, free disk/memory floors, kernel and firmware baselines.
   Each check is BLOCK- or WARN-tier; a BLOCK-tier check that cannot be evaluated
   downgrades to WARN. BLOCK gaps are offered as **per-step consented privileged
   host-prep** (`setsebool`, `loginctl enable-linger`), never run silently, and
   overridable with `--force`.
3a. **Resolve gates**: `install.ResolveGates` folds the persisted config with this
   run's opt-in flags into one answer for the four optional subsystems, read by the
   preflight gate, the pre-stage step, the render and the proofs. A flag turns a
   subsystem ON and persists that choice; nothing on the command line turns one OFF.
3b. **Capture**: the prior config, the unit files, and which services were running.
   Model weights are deliberately NOT captured, so a failed install leaves them and a
   retry does not re-download tens of gigabytes.
4. **Ensure model + persist config**: the recommended GGUF is auto-pulled if absent
   via `internal/download` (HEAD-verify -> resumable `.part` -> per-shard SHA256 ->
   atomic rename), then the chosen `model/quant/ctx/backend` plus the
   dashboard/chat defaults are written to `config.toml` via the 0600 traversal-guarded
   `config.SaveVilla`, **before** any unit work, so config is the single source of
   truth.
5. **Render**: `orchestrate.Render(RenderInput)` (pure) builds five Quadlet units,
   the inference `.container`, `villa.network`, `villa-models.volume`, and the Open
   WebUI `.container` + `.volume`. The inference unit's imperative fields are obtained
   **through** `Backend.Image()` and `Backend.ContainerArgs(spec)` and mapped to
   Quadlet keys, never re-typed. The inference unit and every resident slot join
   `villa-closed.network` (`Internal=true`) only, so inference has no route off-box
   while its loopback publish still serves the host (ADR-0043); Open WebUI is on
   both `villa.network` and the closed network, and `villa-inferproxy` bridges the
   closed and sandbox networks. With `tool_server` on, two more units render after the
   voice units: `villa-tools-web` (needs web search) on `villa.network` only and
   `villa-tools-recall` (needs memory) on `villa-closed.network` only. Both run the
   host `villa` binary in the `villa-websafe` base image, publish no port, and read a
   0600 env file for their bearer; Open WebUI's one extra `EnvironmentFile=` carries
   both bearers in the `TOOL_SERVER_CONNECTIONS` line it registers them from. The stack
   apply's heal generates the bearers and writes those files and the recall scope
   file before it renders (ADR-0042). With `gateway` on, `villa-gateway` renders after
   the tool units: one loopback `/v1` endpoint that routes by the request's `model` to
   the primary (the served model) and each resident slot, from a table rendered into
   its `Exec=`. It joins the closed network only, takes its own bearer
   (`gateway_secret`, never the inference key) from a 0600 env file and injects the real
   key upstream. A resident add or rm, a `layout apply` or a model swap that changes
   the served model rewrites the table, and the swap transaction restarts the gateway
   when it is running (ADR-0049, ADR-0050).
6. **Reconcile**: `orchestrate.Reconcile(units, unitDir)` (pure) does a sha256
   render-vs-disk diff, classifying each unit Changed or Unchanged. An empty Changed
   slice is a true no-op, which is what makes the apply idempotent.
7. **Write + start**: `orchestrate.WriteUnits` writes each changed unit atomically
   (sibling temp + fsync + `os.Rename`, refusing any path outside the unit dir), then
   the `orchestrate.Systemd` seam runs `systemctl --user daemon-reload`, starts
   `villa-llama.service`, then `villa-openwebui.service`. The native control-dashboard
   unit is reconciled separately into `~/.config/systemd/user`, enabled for
   boot-survival, and started.
8. **Readiness poll + proofs**: the command layer polls the loopback inference
   endpoint's `/health` (503 = still loading -> keep polling; timeout -> WARN, never a
   confident FAIL), then runs the enabled subsystems' readiness proofs, then prints
   the inference endpoint, the chat URL, and the dashboard URL.
9. **Rollback on failure**: any failure after the capture, INCLUDING a failed proof,
   restores the host: services install started are stopped, units it wrote are
   restored or removed, and the config is restored or removed. On a clean host it
   restores to nothing; on a re-install the prior stack is restored, so a failed
   upgrade leaves the working install running. A rollback step that itself fails is
   reported as incomplete, never as a clean restoration.

The day-to-day verbs (`up`/`down`/`restart`/`logs` in `cmd/villa/lifecycle.go`), like
every other verb that regenerates units, apply the stack through `internal/stackapply`
(ADR-0013) over the same Render->Reconcile->WriteUnits/RemoveUnits->Systemd core, so
hand-editing `config.toml` and re-running `up`/`restart` converges exactly the changed units. `villa status`
(`internal/status`) and the dashboard (`internal/dashboard`) fold the **same** status
read-model, never a fork, to report per-service active state, mapped `/health`, and
the running-server GPU-offload verdict (keyed on the active backend's residency markers),
with a worst-wins overall PASS/WARN/FAIL. A status run takes one host profile and
decides every subsystem section from the config it loaded, so the long-lived dashboard
answers each poll from that poll's config and api key (ADR-0016). `villa doctor`
(`internal/doctor`) reuses the run's host profile and decides from the config the verb
loaded (ADR-0017): which subsystems' findings exist, the unit drift plan, the SBX-02
sandbox network scan, the container networks against the rendered units
(ADR-0036), tools-mode drift and agent drift are all answered in the module, over raw
reads (a unit file's bytes, whether the unit dir exists, a hash, the crush config
bytes, the rendered units, `podman ps` and `podman network ls`). `liveDoctorDeps` binds those reads, the four
proofs that drive real workloads and the preflight gates, and decides nothing.

Since ADR-0015 every swap
(`speculation set`, `tools-mode`, `coding-mode`, and `model swap`
from the CLI or the dashboard; since ADR-0050 also `model resident add|rm` from the
CLI or the dashboard and `layout apply`) runs in ONE frame, the **swap transaction**
`stackapply.Transact` (`internal/stackapply/transact.go`). The swap
cores (`backendswap`, `codingmode`, `modelswap`, `layout`, and the resident verbs in
`cmd/villa/model_resident.go`) supply only a change: the no-op test, the guards, and
the config fields they write. The frame owns the rest:

1. **Lock**: the stack lock (ADR-0010) is taken before the config is read and held
   until the frame returns: blocking for the CLI, `TryAcquire` -> 409 for the dashboard.
2. **Change**: the swap refuses (fit, unknown model), is a no-op, or
   names the target config, with zero mutation on a refusal.
3. **Resident delta and busy guard** (ADR-0050, #461): the frame compares the prior
   and target resident lists by model id. A slot the target adds, drops, or keeps
   with a changed entry is named here, and every running unit the change will stop or
   restart (villa-llama, each dropped slot, each changed slot) is asked whether it is
   mid-request; `--force` skips the ask.
4. **Capture**: the prior config and the verbatim bytes of every unit the prior
   config renders are snapshotted **strictly before** any mutation.
5. **Mutate**: persist the target and apply it through the stack-apply module. A
   resident slot is outside the unit registry, so no apply removes one (ADR-0035):
   the frame stops each dropped slot and removes its unit. It then restarts every
   changed service that is running, villa-llama, which the proof needs serving, and
   each added slot, which has never run.
6. **Prove**: the cutover depends on an injected `Prove` verdict: a real
   generation-probe **and** a positive residency proof over the now-running server
   (`inference.Client`'s `PollHealth` + `GenerationProbe` + `RunningOffloadVerdict`),
   against the served target the render used (`stackapply.ServedTarget`, #261). Then
   `ProveSlot` runs the same protocol for every resident slot the cutover started or
   restarted, on the slot's own service and port. Every proof compares GTT-used with
   the weights of every server that is up, since GTT-used is one counter for the
   whole GPU (`loadedWeightBytes`, ADR-0050).
7. **Rollback**: any mutate error or non-pass verdict stops and removes the slots the
   target added, restores every captured unit (a dropped slot's included) and the
   prior config, reloads, and restarts what the cutover restarted and what the apply
   and the delta stopped, naming every rollback step that failed, so a failed or
   degraded swap is a no-op to the running stack.

The frame also commits a pending backend migration (ADR-0048). When the loaded config
carries `RemovedBackend`, the frame saves `backend = "rocm"`, restarts villa-llama and
runs the proof even when no unit file changed. A failed proof rolls back and re-saves
the removed name. A swap whose change stops first, as a refusal or a no-op, does not
commit the migration. `villa up` and `villa restart` run that migration through the frame
first (`stackapply.MigrateRemovedBackend`), before their own apply, and `villa doctor`
WARNs with the finding id `backend` until it is committed.

The verbs that are not swaps (`up`, `restart`, `restore`, `update`, `install`) keep
their own flows and take the same lock in their cobra caller, and so does
`layout save`, for its config read;
`TestEveryStackMutationHoldsTheLock` fails the build when a new caller of the
stack-apply module takes neither.

The swap cores are deliberately literal-free of backend marker tokens and import neither
`internal/inference` nor `internal/detect`; the prove verdict is `prove.Verdict`
(`internal/prove`, shared with `backup` since v1.6; it imports nothing, which is what
keeps the cores free of those imports) and the real markers arrive only through the
injected `Prove` seam wired in `cmd/villa`.

The drive behind that seam is `internal/residency`: `Prove` for the idle-cutover proof and
`UnderLoad` for the doctor proofs that must sample while a real workload runs. The
Unknown-versus-negative rule is part of that module's interface: an unevaluable signal is a
Warn, a contradicted one a Fail, and `residency.Cutover` is the single named boundary where
the transactional callers collapse both to non-pass.

The **honest benchmark** (`villa bench`, `cmd/villa/bench.go`) is the pure
`bench.Run(ctx, Deps, Spec)` core (`internal/bench/bench.go`). It measures the
running backend and never restarts or switches anything. Each measured run must
pass a residency proof (`RunningOffloadVerdict`), so only runs that executed on
the GPU count toward the median/stddev `Stats`.

The **capability check** (`villa eval [--record]`, `cmd/villa/eval.go`; ADR-0018)
checks what bench does not: whether the served model still answers *well*. The pure
`internal/eval` core holds the embedded suite of capability cases (`cases.json`, its
sha256 pinned beside `SuiteVersion`) and a grader table keyed by kind (`exact`,
`regex`, `json`, `tool`, `no_tool`). Every case is sent greedily (temperature 0,
thinking off, a bounded `max_tokens`) one at a time through
`inferenceClient(cfg).Chat(…)`'s non-streamed call, which returns the content and any
tool call. A tool-call case is skipped while tools mode is off. `eval.Compare` folds the
run against the **eval baseline** recorded for the model, quant and suite version
(`internal/evalstore`, `eval-baselines.json`) onto `verify.Status`: a regression is
Fail, no baseline or an unconducted case is Reject, otherwise Pass. Backend, image
digest, speculation, ctx and tools mode are provenance, reported when they differ and
never keyed on. It runs on command only, takes no stack lock, and is never called from
status, doctor or a swap.

The **task lifecycle** (`villa work`, `cmd/villa/work.go`; the runner
`taskrun.Runner`, `internal/taskrun`) is the v1.11 flow, and the first one the
dashboard service drives rather than reads:

1. **Submit**: `villa work` refuses in the terminal what it can prove wrong before
   posting (an unregistered folder, tools mode off, the service not answering),
   then `POST /api/tasks` and follows the record over SSE. `--detach` prints the id
   and returns.
2. **Refuse or queue**: the runner refuses, as a record in state `refused`, an
   unregistered workspace, tools mode off, or a confident `PRE-09` FAIL; otherwise
   the task is `queued`. One task runs at a time, globally.
3. **Run**: the runner first stages the skills the operator approved
   (`villa skill approve`, ADR-0051): each is copied beside the task record, the
   copy is hashed against `skills.json`, and only a match is mounted read-only at
   `/skills`; a skill that changed is left out and named in the log. Then it renders the sandbox arguments through
   `orchestrate.RenderSandboxRun` (the effective sandbox image resolved through
   `pinresolve`, the running `villa` binary and the pinned Crush bind-mounted
   read-only), launches `podman run --runtime=krun`, and waits for the bridge's
   `bridge_ready` line. The instruction goes in with `grounding.CitationInstruction`
   appended. Every Crush permission request is answered by `approval.Decide` or
   parks the task in `awaiting_approval`; file events append to the record.
4. **Observe and audit**: after `run_complete`, the runner reads each distinct
   reported path once and records an observation (present with size and sha256,
   absent, or unobserved; ADR-0047). Then one `grounding.Audit` call per present
   document, over the bytes the observation hashed, the sources being the files
   the session read. A reported file absent after the run, any unsupported
   claim, or an audit that could not run makes the task `flagged`.
5. **Finish**: the terminal state is written under a legal edge of
   `taskstore.CanTransition`, the container exits (`--rm`), and the terminal
   re-reads the record from the API before printing the summary, so a cut stream
   cannot invent a terminal state. On service start `Runner.Recover` marks every
   non-terminal record `interrupted`, once and idempotently, and never re-queues.

The **research task** (`villa research`, `cmd/villa/research.go`, ADR-0045) is the
other kind of job the same runner hosts, with the same record, state machine and
`taskstore.Exit`, and no sandbox:

1. **Submit**: `villa research` refuses in the terminal what it can prove wrong (web
   search off, a budget over its cap, the service not answering), then
   `POST /api/research`. The runner's `SubmitResearch` refuses a host with web search
   off as a `refused` record, otherwise queues a record with `kind: research`, its
   budget and no workspace. The dashboard builds the runner when web search or the
   workspace agent is on.
2. **Loop**: `research.Run` (`internal/research`, pure, behind a `Deps` struct) plans
   queries, searches, taints the record, fetches, and reads, for the budget's rounds.
   The host binds `Deps.Web` in `cmd/villa/research_live.go`: SearXNG and `villa-websafe`
   publish no host port, so each call is a fixed-arg `podman run` of the helper curl on
   `villa.network` (`probeCurl`) with the search words, URLs and bearer in a curl config on
   stdin. The model is the inference client's. Fetched text reaches it only inside the
   websafe fence, in user-role messages labelled by source number.
3. **Report**: the model writes the body; villa inspects it after NFKC normalisation,
   defangs it, and writes `tasks/<id>.report.txt` with its own source list after a
   per-report token delimiter. `grounding.Audit` and a citation check then decide
   `done` or `flagged`; an unreachable search, loader or model on round one is `failed`.

## Key abstractions

- **`detect.HostProfile`** + the typed `Bytes`/`Bool`/`Int`/`Str` optionals
  (`internal/detect/detect.go`, `internal/detect/value.go`), the read-only host
  description and the typed-Unknown spine that every downstream decision consumes.
- **`recommend.Pick`** (`internal/recommend/recommend.go`), the pure
  memory-fit selector; returns a `Recommendation` exposing every term of
  `weight + KV + headroom + prompt cache ≤ envelope`.
- **`preflight.CheckResult` / `preflight.Run` / `RunWithResources`**
  (`internal/preflight/preflight.go`), the reusable host-readiness gate; pure,
  returns typed BLOCK/WARN-tier PASS/WARN/FAIL results with remediation + provenance.
- **`inference.BackendFor`** (`internal/inference/backend.go`), the single,
  fail-closed polymorphism point mapping the config `backend` string to a `Backend`.
  `""`/`"rocm"`/`"rocm-10.0"` -> `backendROCm`; any other value is an error, never a
  silent default. Every backend call site routes through here.
- **`inference.Backend`** and **`inference.Runner`** (`internal/inference/inference.go`)
  are the backend-neutral seam. `Backend` (`Name`/`Image`/`ContainerArgs`/`ResidencyProof`)
  and `Runner` (start/stop/health/endpoint/logs) isolate every GPU/podman literal; the
  ROCm 10.0 implementation lives in `backend_rocm.go`, the shared `llama-server` flags
  in `llama_server.go`, the podman runner in `runner_podman.go`.
- **`inference.ResidencyMarkers`** (`internal/inference/inference.go`), the
  backend-owned, log-shape-only descriptor returned by `Backend.ResidencyProof()`. It
  carries only marker literals (device token e.g. `ROCm0`, device label,
  start-log prefix, fault string, software-renderer-reject flag), so both offload-assert
  scrape paths (`offload.go`, `running_offload.go`) are parameterized by it: a new
  backend supplies its own markers without re-rolling the offload math.
- **`inference.Verdict`** + `RunningOffloadVerdict` (`internal/inference/inference.go`,
  `running_offload.go`), the dual-assert GPU-offload result (log-scrape keyed on
  `ResidencyMarkers` + sysfs GTT delta) that catches silent CPU fallback; the shared,
  backend-neutral PASS/WARN/FAIL value the CLI, dashboard, `backendswap`, and `bench`
  render.
- **`inference.Client`** (`internal/inference/client.go`), the one caller of a
  llama-server unit (ADR-0014). Built from a loaded config by `inferenceClient(cfg)`,
  or `inNetworkInferenceClient(cfg)` for a `villa-closed` probe, and rebuilt per
  status run and per dashboard scrape so the long-lived dashboard sends the current
  key (ADR-0016), it owns the address, the api key and every route: `/health` and
  `/v1/models`, which llama.cpp serves publicly (the client sends the key on
  `/v1/models` anyway), and the keyed `/props`, `/metrics`, `/slots` and chat
  completions (via `internal/llm`). An in-network curl probe takes a `CurlRequest`
  whose `Authorization` line travels on stdin, never argv. The client prints
  redacted under every `fmt` verb, and refuses a key with a control character.
  `TestInferenceReachedOnlyThroughClient` refuses any other route to the unit.
- **`orchestrate.Render` / `Reconcile` / `WriteUnits` / `Systemd`**
  (`internal/orchestrate/render.go`, `reconcile.go`, `systemd.go`), the pure Quadlet
  renderer, the sha256 idempotency reconciler, the atomic unit writer, and the
  fixed-arg `systemctl`/`loginctl`/`journalctl` lifecycle seam.
- **`config.VillaConfig`** + `LoadVilla`/`SaveVilla` (`internal/config/villaconfig.go`)
  is the persisted `config.toml` selection (model/quant/ctx/backend + dashboard/chat
  ports), written 0600 with a path-traversal guard; the single source of truth the
  units render from.
- **`catalog.Catalog` / `catalog.Model`** (`internal/catalog/catalog.go`), the embedded,
  schema-versioned model catalog carrying the per-model KV-fit dimensions, the
  `unified_memory_safe` flag, and per-shard download metadata.
- **`status.Report` / `status.Run` / `status.Aggregate`** (`internal/status/status.go`)
  is the JSON-neutral read-model the CLI and dashboard share; folds per-service
  active/health/offload into a worst-wins overall verdict and records loopback posture.
  Its seams are always wired and hold no config: `Run` loads the config once, takes
  one host profile through `Deps.Probe`, and hands both to the seams that need them,
  so a seam reaching llama-server builds its client from that run's key (ADR-0016).
- **`preflight.RunROCm` / `RunROCmWithPolicy`** (`internal/preflight/checks_rocm.go`),
  the ROCm bring-up gate (gfx1151 confirm, kernel/firmware floors,
  `HSA_OVERRIDE_GFX_VERSION` viability), driven by policy data in the `go:embed`-ed
  `rocm-policy.json` (`internal/preflight/floors.go`), so a deny-list changes without a code change.
- **`detect.computeROCmReadiness` / `ROCmReadiness`** (`internal/detect/readiness_rocm.go`)
  is the pure, typed-Unknown ROCm-viability summary (gfx id, kernel/firmware baselines,
  override viability) surfaced by `detect` and the backend-set preflight.
- **`modelswap.Run`** (`internal/modelswap/modelswap.go`), the guarded swap core where
  ordering is the security contract: resolve-through-catalog -> fit-guard refuse ->
  auto-pull -> persist config -> reconcile/write -> restart only the inference service.
- **`residentset.Admit`** + `Slot` / `Set` / `Plan` / `Policy` / `Refusal`
  (`internal/residentset/admit.go`), the admission control for holding several models
  resident at once instead of restarting the inference unit to swap one for another
  (`villa model resident ls|add|rm`). Returns `NoOp` when the workload is already
  resident, a plain `Add` when it fits, `Add`+`Evict` of least-recently-used
  non-`Primary` slots when it fits only after eviction, or a `Refusal`. It does no host
  I/O, reads no clock (`Slot.Order` is caller-supplied recency), and mutates neither the
  `Set` nor its `Slots`, so a caller may run it speculatively to preview a plan.
  Mirroring the `Render`/`Reconcile` split it is the planning half only; there is no
  impure "carry out the `Plan`" counterpart in the package. It decides what MAY join and
  nothing else: `recommend.Pick` owns what a candidate COSTS and
  `orchestrate.ResidentUnitName` owns what its unit is called. `cmd/villa/model_resident.go`
  composes all three as a Change in the swap transaction frame (ADR-0050) and
  re-derives none of them. `villa layout apply` admits a whole layout's slots through
  the same `Admit`, in saved order with eviction off.
- **`stackapply.Transact`** + `TxDeps` / `Change` / `Outcome`
  (`internal/stackapply/transact.go`), the one swap transaction frame: stack lock,
  capture, apply, the resident delta (stop and remove a dropped slot, start an added
  one, ADR-0050), restart of every changed running unit, proof of the primary and of
  every slot it started, rollback (ADR-0015).
  `backendswap.RunSpeculation` (`internal/backendswap/backendswap.go`) is one of its
  changes, for `villa speculation set`; its `Result` embeds the `Outcome`. `Transact`
  also commits a pending backend migration (`MigrateRemovedBackend`, ADR-0048).
  Imports neither `inference`
  nor `detect`; markers and the real prove verdict arrive only through the `Prove`
  seam `liveTxDeps` wires in `cmd/villa/backend.go`.
- **`bench.Run`** + `Spec` / `Stats` / `Result`
  (`internal/bench/bench.go`), the pure honest benchmark core for the running backend.
  Each kept run is residency-proven, so
  CPU-fallback runs are excluded from the median and stddev.
- **`dashboard.Server`** (`internal/dashboard/server.go`), the loopback-only
  `net/http` control dashboard; constructed to refuse any non-loopback bind, serves a read-only
  JSON API over the shared `status` core plus the `metrics` perf scrape, with its model
  mutations routed through the shared cores: `POST /api/models/switch` through
  `modelswap.Run`, and `POST /api/models/resident` and `.../{id}/remove` through the
  `villa model resident add|rm` cores (`residentDeps.add` / `.remove`), each behind
  `requireSameOrigin`; the resident cores run in the swap frame bound to the
  non-blocking lock (`tryStackLock`), which answers 409 `conflict` while a CLI verb
  holds it. `GET /api/models` carries each
  model's `admit` verdict (`residentset.Admit` against the live resident set, schema 2
  in the `X-Villa-Schema` header, as the body is a bare array), and a remove of a unit
  that is mid-request answers 409 `busy` until the UI repeats it with `force`.
  `GET /api/pins` and `GET /api/journal` answer the panels the v1.13 UI added. `GET /api/pins` folds
  `pinresolve.Resolver.All()` into the vetted-versus-effective table, and carries no
  availability flag because the compiled-in table cannot be absent: an unreadable
  `pinstate` store resolves every row to its vetted pin with `from_store` false, which
  is an answer rather than a failure. `GET /api/journal` tails villa's user units
  through `orchestrate.Systemd.JournalTail` (one `journalctl --user -u villa-* -o json`
  exec, so journald does the merge) and reduces it with the pure `ParseJournalJSON`.
  Both are strictly on-command reads behind the same-origin guard; neither polls, and
  neither reaches the network. `GET /api/doctor` feeds the Needs attention panel: it
  runs `doctor.Aggregate` with `Deps.SkipDrivers`, so none of the five proofs that
  generate load and not SBX-01's microVM boot runs, keeps the non-PASS findings, and
  caches the answer for a minute. It starts, stops and writes nothing.
- **`pins.Table`** and **`pinstate.State`** (`internal/pins/pins.go`,
  `internal/pinstate/store.go`), the vetted and effective halves of a pin. The VETTED pin is
  compiled in and is a build-time fact that cannot be absent; the EFFECTIVE pin is on
  the host and is a runtime fact that routinely is. They live in separate packages
  because they FAIL differently, and merging them would blur a thing that cannot fail
  with a thing that does. `pinstate` also carries the retained known-good `Previous`
  per subsystem, and inverts `jsonstore`'s absent-means-empty reading in the two places
  where the zero value points the wrong way: the anti-downgrade serial floor and the
  prune reference set (ADR-0004).
- **`pinresolve.Resolve`** (`internal/pinresolve/resolve.go`), where the two meet, and
  the single answer to "what should this component run?". Pure over an injected table
  plus state; rendered units derive their image through it rather than through a
  constant, and a test fails the build if a cmd verb calls `orchestrate.Render`
  directly.
- **`manifest.Manifest`** + **`manifestverify.Verify`** (`internal/manifest`,
  `internal/manifestverify`), the signed pin-manifest wire format and the gates it
  must clear: ed25519 signature over the **verbatim** bytes, a serial at or above the
  anti-downgrade floor, an unexpired `valid_until`, and an allowlist that lets a
  manifest supply new *values* only. It can never introduce a component, a registry
  host, a pin shape, or a URL template. A signature proves authorship and says nothing
  about currency, so expiry and serial are separate checks.
- **`updatecheck.Run`** + **`updatefetch.Fetch`** (`internal/updatecheck/check.go`,
  `internal/updatefetch/fetch.go`), the read-only report and the one outbound request
  a check makes. The report's `Reject` value keeps two claims apart: "villa could not
  check" is a different claim from "you are up to date", and only one of them was observed.
- **`updateflow.Run`** + `Deps` / `Target` / `Capture` / `Outcome`
  (`internal/updateflow/updateflow.go`), the pure, Deps-injected per-subsystem
  transaction. It clones `backendswap`'s frame and adds what updating needs
  and a swap did not: it proves the CURRENT state first, so a pre-existing failure is
  a refusal rather than an update failure villa did not cause; and for a subsystem that
  owns persistent state (`subsystem.OwnsPersistentState`) the mutation becomes a stopped
  window, stop -> snapshot -> mutate -> start, whose rollback restores the data as well
  as the pin. The stop is required: a volume exported from under a running service
  is a torn copy.
- **`prune.Decide`** and **`snapshotprune.Decide`** (`internal/prune/prune.go`,
  `internal/snapshotprune/snapshotprune.go`), the only code in this project that
  deletes a container image, and the only code that deletes a data snapshot. Both are
  pure decisions over the store, both refuse when the store is unreadable (an empty
  reference set reads as "delete freely", which is the one reading that could break a
  running stack), and a failure in either is a WARN rather than a rollback: the single
  place fail-soft is correct, because cleanup runs after the update has already
  succeeded.
- **`workspace.Register` / `Remove` / `Registered`** + `Refusal`
  (`internal/workspace/workspace.go`), the grant list. `Register` fails
  closed: it refuses a relative path, one it cannot resolve and contain,
  the home directory or anything outside it, villa's own XDG roots, a nested grant
  in either direction, and a missing or non-directory path, each as a typed
  `Refusal` with a remediation. `Registered` resolves an argument the same way and
  is what `villa work` and the runner look a path up with.
- **`approval.Decide`** + `IsDeletion` / `AutoAllowed`
  (`internal/approval/approval.go`), the pure Action × Mode table. The harness's
  tool layer classifies; villa only answers. Deletion asks in every mode, and that
  rule is a command pattern (`rm`, `rmdir`, `unlink`, `shred`, `trash`,
  `git clean`, `find -delete`, seen through `sudo`, `env`, `xargs` and shell
  chaining), stated as a pattern rather than a proof, the way `websafe` flags and
  never claims safe. Auto mode allows `execute` only for Crush's own read-only list
  or the villa allowlist with every path argument under the workspace.
- **`taskstore.Task` / `State` / `Store`** (`internal/taskstore`), the record and
  its state machine on `jsonstore` + `pathsafe`: `queued → running →
  awaiting_approval → running → done | flagged | failed | refused | cancelled |
  interrupted`, `Exit(State)` the one place a state becomes an exit code, and
  `Recover` the idempotent crash path. Records and logs are never deleted.
- **`crushapi.Client`** + `Event` / `Command` / `Line` (`internal/crushapi`), the
  Crush server client and, in the same package, the one-JSON-object-per-line stdio
  protocol the bridge speaks: events out, commands in, `bridge_ready` first. The
  bridge (`villa sandbox-bridge`, `cmd/villa/sandbox_bridge.go`) is the in-VM half
  and runs as the container's entrypoint, so stdio is the only channel across the
  boundary.
- **`grounding.Audit`** + `Prompt` / `CitationInstruction` / `DocumentReport`
  (`internal/grounding`), the post-run claim audit behind a `Complete` seam. One
  chat completion per document, temperature 0 and thinking disabled, lists every
  claim as supported by a quoted source or `UNSUPPORTED`. The auditor is the model
  that wrote the document; a clean report is "the auditor found none".
- **`backendswap.RunTools`** (`internal/backendswap`), the `villa tools-mode
  enter|exit` transaction: the same capture -> persist -> re-render -> restart -> prove
  -> rollback frame over a boolean axis, the fit guard seeing
  the context floor tools mode serves, and the proof including one real
  read-then-edit tool call on the way in.
- **`taskrun.Runner`** + `Deps` / `Bridge` / `Narration` (`internal/taskrun`), the
  runner. It holds no host I/O: launching, killing by name, rendering arguments,
  reading workspace files and the audit call are all `Deps`. One worker goroutine
  is the only thing that talks to the bridge; `Approve`, `Deny` and `Cancel` hand
  their answer to it over a channel. `Subscribe` is the SSE source both the
  terminal and the dashboard's task detail read.

## Directory structure rationale

The repository follows the standard Go `cmd/` + `internal/` split: every package under
`internal/` is a pure or seam-injected library with no CLI behavior, and `cmd/villa`
is the only consumer that prints and exits. This keeps decision logic exhaustively
table-testable and lets the same cores back both the CLI and the dashboard. The v1.1
`backendswap` and `bench` packages follow the same discipline: pure, Deps-injected
cores with their live host wiring confined to `cmd/villa`.

```
cmd/
  villa/              The cobra CLI: one file per subcommand (detect, recommend,
                      preflight, model, install, up/down/restart/logs, status,
                      dashboard, backend, bench, uninstall) plus root.go and the
                      live-wiring of each package's injectable seams.
internal/
  detect/             Host probe → typed-Unknown HostProfile; AMD GPU seam in
                      gpu_amd.go; ROCm-viability summary in readiness_rocm.go.
  catalog/            Embedded, schema-versioned model catalog + KV-fit dimensions;
                      Origin (an entry's relation to the seed, derived, ADR-0041).
  catalogadd/         Pure core of `villa catalog add` (ADR-0041): the pinned-URL
                      grammar, entry builder, merge and re-add rules, Run over Deps.
  gguf/               GGUF header + KV-section reader (never the tensors): the
                      witness the catalog's fit dimensions are checked against.
  recommend/          Pure memory-fit model selector (Pick) over detect + catalog.
  preflight/          Pure, reusable host-readiness gate (BLOCK/WARN-tier checks);
                      ROCm bring-up gate driven by embedded rocm-policy.json.
  download/           Verified, resumable, per-shard-checksummed GGUF downloader.
  config/             config.toml store (0600, traversal-guarded); the source of truth.
  inference/          BackendFor resolver + Backend/Runner/ResidencyProof seam:
                      the ROCm 10.0 backend, podman runner, offload assert;
                      Client, the one authenticated caller of llama-server (ADR-0014).
  stackapply/         Stack apply: every render input derived from the config, the
                      inference-secret heal, the crush.json heal (only a
                      drift in villa's own values, the inference key and
                      request_timeout, kept as crush.json.bak; ADR-0019, ADR-0044), stop and remove the registry units the config no longer
                      renders (refused when a service's state cannot be read, #344),
                      write changed + reload (ADR-0013, ADR-0035).
  orchestrate/        Pure Quadlet Render + sha256 Reconcile (changed and orphaned) + atomic
                      WriteUnits + RemoveUnits +
                      systemd seam; Open WebUI managed-service render path.
  modelswap/          Guarded swap core (ordering-is-the-security-contract).
  backendswap/        The speculation and tools-mode swap changes (run through stackapply.Transact).
  layout/             Saved model layouts (ADR-0050): layouts.json on jsonstore (the six
                      model fields per name), List's match marking, and Apply, one
                      Change in stackapply.Transact that fits the whole layout first.
  bench/              Pure honest benchmark core for the running backend.
  eval/               Pure capability-suite core (ADR-0018): the embedded capability
                      cases, the grader table, Compare onto verify.Status, Record.
  evalstore/          eval-baselines.json on jsonstore: one eval baseline per model,
                      quant and suite version; never overwrites what it cannot read.
  status/             Shared read-model aggregation (CLI + dashboard, never forked).
  metrics/            Parsers for llama-server's /metrics + /slots bodies (perf panel);
                      the bounded, keyed scrape is inference.Client's.
  inprobe/            The in-network curl-probe doctrine (exit-code + typed-Unknown
                      health mapping, TTL pair cache); used by status's memory/
                      web-search health checks and install's memory probe.
  dashboard/          Loopback-only control dashboard backend + embedded UI; hosts
                      the task runner and the loopback task API (v1.11).
  llm/                OpenAI-compatible SSE + non-streaming client (the bench timings
                      source, and villa eval's content + tool-call Chat), reached only
                      through inference.Client.Chat.
  workspace/          The registered grant list: Register/Remove/Registered + typed refusals.
  approval/           The Action × Mode table, the deletion pattern, the auto-mode allowlist.
  taskstore/          The task record, its state machine, the append-only log; never deletes.
  crushapi/           The Crush server client + the bridge's one-object-per-line stdio protocol.
  grounding/          The post-run claim audit: one completion per document, reports only.
  taskrun/            The runner: one task at a time, every decision through approval,
                      every terminal state through taskstore.
```
