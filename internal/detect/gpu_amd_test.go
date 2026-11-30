package detect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDriNodesFromFixture builds a fake /dev/dri from the captured listing and
// asserts a positive node count.
func TestDriNodesFromFixture(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"card1", "renderD128"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	names, count := driNodes(dir)
	if !count.Known {
		t.Fatalf("driNodes: Known=false")
	}
	if count.Value != 2 {
		t.Errorf("driNodes: count=%d, want 2", count.Value)
	}
	if len(names) != 2 {
		t.Errorf("driNodes: names=%v, want 2 entries", names)
	}
}

// TestDriNodesEmptyIsKnownAbsent asserts the contract: a readable-but-empty
// /dev/dri is a CONFIDENT known-absence (KnownInt(0)) — distinct from "could not
// enumerate" — so PRE-01 can BLOCK-FAIL on a genuinely invisible iGPU.
func TestDriNodesEmptyIsKnownAbsent(t *testing.T) {
	_, count := driNodes(t.TempDir())
	if !count.Known {
		t.Errorf("driNodes(empty dir): Known=false, want a confident known-absence (0)")
	}
	if count.Value != 0 {
		t.Errorf("driNodes(empty dir): Value=%d, want 0", count.Value)
	}
}

// TestDriNodesUnreadableYieldsUnknown asserts that an absent/unreadable /dev/dri
// root is Unknown ("could not enumerate") — distinct from empty — so PRE-01
// downgrades to WARN per rather than a false block.
func TestDriNodesUnreadableYieldsUnknown(t *testing.T) {
	_, count := driNodes(filepath.Join(t.TempDir(), "does-not-exist"))
	if count.Known {
		t.Errorf("driNodes(unreadable root): Known=true, want Unknown")
	}
}

// TestParseROCmGPUAgentFromFixture is the regression: rocminfo output contains
// several "gfx"-bearing lines (the ISA name "amdgcn-amd-amdhsa--gfx1151" and an
// ISA block with its own "Name:" key), and the CPU agent's Marketing Name comes
// first. The parser must anchor on the agent's bare "Name: gfx1151" field, return
// exactly "gfx1151", never an ISA token, and name the iGPU by THAT agent's
// Marketing Name, never the CPU's.
func TestParseROCmGPUAgentFromFixture(t *testing.T) {
	out, err := os.ReadFile("testdata/rocminfo-present.txt")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	name, gfx := parseROCmGPUAgent(string(out))
	if !gfx.Known || gfx.Value != "gfx1151" {
		t.Errorf("gfx id = %+v, want Known bare \"gfx1151\" (not an ISA token)", gfx)
	}
	if !name.Known || name.Value != "AMD Radeon 8060S Graphics" {
		t.Errorf("iGPU name = %+v, want Known \"AMD Radeon 8060S Graphics\" (the GPU agent, not the CPU)", name)
	}
}

func TestIsGfxTargetID(t *testing.T) {
	cases := map[string]bool{
		"gfx1151":                    true,
		"gfx900":                     true,
		"amdgcn-amd-amdhsa--gfx1151": false, // ISA name with a prefix
		"gfx":                        false, // no digits
		"gfx1151 ":                   false, // trailing junk (callers Trim, but guard anyway)
		"GFX1151":                    false, // case-sensitive bare token
		"":                           false,
	}
	for in, want := range cases {
		if got := isGfxTargetID(in); got != want {
			t.Errorf("isGfxTargetID(%q) = %v, want %v", in, got, want)
		}
	}
}

// TestParseROCmGPUAgentGarbageYieldsUnknown: with no bare gfx Name there is no
// GPU agent, so both values are typed Unknown with the raw captured, and a CPU
// agent's Marketing Name is never borrowed as the iGPU name.
func TestParseROCmGPUAgentGarbageYieldsUnknown(t *testing.T) {
	name, gfx := parseROCmGPUAgent("Name: amdgcn-amd-amdhsa--gfx1151\nMarketing Name: AMD Ryzen AI Max+ PRO 395\nName: not-a-gfx\n")
	if gfx.Known {
		t.Errorf("gfx id (no bare gfx Name): Known=true (%q), want Unknown", gfx.Value)
	}
	if name.Known {
		t.Errorf("iGPU name (no GPU agent): Known=true (%q), want Unknown", name.Value)
	}
	if name.Raw == "" || gfx.Raw == "" {
		t.Errorf("raw not captured: name %+v, gfx %+v", name, gfx)
	}
}

// TestRocmAbsentNeverPanics asserts rocmPresent yields a typed Bool (not a
// panic) regardless of whether rocminfo is installed on the test host. On this
// dev box rocminfo is absent (rocminfo-absent.txt fixture), so we expect a
// confident Known=false; on a box with rocminfo it would be Known=true. Either
// way it must be Known (informational, never Unknown) and never panic.
func TestRocmAbsentNeverPanics(t *testing.T) {
	got := rocmPresent()
	if !got.Known {
		t.Errorf("rocmPresent: Known=false, want a confident true/false")
	}
}

