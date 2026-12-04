---
status: accepted
---

# A villa-built service image moves through the update transaction

ADR-0048 moves `villa-image` and `villa-stt` to ROCm 10.0. The research for #473
(`docs/research/rocm-image-and-stt.md`) found no published image for either and
built both on the host, on top of the pinned `rocm-10.0` inference image. Villa
already builds one image, the workspace agent's sandbox: `villa sandbox build`
writes an embedded build context, runs `podman build`, and records the digest it
got as the effective pin, because a dnf build is not byte-reproducible.

The sandbox shape covers the build but not the move. A task reads the sandbox pin
when it launches, so recording a pin is the whole update. `villa-image` and
`villa-stt` are long-running units. A recorded pin reaches them at the next stack
apply, which restarts nothing and proves nothing. `villa update` is no help
either: it moves only what the signed manifest offers, and a digest that differs
per host cannot be in a manifest.

## Options

1. Clone `villa sandbox build` per service. `villa image build` and
   `villa voice build`, each recording the digest. Two more nouns, and the new
   image goes live unproven at the next `villa up`.
2. One `villa build <subsystem>` over a table of service images. It builds,
   then moves a running subsystem onto the image through `updateflow`, the
   transaction `villa update` runs: prove the running subsystem, capture, render
   and restart onto the new image, prove again, commit the pin or roll back. With
   the subsystem off it records the pin, and the next install proves it.
3. No verb. Install builds when the image is absent and nothing else ever
   rebuilds. Moving the `rocm-10.0` base pin would then strand the services on
   the old base until the operator reinstalls by hand.

## Decision

Option 2 is chosen.

- `villa build image` (and `villa build voice` with #475) builds from a context
  embedded in the binary (`build/sdserver`). Both stages start from the
  `backend-rocm-10.0` pin this host resolves, passed as `BASE`; the Containerfile
  has no default, so a build cannot pick a base villa did not resolve. The devel
  packages are pinned to the base's own ROCm version-release
  (`amdrocm-core-devel10.0-gfx1151-<v>`), so a repository that moved on fails the
  build instead of mixing two ROCm builds.
- With the subsystem on, the move is the update transaction. The verb takes the stack lock and
  calls `updateflow.Run` with one target, the component at the built reference.
  Its pull step is a no-op: the image is in the local store and a `localhost`
  reference has no registry. A stopped stack is refused before the build, as
  `villa update` refuses it. A build that reproduces the running digest moves
  nothing.
- Each build keeps a name of its own. The build writes a staging tag
  (`<tag>-build`), then tags the image `<tag>-<first 12 hex of its digest>`, and
  that reference is the one recorded. Podman moves a tag a later build reuses, and
  an image left with no name in its repository cannot be reached by reference
  (measured on the dev host: `podman image exists` exits 1, and a restarted unit
  tries `https://localhost/v2/`). A digest reference resolves on repository plus
  digest with any tag, so one surviving name is enough.
- An absent current image is not a refusal. When the image the current pin
  names is not on the host, which is every host but the dev host after an upgrade,
  no unit can be running that pin. The verb then skips the move's prove-current
  step (`updateflow.Target.CurrentImageAbsent`) and proves the new image only;
  the capture is still the rollback point.
- With the subsystem off, the digest is recorded. Nothing runs it, so there is nothing to prove.
- A stack apply refuses a unit naming an absent villa-built image. No registry
  holds one, so writing the unit would fail its next start, which on a running
  service is the apply's own restart. `stackapply.Apply` asks `CheckImages` after
  the render and before anything is stopped or written, and the refusal names
  `villa build <subsystem>`. It does not build: a build takes minutes and reaches
  the network, which `villa up` must not do unasked. `villa doctor` reports the
  same gap as `built-images`.
- Install builds an absent image before it renders. `install --image` asks
  whether the image the resolved pin names is in the local store. If not, it
  builds and records it before the render, so the unit names an image the host
  holds. A dry run says it would build and builds nothing. The build is not a
  stack mutation: like pulled weights, the image and its recorded pin are inert
  until a unit names them, so a later refusal leaves them in place.
- The pin is a localhost rolling digest. `image-server` moves from `ghcr.io`
  to `localhost`, with the sandbox image's shape. The vetted digest is the dev
  host's build. Serial 2 names neither `image-server` nor `whisper`, so the
  registry change does not invalidate the published manifest, and no manifest
  will ever offer either.
- `villa sandbox build` stays as it is. Its image has no unit to move. Folding
  it into `villa build` would change a shipped verb for no new behaviour.

## The image proof and the busy reading (#491)

ADR-0032 named the placement line and `gpu_busy_percent` as the two signals the
image proof's verdict rests on. Beside a second ROCm process `gpu_busy_percent` reads 100%
at rest, so on ROCm the busy reading no longer discriminates. The fold already
treats it as a one-way check: a 0% reading FAILs a PASS, and a high reading
changes nothing. So the PASS rests on the placement line alone (every param byte
on the device, none in RAM), backed by the explicit `--backend` and
`--params-backend` pair, which leaves sd-server no CPU fallback. With no ROCm
device in the container sd-server exits; the fold reads
`no ROCm-capable device is detected` as a FAIL. A test holds that a busy reading
pinned at 100% never lifts a RAM placement, a missing device or a missing
placement line. Replacing the busy signal is #491's question, not this ADR's.

## Consequences

- `install --image` on a fresh host reaches AMD's ROCm repository, the Fedora
  mirrors and github.com, through podman, on command. That is the class of
  outbound `villa sandbox build` already makes, and the docs say so where they
  list outbound traffic.
- A rebuild after the base pin moves is `villa build image`: the services follow
  `villa-llama`'s ROCm bytes and are proven on them before the pin commits.
- The superseded image stays reachable as the rollback target: its digest-suffixed
  tag is the reference its pin and its unit name, and no later build reuses that
  tag. The verb runs no prune, so nothing removes it before the new image commits;
  after that it is the retained previous. Superseded builds accumulate in the store
  until the operator removes them.
- On a host that upgrades past a release that moved a vetted digest, or turns
  image generation or voice on by editing the config, the first `villa up` refuses
  until `villa build image` / `villa build voice` (or `villa install --image` /
  `--voice`) has built the image.
- With both subsystems on and both images absent, every apply renders both units,
  so the first build's move would be refused on the other's absence. That build
  records its pin without moving and names the other build. The second build's
  move then writes both units; the first subsystem's units ride along the way any
  unit an apply rewrites does (ADR-0038), restored by the same rollback, and its
  own proof (`villa verify voice`, or `villa doctor` for image generation) is run
  by the operator after.
- `villa update image` still answers from the manifest, which never offers a
  villa-built digest, so it reports image generation as current.
- The image unit renders the ROCm device pair, `/dev/kfd` and `/dev/dri`, and
  nothing else (`inference.ImageGPUAccess`). Scratch containers on the dev host
  (2026-11-28) placed every param on ROCm0 and rendered under podman's default
  seccomp profile with the two devices alone, so the unit keeps the least
  privilege #343 gave it. The devices are taken from the ROCm chat unit's set, so
  the pair cannot drift, and a render test asserts the unit carries no seccomp
  option, group or env. A host whose device nodes are 0660 rather than 0666 is
  untested; it would need `keep-groups`.
