package inference

import (
	"fmt"
	"path/filepath"
	"strconv"
)

// llama_server.go holds what every chat llama-server run renders whatever its device
// set: the mandatory flags, the optional render deltas, the loopback publish, and the
// endpoint accessors. It also holds the Vulkan device access and residency markers,
// which no chat unit uses any more (ADR-0048): villa-image and villa-stt still run
// Vulkan images, and read them through VulkanGPUAccess and VulkanMarkers until their
// ROCm moves land. Like backend_rocm.go it is behind the seam gate (seam_test.go).

// containerModelsDir is the path the host models dir is bind-mounted at, read-only.
const containerModelsDir = "/models"

// loopbackHostPublish is the host-published port mapping: loopback-only, NEVER
// 0.0.0.0. The container side is 0.0.0.0:8080 (container-internal
// only); only 127.0.0.1 is reachable from the host network. TestLoopbackPublish
// asserts the rendered args contain this and no 0.0.0.0:-prefixed host publish.
const (
	hostPublishAddr = "127.0.0.1"
	serverPort      = 8080
)

// Mandatory Strix Halo llama-server runtime flags: always resident weights, -fa 1,
// -ngl 999. -ngl 999 offloads all layers (free on unified memory), -fa 1 is
// flash-attention (stability + KV memory), and `--load-mode none` keeps weights
// resident in unified memory instead of memory-mapped (no mmap, no mlock, no direct
// I/O), which is what the GTT-delta residency proof measures. It is the spelling
// llama.cpp replaced --no-mmap with (build 10217 deprecates the old one, build 10906
// removes it); the pinned ROCm 10.0 build accepts only the new one.
//
// `-lv 4` raises the llama-server log verbosity (F-3): the kyuz0 toolbox images
// suppress the load-bearing residency lines below their default threshold, so
// at the default verbosity only the `device_info`/`- Vulkan0` enumeration prints and
// the running-server offload assert (cmd/villa status → inference.RunningOffloadVerdict)
// never sees the `load_tensors: Vulkan0 model buffer size = N MiB` / `offloaded N/N`
// proof → it degrades to a typed-Unknown WARN. `-lv 4` is the EMPIRICALLY-determined
// minimal level (verified on-hardware 2026-06-04, gfx1151) that emits those lines at
// info WITHOUT the per-tensor debug flood `-lv 5` pulls in (~1500 create_tensor/
// assigned-to-device lines + a misleading first-pass `0.00 MiB` estimate).
//
// `--metrics` exposes the llama-server Prometheus `/metrics` endpoint (Phase-5
// perf panel). Without it `/metrics` 404s; it is a fixed exec arg (no shell, no
// injection surface) published only on the existing loopback PublishPort (
// no new port/bind). Adding it is a DELIBERATE rendered-unit golden change (Pitfall 2)
// — DISTINCT from the byte-frozen status --json golden, which must NOT change.
//
// `--cache-ram` caps the server's RAM prompt cache (ADR-0021). It is rendered
// explicitly, never left to the image default and never -1 (no limit): the cache
// fills to its cap under ordinary chat use and lives in host RSS, so the fit counts
// PromptCacheBytes per server and an image rebuild must not be able to change that
// cost silently. Every chat llama-server run takes this path (primary and resident
// units alike); the embedding server does not, it keeps no prompt cache.
func llamaServerFlags() []string {
	return []string{"-ngl", "999", "-fa", "1", "--load-mode", "none",
		"-lv", "4", "--metrics", "--cache-ram", strconv.Itoa(PromptCacheMiB)}
}

// PromptCacheMiB is the llama-server `--cache-ram` cap rendered into every chat
// unit, in MiB (ADR-0021): the image's own default, now stated rather than assumed.
// It is the ONE source of the cap; PromptCacheBytes derives from it and the fit math
// (internal/recommend, and the resident slots built from its picks) counts that.
const PromptCacheMiB = 8192

// PromptCacheBytes is PromptCacheMiB in bytes: what each chat llama-server may hold
// in host RAM as prompt cache on top of its weights and KV, the term the fit adds.
const PromptCacheBytes uint64 = PromptCacheMiB << 20

