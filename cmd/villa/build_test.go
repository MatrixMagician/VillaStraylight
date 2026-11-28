package main

// build_test.go drives `villa build` off-hardware: every host effect is a fake, so
// the table asserts the exit code, what reached the pin store, whether the update
// transaction was asked to move the subsystem, and the argv podman would have run.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/pins"
)

// fakeServiceBuild records what the verb asked of the host.
type fakeServiceBuild struct {
	cfg      config.VillaConfig
	running  bool
	base     string
	current  string
	buildErr error
	digest   string
	moveCode int

	built     bool
	argv      []string
	contextLs []string
	recorded  map[pins.ComponentID]string
	moved     string
}

func (f *fakeServiceBuild) deps() serviceBuildDeps {
	return serviceBuildDeps{
		Build: func(_ context.Context, dir string, argv []string, _ io.Writer) error {
			f.built, f.argv, f.contextLs = true, argv, lsFiles(dir)
			return f.buildErr
		},
		Digest:  func(context.Context, string) (string, error) { return f.digest, nil },
		Base:    func() string { return f.base },
		Current: func(pins.ComponentID) string { return f.current },
		Record: func(id pins.ComponentID, ref string) error {
			if f.recorded == nil {
				f.recorded = map[pins.ComponentID]string{}
			}
			f.recorded[id] = ref
			return nil
		},
		LoadConfig:   func() (config.VillaConfig, error) { return f.cfg, nil },
		StackRunning: func() bool { return f.running },
		Move: func(_ context.Context, _ buildTarget, ref string, _, _ io.Writer) int {
			f.moved = ref
			return f.moveCode
		},
	}
}

// imageTag is the tag villa-image's image builds to.
func imageTag() string {
	tag, _, _ := strings.Cut(orchestrate.ImageServerImage(), "@")
	return tag
}

// TestBuildOutcomes is the verb's contract: an image that was not built, or a
// digest villa cannot trust, records nothing and moves nothing; with the subsystem
// off a trusted digest is recorded for the next install to prove; with it on the
// digest goes live only through the update transaction, whose exit code is the
// verb's, and a stopped stack refuses before any build starts.
func TestBuildOutcomes(t *testing.T) {
	digest := "sha256:" + strings.Repeat("ab", 32)
	built := imageTag() + "@" + digest
	off := config.VillaConfig{}
	on := config.VillaConfig{ImageEnabled: true, ImageModel: "z-image-turbo"}
	base := "registry.example/rocm@sha256:" + strings.Repeat("01", 32)

	cases := []struct {
		name      string
		fake      fakeServiceBuild
		wantExit  int
		wantBuilt bool
		wantRec   string
		wantMoved string
		wantOut   string
		wantErr   string
	}{
		{name: "off: a trusted digest is recorded", fake: fakeServiceBuild{cfg: off, base: base, digest: digest},
			wantExit: exitPass, wantBuilt: true, wantRec: built, wantOut: "villa install --image"},
		{name: "off: a failed build records nothing", fake: fakeServiceBuild{cfg: off, base: base, buildErr: errors.New("dnf failed")},
			wantExit: exitBlocked, wantBuilt: true, wantErr: "nothing recorded"},
		{name: "off: a garbled digest records nothing", fake: fakeServiceBuild{cfg: off, base: base, digest: "sha256:zz"},
			wantExit: exitBlocked, wantBuilt: true, wantErr: "want sha256:<64 hex>"},
		{name: "no ROCm base resolves: nothing is built", fake: fakeServiceBuild{cfg: off, digest: digest},
			wantExit: exitBlocked, wantErr: "backend-rocm-10.0"},
		{name: "on, stack stopped: refused before the build", fake: fakeServiceBuild{cfg: on, base: base, digest: digest},
			wantExit: exitBlocked, wantErr: "the stack is not running"},
		{name: "on, running: moved under the transaction", fake: fakeServiceBuild{cfg: on, running: true, base: base, digest: digest, current: orchestrate.ImageServerImage()},
			wantExit: exitPass, wantBuilt: true, wantMoved: built},
		{name: "on, running: a rolled-back move is the verb's failure", fake: fakeServiceBuild{cfg: on, running: true, base: base, digest: digest, moveCode: exitBlocked},
			wantExit: exitBlocked, wantBuilt: true, wantMoved: built},
		{name: "on, running: the same digest moves nothing", fake: fakeServiceBuild{cfg: on, running: true, base: base, digest: digest, current: built},
			wantExit: exitPass, wantBuilt: true, wantOut: "nothing to move"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := tc.fake
			cmd := &cobra.Command{}
			var out, errOut bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)

			if got := runBuild(cmd, "image", fake.deps()); got != tc.wantExit {
				t.Errorf("exit = %d, want %d\nstdout: %s\nstderr: %s", got, tc.wantExit, out.String(), errOut.String())
			}
			if fake.built != tc.wantBuilt {
				t.Errorf("built = %v, want %v", fake.built, tc.wantBuilt)
			}
			if got := fake.recorded[pins.ImageServer]; got != tc.wantRec {
				t.Errorf("recorded %q, want %q", got, tc.wantRec)
			}
			if fake.moved != tc.wantMoved {
				t.Errorf("moved to %q, want %q", fake.moved, tc.wantMoved)
			}
			if !strings.Contains(out.String(), tc.wantOut) {
				t.Errorf("stdout does not mention %q:\n%s", tc.wantOut, out.String())
			}
			if !strings.Contains(errOut.String(), tc.wantErr) {
				t.Errorf("stderr does not mention %q:\n%s", tc.wantErr, errOut.String())
			}
		})
	}
}

