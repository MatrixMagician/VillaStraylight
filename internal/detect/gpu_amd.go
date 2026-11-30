package detect

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// This file is the BACKEND SEAM: it is the only file in internal/detect allowed
// to know about /dev/dri, ROCm, or AMD specifics. The Phase 2 Backend
// interface slots in here without reshaping the (backend-neutral) HostProfile.
// A grep gate in the plan asserts these tokens appear nowhere else in the package.

// maxToolOutput bounds how much untrusted tool stdout we read/capture, so a
// runaway rocminfo/rpm cannot exhaust memory (threat).
const maxToolOutput = 8 << 10 // 8 KiB

// liveDRIRoot is the device-node directory enumerated for GPU presence. It lives
// here (the backend seam) rather than in detect.go so the orchestrator carries
// no backend-specific path literals.
const liveDRIRoot = "/dev/dri"

// liveKFDPath is the ROCm compute-device node whose access PRE-08 gates: the
// amdgpu kernel driver exposes it only when the module is loaded, and the
// invoking user needs it read+write to bring up ROCm at all.
const liveKFDPath = "/dev/kfd"

// AccessAbsent / AccessDenied are the vocabulary preflight reads off a device-
// access Bool's Source when the value is a confident false: distinct reasons so
// PRE-08 can point remediation at the driver (module not loaded) for the former,
// vs at group membership for the latter, rather than a single generic message.
const (
	AccessAbsent = "absent"
	AccessDenied = "permission denied"
)

// accessReadWrite is R_OK|W_OK for syscall.Access — spelled out so this file
// carries no new module dependency.
const accessReadWrite uint32 = 4 | 2

// deviceAccess probes read+write access to path AS THE INVOKING USER via a
// plain syscall.Access check — no exec, so the probe is deterministic and cheap
// (REQ-11). ENOENT is a confident absence (the driver did not create the node,
// e.g. amdgpu/KFD not loaded), distinct from EACCES/EPERM (the node exists but
// this user lacks group membership). Any other error is unevaluable → Unknown,
// never a false confident verdict.
func deviceAccess(path string) Bool {
	err := syscall.Access(path, accessReadWrite)
	switch {
	case err == nil:
		return KnownBool(true, path)
	case errors.Is(err, syscall.ENOENT):
		return KnownBool(false, path+": "+AccessAbsent)
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return KnownBool(false, path+": "+AccessDenied)
	default:
		return UnknownBool("cannot probe "+path, err.Error())
	}
}

// renderNodeAccess probes read+write access to at least one DRM render node
// under driRoot, mirroring driNodes' Known/Unknown split: an unstattable root is
// unevaluable (Unknown); a stattable root with no render* nodes is a confident
// known-absence; any one accessible node is enough to pass. If every enumerated
// node is confidently inaccessible the check FAILs naming the first; if none of
// them could even be evaluated, that uncertainty wins over a fabricated denial.
func renderNodeAccess(driRoot string) Bool {
	if _, err := os.Stat(driRoot); err != nil {
		return UnknownBool(driRoot+" unreadable (could not enumerate)", errString(err))
	}
	nodes, _ := filepath.Glob(filepath.Join(driRoot, "render*"))
	if len(nodes) == 0 {
		return KnownBool(false, driRoot+"/render*: "+AccessAbsent)
	}
	unknownCount := 0
	for _, n := range nodes {
		access := deviceAccess(n)
		if access.Known && access.Value {
			return KnownBool(true, n)
		}
		if !access.Known {
			unknownCount++
		}
	}
	if unknownCount == len(nodes) {
		return UnknownBool("could not probe any render node under "+driRoot, "")
	}
	return KnownBool(false, nodes[0]+": "+AccessDenied)
}

// gpuInfo bundles every backend-specific (ROCm/DRI/AMD) detection result.
// detect.go consumes this struct and never names a backend itself, keeping the
// HostProfile assembly backend-neutral (the Phase 2 Backend seam).
type gpuInfo struct {
	name         Str
	gfxID        Str
	driNodes     []string
	driCount     Int
	rocmPresent  Bool
	kfdAccess    Bool
	renderAccess Bool
}