// GPUAccess is the device access a rootless container needs to reach the iGPU
// through Vulkan RADV: the DRI node, and keep-groups so the host render/video GIDs
// survive into the container and renderD128 opens. It lives behind the seam gate so
// a managed GPU service (villa-image, villa-stt) asks the seam instead of re-typing a
// device literal.
type GPUAccess struct {
	// Devices are Quadlet AddDevice= / podman --device values.
	Devices []string
	// Groups are Quadlet GroupAdd= / podman --group-add values.
	Groups []string
	// SecurityOpts are podman --security-opt values. The Vulkan set carries none:
	// seccomp=unconfined was measured unnecessary for the chat and image units
	// (#343). The field stays so a backend that does need one has a home for it.
	SecurityOpts []string
}

// vulkanGPUAccess is the one home of the Vulkan device-access set.
var vulkanGPUAccess = GPUAccess{
	Devices: []string{"/dev/dri"},
	Groups:  []string{"keep-groups"},
}

// VulkanGPUAccess returns the Vulkan device access, copied so a caller cannot
// append to the seam's own slices.
func VulkanGPUAccess() GPUAccess {
	return GPUAccess{
		Devices:      append([]string(nil), vulkanGPUAccess.Devices...),
		Groups:       append([]string(nil), vulkanGPUAccess.Groups...),
		SecurityOpts: append([]string(nil), vulkanGPUAccess.SecurityOpts...),
	}
}

// SWACtxCheckpoints is the --ctx-checkpoints cap villa renders for a model with
// sliding-window layers (ADR-0034). llama-server keeps up to this many checkpoints
// of the sliding layers' cache per slot, in host memory and outside --cache-ram,
// and its default of 32 lets one conversation hold 25 GiB on Gemma 4 31B. The
// fit (internal/recommend) counts this value, so the render and the reservation
// read one number.
const SWACtxCheckpoints = 1

// appendCtxCheckpointsArgs appends the checkpoint cap for a model with
// sliding-window layers; any other model returns args UNCHANGED.
func appendCtxCheckpointsArgs(args []string, slidingWindow bool) []string {
	if !slidingWindow {
		return args
	}
	return append(args, "--ctx-checkpoints", strconv.Itoa(SWACtxCheckpoints))
}

// appendSecretEnvFileArgs appends `--env-file <path>` to args, behind the same
// seam and by the same construction as the other optional deltas: "" (the
// pre-existing default, and an unmigrated host with no secret yet) returns args
// UNCHANGED. This is the ONE place a transient run's LLAMA_API_KEY/OPENAI_API_KEY
// bearer is wired in, keeping the secret VALUE off the podman command line the
// same way every rendered Quadlet unit's EnvironmentFile= already does
// (GHSA-qxg9, ADR-0011).
func appendSecretEnvFileArgs(args []string, secretEnvFile string) []string {
	if secretEnvFile == "" {
		return args
	}
	return append(args, "--env-file", secretEnvFile)
}

// appendProjectorArgs appends the vision projector delta to args, behind the same
// seam and by the same construction as the other two optional deltas: "" returns
// args UNCHANGED. The offload flag is not optional here — a projector on the CPU
// makes image encoding crawl, and the pinned image supports offloading it, so the
// seam renders the pair or nothing.
func appendProjectorArgs(args []string, projector string) []string {
	if projector == "" {
		return args
	}
	return append(args, "--mmproj", filepath.Join(containerModelsDir, projector), "--mmproj-offload")
}

// appendSpeculationArgs appends the speculation render delta to args, behind the
// same seam and by the same construction as the coding-mode delta: nil returns args
// UNCHANGED, so a unit rendered without speculation is byte-identical to one from
// before the field existed. An unrecognised mode also renders nothing -- the config
// boundary is where an unknown mode is refused (config.ValidSpeculation), and
// guessing a flag here would be the silent downgrade ADR-0006 rules out.
//
// Mode "draft" (ADR-0009) renders the draft sidecar delta: --spec-type (joined
// with "ngram-mod," when WithNgram — the pinned build accepts the comma list),
// then --spec-draft-model/-device/-ngl/-n-max/-p-min. deviceToken is the
// CALLER's own Backend.ResidencyProof().DeviceToken, never a literal here — that
// is what keeps the draft device symmetric with the target's own residency
// marker per backend. An empty DraftFile renders nothing: never a half flag set.
func appendSpeculationArgs(args []string, sp *SpeculationSpec, deviceToken string) []string {
	if sp == nil {
		return args
	}
	switch sp.Mode {
	case "ngram":
		args = append(args, "--spec-type", "ngram-mod")
	case "draft":
		if sp.DraftFile == "" {
			return args
		}
		specType := sp.SpecType
		if sp.WithNgram {
			specType = "ngram-mod," + specType
		}
		args = append(args,
			"--spec-type", specType,
			"--spec-draft-model", filepath.Join(containerModelsDir, sp.DraftFile),
			"--spec-draft-device", deviceToken,
			"--spec-draft-ngl", "999",
			"--spec-draft-n-max", fmt.Sprintf("%d", sp.NMax),
			"--spec-draft-p-min", fmt.Sprintf("%g", sp.PMin),
		)
	}
	return args
}

