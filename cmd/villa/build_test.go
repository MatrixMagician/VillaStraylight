package main

// build_test.go drives `villa build` off-hardware: every host effect is a fake, so
// the table asserts the exit code, what reached the pin store, whether the update
// transaction was asked to move the subsystem, and the argv podman would have run.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/doctor"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/pins"
	"github.com/MatrixMagician/VillaStraylight/internal/pinstate"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
	"github.com/MatrixMagician/VillaStraylight/internal/updateflow"
)

// imageStore is a fake podman image store with podman's naming rules, measured on
// the dev host: a build or tag onto a name moves the name, an image left with no
// name in its repository cannot be reached by reference, and a digest reference
// resolves on repository plus digest with the tag ignored.
type imageStore struct {
	names  map[string]string // repo:tag -> digest
	builds int
}

func (s *imageStore) set(name, digest string) {
	if s.names == nil {
		s.names = map[string]string{}
	}
	s.names[name] = digest
}

// build gives the image a new digest and points the --tag name at it.
func (s *imageStore) build(argv []string) {
	s.builds++
	i := slices.Index(argv, "--tag")
	s.set(argv[i+1], "sha256:"+strings.Repeat(fmt.Sprintf("%x", s.builds), 64))
}

func (s *imageStore) exists(ref string) (bool, error) {
	if _, ok := s.names[ref]; ok {
		return true, nil
	}
	_, digest, ok := strings.Cut(ref, "@")
	if !ok {
		return false, nil
	}
	for name, d := range s.names {
		if d == digest && imageRepo(name) == imageRepo(ref) {
			return true, nil
		}
	}
	return false, nil
}

// fakeServiceBuild records what the verb asked of the host.
type fakeServiceBuild struct {
	cfg      config.VillaConfig
	running  bool
	base     string
	current  map[pins.ComponentID]string
	store    imageStore
	buildErr error
	moveCode int
	// garble replaces the digest podman reports.
	garble string

	built     bool
	argv      []string
	contextLs []string
	recorded  map[pins.ComponentID]string
	moved     string
	absent    bool
}

func (f *fakeServiceBuild) deps() serviceBuildDeps {
	return serviceBuildDeps{
		Build: func(_ context.Context, dir string, argv []string, _ io.Writer) error {
			f.built, f.argv, f.contextLs = true, argv, lsFiles(dir)
			if f.buildErr != nil {
				return f.buildErr
			}
			f.store.build(argv)
			return nil
		},
		Digest: func(_ context.Context, name string) (string, error) {
			if f.garble != "" {
				return f.garble, nil
			}
			return f.store.names[name], nil
		},
		Tag: func(_ context.Context, src, dst string) error {
			f.store.set(dst, f.store.names[src])
			return nil
		},
		Exists:  f.store.exists,
		Base:    func() string { return f.base },
		Current: func(id pins.ComponentID) string { return f.current[id] },
		Record: func(id pins.ComponentID, ref string) error {
			if f.recorded == nil {
				f.recorded = map[pins.ComponentID]string{}
			}
			f.recorded[id] = ref
			return nil
		},
		LoadConfig:   func() (config.VillaConfig, error) { return f.cfg, nil },
		StackRunning: func() bool { return f.running },
		Move: func(_ context.Context, _ buildTarget, ref string, absent bool, _, _ io.Writer) int {
			f.moved, f.absent = ref, absent
			return f.moveCode
		},
	}
}

// imageTag is the tag villa-image's image builds to.
func imageTag() string {
	tag, _, _ := strings.Cut(orchestrate.ImageServerImage(), "@")
	return tag
}

// builtRef is the reference the n-th build in a fresh imageStore records: the vetted
// tag suffixed with the digest's first 12 hex, at that digest.
func builtRef(n int) string {
	hex := strings.Repeat(fmt.Sprintf("%x", n), 64)
	return imageTag() + "-" + hex[:12] + "@sha256:" + hex
}

