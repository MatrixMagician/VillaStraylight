package inference

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestSeamGrepGate enforces Phase-2 Success Criterion 4: no
// IMPERATIVE/RUNTIME backend assumption leaks outside the seam. The seam is
// internal/inference/ + internal/detect/gpu_amd.go; everywhere else in internal/
// must be backend-neutral so a future ROCm/Metal backend (and macOS) drops in
// without touching callers.
//
// SCOPING (deliberate, verified against the live tree). The naive token list
// `/dev/dri|podman|GOOS` over-matches legitimate Phase-1 PROVENANCE and
// REMEDIATION *strings* that merely NAME these tools as findings — e.g.
// checks_gpu.go remediation text naming `/dev/dri`, checks_podman.go naming
// `podman`, and detect.KnownInt(2, "/dev/dri") provenance labels. Those are DATA, not backend
// assumptions, and pre-date this phase. Flagging them would WEAKEN the gate into
// noise a reviewer learns to ignore. Instead this gate matches only the four
// imperative leaks that actually break backend-neutrality:
//
//	(a) runtime.GOOS / GOOS== platform branching,
//	(b) the container IMAGE literal (kyuz0 / docker.io/),
//	(c) container DEVICE args (--device /dev/dri, --group-add, keep-groups),
//	(d) `podman` PROCESS invocations (exec.Command("podman", …) / "podman" run|stop|logs).
//
// intent (no silent CPU/Linux assumption in callers) is preserved, not
// relaxed: every one of these is an imperative behavior, not a printed finding.
// seamFlagPattern is the SINGLE source for the llama-server flag-leak regex
// covering the two optional render deltas.
// The --jinja / --cache-reuse / sampling literals are the
// same seam class as the existing llamaServerFlags: they MUST live ONLY in
// llama_server.go / backend_rocm.go (the appendToolsArgs helper). This regex
// forbids them in any non-seam internal/* file AND in cmd/villa. It anchors on the
// distinctive --jinja / --cache-reuse / --repeat-penalty tokens; --temp / --top-p /
// --top-k are deliberately NOT anchored (too generic to match safely without false
// positives). Both the internal/ walk (patterns) and the cmd/villa walk (cmdPatterns)
// reference this so adding it to one map cannot leave the other unguarded.
//
// String-LITERAL anchoring (mirrors the gate's existing image-CONTEXT anchoring): the
// seam EMITS these flags as quoted Go string-literal args (`"--jinja"`, `"--cache-reuse"`),
// so each alternative is anchored to a leading double-quote. This catches a real emission
// leak while NOT matching a legitimate bare-prose PROVENANCE mention in a doc comment
// (e.g. catalog.go's "whether llama.cpp --cache-reuse is proven safe" — that is DATA
// describing the cache_reuse_safe field, the same class the gate's top-of-file scoping
// comment deliberately excludes; flagging it would weaken the gate into noise).
// The speculation delta joins them on the same terms: "--spec-type" and its
// "ngram-mod" value are emitted by appendSpeculationArgs and must never appear in
// a caller, which is what would let a verb decide a mode the render did not.
// The vision projector delta joins on the same terms: "--mmproj" (which also
// covers "--mmproj-offload") is emitted by appendProjectorArgs, and a caller that
// wrote it would be deciding the offload policy the seam owns.
// The draft sidecar delta (ADR-0009) joins on the same terms: "--spec-draft"
// anchors all five --spec-draft-model/-device/-ngl/-n-max/-p-min flags emitted
// by appendSpeculationArgs's draft branch in ONE alternative, added in the SAME
// commit as those literals — a caller that wrote any of them would be deciding
// the draft's device/offload policy the seam owns.
// The sd-server placement flags (#312) join on the same terms: "--params-backend",
// "--diffusion-model" and "--eager-load" are emitted by ImageServerArgs, and a
// caller that wrote them would be deciding the image server's device placement
// the seam owns.
func seamFlagPattern() *regexp.Regexp {
	return regexp.MustCompile(`"--jinja"|"--cache-reuse"|"--repeat-penalty"|"--spec-type"|"ngram-mod"|"--mmproj|"--spec-draft|"--params-backend"|"--diffusion-model"|"--eager-load"`)
}

