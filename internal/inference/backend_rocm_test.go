package inference

import (
	"regexp"
	"strings"
	"testing"
)

// backend_rocm_test.go covers the ROCm backend (backend_rocm.go) and the BackendFor
// resolver (backend.go): the kfd+dri/render/ordered-env ContainerArgs, the
// digest-pinned rocm-10.0 image (T-6-04), and the fail-closed resolver (T-6-03). These are Contains-style guards, NOT a byte-golden — the rendered-unit
// byte-golden is Phase 7.

// TestROCmContainerArgs asserts the ROCm ContainerArgs carry both devices, keep-groups (the render GID arrives via keep-groups — NOT a
// second --group-add, which podman rejects; CR-G1), the ordered HSA/HIPBLASLT env,
// and the shared mandatory llama-server flags.
func TestROCmContainerArgs(t *testing.T) {
	b, err := BackendFor("rocm")
	if err != nil {
		t.Fatalf("BackendFor(rocm): unexpected error %v", err)
	}
	args := b.ContainerArgs(RunSpec{
		ContainerName: "c", ModelFile: "m.gguf", ModelsDir: "/d", ContextLen: 8192,
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--device /dev/kfd",
		"--device /dev/dri",
		"--group-add keep-groups",
		"HSA_OVERRIDE_GFX_VERSION=11.5.1",
		"ROCBLAS_USE_HIPBLASLT=1",
		"-ngl 999",
		"-fa 1",
		"--load-mode", "none",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("ROCm ContainerArgs missing %q in: %s", want, joined)
		}
	}

	// The HSA override must precede the hipBLASLt opt-in (ordered env).
	hsaIdx := strings.Index(joined, "HSA_OVERRIDE_GFX_VERSION=11.5.1")
	hipIdx := strings.Index(joined, "ROCBLAS_USE_HIPBLASLT=1")
	if hsaIdx < 0 || hipIdx < 0 || hsaIdx > hipIdx {
		t.Errorf("ROCm env order wrong: HSA at %d, HIPBLASLT at %d (HSA must come first)", hsaIdx, hipIdx)
	}
}

// TestROCmImageDigestPinned asserts the ROCm image is digest-pinned: an `@sha256:`
// prefix followed by a 64-hex-char digest (T-6-04 supply-chain pin). Passes now
// the digest is the resolved real one, no placeholder.
func TestROCmImageDigestPinned(t *testing.T) {
	b, err := BackendFor("rocm")
	if err != nil {
		t.Fatalf("BackendFor(rocm): unexpected error %v", err)
	}
	img := b.Image()
	if !strings.Contains(img, "@sha256:") {
		t.Fatalf("ROCm image not digest-pinned (no @sha256:): %s", img)
	}
	digestRe := regexp.MustCompile(`@sha256:[0-9a-f]{64}\b`)
	if !digestRe.MatchString(img) {
		t.Fatalf("ROCm image digest is not a 64-hex sha256 pin: %s", img)
	}
}

// TestBackendFor asserts the resolver maps "", "rocm" and "rocm-10.0" to the ROCm
// 10.0 image (ADR-0048), and FAILS CLOSED on every other value, the names ADR-0048
// removed included: a nil Backend + a non-nil error naming the bad value and the
// valid one, NEVER a silent fallback (T-6-03). A removed name never reaches it from
// a config: config.LoadVilla reads it as "rocm".
func TestBackendFor(t *testing.T) {
	digestRe := regexp.MustCompile(`@sha256:[0-9a-f]{64}\b`)
	for name, wantName := range map[string]string{"": "rocm", "rocm": "rocm", "rocm-10.0": "rocm-10.0"} {
		t.Run("resolves "+name, func(t *testing.T) {
			b, err := BackendFor(name)
			if err != nil {
				t.Fatalf("BackendFor(%q): unexpected error %v", name, err)
			}
			if b.Name() != wantName {
				t.Errorf("BackendFor(%q).Name() = %q, want %q", name, b.Name(), wantName)
			}
			if !strings.Contains(b.Image(), "rocm-10.0@sha256:5fcbd4a8") || !digestRe.MatchString(b.Image()) {
				t.Errorf("BackendFor(%q).Image() = %q, want the digest-pinned rocm-10.0 image", name, b.Image())
			}
		})
	}

	for _, name := range []string{"cuda", "rocm-7.2.4", "rocm-6.4.4", "rocm-6.4.4-rocwmma", "vulkan"} { // ADR-0048 removed names
		t.Run("fails closed on "+name, func(t *testing.T) {
			b, err := BackendFor(name)
			if err == nil || b != nil {
				t.Fatalf("BackendFor(%q) = %v, %v; want a nil Backend and an error", name, b, err)
			}
			if !strings.Contains(err.Error(), `"`+name+`"`) || !strings.Contains(err.Error(), `"rocm"`) {
				t.Errorf("BackendFor(%q) error %q should name the bad value and rocm", name, err.Error())
			}
		})
	}
}

// TestLoadFlagIsLoadModeNone guards the resident-weights spelling: build 11430
// rejects --no-mmap outright ("invalid argument", checked on the dev host on
// 2026-10-05), so both names render --load-mode none.
func TestLoadFlagIsLoadModeNone(t *testing.T) {
	for _, name := range []string{"rocm", "rocm-10.0"} {
		b, err := BackendFor(name)
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(b.ContainerArgs(RunSpec{
			ContainerName: "c", ModelFile: "m.gguf", ModelsDir: "/d", ContextLen: 8192,
		}), " ")
		if !strings.Contains(joined, "-fa 1 --load-mode none -lv 4") || strings.Contains(joined, "--no-mmap") {
			t.Errorf("%s: want --load-mode none and no --no-mmap: %s", name, joined)
		}
	}
}