// TestBuildBuildsOnTheResolvedROCmBase freezes the argv and the context podman
// gets: the embedded Containerfile alone, tagged with the vetted reference's tag,
// with BASE set to the backend-rocm-10.0 pin this host resolves.
func TestBuildBuildsOnTheResolvedROCmBase(t *testing.T) {
	base := "registry.example/rocm@sha256:" + strings.Repeat("02", 32)
	fake := fakeServiceBuild{base: base, digest: "sha256:" + strings.Repeat("cd", 32)}
	cmd := &cobra.Command{}
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if got := runBuild(cmd, "image", fake.deps()); got != exitPass {
		t.Fatalf("exit = %d, want %d", got, exitPass)
	}
	want := []string{"build", "--tag", imageTag(), "--build-arg", "BASE=" + base, "-f", "Containerfile", "."}
	if !slices.Equal(fake.argv, want) {
		t.Errorf("argv = %v, want %v", fake.argv, want)
	}
	if !slices.Equal(fake.contextLs, []string{"Containerfile"}) {
		t.Errorf("build context = %v, want the Containerfile alone", fake.contextLs)
	}
}

// TestBuildRefusesASubsystemWithNoImage: an argument that names no villa-built
// image is refused with the list of ones that do, and nothing is built.
func TestBuildRefusesASubsystemWithNoImage(t *testing.T) {
	for _, arg := range []string{"memory", "qdrant", "sandbox"} {
		fake := fakeServiceBuild{base: "b", digest: "sha256:" + strings.Repeat("ee", 32)}
		cmd := &cobra.Command{}
		var errOut bytes.Buffer
		cmd.SetOut(io.Discard)
		cmd.SetErr(&errOut)
		if got := runBuild(cmd, arg, fake.deps()); got != exitBlocked {
			t.Errorf("%s: exit = %d, want %d", arg, got, exitBlocked)
		}
		if fake.built || !strings.Contains(errOut.String(), "image") {
			t.Errorf("%s: built=%v, stderr %q does not list the buildable subsystems", arg, fake.built, errOut.String())
		}
	}
}

// TestBuildContextIsNotInTheRAMTmpfs: the context lands under the user cache, not
// os.TempDir, which is a RAM tmpfs on the hosts villa targets.
func TestBuildContextIsNotInTheRAMTmpfs(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	root := buildTempRoot()
	if root == "" || strings.HasPrefix(root, os.TempDir()+"/villa") {
		t.Errorf("buildTempRoot() = %q, want a directory under the user cache", root)
	}
}

// TestBuildVerbIsRegistered guards the wiring.
func TestBuildVerbIsRegistered(t *testing.T) {
	for _, c := range newRoot().Commands() {
		if c.Name() == "build" {
			return
		}
	}
	t.Fatal("`villa build` is not registered on the root command")
}