func TestSeamGrepGate(t *testing.T) {
	// Imperative backend-leak patterns. Each must appear ZERO times in non-test
	// .go files outside the seam.
	patterns := map[string]*regexp.Regexp{
		"runtime.GOOS / GOOS branch": regexp.MustCompile(`runtime\.GOOS|GOOS\s*==`),
		// coding-mode flag literals: --jinja / --cache-reuse /
		// sampling MUST stay behind the inference seam (appendCodingModeArgs). A leak into
		// any non-seam internal/* file fails CI. Added in the SAME commit as the literals.
		"coding-mode and speculation llama-server flags": seamFlagPattern(),
		// kyuz0|docker.io/ already bind the ROCm image token (docker.io/kyuz0/…:rocm-10.0@
		// sha256:…). The rocm tag alternatives are added for EXPLICIT intent — a ROCm
		// image tag leaking outside the seam must fail CI.
		//
		// Image-CONTEXT anchoring (12-02): the ROCm tag alternatives are anchored to a
		// `:` tag-separator prefix and/or an `@sha256` digest suffix so they match a real
		// container IMAGE literal (`…:rocm-10.0@sha256:…`) but NOT a bare backend NAME
		// config-VALUE (e.g. `case "rocm-10.0":` / a `--backend` help line), which
		// carries no image/device imperative. The kyuz0|docker.io/ alternatives remain
		// an un-anchored backstop that catches any image string regardless of tag. The
		// tags of the backends ADR-0048 removed left the list with them.
		// leejet|stable-diffusion\.cpp (#312): the sd-server image literal may live
		// only in orchestrate/image.go (allowlisted below, the managed-service
		// precedent) or in the seam. Added in the SAME commit as the literal.
		"container image literal": regexp.MustCompile(`kyuz0|docker\.io/|:rocm-10\.0|rocm-10\.0@|rocm7-nightlies|leejet|stable-diffusion\.cpp`),
		"container device args":   regexp.MustCompile(`--device\s+/dev/dri|--group-add|keep-groups`),
		"podman invocation":       regexp.MustCompile(`exec\.Command\(\s*"podman"|"podman".*\b(run|stop|logs)\b`),
	}

	// matchFile reports every pattern in pats that leaks in the file at path, calling
	// report(rel, label) per leak. Factored so the internal/ and cmd/villa walks share
	// identical match logic and _test.go/dir skips (the only difference is the seam
	// allowlist and which subset of patterns applies — see each walk below).
	matchFile := func(root, path string, pats map[string]*regexp.Regexp, report func(rel, label string)) error {
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		src := string(data)
		for label, re := range pats {
			if re.MatchString(src) {
				report(filepath.ToSlash(rel), label)
			}
		}
		return nil
	}

	isGoSource := func(path string, info os.FileInfo) bool {
		if info.IsDir() {
			return false
		}
		return strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")
	}

	// --- Walk 1: internal/ (unchanged) -------------------------------------------
	internalRoot := ".." // internal/ (this test lives in internal/inference)

	// The seam: paths allowed to hold these imperative literals.
	isSeam := func(rel string) bool {
		rel = filepath.ToSlash(rel)
		// orchestrate/memory.go: the villa-qdrant + villa-embed
		// MANAGED-SERVICE image literals (docker.io/qdrant/…, docker.io/kyuz0/… == the
		// embed image) live here, the SAME category as openWebUIImage — NOT a
		// GPU-backend token. The two docker.io/ literals would trip the "container
		// image literal" regex without this allowlist; it is extended in the SAME
		// commit as the consts, mirroring the 12-02 ROCm-tag same-commit precedent.
		// orchestrate/searxng.go: the villa-searxng MANAGED-SERVICE
		// image literal (ghcr.io/searxng/searxng@sha256:…) lives here, the SAME category
		// as openWebUIImage / qdrantImage — NOT a GPU-backend token. The ghcr.io/ literal
		// would trip the "container image literal" regex without this allowlist; it is
		// extended in the SAME commit as the const, mirroring the orchestrate/memory.go
		// precedent (Pitfall 5).
		// orchestrate/websafe.go: the villa-websafe
		// MANAGED-SERVICE base-image literal (gcr.io/distroless/static-debian12@sha256:…)
		// lives here, the SAME category as openWebUIImage / qdrantImage / searxngImage
		// NOT a GPU-backend token. The gcr.io/ distroless literal would trip the "container
		// image literal" regex without this allowlist; it is extended in the SAME commit as
		// the const, mirroring the orchestrate/searxng.go precedent (Pitfall 5).
		// orchestrate/extract.go: the villa-extract MANAGED-SERVICE image literal
		// (docker.io/apache/tika@sha256:…, ADR-0033) lives here, the SAME category as
		// openWebUIImage / qdrantImage / searxngImage — NOT a GPU-backend token. The
		// docker.io/ literal would trip the "container image literal" regex without
		// this allowlist; it is extended in the SAME commit as the const, mirroring the
		// orchestrate/searxng.go precedent (Pitfall 5).
		return strings.HasPrefix(rel, "inference/") ||
			rel == "detect/gpu_amd.go" ||
			rel == "orchestrate/memory.go" ||
			rel == "orchestrate/searxng.go" ||
			rel == "orchestrate/websafe.go" ||
			rel == "orchestrate/extract.go"
	}

	// exemptPatterns is the per-pattern allowlist: a file listed here is exempt
	// from the named patterns only and is walked for every other one.
	// orchestrate/image.go: the villa-image MANAGED-SERVICE image literal
	// (localhost/villa-image:…@sha256:…, ADR-0052) lives here, the
	// same category as searxngImage. Its device access and its sd-server flags come
	// from the seam (inference.ImageGPUAccess, ImageServerArgs), so the image
	// literal is the only pattern this entry exempts: a device-args, flag, podman or
	// GOOS literal in that file still fails the gate.
	exemptPatterns := map[string][]string{
		"orchestrate/image.go": {"container image literal"},
	}
	patternsFor := func(rel string) map[string]*regexp.Regexp {
		exempt := exemptPatterns[rel]
		if len(exempt) == 0 {
			return patterns
		}
		pats := make(map[string]*regexp.Regexp, len(patterns))
		for label, re := range patterns {
			if !slices.Contains(exempt, label) {
				pats[label] = re
			}
		}
		return pats
	}

	err := filepath.Walk(internalRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !isGoSource(path, info) {
			return nil
		}
		rel, relErr := filepath.Rel(internalRoot, path)
		if relErr != nil {
			return relErr
		}
		if isSeam(filepath.ToSlash(rel)) {
			return nil
		}
		return matchFile(internalRoot, path, patternsFor(filepath.ToSlash(rel)), func(rel, label string) {
			t.Errorf("seam leak in %s: imperative backend pattern %q matched outside the seam (move it into internal/inference/ or internal/detect/gpu_amd.go)", rel, label)
		})
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}

	// --- Walk 2: cmd/villa (the cmd-tier backend-marker guard) -------------------
	// The cmd/villa tier is the OS-orchestration layer that LEGITIMATELY invokes
	// podman (lifecycle up/down/logs, uninstall volume rm — fixed-arg, never a shell).
	// So the "podman invocation" pattern does NOT apply here. What MUST stay out of
	// cmd/villa is any INFERENCE-BACKEND assumption — a platform branch, a container
	// IMAGE/DEVICE literal, or a raw backend MARKER token (ROCm0/HSA-override/fault)
	// so the Plan-02 `cmd/villa/backend.go` noun (and every sibling) composes the
	// backendswap core + the EXPORTED inference prove primitives WITHOUT retyping a
	// backend literal. This makes the cmd-tier literal-free property a COMMITTED
	// regression test, not merely the one-shot 08-02 acceptance grep.
	cmdPatterns := map[string]*regexp.Regexp{
		"runtime.GOOS / GOOS branch": patterns["runtime.GOOS / GOOS branch"],
		"container image literal":    patterns["container image literal"],
		"container device args":      patterns["container device args"],
		// Raw backend MARKER literals: the ROCm residency token, the HSA override env,
		// and the memory-access-fault marker MUST live behind the inference seam
		// (backend_rocm.go), never in a cmd/villa caller.
		"backend marker literal": regexp.MustCompile(`ROCm0|HSA_OVERRIDE_GFX_VERSION|Memory access fault`),
		// coding-mode flag literals: the cmd-tier guard. The Plan-02
		// cmd/villa/coding-mode.go noun composes the codingmode core + the orchestrate
		// render delta WITHOUT retyping --jinja / --cache-reuse / sampling — those land
		// only in backend_*.go. This key is added to cmdPatterns EXPLICITLY (cmdPatterns
		// selectively copies named keys and does NOT inherit new patterns entries), so the
		// cmd/villa walk is a REAL guarantee, not a vacuous one (SC1).
		"coding-mode and speculation llama-server flags": seamFlagPattern(),
	}

	cmdRoot := "../../cmd/villa" // relative to internal/inference
	err = filepath.Walk(cmdRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !isGoSource(path, info) {
			return nil
		}
		// cmd/villa has no seam files — every non-test .go is gated.
		return matchFile(cmdRoot, path, cmdPatterns, func(rel, label string) {
			t.Errorf("cmd-tier seam leak in cmd/villa/%s: backend pattern %q matched (keep inference-backend literals behind internal/inference/ or internal/detect/gpu_amd.go)", rel, label)
		})
	})
	if err != nil {
		t.Fatalf("walk cmd/villa: %v", err)
	}

	// --- Walk 2b: cmd/villa coding-flag guard is a REAL assertion (SC1) ----------
	// Prove the cmdPatterns set actually FORBIDS a coding-mode flag leak in a
	// cmd/villa-shaped source (not just that the key is present). A synthetic
	// cmd/villa fixture carrying `--jinja` MUST be caught by the cmd-tier pattern;
	// this guards against a future refactor that drops the cmdPatterns key and
	// silently re-opens the Plan-02 cmd/villa/coding-mode.go leak path.
	cmdLeakFixture := `package main
func render() []string { return []string{"llama-server", "--jinja", "--cache-reuse", "256"} }
`
	if !cmdPatterns["coding-mode and speculation llama-server flags"].MatchString(cmdLeakFixture) {
		t.Errorf("cmd-tier coding-flag guard FAILED to catch a --jinja leak in a cmd/villa fixture (SC1 regression): the cmdPatterns key is vacuous")
	}
}

