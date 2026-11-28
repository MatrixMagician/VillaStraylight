package inference

import (
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/detect"
)

// The two captured fixtures are the villa-built ROCm 10.0 sd-server at e16d26a on
// gfx1151 (docs/research/rocm-image-and-stt.md, 2026-11-28), run with the unit's
// argument list: testdata/sd-rocm-pass.log with the full ROCm device access, and
// testdata/sd-rocm-no-device.log with neither /dev/kfd nor /dev/dri. They are
// podman's log, so asJournal adds the journald prefix ResidencyJournal hands the
// fold. The RAM-placed and fault variants are built from the same grammar.
const (
	sdPlacementQ8         = "[I] total params memory size = 8808.62MB (VRAM 8808.62MB, RAM 0.00MB): text_encoders 2375.91MB(VRAM), diffusion_model 6272.71MB(VRAM), vae 160.00MB(VRAM), controlnet 0.00MB(N/A), extensions 0.00MB(N/A) --- diffusion_engine.cpp:1328"
	sdPlacementPartialRAM = "[I] total params memory size = 8808.62MB (VRAM 6432.71MB, RAM 2375.91MB): text_encoders 2375.91MB(RAM), diffusion_model 6272.71MB(VRAM), vae 160.00MB(VRAM), controlnet 0.00MB(N/A), extensions 0.00MB(N/A) --- diffusion_engine.cpp:1328"
	sdPlacementAllRAM     = "[I] total params memory size = 8808.62MB (VRAM 0.00MB, RAM 8808.62MB): text_encoders 2375.91MB(RAM), diffusion_model 6272.71MB(RAM), vae 160.00MB(RAM), controlnet 0.00MB(N/A), extensions 0.00MB(N/A) --- diffusion_engine.cpp:1328"
	sdPlacementSpaced     = "[I] total params memory size = 8.6 GiB (VRAM 8808.62 MiB, RAM 0 MB): text_encoders 2375.91MB(VRAM) --- diffusion_engine.cpp:1328"
	sdDeviceLine          = "ggml_cuda_init: found 1 ROCm devices (Total VRAM: 126976 MiB):"
	sdListeningLine       = "[I] listening on: http://0.0.0.0:1234 --- main.cpp:151"
	sdFaultLine           = "Memory access fault by GPU node-1 (Agent handle: 0x55d2a0) on address 0x7f00. Reason: Page not present or supervisor privilege."

	// q8WeightBytes is the Q8_0 row's weight_bytes, the witness reference; the
	// placement line's 8808.62MB is within 1% of it.
	q8WeightBytes = 9236591616
	// q4WeightBytes is the Q4_K row's weight_bytes, 30% below the Q8_0 line.
	q4WeightBytes = 6523315200
)

// asJournal prefixes every line the way journalctl prints villa-image.service's
// invocation journal.
func asJournal(lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		for _, sub := range strings.Split(strings.TrimRight(l, "\n"), "\n") {
			b.WriteString("Nov 28 21:40:02 neurodev villa-image[3206423]: " + sub + "\n")
		}
	}
	return b.String()
}

// imageInput is the fold input a proof hands over: a clearing GTT floor, a busy
// reading sampled during the drive, and the markers villa-image runs under.
func imageInput(journalText string, weight uint64) RunningOffloadInput {
	return RunningOffloadInput{
		JournalText:    journalText,
		GTTUsedBytes:   detect.KnownBytes(42<<30, "mem_info_gtt_used"),
		WeightBytes:    weight,
		Markers:        ImageResidencyMarkers(),
		GPUBusyPercent: detect.KnownInt(100, "gpu_busy_percent"),
	}
}

