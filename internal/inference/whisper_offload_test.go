package inference

import (
	"slices"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/detect"
)

// The whisper fixtures are the villa-built ROCm 10.0 whisper-server at v1.9.6 on
// gfx1151 (docs/research/rocm-image-and-stt.md, 2026-11-28), started with the unit's
// arguments: whisper-rocm-pass.log with /dev/kfd and /dev/dri,
// whisper-rocm-cpu-fallback.log with neither, which loads the model on the CPU and
// answers ready anyway. They are podman's log, so sttJournal adds the journald
// prefix ResidencyJournal hands the fold.

const (
	whisperWeightBytes = 1624555275
	whisperROCmLoad    = "whisper_model_load:        ROCm0 total size =  1623.92 MB"
)

// sttJournal prefixes every line the way journalctl prints villa-stt.service's
// invocation journal.
func sttJournal(text string) string {
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		b.WriteString("Nov 28 22:30:02 neurodev villa-stt[41234]: " + l + "\n")
	}
	return b.String()
}

// whisperInput is the fold input the voice proof hands over: a clearing GTT floor,
// the busy reading sampled during the round trip, and the markers villa-stt runs
// under.
func whisperInput(journalText string, busy int) RunningOffloadInput {
	return RunningOffloadInput{
		JournalText:    journalText,
		GTTUsedBytes:   detect.KnownBytes(30908923904, "mem_info_gtt_used"),
		WeightBytes:    whisperWeightBytes,
		Markers:        STTResidencyMarkers(),
		GPUBusyPercent: detect.KnownInt(busy, "gpu_busy_percent"),
	}
}

// TestWhisperOffloadVerdictReadsTheROCmJournal: the model-load line decides. The
// ROCm journal passes; the CPU fallback fails even at 100% GPU busy, the reading a
// second ROCm process holds at rest (#491), so the busy fold could never have
// caught it. The FAIL names villa-stt's device pair, never the Vulkan ICD advice.
func TestWhisperOffloadVerdictReadsTheROCmJournal(t *testing.T) {
	pass := WhisperOffloadVerdict(whisperInput(sttJournal(readFixture(t, "whisper-rocm-pass.log")), 100))
	if pass.Status != StatusPass || !strings.Contains(pass.Detail, "ROCm0 model buffer 1623.92 MB resident on the iGPU") {
		t.Errorf("ROCm journal = %v (%s), want PASS naming the ROCm0 buffer", pass.Status, pass.Detail)
	}

	cpu := WhisperOffloadVerdict(whisperInput(sttJournal(readFixture(t, "whisper-rocm-cpu-fallback.log")), 100))
	if cpu.Status != StatusFail {
		t.Fatalf("CPU fallback = %v (%s), want FAIL", cpu.Status, cpu.Detail)
	}
	for _, want := range []string{"villa-stt", "/dev/kfd", "/dev/dri"} {
		if !strings.Contains(cpu.Remediation, want) {
			t.Errorf("remediation %q does not name %q", cpu.Remediation, want)
		}
	}
	for _, stale := range []string{"RADV", "llvmpipe", "Vulkan"} {
		if strings.Contains(cpu.Remediation, stale) {
			t.Errorf("remediation %q carries the Vulkan advice %q", cpu.Remediation, stale)
		}
	}
}

// TestWhisperOffloadVerdictPlacement is the rest of the placement rule over the
// same journal shape: a zero-sized device buffer holds no weights, a GPU fault
// voids residency, and a journal with no load line or no text at all could not be
// evaluated.
func TestWhisperOffloadVerdictPlacement(t *testing.T) {
	rocm := sttJournal(readFixture(t, "whisper-rocm-pass.log"))
	cases := []struct {
		name    string
		journal string
		status  Status
	}{
		{"zero-sized device buffer", strings.Replace(rocm, "1623.92 MB\n", "0.00 MB\n", 1), StatusFail},
		{"GPU fault", rocm + sttJournal("Memory access fault by GPU node-1 (Agent handle: 0x55d2a0) on address 0x7f00."), StatusFail},
		{"no model-load line", strings.Replace(rocm, whisperROCmLoad, "", 1), StatusWarn},
		{"empty journal", "", StatusWarn},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if v := WhisperOffloadVerdict(whisperInput(tc.journal, 59)); v.Status != tc.status {
				t.Errorf("WhisperOffloadVerdict = %v, want %v; detail %q", v.Status, tc.status, v.Detail)
			}
		})
	}
}

// TestWhisperOffloadVerdictFloorsAreShared: the GTT floor and the busy fold are the
// chat verdict's. A ROCm journal at 0% busy during the drive is a FAIL, and the
// provenance names the whisper placement line and both floors.
func TestWhisperOffloadVerdictFloorsAreShared(t *testing.T) {
	rocm := sttJournal(readFixture(t, "whisper-rocm-pass.log"))
	if v := WhisperOffloadVerdict(whisperInput(rocm, 0)); v.Status != StatusFail {
		t.Errorf("0%% busy during the drive = %v, want FAIL", v.Status)
	}
	want := "journald whisper_model_load ROCm0 placement + point-in-time mem_info_gtt_used floor + gpu_busy_percent corroboration"
	if v := WhisperOffloadVerdict(whisperInput(rocm, 59)); v.Provenance != want {
		t.Errorf("provenance = %q, want %q", v.Provenance, want)
	}
}

// TestSTTRunsOnTheROCmDevicePair: villa-stt's markers are the ROCm backend's, and
// its device access is /dev/kfd and /dev/dri together and nothing else. Measured
// in #473: whisper-server transcribes with the pair alone, and /dev/kfd without
// /dev/dri segfaults in the HSA runtime instead of failing, so the two are one
// value and no group, env or seccomp override is rendered.
func TestSTTRunsOnTheROCmDevicePair(t *testing.T) {
	b, err := BackendFor("rocm")
	if err != nil {
		t.Fatal(err)
	}
	if STTResidencyMarkers() != b.ResidencyProof() {
		t.Errorf("stt markers = %+v, want the ROCm backend's", STTResidencyMarkers())
	}
	g := STTGPUAccess()
	if !slices.Equal(g.Devices, []string{"/dev/kfd", "/dev/dri"}) || !slices.Equal(g.Devices, ROCmGPUAccess().Devices) {
		t.Errorf("stt devices = %v, want the ROCm pair /dev/kfd and /dev/dri", g.Devices)
	}
	if len(g.SecurityOpts) != 0 || len(g.Groups) != 0 || len(g.Env) != 0 {
		t.Errorf("stt GPU access = %+v, want the devices alone", g)
	}
}

// TestWhisperCrashedReadsASignalDeath: a whisper-server that died on a signal
// (exit 139 is SIGSEGV, what /dev/kfd without /dev/dri produces) is a crash; a
// clean exit, an ordinary failure exit or an unknown status is not.
func TestWhisperCrashedReadsASignalDeath(t *testing.T) {
	for status, want := range map[string]bool{"139": true, "134": true, "0": false, "1": false, "": false, "n/a": false} {
		if got := WhisperCrashed(status); got != want {
			t.Errorf("WhisperCrashed(%q) = %v, want %v", status, got, want)
		}
	}
}