// TestROCmMarkerPresence is the POSITIVE grep-gate: the ROCm backend's
// privilege/residency literals MUST live in backend_rocm.go (the seam), so a refactor
// that drops or relocates them fails CI. It gates on "ROCm0" (NOT "ggml_cuda" — that
// init prefix is SHARED with the CUDA path and would not distinguish a dropped ROCm
// descriptor), plus the HSA override env and the /dev/kfd device — the two imperative
// ROCm-only tokens. This is the dual of TestSeamGrepGate: the negative gate keeps these
// literals OUT of callers; this one keeps them IN the seam.
func TestROCmMarkerPresence(t *testing.T) {
	data, err := os.ReadFile("backend_rocm.go")
	if err != nil {
		t.Fatalf("read backend_rocm.go: %v", err)
	}
	src := string(data)
	for _, want := range []string{"ROCm0", "HSA_OVERRIDE_GFX_VERSION", "/dev/kfd"} {
		if !strings.Contains(src, want) {
			t.Errorf("backend_rocm.go is missing required ROCm marker %q (the seam must hold it)", want)
		}
	}
}

// keptCPURuntimePin is the one string naming the removed runtime that villa still
// ships, and the gate allows it verbatim: the image villa-embed and villa-rerank run
// llama-server from, the kyuz0 toolbox, on the CPU with no device. Moving it is a pin
// move, which needs a signed manifest, so the gate names the digest and a move to
// another digest of the same tag fails it too.
const keptCPURuntimePin = "docker.io/kyuz0/amd-strix-halo-toolboxes:vulkan-radv@sha256:521fd5994e73d40d9af168a81f560ebb13590c060ee0ea62262388ef3ecfc5ab"

