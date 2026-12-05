# VillaStraylight

A single Go control plane (`villa`) that fits a local AI stack to the machine it
is standing on, generates the units to run it, and proves it is actually running
on the GPU. The AI services themselves are integrated OSS containers, not
first-party code.

## Language

### The host and the fit

**Host profile**:
The typed picture of one machine (CPU, memory envelope, iGPU, kernel, ROCm
readiness) produced by probing it.
_Avoid_: system info, host facts, machine spec

**Memory envelope**:
The usable bytes a model, its KV cache, and headroom must all fit inside on this
host. Always written in full: bare "memory" is the knowledge feature.
_Avoid_: RAM, VRAM, available memory, memory (unqualified)

**Typed Unknown**:
A probe result that could not be evaluated. Distinct from a confident negative:
an Unknown warns, a negative fails.
_Avoid_: null, missing, zero, n/a

**Recommendation**:
One memory-fitting choice of model, quant, context length, and inference
backend, with every term of the fit inequality shown.
_Avoid_: suggestion, config, defaults, profile

**Quant**:
The quantisation of a model's weights. Part of the recommendation, never
implied by the model name alone.
_Avoid_: precision, format, bit depth

**Catalog entry**:
One model in the shipped catalog, which is the only place a model name may come
from.
_Avoid_: model definition, catalog item, listing

