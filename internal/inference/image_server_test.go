package inference

import (
	"slices"
	"strings"
	"testing"
)

// TestVulkanGPUAccessIsTheDRINodeAndKeepGroups pins the device access villa-image
// and villa-stt read from the seam: the DRI node and the keep-groups detail that
// makes renderD128 openable rootless, and nothing else (#343 measured the security
// option unnecessary). No chat unit reads it since ADR-0048.
func TestVulkanGPUAccessIsTheDRINodeAndKeepGroups(t *testing.T) {
	gpu := VulkanGPUAccess()
	if !slices.Equal(gpu.Devices, []string{"/dev/dri"}) || !slices.Equal(gpu.Groups, []string{"keep-groups"}) || len(gpu.SecurityOpts) != 0 {
		t.Errorf("GPUAccess = %+v, want /dev/dri, keep-groups and no security option", gpu)
	}
}

// TestImageServerArgsPlaceExplicitlyOnTheDevice is the Exec builder's invariant:
// every image run names the Vulkan device token for BOTH --backend and
// --params-backend (explicit placement disables sd-server's auto-fit, which would
// otherwise place params on the CPU by free memory), eager-loads so the footprint
// is held from start, tiles the VAE, and never asks for a CPU offload.
func TestImageServerArgsPlaceExplicitlyOnTheDevice(t *testing.T) {
	args := ImageServerArgs(ImageRunSpec{
		DiffusionFile: "z_image_turbo-Q8_0.gguf", TextEncoderFile: "Qwen3-4B-Instruct-2507-Q4_K_M.gguf", VAEFile: "z-image-turbo-ae.safetensors",
		Steps: 8, CfgScale: 1, Width: 1024, Height: 1024, Port: 1234,
	})
	got := strings.Join(args, " ")
	want := "--listen-ip 0.0.0.0 --listen-port 1234 --diffusion-model /models/z_image_turbo-Q8_0.gguf --llm /models/Qwen3-4B-Instruct-2507-Q4_K_M.gguf --vae /models/z-image-turbo-ae.safetensors --backend Vulkan0 --params-backend Vulkan0 --eager-load --vae-tiling --diffusion-fa --cfg-scale 1 --steps 8 -W 1024 -H 1024"
	if got != want {
		t.Errorf("ImageServerArgs =\n %s\nwant\n %s", got, want)
	}
	token := VulkanMarkers().DeviceToken
	for _, flag := range []string{"--backend", "--params-backend"} {
		i := slices.Index(args, flag)
		if i < 0 || i+1 >= len(args) || args[i+1] != token {
			t.Errorf("%s is not followed by the Vulkan device token %q", flag, token)
		}
	}
	for _, forbidden := range []string{"--offload-to-cpu", "--auto-fit"} {
		if slices.Contains(args, forbidden) {
			t.Errorf("args carry %s; placement is explicit and never a CPU offload", forbidden)
		}
	}
}
