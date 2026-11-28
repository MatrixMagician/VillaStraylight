package main

// build.go wires `villa build <subsystem>`: the verb that builds a villa-built
// service image on THIS host and moves the subsystem onto it (ADR-0052).
//
// A service image is one a long-running unit serves: villa-image's sd-server
// (#474) and villa-stt's whisper-server (#475), both on ROCm 10.0. Like the sandbox
// image (`villa sandbox build`) its bytes come from an embedded Containerfile, and
// a dnf build is not byte-reproducible, so the
// digest a host builds is that host's effective pin. What differs is that a unit
// runs it. A new digest therefore goes live only through the update transaction
// (`updateflow`): prove the running subsystem, capture, render and restart onto
// the new image, prove again, and commit the pin or roll back. With the subsystem
// off there is nothing to prove, so the digest is recorded and the next
// `villa install` renders and proves it.
//
// Both build stages start from the RESOLVED backend-rocm-10.0 pin, passed as BASE,
// so the service loads the ROCm bytes villa-llama runs. No image literal is typed
// here: the tag is the vetted reference with its digest dropped.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	sdctx "github.com/MatrixMagician/VillaStraylight/build/sdserver"
	whisperctx "github.com/MatrixMagician/VillaStraylight/build/whisper"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/pins"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
	"github.com/MatrixMagician/VillaStraylight/internal/updateflow"
)

// buildTarget is one villa-built service image: the pin it fills, the subsystem
// whose proof gates moving it, and the context it is built from.
type buildTarget struct {
	// name is the argument the verb takes.
	name      string
	component pins.ComponentID
	subsystem subsystem.Kind
	// vetted is the compiled-in reference; its tag is what podman builds to.
	vetted  func() string
	context fs.FS
	// installFlag is the install flag that turns the subsystem on.
	installFlag string
}

// buildTargets is every service image villa builds, in subsystem order.
func buildTargets() []buildTarget {
	return []buildTarget{
		{name: "voice", component: pins.Whisper, subsystem: subsystem.Voice, vetted: orchestrate.WhisperImage, context: whisperctx.Context, installFlag: "--voice"},
		{name: "image", component: pins.ImageServer, subsystem: subsystem.Image, vetted: orchestrate.ImageServerImage, context: sdctx.Context, installFlag: "--image"},
	}
}

// buildTargetFor returns the target a subsystem builds, if it has one.
func buildTargetFor(k subsystem.Kind) (buildTarget, bool) {
	for _, t := range buildTargets() {
		if t.subsystem == k {
			return t, true
		}
	}
	return buildTarget{}, false
}

// tag is the vetted reference with its digest dropped.
func (t buildTarget) tag() string {
	tag, _, _ := strings.Cut(t.vetted(), "@")
	return tag
}

// serviceBuildArgs builds the FIXED-ARG argv for one service image build, run with
// the materialised context as the working directory. Pure builder.
func serviceBuildArgs(tag, base string) []string {
	return []string{"build", "--tag", tag, "--build-arg", "BASE=" + base, "-f", "Containerfile", "."}
}

// serviceBuildDeps are the host effects `villa build` and the install pre-stage
// have.
type serviceBuildDeps struct {
	// Build runs podman with argv in contextDir, streaming its progress to out.
	Build func(ctx context.Context, contextDir string, argv []string, out io.Writer) error
	// Digest reads the digest of the image tagged tag.
	Digest func(ctx context.Context, tag string) (string, error)
	// Base is the image both build stages start from.
	Base func() string
	// Current is the pin this host resolves for a component now.
	Current func(pins.ComponentID) string
	// Record persists ref as this host's effective pin for a component.
	Record func(component pins.ComponentID, ref string) error
	// LoadConfig reads the config that says whether the subsystem is on.
	LoadConfig func() (config.VillaConfig, error)
	// StackRunning reports whether the stack is up, which moving a running
	// subsystem needs.
	StackRunning func() bool
	// Move runs the update transaction onto ref and returns its exit code.
	Move func(ctx context.Context, t buildTarget, ref string, out, errOut io.Writer) int
}

