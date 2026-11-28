package inference

import (
	"fmt"
	"path/filepath"
)

// backend_rocm.go is the inference backend seam: it is the ONLY file allowed to know
// the llama-server container image, the /dev/kfd + /dev/dri device passthrough, the
// render group, and the ordered HSA/HIPBLASLT env. The grep gate (seam_test.go) keeps
// these imperative ROCm literals out of every caller, and the positive
// TestROCmMarkerPresence asserts the ROCm0/HSA/kfd markers stay HERE. The llama-server
// flags it shares with no other unit any more live in llama_server.go.

// rocmImage100 is kyuz0's digest-pinned Strix-Halo ROCm 10.0 channel (ADR-0022), the
// one GPU runtime villa ships (ADR-0048). The channel is rebuilt daily on llama.cpp
// master; this digest is build 11430, the first pinned build with the qwen4exp
// architecture. Resolved with skopeo and run on the dev box 2026-10-05 (#296, #297).
// Pin the digest, never the tag (Pitfall 12 / T-6-04: kyuz0 rebuilds the tag), and
// never the ROCm nightlies tag, which carries the 64 GB allocation-cap bug
// (rocm-policy.json imageDeny).
const rocmImage100 = "docker.io/kyuz0/amd-strix-halo-toolboxes:rocm-10.0@sha256:3893b3e5474b7aaf0c4fab5632527f5fb4eef5c4a9f7e8eed8045fd20fc79bb1"

// rocmGPUAccess is the ROCm chat unit's device access as one value: the devices,
// group, security option and ordered env ContainerArgs below emits.
// TestROCmGPUAccessIsWhatTheChatUnitRenders holds the two together. villa-image and
// villa-stt take its device pair alone (ImageGPUAccess, STTGPUAccess).
var rocmGPUAccess = GPUAccess{
	Devices:      []string{"/dev/kfd", "/dev/dri"},
	Groups:       []string{"keep-groups"},
	SecurityOpts: []string{"seccomp=unconfined"},
	Env:          []string{"HSA_OVERRIDE_GFX_VERSION=11.5.1", "ROCBLAS_USE_HIPBLASLT=1"},
}

// ROCmGPUAccess returns the ROCm device access, copied so a caller cannot append
// to the seam's own slices.
func ROCmGPUAccess() GPUAccess { return rocmGPUAccess.clone() }

// backendROCm is the ROCm (HIP) Backend implementation. Its only state is the name it
// reports: "rocm" for the default spelling, "rocm-10.0" for the explicit one. Both
// render the same image; it is selected through BackendFor, so it needs no exported
// constructor.
type backendROCm struct {
	name string
}

// Compile-time assertion that backendROCm satisfies Backend (incl. ResidencyProof).
var _ Backend = backendROCm{}

// Name identifies the selected backend for provenance/--json ("rocm" or "rocm-10.0").
func (b backendROCm) Name() string { return b.name }

// Image returns the digest-pinned ROCm 10.0 container image.
func (b backendROCm) Image() string { return rocmImage100 }

// ContainerArgs renders the full `podman run` argument slice for one ROCm run: the
// /dev/dri device, the keep-groups rootless detail, the seccomp minimum, the loopback
// host publish, the read-only model bind, the mandatory llama-server flags, and:
//
//   - "--device", "/dev/kfd"   — the AMD KFD compute device the HIP runtime opens
//     (in addition to the /dev/dri render node).
//   - ordered env "HSA_OVERRIDE_GFX_VERSION=11.5.1" THEN "ROCBLAS_USE_HIPBLASLT=1"
//     the gfx1151 HSA override (required for ROCm to target RDNA 3.5) and the hipBLASLt
//     opt-in (the long-context throughput win). Order is preserved deliberately.
//
// The model name is the catalog-resolved file joined onto the container models dir;
// it is passed as a fixed exec arg, never interpolated into a shell string.
func (b backendROCm) ContainerArgs(spec RunSpec) []string {
	hostPublish := fmt.Sprintf("%s:%d:%d", hostPublishAddr, serverPort, serverPort)
	modelBind := fmt.Sprintf("%s:%s:ro,z", spec.ModelsDir, containerModelsDir)
	containerModelPath := filepath.Join(containerModelsDir, spec.ModelFile)

	args := []string{
		"run", "--rm",
		"--name", spec.ContainerName,
		"--device", "/dev/kfd",
		"--device", "/dev/dri",
		// keep-groups ONLY: it propagates the rootless user's supplementary groups
		// (render/video) into the container, which is what grants /dev/kfd + /dev/dri
		// access. podman REFUSES "--group-add keep-groups" combined with any other
		// "--group-add" (exit 125: "the '--group-add keep-groups' option is not allowed
		// with any other --group-add options"). A redundant "--group-add render" here
		// was an on-hardware blocker (Phase 08 UAT CR-G1) — the render GID already
		// arrives via keep-groups, so do NOT re-add it.
		"--group-add", "keep-groups",
		"--security-opt", "seccomp=unconfined",
		"--env", "HSA_OVERRIDE_GFX_VERSION=11.5.1",
		"--env", "ROCBLAS_USE_HIPBLASLT=1",
		"-p", hostPublish,
		"-v", modelBind,
	}
	args = appendSecretEnvFileArgs(args, spec.SecretEnvFile)
	args = append(args,
		b.Image(),
		"llama-server",
		"-m", containerModelPath,
		"-c", fmt.Sprintf("%d", spec.ContextLen),
		"--host", "0.0.0.0", // container-internal only; host side is loopback (above)
		"--port", fmt.Sprintf("%d", serverPort),
	)
	args = append(args, llamaServerFlags()...)
	// Tools false + CodingMode nil ⇒ byte-identical off path.
	args = appendToolsArgs(args, spec)
	args = appendSpeculationArgs(args, spec.Speculation, b.ResidencyProof().DeviceToken)
	args = appendProjectorArgs(args, spec.Projector)
	args = appendCtxCheckpointsArgs(args, spec.SlidingWindow)
	return args
}

// ResidencyProof returns the ROCm log/journal markers the offload-assert keys on.
// The parameterized scrapes
// (offload.go, running_offload.go) consume these without re-rolling the offload math:
//   - DeviceToken "ROCm0" — the load_tensors buffer-line device token (per Pitfall 2
//     it must NOT match "ROCm_Host"; the strings.Contains match stays exact enough).
//   - DeviceLabel "- ROCm" — the device_info enumeration prefix.
//   - StartLogDevicePrefix "ggml_cuda_init:" — HIP reuses the cuda-init prefix in the
//     ggml HIP backend (A2, MEDIUM confidence — the kyuz0 ROCm builds emit it).
//   - FaultString "Memory access fault by GPU node" — the HIP/KFD abort marker that
//     VOIDS residency before any buffer-line PASS (Pitfall 4).
//   - RejectSoftwareRenderer false — ROCm has no software-renderer (llvmpipe) ICD
//     analog, so the start-time scrape's software-renderer reject is skipped.
func (b backendROCm) ResidencyProof() ResidencyMarkers {
	return ResidencyMarkers{
		DeviceToken:            "ROCm0",
		DeviceLabel:            "- ROCm",
		StartLogDevicePrefix:   "ggml_cuda_init:",
		FaultString:            "Memory access fault by GPU node",
		RejectSoftwareRenderer: false,
	}
}