// removedRuntimeMarker matches any spelling of the removed GPU runtime or its
// driver, in any case.
var removedRuntimeMarker = regexp.MustCompile(`(?i)vulkan|radv`) // ADR-0048

// historicalRecordFiles are whole fixture files that hold data a host wrote while the
// removed runtime was live, named by exact slash path from the repo root. They are
// ADR-0048 historical record: villa's stores are append-only and survive an upgrade,
// so the readers must keep loading them, and a test needs a real one. A new entry is
// a reviewed change to this list, with its reason; there is no pattern.
var historicalRecordFiles = map[string]string{
	"internal/benchstore/testdata/historical-reports.jsonl": "stored bench reports (single and ab) whose backend is the removed name; " +
		"benchstore.Load, `bench --list` and the dashboard Benchmarks panel must keep reading them",
}

// frozenContractKeys are JSON key names a byte-frozen `--json` contract still carries
// after ADR-0048 removed the probes behind them (always typed Unknown), allowed as the
// exact quoted key, in the named file only. Go source cites ADR-0048 on the line.
var frozenContractKeys = map[string][]string{
	"cmd/villa/testdata/detect.golden.json": {`"vulkan_icd_path"`, `"vulkan_device"`}, // ADR-0048
}

// removedRuntimeLeaks returns each line of src that names the removed runtime, as
// "line: text". Two kinds of line are allowed. A line that cites ADR-0048 is
// history: the decision itself, a removed backend name that migrates, a
// measurement taken before the move. The kept CPU-runtime pin is allowed as that
// exact string and nothing looser. frozenKeys are exact strings the file's
// contract still carries (frozenContractKeys).
func removedRuntimeLeaks(src string, frozenKeys ...string) []string {
	var leaks []string
	for i, line := range strings.Split(src, "\n") {
		if strings.Contains(line, "ADR-0048") {
			continue
		}
		scrubbed := strings.ReplaceAll(line, keptCPURuntimePin, "")
		for _, key := range frozenKeys {
			scrubbed = strings.ReplaceAll(scrubbed, key, "")
		}
		if removedRuntimeMarker.MatchString(scrubbed) {
			leaks = append(leaks, fmt.Sprintf("%d: %s", i+1, strings.TrimSpace(line)))
		}
	}
	return leaks
}

