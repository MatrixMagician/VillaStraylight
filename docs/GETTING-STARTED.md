# Getting started

This guide takes you from a clean Fedora host to a running local AI workspace
(chat in your browser, inference on your iGPU, a control dashboard) using the
`villa` CLI. The happy path is `make build`, `villa preflight`,
`villa recommend`, `villa install`.

`villa` is the **control plane only**. The AI services it brings up (llama.cpp
`llama-server` for inference, Open WebUI for chat) are integrated OSS containers,
orchestrated through rootless Podman Quadlet units. Nothing leaves your machine.

Inference runs on **ROCm/HIP 10.0**, the only inference backend (ADR-0048).
`villa preflight --backend rocm` checks the host for it. If your host is confidently not
ROCm-ready, `villa recommend` keeps `rocm` and names the blocker, so fix that
blocker before you install. See [The inference backend](#the-inference-backend).

## Prerequisites

You need the build toolchain to compile `villa`, and a supported host for it to
manage. `villa preflight` (step 1 below) checks the *host* requirements for you and
tells you what is missing, so you do not have to verify them all by hand.

**To build the binary:**

- Go 1.26+ to compile `villa` from source (`go.mod` pins `go 1.26.11`).
- `make`, which drives the build through the `Makefile`. You can also invoke
  `go` directly (see [Build without make](#build-without-make)).

**To run the stack (the host `villa` manages):**

- Fedora Workstation 44 or 45 on AMD Strix Halo (gfx1151), the only supported
  host platform for v1. Tested set: Fedora 44 and 45. On 45 (kernel 7.3.3, Podman
  6.1.3, crun 1.31) the preflight and doctor checks, `verify search/memory/agent`,
  backup/restore and the krun task VM were run, and voice and image generation
  were proven on their ROCm images on Podman 6.2 (#496, #497); the reranker and
  the extractor were not re-proven there. The
  architecture leaves room for a future macOS/Apple-Silicon backend, but it is not
  yet implemented.
- Podman v5 or v6 (rootless) with the user socket enabled. `villa preflight`
  warns on a Podman major newer than 6. Enable the socket once with:
  ```bash
  systemctl --user enable --now podman.socket
  ```
  `villa` drives the AI stack through rootless Podman Quadlet/systemd units; there
  is no Docker dependency.
- A ROCm/HIP GPU stack for the inference backend, which also needs
  `HSA_OVERRIDE_GFX_VERSION=11.5.1` in the runtime environment and a kernel and
  `linux-firmware` at or above the pinned floors. Check it with
  `./villa preflight --backend rocm`, which refuses with a concrete remediation on a
  confidently-bad host rather than letting bring-up fail later.
- The iGPU visible under `/dev/dri`. `villa preflight` checks for at least one
  node there (`PRE-01`). No Vulkan driver is needed: no service runs on Vulkan.

You do **not** need to manually verify kernel params, SELinux booleans, or user
lingering up front: `villa preflight` classifies all of these and `villa install`
offers to fix the privileged ones with per-step consent.

## Installation steps

Clone the repository and build the single static binary:

```bash
git clone https://github.com/MatrixMagician/VillaStraylight.git
cd VillaStraylight
make build       # builds ./villa
```

This produces `./villa` in the repo root. Optionally move it onto your `PATH`:

```bash
install -m 0755 ./villa ~/.local/bin/villa
```

The walkthrough below uses `./villa` (running from the repo). If you put the binary
on your `PATH`, drop the `./` prefix.

### Build without make

The `Makefile` targets are thin wrappers around the Go toolchain. If you prefer not
to use `make`, the equivalents are:

```bash
go build -ldflags "-X main.version=$(git describe --tags --always --dirty)" \
  -o villa ./cmd/villa            # same as `make build` (which stamps the version)
go run ./cmd/villa <subcommand>   # same as `make run`
```

## First run

Walk through the host check, the model recommendation, and the install. Each step
is read-only until `villa install`, so you can inspect freely before anything
touches your host.

### 1. Check the host is ready

```bash
./villa preflight
```

`villa preflight` is read-only. It runs the host-prep gate: iGPU
enumeration (`PRE-01`), Podman rootless readiness (`PRE-02`), user lingering
(`PRE-03`), free disk/memory (`PRE-04`), the SELinux `container_use_devices`
boolean (`PRE-05`), two WARN-tier version floors, the kernel (`PRE-06`) and
`linux-firmware` (`PRE-07`), and compute device access, `/dev/kfd` and a render
node, as your user (`PRE-08`). With the workspace agent on it also checks the
sandbox runtime (`PRE-09`): the `krun` binary, the `libkrun`, `libkrunfw` and
`crun-krun` packages, `/dev/kvm` opened read-write as your user, and one real
`podman run --runtime=krun` whose kernel differs from the host's. Each result is
classified as a **BLOCK** or **WARN**. It maps the worst result to an exit code:

| Exit code | Meaning |
|-----------|---------|
| `0` | All checks passed. |
| `2` | Passed with warnings (or a `--force`-overridden block). |
| `1` | A blocking check failed. Fix it (or re-run with `--force` to override, auditable). |
| `130` | Interrupted with Ctrl-C. Applies to every `villa` command, not just preflight. |

Each non-passing row prints a remediation command, so you can resolve gaps before
installing anything. Add `-v` to see the provenance (which tool or `/sys` path)
behind every result.

### 2. See what fits this machine

```bash
./villa recommend
```

`villa recommend` turns the detected hardware profile into a single memory-safe
model/quant/context/backend pick, and **shows the fit math**:

```
model_bytes + KV-cache @ ctx + headroom + prompt cache  ≤  usable envelope
```

The prompt cache is the 8 GiB `--cache-ram` cap villa renders into every chat
`llama-server` unit (ADR-0021). It is host memory the unified envelope also has to
cover, so it is a row of its own in the table, and each resident model pays one.
On a 64 GB host that is 8 GiB less to spend on the model.

It is read-only by default. Useful flags:

```bash
./villa recommend --alternatives   # also list other fitting picks
./villa recommend --save           # persist the pick to config.toml
./villa recommend --envelope 64GiB # what-if: the pick for a 64 GiB envelope
```

`--envelope <size>` answers "what would villa pick on a box with this much
memory?" without that hardware. The value **replaces** the detected usable envelope
(it never adds to it) and the rest of the detected profile is unchanged, so the
reservations of your enabled subsystems still come off it. The output says
`SIMULATED` in the table and carries `"simulated_envelope": true` in `--json`
(schema 10). Accepted sizes are a number with a unit (`64GiB`, `64G`, `1.5TiB`, `2048M`;
every unit is binary, 1 GiB to 4 TiB); a bare number, zero or a negative value is
refused. `--envelope` with `--save` is refused, so a simulated pick never reaches
`config.toml`.

If you want to inspect the raw hardware profile that drives the recommendation,
run `./villa detect` (CPU/arch, iGPU, ROCm availability, total RAM, and the
real usable GTT envelope).

### 3. Install and bring the stack up

```bash
./villa install
```

This is the full managed bring-up. In one command, `villa install`:

1. Detects the host and recommends a fitting model.
2. Checks the host is safe to install on. For any blocking host-prep gap with an automated fix
   (SELinux `container_use_devices`, user lingering), it **offers** the exact
   privileged command and runs it only on your explicit `y`. `villa` never silently
   runs a privileged command: declined or non-interactive gaps are printed and
   treated as a block (overridable with `--force`).
3. Downloads and verifies the recommended GGUF model (skipped if already present).
4. Persists the selection to `config.toml`.
5. Renders rootless Podman Quadlet units, writes only what changed, and starts
   inference, then Open WebUI, then the control dashboard.
6. Polls until the inference endpoint reports healthy, then prints the URLs.

Re-running `villa install` with unchanged config is a true no-op. To preview the
rendered units without writing, pulling, or starting anything:

```bash
./villa install --dry-run
```

When the install completes, it prints your loopback endpoints:

| Service | URL |
|---------|-----|
| Chat (Open WebUI) | `http://127.0.0.1:3000` |
| Control dashboard | `http://127.0.0.1:8888` |
| Inference (OpenAI-compatible API) | printed by `villa install` (loopback) |

All three bind to loopback only, never to a routable interface. The chat and
dashboard ports are configurable (`chat_port`, `dashboard_port`); see
[CONFIGURATION.md](CONFIGURATION.md).

### 4. Open the dashboard and chat

The dashboard is brought up as a managed, boot-surviving service by `villa
install`, so the link above is live immediately. If you want to run it in the
foreground (or it is not running), start it explicitly:

```bash
./villa dashboard        # serves on 127.0.0.1:8888 (loopback only)
```

Open `http://127.0.0.1:3000` for chat and `http://127.0.0.1:8888` for the
read-only control dashboard. Confirm everything is healthy with:

```bash
./villa status           # unit + container + /health + GPU-offload proof
```

`villa status` also reports the active backend and its resolved (digest-pinned)
container image.

## The inference backend

The inference backend is **ROCm/HIP 10.0** (ADR-0048), which `villa install` brings up
for you. It is the only inference backend, so there is nothing to switch.
**You do not need to do anything in this section to have a working stack.**

### 1. Inspect the active backend

```bash
./villa backend show     # active backend (from config) + resolved digest-pinned image
```

### 2. Check the host against the ROCm gate

The ROCm preflight is read-only. It refuses with a concrete remediation on a too-old
kernel, a denied `linux-firmware` build, or a missing `HSA_OVERRIDE_GFX_VERSION`:

```bash
./villa preflight --backend rocm
```

### 3. Measure throughput

```bash
./villa bench            # throughput of the running backend (non-disruptive)
./villa bench --list     # list saved bench reports (read-only)
./villa bench --compare  # compare the two most recent comparable saved reports
```

`villa bench` reports prompt-processing (pp) and token-generation (tg) throughput
**separately**, never as a blended number. It never restarts or switches anything.
Tuning flags: `--reps`/`-n` (counted runs, default `5`),
`--warmup` (discarded warm-up runs, default `1`), and `--n-predict` (fixed
`max_tokens` per run, default `128`). A report saved by an older version can still
name a backend that no longer exists.

### 4. Upgrading from a removed backend

Older versions also offered `rocm-7.2.4`, `rocm-6.4.4`, `rocm-6.4.4-rocwmma` and
`vulkan`. If your `config.toml` still names one of those backends, villa reads it as
`rocm`, and `villa doctor` reports a WARN that names the removed value. To commit the
change, run:

```bash
./villa up
```

`villa up` saves `backend = "rocm"`, restarts the inference unit and proves GPU
residency. If the proof fails, `villa up` rolls back, leaves `config.toml` as it was,
and stops. `villa restart` does the same.

## Turning speculation on

`villa recommend` prints a `speculation` line with the mode it resolved for the
picked model: `draft` when the catalog entry ships a draft sidecar and it fits,
`ngram` when the entry carries a measurement that qualified it, `off` otherwise.
`--save` and `villa install` persist whatever it resolved, so a fresh install
already runs the mode the recommendation showed you. On an install that predates
the setting the key is absent, which renders speculation off and leaves
the unit unchanged. To turn it on afterwards:

```bash
./villa speculation show               # the persisted mode (off when unset)
./villa speculation set ngram --dry-run   # preview the target and the fit
./villa speculation set ngram          # transactional cutover, rolls back on failure
```

`ngram` is llama-server's `ngram-mod`: it drafts tokens from n-grams of the context
itself, so it downloads nothing and costs no memory. It is roughly neutral on a
prompt the server has not seen and up to 2.8x on repeated output, which is what
`villa code` produces. Asking for it on a model with no qualified measurement is a
refusal rather than a silent downgrade.

`draft` is the sidecar draft. On `qwen3.8-27b` it is the model's own
multi-token-prediction head, a 1 GiB file pulled and verified with the weights,
and it roughly doubles token generation on a prompt the server has not seen
(11 to 20 tokens per second on the dev host). The entry is also `ngram_safe`,
so `draft` there runs ngram-mod alongside the head and reaches 34 to 78 on
repeated output. `villa recommend` shows the draft's weight and KV as their own
rows beside the projector and resolves `draft` when it fits; to switch a running
stack:

```bash
./villa speculation set draft --dry-run   # preview the target and the fit
./villa speculation set draft          # transactional cutover, rolls back on failure
```

The swap never downloads. If the draft file is not on disk the set refuses and
names `villa model pull`. See
[CONFIGURATION.md](CONFIGURATION.md#speculation) for the vocabulary.

## Attaching an image in chat

Some catalog entries ship a vision projector, a companion file pulled and verified
with the model. When it fits the envelope alongside the model and the KV cache,
`villa recommend` shows it as its own `+ vision projector` row and prints
`Vision: yes`; `--save` and `villa install` persist that and pull the projector with
the weights. Run `./villa status` and read the `vision` row: on `yes`, attach a
screenshot or photo to a message in Open WebUI and ask about it. When the projector
did not fit, the recommendation says so in a note and `Vision: no`: the model still
runs, text-only, and an attached image will not be looked at. `villa model swap`
decides vision the same way for the model it swaps to: a text-only target turns it
off, a target whose projector fits turns it back on and pulls the projector if it is
missing, and the swap prints `vision turned off` or `vision turned on` when it
changed. A swap also sizes the target at your configured `ctx`; when it does not fit
there, the swap falls back to the target's default context and prints `ctx reset to`.

## Running a task on your own files

The workspace agent runs one instruction against one folder. The folder is the
only thing the task can write; a libkrun microVM is the boundary; the served
chat model is the only thing the VM can reach. Everything below is off until you
opt in, and the install you already did is byte-identical without it.

### 1. Turn it on

```bash
./villa install --workspace-agent     # persists workspace_agent and tools_mode, renders villa-sandbox.network
```

On a stack that is already installed you can instead run
`./villa tools-mode enter`, which serves the chat unit with the model's own chat
template under a transactional cutover; without it, tool calls fail at the
server and `villa work` refuses. Coding mode already implies tools mode.

The install does not install the sandbox runtime:
`PRE-09` names the packages (`libkrun`, `libkrunfw`, `crun-krun`) and the
`/dev/kvm` access it needs, and refuses with that remediation until they are
there. It also does not build the sandbox image, which is its own step:

```bash
./villa sandbox build                 # builds localhost/villa-sandbox:office, records the digest it produced
```

That build installs packages from Fedora's repositories and wheels from PyPI,
performed by podman rather than by villa. It is on-command outbound, the same
class as a model or an image pull. Expect it to take several minutes and about
2 GB; re-running reuses podman's layer cache.

The digest your host produces will almost certainly differ from the one villa
ships as vetted, because `dnf` is not byte-reproducible. Villa records and
reports that rather than refusing: the built reference becomes this host's
effective pin, which is what the task runner resolves before it launches, and
`villa update --check` then reports the sandbox component as a rebuild, because a
rolling digest has no version to compare. Without this step a task is refused
once podman fails to find the image: `refused: the bridge exited before it was
ready`.

Crush, villa's pinned coding agent, is the harness inside the VM. It is the same
binary `villa install --coding-agent` places under the villa data root, so that
addon must be installed too. Villa does not check for it before launch; a
missing binary is the same refusal, once the mount fails.

### 2. Register a folder

```bash
./villa workspace add ~/Documents/quarterly
./villa workspace list
```

Registration is the grant. `add` refuses a relative path, your home directory
itself, anything outside it, anything overlapping villa's own config or data
root, a folder nested with a grant you already have, and a path that is missing
or not a directory. `remove` forgets the grant and touches no file.

### 3. Run a task and answer the prompt

```bash
./villa work ~/Documents/quarterly "Reconcile invoices.csv against bank.csv and write reconciliation.md"
```

The terminal follows the task over the dashboard service's loopback API and
prints its narration. Reads are allowed without asking. A write parks the task
and asks:

```
[queued]
[running]
allowed: read view invoices.csv
allowed: read view bank.csv
[awaiting_approval]
approval #1: write wants to write reconciliation.md
allow? [y once / a for the rest of this task / N deny]: y
approval #1 answered allow by dashboard
[running]
created reconciliation.md
run complete
[flagged]
created reconciliation.md
flagged reconciliation.md: "Invoice 1043 was paid on 3 March" is unsupported (no source names a payment date)
20260910-141500-a1b2 flagged (exit 2)
```

`y` allows once, `a` allows the rest of this task's requests, and any other
answer denies; deny is the default. `by dashboard` names the API the answer
went through, which is the same one for the terminal and the panel. A denial is
told to the model, recorded, and does not change the exit code.

`--auto` makes this task's writes need no approval. Deletion still asks in every
mode. Villa decides that from a command pattern (`rm`, `rmdir`, `unlink`,
`shred`, `trash`, `git clean`, `find -delete`, including behind `sudo`, `env`,
`xargs` and shell chaining), and a pattern is not a proof: the grant bounds what
a miss could reach. In `--auto` mode a command runs without asking only when it
is on Crush's own read-only list or is `python3`, `soffice`, `mv` or `cp` with
every path argument inside the workspace.

An instruction of `-` reads the prompt from stdin. `--detach` submits, prints
the task id, and returns; a detached task that needs an approval parks in
`awaiting_approval` with no timeout until you answer it. Villa owns no timer.
If you want a task on a schedule, drive `villa work --detach` from your own
systemd timer.

Before submitting, `villa work` refuses these and exits `1`:

```
work: refused. "/home/you/notes" is not a registered workspace. Grant it with: villa workspace add /home/you/notes
work: refused. tools mode is off, so the chat unit is not served with the model's own template and the agent has no tool loop. Turn it on with: villa tools-mode enter
work: refused. dashboard service is not answering on http://127.0.0.1:8888. Start it with: systemctl --user start villa-dashboard.service
```

### 4. Read the record

```bash
./villa task list                     # ID  WORKSPACE  STATE  SUBMITTED  EXIT
./villa task show 20260910-141500-a1b2
./villa task show 20260910-141500-a1b2 --json   # the record verbatim (schema 1)
```

`show` prints the state and exit code, the harness and its version, every file
the task created or modified, every approval with its answer, and one
`grounding` line per document the audit checked, followed by a `flagged` line
per unsupported claim. A task that did not finish shows `-` in the exit column.
Records and logs live under `~/.local/share/villa/tasks/` and are never deleted.

A detached task is answered from any terminal:

```bash
./villa task approve 20260910-141500-a1b2         # once
./villa task approve 20260910-141500-a1b2 --all   # the rest of this task, the prompt's `a`
./villa task deny 20260910-141500-a1b2
./villa task cancel 20260910-141500-a1b2          # drop it if queued, kill it if running
```

`cancel` keeps whatever the task already wrote; undoing partial work is a new
task. One task runs at a time; the rest queue in submission order.

### 5. The dashboard

`http://127.0.0.1:8888` gains a **Workspaces** panel that lists the grants and a
**Tasks** panel that lists the records with their state. Clicking a row opens **the task
detail**: the record, its live narration over the same event stream the terminal
reads, approve and deny buttons while the task is parked, and a cancel button
while it has not finished. Submitting a task from the dashboard is deferred; the
terminal is the only way in.

### Exit codes

| Exit | State | Meaning |
|------|-------|---------|
| `0` | `done` | The task finished and the audit found nothing to flag. |
| `2` | `flagged` | The task finished, and either a document carries a claim the audit could not support or the audit could not run. The document is left as written. |
| `1` | `failed`, `refused`, `cancelled`, `interrupted` | The harness failed; villa declined before the sandbox started; you cancelled it; or the dashboard service restarted while it ran. |
| `1` | (no record) | `villa work` refused before submitting: an unregistered folder, tools mode off, or the service not answering. |

### Known limits

- The guest is root inside the VM. krun ignores `--user`, so the guest runs as
  uid 0 and the files it writes come out owned by you. The boundary is the VM,
  and the uid inside it bounds nothing.
- The rule that makes deletion always ask matches command names. It is a
  pattern, and villa does not claim it as a proof.
- The audit is run by the same model. After the run, one chat completion per
  document asks the model that wrote it to list its claims against the files the
  session read. A clean audit means the auditor found none, and nothing more. On
  the prototype's outputs it flagged 10 of 19 claims in a memo that invented
  facts, 5 of 23 in a reconciliation with a wrong totals row, and 1 of 17 in an
  action-items list that was correct.
- `--verbose` is host-local. `villa work -v` replays the task's full
  transcript after the summary, from the log file under this host's villa data
  root. There is no log route: the transcript never crosses the API, so it only
  works on the machine that ran the task.
- `--detach` and the queue ship now; a villa-owned
  timer does not. `villa work --detach` from your own systemd timer is the
  supported shape.
- `villa doctor` gains `SBX-01` (the read-only twin of `PRE-09`), `SBX-02`
  (`villa-sandbox.network` is on disk and the inference unit is joined to it)
  and `TMD-01` (the served unit carries the tool-calling flag exactly when tools
  mode is on). `villa status` prints `mode  tools` on the inference line and, once
  a task has run, a `last task  <id> <state>` row.

## Researching a question on the web

`villa research` answers one question from the open web with a report that cites its
sources. It needs web search on (`villa install --web-search`) and
`villa-dashboard.service` running, and nothing else: no workspace, no tools mode, no
sandbox. The loop runs in the dashboard service's task runner on the host (ADR-0045),
one task at a time with `villa work` tasks.

```bash
./villa research "What changed in ROCm 7.2 for gfx1151?"
```

It plans up to three search queries from the question, searches through SearXNG, reads
the result pages through `villa-websafe` and the served model, and for a second round
searches again from what the first left missing. The model writes a report that ends each
claim with a source number, and villa appends the numbered source list. The budget is
printed first, from the record the runner accepted:

```
research: budget: 2 rounds, 10 minutes (soft). Queries go to the web through SearXNG, as chat web search's do.
```

`--rounds` and `--minutes` raise it, up to 4 rounds and 30 minutes. The time budget is
soft: no new round starts after it, a call in flight finishes, and the report and its
audit always run on what was read. Each round reads at most four pages, and a page is
clipped to 8 KiB of text. A question of `-` reads stdin. `--detach` prints the task id
(and the budget on stderr) and returns. `villa task show <id>` names the question, the
sources with their websafe flags and the report's path; `villa task cancel <id>` stops it.

Your queries leave the machine through SearXNG exactly as chat web search's do, to the
engines in the rendered `settings.yml`. `villa verify search` still bounds that, and the
privacy wording is unchanged.

The report is a plain-text file at `<data root>/tasks/<id>.report.txt`, printed when the
task ends. Model text comes first, then a delimiter line carrying a random token, then
villa's source list: only the list after that line is villa's. It is plain text on
purpose. The report is model output written after reading untrusted pages, so villa
flags any URL, `www.` address, `//host`, tag, link or image in it (after Unicode
normalisation, so a fullwidth or zero-width disguise is caught) and writes the body with
those broken. It reduces and flags; it does not make the report safe.

| Exit | State | Meaning |
|------|-------|---------|
| `0` | `done` | The audit and the citation check found nothing, and not every source was flagged. |
| `2` | `flagged` | No search results, no readable page, every source flagged by websafe, a claim with no source, a citation to a source that was not fetched, an audit that could not run, or active content that villa defanged. The report, when there is one, is left as written. |
| `1` | `failed`, `refused`, `cancelled`, `interrupted` | Search, the loader or the model could not be reached on the first round; web search was off; you cancelled; or the dashboard service restarted. A restart does not resume it: run the question again. |
| `1` | (no record) | `villa research` refused before submitting: web search off, a budget over its cap, or the service not answering. |

It has no file tool and no shell, so a page that carries an
injection has nothing to act on except the report text. The task is marked tainted from
its first fetch (ADR-0040), which has nothing to gate here and is recorded for anything
that later uses the report. The audit is the same model that wrote the report, with the
same blind spot as `villa work`'s.

## The closed network

Qdrant, the embedder, the reranker, the extractor, the voice pair and image
generation need nothing off-box at runtime, so they join `villa-closed`, a podman
network with no route out (ADR-0036). Open WebUI joins it as well as `villa`, so
chat works as before. After upgrading, run `villa up` once: it writes the new
network unit and restarts each service whose unit moved. `villa doctor` then
reports `networks` PASS; a FAIL names the container still on its old network and
the command that fixes it.

## Common setup issues

Most first-run problems are things `villa preflight` flags. Run it
first: the table tells you which check failed and prints the fix.

- **Podman socket / rootless not ready (`PRE-02`).** If `villa preflight` reports
  that Podman rootless readiness could not be verified, enable the user socket and
  confirm subuid/subgid ranges exist:
  ```bash
  systemctl --user enable --now podman.socket
  ```
  A present Podman with missing `/etc/subuid` or `/etc/subgid` ranges is a hard
  fail; the remediation line prints the exact `usermod --add-subuids …` command.

- **ROCm bring-up refused (`ROCM-PRE-*`).** ROCm 10.0 is the only inference backend,
  so run `./villa preflight --backend rocm` before you install. It refuses
  with a concrete remediation on a confidently-bad host: a sub-floor kernel, a denied
  `linux-firmware` build, a non-gfx1151 device, or an unset
  `HSA_OVERRIDE_GFX_VERSION`. Fix what it names, then run it again:
  ```bash
  ./villa preflight --backend rocm
  ```

- **iGPU not enumerated (`PRE-01`).** The host preflight requires at least one
  `/dev/dri` node. Confirm the amdgpu kernel driver is loaded and the iGPU exposes
  device nodes:
  ```bash
  lsmod | grep amdgpu
  ls /dev/dri
  ```

- **SELinux blocks device access (`PRE-05`).** Rootless containers need the
  `container_use_devices` boolean to reach the iGPU. `villa install` offers to set
  this for you on consent; the manual command is:
  ```bash
  setsebool -P container_use_devices=true
  ```

- **Cannot open `/dev/kfd` or the render node (`PRE-08`).** The invoking user
  needs read+write access to the compute device nodes themselves; their presence
  is not enough. A user outside the `render`/`video` groups passes every other check
  and then watches the ROCm unit fail to start. Add your user to both groups and
  log in again (the new membership does not apply to your current session):
  ```bash
  sudo usermod -aG render,video "$USER"
  # then log out and log back in, and confirm with:
  id -nG
  ```
  If `/dev/kfd` itself is reported absent rather than denied, the amdgpu kernel
  module is not loaded (no group fix will help): check `lsmod | grep amdgpu` and
  `dmesg | grep -i kfd` instead. The standalone `villa preflight` reports `/dev/kfd`
  access as informational, and only the render node blocks there.
  `villa preflight --backend rocm` blocks on both.

- **Services do not survive reboot (`PRE-03`).** Without user lingering, the
  user-systemd units stop when you log out. `villa install` offers to enable it;
  the manual command is:
  ```bash
  loginctl enable-linger "$USER"
  ```

- **It installed clean, but something is wrong now.** `villa preflight` answers
  "can this host install?"; it is not the tool for a stack that already came up.
  For that, run the read-only runtime twin:
  ```bash
  ./villa doctor
  ```
  It reports host conditions, per-service health, the GPU-offload proof, and
  config-vs-disk drift (a unit on disk that no longer matches `config.toml` is
  usually a hand-edit, which `villa up` will overwrite on the next reconcile;
  the finding names the units that differ).
  With web search on it also reports `websafe-binary`: a WARN when the villa you
  are running is not the binary `villa-websafe` bind-mounts, which happens after
  a rebuild somewhere else or a move. The container keeps serving the old path
  until `villa install` rewrites the unit.
  It also reports one `CAT-01` finding per model on this host, comparing the
  catalog's fit dimensions against the GGUF header of the file they describe; a
  FAIL there means villa's own catalog entry is wrong, not your install
  ([ADR-0007](adr/0007-the-catalog-is-the-truth-and-the-gguf-header-is-its-witness.md)).
  With a catalog of your own (`catalog_path`) it also says `CAT-02` when the model you
  run is one you supplied or edited, and a `CAT-03` WARN when your file lacks entries
  this release's seed ships; see
  [Adding a model of your own](CONFIGURATION.md#adding-a-model-of-your-own-villa-catalog-add).

- **No fitting configuration / recommend refused.** If `villa install` reports the
  memory envelope is undeterminable, run `./villa detect` to confirm the GPU and
  memory envelope are visible, then `./villa recommend` to inspect the fit math.

- **A blocking check you accept the risk on.** Any blocking preflight gap can be
  overridden with the global `--force` flag (`villa preflight --force`,
  `villa install --force`). The override prints an auditable summary of exactly what
  was bypassed and degrades the verdict to a warning; it never reports a clean pass.

## Next steps

### Docs

- [README.md](../README.md) is the full command reference: model management,
  inference validation, and the lifecycle verbs `up` / `down` / `restart` / `logs`.
- [CONFIGURATION.md](CONFIGURATION.md) covers the `config.toml` surface (model,
  quant, ctx, backend, dashboard/chat ports, the resident set), where it lives
  (`~/.config/villa/config.toml`), how to inspect or change it with
  `villa config show` / `villa config set`, the inference backend, and the
  ROCm bring-up policy (version floors, denylists, required override).
- [MEMORY.md](MEMORY.md) covers the memory and knowledge stack in full.
- [ARCHITECTURE.md](ARCHITECTURE.md) shows how the control plane, the generated
  Quadlet units, and the integrated OSS containers fit together.

### Optional subsystems

Everything below is **off by default and opt-in**: the install you just did is
byte-identical whether or not these exist, and each is proven at runtime rather than
assumed. How you turn one on differs by subsystem, and the "Start here" column is the
enable path. None of them is a `villa config set`
key: its allowlist is `model` / `quant` / `ctx` / `backend` / `catalog_path`, and the
guided install deliberately does not prompt for subsystems either.

| Subsystem | What it adds | Start here |
|-----------|--------------|------------|
| **Memory & knowledge** | Cross-chat memory plus cited answers from your own documents. Embeddings are computed and held locally in Qdrant; no cloud embedding API. | Set `memory_enabled=true` in `config.toml`, then `villa install` (the one gate with no flag). See [MEMORY.md](MEMORY.md) |
| **Recall** | Indexes your past conversations so new chats retrieve what you discussed weeks ago, by meaning, with citations. | `villa recall index` / `villa recall status` |
| **Coding agent** | A strictly-local terminal coding agent (a locked-down Crush) talking to your own model. `villa code --agent claude` launches Claude Code against the same endpoint instead, if you already have `claude` on PATH; coding mode is a hard gate for that target, and villa never installs `claude` itself. Add `--offline` to any target to launch fail-closed (proxy variables at a closed port, only the model server exempt); the agent's own shell inherits them, so `git clone` or `go mod download` over HTTPS fail in that mode. | `villa install --coding-agent` to install it (persists the gate), then `villa code` |
| **Coding mode** | Flips the running stack to a tool-calling configuration tuned for that agent, and back. The cutover is transactional, so a failed flip is a no-op. | `villa coding-mode enter` / `exit` |
| **Web search** | Grounded answers from the web through a local SearXNG, with a guard that sanitizes fetched pages and **flags** prompt-injection patterns (it never claims content is safe). `villa research "<question>"` runs a bounded multi-round search-and-read task on it and writes a cited report. | `villa install --web-search` (persists the gate). See [Researching a question on the web](#researching-a-question-on-the-web) |
| **Voice** | Voice input and read-aloud in Open WebUI, served locally: whisper.cpp transcribes on the GPU and Kokoro speaks on the CPU. Both units are proven together by a round trip that speaks a sentence and transcribes it back, and the proof fails if whisper fell back to the CPU. | `villa install --voice` (persists the gate and pre-stages the whisper model), then `villa verify voice` |
| **Your own model** | Adds a GGUF that is not in the catalog: villa pulls a commit-pinned Hugging Face URL, hashes it, reads its header for the KV-cache geometry and writes the entry, marked `operator-supplied`. It is never auto-selected and starts with speculation unqualified. | `villa catalog add <url>`, then `villa model swap <id>`. See [Adding a model of your own](CONFIGURATION.md#adding-a-model-of-your-own-villa-catalog-add). |
| **Resident set** | Holds several models loaded at once, each on its own loopback port, instead of restarting inference to swap between them. | `villa model resident ls` / `add` |
| **Gateway** | One loopback `/v1` endpoint (port 8079) that routes by the request's `model` to the primary and every resident model, behind its own bearer (`gateway_secret` in `config.toml`), so an editor or a script reaches all of them with one base URL. `villa code --model <id>` starts Crush on any of them. | `villa install --gateway` (persists the gate), then `villa code --model <id>`. See [The gateway](CONFIGURATION.md#the-gateway) |
| **Saved layouts** | Names a whole model arrangement (primary, resident slots, speculation, vision) and switches to it in one transaction that fits as a whole or is refused, and proves or rolls back as a whole. | `villa layout save <name>` / `apply <name>` / `ls`. See [Saved layouts](CONFIGURATION.md#saved-layouts) |
| **Workspace agent** | Runs one instruction against one folder you registered, inside a per-task microVM that reaches the served model and nothing else, asking before it writes. | `villa install --workspace-agent`, then `villa workspace add` and `villa work`. See [Running a task on your own files](#running-a-task-on-your-own-files) |
| **Backup & restore** | The recreatable workspace to one local `.tar`, and back transactionally: config, the Open WebUI volume, the usage and bench stores, the eval baselines and the managed `catalog-local.json` always; the saved `layouts.json` when present; the Qdrant volume and the recall state with memory on, `crush.json` with the coding agent on, and the SearXNG settings with web search on. Model weights are excluded and their identities recorded. | `villa backup` / `villa restore <archive>` |
| **Capability check** | Asks whether the served model still answers well, not only that it answers: an embedded suite of cases, run greedily against the model, compared with a baseline you recorded. | `villa eval --record` once, then `villa eval`. See [Checking the model still answers well](#checking-the-model-still-answers-well) |

### Keeping it current

`villa update` moves the digest pins the stack runs, one subsystem at a time,
proving each **before and after** it changes it. It is on-command only: nothing
polls, and `status` and `doctor` show the last recorded check and its age rather
than triggering a new one.

```bash
villa update --check      # read-only; works on a stopped stack
villa update --dry-run    # the ordered plan, the download total and the snapshot disk
villa update              # apply, halting on the first failure
```

Chat and memory keep their state in a data volume, so those two are stopped while
their data is copied before they are changed, and a rollback restores that data
alongside the pin; `--dry-run` states the disk this needs before it is spent.

If the latest release carries no signed pin manifest, or its manifest has
expired, `--check` reports that it **could not check** and the stack
runs the pins compiled into the binary. That is
deliberately not the same as reporting you are up to date. See
[RELEASING.md](RELEASING.md).

### Checking the model still answers well

`villa verify` and `villa doctor` prove the stack is up and the model is on the
GPU; neither can tell that a rebuilt image or a new quantisation answers worse.
`villa eval` runs an embedded suite of capability cases (arithmetic, strict
formats, extraction, JSON output, reading code, units and dates, tool calls)
against the served model, greedily and one at a time. It is on-command only, takes
no stack lock, and changes nothing but `eval-baselines.json`.

```bash
./villa eval --record    # first: accept this run as the baseline for this model + quant + suite
./villa eval             # later: compare a fresh run with that baseline
./villa eval --json      # the same report as a byte-frozen JSON contract
```

Record first, then compare. With no baseline the comparison is a REJECT (exit `2`),
because a check that did not happen is not evidence. A case that passed in the
baseline and fails now is a FAIL (exit `1`), and a FAIL asks you to read the
reply excerpts before concluding anything: at temperature 0 a borderline case can
still flip on a new build. Tool-call cases are skipped while tools mode is off, so
run with it on if you want them covered. Baselines are keyed by model, quant and
suite version, and `villa backup` archives them, since one cannot be re-recorded
after the regression it exists to catch. See
[ADR-0018](adr/0018-quality-is-checked-on-command-against-a-recorded-baseline.md).

### Proving the privacy claims

The privacy claims are asserted at runtime. Each of these commands drives the
real path, and an unevaluable result is a failure, never a false green:

```bash
./villa doctor           # is this installed stack still healthy?
./villa verify memory    # the RAG path retrieves and cites with ZERO outbound
./villa verify search    # web-search outbound is BOUNDED to the sanctioned allowlist
./villa verify agent     # the coding agent runs with no silent cloud fallback
./villa verify voice     # text-to-speech then speech-to-text agree on a spoken sentence
./villa verify tools     # villa's own tool server: contract, refusals, a real call, no route off-box
```

`villa verify memory` and `villa verify search` are negative-control-first: they
require host egress to be blocked for the run, and a control that cannot fail
proves nothing. See [MEMORY.md](MEMORY.md#proving-zero-outbound-with-villa-verify-memory).
