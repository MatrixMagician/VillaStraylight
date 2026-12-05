# VillaStraylight

A single Go CLI (`villa`) that stands up a private, local AI workspace on your own hardware, auto-detecting an AMD Strix Halo (gfx1151) Fedora host, recommending a memory-fitting model/quant/context, generating rootless Podman Quadlet units, and orchestrating llama.cpp (ROCm) inference plus an Open WebUI chat front-end behind a loopback-only control dashboard. Inference is local, and there is zero telemetry. Outbound happens only when you run a command that fetches something (a model pull, an image pull, an update check); nothing fetches on a timer or in the background. A workspace task can run detached, on your own machine, with no outbound.

![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)

VillaStraylight is for privacy-conscious power users who want a ChatGPT/Claude-class experience that runs entirely on their own machine, with no data leaving the box. `villa` is the **control plane only**: the AI services (llama.cpp `llama-server`, Open WebUI, the optional Qdrant + local-embeddings memory stack, and the optional SearXNG web-search service) are integrated OSS components, not rebuilt; the optional coding agent is the pinned, checksum-verified Crush binary. Telemetry is off in everything villa launches: first-party components emit none, and the coding agents (Crush, Claude Code) start with their telemetry and update switches set, checked by a network capture of each (ADR-0039). The one disclosed exception is Crush's release check against `api.github.com`, which has no switch; `villa code --offline` refuses it, and a capture of all three agents under that flag shows nothing leaving the box (#389).

To report a vulnerability, see [SECURITY.md](SECURITY.md). The trust boundary, each control with the test that holds it, and the known gaps are in [docs/THREAT_MODEL.md](docs/THREAT_MODEL.md).