// probeGPU performs all live backend probing behind the seam and returns a
// single struct. It never errors or panics; missing data degrades to Unknown.
func probeGPU() gpuInfo {
	names, count := driNodes(liveDRIRoot)
	name, gfxID := rocmGPUAgent()
	return gpuInfo{
		name:         name,
		gfxID:        gfxID,
		driNodes:     names,
		driCount:     count,
		rocmPresent:  rocmPresent(),
		kfdAccess:    deviceAccess(liveKFDPath),
		renderAccess: renderNodeAccess(liveDRIRoot),
	}
}

// driNodes enumerates /dev/dri render/card device nodes. Structural enumeration
// is the primary GPU signal (preferred over text-scraping a tool). driRoot is a
// seam so tests can point at testdata/.
//
// It distinguishes "ran and found nothing" from "could not run":
//   - directory present but EMPTY → KnownInt(0): a confident known-absence the
//     PRE-01 BLOCK gate must hard-FAIL on (the iGPU is genuinely not visible).
//   - directory absent/unreadable → UnknownInt: the probe could not be evaluated,
//     which PRE-01 downgrades to WARN rather than a false block.
func driNodes(driRoot string) ([]string, Int) {
	// If the root itself cannot be stat'd, we could not evaluate enumeration at
	// all → Unknown (downgrade to WARN), distinct from "looked and found none".
	if _, err := os.Stat(driRoot); err != nil {
		return nil, UnknownInt("/dev/dri unreadable (could not enumerate)", errString(err))
	}
	render, _ := filepath.Glob(filepath.Join(driRoot, "render*"))
	cards, _ := filepath.Glob(filepath.Join(driRoot, "card*"))
	all := append(render, cards...)
	if len(all) == 0 {
		// Ran successfully and found nothing — a confident known-absence (BLOCK).
		return nil, KnownInt(0, driRoot)
	}
	names := make([]string, len(all))
	for i, p := range all {
		names[i] = filepath.Base(p)
	}
	return names, KnownInt(len(all), driRoot)
}

// runTool invokes a tool with a FIXED argument slice (never sh -c, threat
// and returns its combined output bounded to maxToolOutput bytes. A
// missing binary or non-zero exit yields ok=false; the bounded output is still
// returned for raw capture.
func runTool(name string, args ...string) (out string, ok bool) {
	if _, err := exec.LookPath(name); err != nil {
		return "", false
	}
	cmd := exec.Command(name, args...) // fixed args; no shell interpolation
	raw, err := cmd.Output()
	bounded := raw
	if len(bounded) > maxToolOutput {
		bounded = bounded[:maxToolOutput]
	}
	return string(bounded), err == nil
}

// capRaw bounds a captured raw string for the -v provenance field.
func capRaw(s string) string {
	if len(s) > maxToolOutput {
		return s[:maxToolOutput]
	}
	return s
}

// rocm100ImageTag is kyuz0's ROCm 10.0 channel (ADR-0022), the one inference image
// (ADR-0048): pinned by digest and stable for the pin policy. It is not the nightlies
// build the policy denies. The literal lives HERE (gpu_amd.go is the ONE allowed
// non-inference seam file per seam_test.go isSeam) so readiness_rocm.go stays tag-free.
const rocm100ImageTag = "rocm-10.0"

// rocmNightlyDenyTag is the ROCm image tag the pin policy refuses: the nightlies
// build reintroduces the 64 GB allocation cap (rocm-policy.json imageDeny).
const rocmNightlyDenyTag = "rocm7-nightlies"

// resolvedROCmImage returns the image string the readiness compute scores against.
// Off-hardware / by default this is the in-tree pinned stable tag; a future
// config/request-driven override would thread its image here. It is config-driven,
// NOT a host probe (Pitfall 5).
func resolvedROCmImage() string { return rocm100ImageTag }