// TestImageOffloadVerdictPlacement is the placement rule on the ROCm image: every
// param byte on the device is a PASS; any byte in system RAM is a FAIL, because a
// partial CPU fallback is a FAIL in this repo; no params on the device is a FAIL; a
// container that found no ROCm device is a FAIL; a GPU fault voids residency; a
// journal with no placement line, or no journal at all, is a WARN that never reads
// as either.
func TestImageOffloadVerdictPlacement(t *testing.T) {
	pass := readFixture(t, "sd-rocm-pass.log")
	noDevice := readFixture(t, "sd-rocm-no-device.log")
	cases := []struct {
		name    string
		journal string
		want    Status
		detail  string
	}{
		{"captured ROCm run, podman log", pass, StatusPass, "8808.62 MiB on VRAM, 0 B in RAM"},
		{"captured ROCm run, journald prefix", asJournal(pass), StatusPass, "8808.62 MiB on VRAM, 0 B in RAM"},
		{"captured run with no device access", asJournal(noDevice), StatusFail, "no ROCm device"},
		{"text encoder placed in RAM", asJournal(sdDeviceLine, sdPlacementPartialRAM, sdListeningLine), StatusFail, "2375.91 MiB of params in system RAM"},
		{"everything in RAM", asJournal(sdDeviceLine, sdPlacementAllRAM, sdListeningLine), StatusFail, "8808.62 MiB of params in system RAM"},
		{"GPU fault after a clean placement", asJournal(sdDeviceLine, sdPlacementQ8, sdListeningLine, sdFaultLine), StatusFail, "GPU fault"},
		{"no placement line in the journal", asJournal(sdDeviceLine, sdListeningLine), StatusWarn, "no params placement line"},
		{"empty journal", "", StatusWarn, "journal empty"},
		{"spaced units and GiB total", asJournal(sdDeviceLine, sdPlacementSpaced, sdListeningLine), StatusPass, "8808.62 MiB on VRAM"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := ImageOffloadVerdict(imageInput(tc.journal, q8WeightBytes))
			if v.Status != tc.want {
				t.Fatalf("status = %s, want %s (detail: %s)", v.Status, tc.want, v.Detail)
			}
			if !strings.Contains(v.Detail, tc.detail) {
				t.Errorf("detail %q does not name %q", v.Detail, tc.detail)
			}
		})
	}
}

// TestImageOffloadVerdictFailNamesTheImageDeviceAccess: a FAIL tells the operator
// to check the device access villa-image runs under, the ROCm pair, and never the
// Vulkan ICD advice the chat verdict's combiner carries.
func TestImageOffloadVerdictFailNamesTheImageDeviceAccess(t *testing.T) {
	for name, j := range map[string]string{
		"no device": asJournal(readFixture(t, "sd-rocm-no-device.log")),
		"RAM":       asJournal(sdDeviceLine, sdPlacementAllRAM),
	} {
		v := ImageOffloadVerdict(imageInput(j, q8WeightBytes))
		if v.Status != StatusFail {
			t.Fatalf("%s: status = %s, want FAIL", name, v.Status)
		}
		for _, want := range []string{"villa-image", "/dev/kfd", "/dev/dri"} {
			if !strings.Contains(v.Remediation, want) {
				t.Errorf("%s: remediation %q does not name %q", name, v.Remediation, want)
			}
		}
		for _, stale := range []string{"RADV", "llvmpipe", "Vulkan"} {
			if strings.Contains(v.Remediation, stale) {
				t.Errorf("%s: remediation %q still carries the Vulkan advice %q", name, v.Remediation, stale)
			}
		}
	}
}

// TestImageOffloadVerdictFloorsAreShared: the GTT floor and the busy fold are the
// chat proof's own, so a floor below the weight or a 0% busy reading during the
// drive FAILs a placement PASS, and an unreadable floor degrades it to WARN.
func TestImageOffloadVerdictFloorsAreShared(t *testing.T) {
	good := asJournal(sdDeviceLine, sdPlacementQ8, sdListeningLine)

	low := imageInput(good, q8WeightBytes)
	low.GTTUsedBytes = detect.KnownBytes(1<<30, "mem_info_gtt_used")
	if v := ImageOffloadVerdict(low); v.Status != StatusFail {
		t.Errorf("GTT-used below the weight = %s, want FAIL (%s)", v.Status, v.Detail)
	}

	idle := imageInput(good, q8WeightBytes)
	idle.GPUBusyPercent = detect.KnownInt(0, "gpu_busy_percent")
	if v := ImageOffloadVerdict(idle); v.Status != StatusFail {
		t.Errorf("0%% busy during the drive = %s, want FAIL (%s)", v.Status, v.Detail)
	}

	unread := imageInput(good, q8WeightBytes)
	unread.GTTUsedBytes = detect.UnknownBytes("sysfs unreadable", "")
	if v := ImageOffloadVerdict(unread); v.Status != StatusWarn {
		t.Errorf("unreadable GTT = %s, want WARN (%s)", v.Status, v.Detail)
	}
	if v := ImageOffloadVerdict(imageInput(good, q8WeightBytes)); !strings.Contains(v.Provenance, "gpu_busy_percent") || !strings.Contains(v.Provenance, "placement") {
		t.Errorf("provenance %q does not name the placement line and the busy corroboration", v.Provenance)
	}
}

