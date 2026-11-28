# ROCm 10.0 images for sd-server and whisper-server on gfx1151

Findings for [Research: ROCm 10.0 images for sd-server and whisper-server on gfx1151](https://github.com/MatrixMagician/VillaStraylight/issues/473), part of ADR-0048. The answer unblocks #474 (`villa-image`), #475 (`villa-stt`) and #476 (the last Vulkan markers).

The question: which digest-pinnable image runs stable-diffusion.cpp `sd-server` and whisper.cpp `whisper-server` on gfx1151 under ROCm 10.0 with full offload.

Measured 2026-11-28 on the gfx1151 dev box (Ryzen AI Max+ 395, Radeon 8060S, 125 GiB unified, Fedora 45, kernel 7.3.4, Podman 6.2.0). Every prototype ran as a scratch `podman run --rm` container named `proto-473-*`, with the live stack's model files mounted read-only. No villa unit, config or volume was touched, and `villa-llama` stayed resident on ROCm 10.0 throughout. The Containerfiles, the measurement scripts, the run data and four placement-log fixtures are in [`rocm-image-and-stt-artifacts/`](rocm-image-and-stt-artifacts/).

## Verdict

**Neither service has a published ROCm 10.0 image. Build one for each, on the host, on top of the inference image villa already pins.** Both builds passed on this host.

| Service | Recommendation | Placement | Output | Wall time against the pinned Vulkan image |
|---|---|---|---|---|
| `sd-server` | villa-built: stable-diffusion.cpp at `e16d26a`, the commit villa already vetted, with `-DSD_HIPBLAS=ON` for gfx1151 | `VRAM 8808.62MB, RAM 0.00MB` | 512x512 and 1024x1024 renders, correct | 8.25 s against 10.61 s at 512x512. 40.87 s against 53.26 s at 1024x1024 |
| `whisper-server` | villa-built: whisper.cpp `v1.9.6` with `-DGGML_HIP=ON` for gfx1151, plus `ffmpeg-free` | `ROCm0 total size = 1623.92 MB` | 375-word transcript, identical to the Vulkan image's | 3.09 s against 2.99 s for a 127 s clip |

The base of both images is `docker.io/kyuz0/amd-strix-halo-toolboxes:rocm-10.0@sha256:3893b3e5…fc79bb1`, the pin in `internal/inference/backend_rocm.go`. This note calls it the pinned inference image.

Three findings change the follow-up tickets:

1. **Do not build sd.cpp at upstream head.** At `3d0df00` (2026-11-28) `sd-server` loads the model on the first request and prints no `total params memory size` line. `--eager-load` no longer holds the footprint from start, and `ImageOffloadVerdict` has nothing to parse. This is true on Vulkan too, so it also blocks moving the current `image-server` pin forward. See [sd.cpp at head](#sdcpp-at-head-breaks-the-image-proof).
2. **A second ROCm process holds `gpu_busy_percent` at 100% while idle.** A scratch `llama-server` from the pinned inference image does the same, so the cause is not these builds. The busy fold of every residency proof reads 100% whether or not the GPU is working. See [the idle GPU reading](#a-second-rocm-process-holds-gpu_busy_percent-at-100-while-idle).
3. **The ROCm whisper build needs only the two device nodes.** `/dev/kfd` and `/dev/dri` are enough on this host. `keep-groups` and `seccomp=unconfined` are not needed, so `villa-stt` can keep the least privilege ADR-0030 gave it. Both nodes must be present: with `/dev/kfd` alone the process crashes and leaves a core dump.

## What is published

No image qualifies. The registry tag lists and the sd.cpp release assets were read here with `skopeo` and `gh`. The third-party rows were read by a delegate through `gh`, `skopeo` and the Docker Hub API on the same day.

| Image or artifact | Publisher | ROCm | gfx1151 | Cadence | Why not |
|---|---|---|---|---|---|
| `ghcr.io/leejet/stable-diffusion.cpp` | upstream | none | | per commit | Tags are `master-vulkan`, `master-cuda`, `master-cuda-spark`, `master-musa`, `master-sycl`. The repository has `docker/Dockerfile.rocm` (PR #2094), but the CI matrix does not build it |
| `ghcr.io/ggml-org/whisper.cpp` | upstream | none | | per commit | Tags are `main`, `main-cuda`, `main-intel`, `main-musa`, `main-vulkan`. The repository has `.devops/main-rocm.Dockerfile` (PR #3975) on ROCm 7.14, but the CI matrix does not build it |
| `docker.io/getterup/stable-diffusion-cpp:gfx1151` | unknown personal account | 7.1.0 | yes | pushed once, 2026-01-05 | No source repository, no rebuilds. Run here: see [third-party images](#third-party-images-run-here) |
| `docker.io/medvidek777/stable-diffusion.cpp-rocm` | third party | unstated | no | last push 2026-02-13 | No gfx1150 or gfx1151 tag |
| `ghcr.io/dohr-michael/whisper-strix-halo-toolboxes:rocm-fedora43-nightly` | third party | 6.4, Fedora 43 packages | yes | nightly | Its README says standalone validation is pending. Run here: see [third-party images](#third-party-images-run-here) |
| `docker.io/joshfryup/whisper-rocm` | third party | `rocm/dev-ubuntu-24.04:latest` | no | last push 2026-10-08 | Default targets stop at gfx1201 |
| sd.cpp release zip `…-Linux-Ubuntu-24.04-x86_64-rocm-10.1.0.zip` | upstream | 10.1.0 | yes | per commit | A binary, not an image, and head only. The release for `e16d26a` carries a ROCm 7.14.0 zip |
| `lemonade-sdk/stable-diffusion.cpp` release zips for ROCm 10.0.0 | Lemonade | 10.0.0 | yes | daily, with gaps | Binaries, head only. Not run here |
| `lemonade-sdk/whisper.cpp-rocm` tarballs | Lemonade | 7.12 | yes | last release v1.8.4, 2026-06-20 | The build ADR-0030 measured at 19.6x realtime |
| `docker.io/rocm/dev-ubuntu-24.04:10.0.0-full` | AMD | 10.0.0 | generic | per release | A build base, not a service image. Not needed: see below |
| kyuz0 toolboxes | kyuz0 | 10.0 | yes | daily | llama.cpp only. The image and video toolboxes are ComfyUI on PyTorch |

hal0's claims in the issue hold. Its README says "There is no GPU STT engine", and it generates images through ComfyUI in a ROCm container. No project was found that ships whisper.cpp on ROCm 10.0 for this chip.

## The villa-built image

### Why the pinned inference image is the base

The pinned inference image is a runtime image: `fedora-minimal:44` plus AMD's `amdrocm10.0-gfx1151` meta-package at `10.0.0-4`. It has `hipcc` and ROCm clang. It has no HIP, hipBLAS or rocBLAS headers, no CMake packages, no `cmake` and no host compiler. AMD's repository (`stable.repo.amd.com/rocm/core/packages/rhel10/x86_64`) is already configured in it, so the build stage is one `dnf` transaction on top: `amdrocm-core-devel10.0-gfx1151` plus `gcc-c++`, `cmake`, `ninja-build` and `git-core`. The transaction installed 58 packages and upgraded 9 Fedora packages, 431 MiB of downloads, and resolved the devel packages at `10.0.0-4`, the runtime's own build.

The runtime stage is the pinned inference image with the binaries copied in. Two properties follow.

- **The ROCm bytes are the ones `villa-llama` already runs.** Both binaries resolve `libamdhip64.so.7`, `libhipblas.so.3`, `librocblas.so.5` and `libhipblaslt.so.1` from the unmodified base, with no missing library (`linkcheck.sh`). One ROCm runtime is vetted, not three.
- **The images are thin.** The sd image adds one 223 MB layer to the 6.1 GB base. The whisper image adds 166 MB of binaries and 577 MB for `ffmpeg-free` and its dependencies, which `whisper-server --convert` needs.

`rocm/dev-ubuntu-24.04:10.0.0-full` would also work as a base. Upstream's `Dockerfile.rocm` builds on the same repository, untagged. It brings a second copy of ROCm that nothing else in the stack runs.

### The Containerfiles

Both are in the artifacts folder and build as given. The build stage is shared (`Containerfile.devel`). The service-specific parts are these:

```dockerfile
# sd-server (Containerfile.sd-rocm), SD_COMMIT defaults to e16d26a96a1bf59824d12cc26352aa36c25c2252
RUN git init -q . && git remote add origin https://github.com/leejet/stable-diffusion.cpp.git \
 && git fetch -q --depth 1 origin ${SD_COMMIT} && git checkout -q FETCH_HEAD \
 && git submodule update -q --init --depth 1 ggml thirdparty/libwebp thirdparty/libwebm
RUN cmake -S . -B build -G Ninja -DSD_HIPBLAS=ON \
      -DGPU_TARGETS=gfx1151 -DAMDGPU_TARGETS=gfx1151 -DROCM_PATH=/opt/rocm -DHIP_PLATFORM=amd \
      -DSD_SERVER_BUILD_FRONTEND=OFF -DCMAKE_BUILD_TYPE=Release \
 && cmake --build build --target sd-server sd-cli
```

```dockerfile
# whisper-server (Containerfile.whisper-rocm), WHISPER_REF=v1.9.6 (96ec4d9)
RUN cmake -S . -B build -G Ninja -DGGML_HIP=ON \
      -DGPU_TARGETS=gfx1151 -DAMDGPU_TARGETS=gfx1151 -DROCM_PATH=/opt/rocm -DHIP_PLATFORM=amd \
      -DBUILD_SHARED_LIBS=OFF -DWHISPER_BUILD_TESTS=OFF -DCMAKE_BUILD_TYPE=Release \
 && cmake --build build --target whisper-server whisper-cli
# runtime stage
RUN microdnf -y --nodocs --setopt=install_weak_deps=0 install ffmpeg-free
```

`-DSD_SERVER_BUILD_FRONTEND=OFF` leaves out sd-server's web UI, which villa does not use and which would add Node and pnpm to the build. The cutlass and frontend submodules are not fetched.

Build time on this host, with the three builds running at once on 32 threads: 33 s for the devel stage, 3 min 10 s for sd.cpp at `e16d26a`, 3 min 31 s for whisper.cpp including the `ffmpeg-free` install. These are single runs on a busy host.

### What the image pins, and what it cannot

- Pinned by the Containerfile: the base digest, the source commit or tag, the GPU target.
- Not pinned in the prototype: the `amdrocm-core-devel10.0-gfx1151` version and the Fedora toolchain versions. The implementation should name the devel NEVR that matches the runtime (`10.0.0-4` today), so a moved AMD repository fails the build instead of mixing ROCm builds.
- Not reproducible: the digest. A `dnf` build yields a different digest on every host, the same limit `villa sandbox build` documents. The digest this host produced is its effective pin and can never be a vetted pin or a signed-manifest entry.
- Host-specific: ggml builds with `GGML_NATIVE=ON` by default, so the binary targets the build host's CPU. That is correct for an image built on the host that runs it.

The build needs outbound access that `install --image` and `install --voice` do not need today: AMD's repository, the Fedora mirrors and github.com. The privacy statement ("outbound limited to image/model pulls") needs that sentence added when the first build lands.

One design question is left for #474: when the `backend-rocm-10.0` pin moves, the two images still run, because each carries its base. They stop sharing layers and ROCm bytes with `villa-llama` until they are rebuilt.

## sd-server on ROCm

Method: the unit's own argument list from `ImageServerArgs`, with `ROCm0` as the device token (`sd-server --list-devices` prints `ROCm0	AMD Radeon 8060S Graphics`), Z-Image-Turbo Q8_0, and the ROCm backend's device access and environment. The drive is the image proof's request body: the fixed prompt, seed 42, 8 steps, cfg 1. Four servers were resident at once and received requests in alternating rounds (`sd-up.sh`, `sd-gen.sh`), after one warm-up round each.

| Side | Image | sd.cpp | 512x512, 5 runs | 1024x1024, 3 runs |
|---|---|---|---|---|
| Vulkan, villa's pin | `ghcr.io/leejet/…@sha256:367ccc4e…` | `e16d26a` | 10.61 s (10.44 to 10.84) | 53.26 s (51.89 to 53.41) |
| **ROCm 10.0, villa-built** | built here | `e16d26a` | **8.25 s (8.17 to 8.45)** | **40.87 s (39.41 to 42.00)** |
| Vulkan, upstream head | `ghcr.io/leejet/…@sha256:971065c8…` | `3d0df00` | 7.46 s (7.43 to 7.91) | 38.58 s (38.04 to 38.83) |
| ROCm 10.0, upstream head | built here | `3d0df00` | 6.20 s (6.16 to 6.25) | 27.36 s (27.21 to 27.61) |

Figures are the median and range of wall time per request. At the same source commit ROCm takes 22% less time than Vulkan at 512x512 and 23% less at 1024x1024, and each gap is several times the spread.

- **Placement.** The villa-built server at `e16d26a` printed, before `listening on`:
  `total params memory size = 8808.62MB (VRAM 8808.62MB, RAM 0.00MB): text_encoders 2375.91MB(VRAM), diffusion_model 6272.71MB(VRAM), vae 160.00MB(VRAM)`.
  The line is byte-identical to the Vulkan image's, so `parsePlacementLine` reads it unchanged. `mem_info_gtt_used` rose 9,398,505,472 B at ready, against 9,290,117,120 B for the Vulkan image.
- **The device line** is `ggml_cuda_init: found 1 ROCm devices (Total VRAM: 126976 MiB):` followed by `Device 0: AMD Radeon 8060S Graphics, gfx1151 (0x1151), VMM: no, Wave Size: 32, VRAM: 126976 MiB`. These are the ROCm backend's existing markers.
- **Errors and output.** All 42 requests answered 200 with a PNG of the requested size. Four renders were opened and show a red bicycle against a blue wall, three from the villa-built ROCm servers and one from the pinned Vulkan image. No error or fault line appeared in any server log.
- **No device.** Without `/dev/kfd` and `/dev/dri` the server exits 1 with `[E] backend config failed: backend 'ROCm0' was not found`. The explicit placement pair leaves no CPU fallback, so the unit fails to start instead of serving from RAM.
- **Limiter.** Not profiled. `gpu_busy_percent` read 100% during every request, but that reading is not evidence on this host (finding 2). One `ps` sample during a generation showed `sd-server` at about half a core.

Not measured: the reservation row. Peak GTT during a 1024x1024 request was 774 MiB above the resting value for ROCm and 777 MiB for Vulkan, but the counter is host-wide and three other servers were resident. #474 must re-measure the peak on a quiet GPU before it writes `compute_bytes`.

### sd.cpp at head breaks the image proof

At `3d0df00` the same argument list starts a server that answers `/sdapi/v1/options` in 2 s with nothing resident: GTT does not move, and the log goes from the device line to `listening on`. The first `txt2img` then loads the three files and takes 38 to 42 s. `--eager-load` now means "at model-load time", and model-load time is the first request. `--diffusion-fa` is deprecated in favour of `--flash-attn off,diffusion=on`.

The `total params memory size` line is gone at the default log level. With `--log-level verbose` the placement is printed per component, in a new grammar:

```
[V] model manager prepared params backend buffers (6272.77 MB, 453 tensors, 7 blocks, VRAM) on ROCm0
```

Both ADR-0032 premises fail at head on either backend: the reservation is not held from start, and the placement line is not in the journal before the proof's first request. `villa update image` to a newer `master-vulkan` digest would read WARN and reject, which is the safe outcome, and it means the `image-server` pin cannot move.

So #474 should build `e16d26a`. That keeps the argument list, the placement grammar and the measured preset, and changes only the backend. Head is 25% faster again on ROCm (6.20 s against 8.25 s). Reaching it needs a redesigned proof and its own ticket.

## whisper-server on ROCm

Method: the unit's own argument list from `buildSttExec`, `ggml-large-v3-turbo.bin`, and a multipart POST to `/v1/audio/transcriptions` shaped like the voice proof's. Three servers were resident and received requests in alternating rounds (`whisper-up.sh`, `whisper-gen.sh`), after one warm-up round. The clip is whisper.cpp's own `gb0.ogg` sample, 127.4 s of real speech, so every request also runs the `--convert` path.

| Side | Image | whisper.cpp | 127.4 s clip, 5 runs | Realtime factor | 11 s webm clip, 5 runs |
|---|---|---|---|---|---|
| Vulkan, villa's pin | `ghcr.io/ggml-org/…@sha256:8bbf6a98…` | main, 2026-10-08 | 2.99 s (2.92 to 3.02) | 42.6x | 0.36 s |
| Vulkan, newer | `ghcr.io/ggml-org/…@sha256:b6c1443b…` | main, 2026-11-26 | 3.15 s (3.09 to 3.22) | 40.4x | 0.39 s |
| **ROCm 10.0, villa-built** | built here | `v1.9.6` | **3.09 s (3.02 to 3.10)** | **41.2x** | 0.41 s |

ROCm is 0.10 s slower than the pinned Vulkan image on a 127 s clip, and the two ranges touch. Treat the backends as level. ADR-0030 measured ROCm 7.12 at 19.6x against Vulkan's 28.4x, so the gap that kept speech-to-text on Vulkan is closed on ROCm 10.0.

- **Placement.** `ggml_cuda_init: found 1 ROCm devices`, then `whisper_model_load:        ROCm0 total size =  1623.92 MB` and `whisper_backend_init_gpu: using ROCm0 backend`. This is the grammar `whisperModelLoadLine` already reads, with `ROCm0` as the device token. GTT rose 2,023,882,752 B at ready, against 1,890,127,872 B for the Vulkan image.
- **Output.** All 18 server transcripts of the real clip have 375 words. The ROCm text is byte-identical to the pinned Vulkan image's. The newer Vulkan build differs at two sentence breaks ("endure, and" against "endure. And"), which is a version difference.
- **The CPU fallback exists and is silent.** With no device the same image prints `ggml_cuda_init: failed to initialize ROCm: no ROCm-capable device is detected`, then `whisper_model_load:          CPU total size =  1623.92 MB`, and answers ready. ADR-0037's check is still needed. The fixture is `fixtures/whisper-rocm-cpu-fallback.log`.
- **Device access.** `whisper-cli` loaded on `ROCm0` and transcribed with `/dev/kfd` and `/dev/dri` alone: no `keep-groups`, no `seccomp=unconfined`, and no `HSA_OVERRIDE_GFX_VERSION` or `ROCBLAS_USE_HIPBLASLT`. On this host both nodes are mode 0666 (`runs/stt-access-probe.txt`).
- **`/dev/kfd` without `/dev/dri` crashes, it does not error.** `whisper-cli` died with SIGSEGV (exit 139) in a `libhsa-runtime64` worker thread on both runs, and each run left a 12 MB core dump on the host. A unit rendered with a partial device set would crash-loop under `Restart=on-failure` and write a core dump per start, so #475 needs a render test that the two devices always appear together. `access-probe.sh` no longer runs this variant.
- **CPU cost.** During a request the ROCm server used 3.37 CPU-seconds in 3.08 s of wall time, and the Vulkan server 1.34 in 2.94 s. The HIP runtime keeps one core busy while it waits on the GPU.
- **Limiter.** The GPU, by elimination: the Vulkan server uses under half a core, and its request ran at about 80% `gpu_busy_percent` with no ROCm scratch server resident.

A synthetic clip, the 11 s JFK sample repeated ten times, was dropped as a correctness check. The pinned Vulkan image returned 11 repetitions on all 6 runs, the two newer builds returned 10.

## A second ROCm process holds `gpu_busy_percent` at 100% while idle

With `villa-llama` resident and idle, `gpu_busy_percent` reads 2 to 7%. Once a second ROCm process has run any GPU work, it reads 100% for as long as that process lives (`idle-sample.sh`, `runs/idle-gpu.txt`):

| State | `gpu_busy_percent` |
|---|---|
| `villa-llama` alone | 2 to 7% |
| ROCm whisper-server loaded, before its first request | 7% (1 to 31) |
| ROCm whisper-server idle, after one request | 99% (92 to 100), and still 100% about 18 minutes later |
| ROCm sd-server eager-loaded and idle, process at 0% CPU | 100% |
| Control: scratch `llama-server` from the pinned inference image, idle after one completion | 100% |
| The scratch process stopped | back to 3 to 7% within 6 s |

The control rules out the sd.cpp and whisper.cpp builds. What it does not show is whether two ROCm processes are required, because `villa-llama` could not be stopped.

- **Other work is not slowed.** The Vulkan whisper server transcribed the 127 s clip in 2.93 s alone and 2.88 s beside an idle ROCm whisper server reading 98%.
- **Idle power rises.** Two alternating pairs read 50.9 and 62.3 W with the idle ROCm whisper server present, and 41.8 and 43.3 W without it. The sensor covers the whole APU and the host was not quiet, so read this as "about 10 to 20 W", not as a figure.
- **The busy fold stops meaning anything.** ADR-0032 calls `gpu_busy_percent` sampled during the drive one of the image proof's two load-bearing signals. Beside any second ROCm process it reads 100% at rest. A host with a ROCm resident slot may already be in this state.

The cause is not found: the kernel's KFD scheduling, the ROCm 10.0 runtime and the sensor are all candidates. The finding needs its own issue before #474 or #475 calls a proof proven on ROCm.

## Third-party images, run here

The two third-party images that name gfx1151 were pulled by digest and run once each through the CLI, with `--network none`, because neither is a publisher villa has reason to trust (`sd-cli-once.sh`, `whisper-cli-once.sh`). Each figure is one run with the model load included.

| Image | Inside | Placement | Result |
|---|---|---|---|
| `docker.io/getterup/stable-diffusion-cpp@sha256:3987b5c7…` | 18.6 GB, Ubuntu 24.04, ROCm 7.1.0, sd.cpp `c5602a6`, a Python web UI as the entrypoint | none printed | SIGSEGV 2 s in, after `Using flash attention in the diffusion model`. It left a 34 MB core dump and was not retried |
| `ghcr.io/dohr-michael/whisper-strix-halo-toolboxes@sha256:59aa4de9…` | 8.97 GB, Fedora 43, Fedora's ROCm 6.4 packages, `ffmpeg` present | `ROCm0 total size = 1623.92 MB` | The 127 s clip transcribed. whisper.cpp's own `total time` was 3.98 s, against 3.38 s for the villa-built image and 3.84 s for the pinned Vulkan image |

The same CLI run rendered 512x512 in 10.5 s on the villa-built sd image and 13.4 s on the pinned Vulkan image.

The sd image is ruled out: it crashes, its sd.cpp predates the `--backend`, `--params-backend` and `--eager-load` flags villa renders, and nothing rebuilds it. The whisper image works and is the nearest thing to a published option. It is ruled out by ADR-0048 itself, because it runs ROCm 6.4 from Fedora's packages, a second GPU runtime beside the ROCm 10.0 one villa vets.

## What #474, #475 and #476 can take from this

- **#474.** Build `Containerfile.sd-rocm` at `e16d26a`. `ImageServerArgs` changes only its device token, read from the ROCm backend's `ResidencyProof()`. `ImageOffloadVerdict` keeps its placement parse and takes the ROCm markers, which have no software-renderer reject. Fixtures: `fixtures/sd-rocm-pass.log` and `fixtures/sd-rocm-no-device.log`. The entrypoint is `/usr/local/bin/sd-server`.
- **#475.** Build `Containerfile.whisper-rocm` at `v1.9.6`. `WhisperOffloadVerdict` keeps `scrapeBufferResidency` and takes `ROCm0`. Fixtures: `fixtures/whisper-rocm-pass.log` and `fixtures/whisper-rocm-cpu-fallback.log`. Render `/dev/kfd` and `/dev/dri` only, and prove that set on the installed unit.
- **#476.** Nothing found here blocks it once both moves land.
- **Both.** Follow the `villa sandbox build` shape: an embedded build context, `podman build`, the digest recorded as the effective pin. Decide how the busy fold is replaced before either proof is called proven on ROCm.

## Not proven

- Neither service ran as an installed unit. The journald-prefixed log shapes, the `villa-closed` network, the in-network probe and the proofs' real folds are untested.
- No render from Open WebUI and no spoken round trip. `villa-tts` was not running.
- The Z-Image-Turbo Q4_K entry was not run.
- The reservation rows were not re-measured.
- No run was longer than 20 minutes. whisper.cpp issue #3576 reports a crash within a day on ROCm 7 on this chip.
- `sd-server` was run with the full ROCm access set only. Whether it needs `keep-groups` or `seccomp=unconfined` is unmeasured.
- The build was run once, on one host, on Fedora 45. A Fedora 44 host and a host with 0660 device nodes are untested.
- Upstream's two in-tree ROCm Dockerfiles and the Lemonade and upstream release zips were not built or run. None targets ROCm 10.0 at the commit villa needs.
- Load times are not compared. The page cache was cold for the first Vulkan start and warm for the ROCm starts.

## Reproduce

```bash
cd docs/research/rocm-image-and-stt-artifacts
podman build -t localhost/proto-473-rocm10-devel:latest -f Containerfile.devel .
podman build -t localhost/proto-473-sd-rocm:e16d26a -f Containerfile.sd-rocm .
podman build -t localhost/proto-473-whisper-rocm:latest -f Containerfile.whisper-rocm .
mkdir -p ~/.cache/villa-proto-473/{logs,out,tmp}
bash sd-up.sh rocm 18474 localhost/proto-473-sd-rocm:e16d26a rocm ROCm0 /usr/local/bin/sd-server
bash sd-gen.sh 512 5 rocm:18474
python3 -I stats.py ~/.cache/villa-proto-473/logs/sd-gen-512.tsv
bash down.sh proto-473-sd-rocm
```

`whisper-up.sh` and `whisper-gen.sh` take the same shape. The scripts read the model files from `~/.local/share/villa/models` (`VILLA_MODELS` overrides it) and write under `~/.cache/villa-proto-473` (`PROTO_ROOT`). `/tmp` is a RAM tmpfs that shares memory with the GPU on this host, so nothing is written there.

## Sources

- [stable-diffusion.cpp build guide](https://github.com/leejet/stable-diffusion.cpp/blob/master/docs/build.md), the HIPBLAS section, and [`docker/Dockerfile.rocm`](https://github.com/leejet/stable-diffusion.cpp/blob/3d0df004429e5fe2f3bd0005873721ece7c0a3ea/docker/Dockerfile.rocm).
- [whisper.cpp `.devops/main-rocm.Dockerfile`](https://github.com/ggml-org/whisper.cpp/blob/v1.9.6/.devops/main-rocm.Dockerfile) at `v1.9.6`.
- [kyuz0's `Dockerfile.rocm-10.0`](https://github.com/kyuz0/amd-strix-halo-toolboxes/blob/main/toolboxes/Dockerfile.rocm-10.0), which shows the base is a runtime image and names AMD's repository.
- [hal0](https://github.com/Hal0ai/hal0), [dohr-michael/whisper-strix-halo-toolboxes](https://github.com/dohr-michael/whisper-strix-halo-toolboxes), [lemonade-sdk/stable-diffusion.cpp](https://github.com/lemonade-sdk/stable-diffusion.cpp), [lemonade-sdk/whisper.cpp-rocm](https://github.com/lemonade-sdk/whisper.cpp-rocm).
- ADR-0030, ADR-0032, ADR-0037, ADR-0046 and ADR-0048 in `docs/adr/`.
