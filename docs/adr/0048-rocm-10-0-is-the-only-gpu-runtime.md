---
status: accepted
---

# ROCm 10.0 is the only GPU runtime

Villa resolves six backend names (`BackendFor`, `internal/inference/backend.go`):
`rocm` and `rocm-10.0` (the ROCm 10.0 default, ADR-0022), `rocm-7.2.4`,
`rocm-6.4.4`, `rocm-6.4.4-rocwmma` and `vulkan`. Two more GPU services run on
Vulkan images with no ROCm alternative in the pin table: `villa-image`
(stable-diffusion.cpp `master-vulkan`, ADR-0032) and `villa-stt` (whisper.cpp
`main-vulkan`, ADR-0030). Each backend name is a pins component, a preflight path, a
residency-proof marker set, a `backendComponent` / `isActiveBackend` / `backendLabel`
case and a row in every on-hardware vet. 57 non-test Go files mention Vulkan and 30
mention a ROCm 6.x or 7.2.4 name.

The older backends exist for reasons that no longer hold. `rocm-7.2.4` was the
default until its upstream stopped rebuilding it (ADR-0022). `rocm-6.4.4-rocwmma`
cannot load Qwen3.5/3.6 (#448). `vulkan` was the fallback for a ROCm stack that was
not ready on a fresh kernel; ROCm 10.0 now passes on the dev host on Fedora 45.

## Decision

- **ROCm 10.0 is the one GPU runtime villa ships.** `BackendFor` resolves `""`,
  `rocm` and `rocm-10.0` to it and nothing else. `rocm-7.2.4`, `rocm-6.4.4`,
  `rocm-6.4.4-rocwmma` and `vulkan` are removed as backends, with their images,
  pins components, markers and enumeration cases.

- **A removed name migrates on the next stack apply.** `config.LoadVilla` reads a
  removed backend name as `rocm` and reports that it did. The next stack apply
  writes `backend = "rocm"` and restarts `villa-llama` under `stackapply.Transact`,
  so the residency proof gates the move and a failure rolls back the config bytes.
  Until then, `villa doctor` WARNs naming the old value and the command that applies
  it. An unknown name that was never a backend still fails closed.

- **Image generation and speech-to-text move to ROCm builds.** They do not keep
  Vulkan as an exception. Each move needs a digest-pinned image that runs on gfx1151
  under ROCm 10.0 with full offload, found or built first (ADR-0046 allows a
  villa-built image, as `villa sandbox build` does for the task image). Until a
  subsystem's ROCm image passes its proof on hardware, that subsystem stays on its
  current Vulkan image and the Vulkan device-access set stays, scoped to it alone.
  It is no longer a backend.

- **The release that removes a backend ships with signed manifest serial 3.**
  Serial 2 names `backend-rocm-7.2.4`, `backend-rocm-6.4.4`,
  `backend-rocm-6.4.4-rocwmma` and `backend-vulkan-radv`, and
  `manifest.CheckAllowlist` rejects a component missing from `pins.Table`. A binary
  without those components would therefore reject the published manifest, so
  `villa update --check` would answer REJECT on every upgraded host. Serial 3 drops
  them and keeps Crush at v0.93.1 (decision 83eb9b71, #445). The release workflow
  gains a check that the manifest it carries forward passes `CheckAllowlist`
  against the binary it releases.

## Rejected

**Keep Vulkan as the fallback.** It is the only escape from a ROCm-specific failure
(#459's decode stall is on ROCm 10.0). The cost is a second backend in every vet,
every preflight path and every enumeration. A ROCm regression is now answered by moving or
reverting the `rocm-10.0` digest through a signed manifest, not by switching
runtimes.

**Keep `rocm-7.2.4` by name as an escape hatch.** Its llama.cpp build 9536 cannot
load `qwen4exp` and will not be rebuilt upstream, so it can only ever fall further
behind.

**Fail closed on a removed name.** That would follow the fail-closed rule for
untrusted input. But the name was written by villa or by a documented verb, not by
an attacker, and refusing would break `villa up` on upgrade until the operator acts.

**Keep the removed component IDs as retired allowlist entries.** That would keep
serial 2 valid without signing, at the price of a permanent compatibility shim in
the allowlist, the one place a signed document is held to villa's own table.

**Drop image generation and speech-to-text with Vulkan.** That would be the smallest
change, but it removes two shipped features to tidy the runtime list.

## Consequences

- `villa backend set` and `bench --ab` across backends lose their purpose. They are
  removed or reduced to the ROCm 10.0 digest, in the same change as the resolver.
- `TestSeamGrepGate`'s marker list shrinks. `Vulkan0`, `ggml_vulkan` and `RADV`
  stay legal only in the image and STT paths, and only until those move.
- The CLAUDE.md invariant that `BackendFor("")` and `IsROCmFamily("")` both mean
  ROCm holds trivially: every resolvable name is ROCm.
- Every bench report, eval baseline and effective pin recorded under a removed
  backend name stays on disk, readable, and is no longer comparable with a live run.
  An eval baseline recorded on a removed backend still compares, and its recorded
  backend says where it came from.
- The image proof (`ImageOffloadVerdict`) and the voice proof (ADR-0037, "where
  whisper ran") read Vulkan device lines today. Each is rewritten for ROCm
  placement in the change that moves its subsystem.
- The on-hardware vet (`docs/RELEASING.md` step 4) runs one backend.