// rocmImagePolicyOK scores a resolved ROCm image string against the pin policy:
// the rocm-10.0 image is KnownBool(true); a rocm7-nightlies tag is a confident
// KnownBool(false) (64 GB cap). This is the seam home for the image-tag literals so readiness_rocm.go
// (backend-neutral) carries none.
func rocmImagePolicyOK(image string) Bool {
	switch {
	case strings.Contains(image, rocmNightlyDenyTag):
		return KnownBool(false, "denied ROCm nightly image (64 GB allocation cap)")
	case strings.Contains(image, rocm100ImageTag):
		return KnownBool(true, "pinned stable ROCm image")
	default:
		return UnknownBool("resolved ROCm image not recognized by pin policy", image)
	}
}

// rocmKernelFloorTarget is the minimum kernel version with the gfx1151 stability
// fix (CLAUDE.md version table: < 6.18.4 has a documented stability bug). It is
// the same floor preflight gates on; the value lives here behind the seam so the
// readiness compute can derive kernel_floor_ok without detect importing preflight
// (which would create an import cycle — preflight imports detect).
const rocmKernelFloorTarget = "6.18.4"

// kernelMeetsROCmFloor reports whether a known kernel version string meets the
// gfx1151 floor. It reuses the same dotted-numeric, suffix-tolerant comparison
// shape as preflight (leading numeric runs compared; distro suffixes ignored) so
// "6.18.4-300.fc44" and "7.0.10-201.fc44.x86_64" score correctly. A malformed
// version sorts low (errs toward NOT-OK), never panics.
func kernelMeetsROCmFloor(kernelVersion string) bool {
	return compareVersionSegments(kernelVersion, rocmKernelFloorTarget) >= 0
}

// compareVersionSegments compares two dotted numeric version strings, returning
// -1/0/+1. It reads one value per dotted segment, taking that segment's leading
// digit run, so a segment with no leading digit contributes zero and a distro
// suffix (e.g. "-300.fc44") does not break the compare. A missing trailing
// segment counts as zero rather than sorting before its longer prefix-mate.
//
// It is NOT interchangeable with preflight's compareVersions, despite the shared
// shape. That one walks characters rather than segments, and reads "1.2-3.4" as
// [1 2 0 4] where this reads [1 2 4]. TestCompareVersionSegmentsDivergesFromPreflight
// pins the difference. The duplication exists because detect cannot import
// preflight without a cycle.
func compareVersionSegments(a, b string) int {
	as, bs := splitNumericSegments(a), splitNumericSegments(b)
	for i := range max(len(as), len(bs)) {
		var av, bv int
		if i < len(as) {
			av = as[i]
		}
		if i < len(bs) {
			bv = bs[i]
		}
		if c := cmp.Compare(av, bv); c != 0 {
			return c
		}
	}
	return 0
}

// splitNumericSegments turns "6.18.9-300.fc44.x86_64" into [6 18 9 0 0], taking
// each dotted segment's leading digit run so a distro suffix contributes zero
// rather than corrupting a floor compare. The trailing zeros are load-bearing.
// They are what makes a missing segment compare equal rather than lower.
func splitNumericSegments(v string) []int {
	var out []int
	for seg := range strings.SplitSeq(v, ".") {
		n := 0
		for i := range len(seg) {
			ch := seg[i]
			if ch < '0' || ch > '9' {
				break
			}
			n = n*10 + int(ch-'0')
		}
		out = append(out, n)
	}
	return out
}

// rocmFirmwareFloor is the minimum linux-firmware date (YYYYMMDD) known good for
// ROCm on gfx1151 (rocm-policy.json firmwareFloor: linux-firmware >= 20260110).
// rocmFirmwareDeny lists firmware dates that are explicitly broken for ROCm on
// Strix Halo (rocm-policy.json firmwareDeny: linux-firmware-20251125 breaks ROCm).
//
// These values DUPLICATE preflight's rocm-policy.json (firmwareFloor / firmwareDeny)
// on purpose: preflight imports detect, so detect importing preflight would create a
// forbidden import cycle. The literals therefore live here behind the gpu_amd.go seam,
// mirroring the established kernel-floor (rocmKernelFloorTarget) and image-tag
// (rocmStableImageTag) duplication precedent.
const rocmFirmwareFloor = "20260110"

var rocmFirmwareDeny = []string{"20251125"}

