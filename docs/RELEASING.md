# Releasing

How a villa release is cut, and how the signed pin manifest that `villa update`
depends on is published.

> Status: **both halves are implemented as of v1.8.** The release artifact is built
> by `.github/workflows/release.yml`; the manifest format, its allowlist check and
> the offline signer ship as `internal/manifest`, `internal/manifestverify` and
> `cmd/villa-manifest-sign`, and the public key is compiled in. **The first
> manifest is published** (#207): serial 2, valid until 2027-09-11, carrying the
> table re-vetted on 2026-09-11 (#205), signed offline and attached to the v1.11
> release. Serial 3 replaced it on 2026-11-28 (valid until 2027-11-28), dropping the
> four backend components ADR-0048 removed; `pins.VettedSerial` is 3 to match. The
> fetch URL names the *latest*
> release, so the release workflow carries `pins.json` and `pins.json.sig`
> forward to each new tag (step 2).
> The key custody steps below are deliberately not automated.

## Departures from a normal release pipeline

This procedure follows decisions from
[the v1.8 map](https://github.com/MatrixMagician/VillaStraylight/issues/83) that
cut against what a release pipeline normally does.

**The signing key never touches CI.** The pin manifest is signed with ed25519 and
the public key is compiled into the villa binary, which means manifest trust is
anchored in the artifact you already chose to run. That ceiling is deliberate: the
manifest is no more trustworthy than the binary, and a compromised binary already
controls everything the manifest could. Putting the private key in GitHub Actions
secrets would lower the ceiling to "anyone with workflow-write access", which is
the exact property the anchor exists to avoid.

**A vetted pin is a claim about hardware.** When villa says a pin is vetted it
means *someone ran it on a gfx1151 box and proved it*. A digest that only resolves
is not vetted. Steps 3 and 4 below cannot be automated for that reason: no CI
runner has the GPU.

## Cutting a release

### 1. Pre-flight

```bash
make check          # vet + test + test-race
make build-static   # the CGO-free gate CI enforces; also what the release ships
make lint
```

`make check` does **not** cover the CGO-free build, so run `build-static`
separately if you touched imports. The binary must stay CGO-free because
`villa-websafe` bind-mounts it into a distroless container with no libc.

### 2. Tag

The release notes live in the **annotated tag**, which is where every release from
v1.0 on has carried them. The workflow reads the tag's subject as the release title
and its body as the notes, so a lightweight tag fails the run rather than silently
publishing a generated changelog.

```bash
git tag -a v1.8            # write the notes in the editor, subject line first
git push origin v1.8
```

The tag triggers `.github/workflows/release.yml`, which builds the static binary,
**refuses to publish an unstamped or dirty build**, creates the release from the tag
if it does not exist yet, and attaches `villa_v1.8_linux_amd64` plus `checksums.txt`.

The workflow refuses because `VERSION` comes from `git describe`, so a shallow
clone or a dirty tree yields something like `v1.7-21-g4f9b4f6-dirty`. An asset
reporting that would break the version comparison `villa update --check` performs,
and it is far cheaper to fail the workflow than to ship it.

Both halves of the attach step are idempotent (create is skipped when the release
exists, upload uses `--clobber`), so re-running a partially failed workflow
converges rather than erroring.

The workflow does not **sign** the pin manifest, because signing is offline, but
it does **carry it forward**: `villa update --check` fetches
`releases/latest/download/pins.json`, and a new tag moves *latest*, so the last
step copies `pins.json` and `pins.json.sig` byte for byte from the newest earlier
release that carries them. Check the new release lists both files; if no earlier
release carried a manifest the step prints a warning and every install reports
"could not check" until one is attached. Publish a *new* manifest (steps 3 to 6)
over the carried copy only when a pin moved; carrying the old one forward is the
usual case.

Before the upload, the step runs `villa-manifest-sign check --sig` on the carried
copy: the signature must verify against the compiled-in key and every component
must pass `CheckAllowlist` against the `pins.Table` of the tag being released. CI
runs the same check on every push and pull request against the latest release's
manifest. A change that removes or reshapes a component the published manifest
names fails both, naming the component; the fix is to sign and publish a new
serial (steps 3 to 6) first, since hosts refuse a manifest this build cannot accept.

## Publishing the pin manifest

### 3. Re-vet the pins, on hardware

For each component whose pin you intend to move, resolve the current digest:

```bash
skopeo inspect --no-tags docker://docker.io/kyuz0/amd-strix-halo-toolboxes:rocm-10.0
```

This is the method `internal/inference/backend_rocm.go` already documents, and it
handles the docker.io / ghcr.io / gcr.io auth flows uniformly. Anonymous access is
sufficient for every component; Docker Hub allows 100 manifest requests per hour
per IP, which is far more than a full pass needs.

Resolving the digest does not vet it: vetting is step 4.

### 4. Prove each candidate pin before it ships

Bring the candidate up on the gfx1151 box and run the proof that component has:

| Component | Proof |
|---|---|
| backend image | a real generation probe **and** the residency proof, the gate that `villa update inference` and every swap verb run |
| Open WebUI | `villa status` protocol probes, and `villa verify tools` when the tool server is on (the identity header and the tool-server list are Open WebUI's, so a pin bump can move them; the failure is closed: a 403, an empty result or a 502) |
| Qdrant + embedder | `villa verify memory` |
| extractor | `villa verify memory` (its closing probe PUTs a plain-text document to Tika; the smoke upload itself bypasses Tika) |
| SearXNG + websafe | `villa verify search` |
| Crush | `villa verify agent` |
| whisper + Kokoro | `villa verify voice` |

**Bringing up a candidate ROCm digest.** There is no verb that switches the chat
unit to an unvetted image: `villa backend set` went with the other backends
(ADR-0048), and `villa update inference` only moves to a pin a signed manifest
names. The candidate therefore runs from a build that carries it:

1. On the released binary, record the eval baseline (step 1 of the eval list below).
2. In a branch, set `rocmImage100` in `internal/inference/backend_rocm.go` to the
   candidate `tag@sha256:…` from step 3. It is the one source: `pins.Table()` reads
   the vetted `backend-rocm-10.0` pin through `BackendFor`, so nothing else moves.
3. Check that `pin-state.json` has no `backend-rocm-10.0` key under `pins`. An
   effective pin, recorded by a `villa update inference`, outranks the compiled-in
   one, so the candidate would not render.
4. `make build-static`, then `podman pull` the candidate so the restart does not
   wait on the pull.
5. `./villa up --dry-run` must list `villa-llama.container` and one
   `villa-llama-<slug>.container` per resident model, and nothing else except
   `villa-websafe.container` when the binary is not the main tree's (that unit
   bind-mounts the running binary). Then `./villa up` restarts each changed
   running unit. `up` proves nothing itself.
6. Prove it: `./villa status` must show every chat row PASS on its running
   residency verdict (the ROCm0 buffer line and the GTT delta), `./villa doctor`
   must have its `offload` findings PASS, and `./villa bench` must generate with pp
   and tg in line with the last report for this kernel in `bench-reports.jsonl`.
   Then the eval comparison below.
7. Go back: `villa up` with the main tree's binary renders the vetted digest and
   restarts the same units. A vetted candidate ships by committing step 2.

For a backend image, also check that the model still **answers well**, not only that
it answers (ADR-0018). The proofs above pass a broken chat template or a quantisation
regression in a rebuilt image:

1. **Before** moving the pin, run `villa eval` on the current pin. If the served
   model has no eval baseline for this suite version (REJECT, exit 2), record one
   first with `villa eval --record`. Run with tools mode on, or the tool-call cases
   are skipped and cover nothing.
2. **After** the candidate is up, run `villa eval` again. Its provenance lines name
   the image digest that changed.
3. A regression (FAIL, exit 1) lists each case that passed on the old pin and fails
   now, with an excerpt of the reply. Judge every one before vetting: a FAIL here
   asks you to read the case and does not block on its own. A new llama.cpp build or a backend
   change can flip a borderline case even at temperature 0 (numerics, not
   capability), and re-running on the same build will not separate the two,
   because greedy decoding repeats itself. One near-miss flip is noise; several
   flips, or a reply that is malformed rather than wrong, is a defect.
4. **Once the pin is vetted**, re-record each model's baseline on it with `villa
   eval --record`, swapping in each one with `villa model swap`. The next vet then
   compares against the image it replaces, and a flip you already judged stops
   reporting as a regression.
5. Paste the per-case diff (`villa eval --json`) into the re-vet PR.

For a ROCm backend image, also run the n-gram stall sequence in
[`docs/prototype/ngram-stall/`](prototype/ngram-stall/README.md): three trials
against the candidate digest with the stack down, and one against the live unit
after `villa up`. A request that does not answer within 240 s refuses the pin.
`villa bench` does not replace it: build 12881 answered 12 bench requests under
ngram-mod, was vetted, and stalls on this sequence every time (#523).

**A candidate that cannot be proven must not ship as vetted.** `villa update`
treats an unprovable component as a Reject that rolls back, so a pin that fails
here would make that component **un-updatable for every user** until a new villa
ships.

The specific hazard is drift in the residency markers. The residency proof scrapes
llama.cpp startup logs for markers pinned in `backend_rocm.go`, and
ADR-0001 warns the log format drifts as the upstream image is rebuilt on llama.cpp
master. A rebuilt backend image is when that happens. If a candidate pin
fails the residency proof:

- update the markers in the same release, **or**
- do not vet that pin.

Shipping it regardless would push a release-blocking defect onto users, who cannot
fix it locally.

For a ROCm pin, also confirm the **floors** still hold: `kernelFloor`,
`firmwareFloor` in `internal/preflight/rocm-policy.json`. A newer
ROCm image can demand a newer kernel or firmware than the shipped floors encode, and
floors travel with the pin: `villa update` re-runs the preflight gate against the
new pin's floors before mutating anything.

### 5. Build the manifest

Build it from the previous serial, never from the whole compiled-in table. Every
villa from v1.11 on fetches the same `releases/latest` manifest, and
`manifest.CheckAllowlist` refuses the whole document over one component the
binary's table lacks, so a manifest naming a component newer than some supported
villa reports REJECT on every such host. The previous serial is the set every
supported binary already accepts (ADR-0053).

Build the tool from the commit whose table carries the pins you vetted in step 4,
fetch the published manifest, and name each pin that moves:

```bash
go build -o villa-manifest-sign ./cmd/villa-manifest-sign
gh release download --repo MatrixMagician/VillaStraylight --pattern pins.json --pattern pins.json.sig --dir prev
./villa-manifest-sign build --from prev/pins.json --serial 4 --valid-until 180d \
    --move open-webui --move qdrant > pins.json
```

`build --from`:

- verifies the base's signature first (`prev/pins.json.sig`, or `--from-sig`) against the
  compiled-in key and refuses on a missing or failing one, because you sign its output
  offline and an unverified base could carry a tampered pin into a signed manifest.
- leaves `villa_version` and `villa_checksum` empty rather than copying the base's.
- emits exactly the base's components, in the base's order. It never adds one.
- carries each base row verbatim, except a component named with `--move`, which
  takes this build's vetted row (pin, version, checksum, floors). `--move` of a
  component the base does not name is refused.
- drops a base component this build's table no longer names, and says so: a host
  on this build would refuse it, and an older host falls back to its compiled-in
  pin.
- prints a `kept` line for each carried pin this build vets differently. The line
  is not an error: decide whether the pin moves, and read the next section before
  you `--move` it.
- refuses a serial that is not above the base's, and runs the allowlist check on
  its output.

Do not edit the output by hand. A value that should move belongs in the table of
the build you run, where step 4 put it.

`--valid-until` takes an RFC3339 timestamp or a bare day count (`180d`). The day
form exists because the window is measured in months and Go durations top out at
hours; doing calendar arithmetic by hand is how a six-**day** window ships when six
months was meant.

Per component the manifest carries the component id, the pin shape (`version_tag`
/ `rolling_digest` / `checksummed_asset`), the pin value, the registry host, and
floors where the component has them. At document level it also carries:

- **`serial`**, a monotonically increasing integer. Villa refuses a manifest whose
  serial is below the last one it saw, so this is the anti-downgrade floor.
  **Allocate it as a simple counter and never reuse or regress it**; if two
  manifests ever share a serial, the newer one is unusable on any host that saw
  the older. `build` refuses a serial at or below the base's.
- **`valid_until`**, after which villa treats the manifest as **absent** and falls
  back to compiled-in pins. `build` refuses to omit it: a manifest with no expiry
  can be frozen and served forever.

**Pick a generous `valid_until`: months, not days.** Expiry is fail-closed, so
nothing breaks, but because `--check` stays silent rather than falling back to
per-component registry checks, an expired manifest ends update signalling
entirely for every install until you publish again. Combined with checks being
strictly on-command, a user with a lapsed manifest gets no signal at all and has
to think to run `--check` to discover why. Treat the window length as a
user-visible safety parameter.

Check it before signing:

```bash
./villa-manifest-sign check pins.json
```

A manifest may supply new *values* only, for components the compiled-in table
already names; it may never introduce a component, a registry host, a shape, or a
URL template. A manifest that violates this is refused on **every** host, so
`check` catches it here rather than in the field. It reports every problem at
once, so a draft does not cost one round trip per refusal.

`check` needs no key, so you can iterate on a draft without one.

#### A pin that needs a newer render

A manifest carries only pins every supported villa can run with the render it
already has. A pin whose value changed together with villa's render never goes in
a manifest. Crush v0.101.0 is the example: it added four subagent tools, and only
the release carrying #436 lists them in the sandbox's `disabled_tools`. A manifest
naming it would be accepted by v1.11 to v1.19, and `villa update agent` would
install it there with those tools enabled.

Such a pin reaches hosts only through a villa release: commit it to the
compiled-in table and ship the release. Leave it out of `--move`; `build` keeps
printing its `kept` line, which is expected. A host on the new release runs the
new pin from its table, and `villa update --check` reports the older manifest
value as `manifest_behind` rather than offering it. A new component follows the
same path, and `build --from` cannot add one.

### 6. Sign it, offline

```bash
# On the machine that holds the key — NOT in CI, NOT on a shared runner.
./villa-manifest-sign sign --key ~/.villa-signing/ed25519.key pins.json
```

This re-runs the allowlist check and refuses to sign on any violation, then writes
`pins.json.sig` beside the manifest. Attach both to the release.

The signature covers the manifest file **verbatim**, byte for byte as published.
Villa never re-serialises a manifest before verifying it, so do not reformat
`pins.json` after signing: even a trailing newline invalidates the signature.
Verbatim signing is deliberate: canonicalising instead would require both ends to
agree on key ordering and number formatting, and a mismatch there fails
verification for no visible reason, which is indistinguishable from an attack.

If you do not yet have a key:

```bash
./villa-manifest-sign keygen --out ~/.villa-signing
```

It writes `ed25519.key` at 0600 and prints the public key to compile into villa. It
refuses to overwrite an existing key; see Key custody below for why that is
unrecoverable.

## Key custody

The ed25519 private key is the one secret in this project whose loss or exposure
cannot be repaired by a config change.

- Store it offline, outside the repo and outside any CI secret store. It is
  used a handful of times a year.
- Back it up somewhere you would still have after losing the release machine.
- If it is lost, no further manifests can be published until a villa release
  ships carrying a new embedded public key. Existing installs keep working on
  compiled-in pins; they stop learning about new ones.
- If it is exposed, an attacker can forge pins for every install until a new
  villa ships with a new key. The allowlist bounds the damage without removing
  it: a forged manifest can move you to a bad *version of a component you already
  run*. It cannot introduce a new component, registry, or URL, and the prove step
  still has to pass.

Rotation happens through releases: a villa release can carry both the
outgoing and incoming public key, accepting manifests signed by either, and a
later release drops the old one. That gives a window where both are valid, so
rotation never requires every install to upgrade on the same day.

## Refreshing the compiled-in vetted pins

The compiled-in table is the fallback when no manifest is available, so it is the
floor on how stale a fresh install can be. It should be re-vetted periodically,
not only when a manifest is published.

The table was last re-vetted on 2026-09-11 (#205), the method above applied on the
dev host to every pin the registry had moved. Six moved and were proven: the
`rocm-6.4.4` and `vulkan-radv` backends (`backend set` plus the residency
proof), Open WebUI (`verify memory` and the status probes), the embedder image,
SearXNG and the websafe base (`verify search`), and Crush v0.93.1 (`verify
agent` and one `villa work` task through the bridge). One moved and was
**refused**: the `rocm-7.2.4` tag had been rebuilt on llama.cpp build 10217,
which streams a degenerate reasoning block under `--spec-type ngram-mod` on the
default model (sane with speculation off, and sane on builds 10664 and 10906),
so the default backend stays on the build 9496 digest until the tag moves again.
Two had not moved (`rocm-6.4.4-rocwmma`, Qdrant). The earlier measurement of
2026-08-26 is in
[`docs/research/update-version-checks.md`](research/update-version-checks.md).

On 2026-10-05 the default moved to a new component instead (ADR-0022, #297):
`rocm-10.0` at build 11430, vetted on every catalog model in every qualified
speculation mode, with vision and tools, in
[`docs/research/rocm-10-vet-2026-10-05.md`](research/rocm-10-vet-2026-10-05.md).
The 7.2.4 digest (`llama-server --version` reports build 9536) stays in the table
as `rocm-7.2.4`.

On 2026-11-30 the `rocm-10.0` pin moved to kyuz0's rebuild of the tag on llama.cpp
build 12881 (`sha256:5fcbd4a8…`, #459), shipped as v1.23.1. Build 11430 stalled a
slot for minutes under `--spec-type ngram-mod` when it re-processed or restored a
prompt it had served. Step 4 on the dev host: the residency proof and doctor's
offload finding passed, `villa bench` measured pp 83.9 and tg 55.5 tok/s with
speculation off, and `villa eval` passed in 4 of 5 runs (one tool-choose flip).
With ngram on, 12 bench requests with 11 checkpoint restores finished without a
stall, at tg 360 tok/s. The move shipped as a release and the signed manifest
stayed at serial 3: `backend-rocm-10.0` is in no signed manifest, so
`villa-manifest-sign build --from` cannot move it (ADR-0053).

On 2026-12-05 the pin moved again, to build 13000 (`sha256:7f6a1a4a…`, #523), shipped
as v1.23.2. Build 12881 had not ended the stall: a fixed sequence of ten requests at
temperature 0 stalled a slot in 4 of 4 trials, each time at the same server state.
Build 13000 answered the sequence in 9 of 9 trials, and once more as the live unit.
The same sequence at temperature 0.7 did not stall build 12881 in 2 trials, which
fits llama.cpp `a14280f11` (a temperature 0 checkpoint-replay fix between the two
builds) without confirming it. Step 4 on the dev host: `villa status` and doctor's
four residency findings passed, `villa eval` matched the baseline (19 passed, 1
failed, 5 skipped), and two `villa bench` runs under ngram kept 5 of 5 each, at tg
308 ± 122 and 347 ± 18 tok/s. The stall sequence is now part of step 4. The manifest
stayed at serial 3 for the same reason as before.

The tree now encodes what the re-vet found. llama.cpp replaced
`--no-mmap` with `--load-mode` between those builds, so the resident-weights flag
is spelled per image (`internal/inference`, `TestLoadFlagIsSpelledPerImage`). Open
WebUI now refuses a file whose content hash a collection already holds, so
`verify memory` empties its collection before it uploads.

Refreshing them is steps 3 and 4 above, applied to the constants in the tree,
followed by an ordinary release. A pin in the compiled-in table carries the same
claim as one in a manifest, proven on gfx1151, so it earns that claim the same
way.

## Re-vetting a launched coding agent

`villa code --agent claude|qwen` runs a binary villa does not ship. Its egress
capture (ADR-0039) proves one version, so `internal/agent/vetted.go` records which:
`VettedClaudeVersion` and `VettedQwenVersion`. A launch of any other installed
version, or one whose `--version` cannot be read, prints a warning and still
launches. Crush is the pinned binary and its policy table governs it; it has no
constant. The vetted versions were captured under the default contract; the opt-in
`--offline` contract (ADR-0039, #389) is a separate one and has its own capture to
record. Re-vet when the warning fires for a release you intend to support, and
before changing either constant.

1. Install the candidate version into a scratch prefix, never your own `~/.claude`,
   `~/.qwen` or the live stack.
2. Start a throwaway model server (any `llama-server` image) on a private podman
   network, with a dummy key: `--api-key dummy-proto-key`. Do not use villa's real
   inference secret or the live `villa-llama`.
3. From `docs/prototype/qwen-code/`, run the captures as the README describes
   (network `proto-agent` for the first, `proto-qwen` for the second). Both drive
   an interactive session in a container and run `tcpdump` in the rootless netns
   for everything sent off the model server.
   - Claude Code (and Crush, as a control):
     `ROOT=<scratch> AGENTBIN=<dir holding claude> python3 -I agent_capture.py "claude-contract+CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1"`
     (and `crush-contract` for the control)
   - Qwen Code: `PREFIX=<npm prefix> QHOME=<empty dir> LLAMA_API_KEY=dummy-proto-key python3 -I interactive.py lockdown`
     Do not use `run-interactive.sh` or `run-extra.sh` as written: they source the
     live `llama.env`. Run their modes by hand with the dummy key.
4. Require that the model server's DNS and traffic are the only things in the
   capture: no other host, under the launch contract. Run the project-level
   override modes too (`claude-project-override`, and `project-reenable+env` for
   Qwen Code): a repository's own settings must not loosen the contract.
   Compare Crush against its recorded result, not zero: it still contacts
   `api.github.com` (#389).
5. Any other host is a finding. Fix the contract (`claudeEnv`, `qwenEnv`, the
   Qwen settings) or file the gap, and do not bump the constant.
6. Record the run in `docs/prototype/` (a section in `qwen-code/RESULTS.md`, raw
   captures under `results/`), naming the version, the date and the host set.
7. Only then bump the constant in `internal/agent/vetted.go`, in the same PR as
   the record. Do not touch the ADR's wording unless the result changes the claim.
