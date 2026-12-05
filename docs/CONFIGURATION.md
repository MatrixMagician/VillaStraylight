# Configuration

`villa` is config-as-source-of-truth: a single TOML file, `config.toml`, is the
authoritative input that lifecycle commands (`villa install`, `villa up`,
`villa restart`) render Podman Quadlet units from. The control plane never edits
units by hand: it regenerates them from `config.toml` and reconciles the result.

The configuration surface is layered:

1. `config.toml`: the persisted selection (model, quant, context, backend,
   ports, dashboard bind). This is the only file you edit.
2. Global CLI flags: runtime-only switches (`--json`, `--verbose`, `--force`,
   `--catalog`) that do not persist.
3. Generated/managed container env: the llama-server runtime flags and the
   Open WebUI environment block. These are derived constants. They are documented
   here so you know what the rendered units contain; you change them through
   `config.toml` (or by upgrading `villa`), never by editing the units.

## Environment variables

The first-party `villa` CLI is not configured through environment variables;
its settings live in `config.toml`. Only a small number of standard XDG base-directory
variables influence where `villa` reads and writes files.

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `XDG_CONFIG_HOME` | Optional | `~/.config` | Base dir for the config file (`$XDG_CONFIG_HOME/villa/config.toml`) and the generated Quadlet units (`$XDG_CONFIG_HOME/containers/systemd/`). Resolved via Go's `os.UserConfigDir`. |
| `XDG_DATA_HOME` | Optional | `~/.local/share` | Base dir for downloaded model weights (`$XDG_DATA_HOME/villa/models`). When unset, falls back to `~/.local/share/villa/models`, and if the home dir cannot be resolved, `/var/tmp/villa/models`. |