// TestRocmImagePolicyOK asserts rocmImagePolicyOK recognizes the rocm-10.0 image as
// pinned-stable (Pitfall 3 — honest rocm_readiness.image_policy_ok), the
// rocm7-nightlies tag stays a confident KnownBool(false), and an unrecognized image,
// a tag ADR-0048 removed included, degrades to UnknownBool (never a false confident
// verdict).
func TestRocmImagePolicyOK(t *testing.T) {
	for _, tag := range []string{"rocm-7.2.4", "rocm-6.4.4", "rocm-6.4.4-rocwmma"} {
		t.Run(tag+" is no longer recognized", func(t *testing.T) {
			if got := rocmImagePolicyOK("docker.io/kyuz0/x:" + tag + "@sha256:abc"); got.Known {
				t.Errorf("%s → Known=%v Value=%v, want UnknownBool", tag, got.Known, got.Value)
			}
		})
	}
	t.Run("rocm-10.0 is pinned stable (ADR-0022)", func(t *testing.T) {
		got := rocmImagePolicyOK("docker.io/kyuz0/x:rocm-10.0@sha256:abc")
		if !got.Known || !got.Value {
			t.Errorf("rocm-10.0 → Known=%v Value=%v, want KnownBool(true)", got.Known, got.Value)
		}
	})
	t.Run("rocm7-nightlies stays denied", func(t *testing.T) {
		got := rocmImagePolicyOK("docker.io/kyuz0/x:rocm7-nightlies@sha256:bad")
		if !got.Known || got.Value {
			t.Errorf("rocm7-nightlies → Known=%v Value=%v, want KnownBool(false)", got.Known, got.Value)
		}
	})
	t.Run("unrecognized image stays Unknown", func(t *testing.T) {
		got := rocmImagePolicyOK("docker.io/kyuz0/x:rocm-9.9.9@sha256:huh")
		if got.Known {
			t.Errorf("unrecognized image → Known=true, want UnknownBool")
		}
	})
}

// TestDeviceAccessKnownTrue asserts read+write access to an existing, permissive
// file yields a confident KnownBool(true) naming the path.
func TestDeviceAccessKnownTrue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kfd")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := deviceAccess(path)
	if !got.Known || !got.Value {
		t.Errorf("deviceAccess(accessible file): got %+v, want KnownBool(true)", got)
	}
	if got.Source != path {
		t.Errorf("deviceAccess(accessible file): Source=%q, want %q", got.Source, path)
	}
}

// TestDeviceAccessDenied asserts a file with no permission bits yields a
// confident KnownBool(false) with the AccessDenied reason. Root bypasses file
// mode bits entirely, so this case is meaningless (and unreliable) under euid 0.
func TestDeviceAccessDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file mode bits")
	}
	path := filepath.Join(t.TempDir(), "kfd")
	if err := os.WriteFile(path, nil, 0o000); err != nil {
		t.Fatal(err)
	}
	got := deviceAccess(path)
	if got.Known != true || got.Value {
		t.Fatalf("deviceAccess(no-perm file): got %+v, want a confident KnownBool(false)", got)
	}
	if !strings.HasSuffix(got.Source, AccessDenied) {
		t.Errorf("deviceAccess(no-perm file): Source=%q, want suffix %q", got.Source, AccessDenied)
	}
}

// TestDeviceAccessAbsent asserts a missing path yields a confident
// KnownBool(false) with the AccessAbsent reason, distinct from AccessDenied — so
// PRE-08 can point remediation at the driver rather than at group membership.
func TestDeviceAccessAbsent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist")
	got := deviceAccess(path)
	if !got.Known || got.Value {
		t.Fatalf("deviceAccess(missing path): got %+v, want a confident KnownBool(false)", got)
	}
	if !strings.HasSuffix(got.Source, AccessAbsent) {
		t.Errorf("deviceAccess(missing path): Source=%q, want suffix %q", got.Source, AccessAbsent)
	}
}

// TestRenderNodeAccessEmptyDirIsKnownAbsent mirrors driNodes' contract: a
// readable-but-empty root is a confident known-absence, not Unknown.
func TestRenderNodeAccessEmptyDirIsKnownAbsent(t *testing.T) {
	got := renderNodeAccess(t.TempDir())
	if !got.Known || got.Value {
		t.Errorf("renderNodeAccess(empty dir): got %+v, want a confident KnownBool(false)", got)
	}
	if !strings.HasSuffix(got.Source, AccessAbsent) {
		t.Errorf("renderNodeAccess(empty dir): Source=%q, want suffix %q", got.Source, AccessAbsent)
	}
}

// TestRenderNodeAccessFindsAccessibleNode asserts an accessible renderD128 node
// yields KnownBool(true) naming that exact node.
func TestRenderNodeAccessFindsAccessibleNode(t *testing.T) {
	dir := t.TempDir()
	node := filepath.Join(dir, "renderD128")
	if err := os.WriteFile(node, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := renderNodeAccess(dir)
	if !got.Known || !got.Value {
		t.Errorf("renderNodeAccess(accessible node): got %+v, want KnownBool(true)", got)
	}
	if got.Source != node {
		t.Errorf("renderNodeAccess(accessible node): Source=%q, want %q", got.Source, node)
	}
}

// TestRenderNodeAccessUnreadableRootIsUnknown asserts a non-existent DRI root
// degrades to Unknown (could not enumerate), not a confident false — mirroring
// driNodes' unreadable-root case.
func TestRenderNodeAccessUnreadableRootIsUnknown(t *testing.T) {
	got := renderNodeAccess(filepath.Join(t.TempDir(), "does-not-exist"))
	if got.Known {
		t.Errorf("renderNodeAccess(unreadable root): Known=true, want Unknown")
	}
}

// TestTheResolvedROCmImageIsTheDefault: readiness scores the image the default ROCm
// backend runs, which ADR-0022 moved to the rocm-10.0 channel.
func TestTheResolvedROCmImageIsTheDefault(t *testing.T) {
	if got := resolvedROCmImage(); got != rocm100ImageTag {
		t.Errorf("resolvedROCmImage() = %q, want %q", got, rocm100ImageTag)
	}
}