// appendToolsArgs appends the tool-calling render delta to args, behind the backend
// seam, so the --jinja / --cache-reuse / sampling flag LITERALS live in exactly one
// place inside the seam (TestSeamGrepGate locks them here).
//
// --jinja is emitted from HERE and nowhere else, gated on spec.Tools. A non-nil
// CodingMode implies Tools rather than requiring the caller to set both: coding mode is
// tool calling PLUS a model swap, so one boolean carries the flag and there is no second
// one to fall out of sync (spec v1.11 §3.5).
//
// Tools without CodingMode emits --jinja ALONE. The sampling preset and --cache-reuse
// are the coder entry's qualified profile, not a property of tool calling, so the chat
// model served with its own template must not inherit them.
//
// Neither ⇒ the args are returned UNCHANGED, so the off path is byte-identical to v1.3
// BY CONSTRUCTION. The agent ctx is carried by the single -c already in the base args
// (spec.ContextLen) — this delta NEVER emits a second -c (Pitfall 1). Sampling values
// are typed float/int formatted with %g/%d, never interpolated into a shell string.
func appendToolsArgs(args []string, spec RunSpec) []string {
	cm := spec.CodingMode
	if !spec.Tools && cm == nil {
		return args
	}
	args = append(args, "--jinja")
	if cm == nil {
		return args
	}
	if s := cm.Sampling; s != nil {
		args = append(args,
			"--temp", fmt.Sprintf("%g", s.Temperature),
			"--top-p", fmt.Sprintf("%g", s.TopP),
			"--top-k", fmt.Sprintf("%d", s.TopK),
			"--repeat-penalty", fmt.Sprintf("%g", s.RepeatPenalty))
	}
	// --cache-reuse is appended ONLY when the catalog entry positively declares
	// cache_reuse_safe=true. The Go zero value false is the fail-closed default.
	if cm.CacheReuseSafe {
		args = append(args, "--cache-reuse", "256")
	}
	return args
}

// VulkanMarkers returns the Vulkan RADV log/journal markers the offload scrapes key
// on for the two units still on Vulkan images, villa-image and villa-stt:
//   - DeviceToken "Vulkan0" — the load_tensors buffer-line device token.
//   - DeviceLabel "- Vulkan" — the device_info enumeration prefix.
//   - StartLogDevicePrefix "ggml_vulkan:" — the older single-line device-init prefix.
//   - FaultString "" — Vulkan has no journal abort marker to scan for.
//   - RejectSoftwareRenderer true — a software-renderer ICD (llvmpipe) IS a real risk
//     on Vulkan, so the start-time scrape rejects it.
func VulkanMarkers() ResidencyMarkers {
	return ResidencyMarkers{
		DeviceToken:            "Vulkan0",
		DeviceLabel:            "- Vulkan",
		StartLogDevicePrefix:   "ggml_vulkan:",
		FaultString:            "",
		RejectSoftwareRenderer: true,
	}
}

// endpointURL is the loopback base URL the OpenAI-compatible API is published on.
func endpointURL() string {
	return fmt.Sprintf("http://%s:%d", hostPublishAddr, serverPort)
}

// ServerPort exposes the inference server's container-internal port (serverPort = 8080)
// so callers compose endpoint URLs WITHOUT re-typing the port literal. The in-network
// orchestrate accessor (orchestrate.LlamaInNetworkEndpoint) sources the port from HERE so
// the in-network villa-llama URL stays in lockstep with the inference port, never drifting
// from a hand-typed :8080 (DNS/port lockstep, Pitfall 3 / T-4-01). This is a string-free
// pure accessor; it leaks no GPU/backend marker (TestSeamGrepGate-clean).
// The agent renderer's hard-coded providerBaseURL port (internal/agent/render.go) is
// drift-guarded against this accessor by cmd/villa.TestCrushProviderPortMatchesInferenceServerPort.
func ServerPort() int { return serverPort }