The Open WebUI container sets its own environment block (telemetry kill-set,
OpenAI base URL, auth); see [Managed container environment](#managed-container-environment).
Those values are emitted into the generated Quadlet unit by `villa`; they are not
read from your shell.

## Config file format

`villa` stores its configuration as TOML at:

```
$XDG_CONFIG_HOME/villa/config.toml      (default: ~/.config/villa/config.toml)
```

The file is read-only by default: when it is absent, every command runs against
typed defaults. It is created/written only by `villa recommend --save` and edited
only by `villa config set`. Both writers go through a single traversal-guarded
writer that refuses to write outside the `villa` config dir and sets file mode
`0600` (directory `0700`).

A minimal `config.toml` looks like this:

```toml
model = "qwen3.6-35b-a3b"
quant = "UD-Q4_K_M"
ctx = 131072
backend = "rocm"
catalog_path = ""
dashboard_port = 8888
chat_port = 3000
```

### Keys

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `model` | string | _(empty until recommended/set)_ | The chosen catalog model id. Resolved through the catalog, never treated as a filesystem path. |
| `quant` | string | _(empty until recommended/set)_ | The chosen quantization label (e.g. `UD-Q4_K_M`). |
| `ctx` | int | _(empty/0 until recommended/set)_ | Context length in tokens. Rendered into the llama-server `-c` flag; in tools mode it is raised to the served entry's `agent_ctx` when that is larger. `villa model swap` sizes its target at this ctx and keeps it when the target fits; when the target is over the envelope at it, the swap writes the target's `default_ctx` instead and prints `ctx reset to …`, and it refuses only when the target does not fit at its default either (ADR-0024). |
| `backend` | string | `rocm` | Inference backend. `rocm` is ROCm 10.0, the only inference backend (ADR-0048), and `rocm-10.0` names the same image. A removed name (`rocm-7.2.4`, `rocm-6.4.4`, `rocm-6.4.4-rocwmma`, `vulkan`) loads as `rocm`, and the next `villa up` rewrites it. Any other value is an error. `config set` does not write this key. See [Inference backend](#inference-backend). |
| `catalog_path` | string | _(empty -> embedded seed catalog)_ | Optional path to an external catalog JSON. Empty means "use the embedded seed catalog". An external catalog replaces the seed, it is never merged with it (see [Catalog (model list) configuration](#catalog-model-list-configuration)). `villa catalog add` sets it when it is empty, to `catalog-local.json` beside `config.toml`, and extends the file it names when it is not. |
| `dashboard_port` | int | `8888` | Host port the control dashboard listens on. |
| `chat_port` | int | `3000` | Host port Open WebUI is published on; also the target of the dashboard's "chat" link. |
| `speculation` | string | _(absent -> off)_ | Speculative-decoding mode of the inference unit: `off`, `ngram` for llama-server's `ngram-mod`, or `draft` for the entry's draft sidecar. An absent key renders speculation off, which is what every install predating the key carries. `config set` does not accept it: turning it on is a stateful cutover driven by `villa speculation set` (see [Speculation](#speculation)). A hand-edited value outside this vocabulary is refused on load. |
| `vision` | bool | _(absent -> false)_ | Whether the inference unit is started with the model's vision projector, so an image attached in Open WebUI is answered. True only when a `villa recommend --save`, a `villa install` or a `villa model swap` resolved a projector that fits the envelope and pulled it. The projector file must be on disk before a unit can reference it, so the value is persisted instead of read back from the catalog. `model swap` writes it for the target, judged at the ctx the swap serves it at (ADR-0024), so swapping to a text-only entry turns it off and swapping to one whose projector fits turns it on, and the swap prints the change (ADR-0023). `config set` does not accept the key. An absent key renders no projector flag, which is what every install predating the key carries. `villa doctor` cross-checks a true `vision` against the served model's `/props` (`CAP-01`): FAIL when the server reports no vision, WARN when `/props` cannot say. Tools mode gets the same check as `CAP-02`. |
| `reranker` | bool | _(absent -> false)_ | The memory stack's reranker gate, read as `memory_enabled && reranker` (ADR-0028). Written true by `villa install` when memory is on, after the reranker's weights are staged; omitted when memory is off. With it on, the render adds the `villa-rerank` unit, Open WebUI's hybrid search and external-reranker env, and a 2 GiB `reranker` reservation. Set it to `false` by hand to opt out until the next install. See [Memory](MEMORY.md#hybrid-search-and-the-reranker). |
| `extractor` | bool | _(absent -> false)_ | The memory stack's document-extractor gate, read as `memory_enabled && extractor` (ADR-0033). Written true by `villa install` when memory is on; omitted when memory is off. With it on, the render adds the `villa-extract` unit (Apache Tika with OCR), Open WebUI's `CONTENT_EXTRACTION_ENGINE=tika` env, and a 2 GiB `extractor` reservation, so a scanned PDF uploaded to a knowledge base is read instead of refused. Set it to `false` by hand to opt out until the next install. See [Memory](MEMORY.md#document-extraction). |
| `resident` | array of tables | _(absent)_ | Zero or more `[[resident]]` slots: secondary models held loaded alongside `model`. Absent until `villa model resident add` writes one. See [The resident set](#the-resident-set). |
| `tools_mode` | bool | _(absent -> false)_ | Whether the chat unit is served with the model's own chat template, so tool calls parse. Written by `villa tools-mode enter`, `villa tools-mode exit` and `villa install --workspace-agent`, never by `config set`: flipping it restarts the inference unit under a transactional cutover. Coding mode implies it, so `coding_mode = true` answers the gate on without this key. See [The workspace agent](#the-workspace-agent). |
| `workspace_agent` | bool | _(absent -> false)_ | The workspace agent's gate. Written only by `villa install --workspace-agent`, which also sets `tools_mode`. `villa-sandbox.network` itself renders unconditionally (like `villa.network`); with the gate on, the render additionally starts a `villa-inferproxy` unit joined to both networks (never the inference unit itself: GHSA-gvp9, ADR-0011), and `villa preflight` runs `PRE-09`. |
| `inference_secret` | string | _(generated on first render)_ | The `LLAMA_API_KEY`/`OPENAI_API_KEY` bearer every rendered llama-server instance (the primary unit, every resident slot, Open WebUI, and villa-inferproxy) requires (GHSA-qxg9, ADR-0011). Generated once via `config.GenerateInferenceSecret` (crypto/rand) and persisted on `villa install`'s first render, or self-healed on the next `villa up`/`restart` for a config.toml that predates it; reused verbatim thereafter, never rotated. It is never rendered into a `.container` unit: every unit references it only by the path of a 0600 `EnvironmentFile=` (`internal/orchestrate.InferenceSecretEnvFilePath`). `config set` does not accept it. |
| `workspace` | array of strings | _(absent)_ | The registered workspace grants: absolute, symlink-resolved folders a task may be run against. Written by `villa workspace add` and `villa workspace remove`; `villa work` refuses any path not on this list. |
| `sandbox_memory` | string | _(absent -> `4g`)_ | The `--memory` limit of a task's microVM, in podman's syntax. Edit by hand; read at task launch. The default is set in `internal/orchestrate/sandbox.go`, not in `defaultConfig()`, so an absent key writes nothing to the file. |
| `sandbox_cpus` | int | _(absent -> `4`)_ | The `--cpus` limit of a task's microVM. Edit by hand; read at task launch; zero or negative renders the default. |
| `voice_enabled` | bool | _(absent -> false)_ | The voice subsystem's gate (ADR-0030): speech-to-text (`villa-stt`, whisper.cpp on ROCm 10.0, villa-built) plus text-to-speech (`villa-tts`, Kokoro-FastAPI on the CPU), proven together by one round trip. Written by `villa install --voice`, which also pre-stages the whisper model into the models dir. With it on, Open WebUI's voice input and read-aloud point at the two units by container DNS, `villa recommend` reserves the `stt` and `tts` rows off the envelope, and `villa verify voice` speaks a sentence, transcribes it back and reads villa-stt's journal to prove whisper ran on the GPU, failing on a CPU fallback (ADR-0037). Nothing leaves the box: the Kokoro image bakes its weights in and was proven to make no outbound call. |
| `image_enabled` | bool | _(absent -> false)_ | The image-generation gate (`subsystem.Image`, ADR-0032). Written by `villa install --image`; nothing on the command line turns it off. With it on, the render appends the `villa-image` sd-server unit, Open WebUI's image generation is wired to it, and the image model's measured footprint is reserved off the envelope before the chat-model fit. See [Image generation](#image-generation). |
| `image_model` | string | _(absent -> `z-image-turbo`)_ | The image-table id `villa-image` serves: `z-image-turbo` (Z-Image-Turbo Q8_0) or `z-image-turbo-q4` (Q4_K, about 2.5 GiB less resident and 3 GiB less reserved). Edit by hand, then `villa install`; `catalog_path` never overrides the image table. Self-healed to the default on load and omitted from the file while `image_enabled` is off. |
| `tool_server` | bool | _(absent -> false)_ | The tool server's gate (`subsystem.ToolServer`, ADR-0042). Written by `villa install --tool-server`, which also raises `tools_mode`; nothing on the command line turns it off, and it is never self-healed. With it on, the render appends `villa-tools-web` (when web search is on) and `villa-tools-recall` (when memory is on), and Open WebUI registers each as a model-callable tool. See [The tool server](#the-tool-server). |
| `tool_web_secret` | string | _(generated with the gate)_ | The bearer `villa-tools-web` requires of Open WebUI, generated once by `villa install --tool-server` or the next stack apply and reused verbatim after. It reaches the unit and Open WebUI only through 0600 files under `~/.config/villa/tools/`, never a 0644 unit. Omitted from the file while `tool_server` is off; never logged. |
| `tool_recall_secret` | string | _(generated with the gate)_ | The same, for `villa-tools-recall`. It is a separate value from `tool_web_secret`, so the unit that parses untrusted pages never holds the key to the recall index. |
| `gateway` | bool | _(absent -> false)_ | The gateway's gate (`subsystem.Gateway`, ADR-0049). Written by `villa install --gateway`; nothing on the command line turns it off, and it is never self-healed. With it on, the render appends `villa-gateway`, the one loopback `/v1` endpoint that routes by the request's `model` to the primary and every resident model. See [The gateway](#the-gateway). |
| `gateway_secret` | string | _(generated with the gate)_ | The gateway's own bearer, generated once by `villa install --gateway` or the next stack apply and reused verbatim after. It is a separate value from `inference_secret`: the inference key opens `/slots`, `/props` and `/metrics` on every unit's published port, and a client villa did not launch should hold a key that opens two routes. It reaches the unit only through `~/.config/villa/gateway/gateway.env` (0600), never a 0644 unit. Omitted from the file while `gateway` is off; never logged. |
| `gateway_port` | int | _(absent -> 8079)_ | The host loopback port the gateway publishes on, 1-65535. The default sits below the first resident slot's port (8081), so the slot allocator cannot reach it; a hand-edited value in the slots' range is skipped by `villa model resident add`, and a config that gives a slot or the primary the same port is refused at render. Omitted from the file while `gateway` is off. |

### The resident set

`model` names the **primary** model, the one `villa-llama.service` runs. A stack may
also hold **resident** models: extra `llama-server` instances kept loaded at the same
time, each in its own container on its own host loopback port, so switching between
them in the chat UI costs no cold load. Every resident slot is one `[[resident]]` table:

```toml
model = "qwen3.6-35b-a3b"
quant = "UD-Q4_K_M"
ctx = 131072
backend = "rocm"

[[resident]]
model = "qwen3.5-0.8b"
quant = "Q8_0"
ctx = 4096
port = 8081
```

| Field | Type | Description |
|-------|------|-------------|
| `model` | string | The slot's catalog model id. Resolved through the catalog, never treated as a filesystem path. It is also the sole source of the slot's unit name, so two slots may not share one. |
| `quant` | string | The slot's quantization label. Omitted when empty. |
| `ctx` | int | The slot's own context length in tokens (its single llama-server `-c`). Independent of the primary's `ctx`. Omitted when zero. |
| `port` | int | The host loopback port this slot publishes on (`127.0.0.1:<port>`). Stated explicitly rather than derived from list position, so removing a middle slot does not renumber, and therefore rewrite and restart, every slot after it. Omitted when zero. |

Each slot renders one extra Quadlet unit, `villa-llama-<slug>.container`, where
`<slug>` is the model id lowercased with every character outside `[a-z0-9-]` folded to
`-`. The chat UI's connection env lists the primary endpoint plus every resident one,
so the resident set is visible in Open WebUI as additional models.

The key is append-only and optional: a config with no resident slot carries no
`resident` key at all and renders a byte-identical stack to one that never had the
feature.

#### Managing slots

Edit the resident set through the CLI, not by hand. Its commands are the only
writers that check the set fits:

```bash
villa model resident ls              # primary + every slot, with port, unit and state
villa model resident ls --json       # machine-readable, schema-versioned
villa model resident add <model-id>  # fit-guard, allocate a port, auto-pull, start, prove
villa model resident rm <model-id>   # drop the slot, regenerate, stop the orphan
```

`add` sizes the candidate with the same memory-fit math `villa recommend` uses,
asks the admission core whether the whole set still fits the usable envelope, and
refuses with a remediation when it does not: nothing is written, downloaded or
started on a refusal. It allocates the lowest free host port at or above `8081`,
skipping the primary's port and every port a slot already claims, so a removal's gap
is reused before the range grows.

`rm` refuses the primary: it is not a resident slot, and changing it is
`villa model swap <name>`.

Both run in the swap transaction every swap runs in (ADR-0015, ADR-0050): the prior
config and unit files are captured before the first mutation and restored verbatim on
any later failure, and a restore that could not itself complete is reported as
incomplete rather than as a clean rollback. Like every swap, each restarts the primary
(`villa-llama`) and proves it resident on the GPU; `add` also proves the slot it
started. A unit the change would stop or restart that is mid-request refuses the
change; `--force` cuts the request instead.

#### Saved layouts

A layout is a named snapshot of the six fields that say which models are loaded:
`model`, `quant`, `ctx`, `speculation`, `vision` and the whole `resident` list, each
slot with its port (ADR-0050). It owns nothing else: not `tools_mode`, coding mode,
`backend`, a port villa serves on or a secret.

```bash
villa layout save <name>    # record the live six fields (replaces a layout of that name)
villa layout ls             # every layout; the live one marked active
villa layout apply <name>   # switch in one transaction: fit, pull, restart, prove or roll back
```

The layouts live in `layouts.json` under the data root (`$XDG_DATA_HOME/villa/`),
not in `config.toml`. A name is lowercase letters, digits and single hyphens. `save`
reads the config under the stack lock, so a swap in flight is never recorded half done.

`apply` refuses, with nothing written, a layout that does not fit as a whole: the
primary is sized at its saved ctx, speculation and vision (under the live tools mode,
which raises the ctx to the entry's `agent_ctx`, so a layout can fit with tools mode
off and be refused with it on, and the refusal says so), then each slot is admitted
in saved order. It also refuses a layout naming a model the catalog no longer carries,
and refuses while coding mode is on (run `villa coding-mode exit` first). It never
adjusts a saved value: a layout that fit when it was saved and no longer fits is
refused, not shrunk. Otherwise it pulls missing weights, writes the six fields, stops
the slots the layout drops, starts the ones it adds, restarts the primary, proves the
primary and every slot it started, and rolls the whole layout back on any failure.

`ls` marks a layout `active` when its six fields equal the live config's (an unset
`speculation` equals `off`), and `unresolvable` when it names a model the catalog
lacks. `villa backup` archives `layouts.json`; a restore replaces it whole, so a
layout saved after the backup is lost.

> A hand-edited `resident` block is untrusted input and fails closed. Two slots
> sharing a host port, a slot claiming the primary's port, two slots slugging to the
> same unit name, or a model id with no usable unit-name characters are each refused
> at render time with an actionable error, never rendered into units that podman
> would start and immediately kill.

### The workspace agent

The keys below drive `villa work`. Only the writers in the table set them, and none of
them is a `config set` key.

| Key | Type | Default | Written by | Read by |
|-----|------|---------|------------|---------|
| `tools_mode` | bool | `false` | `villa tools-mode enter` / `exit`, `villa install --workspace-agent` | the inference render (the chat template flag), `villa work`, `villa doctor` (`TMD-01`), `villa status` (`mode: tools`) |
| `workspace_agent` | bool | `false` | `villa install --workspace-agent` | the inference unit's second network line (`villa-sandbox.network` itself always renders), `villa preflight` (`PRE-09`), `villa doctor` (`SBX-01`, `SBX-02`) |
| `workspace` | array of strings | absent | `villa workspace add` / `remove` | `villa work`, the runner, the dashboard's Workspaces panel |
| `sandbox_memory` | string | `4g` | you, by hand | the task launch (`podman run --memory`) |
| `sandbox_cpus` | int | `4` | you, by hand | the task launch (`podman run --cpus`) |

```toml
tools_mode = true
workspace_agent = true
workspace = ["/home/you/Documents/quarterly"]
sandbox_memory = "4g"
sandbox_cpus = 4
```

`tools_mode` is a stateful cutover, the same shape as `speculation`: `villa
tools-mode enter` checks that the context floor tools mode serves still fits the
memory envelope, captures the inference unit, persists the key, regenerates only
that unit, restarts it, and proves the cutover with the residency proof plus one
real read-then-edit tool call; any failure rolls back verbatim. `exit` runs the
same transaction with the residency proof alone. The gate villa answers is
`tools_mode || coding_mode`, so `villa tools-mode show` reports `on` with
`implied by coding mode` on a stack in coding mode, and `exit` does not clear
coding mode.

`workspace_agent` is written by `villa install --workspace-agent`, which also
writes `tools_mode = true`. Nothing on the command line turns it off; edit the
file and re-run `villa install` to drop the inference unit's join to
`villa-sandbox.network`. The network unit itself is never removed by a gate flip
(issue #199): it renders unconditionally, like `villa.network`, and an unjoined
`.network` unit starts no service, so there is nothing to clean up.

Approved skills (ADR-0051) are not a `config.toml` key. A skill is a directory with a
`SKILL.md` under `$XDG_CONFIG_HOME/villa/skills/<name>/`, and `villa skill approve
<name>` records its tree hash in `skills.json` under the villa data root, a document
that fails closed to no approvals. `villa skill ls` lists each directory as approved,
changed, unapproved, refused (a name or tree `approve` would reject, with the reason, and
no suggestion to approve it) or unreadable, and each approval whose directory is gone as
missing; `--json` emits the same rows as a schema-1 document. `villa skill revoke <name>`
withdraws an approval (it refuses a name with none and leaves the directory alone), which
is how a deleted skill's `missing` WARN is cleared without editing `skills.json`. A task mounts only an approved skill whose staged
copy still matches, read-only at `/skills`; one edited after approval is left out of
the task, named in its log, and a `villa doctor` WARN until you approve it again.
`skills.json` and the skills directory are not backup entries: after a restore, copy
the skills back and approve them again. An approved skill does not taint the task.

`villa-closed.network` renders unconditionally too, with `Internal=true` (ADR-0036).
No config field moves it. Every service with no runtime need to reach off-box joins
it and nothing else: `villa-qdrant`, `villa-embed`, `villa-rerank`, `villa-extract`,
`villa-stt`, `villa-tts` and `villa-image`. They have no route out, and a public
hostname does not resolve inside them. `villa-llama` and every resident slot join it
and nothing else too (ADR-0043), and keep their loopback publish
(`127.0.0.1:8080`, and one port per slot) for the host. The inference proxy joins it
and `villa-sandbox.network`. Open WebUI joins both `villa.network` and
`villa-closed.network`, so it reaches them by container DNS. SearXNG and the web
loader stay on `villa.network`. villa's in-network probes run on their target's
network. After an upgrade the first `villa up` restarts the inference units, and the
model reloads. `villa doctor` reports `networks`: every
running container must be on exactly the networks its unit joins, and
`villa-closed` must be internal on the host. Quadlet creates a network with
`podman network create --ignore`, so a `villa-closed` that existed before villa
rendered it keeps its route; the finding names the fix.

`workspace` holds absolute paths after symlink resolution. `villa workspace add`
refuses a relative path, the home directory itself, a path outside it, a path
overlapping villa's own XDG config or data root, a path nested with an existing
grant in either direction, and a path that is missing or not a directory.
Re-adding a granted path is a no-op. `remove` resolves the argument the same way
and touches no file. A hand-edited entry that no longer resolves is not a grant:
`villa work` resolves the argument and looks it up, so a stale entry refuses.

`sandbox_memory` and `sandbox_cpus` are the tunables a task's microVM takes
from config. The defaults are constants in `internal/orchestrate/sandbox.go`
rather than `defaultConfig()`, so an absent key writes nothing to the file and
renders `4g` and `4`. `4g` was frozen by measurement on 2026-09-10 (spec
§13, item 4): under krun, `villa-recalc` on the reconciliation workbook peaked at
157 MB RSS and completed at 2g, 4g and 8g alike, and a whole task VM (Crush, the
bridge, the audit's reads) peaked at 420 MB. `4g` is eight times that and the
value the prototype ran at; set `sandbox_memory` higher for a larger workbook.

### Image generation

The keys below drive local image generation (ADR-0032). Neither is a `config set` key.

| Key | Type | Default | Written by | Read by |
|-----|------|---------|------------|---------|
| `image_enabled` | bool | `false` | `villa install --image` | the render (the `villa-image` unit and Open WebUI's image env group), the reservation registry (`villa recommend`), `villa status` (the `villa-image.service` row), `villa doctor` (`IMG-DOC-residency` while on, `orphan-units` when off until `villa up` removes the unit), `villa update image` |
| `image_model` | string | `z-image-turbo` | you, by hand | the render, the reservation row, the pre-stage, the offload proof |

```toml
image_enabled = true
image_model = "z-image-turbo"
```

`villa install --image` reserves the image model's measured footprint
(`weight_bytes + compute_bytes` from `internal/catalog/images.json`) before the
chat-model fit, builds the sd-server image when this host does not hold it (see
below), pulls the entry's weight files (the diffusion model, the
Qwen3-4B text encoder and the FLUX VAE, each verified by size and SHA-256) into
the models dir, renders `villa-image.container`, wires Open WebUI's
`automatic1111` engine to `http://villa-image:1234`, starts the unit after the
web-search stack and the voice units, and proves offload with one real 512x512 generation before it
reports success: the params placement line in the unit's journal must show
every byte on `VRAM` and none in `RAM`, the GTT floor must clear the footprint,
and `gpu_busy_percent` must be non-zero during the drive. A partial CPU
placement, or a container with no ROCm device, is a FAIL that rolls the install
back. The busy reading can only fail a 0%: beside a second ROCm process it reads
100% at rest (#491), so the PASS rests on the placement line.

The sd-server image is built on the host (ADR-0052). No published image runs
sd-server on ROCm 10.0 for gfx1151, so villa carries the Containerfile
(`build/sdserver`) and builds it on the `backend-rocm-10.0` pin this host
resolves. `villa install --image` builds it when the pinned image is not in the
local store, and records the digest as the effective pin before it renders the
unit. `villa build image` rebuilds it: with image generation on, it moves the
running unit onto the new image under the same prove, restart, prove and roll back
transaction `villa update` runs, and needs a running stack; with it off, it records
the digest for the next install. The build reaches AMD's ROCm repository, the
Fedora mirrors and github.com through podman, on command, and takes a few minutes
the first time. A dnf build is not byte-reproducible, so each host's digest is its
own, and `villa update image` never offers one. Each build is tagged with its own
digest (`e16d26a-<first 12 hex>`), and that reference is the pin, so a rebuild
never takes the name off the image a failed move rolls back to.

After upgrading to a release that moved this pin, build the image once. The
vetted digest is the dev host's build, so no other host holds it. Until the host
holds the image its config renders, every stack apply (`villa up`, `restart`, the
swap verbs, `update`) refuses before writing a unit and names the command:
`villa build image`, which builds and moves the unit even though the current
pin's image is absent, proving the new image only. `villa doctor` reports the
same gap as `built-images`. `villa install --image` builds it too.

The unit eager-loads, so the footprint is held from the moment the service
starts, which is what the reservation row claims. The model is picked from the
compiled-in image table, not from `seed.json` or a `catalog_path` override, so
changing the entry is a code change carrying a fresh on-hardware measurement.
To turn image generation off, set `image_enabled = false` in
`~/.config/villa/config.toml` and run `villa up`. The apply re-renders Open WebUI
without the image group, stops `villa-image.service`, removes
`villa-image.container` and reloads systemd, so its 9 GB is not loaded again on the
next boot. Until that apply runs, `villa doctor` reports the unit as
`orphan-units` (ADR-0035).

The apply does not run `systemctl --user disable`: `villa-image.service` is generated by
Quadlet (`UnitFileState=generated`), which podman-systemd.unit(5) says
`systemctl enable` cannot manage, and the generator applies its `WantedBy=`
itself, so removing the `.container` file is what takes it out of the boot set.
sd-server ignores SIGTERM, so the stop in that apply waits podman's 10 s SIGKILL fallback.

### The tool server

Villa publishes two read-only tools to Open WebUI from its own fixed OpenAPI servers
(#313, ADR-0042). There is no operator-named image or URL, no third-party server and
no tool that writes.

| Key | Type | Default | Written by | Read by |
|-----|------|---------|------------|---------|
| `tool_server` | bool | `false` | `villa install --tool-server` | the render, the stack apply's heal, `villa status` (the two `villa-tools-*.service` rows), `villa doctor` (`tool-server` and `tool-server-proof` while on, `orphan-units` when off until `villa up` removes the units) |
| `tool_web_secret`, `tool_recall_secret` | string | generated | `villa install --tool-server`, or the next stack apply | the heal, which writes the files below |

`villa install --tool-server` needs web search, memory or both. It refuses, with the
remedy, when neither is on or asked for in the same run, because the gate would be a flag
with no unit behind it. It persists the gate, raises `tools_mode` (a model served without
tool calling cannot use a tool), generates one bearer per unit, writes the files, starts each
unit after the services it reads and waits for each to answer `/healthz`.

| Unit | Renders when | Network | Tool |
|------|--------------|---------|------|
| `villa-tools-web` | `tool_server` and web search | `villa.network` only (a search that returns page text must fetch) | `villa_web_search` on `GET /web/search` |
| `villa-tools-recall` | `tool_server` and memory | `villa-closed.network` only (no route off-box) | `villa_recall_search` on `GET /recall/search` |

Both run the host `villa` binary, bind-mounted read-only, in the distroless image
`villa-websafe` already pins, as `villa tools-serve --set web|recall` (a hidden verb). There
is no new image or pin, no published host port, and nothing joins both networks. The recall
unit also mounts `~/.local/share/villa/recall-scope/` read-only, which holds one file of
ids.

The files below, under `~/.config/villa/tools/` (directory 0700, files 0600), carry the
secrets; a rendered unit names them by path and never holds a value:

| File | Holds | Read by |
|------|-------|---------|
| `web.env` | `VILLA_TOOLS_KEY=<tool_web_secret>` | `villa-tools-web` |
| `recall.env` | `VILLA_TOOLS_KEY=<tool_recall_secret>` | `villa-tools-recall` |
| `openwebui.env` | `TOOL_SERVER_CONNECTIONS=<JSON>`, one line, with both bearers | `villa-openwebui` |

Open WebUI registers each unit from that one line at every start, because the stack already
renders `ENABLE_PERSISTENT_CONFIG=False`; no admin-API write is made. The recall connection
asks Open WebUI to fill the session user's id into an `X-Villa-User-Id` header, which the
recall unit scopes every query on; the web connection carries no header. Both connections
are private to Open WebUI admins.

The recall scope is `~/.local/share/villa/recall-scope/scope.json`: the recall collection's
id and a map from each indexed transcript's file id to its owner, derived from
`recall-state.json`. `villa install --tool-server` and every stack apply write it while the
recall unit renders, and `villa recall index` rewrites it after every state save. It holds ids
only. Until `villa recall index` has run once, the recall unit answers 503 and `villa doctor`
warns.

To turn the tool server off, set `tool_server = false` and run `villa up`. The apply stops
and removes both units through the unit registry (ADR-0035) and re-renders Open WebUI
without the connection file, so the tool list is empty again. The files under `tools/` stay,
with keys no unit accepts any more, and `villa uninstall` leaves them as it leaves
`websafe.env` and `llama.env`. `villa backup` carries no new entry: the secrets are in
`config.toml`, and a restore applies through the stack apply, which rewrites the files and
the scope. The units have no pin of their own, so `villa update search` moves their base
image and restarts them with the rest of what the apply changed.

`villa verify tools` runs the legs below against the running units and records
its verdict and time in `~/.local/share/villa/verify-tools-state.json` (a second document,
never the search one), which `villa doctor` reads as `tool-server-proof`:

| Leg | Asserts |
|-----|---------|
| `contract` | each unit's `/openapi.json`, fetched in-network with its bearer, equals the compiled-in document byte for byte |
| `refusals` | no bearer and a wrong bearer are 401, a POST is 405, and recall answers 403 without a well-formed `X-Villa-User-Id` while accepting one |
| `registration` | Open WebUI's tool-server list holds `villa-web` and `villa-recall`, enabled (a malformed `openwebui.env` line reads as an empty list) |
| `web` | one real search returns results, each fenced with one nonce and carrying a guard verdict |
| `scope` | recall returns a user's own chats only, each fenced; an identity that owns nothing gets the empty result; with two users who own indexed chats, neither sees the other's |
| `closed-network` | each unit is on exactly the network its unit file joins (web on `villa` only, recall on `villa-closed` only); a helper on `villa-closed` reaches Qdrant (the control, asked first) and not 1.1.1.1; the recall unit is not reachable from `villa` |
| `chat` | one completion per unit through Open WebUI offers that unit's tool, and the unit's own request log shows a new call. A completion with no new log line is a REJECT however plausible its text |

A leg that cannot be conducted (a unit unreachable, every search engine refusing, a model
that made no call, no transcript indexed) is a REJECT and exits 2. A leg that ran and found
the property absent is a FAIL and exits 1. A unit that is not rendered skips its legs. The
cross-user check needs two accounts with indexed chats, so with one the `scope` leg says it
was not shown, and the two-account run is by hand (see
[TESTING.md](TESTING.md#tool-server-the-two-account-check)). The `tool-server-proof`
finding is a PASS for a fresh PASS, a BLOCK-class FAIL for a fresh FAIL, and a WARN for a
fresh REJECT or a stale, absent or unreadable record (24 hours is fresh).

### The gateway

`villa install --gateway` renders one more unit, `villa-gateway` (#462, ADR-0049): a single
loopback `/v1` endpoint for a client that is not Open WebUI, an editor or a script, that would
otherwise have to be pointed at one model's port. It needs nothing else on.

| Key | Type | Default | Written by | Read by |
|-----|------|---------|------------|---------|
| `gateway` | bool | `false` | `villa install --gateway` | the render, the stack apply's heal, `villa status` (the `villa-gateway.service` row), `villa doctor` (`networks`; `orphan-units` when off until `villa up` removes the unit), `villa code --model` |
| `gateway_secret` | string | generated | `villa install --gateway`, or the next stack apply | the heal, which writes `gateway.env` |
| `gateway_port` | int | `8079` | by hand | the render, the resident verbs' port allocator |

The unit answers `POST /v1/chat/completions` and `GET /v1/models` and nothing else, the two
routes `villa-inferproxy` forwards, and every request needs `Authorization: Bearer
<gateway_secret>`. A request without it is a `401` before anything else is decided. With it:

- The chat completion goes to the unit that serves the request's `model`. Each id is
  answered in two spellings, the catalog id and the `villa-` prefixed one `villa code` sends,
  and nothing is stripped or guessed at request time. An id the table does not hold, or no
  `model` at all, is a `404` whose body lists the configured ids. There is no fallback to the
  primary.
- The model list is answered from the table with no upstream call.
- Any other route is a `403`, a body over 4 MiB a `413`, and a model whose unit is stopped a
  `502`: the table says what is configured, not what is running.
- The real `LLAMA_API_KEY` is injected on the upstream leg and the inbound bearer is dropped,
  so the inference key never leaves the unit.

The table is rendered into the unit as one `--route <id>=<unit>` argument per model: the
served model (the coder model in swap-residency coding mode, otherwise the chat model) to
`villa-llama`, then each `[[resident]]` entry to its own unit, so `villa model resident add`
and `rm` rewrite the unit and restart the gateway when it is running (as they restart Open
WebUI), and a model swap that changes the served model does too. A request streaming through
the gateway is cut at that moment. A model id with a character outside `[A-Za-z0-9._-]`, or
one two entries would answer to, is refused at render.

The unit runs the host `villa` binary, bind-mounted read-only, in the distroless image
`villa-websafe` already pins, as `villa gateway-serve` (a hidden verb), so it adds no image or
pin. It joins `villa-closed.network` and nothing else and publishes one loopback port
(`127.0.0.1:<gateway_port>`, onto its container port 8094). A task in the workspace agent
stays on `villa-inferproxy` and the primary; Open WebUI keeps its own endpoint list.

To turn the gateway off, set `gateway = false` and run `villa up`; the apply stops and
removes the unit. `gateway.env` is left in place, with no secret in any rendered unit.

`villa code --model <id>` launches Crush against the gateway instead of `villa-llama`
directly, on that model. The id is the catalog id of the served model or a resident one, bare
or `villa-` prefixed. It is Crush-only, and a model the gateway does not route is refused with
the ids that work. It also refuses, before launch, a model served at a ctx below 32768 tokens.
That is the window the rendered file tells Crush the model has, and Crush's first request
alone can exceed 18,000 tokens: on the dev host a slot served at ctx 8192 answered it with a
`400`. The refusal names the model, its ctx and the floor. Pick a model served at 32768 or
more (`villa model resident ls` shows each ctx), or drop the slot with
`villa model resident rm <id>`. The gateway's `crush.json` is a file of its own,
`~/.config/villa/crush-gateway/crush.json`, which Crush reads through `CRUSH_GLOBAL_CONFIG`,
so your own `~/.config/crush/crush.json` is neither read nor written by it. Following
the rule that governs your own `crush.json` (ADR-0019), villa rewrites that file only when the
sole differences are values it derives from `config.toml` (the bearer, the URL, the model list
and selection, `request_timeout`), after keeping `crush.json.bak`; any other edit is reported
as drift and never written over.

### Inspecting and editing the config

`villa config show` and `villa config set` read and write `config.toml` safely:

```bash
# Print the effective config (typed defaults when the file is absent)
villa config show
villa config show --json     # stable lowercase JSON: model, quant, ctx, backend, catalog_path

# Set a single key (validated, then persisted via the 0600 writer)
villa config set ctx=32768
villa config set model=qwen3.6-35b-a3b
```

`config set` accepts only the keys `model`, `quant`, `ctx`,
`catalog_path`. It excludes:

- `backend`: ROCm 10.0 is the only inference backend (ADR-0048), so there is no
  value to choose.
- The `resident` array: a slot carries a port and a memory cost, so it is written
  only by `villa model resident add` / `rm` and `villa layout apply`, which check the
  fit first.
- `speculation`: turning it on is a cutover, so it is written by
  `villa speculation set` (see [Speculation](#speculation)).
- The workspace agent's keys: `tools_mode` is a cutover (`villa tools-mode enter` /
  `exit`), `workspace_agent` is persisted by `villa install --workspace-agent`, and
  `workspace` is checked on every `villa workspace add` (see
  [The workspace agent](#the-workspace-agent)).

An unknown key or a non-positive `ctx` is rejected with a clear error and nothing
is written. After a successful `set`, `villa` reminds you that the change applies
on the next `villa up` / `villa restart` (reconcile).

Turning a subsystem off is a `config.toml` edit followed by `villa up` (or
`villa restart`). The apply stops the units the config no longer renders, removes
their files and reloads systemd, and says `removed N unit(s) no longer rendered`;
`villa up --dry-run` lists them first. Only units villa declares are removed, never
a unit you wrote yourself, and a resident slot is removed by
`villa model resident rm`, not by an edit. Until the apply runs, `villa doctor`
reports the leftover units as `orphan-units` (ADR-0035).

> Note: `config set` does not expose `dashboard_port` or `chat_port`. Those carry
> their port defaults and are validated on load; to change them, edit `config.toml`
> directly.
>
> The dashboard's bind address and the in-network service addresses and ports are
> not settings: they are constants in `internal/config`. Nothing could set
> them (the `set` allowlist never accepted them, and the loader healed any
> hand-edited value straight back), and widening them off loopback or off the
> private container network would be a privacy violation. A
> config file still carrying the old keys loads fine; they are ignored.

> Note: `config set backend=<name>` is rejected as an unknown key. See
> [Inference backend](#inference-backend).

To inspect the active backend and its resolved container image:

```bash
villa backend show          # active backend + resolved image tag
villa backend show --json   # { "backend": "...", "image": "..." }
```

## Required vs optional settings

Nothing in `config.toml` is required for `villa` to start: an absent file
yields typed defaults, and the read-only commands (`detect`, `recommend`,
`config show`) run with no config at all. Requirements only apply at the point a
setting is *used*:

- `model` / `quant` / `ctx` are required before you can install or run inference.
  `villa recommend --save` populates them from the host's memory envelope; lifecycle
  commands need a resolved model to render the inference unit.
- `backend` defaults to `rocm`. The inference resolver
  (`internal/inference/backend.go` `BackendFor`) accepts `rocm`, `rocm-10.0` and an
  absent or empty value, all of which are ROCm 10.0. It fails closed on any other
  value and never coerces it to a default. The one exception is a name
  ADR-0048 removed (`rocm-7.2.4`, `rocm-6.4.4`, `rocm-6.4.4-rocwmma`, `vulkan`): the
  config loader reads it as `rocm`, so an existing install keeps working. See
  [Inference backend](#inference-backend).
- The dashboard bind address is the loopback constant `127.0.0.1`, and the
  server additionally refuses to start on a non-loopback address. A config can
  no longer express a bind address at all, so it cannot make the dashboard bind
  all interfaces.
- For `dashboard_port` / `chat_port`, a value of `0` is treated as "unset" and
  self-healed back to the default (`8888` / `3000`) on the next load, because port
  `0` is never a valid intended value for a long-running service.

## Defaults

Defaults are defined in a single place in the source (`internal/config/villaconfig.go`,
`defaultConfig()`), so they cannot drift between writers and readers.

| Setting | Default | Where it comes from |
|---------|---------|---------------------|
| `backend` | `rocm` | `defaultConfig()` (ROCm 10.0, the only inference backend, ADR-0048) |
| `dashboard_port` | `8888` | `defaultConfig()` |
| `chat_port` | `3000` | `defaultConfig()` |
| `catalog_path` | _(empty)_ -> embedded seed catalog | `internal/catalog` falls back to the compiled-in `seed.json`. `villa catalog add` creates `$XDG_CONFIG_HOME/villa/catalog-local.json` when it has to (`config.LocalCatalogPath()`) |
| Models directory | `$XDG_DATA_HOME/villa/models` -> `~/.local/share/villa/models` | `cmd/villa/model.go` `modelsDir()` |
| Config file path | `$XDG_CONFIG_HOME/villa/config.toml` -> `~/.config/villa/config.toml` | `internal/config` `Path()` |
| Quadlet units directory | `$XDG_CONFIG_HOME/containers/systemd/` -> `~/.config/containers/systemd/` | `cmd/villa/install.go` `quadletUnitDir()` |
| `sandbox_memory` | `4g` | `internal/orchestrate/sandbox.go`, applied at task launch when the key is absent |
| `sandbox_cpus` | `4` | `internal/orchestrate/sandbox.go`, applied at task launch when the key is absent or not positive |
| Task records and logs | `$XDG_DATA_HOME/villa/tasks/` -> `~/.local/share/villa/tasks/` | `internal/pathsafe` `DataRoot()` + `internal/taskstore` |

`model`, `quant`, and `ctx` have no static default: they are zero/empty until
`villa recommend --save` (or `villa config set`) populates them from the detected
hardware.

### Catalog (model list) configuration

The list of selectable models comes from a catalog. By default `villa` uses an
embedded seed catalog compiled into the binary (`internal/catalog/seed.json`,
`schema_version` 5). You can point `villa recommend` at an external catalog:

```bash
villa recommend --catalog /path/to/catalog.json --save
```

When `--save` is used, the resolved `catalog_path` is persisted so future runs
reuse it without re-passing the flag. The external file is validated: a bad path,
a symlink, a directory, a file over 1 MiB, malformed JSON, or a mismatched
`schema_version` causes `villa` to emit a warning and fall back to the embedded
seed instead of failing.

An external catalog replaces the embedded seed. `villa` never merges the two, so
a catalog file is a copy of the seed you own from the day you set `catalog_path`. After
a villa upgrade that adds seed entries, your file does not have them, and
`villa recommend`, `villa model list` and `villa model swap` do not show them. `villa
doctor` reports it as `CAT-03` (a WARN naming the missing ids); fix it by copying the
entries from the release's `seed.json` into your file, or by clearing the setting
(`villa config set catalog_path=`) to use the embedded seed.

#### Adding a model of your own: `villa catalog add`

```bash
villa catalog add https://huggingface.co/<org>/<repo>/resolve/<40-hex commit>/<file>.gguf
villa model swap <id>        # then use it like any catalog model
```

`catalog add` pulls the file through the same path `villa model pull` uses (the only
outbound request is that pull), hashes it, reads its GGUF header, and writes a catalog
entry. It holds the stack lock only for the catalog and config writes, not for the
download.

- The URL must be pinned to a commit. The accepted shape is exactly
  `https://huggingface.co/<org>/<repo>/resolve/<40 lowercase hex>/<path>.gguf`. A
  branch or tag (`resolve/main/...`), a short id, a `blob/` page URL, a query string
  (`?download=true`), a percent-escape, any other host, and one numbered shard of a
  split model (`-00001-of-00004.gguf`) are all refused, with the reason and the fix. A
  moving target would record a sha256 of a file no other host can reproduce.
- The sha256 is trust on first use. It is computed from the file villa received at
  that commit. Every later `model pull` verifies against it. When the server's HEAD
  response advertises an `X-Linked-Etag` or `X-Linked-Size` that disagrees with the
  bytes, the add refuses.
- Target file: if `catalog_path` names a file, that file is extended and the setting
  is left alone. If it names none, `catalog-local.json` is created beside `config.toml`
  as a copy of the embedded seed plus the new entry (so the model you already run keeps
  resolving) and `catalog_path` is set to it. A `catalog_path` that names an unusable
  file (missing, a symlink, malformed, another schema) refuses and changes nothing.
  The pull is not undone by a refusal: the file stays in the models dir.
- Re-adding: the same URL under the same id is reported as already present and
  nothing is pulled; your edits to that entry are kept. The same id from a different
  source, the same source under a different sha256, and a file name another entry
  already writes from a different source are refused. `--id` adds one beside it.
- Flags: `--id` (default: the file name, lowercased), `--quant` (default: parsed
  from a trailing token such as `Q6_K`, `UD-Q4_K_XL`, `IQ4_XS`; required when the name
  has none), `--name`, and `--ctx`.

Each field of the entry is read from the file, left at the field's own absence
value, or required of you; nothing is guessed.

| Field | Value |
|-------|-------|
| `id`, `display_name`, `quant` | the file name, or `--id` / `--name` / `--quant` |
| `weight_bytes` | the file size |
| `n_layers`, `n_kv_heads`, `head_dim`, and `swa` when the model has sliding-window layers | the GGUF header (`n_layers` counts KV-bearing layers, not blocks), so CAT-01 starts out consistent |
| `kv_bytes_per_elem` | `2`: villa renders no cache-type flag, so the cache is f16 |
| `default_ctx` | `--ctx`, else the header's trained context capped at `32768`. The cap is a villa policy value for an entry it has not measured, not a measurement; the add prints it. A header with no context length makes `--ctx` required, and a `--ctx` above the trained length is refused. |
| `min_envelope_bytes`, `tier_gb` | `0` (no floor, no tier). Only auto-selection reads the first, and nothing outside tests reads the second. |
| `agent_ctx`, `role`, `backend_default` | absent. Tools mode then serves at `default_ctx`; `backend_default` empty follows `recommend`'s default (ROCm 10.0) instead of freezing a copy of it. Edit the file if you measured better. |
| `unified_memory_safe` | `false`: the entry is never auto-selected by `villa recommend` or the guided install. You choose it with `villa model swap <id>`, which does not read the flag. Set it `true` in the file to let `recommend` pick it. |
| `ngram_safe`, `projector`, `draft` | absent: speculation unqualified and text-only. Qualifying either is a measurement on your hardware, not something `add` can derive. |
| `shards` | one: the canonical URL, the bare file name, the computed sha256, the size |

`villa model list`, `villa status` and `villa doctor` mark a model that is not the
embedded seed's own entry: `operator-supplied` when its id is not in the seed, and
`operator-edited` when its id is but its content differs (a hand edit, or a stale copy
after a release re-pinned it). The marking is derived from the seed, not stored, so it
also covers an entry you wrote by hand. `model list --json` gains an `origin` key on
those entries only; `status --json` gains `model_origin` (report `schema_version` 14);
`doctor` reports `CAT-02` for the configured model. [ADR-0041](adr/0041-an-operator-adds-a-model-from-a-commit-pinned-url.md)
has the reasoning.

`villa backup` archives `catalog-local.json`, the managed file, when it exists, and
`villa restore` writes it back before the restart. A `catalog_path` naming a file
elsewhere is yours to back up: restore has to know where to write before it has read the
archive's config. Losing the catalog leaves `config.toml` naming a model no catalog
carries, and every stack apply then fails closed.

### Managed container environment

The generated Quadlet units embed runtime configuration that is not exposed as
user settings. It is recorded here for transparency.

**Tool server (`tool_server = true`).** `villa-tools-web` and `villa-tools-recall` run
`/usr/local/bin/villa tools-serve --set <web|recall> --host 0.0.0.0 --port <8092|8093>` from the
`villa-websafe` base image with the host binary mounted `:ro,z`, `Network=` set to one
network each, one `EnvironmentFile=` and no `PublishPort=`; the recall unit adds
`--embedding-model <embedding_model>` and the scope directory mounted `:ro,z` at
`/villa/recall-scope`. Open WebUI's unit gains exactly one `EnvironmentFile=` line, for
`~/.config/villa/tools/openwebui.env`, and no `Environment=` key: the connection list holds
both bearers, so it lives in the 0600 file only. If no other group already rendered it, the
trailing `ENABLE_PERSISTENT_CONFIG=False` is rendered, because the connection list is a
persistent config value that Open WebUI would otherwise seed once and then ignore.

**Gateway (`gateway = true`).** `villa-gateway` runs
`/usr/local/bin/villa gateway-serve --host 0.0.0.0 --port 8094 --route <id>=<unit> ...` (one
`--route` per model, the served model first) from the `villa-websafe` base image with the host
binary mounted `:ro,z`, `Network=villa-closed.network` and one
`PublishPort=127.0.0.1:<gateway_port>:8094`. It reads two `EnvironmentFile=` entries: the
inference unit's own (`LLAMA_API_KEY`, for the upstream leg) and
`~/.config/villa/gateway/gateway.env` (`VILLA_GATEWAY_KEY`, the bearer it requires). Neither
value is in the 0644 unit.

**Voice (`voice_enabled = true`).** `villa-stt` runs `whisper-server` v1.9.6 built on
ROCm 10.0 by villa (`localhost/villa-stt:v1.9.6@sha256:…`, `build/whisper`, ADR-0052;
`villa install --voice` builds it when the host lacks it, `villa build voice`
rebuilds it under the update transaction; after an upgrade that moved this pin,
`villa up` refuses until `villa build voice` has built it, as for image generation)
with `Entrypoint=` set to the server
binary and
`-m /models/ggml-large-v3-turbo.bin --host 0.0.0.0 --port 8081 --inference-path /v1/audio/transcriptions --convert`:
the inference path puts whisper's one handler on the OpenAI transcription route Open
WebUI calls, and `--convert` lets the image's ffmpeg turn the browser's webm into WAV.
The unit carries `AddDevice=/dev/kfd` and `AddDevice=/dev/dri` and nothing else (no
group, env or seccomp override), read from the inference seam, and mounts the
models volume read-only. The two devices are one value: with `/dev/kfd` alone the
HIP runtime segfaults instead of failing, and the unit crash-loops until systemd's
start limit. `villa verify voice` reads that as a FAIL naming the device pair (the
unit's last exit status is 139), and a CPU fallback with no device as a FAIL from
whisper's `CPU total size` load line. `villa-tts` runs the pinned Kokoro-FastAPI CPU
image with `DOWNLOAD_MODEL=false`, `HF_HUB_OFFLINE=1` and `HF_HUB_DISABLE_TELEMETRY=1`,
so its entrypoint never re-runs the weight download. Open WebUI gets
`AUDIO_STT_ENGINE=openai`, `AUDIO_STT_OPENAI_API_BASE_URL=http://villa-stt:8081/v1`,
`AUDIO_STT_MODEL=whisper-1`, `AUDIO_TTS_ENGINE=openai`,
`AUDIO_TTS_OPENAI_API_BASE_URL=http://villa-tts:8880/v1`, `AUDIO_TTS_MODEL=kokoro` and
`AUDIO_TTS_VOICE=af_heart`; both API keys carry the no-auth sentinel, because neither
unit checks one and both are reachable only on `villa-closed` (ADR-0036).

**Inference (llama-server) runtime flags** are fixed for Strix Halo stability and
sourced from the backend seam (`internal/inference/backend_rocm.go` /
`llama_server.go`):

| Flag | Purpose |
|------|---------|
| `-ngl 999` | Offload all layers to the iGPU (free on unified memory). |
| `-fa 1` | Flash attention on (stability + KV-cache memory). |
| `--load-mode none` | Keep weights resident in unified memory (no mmap). It is the spelling llama.cpp replaced `--no-mmap` with, and the pinned ROCm 10.0 build accepts only the new one. |
| `-c <ctx>` | Context length, from `config.toml` `ctx`. |
| `--host 0.0.0.0` / `--port 8080` | Container-internal bind only; the host side is published loopback-only at `127.0.0.1:8080`. |
| `-lv 4` | Raises llama-server log verbosity enough for the offload-residency assertion. |
| `--metrics` | Exposes the Prometheus `/metrics` endpoint for the dashboard perf panel. |
| `--cache-ram 8192` | Caps the RAM prompt cache at 8 GiB (ADR-0021). Rendered, not configurable: there is no `config.toml` key, and the fit counts exactly this value, once per chat unit, so each resident model adds one. `villa-embed` does not render it. |
| `--ctx-checkpoints 1` | Caps the sliding-window context checkpoints each slot keeps in host memory (ADR-0034). Rendered only on a unit whose model has sliding-window layers (a catalog `swa` block, today `gemma-4-31b`), primary or resident, and the fit counts exactly this value. Not configurable. |

The inference container also receives `--device /dev/kfd`, `--device /dev/dri`,
`--group-add keep-groups`, `--security-opt seccomp=unconfined` and a read-only model
bind mount. The mount is `<models-dir>:/models:ro,z`. The container-internal server binds `0.0.0.0:8080`,
but only the loopback host publish `127.0.0.1:8080:8080` is reachable from the host.

**Inference image, devices, and env.** The image, the device passthrough, and the
env are owned exclusively by the backend seam (`internal/inference/backend_rocm.go`).

| Backend | Image (digest-pinned) | Devices | Extra env |
|---------|-----------------------|---------|-----------|
| `rocm` / `rocm-10.0` | `docker.io/kyuz0/amd-strix-halo-toolboxes:rocm-10.0@sha256:7f6a1a4a…` | `/dev/kfd` and `/dev/dri` | `HSA_OVERRIDE_GFX_VERSION=11.5.1` then `ROCBLAS_USE_HIPBLASLT=1` (order preserved) |

The two ROCm env vars are required for ROCm on gfx1151: `HSA_OVERRIDE_GFX_VERSION=11.5.1`
makes the HIP runtime target RDNA 3.5, and `ROCBLAS_USE_HIPBLASLT=1` enables the
hipBLASLt path (the long-context throughput win). `--group-add keep-groups` grants the
rootless user's render and video groups access to the GPU devices. Never combine it
with another `--group-add`.
The ROCm nightly tag is never used (it carries the 64 GB allocation-cap bug),
and the denied tag is enforced by policy; see [ROCm bring-up policy](#rocm-bring-up-policy).

The **Open WebUI environment block** is emitted as ordered `Environment=` entries in the
generated unit (`internal/orchestrate/openwebui.go`). The order is fixed and frozen
by a golden test:

| Variable | Value | Purpose |
|----------|-------|---------|
| `OPENAI_API_BASE_URL` | `http://villa-llama:8080/v1` | Reaches inference over the `villa-closed` network by container DNS, at its internal port 8080. |
| `ENABLE_OPENAI_API` | `True` | Use the OpenAI-compatible llama-server endpoint. |
| `ENABLE_OLLAMA_API` | `False` | Ollama is not the engine. |
| `OPENAI_API_KEY` | the `inference_secret` bearer | Set via the same 0600 `EnvironmentFile=` (`internal/orchestrate.InferenceSecretEnvFilePath`) villa-llama itself references, never as a literal in this 0644 unit, because llama-server now requires `Authorization: Bearer <inference_secret>` on every route but `/health` (GHSA-qxg9, ADR-0011). With a resident set the value is a literal `Environment=` line instead (the singular EnvironmentFile can't carry OWUI's per-slot connection list), still the same real secret, never the old `sk-no-key-required` sentinel. |
| `ANONYMIZED_TELEMETRY` | `False` | Telemetry kill-set. |
| `DO_NOT_TRACK` | `True` | Telemetry kill-set. |
| `SCARF_NO_ANALYTICS` | `True` | Telemetry kill-set. |
| `OFFLINE_MODE` | `True` | Telemetry kill-set / offline. |
| `ENABLE_VERSION_UPDATE_CHECK` | `False` | No update phone-home. |
| `HF_HUB_OFFLINE` | `1` | No Hugging Face network access from the UI. |
| `WEBUI_AUTH` | `True` | Local admin account, persisted in the durable volume. |

Open WebUI is published loopback-only at `127.0.0.1:3000` (container-internal port
`8080`) and stores data in a named volume mounted at `/app/backend/data`. The image
is digest-pinned (`ghcr.io/open-webui/open-webui:main@sha256:...`).

With `image_enabled`, one further ordered group is appended after the web-search
group, and the trailing `ENABLE_PERSISTENT_CONFIG=False` gate covers it:

| Variable | Value | Purpose |
|----------|-------|---------|
| `ENABLE_IMAGE_GENERATION` | `True` | Turn Open WebUI's image generation on. |
| `IMAGE_GENERATION_ENGINE` | `automatic1111` | The engine whose verify is a real `GET /sdapi/v1/options`, whose model list names the real file stem, and whose generate is `POST /sdapi/v1/txt2img`. |
| `AUTOMATIC1111_BASE_URL` | `http://villa-image:1234` | sd-server over the `villa` network by container DNS, at its own `--listen-port`. |
| `IMAGE_SIZE` | `1024x1024` | The entry's preset, the same value the unit's `-W`/`-H` carry. |
| `IMAGE_STEPS` | `8` | The entry's preset, the same value the unit's `--steps` carries. |

`IMAGE_GENERATION_MODEL` stays unset so Open WebUI never POSTs a checkpoint
switch to a single-model server, and `AUTOMATIC1111_PARAMS` stays unset because
`cfg_scale` is sd-server's argv default.

**The image server (`villa-image`)** runs `stable-diffusion.cpp`'s `sd-server` at
commit `e16d26a`, built on ROCm 10.0 by villa (`localhost/villa-image:e16d26a@sha256:…`,
`internal/orchestrate/image.go`; ADR-0052), with the entrypoint
`/usr/local/bin/sd-server`, the ROCm device pair `/dev/kfd` and `/dev/dri` read
from the seam and nothing else (no group, no env, no seccomp override: measured
unnecessary for sd-server, unlike the ROCm chat unit), the read-only models mount,
and no host port. Its flags come from `internal/inference/image_server.go`:

| Flag | Purpose |
|------|---------|
| `--listen-ip 0.0.0.0 --listen-port 1234` | Container-internal bind only; reachable from `villa-closed` alone (ADR-0036). |
| `--diffusion-model`, `--llm`, `--vae` | The entry's three files under `/models`, each under its own flag. |
| `--backend ROCm0 --params-backend ROCm0` | Explicit placement on the ROCm device, which disables sd-server's auto-fit (the default places params on the GPU, RAM or disk by free memory, a silent CPU fallback). |
| `--eager-load` | Load every param at start, so the footprint is held from the first moment and the placement line is in the journal before the proof's first request. |
| `--vae-tiling` | Keeps the 1024x1024 VAE decode at a 416 MB buffer instead of a 5.8 GB one the device refuses. |
| `--diffusion-fa` | Flash attention in the diffusion model. |
| `--cfg-scale 1 --steps 8 -W 1024 -H 1024` | The entry's preset as argv defaults; Open WebUI's request carries no `cfg_scale`, so this is the value used. |

**The task sandbox** is not a unit. Each `villa work` task is one `podman run`,
rendered by `orchestrate.RenderSandboxRun` (`internal/orchestrate/sandbox.go`) as a
fixed argument list, never a shell. The flags are the boundary, so they are frozen
by a test and listed here in full:

| Argument | Purpose |
|----------|---------|
| `--rm -i --init` | One container per task, removed on exit; stdio is the only channel across the boundary. |
| `--name villa-task-<id>` | Named by task id, so `villa task cancel` kills it by name. |
| `--runtime=krun` | A libkrun microVM with its own guest kernel. krun ignores `--user`: the guest runs as root, and files it writes come out owned by you. |
| `--network villa-sandbox` | The internal network (`Internal=true`): the task reaches the served model and nothing else. |
| `--read-only --tmpfs /tmp` | A read-only root; `/tmp` is the only scratch space, and it is where Crush's config and data live. |
| `--memory <sandbox_memory> --cpus <sandbox_cpus>` | From `config.toml`; defaults `4g` and `4`. |
| `--volume <workspace>:/workspace:Z` | The one read-write mount: the registered grant. |
| `--volume <villa>:/usr/local/bin/villa:ro,z` | The running `villa` binary, read-only, so the guest can run `villa sandbox-bridge`. This mount is one reason the build must stay CGO-free. |
| `--volume <crush>:/usr/local/bin/crush:ro,z` | The pinned Crush binary, read-only. |
| `-w /workspace -e HOME=/tmp` | Working directory and home. |
| `-e CRUSH_GLOBAL_CONFIG=/tmp/crushcfg -e CRUSH_GLOBAL_DATA=/tmp/crushdata` | Crush's config on the tmpfs. Its data directory is set by the bridge on the workspace-create call, not by this env var; the var is kept as the global default. |
| `-e CRUSH_DISABLE_METRICS=1 -e DO_NOT_TRACK=1 -e CRUSH_DISABLE_PROVIDER_AUTO_UPDATE=1` | The telemetry and auto-update kill set, the same one `villa code` renders. |
| `<image> villa sandbox-bridge [--model <model>] [--ctx <ctx>]` | The pinned image, then the bridge as entrypoint, told the served model and context window. |

There is no `--device` and no models volume: a task has no GPU and no weights.
The image is `localhost/villa-sandbox:office`, pinned by the digest of the build
`build/sandbox/Containerfile` produced (`internal/orchestrate/sandbox.go`). It is
one of three pins villa builds rather than pulls, with `villa-image` and `villa-stt`
(ADR-0052), so its registry is `localhost`, and a
`dnf` build is not byte-reproducible: a rebuild yields a new digest, which
`villa update --check` reports as a rebuild, the way it does for the ROCm image.
`villa sandbox build` is the rebuild: it builds the image from the build context
embedded in the binary and records the digest it produced as this host's
effective pin, which is the reference the render above receives.

## Per-environment overrides

`villa` does not use a `NODE_ENV`-style environment switch or per-environment
config files (`.env.development`, etc.). It targets a single local host. The ways
configuration varies per machine are:

- XDG base directories. Setting `XDG_CONFIG_HOME` / `XDG_DATA_HOME` relocates
  the config file, the generated Quadlet units, and the models directory. This is
  the primary mechanism for running an isolated `villa` instance (for example, in a
  test harness): every host-touching path is derived from these, and the test code
  paths (`LoadVillaFrom` / `SaveVillaTo`, the injectable `configDeps` and lifecycle
  seams) point them at a temporary directory.
- Per-host recommendation. `villa recommend` reads the detected hardware
  (memory envelope, GPU) and produces a model/quant/context that fits *that* host;
  `--save` writes it to `config.toml`. The same binary therefore produces a
  different `config.toml` on a 64 GB vs a 128 GB machine. The fit is `weights + KV
  + headroom + prompt cache (+ projector + draft) <= envelope`; the prompt cache
  is the 8 GiB `--cache-ram` cap every chat `llama-server` unit renders (see
  [Managed container environment](#managed-container-environment)), so a 64 GB host
  reserves 8 GiB more than it did before v1.16. For a model with sliding-window
  layers the KV term also carries the bounded sliding cache (ADR-0029) and the
  `--ctx-checkpoints` cap (ADR-0034), all three in `kv_cache_bytes`.
  `villa recommend --json` reports the prompt cache
  as `prompt_cache_bytes` (schema 8, appended to the schema 7 draft fields below),
  and the table prints it as a `+ prompt cache` row. Before that fit, the envelope
  shrinks by every reservation for a service beside the chat model: the embedding
  model when `memory_enabled`, the reranker when `reranker` is also set
  (ADR-0028), the extractor when `extractor` is also set (ADR-0033), the
  injection budget when `web_search_enabled` (ADR-0027), and the image model's
  measured footprint when `image_enabled` (ADR-0027, ADR-0032). `--json` lists
  them as `reservations`, an array of `{name, bytes}`
  (schema 9), and the table prints one `− <name> reservation` row for each.
- External catalog override. `catalog_path` (or `--catalog`) lets a host use a
  curated model list different from the embedded seed.

### Inference backend

ROCm 10.0 is the only inference backend (ADR-0048). The `backend` key names it, and
the inference resolver (`BackendFor`) accepts these spellings:

- `rocm` is the default, and what an empty or absent config resolves to. It is the
  default's name, not a version (ADR-0022).
- `rocm-10.0` names the same image explicitly.

Any other value is an error. The inference unit adds the `/dev/kfd` device and sets the
ordered `HSA_OVERRIDE_GFX_VERSION` / `ROCBLAS_USE_HIPBLASLT` env (see
[Managed container environment](#managed-container-environment)).
`villa preflight --backend rocm` checks the host against the
[ROCm bring-up policy](#rocm-bring-up-policy), and `villa doctor` runs the same gate.

`villa recommend` recommends `rocm` and never substitutes another backend. When the
host is confidently not ROCm-ready, the recommendation keeps `rocm` and its note
names the blocker. Confidently means every readiness signal is known and at least one
is known-bad, for example a denied `linux-firmware` build or a sub-floor kernel. An
unevaluable signal is not treated as a failure.

```bash
villa backend show            # the active backend and its image
villa preflight --backend rocm   # gate the host for ROCm bring-up
villa bench                   # measure pp and tg on the running backend
```

No unit runs Vulkan: `villa-image` and `villa-stt` run on villa-built ROCm 10.0
images (ADR-0052), and no `backend` value selects Vulkan.

One image still carries the name: `villa-embed` and `villa-rerank` run
`docker.io/kyuz0/amd-strix-halo-toolboxes:vulkan-radv@sha256:521fd5…`
(`internal/orchestrate/memory.go`) for its `llama-server` binary. Their units get no
device, so both run on the CPU. The tag is the image's name, not a GPU runtime.

**Removed backend names.** ADR-0048 removed `rocm-7.2.4`, `rocm-6.4.4`,
`rocm-6.4.4-rocwmma` and `vulkan`, along with `villa backend set` and
`villa bench --ab`. A `config.toml` that still names a removed backend loads as
`rocm`. The file keeps the removed name until a transaction commits the migration:

- `villa up` and `villa restart` run the migration before their own apply. It saves
  `backend = "rocm"`, restarts `villa-llama` and runs the residency proof, even when no
  unit file changed. A failed proof rolls back, leaves `config.toml` as it was, and
  stops the verb.
- `villa speculation set`, `villa tools-mode enter` / `exit`, `villa coding-mode enter`
  / `exit` and `villa model swap` commit the migration inside their own transaction.
  A swap that refuses or is a no-op does not.
- Until then, `villa doctor` reports a WARN finding with the id `backend`. It names the
  removed value and `villa up`.

### Speculation

The `speculation` key selects the speculative-decoding mode the inference unit is
started with. These values are honored, and an absent key means off:

- `off` renders no speculation flag at all.
- `ngram` renders llama-server's `--spec-type ngram-mod`. It downloads nothing
  and costs no memory: the drafts come from n-grams of the context itself.
- `draft` renders the entry's draft sidecar, a companion GGUF pulled and
  verified with the model: `--spec-type <spec_type>` with the draft file, the
  backend's own residency device, every draft layer on the device, and the
  `n_max` and `p_min` the catalog measured. When the entry is also `ngram_safe`
  the spec type is `ngram-mod,<spec_type>`, so `draft` on such an entry is both.

`ngram` is neutral on a prompt the server has not seen and up to 2.8x on repeated
output, which is what `villa code` produces. It is offered only for a catalog entry
carrying a measurement that licensed it (`ngram_safe` plus an `ngram_provenance`
naming the probe); asking for it on an entry without one is a refusal, never a
silent downgrade to off. `villa recommend` shows the mode it resolved, and
`--save` and `villa install` persist it exactly as they persist the backend.

`draft` pays on a dense target, where the draft is a small fraction of a target
step; the catalog carries one only for an entry measured on this hardware. It is
a term of the fit in its own right, reserved after the vision projector, so a
tight envelope loses the speedup before it loses vision. An unset `speculation`
resolves in this order: `draft` when the entry carries one and it fits, else
`ngram` when the entry is qualified, else `off`, each with a note. A dropped
draft is noted in the recommendation. An explicit `draft` on an entry that has
no draft, or whose draft does not fit, is a refusal. `villa speculation set draft`
also refuses when the draft file is not on disk and names `villa model pull`,
because the swap never downloads. `villa recommend --json` reports the two
reserved terms as `draft_bytes` and `draft_kv_bytes` (schema 7), both `0` when
no draft is served. The numbers and the reasoning are in
[ADR-0009](adr/0009-a-draft-sidecar-is-proven-as-a-second-model.md).

Switching the mode is a stateful operation, run as one transaction:

```bash
villa speculation show              # the persisted mode (off when unset)
villa speculation show --json       # { "speculation": "..." }
villa speculation set ngram --dry-run   # preview target/fit, mutate nothing
villa speculation set ngram         # transactional cutover
villa speculation set draft         # the draft sidecar; refuses when it is not on disk
villa speculation set off           # turn it back off
```

`villa speculation set <mode>` re-checks the served model against the target mode,
captures the prior unit verbatim, persists `config.toml` and regenerates only the
inference unit, restarts it, and proves the cutover. Any mutate error or a
non-passing proof rolls back verbatim.

Whether a mode pays is visible as the **draft acceptance**: accepted over drafted
tokens since the unit started, read from llama-server's
`spec_decode_num_accepted_tokens_total` and `spec_decode_num_draft_tokens_total`
counters on `/metrics`. The dashboard's Models rail shows it per unit
(`draft_acceptance` and `draft_acceptance_known` on `/api/metrics`, schema 3), and
`villa status` shows the primary's (`draft_acceptance` in `status --json`, report
`schema_version` 15). It is Unknown, never 0%, with speculation off, before the first
draft, or when the scrape fails: the rail reads "draft Unknown" and `status` omits it.
A measured 0% means drafts were made and none were accepted.

### ROCm bring-up policy

The ROCm version floors, denylists, and required runtime override are data
in `internal/preflight/rocm-policy.json`, embedded into the binary at build time
(so a malformed policy is a build-time error, never an attacker-controlled runtime
parse). The standalone `villa preflight --backend rocm` gate, `villa doctor` and
`villa restore` read this policy. A floor or denylist entry is
corrected in this one file without reshaping any check.

| Key | Value (current) | Meaning |
|-----|-----------------|---------|
| `kernelFloor` | `6.18.4` | Minimum kernel with the gfx1151 stability fix; below it, ROCm bring-up is refused. |
| `kernelTested` | `6.18.9` | The oldest tested kernel (PRE-06 warns below it). Newer kernels pass; 7.3.3 on Fedora 45 was proven on 2026-11-14. |
| `podmanTested` | `[5, 6]` | The tested Podman majors. PRE-02 warns on a newer major and still passes 5 and 6. |
| `firmwareFloor` | `20260110` | Minimum linux-firmware date stamp; below it (but not denied) is a WARN advisory. |
| `firmwareDeny` | `["20251125"]` | linux-firmware builds documented to break ROCm on Strix Halo; a match is a hard refusal. |
| `imageDeny` | `["rocm7-nightlies"]` | ROCm image tags that reintroduce the 64 GB allocation cap; a requested image matching one is refused. |
| `requiredHSAOverride` | `11.5.1` | The `HSA_OVERRIDE_GFX_VERSION` value ROCm needs on gfx1151; a wrong/unset known value is refused. |

The gate is biased against over-blocking: a signal only fails (refuses) on a
positively-detected known-bad fact. Anything it cannot evaluate (a host fact that is
Unknown, or a probe not run off-hardware) degrades to a WARN, never a false refusal.
Of these signals, the linux-firmware date is probed on-host (from `rpm`) for the
ROCm-readiness sub-tree of `villa detect`, while the running `HSA_OVERRIDE_GFX_VERSION`
env is not read from the host environment: the cutover sets it inside the container
rather than depending on the user's shell.

The `firmwareFloor`/`firmwareDeny`/`kernelFloor`/`kernelTested` values
are also the source for the version-floor data the non-ROCm host preflight uses
(`Floors()`), so the two surfaces never disagree.