// removedRuntimeLeaksUnder walks every regular file under root, source, test and
// testdata alike, and returns each leak as "path:line: text".
func removedRuntimeLeaksUnder(root string) ([]string, error) {
	var leaks []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// rel is the path from the repo root ("../.." above the walked roots). A path
		// outside it, a planted temp dir, never matches an allowlist entry.
		rel, relErr := filepath.Rel("../..", path)
		rel = filepath.ToSlash(rel)
		if _, ok := historicalRecordFiles[rel]; ok && relErr == nil {
			return nil
		}
		for _, leak := range removedRuntimeLeaks(string(data), frozenContractKeys[rel]...) {
			leaks = append(leaks, filepath.ToSlash(path)+":"+leak)
		}
		return nil
	})
	return leaks, err
}

// TestNoRemovedGPURuntimeMarker is ADR-0048's end state: no unit runs the removed
// runtime, so no file under internal/ or cmd/villa names it. A device token, a log
// prefix, a driver name, help text or a test fixture that names it is that path
// coming back, and fails the build. History lines cite ADR-0048; the one kept pin
// is allowed verbatim.
func TestNoRemovedGPURuntimeMarker(t *testing.T) {
	for _, root := range []string{"../../internal", "../../cmd/villa"} {
		leaks, err := removedRuntimeLeaksUnder(root)
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
		for _, leak := range leaks {
			t.Errorf("removed-runtime marker outside history: %s", leak)
		}
	}
}

// TestRemovedRuntimeAllowlistsNameRealFiles guards the exact-path allowlists
// (ADR-0048): an entry for a file that no longer exists is a stale exemption that
// would silently cover a file re-created at that path.
func TestRemovedRuntimeAllowlistsNameRealFiles(t *testing.T) {
	var paths []string
	for p := range historicalRecordFiles {
		paths = append(paths, p)
	}
	for p := range frozenContractKeys {
		paths = append(paths, p)
	}
	for _, p := range paths {
		if _, err := os.Stat(filepath.Join("../..", filepath.FromSlash(p))); err != nil {
			t.Errorf("allowlist entry %q: %v", p, err)
		}
	}
}

// TestRemovedRuntimeGateCatchesAPlantedMarker proves the gate is not vacuous: a
// marker planted in a file under a walked root is reported, in Go source and in a
// fixture alike, and so is the kept pin's tag on its own; a line citing the
// decision and the exact kept pin are not.
func TestRemovedRuntimeGateCatchesAPlantedMarker(t *testing.T) {
	marker := "Vul" + "kan0"
	tag := "vul" + "kan-r" + "adv"
	dir := t.TempDir()
	files := map[string]string{
		"leak.go":      "package x\n\nconst device = \"" + marker + "\"\n",
		"fixture.txt":  "load_tensors: " + marker + " model buffer size = 1.00 MiB\n",
		"tag.go":       "package x\n\nconst image = \"docker.io/kyuz0/amd-strix-halo-toolboxes:" + tag + "\"\n",
		"history.go":   "package x\n\n// The chat unit ran " + marker + " until " + "ADR-0048" + ".\n",
		"kept_pin.go":  "package x\n\nconst embed = \"" + keptCPURuntimePin + "\"\n",
		"clean.golden": "load_tensors: ROCm0 model buffer size = 1.00 MiB\n",
		// The allowlists name exact repo paths, so the same file names elsewhere leak.
		"historical-reports.jsonl": "{\"backend\":\"" + strings.ToLower(marker) + "\"}\n",
		"detect.golden.json":       "  \"vul" + "kan_device\": {\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	leaks, err := removedRuntimeLeaksUnder(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, leak := range leaks {
		got = append(got, filepath.Base(strings.SplitN(leak, ":", 2)[0]))
	}
	slices.Sort(got)
	if want := []string{"detect.golden.json", "fixture.txt", "historical-reports.jsonl", "leak.go", "tag.go"}; !slices.Equal(got, want) {
		t.Errorf("gate reported %v, want exactly %v (leaks: %q)", got, want, leaks)
	}
}