// liveServiceBuildDeps wires the verb to the real host: fixed-arg podman, never a
// shell, the shared pin-state writer and the update transaction.
func liveServiceBuildDeps() serviceBuildDeps {
	return serviceBuildDeps{
		Build: func(ctx context.Context, contextDir string, argv []string, out io.Writer) error {
			if err := requirePodman(); err != nil {
				return err
			}
			c := exec.CommandContext(ctx, "podman", argv...) // fixed args, no shell
			c.Dir = contextDir
			c.Stdout, c.Stderr = out, out
			return c.Run()
		},
		Digest: func(ctx context.Context, tag string) (string, error) {
			var stdout, stderr bytes.Buffer
			c := exec.CommandContext(ctx, "podman", sandboxDigestArgs(tag)...) // fixed args, no shell
			c.Stdout, c.Stderr = &stdout, &stderr
			if err := c.Run(); err != nil {
				return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
			}
			return strings.TrimSpace(stdout.String()), nil
		},
		Base: func() string {
			res, _ := liveResolver().Resolve(pins.BackendROCm100)
			return res.Current.Ref
		},
		Current: func(id pins.ComponentID) string {
			res, _ := liveResolver().Resolve(id)
			return res.Current.Ref
		},
		Record: func(id pins.ComponentID, ref string) error {
			return writeEffectivePins(map[string]string{string(id): ref})
		},
		LoadConfig:   config.LoadVilla,
		StackRunning: liveUpdateDeps().StackRunning,
		Move:         liveBuildMove,
	}
}

// liveBuildMove moves a running subsystem onto a just-built image under the stack
// lock, through the same transaction `villa update` runs. The pull step is a no-op:
// the build produced the image, and a localhost reference has no registry to pull
// from.
func liveBuildMove(ctx context.Context, t buildTarget, ref string, out, errOut io.Writer) int {
	lock, err := acquireStackLock()
	if err != nil {
		fmt.Fprintf(errOut, "build: %v\n", err)
		return exitBlocked
	}
	defer func() { _ = lock.Release() }()

	fd := liveUpdateFlowDeps(ctx)
	fd.Pull = func(context.Context, map[string]string) error { return nil }
	res := updateflow.Run(ctx, fd, []updateflow.Target{{Subsystem: t.subsystem, Pins: map[string]string{string(t.component): ref}}})
	if ctx.Err() != nil {
		return exitInterrupted
	}
	return printApplyResult(out, errOut, res)
}

// buildServiceImage materialises the target's context, builds it on base, and
// returns the digest-pinned reference of the image it produced. It records
// nothing: a failed build or an untrusted digest leaves the host resolving what it
// resolved before.
func buildServiceImage(ctx context.Context, t buildTarget, d serviceBuildDeps, progress io.Writer) (string, error) {
	base := d.Base()
	if base == "" {
		return "", fmt.Errorf("no %s pin resolves to build on", pins.BackendROCm100)
	}
	dir, err := os.MkdirTemp(buildTempRoot(), "villa-build-")
	if err != nil {
		return "", fmt.Errorf("create the build context: %w", err)
	}
	defer os.RemoveAll(dir)
	if err := os.CopyFS(dir, t.context); err != nil {
		return "", fmt.Errorf("write the build context: %w", err)
	}
	if err := d.Build(ctx, dir, serviceBuildArgs(t.tag(), base), progress); err != nil {
		return "", fmt.Errorf("the image build failed: %w", err)
	}
	digest, err := d.Digest(ctx, t.tag())
	if err != nil {
		return "", fmt.Errorf("read the built image digest: %w", err)
	}
	if !sandboxDigestPattern.MatchString(digest) {
		return "", fmt.Errorf("podman reported %q as the built digest, want sha256:<64 hex>", digest)
	}
	return t.tag() + "@" + digest, nil
}

// liveServiceImageBuilt is install's presence check: the image the subsystem's
// unit would name, the resolved pin, is in this host's image store. A subsystem
// with no villa-built image answers true.
func liveServiceImageBuilt(k subsystem.Kind) bool {
	t, ok := buildTargetFor(k)
	if !ok {
		return true
	}
	ref := liveServiceBuildDeps().Current(t.component)
	return exec.Command("podman", "image", "exists", ref).Run() == nil // fixed args, no shell
}

// liveBuildServiceImage is install's pre-stage: build the subsystem's image and
// record it as the effective pin. Install proves it after the start, so there is
// no transaction here.
func liveBuildServiceImage(ctx context.Context, k subsystem.Kind) error {
	t, ok := buildTargetFor(k)
	if !ok {
		return nil
	}
	d := liveServiceBuildDeps()
	ref, err := buildServiceImage(ctx, t, d, os.Stderr)
	if err != nil {
		return fmt.Errorf("build the %s image: %w — run `villa build %s` to retry", k, err, t.name)
	}
	if err := d.Record(t.component, ref); err != nil {
		return fmt.Errorf("record the %s image %s as the effective pin: %w", k, ref, err)
	}
	return nil
}

