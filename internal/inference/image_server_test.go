package inference

import (
	"slices"
	"strings"
	"testing"
)

// TestVulkanGPUAccessIsWhatTheChatUnitRenders: the Vulkan device access is
// byte-for-byte the pair the Vulkan chat unit's ContainerArgs emits, the DRI node
// and the keep-groups detail that makes renderD128 openable rootless.
func TestVulkanGPUAccessIsWhatTheChatUnitRenders(t *testing.T) {
	gpu := VulkanGPUAccess()
	args := VulkanBackend().ContainerArgs(RunSpec{ContainerName: "x", ModelFile: "m.gguf", ModelsDir: "/m", ContextLen: 8})
	if !containsRun(args, gpu.deviceArgs()) {
		t.Errorf("the Vulkan chat unit's args do not carry %v", gpu.deviceArgs())
	}
	if len(gpu.Devices) != 1 || len(gpu.Groups) != 1 || len(gpu.SecurityOpts) != 0 || len(gpu.Env) != 0 {
		t.Errorf("GPUAccess = %+v, want one device and one group", gpu)
	}
}

// TestROCmGPUAccessIsWhatTheChatUnitRenders: villa-image runs under exactly the
// access the ROCm chat unit was proven with: /dev/kfd and /dev/dri together,
// keep-groups, seccomp=unconfined and the ordered HSA/hipBLASLt env, as one
// contiguous run of the chat unit's argv.
func TestROCmGPUAccessIsWhatTheChatUnitRenders(t *testing.T) {
	b, err := BackendFor("rocm")
	if err != nil {
		t.Fatal(err)
	}
	args := b.ContainerArgs(RunSpec{ContainerName: "x", ModelFile: "m.gguf", ModelsDir: "/m", ContextLen: 8})
	gpu := ROCmGPUAccess()
	if !containsRun(args, gpu.deviceArgs()) {
		t.Errorf("the ROCm chat unit's args do not carry %v as one run", gpu.deviceArgs())
	}
	if !slices.Equal(gpu.Devices, []string{"/dev/kfd", "/dev/dri"}) {
		t.Errorf("ROCm devices = %v, want /dev/kfd and /dev/dri together", gpu.Devices)
	}
}

// TestGPUAccessIsCopied: a caller appending to the access it got cannot widen the
// seam's own set.
func TestGPUAccessIsCopied(t *testing.T) {
	g := ROCmGPUAccess()
	g.Devices[0] = "/dev/null"
	_ = append(g.Env, "X=1")
	if ROCmGPUAccess().Devices[0] != "/dev/kfd" {
		t.Error("mutating a returned GPUAccess changed the seam's ROCm set")
	}
}

// TestImageRunsOnROCm: villa-image's residency markers are the ROCm backend's
// (ADR-0048, #474), so the Exec's device token and the proof's fold name one
// runtime.
func TestImageRunsOnROCm(t *testing.T) {
	b, err := BackendFor("rocm")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ImageResidencyMarkers(), b.ResidencyProof(); got != want {
		t.Errorf("image markers = %+v, want the ROCm backend's %+v", got, want)
	}
}

// TestImageGPUAccessIsTheDevicePairAlone: villa-image gets /dev/kfd and /dev/dri,
// always together, and nothing else: no group, no env and no security option.
// Measured on the dev host (2026-11-28): sd-server placed every param on ROCm0 and
// rendered under podman's default seccomp profile with the two devices alone, so
// the unit keeps the least privilege #343 gave it. kfd without dri crashes the HIP
// runtime instead of failing (#475), so the pair is one value.
func TestImageGPUAccessIsTheDevicePairAlone(t *testing.T) {
	g := ImageGPUAccess()
	if !slices.Equal(g.Devices, ROCmGPUAccess().Devices) || !slices.Equal(g.Devices, []string{"/dev/kfd", "/dev/dri"}) {
		t.Errorf("image devices = %v, want the ROCm pair /dev/kfd and /dev/dri", g.Devices)
	}
	if len(g.SecurityOpts) != 0 || len(g.Groups) != 0 || len(g.Env) != 0 {
		t.Errorf("image GPU access = %+v, want no security option, group or env", g)
	}
}

// TestImageServerArgsPlaceExplicitlyOnTheDevice is the Exec builder's invariant:
// every image run names the ROCm device token for BOTH --backend and
// --params-backend (explicit placement disables sd-server's auto-fit, which would
// otherwise place params on the CPU by free memory), eager-loads so the footprint
// is held from start, tiles the VAE, and never asks for a CPU offload.
func TestImageServerArgsPlaceExplicitlyOnTheDevice(t *testing.T) {
	args := ImageServerArgs(ImageRunSpec{
		DiffusionFile: "z_image_turbo-Q8_0.gguf", TextEncoderFile: "Qwen3-4B-Instruct-2507-Q4_K_M.gguf", VAEFile: "z-image-turbo-ae.safetensors",
		Steps: 8, CfgScale: 1, Width: 1024, Height: 1024, Port: 1234,
	})
	got := strings.Join(args, " ")
	want := "--listen-ip 0.0.0.0 --listen-port 1234 --diffusion-model /models/z_image_turbo-Q8_0.gguf --llm /models/Qwen3-4B-Instruct-2507-Q4_K_M.gguf --vae /models/z-image-turbo-ae.safetensors --backend ROCm0 --params-backend ROCm0 --eager-load --vae-tiling --diffusion-fa --cfg-scale 1 --steps 8 -W 1024 -H 1024"
	if got != want {
		t.Errorf("ImageServerArgs =\n %s\nwant\n %s", got, want)
	}
	token := ImageResidencyMarkers().DeviceToken
	for _, flag := range []string{"--backend", "--params-backend"} {
		i := slices.Index(args, flag)
		if i < 0 || i+1 >= len(args) || args[i+1] != token {
			t.Errorf("%s is not followed by the image device token %q", flag, token)
		}
	}
	for _, forbidden := range []string{"--offload-to-cpu", "--auto-fit"} {
		if slices.Contains(args, forbidden) {
			t.Errorf("args carry %s; placement is explicit and never a CPU offload", forbidden)
		}
	}
}

// containsRun reports whether want appears in args as one contiguous run.
func containsRun(args, want []string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		if slices.Equal(args[i:i+len(want)], want) {
			return true
		}
	}
	return len(want) == 0
}