// TestBuildOutcomes is the verb's contract: an image that was not built, or a
// digest villa cannot trust, records nothing and moves nothing; with the subsystem
// off a trusted digest is recorded for the next install to prove; with it on the
// digest goes live only through the update transaction, whose exit code is the
// verb's, and a stopped stack refuses before any build starts.
func TestBuildOutcomes(t *testing.T) {
	off := config.VillaConfig{}
	on := config.VillaConfig{ImageEnabled: true, ImageModel: "z-image-turbo"}
	base := "registry.example/rocm@sha256:" + strings.Repeat("01", 32)
	held := "sha256:" + strings.Repeat("aa", 32)
	current := map[pins.ComponentID]string{pins.ImageServer: imageTag() + "@" + held}
	store := func() imageStore { return imageStore{names: map[string]string{imageTag(): held}} }
	vetted := map[pins.ComponentID]string{pins.ImageServer: orchestrate.ImageServerImage()}

	cases := []struct {
		name       string
		fake       fakeServiceBuild
		wantExit   int
		wantBuilt  bool
		wantRec    string
		wantMoved  string
		wantAbsent bool
		wantOut    string
		wantErr    string
	}{
		{name: "off: a trusted digest is recorded", fake: fakeServiceBuild{cfg: off, base: base},
			wantExit: exitPass, wantBuilt: true, wantRec: builtRef(1), wantOut: "villa install --image"},
		{name: "off: a failed build records nothing", fake: fakeServiceBuild{cfg: off, base: base, buildErr: errors.New("dnf failed")},
			wantExit: exitBlocked, wantBuilt: true, wantErr: "nothing recorded"},
		{name: "off: a garbled digest records nothing", fake: fakeServiceBuild{cfg: off, base: base, garble: "sha256:zz"},
			wantExit: exitBlocked, wantBuilt: true, wantErr: "want sha256:<64 hex>"},
		{name: "no ROCm base resolves: nothing is built", fake: fakeServiceBuild{cfg: off},
			wantExit: exitBlocked, wantErr: "backend-rocm-10.0"},
		{name: "on, stack stopped: refused before the build", fake: fakeServiceBuild{cfg: on, base: base},
			wantExit: exitBlocked, wantErr: "the stack is not running"},
		{name: "on, running: moved under the transaction", fake: fakeServiceBuild{cfg: on, running: true, base: base, store: store(), current: current},
			wantExit: exitPass, wantBuilt: true, wantMoved: builtRef(1)},
		{name: "on, running: a rolled-back move is the verb's failure", fake: fakeServiceBuild{cfg: on, running: true, base: base, store: store(), current: current, moveCode: exitBlocked},
			wantExit: exitBlocked, wantBuilt: true, wantMoved: builtRef(1)},
		{name: "on, running: the same digest moves nothing", fake: fakeServiceBuild{cfg: on, running: true, base: base,
			current: map[pins.ComponentID]string{pins.ImageServer: imageTag() + "@sha256:" + strings.Repeat("1", 64)}},
			wantExit: exitPass, wantBuilt: true, wantOut: "nothing to move"},
		// The upgrade case: the vetted digest is the dev host's build, so this host
		// holds no image the current pin names. The build proceeds, and the move skips
		// proving a current state no unit can be running.
		{name: "on, running, current image absent: moved without the pre-check", fake: fakeServiceBuild{cfg: on, running: true, base: base, current: vetted},
			wantExit: exitPass, wantBuilt: true, wantMoved: builtRef(1), wantAbsent: true, wantOut: "is not on this host"},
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
			if fake.moved != tc.wantMoved || fake.absent != tc.wantAbsent {
				t.Errorf("moved to %q (current absent %v), want %q (%v)", fake.moved, fake.absent, tc.wantMoved, tc.wantAbsent)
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

// TestAFailedMoveRestoresAnImageTheHostStillHolds: a rebuild must leave the image
// it supersedes reachable, because a move whose new state fails its proof restores
// the prior unit, and podman resolves that unit's reference only while some name in
// the repository still points at its digest. Two builds run through the real move
// (buildMove over updateflow); the second one's proof fails, and the unit the
// rollback writes back must name an image the store still resolves.
func TestAFailedMoveRestoresAnImageTheHostStillHolds(t *testing.T) {
	const unit = "villa-image.container"
	fake := fakeServiceBuild{cfg: config.VillaConfig{ImageEnabled: true, ImageModel: "z-image-turbo"}, running: true,
		base: "registry.example/rocm@sha256:" + strings.Repeat("03", 32)}
	pin := orchestrate.ImageServerImage()
	onDisk := "Image=" + pin
	proveNew := updateflow.Proof{Status: updateflow.ProofPass}
	pass := func(context.Context, subsystem.Kind) updateflow.Proof {
		return updateflow.Proof{Status: updateflow.ProofPass}
	}
	fd := updateflow.Deps{
		ProveCurrent: pass,
		CaptureState: func(subsystem.Kind) (updateflow.Capture, error) {
			return updateflow.Capture{Refs: map[string]string{string(pins.ImageServer): pin}, Units: map[string][]byte{unit: []byte(onDisk)}}, nil
		},
		Pull: func(context.Context, map[string]string) error { return errors.New("a villa-built image was pulled") },
		Mutate: func(_ context.Context, _ subsystem.Kind, refs map[string]string) ([]string, error) {
			pin = refs[string(pins.ImageServer)]
			onDisk = "Image=" + pin
			return []string{"villa-image.service"}, nil
		},
		ProveNew: func(context.Context, subsystem.Kind) updateflow.Proof { return proveNew },
		Restore: func(_ context.Context, _ subsystem.Kind, c updateflow.Capture, _ []string) error {
			pin, onDisk = c.Refs[string(pins.ImageServer)], string(c.Units[unit])
			return nil
		},
		ProveRestored: func(context.Context, subsystem.Kind) updateflow.Proof {
			if ok, _ := fake.store.exists(strings.TrimPrefix(onDisk, "Image=")); !ok {
				return updateflow.Proof{Status: updateflow.ProofFail, Detail: "the restored unit names an image podman cannot resolve"}
			}
			return updateflow.Proof{Status: updateflow.ProofPass}
		},
		Commit: func(subsystem.Kind, map[string]string, pinstate.Previous) error { return nil },
	}
	d := fake.deps()
	d.Current = func(pins.ComponentID) string { return pin }
	d.Move = func(ctx context.Context, bt buildTarget, ref string, absent bool, out, errOut io.Writer) int {
		return buildMove(ctx, fd, bt, ref, absent, out, errOut)
	}
	cmd := &cobra.Command{}
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	if got := runBuild(cmd, "image", d); got != exitPass {
		t.Fatalf("first build: exit %d, want a committed move\n%s%s", got, out.String(), errOut.String())
	}
	first := pin
	proveNew = updateflow.Proof{Status: updateflow.ProofFail, Detail: "no ROCm device"}
	if got := runBuild(cmd, "image", d); got != exitBlocked {
		t.Fatalf("second build: exit %d, want a rolled-back move\n%s%s", got, out.String(), errOut.String())
	}
	if onDisk != "Image="+first {
		t.Fatalf("the rollback wrote %q, want the first build's unit naming %s", onDisk, first)
	}
	if ok, _ := fake.store.exists(first); !ok {
		t.Errorf("the restored unit names %s, which the store no longer resolves (names: %v)", first, fake.store.names)
	}
	if strings.Contains(errOut.String(), "INCOMPLETE") || strings.Contains(errOut.String(), "did not fully complete") {
		t.Errorf("the rollback reported incomplete:\n%s", errOut.String())
	}
}

// TestCheckBuiltImagesNamesTheVoiceBuild: villa-stt's image is villa-built too, so
// an absent one is refused with `villa build voice`.
func TestCheckBuiltImagesNamesTheVoiceBuild(t *testing.T) {
	units := []orchestrate.Unit{{Name: "villa-stt.container", Text: "[Container]\nImage=" + orchestrate.WhisperImage() + "\n"}}
	err := checkBuiltImages(units, func(string) (bool, error) { return false, nil })
	if err == nil || !strings.Contains(err.Error(), "villa build voice") || !strings.Contains(err.Error(), "villa-stt.container") {
		t.Errorf("an absent whisper image = %v, want a refusal naming villa-stt.container and `villa build voice`", err)
	}
}

// TestTwoAbsentImagesAreBuiltOneAfterTheOther: with voice and image generation both
// on and neither image on the host, every stack apply renders both units, so the
// first build's move would be refused on the other's absence. That build records
// its pin and names the other build instead of moving; the second build then
// moves, because every image the stack renders is now held.
func TestTwoAbsentImagesAreBuiltOneAfterTheOther(t *testing.T) {
	fake := fakeServiceBuild{
		cfg:     config.VillaConfig{VoiceEnabled: true, ImageEnabled: true, ImageModel: "z-image-turbo"},
		running: true,
		base:    "registry.example/rocm@sha256:" + strings.Repeat("04", 32),
		current: map[pins.ComponentID]string{pins.Whisper: orchestrate.WhisperImage(), pins.ImageServer: orchestrate.ImageServerImage()},
	}
	d := fake.deps()
	d.Record = func(id pins.ComponentID, ref string) error { fake.current[id] = ref; return nil }
	cmd := &cobra.Command{}
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	if got := runBuild(cmd, "voice", d); got != exitPass {
		t.Fatalf("first build: exit %d\n%s%s", got, out.String(), errOut.String())
	}
	if fake.moved != "" {
		t.Errorf("the first build moved to %s; its apply would refuse on the absent image-generation image", fake.moved)
	}
	if ok, _ := fake.store.exists(fake.current[pins.Whisper]); !ok || !strings.Contains(out.String(), "villa build image") {
		t.Errorf("the voice pin %q is not a held image, or the output does not name the next build:\n%s", fake.current[pins.Whisper], out.String())
	}

	if got := runBuild(cmd, "image", d); got != exitPass {
		t.Fatalf("second build: exit %d\n%s%s", got, out.String(), errOut.String())
	}
	if !strings.HasPrefix(fake.moved, imageTag()+"-") || !fake.absent {
		t.Errorf("the second build moved to %q (current absent %v), want its built image without the pre-check", fake.moved, fake.absent)
	}
}

// TestAMoveFromAnAbsentImageSaysTheCurrentStateWentUnproven: the narration of a
// move whose current pin names an absent image must not claim the current state
// passed a proof it was never given.
func TestAMoveFromAnAbsentImageSaysTheCurrentStateWentUnproven(t *testing.T) {
	for _, outcome := range []updateflow.Outcome{updateflow.Committed, updateflow.RolledBackFail, updateflow.RolledBackReject} {
		var out, errOut bytes.Buffer
		printApplyResult(&out, &errOut, updateflow.Result{
			Halted:     outcome != updateflow.Committed,
			Subsystems: []updateflow.SubsystemResult{{Subsystem: subsystem.Image, Outcome: outcome, CurrentNotProven: true}},
		})
		text := out.String() + errOut.String()
		if !strings.Contains(text, "proving current state ............................ skipped") || strings.Contains(text, "proving current state ............................ pass") {
			t.Errorf("%s: narration does not say the current state was skipped:\n%s", outcome, text)
		}
	}
}

// TestBuildBuildsOnTheResolvedROCmBase freezes the argv and the context podman
// gets: the embedded Containerfile alone, built onto the staging tag, with BASE set
// to the backend-rocm-10.0 pin this host resolves; the reference recorded names the
// digest-suffixed tag, which no later build moves.
func TestBuildBuildsOnTheResolvedROCmBase(t *testing.T) {
	base := "registry.example/rocm@sha256:" + strings.Repeat("02", 32)
	fake := fakeServiceBuild{base: base}
	cmd := &cobra.Command{}
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if got := runBuild(cmd, "image", fake.deps()); got != exitPass {
		t.Fatalf("exit = %d, want %d", got, exitPass)
	}
	want := []string{"build", "--tag", imageTag() + "-build", "--build-arg", "BASE=" + base, "-f", "Containerfile", "."}
	if !slices.Equal(fake.argv, want) {
		t.Errorf("argv = %v, want %v", fake.argv, want)
	}
	if !slices.Equal(fake.contextLs, []string{"Containerfile"}) {
		t.Errorf("build context = %v, want the Containerfile alone", fake.contextLs)
	}
	if got := fake.recorded[pins.ImageServer]; got != builtRef(1) {
		t.Errorf("recorded %q, want the digest-suffixed tag %q", got, builtRef(1))
	}
}

// TestCheckBuiltImagesNamesTheBuild: a rendered unit naming a villa-built image the
// store lacks is refused with the unit, the reference and the `villa build` command
// that makes it. Only villa-built images are asked about, since a registry image is
// pulled on start, and a store villa cannot read refuses too.
func TestCheckBuiltImagesNamesTheBuild(t *testing.T) {
	absent := orchestrate.ImageServerImage()
	units := []orchestrate.Unit{
		{Name: "villa-openwebui.container", Text: "[Container]\nImage=ghcr.io/open-webui/open-webui:main@sha256:" + strings.Repeat("0", 64) + "\n"},
		{Name: "villa-image.container", Text: "[Container]\nImage=" + absent + "\n"},
		{Name: "villa.network", Text: "[Network]\n"},
	}
	var asked []string
	exists := func(present bool) func(string) (bool, error) {
		return func(ref string) (bool, error) { asked = append(asked, ref); return present, nil }
	}

	err := checkBuiltImages(units, exists(false))
	if err == nil {
		t.Fatal("an absent villa-built image was not refused")
	}
	for _, want := range []string{"villa-image.container", absent, "villa build image"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not name %q:\n%v", want, err)
		}
	}
	if !slices.Equal(asked, []string{absent}) {
		t.Errorf("asked about %v, want only the villa-built image", asked)
	}
	if err := checkBuiltImages(units, exists(true)); err != nil {
		t.Errorf("a held image was refused: %v", err)
	}
	broken := func(string) (bool, error) { return false, errors.New("podman: no such socket") }
	if err := checkBuiltImages(units, broken); err == nil || !strings.Contains(err.Error(), "no such socket") {
		t.Errorf("an unreadable store = %v, want a refusal carrying the cause", err)
	}
}

// TestDoctorBuiltImagesNamesTheBuildCommand: doctor's seam reports the same units
// the stack apply refuses on, each with the command that builds its image.
func TestDoctorBuiltImagesNamesTheBuildCommand(t *testing.T) {
	ref := orchestrate.ImageServerImage()
	units := []orchestrate.Unit{
		{Name: "villa-openwebui.container", Text: "Image=ghcr.io/open-webui/open-webui:main\n"},
		{Name: "villa-image.container", Text: "[Container]\nImage=" + ref + "\n"},
	}
	got, err := doctorBuiltImages(units, func(string) (bool, error) { return false, nil })
	want := []doctor.BuiltImage{{Unit: "villa-image.container", Ref: ref, Build: "villa build image"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("doctorBuiltImages = %+v, %v; want %+v", got, err, want)
	}
}

// TestBuildRefusesASubsystemWithNoImage: an argument that names no villa-built
// image is refused with the list of ones that do, and nothing is built.
func TestBuildRefusesASubsystemWithNoImage(t *testing.T) {
	for _, arg := range []string{"memory", "qdrant", "sandbox"} {
		fake := fakeServiceBuild{base: "b"}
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

// TestClassifyImageExists: podman exits 1 both for "image not known" (silent) and for
// a config it cannot load (an Error on stderr). Only the silent exit is "absent"; any
// stderr text is a podman problem, never a guess that the image is missing (#498).
func TestClassifyImageExists(t *testing.T) {
	exit1 := exitErrorWithCode(t, 1)
	for _, tc := range []struct {
		name    string
		err     error
		stderr  string
		held    bool
		wantErr string
	}{
		{"held", nil, "", true, ""},
		{"absent", exit1, "", false, ""},
		{"absent trailing newline", exit1, "\n", false, ""},
		{"config failure", exit1, "Failed to obtain podman configuration: parsing containers.conf\n", false, "Failed to obtain podman configuration"},
		{"podman error code", exitErrorWithCode(t, 125), "", false, "exit status 125"},
	} {
		held, err := classifyImageExists("localhost/x:y", tc.err, tc.stderr)
		if held != tc.held || (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: held=%v err=%v, want held=%v err containing %q", tc.name, held, err, tc.held, tc.wantErr)
		}
	}
}

// TestCheckBuiltImagesBlamesPodmanWhenItCannotAnswer: an unreadable store is worded as
// a podman problem and never tells the operator to run `villa build`.
func TestCheckBuiltImagesBlamesPodmanWhenItCannotAnswer(t *testing.T) {
	units := []orchestrate.Unit{{Name: "villa-image.container", Text: "[Container]\nImage=" + orchestrate.ImageServerImage() + "\n"}}
	err := checkBuiltImages(units, func(string) (bool, error) { return false, errors.New("Failed to obtain podman configuration") })
	if err == nil || !strings.Contains(err.Error(), "podman") || strings.Contains(err.Error(), "villa build") {
		t.Errorf("err = %v, want a podman-problem refusal without a build instruction", err)
	}
}

// exitErrorWithCode runs a shell that exits with code, to get a real *exec.ExitError.
func exitErrorWithCode(t *testing.T, code int) error {
	t.Helper()
	err := exec.Command("sh", "-c", "exit "+strconv.Itoa(code)).Run()
	if err == nil {
		t.Fatal("expected an exit error")
	}
	return err
}