**Operator-supplied entry**:
A catalog entry whose id is not in the embedded seed (or, as _operator-edited_, whose
content differs from the seed's entry of that id). Nothing in a release vetted it.
Derived from the seed, never stored. `villa catalog add` writes one from a
commit-pinned URL; `model list`, `status` and `doctor` mark it.
_Avoid_: custom model, user model, local model

### The stack

**The stack**:
The set of running services (inference, chat, dashboard) plus the network and
volume they share.
_Avoid_: the app, the system, the services, the deployment

**Quadlet unit**:
A generated rootless Podman/systemd unit file. Always derived from config,
never the authority.
_Avoid_: service file, container spec, manifest

**Stack apply**:
Turning a target config into the Quadlet units on disk: derive every render
input from the config, heal the inference secret (and the gateway's bearer while
its gate is on), render, write what changed, stop and remove the orphaned units,
reload systemd. One module does it for every
verb but install (`internal/stackapply`, ADR-0013, ADR-0035); the verb only chooses
what to start or restart, or a swap transaction chooses for it.
_Avoid_: reconcile-and-write, redeploy, regenerate

**Subsystem unit registry**:
The one list of every Quadlet `.container` unit villa owns, each under the
subsystem it moves with (`internal/subsystem/units.go`). Update captures and
restarts from it, and a stack apply removes from it; a rendered `.container` it
does not name fails the build, so a new unit joins it to exist at all.
_Avoid_: unit list, service map

**Orphaned unit**:
A unit the subsystem unit registry declares that is on disk but that the config
no longer renders, typically after a subsystem was turned off. The next stack
apply stops and removes it (ADR-0035); until then doctor names it. A unit outside
the registry (the operator's own, a resident slot) is never one: the swap
transaction removes a resident slot the target drops (ADR-0050).
_Avoid_: stale unit, leftover unit, dangling unit

**Served model**:
The model villa-llama actually serves: the coder model in swap-residency coding
mode, otherwise the chat model. Its catalog entry supplies the weight file and,
in coding mode, the tool-calling sampling.
_Avoid_: primary model, running model

**Inference backend**:
Which GPU stack llama.cpp runs on, and the image, flags, device args and log
markers that come with it. ROCm 10.0 is the only one since ADR-0048. Always
qualified.
_Avoid_: backend (unqualified), driver, runtime, GPU mode

**Inference client**:
The control plane's one caller of a llama-server unit. It owns the unit's
address, the api key and every route villa calls; code that needs the unit holds
the client, never an endpoint and a key.
_Avoid_: llama client, API client, endpoint (for the whole)

**Resident set**:
The models held loaded at once, each in its own slot on its own loopback port,
instead of the inference unit restarting to trade one for another. Admission
decides what may join and what is evicted; holding is the opposite of swapping.
A change to the set (`model resident add` or `rm`, or a layout) still runs in the
swap transaction, which restarts and proves the served model's unit and proves
each slot it started (ADR-0050).
_Avoid_: model pool, loaded models, multi-model, hot models, swap

**Gateway**:
The one loopback `/v1` endpoint (`villa-gateway`, an optional unit under its own
gate) that routes a request by its `model` field to the served model's unit or to a
resident slot. Its routing table is rendered from config. Every request needs the
gateway's own bearer (`gateway_secret`), never the inference key, and the gateway
injects the inference key on the upstream leg. An id the table does not hold is a
404, never a fallback (ADR-0049). `villa code --model` reaches it from a `crush.json`
villa renders for that purpose, never the operator's own.
_Avoid_: router, proxy (that is the sandbox's `villa-inferproxy`), endpoint (unqualified)

**Speculation**:
The speculative-decoding mode of the inference unit. `ngram` is llama-server's
ngram-mod, which drafts from the context itself. `draft` is the sidecar draft,
the entry's own MTP head or a qualified dense draft, rendered with ngram-mod
riding along when the entry is also `ngram_safe`; a mode is offered only for a
catalog entry carrying a measurement that licensed it.
_Avoid_: spec decoding, lookahead, speculative sampling

**Sidecar**:
A companion GGUF pulled and verified with a model, not beside it. The vision
projector and the draft are the sidecars, and each carries a provenance naming
the on-hardware exercise that licensed it.
_Avoid_: extra file, auxiliary model, addon, companion weights

**Vision projector**:
The sidecar that turns an image into tokens the model can read, so an image
attached in chat is answered. It is a term of the fit in its own right, and it
is dropped with a note rather than silently, because a text-only stack must
never be presented as vision-capable. A model swap decides it again for the
model it swaps to (ADR-0023).
_Avoid_: mmproj, multimodal adapter, image encoder, CLIP model

**Layout**:
A named snapshot of the six config fields that say which models are loaded: `model`,
`quant`, `ctx`, `speculation`, `vision` and the whole `resident` list. `villa layout
apply` writes exactly those fields in one swap transaction, so a layout fits as a
whole or is refused, and rolls back as a whole. A layout owns neither tools mode nor
coding mode, and apply never changes a saved value (ADR-0050).
_Avoid_: named stack, stack (for this sense), preset, profile

**Image model**:
The diffusion model, text encoder and VAE that `villa-image` (sd-server) serves
for Open WebUI's image generation, picked by `image_model` from the image table.
Its measured footprint is a reservation row held from start, because the unit
eager-loads; it is never a chat catalog entry and never a resident-set member.
_Avoid_: SD model, checkpoint, image checkpoint, diffusion entry

**Image table**:
The compiled-in list of image models (`internal/catalog/images.json`), read only
through `catalog.Image(id)`. It is separate from the chat catalog so no chat
walker can see an image entry, and `catalog_path` never replaces it: changing a
row is a code change carrying a fresh on-hardware measurement.
_Avoid_: image catalog, seed entry (for an image), catalog override

**Placement line**:
sd-server's one `total params memory size = … (VRAM …, RAM …)` journal line,
printed once at load. With explicit device placement and eager load it is a
start-time fact about where every param byte sits; any byte in `RAM` is a
partial CPU fallback and a FAIL. It is the image proof's journal signal, the
counterpart of llama.cpp's `load_tensors` buffer line.
_Avoid_: load line, memory summary, VRAM line

**Offload**:
Running the model's layers on the iGPU rather than the CPU.
_Avoid_: acceleration, GPU mode, hardware inference

**Residency proof**:
Evidence, from two independent signals, that offload actually happened. Absent
evidence is a warning; contradicted evidence is a failure. One signal, GTT-used, is
one counter for the whole GPU, so its floor is the weights of every loaded server,
and a resident slot the swap transaction starts gets a proof of its own (ADR-0050).
_Avoid_: health check, liveness, GPU check

**CPU fallback**:
llama.cpp silently running on the CPU instead. Always a failure, and never
reported as a working stack.
_Avoid_: degraded mode, soft fallback, CPU mode

**Coding mode**:
The running stack flipped to a tool-calling configuration for the terminal
coding agent, and back again.
_Avoid_: agent mode, dev mode, tool mode

**Voice**:
The subsystem behind the chat UI's voice input and read-aloud: speech-to-text
(`villa-stt`, whisper.cpp on the GPU) and text-to-speech (`villa-tts`, Kokoro on
the CPU), one gate, proven together.
_Avoid_: audio stack, STT/TTS (as two subsystems), speech services

**Round trip**:
The voice proof: a fixed sentence is spoken by text-to-speech, the audio is
transcribed by speech-to-text, and the two word sequences are compared. A service
that could not be reached is a reject, never a fail.
_Avoid_: smoke test, loopback test, echo test

**Coder model**:
The model the coding agent talks to, distinct from the chat model.
_Avoid_: agent model, dev model

### Gates and proofs

**Preflight**:
The gate answering "can this host safely install the stack?"
_Avoid_: pre-check, validation, readiness check

**Doctor**:
The read-only gate answering "is this already-installed stack still healthy?"
_Avoid_: health check, diagnostics, status check

**Status run**:
One pass of the status read-model: one config load, one host profile, one
report. Every subsystem section is gated on the config that run loaded, never
on the config present when the caller was wired. Each dashboard poll is one
status run; a doctor run reuses its status run's host profile.
_Avoid_: status refresh, snapshot, probe (for the whole run)

**Block / Warn**:
The two severities a gate result carries. Block stops the operation; Warn is
surfaced and passable.
_Avoid_: error/warning, fatal/nonfatal, critical/minor

**Swap**:
A transactional change to a running stack (of model, speculation mode, tools mode,
coding mode, the resident set, or all the model fields at once as a layout) that
captures state first and restores it verbatim on any failure. The migration of a
removed inference backend name rides the same frame (ADR-0048).
Distinct from an **update**, which moves pins rather than selections.
_Avoid_: switch, change, migration

**Swap transaction**:
The one frame every swap runs in (`stackapply.Transact`, ADR-0015): take the stack
lock, read the config, let the swap's change refuse or name the target, ask every
running unit the change will stop or restart whether it is mid-request, capture,
save and apply, stop and remove each resident slot the target drops, restart every
changed unit that is running and start each slot the target adds, prove the served
model's unit and every slot it started or restarted, and roll back on any failure
(ADR-0050). A swap supplies only its change and the proof it is gated on.
_Avoid_: swap core, transact, rollback frame

**Stack lock**:
The cross-process flock a stack mutation holds from its first config read to its
last write (`internal/stacklock`, ADR-0010), so no mutation's rollback reverts
another's write. The swap transaction takes it, and through it every swap, the
resident verbs and `layout apply` (ADR-0050); up, restart, restore, update, install
and `layout save` take it in their own flows. Distinct from the dashboard's
in-process `swapMu`.
_Avoid_: swap mutex, config lock

**pp / tg**:
Prompt-processing and token-generation throughput. Reported separately, never
blended into one number. When speculation is on, acceptance (accepted drafts
over drafted tokens) is reported beside pp and tg, because a tg number alone
cannot be compared across prompts.
_Avoid_: tok/s, throughput, speed

**Capability case**:
One prompt in `villa eval`'s embedded suite with a deterministic grader (exact,
regex, json, tool or no_tool) and a token bound (`internal/eval`, ADR-0018). A run
gives each case one outcome: passed, failed, unconducted (no reply was obtained)
or skipped (a tool-call case while tools mode is off). The model never grades its
own reply.
_Avoid_: test, benchmark, eval item, prompt (for the whole case)

**Eval baseline**:
A complete `villa eval` run accepted with `--record` as a model's known state,
keyed by model, quant and suite version (`internal/evalstore`). Backend, image
digest, speculation, ctx and tools mode are provenance recorded beside it, never
part of the key. A case that passed in the eval baseline and fails now is a
regression. A run with an unconducted case is never recorded.
_Avoid_: golden, snapshot, reference run, benchmark baseline

### Knowledge and retrieval

**Memory**:
The vector store plus embedding service that give the chat UI persistent
knowledge. Bare "memory" is this feature; the fit constraint is always spelled
out as the "memory envelope".
_Avoid_: RAG, vector DB, knowledge store, memory stack

**Recall index**:
The indexed set of past chat transcripts the memory stack retrieves from.
_Avoid_: history, chat memory, conversation store

**Embedding skew**:
The recorded embedding identity of the recall index no longer matching the
configured one, making retrieval untrustworthy.
_Avoid_: index drift, stale embeddings, mismatch

**Staleness**:
How far the recall index has fallen behind the live chats. Unevaluable is a
distinct state from zero.
_Avoid_: lag, freshness, out of date

**Web guard**:
The classifier that flags prompt-injection patterns in fetched web content. It
flags and annotates; it never drops or rewrites content.
_Avoid_: filter, sanitiser, injection blocker, firewall

**Closed network**:
The `Internal=true` podman network (`villa-closed`) every service with no runtime
need to reach off-box joins, so its zero egress is enforced rather than measured.
Inference (`villa-llama` and the resident slots) is one of them (ADR-0043). Open
WebUI joins it and the routed `villa` network (ADR-0036).
_Avoid_: aux network, internal network (that is the sandbox's), private network

**Bounded outbound**:
The proven limit on what the stack may reach off-box: image and model pulls,
and nothing else.
_Avoid_: network policy, egress rules, firewall

### Pins and updating

**Pin**:
The exact version of one component the stack runs: a digest, a version tag, or
a checksummed asset. Never a floating tag.
_Avoid_: version, tag, image, release

**Vetted pin**:
The pin villa shipped, compiled into the binary. It is a claim about hardware:
someone proved it on a gfx1151 box. A digest that merely resolves is not vetted.
_Avoid_: default pin, shipped version, baseline

**Effective pin**:
The pin this host is actually running, recorded after a proven update. Equal to
the vetted pin on a fresh install; they diverge only when an update commits.
_Avoid_: current version, installed pin, actual

**Pin manifest**:
The signed document that offers new pin values. It may supply values only,
never a new component, registry, pin shape, or URL.
_Avoid_: update feed, release JSON, index

**Subsystem**:
The unit an update moves and proves as a whole: inference, chat, memory,
search, agent. It is the verify verb's scope, so memory means Qdrant plus the
embedder.
_Avoid_: service, container, component (for this sense)

**Owned persistent state**:
The mutable data volume that holds a subsystem's state: chat's and
memory's. For a subsystem that owns it, the image is not the state being
changed. A read-only mount is never owned state.
_Avoid_: data, storage, persistence, volume (unqualified)

**Data snapshot**:
The copy of a subsystem's owned state, exported while the service is stopped,
and part of its rollback target. Taken from a running service it is torn, which
is worse than none.
_Avoid_: backup, dump, export, copy

**Refusal**:
Villa declining to act because it cannot vouch for the outcome: an
already-unhealthy subsystem, data it could not snapshot. Distinct from a
failure: nothing was changed and villa did not cause it.
_Avoid_: error, abort, rejection (for this sense)

**Reject**:
A proof or check that could not be conducted. Never a confident negative: the
thing may be perfectly fine and villa cannot show it. "Could not check" is not
"up to date".
_Avoid_: fail, unknown, error, inconclusive

**Rollback incomplete**:
A rollback that itself failed, so villa does not know what is running. Never
reported as a clean rollback, and never accompanied by a claim the stack is
untouched.
_Avoid_: partial rollback, degraded restore, partial failure

### The workspace agent

**Workspace**:
A folder the operator has registered with `villa workspace add`, persisted in
config, and the one read-write mount a task's sandbox gets. The registration is
the grant.
_Avoid_: folder (unqualified), directory, project, grant (as a noun)

**Task**:
One instruction run against one workspace, with a persisted record and a
result. Follow-ups are a new task; there are no sessions.
_Avoid_: job, session, run, request

**Task record**:
The persisted, `--json`-frozen account of a task: its state, files, approvals,
grounding report, observations and the approved skills it mounted. Its state
machine decides the exit code.
_Avoid_: log, history, transcript

**Observation**:
What villa itself read at a path the harness reported written, once, after the
run: present (with size and sha256), absent, or unobserved when the read failed
for any other reason. The file event is the harness's word; the observation is
villa's. An absent observation flags the task (ADR-0047). A reported path outside
the workspace and the skills mount is unobserved, never read from the workspace
(ADR-0051).
_Avoid_: verification, check, confirmation

**Approval**:
A task's request to perform a write-class action, answered by the operator.
The class comes from the harness's tool layer; villa's table decides.
_Avoid_: permission, prompt, confirmation

**Taint**:
A mark on a task that it has read content from a source outside the operator's
control (today only `web`). A tainted task's write and execute actions ask in
every mode, and the mark is one-way for the life of the task. A pattern, not a
proof, like the deletion rule; workspace files do not taint (ADR-0040).
_Avoid_: dirty, untrusted, poisoned

**Approved skill**:
A skill directory under `$XDG_CONFIG_HOME/villa/skills/<name>/` whose tree hash the
operator recorded with `villa skill approve`. A task mounts a staged copy of it
read-only, and only when the copy matches the recorded hash. A changed skill is not
mounted, and doctor warns. `villa skill revoke` withdraws the approval and leaves the
directory alone. The hash records bytes, not a review. An approved skill does not
taint the task (ADR-0051). Distinct from an **approval**, which answers a task's
write-class action.
_Avoid_: trusted skill, vetted skill, installed skill, plugin

**Research task**:
A task of `kind: research`: one question answered from the open web by a bounded,
host-side loop of search, read and report, run by the same runner as a workspace task
with no sandbox, no tools and no workspace. Its budget (rounds and a soft time limit) is
printed at start. It is tainted from its first fetch, and ends `flagged` when it found no
source, every source was flagged by websafe, a claim has no source or the report carried
active content (ADR-0045).
_Avoid_: deep research, web task, search task

**Research report**:
A research task's plain-text artifact, `tasks/<id>.report.txt`: the model's defanged body,
a delimiter line with a per-report random token, then villa's numbered source list with
each source's websafe flag. Model output over untrusted pages, so flagged and defanged,
never claimed safe.
_Avoid_: answer, summary, markdown report

**Sandbox**:
The per-task libkrun microVM with one workspace mounted read-write, on the
internal network, with root inside as the documented boundary.
_Avoid_: container (unqualified), VM, jail

**Bridge**:
The in-sandbox `villa` process that fronts the harness's server over the
container's stdio, the only channel across the VM boundary.
_Avoid_: agent, proxy, shim

**Runner**:
Villa's host-side driver of one task: launches the sandbox, answers approvals,
narrates, cancels, audits. Lives in the dashboard service.
_Avoid_: worker, daemon, scheduler

**Tools mode**:
The chat unit served with the model's own chat template so tool calls parse.
One config flag; coding mode implies it. A tool server needs it, and is not it.
_Avoid_: jinja mode, agent mode, function calling

**Tool server**:
Villa's own two read-only OpenAPI services that publish web search and recall
search to Open WebUI as model-callable tools: `villa-tools-web` on the routed
network and `villa-tools-recall` on the closed one, registered from the rendered
environment. A fixed set; there is no operator-named tool, image or URL. It
publishes tools, where tools mode only lets the model call them.
_Avoid_: MCP server, plugin, tool container, function server

**Grounding audit**:
The second pass villa runs after a task, one chat completion per document the
task wrote, asking the same model to mark each claim as supported by a file the
session read or unsupported. A file the session read under the skills mount is
taken from the task's staged copy, never the workspace (ADR-0051). It reports and
never edits. A clean audit is "the auditor found none"; it is never evidence that a
document is correct.
_Avoid_: grounded, verified, fact-checked, validation

**Flagged**:
A task that finished with claims the grounding audit could not support, whose
audit could not run, or with a reported file absent after the run. Exit `2`,
never `0`; the document is left as written.
_Avoid_: warning, partial, degraded