// firmwareDateProbe reads the installed linux-firmware package version via a
// FIXED-ARG rpm query (never sh -c; the package name is a constant literal so there
// is no command-injection surface, threat / ASVS V5). The Fedora
// linux-firmware VERSION is a YYYYMMDD date stamp (live-verified: 20260519).
//
// No-false-green: rpm absent or non-zero → UnknownStr; output that
// is not a parseable YYYYMMDD stamp (e.g. a rawhide/snapshot string) → UnknownStr.
// Only a clean 8-digit date returns KnownStr, so an unprobeable firmware never
// fabricates a verdict.
func firmwareDateProbe() Str {
	out, ok := runTool("rpm", "-q", "--qf", "%{VERSION}", "linux-firmware")
	if !ok {
		return UnknownStr("rpm query for linux-firmware failed or rpm absent", capRaw(out))
	}
	date := strings.TrimSpace(out)
	if !isYYYYMMDD(date) {
		return UnknownStr("linux-firmware version not a parseable YYYYMMDD stamp", capRaw(out))
	}
	return KnownStr(date, "rpm -q --qf %{VERSION} linux-firmware")
}

// isYYYYMMDD reports whether s is exactly 8 digits, the shape of a Fedora
// linux-firmware date stamp. It guards the numeric floor compare so a non-date
// VERSION (rawhide snapshot, build hash) degrades to UNSET instead of corrupting
// the comparison (Pitfall 2 / no-false-green).
func isYYYYMMDD(s string) bool {
	if len(s) != 8 {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// firmwareDatePolicyOK scores a parsed YYYYMMDD firmware date against the ROCm
// policy: a denylisted date loses outright (denylist wins), otherwise the date must
// meet the floor. It mirrors kernelMeetsROCmFloor + rocmImagePolicyOK verdict
// ordering and REUSES compareVersionSegments (no new comparator). It returns a bare
// bool; the Bool wrapping happens in readiness_rocm.go's firmwareDateOK.
func firmwareDatePolicyOK(date string) bool {
	if slices.Contains(rocmFirmwareDeny, date) {
		return false
	}
	return compareVersionSegments(date, rocmFirmwareFloor) >= 0
}

// rocmPresent reports whether rocminfo is installed on the host. Inference runs
// ROCm inside its container, so a host without rocminfo still serves; absence is a
// confident false, not Unknown — informational, never blocking here.
func rocmPresent() Bool {
	if _, err := exec.LookPath("rocminfo"); err != nil {
		return KnownBool(false, "rocminfo not on PATH")
	}
	return KnownBool(true, "rocminfo present")
}

// isGfxTargetID reports whether s is a bare gfx target ID of the form "gfx" + at
// least one digit (e.g. "gfx1151"), with no trailing junk. This rejects ISA-name
// lines like "amdgcn-amd-amdhsa--gfx1151" (which carry a prefix) and instruction-
// set blocks, anchoring parseROCmGPUAgent on the agent's Name field.
func isGfxTargetID(s string) bool {
	if !strings.HasPrefix(s, "gfx") {
		return false
	}
	digits := s[len("gfx"):]
	if digits == "" {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// rocmGPUAgent reports the iGPU's marketing name and gfx target ID (e.g. "AMD
// Radeon 8060S Graphics", "gfx1151") from rocminfo when it is installed on the
// host, else Unknown. Inference runs ROCm in its container, so a host without
// rocminfo still serves; absence is informational.
func rocmGPUAgent() (name, gfxID Str) {
	out, ok := runTool("rocminfo")
	if !ok {
		return UnknownStr("rocminfo unavailable (iGPU name not enumerated)", ""),
			UnknownStr("rocminfo unavailable (gfx id not enumerated)", "")
	}
	return parseROCmGPUAgent(out)
}

// parseROCmGPUAgent reads the GPU agent out of rocminfo output: the agent whose
// `Name:` field is a BARE gfx target ID, and that agent's `Marketing Name:`. It
// anchors on the bare ID rather than any "gfx"-bearing line, because rocminfo
// prints many (ISA names like "amdgcn-amd-amdhsa--gfx1151", instruction-set
// blocks), and the CPU agent's Marketing Name comes first. It is the testable seam
// for rocmGPUAgent; a parse miss degrades each value to typed Unknown with the raw
// captured, never a panic.
func parseROCmGPUAgent(rocminfoOutput string) (name, gfxID Str) {
	name = UnknownStr("rocminfo Marketing Name not found for the GPU agent", capRaw(rocminfoOutput))
	gfxID = UnknownStr("rocminfo gfx id not found", capRaw(rocminfoOutput))
	sc := bufio.NewScanner(strings.NewReader(rocminfoOutput))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if gfxID.Known && strings.HasPrefix(line, "Agent ") {
			break // the next agent: the GPU agent's own fields are behind us
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		switch strings.TrimSpace(key) {
		case "Name":
			if !gfxID.Known && isGfxTargetID(val) {
				gfxID = KnownStr(val, "rocminfo:Name")
			}
		case "Marketing Name":
			if gfxID.Known && !name.Known && val != "" {
				name = KnownStr(val, "rocminfo:Marketing Name")
			}
		}
	}
	return name, gfxID
}

// GPUBusyPercent reads the LIVE amdgpu gpu_busy_percent (0..100) from the real host
// DRM root — the iGPU utilization headline's best-effort overlay. amd-smi /
// rocm-smi report N/A for gfx1151 (ROCm #6035), so kernel sysfs is the source of
// truth. The value is BEST-EFFORT (memory-first):
// it degrades to typed-Unknown ("Unavailable" in the panel) on a missing/garbage file
// rather than ever fabricating a number. It inherits the vendor-0x1002 discovery
// (never card0) + typed-Unknown shape from the memory readers' seam.
func GPUBusyPercent() Int { return gpuBusyPercentWithKFD(liveDRMRoot, liveKFDProcRoot) }

// liveKFDProcRoot lists one directory per live KFD (ROCm) process.
const liveKFDProcRoot = "/sys/class/kfd/kfd/proc"

// gpuBusyPercentWithKFD is gpuBusyPercent with the #491 guard: on gfx1151 a second
// KFD process that has done GPU work pins gpu_busy_percent at 100% until it exits,
// so beside more than one the reading is a typed Unknown naming the count. An absent
// or unreadable kfdProcRoot leaves the sysfs reading unchanged.
func gpuBusyPercentWithKFD(drmRoot, kfdProcRoot string) Int {
	if entries, err := os.ReadDir(kfdProcRoot); err == nil {
		n := 0
		for _, e := range entries {
			if e.IsDir() {
				n++
			}
		}
		if n > 1 {
			return UnknownInt(fmt.Sprintf("%d ROCm processes share the GPU; gpu_busy_percent reads 100%% at rest beside a second one (#491)", n), "")
		}
	}
	return gpuBusyPercent(drmRoot)
}

// GPUBusyPercentForTest exposes gpuBusyPercent against an INJECTED drmRoot so a
// sibling/dashboard test can read a busy% fixture through the real seam, mirroring
// GTTUsedBytesForTest. Test-only; production code uses GPUBusyPercent (live host root).
func GPUBusyPercentForTest(drmRoot string) Int { return gpuBusyPercent(drmRoot) }

// gpuBusyPercent reads gpu_busy_percent (a 0..100 integer) from the AMD card under
// drmRoot. It mirrors readAMDCardBytes (memory.go) but returns a detect.Int (busy% is
// a percentage, not a byte count): vendor-0x1002 card discovery via amdSysfsCardDirs
// (NEVER card0), with the flat drmRoot appended as a fixture fallback. A parse error →
// UnknownInt with the offending raw captured; not found across every candidate →
// UnknownInt "not found" (→ "unavailable"). It never panics and never returns a
// bare zero as a real reading.
func gpuBusyPercent(drmRoot string) Int {
	candidates := amdSysfsCardDirs(drmRoot)
	candidates = append(candidates, drmRoot) // flat-fixture fallback

	for _, dir := range candidates {
		p := filepath.Join(dir, "gpu_busy_percent")
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		raw := strings.TrimSpace(string(b))
		v, err := strconv.Atoi(raw)
		if err != nil {
			return UnknownInt("gpu_busy_percent unparseable", string(b))
		}
		return KnownInt(v, p)
	}
	return UnknownInt("gpu_busy_percent not found", "")
}