// buildTempRoot is where a build context is written. It prefers the user cache
// over os.TempDir, which is a RAM tmpfs on Fedora and shares memory with the iGPU
// on a unified-memory host.
func buildTempRoot() string {
	if dir, err := os.UserCacheDir(); err == nil {
		root := dir + "/villa/build"
		if os.MkdirAll(root, 0o700) == nil {
			return root
		}
	}
	return ""
}

// newBuild builds `villa build <subsystem>`.
func newBuild() *cobra.Command {
	return &cobra.Command{
		Use:   "build <subsystem>",
		Short: "Build a villa-built service image on this host and move the subsystem onto it",
		Long: "Build the image a villa-built service runs, on this host, from the build context the " +
			"binary carries. Subsystems: voice (whisper-server) and image (sd-server), both on ROCm 10.0.\n\n" +
			"Both build stages start from the backend-rocm-10.0 pin this host resolves, so the service " +
			"loads the ROCm runtime villa-llama runs.\n\n" +
			"With the subsystem on, the new image goes live the way `villa update` moves a pin: villa " +
			"proves the running subsystem, renders and restarts it on the new image, proves it again, " +
			"and commits the pin or rolls back. That needs a running stack. With the subsystem off, the " +
			"digest is recorded as the effective pin and the next `villa install` renders and proves it.\n\n" +
			"THIS REACHES THE NETWORK. The build installs packages from AMD's ROCm repository and the " +
			"Fedora mirrors and fetches the pinned source from github.com, performed by podman rather " +
			"than by villa: on-command, the same class of outbound as an image pull. It takes a few " +
			"minutes the first time; podman's layer cache makes a rebuild fast.\n\n" +
			"A dnf build is not byte-reproducible, so the digest will usually differ from the one villa " +
			"shipped as vetted; that is expected. Exits 0 when the pin is recorded or committed, 1 on " +
			"any failure, refusal or rollback.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			os.Exit(runBuild(cmd, args[0], liveServiceBuildDeps()))
			return nil
		},
	}
}

// runBuild resolves the subsystem, builds, and records or moves. It RETURNS the
// exit code so tests assert output and code together.
func runBuild(cmd *cobra.Command, arg string, d serviceBuildDeps) int {
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()

	k, known := subsystemByName(arg)
	t, ok := buildTargetFor(k)
	if !known || !ok {
		fmt.Fprintf(errOut, "build: %q has no villa-built service image. Subsystems: %s\n", arg, buildTargetNames())
		if k == subsystem.Sandbox {
			fmt.Fprint(errOut, "  The workspace agent's task image is built by `villa sandbox build`.\n")
		}
		return exitBlocked
	}

	cfg, err := d.LoadConfig()
	if err != nil {
		fmt.Fprintf(errOut, "build: could not read the config: %v\n", err)
		return exitBlocked
	}
	on := subsystem.On(cfg, t.subsystem)
	// Refused BEFORE the build: moving a running subsystem proves it before and
	// after, which a stopped stack cannot answer, and a build is minutes of work.
	if on && !d.StackRunning() {
		fmt.Fprintf(errOut, "Refused: the stack is not running.\n\n"+
			"  %s is on, so villa build moves it onto the new image under the same\n"+
			"  proof `villa update` uses, and it cannot prove a subsystem that is not running.\n\n"+
			"  villa up                start the stack, then re-run\n", t.subsystem)
		return exitBlocked
	}

	ctx := cmdContext(cmd)
	ref, err := buildServiceImage(ctx, t, d, errOut)
	if ctx.Err() != nil {
		return exitInterrupted
	}
	if err != nil {
		fmt.Fprintf(errOut, "build: %v — nothing recorded\n", err)
		return exitBlocked
	}
	fmt.Fprintf(out, "built %s\n", ref)
	if ref == t.vetted() {
		fmt.Fprintf(out, "the digest matches the vetted pin\n")
	}

	if !on {
		if err := d.Record(t.component, ref); err != nil {
			fmt.Fprintf(errOut, "build: record the effective pin: %v\n", err)
			return exitBlocked
		}
		fmt.Fprintf(out, "recorded as the effective %s pin; %s is off, so `villa install %s` renders and proves it\n", t.component, t.subsystem, t.installFlag)
		return exitPass
	}
	if ref == d.Current(t.component) {
		fmt.Fprintf(out, "nothing to move: %s already runs this image\n", t.subsystem)
		return exitPass
	}
	return d.Move(ctx, t, ref, out, errOut)
}

// buildTargetNames lists the subsystems `villa build` accepts.
func buildTargetNames() string {
	var names []string
	for _, t := range buildTargets() {
		names = append(names, t.name)
	}
	return strings.Join(names, ", ")
}
