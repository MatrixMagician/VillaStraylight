package inference

import (
	"strconv"
	"strings"
)

// whisper_offload.go is ADR-0001's two-signal offload assert for whisper-server
// (#332, ADR-0037), on the villa-built ROCm 10.0 image (#475). whisper.cpp prints
// one buffer line per weight buffer it loads, the llama.cpp load_tensors shape
// under its own prefix, so the placement half is scrapeBufferResidency with
// whisper's grammar. With no ROCm device the journal reads
// `ggml_cuda_init: failed to initialize ROCm: no ROCm-capable device is detected`
// and then
//
//	whisper_model_load:          CPU total size =  1623.92 MB
//
// and the server answers ready on the CPU, which is why the check exists.

// sttBackend is the runtime villa-stt runs on: ROCm 10.0 (ADR-0048, #475). Like
// imageBackend it only supplies the residency markers.
var sttBackend = backendROCm{}

// STTGPUAccess is the device access villa-stt renders: /dev/kfd and /dev/dri
// together and nothing else. Measured in #473: whisper-server transcribes on ROCm0
// with the pair alone, under podman's default seccomp profile, and /dev/kfd without
// /dev/dri segfaults in the HSA runtime instead of failing.
func STTGPUAccess() GPUAccess {
	return GPUAccess{Devices: append([]string(nil), rocmGPUAccess.Devices...)}
}

// STTResidencyMarkers are the markers the voice proof folds villa-stt's journal
// with.
func STTResidencyMarkers() ResidencyMarkers { return sttBackend.ResidencyProof() }

// whisperModelLoadLine is whisper.cpp's buffer line at the pinned build.
var whisperModelLoadLine = bufferLine{prefix: "whisper_model_load:", phrase: "total size", unit: "MB"}

// sttFailRemediation is what a FAIL tells the operator to check: the device pair
// villa-stt is rendered with.
const sttFailRemediation = "whisper did not load on the iGPU — check that villa-stt carries both /dev/kfd and /dev/dri (`podman inspect villa-stt`) and `journalctl --user -u villa-stt.service`"

// WhisperOffloadVerdict folds a whisper-server run into the offload Verdict. It is
// the residency.Deps.Fold for the voice proof and takes the same input as
// RunningOffloadVerdict, so residency.Prove is reused without change.
//
// scrapeBufferResidency over whisper_model_load decides: a device buffer over zero
// is a PASS, a CPU buffer or a zero device buffer is a FAIL, a GPU fault is a FAIL,
// and no line or no journal is a WARN. The GTT floor and the busy fold are
// foldFloors, shared with the chat verdict; beside a second ROCm process the busy
// reading sits at 100% (#491), so it can only fail a 0% reading. Props and
// ConfigContext are ignored: whisper-server has no /props.
func WhisperOffloadVerdict(in RunningOffloadInput) Verdict {
	placement := scrapeBufferResidency(in.JournalText, in.Markers, whisperModelLoadLine)
	v := foldFloors(placement, in, "journald whisper_model_load "+in.Markers.DeviceToken+" placement + point-in-time mem_info_gtt_used floor")
	if v.Status == StatusFail {
		v.Remediation = sttFailRemediation
	}
	return v
}

// WhisperCrashed reports whether villa-stt's last main-process exit status, as
// systemd records it (ExecMainStatus), is a death by signal: podman reports a
// container killed by signal N as 128+N, and /dev/kfd without /dev/dri ends in
// SIGSEGV, 139. An unparseable or absent status is not a crash.
func WhisperCrashed(execMainStatus string) bool {
	n, err := strconv.Atoi(strings.TrimSpace(execMainStatus))
	return err == nil && n > 128 && n < 256
}

// WhisperCrashRemediation is what a crashed villa-stt tells the operator.
const WhisperCrashRemediation = "villa-stt's whisper-server died on a signal and is restarting — the HIP runtime crashes rather than failing when the unit has /dev/kfd without /dev/dri: check that the unit carries both (`podman inspect villa-stt`), and `coredumpctl list whisper-server`"