// TestImageOffloadVerdictBusyNeverCarriesAPass is how the proof copes with #491:
// beside a second ROCm process gpu_busy_percent reads 100% at rest, so a busy
// reading can only corroborate. A pinned-at-100% reading never lifts a RAM
// placement or a missing device out of FAIL, nor a missing placement line out of
// WARN: the PASS rests on the placement line.
func TestImageOffloadVerdictBusyNeverCarriesAPass(t *testing.T) {
	for name, tc := range map[string]struct {
		journal string
		want    Status
	}{
		"RAM placement":     {asJournal(sdDeviceLine, sdPlacementAllRAM), StatusFail},
		"no device":         {asJournal(readFixture(t, "sd-rocm-no-device.log")), StatusFail},
		"no placement line": {asJournal(sdDeviceLine, sdListeningLine), StatusWarn},
	} {
		in := imageInput(tc.journal, q8WeightBytes)
		in.GPUBusyPercent = detect.KnownInt(100, "gpu_busy_percent")
		if v := ImageOffloadVerdict(in); v.Status != tc.want {
			t.Errorf("%s at 100%% busy = %s, want %s (%s)", name, v.Status, tc.want, v.Detail)
		}
	}
}

// TestImageOffloadVerdictWitnessesTheCatalog is the ADR-0007 overlay: a running
// server whose params figure disagrees with the image table's weight_bytes by more
// than 5% turns a PASS into a WARN that names both numbers. It never rescues a FAIL
// and never fires on a figure within tolerance.
func TestImageOffloadVerdictWitnessesTheCatalog(t *testing.T) {
	good := asJournal(sdDeviceLine, sdPlacementQ8, sdListeningLine)

	v := ImageOffloadVerdict(imageInput(good, q4WeightBytes))
	if v.Status != StatusWarn {
		t.Fatalf("Q8 placement against the Q4 row = %s, want WARN (%s)", v.Status, v.Detail)
	}
	for _, want := range []string{"8808.62 MiB", "6221.12 MiB", "images.json"} {
		if !strings.Contains(v.Detail, want) {
			t.Errorf("witness detail %q does not carry %q", v.Detail, want)
		}
	}
	if v := ImageOffloadVerdict(imageInput(good, q8WeightBytes)); v.Status != StatusPass {
		t.Errorf("Q8 placement against the Q8 row = %s, want PASS (%s)", v.Status, v.Detail)
	}
	ram := ImageOffloadVerdict(imageInput(asJournal(sdDeviceLine, sdPlacementAllRAM), q4WeightBytes))
	if ram.Status != StatusFail {
		t.Errorf("a FAIL with a witness mismatch = %s, want FAIL kept", ram.Status)
	}
}

// TestRunningOffloadVerdictUnchangedByTheSharedFold pins the chat verdict's bytes
// across the foldFloors extraction: the provenance string is part of the frozen
// status --json contract.
func TestRunningOffloadVerdictUnchangedByTheSharedFold(t *testing.T) {
	v := RunningOffloadVerdict(RunningOffloadInput{
		JournalText:  readFixture(t, "load_tensors_vulkan.txt"),
		GTTUsedBytes: detect.KnownBytes(23068672000, "mem_info_gtt_used"),
		WeightBytes:  testWeightBytes,
		Markers:      VulkanBackend().ResidencyProof(),
	})
	if v.Status != StatusPass {
		t.Fatalf("status = %s (%s)", v.Status, v.Detail)
	}
	if v.Provenance != "journald load_tensors Vulkan0 residency + point-in-time mem_info_gtt_used floor" {
		t.Errorf("provenance changed: %q", v.Provenance)
	}
}