> Status: **v1.24 shipped** (tag `v1.24`). Built milestone by milestone. Every addition kept the zero-telemetry, loopback-only posture:
> - **v1.0**: Vulkan-only MVP: detect -> recommend -> install -> Open WebUI chat -> control dashboard.
> - **v1.1**: the ROCm/HIP backend with a transactional `backend set` switch and an honest A/B `bench`. (ROCm shipped opt-in here and became the default in a later revision; Vulkan RADV remains selectable as the fallback.)
> - **v1.2**: operability: `villa doctor`, saved bench `--compare`, cumulative usage, `backup`/`restore`, and a guided TUI install.
> - **v1.3**: strictly-local memory & knowledge: a Qdrant + local-embeddings stack wired into Open WebUI Memory/RAG, plus conversational `recall`.
> - **v1.4**: an optional strictly-local terminal coding agent (Crush) wired over loopback to a fit-guarded coding model, proven zero-outbound at runtime.
> - **v1.5**: opt-in web-search grounding: a containerized SearXNG wired into Open WebUI's native web search, with grounded fetch -> embed -> cite through an SSRF-guarded, injection-guarding `villa-websafe` loader. Strictly opt-in / default-OFF (byte-identical to v1.4 when disabled); outbound is provably bounded (`villa verify search`) and prompt injection is reduced-and-flagged, never claimed eliminated.
> - **v1.6**: structural consolidation, and a transactional install. The residency proof, the Open WebUI protocol, the subsystem gates, the verify shape and install's decisions each became one module instead of being re-implemented per caller. `villa install` now captures before mutating and rolls back on failure (ADR-0003), so a failed install no longer leaves a running-but-unproven stack. That was the one stack-mutating flow outside the capture-prove-rollback discipline. Config-load seams that silently defaulted now fail closed.
> - **v1.7**: the resident set, a lint gate that can fail, and docs that match the tree. `villa model resident` holds several models loaded at once, each on its own loopback port, so switching between them costs no cold load. It is an alternative to `model swap`, fit-guarded across the whole set and transactional (ADR-0003). The dashboard was rebuilt around a status strip. `make lint` was repaired: the old target ran its `go vet` fallback when the LINT failed, so the gate could never fail and misreported why; the linter is now pinned in one place and the standing backlog is 0. Every document was audited against the tree: the claims that had stopped being true are gone, the enumerations that go stale now point at their authority, and a docs grep-gate fails the build on a dead reference or a retired claim.
> - **v1.8**: `villa update`: the transactional check -> fetch -> prove -> prune lifecycle. Every pin was a compile-time constant, so "a newer version exists" had no representation anywhere in the tree, and eight of ten pins had already drifted. A pin now has a VETTED value, which villa shipped, and an EFFECTIVE value, which this host runs. New pins arrive in an ed25519-signed manifest that may supply values only, never a new component, registry or URL, and that is refused below a serial it has already seen. Applying proves each subsystem before and after it changes it, one subsystem at a time: a pre-existing failure is a refusal, since villa did not cause it, and an unprovable new image rolls back with villa saying it *may* be fine. A live incident then showed that an update to chat or memory changes their data as well as the image, so those two are stopped while their volume is snapshotted, and a rollback restores the data alongside the pin.
> - **v1.9**: speculation, vision, and a device-access gate, each licensed by a measurement. `speculation = ngram` renders llama-server's `ngram-mod` behind the inference seam, is resolved by `villa recommend` from a catalog qualification an on-hardware probe earned, and is swapped by `villa speculation set` on the same capture -> prove -> rollback transaction as `backend set`; `villa bench` reports draft acceptance beside pp and tg. A draft-model sidecar was measured too and loses on every seed entry (all MoE), so it did not ship then (ADR-0006); the first dense entry reopened it (ADR-0009). A catalog entry may declare a vision projector sidecar, pulled and verified with the model and reserved as its own fit term, so an image attached in Open WebUI is answered. Preflight gained PRE-08: can the invoking user open `/dev/kfd` and a render node, refused before anything is written with the exact group fix.
> - **v1.10**: the draft sidecar, on the first dense catalog entry. `qwen3.8-27b` joined the catalog with its geometry read off the GGUF header, and the draft ADR-0006 had rejected was measured again on it: the model's own multi-token-prediction head, shipped as a separate file, took cold generation from 11 to 20 tokens per second, and combined with `ngram-mod` it won every cell. `speculation = draft` renders that sidecar behind the inference seam; a `Draft` embeds the sidecar shape and adds a catalog-qualified `spec_type`, so MTP is a spec type rather than a mode. The residency proof reads the journal as model-load blocks and proves the draft as a second model, with a CPU-resident draft a FAIL (ADR-0009). Two bugs fell out of the proof and were fixed: a speculation refusal printed an OOM warning, and `recommend --save` rewrote the config from defaults.
> - **v1.11**: the workspace agent. `villa work <folder> "<instruction>"` runs one instruction against one registered folder inside a per-task libkrun microVM, on an internal network that reaches the served model and nothing else, with the pinned Crush harness driven by a bridge villa ships inside the VM. Reads are free, every write asks unless `--auto`, and deletion asks in every mode as a command pattern, not a proof. After the run the same model audits every document the task wrote against the files it read; a claim it cannot support flags the task (exit `2`), and a clean audit means the auditor found none. The runner lives in the dashboard service; `villa task` and the dashboard's panels answer approvals. `villa tools-mode enter|exit` serves the chat unit for tool calling on the same capture -> prove -> rollback transaction as `backend set`, with a context floor measured on hardware, and `villa sandbox build` builds the task image on this host and records its digest as the effective pin. Every number the spec left open was measured on the live stack before the tag: the ctx floor, the VM memory default and the audit's strictness.
> - **v1.12**: the first signed pin manifest, and proofs that assert the answer. The compiled-in pins were re-vetted on hardware (six moved and were proven; the rebuilt `rocm-7.2.4` tag was refused because it streams garbage under n-gram speculation), and the first manifest is published: serial 2, valid for twelve months, signed offline, attached to the release, so `villa update --check` returns a real verdict instead of "could not check". The release workflow carries the manifest forward to each new tag without a key in CI. The cutover generation probe that every transactional verb gates on now checks the content of the reply: a reply without `ok`, or one repeated byte, rolls the cutover back. `villa up` restarts a running service whose unit changed instead of writing a unit nothing applied, and `villa doctor` reports the last recorded update check beside `status`.
> - **v1.13**: the dashboard reskinned, the catalog refreshed, and a gate that reads its own probe. The control dashboard is rebuilt in the Neuromancer-noir language with two read-only endpoints: `GET /api/pins` shows every component as tag@digest-head, never the tag alone, and `GET /api/journal` is one scoped `journalctl --user` tail over villa's units. Catalog 2026.09.4 refreshes the bootstrap and validation entries to measured Qwen3.5 GGUFs. The ROCm preflight gate now reads the linux-firmware date and HSA viability that `villa detect` already probed, so on real hardware `ROCM-PRE-firmware` and `ROCM-PRE-hsa` PASS or FAIL instead of warning forever; `firmware_date` joins `HostProfile` as schema 4. `make dev-deploy` runs the dev-host build, restart and doctor sequence.
> - **v1.14**: ten advisories closed, an api key on inference, and rollbacks fixed. llama-server now requires an api key, generated once and handed to every unit through a 0600 `EnvironmentFile=`, never an Exec line. Task VMs reach inference only through `villa-inferproxy`, which forwards two routes and injects the key (ADR-0011). The dashboard refuses DNS-rebinding Host headers and connections from other local users, and a workspace grant can no longer contain the villa binary or sensitive home directories. Every rollback now restores what it says it restored, and stack mutations take a cross-process lock (ADR-0010). `make ci` runs govulncheck, and fuzz targets cover the parsers that take untrusted bytes.
> - **v1.15**: one home each for applying the stack, calling inference, swapping, and reading health. An architecture review found five places where the same work was re-assembled by every caller, and each one hid a bug. `internal/stackapply` derives every unit from the config, so `villa up` no longer silently drops coding mode (ADR-0013). `inference.Client` owns the api key and every llama-server route, and an AST gate fails the build on a bypass, so doctor's search-residency drive now authenticates (ADR-0014). One swap transaction owns the lock, the restart set, the proof and the rollback: `bench --ab` can no longer switch backends unlocked, a backend switch restarts the resident models it rewrote, and the proof targets the model actually served (ADR-0015). Every verb that writes config or stops a service now holds the lock, so a rollback cannot revert it. A status run probes the host once instead of up to three times, and the dashboard stops showing a stale agent panel (ADR-0016). Doctor decides from the loaded config (ADR-0017), which surfaced and fixed a sandbox-network check that failed on every sandbox-on host.
> - **v1.16**: a capability check, one registry of backup entries, and a prompt cache the fit counts. `villa eval` runs an embedded suite of capability cases against the served model, greedily and on command, and compares each with a baseline recorded for that model, quant and suite version; a case that passed then and fails now is a FAIL, and no baseline is a REJECT, never a pass (ADR-0018). `villa eval --record` accepts a run as the baseline. Every stack apply and `villa code` now heal a stale inference key in `crush.json`, keeping `crush.json.bak`; any other edit of yours is still never overwritten (ADR-0019). Backup entries are one ordered registry, so `eval-baselines.json` is archived with the rest; the manifest is schema 5, an older villa refuses a v5 archive, and restore replaces the baselines verbatim and warns naming any current baseline the archive lacks (ADR-0020). Every chat `llama-server` now renders `--cache-ram 8192`, and the 8 GiB prompt cache is a term of the fit in `recommend` (a `+ prompt cache` row, `prompt_cache_bytes` in `--json`, schema 8), per resident unit, in the coder fit and in install's memory floor (ADR-0021). On a 64 GB host that reserves 8 GiB more, so a pick there may be smaller and install's free-memory gate is stricter; an existing host sees unit drift and one llama restart on its next `villa up`.
> - **v1.17**: ROCm 10.0 is the default backend, and a model swap decides vision. `rocm` now means kyuz0's `rocm-10.0` image (llama.cpp build 11430, which loads `qwen4exp` models the old default could not), pinned as a rolling digest like `vulkan-radv`, after an on-hardware vet of every ROCm catalog entry in each qualified speculation mode plus vision and tools; `rocm-7.2.4` keeps the old image reachable by name (ADR-0022). `villa model swap` now writes the target's vision answer, so a vision stack swaps to a text-only model and back without a hand edit, prints `vision turned off` or `vision turned on` when it changed, and pulls a projector the weights were fetched without (ADR-0023, #299).
>   - **v1.17.1** (patch): a swap sizes its target at the ctx it will serve. `villa model swap` checks the fit at the configured `ctx` (raised to the entry's agent ctx in tools mode) with the persisted speculation mode, not at the catalog default. When the target does not fit there it falls back to the target's `default_ctx` and prints `ctx reset to …`; an unqualified speculation mode is refused before anything is pulled or written; the dashboard's fit column runs the same rule (ADR-0024, #301).
> - **v1.18**: four new services on a closed network, and Qdrant's telemetry off. Qdrant reported anonymized telemetry on every memory install from v1.3 to v1.17.1, because villa never set `QDRANT__TELEMETRY_DISABLED`; v1.18 renders the switch (#348) and a guard test audits every rendered container for one. Every service with no runtime egress (Qdrant, the embedder, the reranker, the extractor, the voice pair, image generation) joins `villa-closed`, a podman network with `Internal=true`, so it has no route off-box; Open WebUI joins both networks and `villa doctor` compares the running networks with the rendered units (ADR-0036, #333). The versatility wave (#306) adds opt-in services, each sized from a footprint measured on the gfx1151 host: voice, `villa install --voice`, whisper.cpp on Vulkan plus Kokoro on the CPU, proven by a spoken round trip that also reads where whisper ran (ADR-0030, ADR-0037); image generation, `villa install --image`, stable-diffusion.cpp's sd-server on Vulkan RADV with an eager-loaded reservation and a two-signal placement proof (ADR-0032); document extraction through Apache Tika with OCR, so a scanned PDF reaches the knowledge base (ADR-0033); and a cross-encoder reranker behind Open WebUI's hybrid search (ADR-0028). Their footprints are one ordered reservation registry (`recommend` schema 9, ADR-0027). The catalog gains `gemma-4-31b` and `glm-4.7-flash`, the GGUF witness learns sliding-window attention and the fit counts the sliding-window cache and a one-checkpoint cap (ADR-0029, ADR-0034). A stack apply now stops and removes the units a config no longer renders, so turning a subsystem off is an edit and `villa up` (ADR-0035). `villa doctor` sizes the agent proof budget from the measured decode rate (ADR-0031). `villa update` now restarts every unit its apply changed (ADR-0038). After upgrading, one `villa up` writes the closed network and restarts Open WebUI, Qdrant and the embedder.
>   - **v1.18.3** (patch): an opt-in Qwen Code agent, and the coding agents' telemetry is now measured. `villa code --agent qwen` launches a PATH-resolved Qwen Code against the served endpoint. villa owns its configuration (a villa-written `settings.json` under `<config dir>/villa/qwen`, selected with `QWEN_HOME`, rewritten on every launch) and sets the two telemetry switches in the environment, because a repository's own settings file re-enabled usage statistics in the capture (#375, #391). ADR-0039 widens the privacy claim to the coding agents villa launches, backed by interactive network captures of Crush, Claude Code and Qwen Code under their real launch contracts (#372, #373, #385; the harness is `docs/prototype/qwen-code/`). The captures found one missing switch, now set: Claude Code's first launch fetched the official plugin marketplace (#388). One request cannot be switched off and is disclosed: Crush checks `api.github.com` for a release at every start (decision #389). `villa code` now warns when a launched agent's installed version is not the one that was captured (Claude Code 2.1.317, Qwen Code 0.26.6; #376, #394), and `docs/RELEASING.md` lists the re-vet steps. The opt-in Qwen target is a feature carried in a patch tag, by the maintainer's choice of number.
>   - **v1.18.2** (patch): install, uninstall, update and the voice proof stop leaving things behind or timing out. `villa uninstall` now removes the Qdrant data volume even when memory was turned off first (#342, #379). A re-install restarts a running dashboard onto the new binary, and a failed first install undoes the dashboard's boot-survival link (#338, #339, #380). The voice proof's round trip stops at its deadline and the deadline has a margin over the worst case (#350, #381). `villa update` waits for the services a proof drives before it proves, so a first update after an upgrade no longer refuses on a loading embedder, and ADR-0038 records why an update's rollback does not restart a stopped orphan (#359, #382). Also in this release: the Qwen Code trial for `villa code` (#372, #378), a measurement with no shipped code; its follow-ups are #373 to #377.
>   - **v1.18.1** (patch): `catalog_path` is honored everywhere, and Go 1.26.10. `catalog_path` in `config.toml` was documented as an external catalog override, but `model swap`, `model list`, `model pull`, the stack apply behind `villa up` and `restart`, `status`, `backend`, `coding-mode`, resident models, `install` and the dashboard read the embedded seed unconditionally, so a curated entry could be recommended but not swapped to, listed or rendered. One resolver (explicit override, else the configured `catalog_path`, else the seed) now answers for all of them (#369). Go moves to 1.26.10 for GO-2026-6809 in `crypto/x509`, which govulncheck reported as reachable through the dashboard server (#370).
> - **v1.19**: doctor checks what the served model can do, a what-if recommendation, an offline agent launch, and Fedora 45. `villa doctor` reads the served model's `/props` and fails when the config claims vision or tool support the model does not report (`CAP-01`, `CAP-02`, #403); an absent answer is a WARN, never a pass. `villa recommend --envelope 64GiB` sizes a pick against a memory envelope this host does not have, says so in the output and in `--json`, and refuses `--save` (#406). `villa code --offline` points the proxy variables at a closed port and exempts only the model server, so Crush's release check is refused; the agent's own shell loses HTTPS too, which is why it is opt-in (#389, ADR-0039). `villa up` starts a stopped stack whose units already match the config instead of reporting no changes (#399). Fedora 45 with Podman 6 is a tested platform: the stack, the three egress proofs, the Vulkan fallback, backup and restore, and a workspace task in the microVM were run on it, PRE-07 reads the probed firmware date, and PRE-02 warns on a Podman major newer than 6 (#400, #401, #402). `villa sandbox build` works again: Fedora dropped the pinned LibreOffice build, so the pin moved to 26.2.7.3 and the build enables the updates archive (#409). Go 1.26.11 for GO-2026-6859. `SECURITY.md` and [a one-page threat model](docs/THREAT_MODEL.md) state the trust boundary and nine known gaps (#405). No pin in the signed manifest moved (serial 2 carried forward).
> - **v1.20**: inference loses its route off the box, Crush v0.101.0, and a workspace task that checks its own output. `villa-llama` and every resident slot join `villa-closed.network` only, so inference has no route off-box (ADR-0043, #349, #364). Crush is pinned at v0.101.0: its Catwalk v3 model schema is rendered, a v2 render reads as unchanged, and workspace tasks deny the four subagent tools it added (#436). Crush's `request_timeout` is sized from the served context and healed with the inference key (ADR-0044, #351). A workspace task now refuses before the sandbox starts when the served model reports no tool-call support (#439), or when the workspace ships project skills that Crush would advertise to the task (#438). The sandbox also disables Crush's three builtin skills. `villa work` prints the runner's refusal reason (#444). A task record carries villa's own read of every file Crush reported writing, taken after the run: present with size and sha256, absent, or unobserved. A reported file that is absent flags the task (ADR-0047, #437). `villa update --check` never offers a version older than the one the host runs (#435). The dashboard answers the workspace-agent gate per request, so no restart is needed after `install --workspace-agent` (#418). The Vulkan chat unit and the image unit run without `seccomp=unconfined` (#343). A decode rate read under draft speculation is labelled a lower bound (#353). `villa backend set rocm-6.4.4-rocwmma` and `villa speculation set` refuse to pair that image with speculation, which its llama.cpp build 7690 cannot parse (#447). The signed manifest stays at serial 2 on purpose: it cannot yet say which villa versions a moved pin needs (#445).
> - **v1.21**: villa's own tool server, a research task, and models outside the catalog. `install --tool-server` adds two fixed units that Open WebUI calls as OpenAPI tool servers: `villa-tools-web` (web search through websafe) and `villa-tools-recall` (search your own past chats), each with its own bearer, and recall on the closed network with each answer scoped to the calling account (ADR-0042, #360-#362). `villa verify tools` proves it in seven legs and doctor reads the last result (#363). A capture against the pinned Open WebUI showed each account's own id reaching recall, and the recall connection is admin-only. `villa research "<question>"` runs a bounded host-side research task: it searches through SearXNG, reads pages through websafe, writes a report with numbered sources and audits it, with no task VM, file tools or shell (ADR-0045, #408). Web content entering a workspace task moves its writes and executes to ask, even under `--auto` (ADR-0040, #404). `villa catalog add <url>` builds a catalog entry from a commit-pinned Hugging Face GGUF URL, hashing the file and reading its header (ADR-0041, #407). `villa install` works on a fresh host again: since v1.15 it refused before doing anything because the stack lock's directory did not exist yet (#450). Web search gains a third result engine, mwmbl (`api.mwmbl.org`), so it still answers when DuckDuckGo and Brave both refuse a host. Wikipedia and Wikidata fill only SearXNG's infobox. A host installed earlier gets mwmbl on its next `villa install` (#454, #456).
> - **v1.22**: a dashboard for every loaded model, and a guard before a stop. The Models panel becomes a rail with one row per model, primary and resident, showing live state, tok/s while generating (`measuring` until the first request completes), footprint and an "N / M ready" count (#460). Resident models can be added and removed from the dashboard, each catalog row showing whether it fits before you click (#466). A Needs attention panel lists doctor's non-PASS findings with their remediations; the proofs that drive load are skipped on a poll and the panel says so (#468). A Benchmarks panel shows saved bench reports and eval baselines, with the kernel on every row; a baseline with an unconducted case reads incomplete, never pass (#467). The Journal panel filters by unit, priority and text (#469). GPU temperature, power and clock come from amdgpu hwmon onto the dashboard and into every bench report (#465). The speculation draft acceptance rate appears in `villa status` and on each rail row, Unknown when speculation is off (#464). `model swap`, `model resident rm`, `backend set`, `speculation set`, tools and coding mode, and the dashboard's switch refuse to stop a model that is mid-request, naming the model and request count; `--force` overrides it (#461). CI and the release workflow now fail when the published pin manifest would be refused by the build being shipped (#470). ADR-0048 makes ROCm 10.0 the only GPU runtime; the research for moving image generation and speech-to-text onto it is in `docs/research/rocm-image-and-stt.md` (#473). No pin moved (serial 2 carried forward).
> - **v1.23**: ROCm 10.0 for every GPU unit, villa-built images, and a backlog of fixes. The rocm-7.2.4, rocm-6.4.4, rocwmma and Vulkan inference backends are removed; a config naming one loads as `rocm` and is committed on the next `villa up`, and `villa backend set` exits non-zero naming ADR-0048 (#494, #499). Image generation and speech-to-text run on ROCm 10.0 from images villa builds on the host with `villa build image|voice` (ADR-0052, #496, #497), and `villa up --dry-run` refuses an absent villa-built image the way `villa up` does (#498). The last Vulkan code is gone behind a build gate (#476). `model swap` counts resident slots (#488); doctor reports lingering (#458); a crash-looping unit ends a swap's ready wait early, quoting its last log line (#446); a post-ready timeout says what villa saw, and a failed bench warmup is recorded (#500); every stack apply heals SearXNG's settings.yml (#456); GPU busy reads Unknown beside a second ROCm process (#491); `villa task cancel` and `deny` work again (#514). `villa-manifest-sign build --from` builds the next manifest from the previous signed one (ADR-0053, #445). ADR-0054 records that a launched coding agent keeps its route off-box (#377). Known issue: llama.cpp's n-gram speculation can stall a slot for minutes (#459); `villa speculation set off` avoids it. No pin moved (serial 3 carried forward).
> - **v1.24**: **saved layouts, approved skills for tasks, and one gateway for every loaded model.** `villa layout save|apply|ls` names a whole model arrangement, the served model with its quant, ctx, speculation and vision plus every resident slot, and switches to it in one swap transaction that fits as a whole or is refused, and proves or rolls back as a whole (ADR-0050, #463). `villa model resident add` and `rm` run in that transaction too: each restarts and proves `villa-llama`, `add` proves the slot it started, and every residency proof compares GTT-used with the weights of every loaded server. `villa skill approve|ls|revoke` records the hash of a skill directory under `~/.config/villa/skills/`. A workspace task mounts a staged copy read-only at `/skills` only while that copy matches the hash; a skill edited after approval is left out, named in the task log and a doctor WARN, and an approved skill does not taint the task (ADR-0051, #438). `villa install --gateway` adds `villa-gateway`, one loopback `/v1` endpoint (port 8079) that routes by the request's `model` to the served model and every resident slot, behind its own bearer and never the inference key; an id it does not route is a 404 that lists the ids. `villa code --model <id>` starts Crush on any of them from a `crush.json` of villa's own, and never reads or writes yours (ADR-0049, #462). Measured on the dev host: with two resident slots loaded GTT-used read 38.5 GB against 30.3 GB of summed weight files, and it rose by more than the added weights on every add; five layout switches took 15 to 26 s each, and a resident add about 16 s with the primary down for 4.6 s; through the gateway one completion per id, in both spellings, came from the unit that serves it, and an unknown id got the 404; a task followed an approved skill, and after the skill was edited the next task ran without it. Not run on hardware: `villa install --gateway` itself (the gate was set by hand and applied with `villa up`), an interactive `villa code --model` session, `layout apply` under coding mode, and a restore of an archive holding `layouts.json`. No pin moved (serial 3 carried forward).
> - **v1.23.2** (patch): **the n-gram speculation stall, again.** Build 12881 did not end it: a fixed sequence of ten requests at temperature 0 stalled a slot in 4 of 4 trials (#523). The ROCm 10.0 pin moves to kyuz0's rebuild on llama.cpp build 13000 (`sha256:7f6a1a4a…`), which answered the sequence in 9 of 9 scratch trials and as the live unit. The sequence is now a re-vet step for every ROCm image (`docs/prototype/ngram-stall/`), since the bench that vetted 12881 did not catch it. Re-vetted on the dev host: residency and offload proofs, the eval suite equal to its baseline, two benches. The manifest stays serial 3, carried forward.
> - **v1.23.1** (patch): the n-gram speculation stall is gone. The ROCm 10.0 pin moves to kyuz0's rebuild on llama.cpp build 12881 (`sha256:5fcbd4a8…`). Build 11430 could stall a slot for minutes under `ngram-mod` when it re-processed or restored a prompt it had served; on 12881 two benches with n-gram on ran 12 requests through 11 checkpoint restores with no stall, at 360 tok/s decode (#459, #518). The new pin was re-vetted on the dev host: residency and offload proofs, bench and the eval suite. `backend-rocm-10.0` was never in a signed manifest, so under ADR-0053 the pin reaches hosts through this release, not a new serial; the manifest stays serial 3, carried forward.

## Requirements

- Go 1.26+ to build the `villa` binary (see `go.mod`).
- Fedora Workstation 44 or 45 on AMD Strix Halo (gfx1151), the only supported host platform for v1. Tested set: Fedora 44 and 45 (45 on kernel 7.3.3, Podman 6.1.3, crun 1.31; on 45 the preflight and doctor checks, `verify search/memory/agent`, backup/restore and the krun task VM were run, and voice and image generation were proven on their ROCm images on Podman 6.2 (#496, #497); the reranker and the extractor were not re-proven there). The architecture leaves room for a future macOS/Apple-Silicon backend, but it is not yet implemented.
- Podman v5 or v6 (rootless) with the user socket enabled (`systemctl --user enable --now podman.socket`): `villa` drives the AI stack through rootless Podman Quadlet/systemd units, not Docker. `villa preflight` warns on a Podman major newer than 6.
- A ROCm/HIP capable GPU stack for the inference backend (ROCm 10.0, the only one, ADR-0048), with `HSA_OVERRIDE_GFX_VERSION=11.5.1` in the runtime environment: the ROCm preflight gate refuses bring-up if it is absent. ROCm also expects a kernel and `linux-firmware` at or above the pinned floors (`villa preflight --backend rocm` reports both).

`villa preflight` checks these host requirements (iGPU enumeration, Podman rootless readiness, SELinux/linger state, and disk/memory floors) and tells you what is missing before you install anything.

## Prerequisites: kernel parameters

VillaStraylight targets AMD Strix Halo's unified memory: the CPU and iGPU share one physical RAM pool. To let llama.cpp offload large models onto the iGPU, the host kernel must allow the GPU to address that pool dynamically.

### Unified dynamic memory

Many guides statically partition memory between the CPU and iGPU (e.g. locking 32 GB for video), which wastes the locked share whenever the GPU is idle. With unified dynamic memory, the GPU can access nearly all system RAM (up to ~124 GB) on demand, and the CPU can use it when the GPU does not.

> Performance note: benchmarking by Lars Urban shows a 5–12% performance increase from setting `amd_iommu=off` instead of the previously recommended pass-through mode.

### Apply the parameters

Add the parameters to `GRUB_CMDLINE_LINUX` in `/etc/default/grub`, then regenerate the GRUB config and reboot:

```bash
# Edit GRUB_CMDLINE_LINUX in /etc/default/grub
sudo vim /etc/default/grub
#   GRUB_CMDLINE_LINUX="... amd_iommu=off amdgpu.gttsize=126976 ttm.pages_limit=32505856"

# Regenerate the GRUB config, then reboot for the parameters to take effect
sudo grub2-mkconfig -o /boot/grub2/grub.cfg
sudo reboot
```

| Parameter | How it enables unified memory |
|-----------|-------------------------------|
| `amd_iommu=off` | Disables AMD IOMMU entirely, which can improve GPU memory-access performance on Strix Halo unified-memory setups. |
| `amdgpu.gttsize=126976` | GTT size (Graphics Translation Table): explicitly sets the maximum unified memory addressable by the GPU to ~124 GB (126976 MB), overriding default driver limits. |
| `ttm.pages_limit=32505856` | Pinned-memory limit: allows the TTM (Translation Table Manager) to pin up to ~124 GB of pages in high-speed system RAM, so the GPU reads them directly without swapping. |

After rebooting, `villa detect` and `villa recommend` report the enlarged GTT envelope (the usable memory pool is the GTT total, `mem_info_gtt_total`), so the recommended model/quant/context can fit the full unified-memory budget.

## Installation

Build the static `villa` binary from source:

```bash
git clone https://github.com/MatrixMagician/VillaStraylight.git
cd VillaStraylight
make build       # builds ./villa
```

This produces a single static binary at `./villa`. Move it onto your `PATH` if you like:

```bash
install -m 0755 ./villa ~/.local/bin/villa
```

## Quick start

The shortest path from a clean host to a running local AI workspace:

```bash
# 1. Check the host is ready (read-only; reports pass / warn / block).
./villa preflight

# 2. See what model/quant/context fits this machine's memory envelope.
./villa recommend

# 3. Detect, recommend, gate, pull the model, generate units, and bring the stack up.
./villa install
```

`villa install` runs the full managed bring-up: detect the host, recommend a fitting model, gate on a safe host (offering privileged host-prep with per-step consent), download the recommended GGUF model, persist the selection to `config.toml`, render rootless Podman Quadlet units, start inference and Open WebUI, and poll until the inference endpoint is healthy. Re-running with unchanged config is a true no-op. Use `villa install --dry-run` to print the rendered units without writing, pulling, or starting anything.

After install, open the chat UI (Open WebUI, published on the configured chat port, default `3000`) and the read-only control dashboard:

```bash
./villa dashboard        # serves on 127.0.0.1:8888 (loopback only)
```

## Usage

`villa` is a Cobra-based CLI. Every subcommand accepts the global flags `--json` (structured output), `-v`/`--verbose` (per-value provenance), and `--force` (override blocking preflight checks, auditable).

**Inspect the host and pick a model:**

```bash
villa detect                          # print a hardware profile (CPU/arch, iGPU,
                                      # ROCm availability, RAM, usable GTT envelope)
villa recommend --alternatives        # show the fit math and other fitting picks
villa recommend --save                # persist the pick to ~/.config/villa/config.toml
                                      # (recommend reports the backend and an honesty-bounded
                                      #  ROCm hint; the recommended backend is rocm, and a
                                      #  confidently not-ROCm-ready host gets a note naming the blocker)
```

**Validate inference before committing to a full install:**

```bash
villa inference run <name>            # run a model and assert GPU offload + a chat completion
villa inference validate <name>       # full end-to-end: offload proof + chat + context ceiling probe
```

**Manage models:**

```bash
villa model list                      # list catalog models and the currently loaded one
villa model pull <name>               # download and verify a GGUF model into the local models dir
villa model swap <name>               # fit-guard, auto-pull, persist config, restart inference
```

**Hold several models loaded at once:**

```bash
villa model resident ls               # the primary plus every resident slot: port, unit, state
villa model resident add <name>       # fit-guard the whole set, allocate a loopback port,
                                      # auto-pull, render one more unit, start and prove it
villa model resident rm <name>        # drop the slot, stop it and remove its unit
```

A resident slot is a second `llama-server` kept loaded on its own host loopback port, so
switching between models in the chat UI costs no cold load. It is an alternative to `model
swap`. `add` sizes the candidate with the same fit math `villa
recommend` uses, asks whether the whole set still fits the envelope, and refuses with a
remediation when it does not: nothing is written, downloaded, or started on a refusal.
Both verbs run in the swap transaction (ADR-0015, ADR-0050): each restarts the primary
and proves it on the GPU, `add` also proves the slot it started, and a failure rolls the
whole change back. The chat UI lists every resident endpoint alongside the primary. See
[CONFIGURATION.md](docs/CONFIGURATION.md#the-resident-set).

**Inspect and benchmark the inference backend:**

```bash
villa backend show                    # active backend (from config) + resolved digest-pinned image tag
villa preflight --backend rocm        # gate the host for ROCm bring-up (read-only)
villa bench                           # honest throughput of the running backend: separate
                                      # prompt-processing (pp) and token-generation (tg) tok/s
villa bench --list                    # list saved bench reports (read-only)
villa bench --compare                 # compare the two most recent comparable saved reports
```

ROCm 10.0 is the only inference backend (ADR-0048), so there is no backend to switch to. A `config.toml` that still names a removed backend (`rocm-7.2.4`, `rocm-6.4.4`, `rocm-6.4.4-rocwmma`, `vulkan`) loads as `rocm`, `villa doctor` WARNs, and the next `villa up` writes `backend = "rocm"` under the residency proof. `villa bench` measures the running backend and never restarts it. Its flags include `--reps`/`-n` (counted runs, default 5), `--warmup` (discarded warm-up runs, default 1), and `--n-predict` (fixed `max_tokens` per run, default 128).

**Diagnose, measure, back up (v1.2):**

```bash
villa doctor                          # one-shot read-only health diagnosis (preflight + status +
                                      # GPU-residency proof + config-vs-disk drift; 0/1/2 exit)
villa bench --compare                 # compare saved bench reports — per-metric deltas, comparability-guarded
villa bench --list                    # list saved bench reports
villa backup [archive]                # self-describing local archive (config + Open WebUI/Qdrant volumes +
                                      # usage + bench + recall state + crush.json + SearXNG settings +
                                      # eval baselines, the optional ones only when their subsystem is on;
                                      # model weights EXCLUDED, identities recorded)
villa restore <archive>               # transactional restore (capture → quiesce → import → prove → rollback)
villa eval                            # on-command capability check of the served model against its
                                      # recorded eval baseline: FAIL (exit 1) on a regression, REJECT
                                      # (exit 2) with no baseline; no stack lock, writes nothing
villa eval --record                   # accept this run as the baseline for the model + quant + suite
villa eval --json                     # the report as the byte-frozen schema-1 JSON contract
```

**Strictly-local memory & knowledge (v1.3):**

```bash
villa recall index                    # semantically index past chats into an Open WebUI Knowledge collection
villa recall status                   # show recall-index freshness (typed-Unknown when unevaluable, never silently stale)
villa verify memory                   # negative-control-first runtime proof: a real upload→cited answer with zero outbound
```

The memory stack (a digest-pinned Qdrant plus a dedicated local-embeddings `llama-server`, wired into Open WebUI's native Memory/RAG by environment only) is an optional addon enabled during `villa install`. It adds zero new outbound; `villa verify memory` proves that under a real egress block.

**Local coding agent (v1.4):**

```bash
villa install --coding-agent          # optional addon: pin + SHA-256-verify the Crush binary, pre-stage the
                                      # recommended coder GGUF, render crush.json (kill switches, loopback-only)
villa coding-mode enter               # transactionally swap the running stack into a tool-calling coding mode
villa coding-mode exit                # restore the chat model (explicit verb — coding mode never auto-flips)
villa code                            # launch the locked-down Crush agent (telemetry/autoupdate killed) over loopback
villa code --agent claude             # launch Claude Code against the same loopback endpoint instead (needs coding
                                      # mode on and `claude` already on PATH — villa never installs it)
villa code --agent qwen               # launch Qwen Code the same way (villa-owned settings, telemetry opt-outs in the
                                      # environment; needs coding mode on and `qwen` already on PATH)
villa code --offline                  # any agent, fail closed: proxy variables at a closed port, only the model server
                                      # exempt. The agent's shell inherits them, so git clone / go mod download over
                                      # HTTPS fail in this mode (ADR-0039, #389)
villa verify agent                    # negative-control-first proof of zero outbound + no silent cloud fallback
```

`villa recommend` also computes a coder fit at agent-profile context and reports an honest residency mode (`swap` or `shared`); the coder is qualified agent-in-the-loop on the gfx1151 box before it ships in the catalog. Codebase memory is agent-native (LSP + ripgrep + `AGENTS.md`/`CRUSH.md` context files), not a vector index.

**Opt-in web-search grounding (v1.5):**

```bash
villa install --web-search             # opt into the web-search addon: render the SearXNG search service + the
                                       # SSRF-guarded villa-websafe loader, generate their secrets, wire Open
                                       # WebUI's native web search, and prove SearXNG readiness with a real
                                       # format=json query. Persists web_search_enabled=true (default off), so a
                                       # later bare `villa install` keeps it on.
villa verify search                    # negative-control-first, inverse-framed proof that outbound is BOUNDED
                                       # under a real egress block (an ineffective block is REJECTED, never a
                                       # fabricated PASS); also asserts planted injections are stripped+fenced+flagged
```

**Opt-in voice (ADR-0030):**

```bash
villa install --voice                  # opt into voice: pre-stage the whisper model, render villa-stt (whisper.cpp
                                       # on ROCm 10.0) and villa-tts (Kokoro on the CPU), wire Open WebUI's voice
                                       # input and read-aloud, and prove a spoken round trip. Persists voice_enabled.
                                       # The villa-stt image is built on this host when it is absent (ADR-0052):
                                       # a podman build that reaches AMD's ROCm repository, the Fedora mirrors
                                       # and github.com.
villa build voice                      # rebuild the villa-stt image and move the running unit onto it, proven
villa verify voice                     # speak a fixed sentence on villa-tts, transcribe it on villa-stt, compare
```

Voice is strictly local: whisper serves the OpenAI transcription route itself (no shim), the Kokoro image bakes its weights in and was proven to make no outbound call at startup or synthesis, and both units sit on `villa-closed.network` only, which has no route off the box (ADR-0036).

Web search is strictly opt-in and default-OFF: with it disabled the install renders byte-identical to v1.4 and the zero-outbound posture is unchanged. When enabled, a query reaches SearXNG's upstream engines and result pages are fetched, so outbound is no longer zero; that outbound is bounded and provable (`villa verify search`) and shown in `villa status`/`doctor`/the dashboard (the outbound-bounded indicator derives from the real verify result, never a config flag). Fetched pages flow through `villa-websafe`, the sole producer of Open WebUI `page_content`, which SSRF-guards every fetch and runs an injection-guard pass (sanitize -> Unicode-normalize -> provenance-fence -> heuristic classify). The guard reduces and flags prompt injection; it is never claimed to eliminate it, and the browser-side markdown-image exfiltration channel is a documented residual, not closed.

**The workspace agent (v1.11):**

```bash
villa install --workspace-agent       # persist the gate, turn tools mode on, render villa-sandbox.network
villa tools-mode enter                # serve the chat unit with the model's own template (transactional);
villa tools-mode exit                 # exit restores the plain chat unit. Coding mode implies tools mode
villa workspace add <folder>          # register a folder as a workspace: the grant a task runs inside
villa workspace list                  # the registered set; remove forgets a grant and touches no file
villa work <folder> "<instruction>"   # run one task in a per-task microVM and follow it; exits 0 / 1 / 2
villa work <folder> - < prompt.txt    # the instruction from stdin
villa work ... --detach               # submit, print the task id, return; answer it later with villa task
villa work ... --auto                 # this task's writes need no approval; deletion still asks
villa task list                       # every task record: id, workspace, state, submitted, exit
villa task show <id>                  # one record: files written, approvals, what the audit flagged
villa task approve <id> [--all]       # allow the action a detached task is parked on
villa task deny <id>                  # deny it; the model is told, the exit code is unchanged
villa task cancel <id>                # drop a queued task or kill a running one
```

A task runs Crush, villa's pinned coding agent, inside a libkrun microVM with one folder mounted read-write, on an internal network that reaches the served model and nothing else. Reads are free; every write asks, unless `--auto`; deletion asks in every mode, and that rule is a command pattern (`rm`, `rmdir`, `unlink`, `shred`, `trash`, `git clean`, `find -delete`), not a proof. After the run, the same model audits every document the task wrote against the files it read; a claim it cannot support flags the task, which exits `2`. A clean audit means the auditor found none, and nothing more; the auditor is the model that wrote the document. Root inside the VM is the boundary. See [GETTING-STARTED.md](docs/GETTING-STARTED.md#running-a-task-on-your-own-files) and the [spec](docs/spec/v1.11-workspace-agent.md).

**Run the stack lifecycle:**

```bash
villa up [service]                    # reconcile config into units and start, restarting a running service whose unit changed
villa status                          # aggregated health: unit + container + /health + GPU-offload proof,
                                      # plus the active backend and its resolved image tag
villa logs [service]                  # show (and optionally follow) journald logs
villa restart [service]               # re-render units from config and restart
villa down [service]                  # stop without removing units
```

**Configuration and teardown:**

```bash
villa config show                     # print the effective config.toml
villa config set model=<id>           # set a key (model, quant, ctx, catalog_path); applies on next up/restart
villa uninstall                       # tear down units, non-model volumes, and linger — keeps config.toml
```

## Keeping the stack current

Every component the stack runs is pinned by digest: the inference image, Open
WebUI, Qdrant, the embedder, SearXNG, the websafe base, and the checksum-verified
Crush binary. `villa update` is the transactional verb that moves those pins
forward.

```bash
villa update --check                  # read-only: what is current, what has moved; works on a stopped stack
villa update --dry-run                # the ordered plan, the download total and the snapshot disk; changes nothing
villa update                          # apply, one subsystem at a time, each proven before it commits
villa update <subsystem>              # apply to one of: inference, chat, memory, search, agent, voice, image
```

Each subsystem is proven before and after it changes: villa refuses to start
against an already-unhealthy subsystem (that is a refusal, not an update failure),
and rolls back verbatim if the new version cannot be proven. In that case villa
says the new version *may* be fine and that it cannot show that it is, then
restores what was running. One
known-good previous is retained per subsystem so a rollback has somewhere to land;
see [ADR-0004](docs/adr/0004-villa-update-prunes-images-that-install-never-would.md).

Chat and memory keep their state in a data volume. An update can migrate a schema forward, after which the
old image can no longer read it, so those two are stopped, their volume is
exported, and only then are they mutated. The snapshot is part of the rollback
target: a rollback restores the data alongside the pin, and then re-proves. A
volume villa could not snapshot is not updated at all, because mutating data with
nothing to go back to is the failure this exists to prevent. `--dry-run` states the
disk each snapshot needs before it is spent.

### The check and the fetch

The check and the fetch are separate operations with different footprints.

**The check** is one HTTPS GET to this project's release endpoint, made by `villa`
itself, to fetch a signed manifest of current pins. No request body, no cookies,
no credentials, no identifier, nothing that describes your host, your models, or
your usage. If the manifest is absent, expired, or fails its signature check,
villa reports that it could not check and falls back to the pins compiled into
the binary. It does not report that you are up to date.

**The fetch** is `podman pull` against the registries named in the compiled-in
allowlist: gigabytes, from several hosts, performed by Podman on villa's
instruction. The allowlist bounds it: a
manifest may supply new *values* for components villa already knows, and can never
introduce a component, a registry host, or a URL template. Villa can promise the
set of hosts it will contact and cannot promise the volume.

Neither happens unless you ask. There is no timer, and no command checks
on your behalf: `villa status`, `villa doctor` and the
dashboard display the *last recorded* check and its age, and never trigger a new
one. The cost is that villa will not tell you
an update exists unless you run the command, so "last checked 146 days ago" is a
prompt you have to act on yourself.

`villa update --check --from-registries` asks each registry directly instead of
using the manifest. It is opt-in because it contacts one endpoint per installed
component, which reveals to those registries which addons you have enabled. The
manifest check does not.

`villa` itself is reported but never self-applied: `--check` will tell you a newer
release exists and print the command to install it, and will not replace the
binary it is running from.

## Configuration

`villa` reads a single TOML config at `$XDG_CONFIG_HOME/villa/config.toml` (typically `~/.config/villa/config.toml`), written with `0600` permissions. When the file is absent, `villa` uses typed defaults. It is read-only by default and only writes config via `villa recommend --save`, `villa config set`, or `villa install`.

Key fields (`internal/config/villaconfig.go`):

| Key | Default | Description |
|-----|---------|-------------|
| `model` | (from `recommend`) | Chosen catalog model id. |
| `quant` | (from `recommend`) | Chosen quantization (e.g. `UD-Q4_K_M`). |
| `ctx` | (from `recommend`) | Context length in tokens. |
| `backend` | `rocm` | Inference backend: `rocm` (ROCm 10.0, the only one, ADR-0048) or `rocm-10.0` (the same image by name). A removed name (`rocm-7.2.4`, `rocm-6.4.4`, `rocm-6.4.4-rocwmma`, `vulkan`) loads as `rocm`, and the next `villa up` rewrites it. `villa config set` does not write this key. |
| `catalog_path` | (embedded) | Optional path to an external catalog JSON override. |
| `dashboard_port` | `8888` | Host port the control dashboard listens on. |
| `chat_port` | `3000` | Host port Open WebUI is published on (the dashboard's chat link target). |

When the optional memory (v1.3), coding-agent (v1.4), and web-search (v1.5) addons are enabled, `villa install` persists their own append-only fields into the same `config.toml`, which stays the single source of truth: the rendered Quadlet units, `crush.json`, and the SearXNG `settings.yml` are regenerated from it, never hand-edited. Web search keys off the deliberate `web_search_enabled` bool (default false, never self-healed on); set it with `villa install --web-search` (which persists the gate). With it off, every field is omitted and the render is byte-identical to v1.4. When on, `villa install` generates the SearXNG `secret_key` and the `villa-websafe` bearer via `crypto/rand` into `0600` files (never logged, never in a `0644` unit).

The workspace agent (v1.11) adds more fields, none of them a `config set` key: `tools_mode` and `workspace_agent` are written by `villa tools-mode enter|exit` and `villa install --workspace-agent`, `workspace` (the grant list) by `villa workspace add|remove`, and `sandbox_memory` (default `4g`) and `sandbox_cpus` (default `4`) by hand, read at task launch. See [CONFIGURATION.md](docs/CONFIGURATION.md#the-workspace-agent).

Inspect or change config with `villa config show` and `villa config set key=value`.

## Development

Common tasks are wired into the `Makefile`:

```bash
make run        # run the villa CLI via `go run ./cmd/villa`
make build      # build ./villa (version-stamped)
make build-static # the CGO-free static build CI enforces (SC#4)
make dev-deploy # dev host only: build-static, restart villa-dashboard.service, villa doctor
make test       # go test ./...
make test-race  # the race gate (CR-01): CGO_ENABLED=1 go test -race ./...
make vet        # go vet ./...
make fmt        # gofmt -w .
make lint       # golangci-lint at the version pinned in .golangci-version,
                # fetched via `go run` — nothing needs to be on PATH. Reports this
                # branch's NEW issues; LINT_ALL=1 lints the whole tree.
make check      # vet + test + test-race (the pre-commit gate)
make tidy       # go mod tidy
make clean      # remove build artifacts
```

The CLI entry point is `cmd/villa/main.go`; the control-plane libraries live under `internal/`: `ls internal/` is the list, and the code map in [CLAUDE.md](CLAUDE.md) says what each one owns in a line. [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) carries the layering, and [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) the build/test/lint loop in full.

## License

MIT. See [LICENSE](LICENSE).
