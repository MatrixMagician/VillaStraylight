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
// here: the tags derive from the vetted reference with its digest dropped.
//
// Every build gets a tag of its own, the vetted tag plus the digest's first 12 hex,
// and that is the reference recorded. podman moves a tag a build reuses, and an
// image left with no name in its repository cannot be reached by reference, so a
// shared tag would leave the superseded image, the one a failed move restores,
// unreachable. The build itself writes a staging tag that no pin names.

import (
	"bytes"
	"context"
	"errors"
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
	// proof is the read-only command that proves the subsystem on its image.
	proof string
}

// buildTargets is every service image villa builds, in subsystem order.
func buildTargets() []buildTarget {
	return []buildTarget{
		{name: "voice", component: pins.Whisper, subsystem: subsystem.Voice, vetted: orchestrate.WhisperImage, context: whisperctx.Context, installFlag: "--voice", proof: "villa verify voice"},
		{name: "image", component: pins.ImageServer, subsystem: subsystem.Image, vetted: orchestrate.ImageServerImage, context: sdctx.Context, installFlag: "--image", proof: "villa doctor"},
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

// stagingTag is the name a build writes. It moves on every build, so no recorded
// pin ever names it.
func (t buildTarget) stagingTag() string { return t.tag() + "-build" }

// builtTag is the name a build of digest keeps for good: unique per digest, so no
// later build moves it.
func (t buildTarget) builtTag(digest string) string {
	return t.tag() + "-" + strings.TrimPrefix(digest, "sha256:")[:12]
}

// imageRepo is a reference's repository: its tag and digest dropped.
func imageRepo(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i]
	}
	return ref
}

// refDigest is a reference's digest, or "" for a reference that pins none.
func refDigest(ref string) string {
	_, digest, _ := strings.Cut(ref, "@")
	return digest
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
	// Tag adds the name dst to the image named src.
	Tag func(ctx context.Context, src, dst string) error
	// Exists reports whether the local store holds the image a reference names.
	Exists func(ref string) (bool, error)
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
	// currentAbsent says the image the current pin names is not on this host, so
	// there is no current state to prove first.
	Move func(ctx context.Context, t buildTarget, ref string, currentAbsent bool, out, errOut io.Writer) int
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
		Tag: func(ctx context.Context, src, dst string) error {
			out, err := exec.CommandContext(ctx, "podman", "tag", src, dst).CombinedOutput() // fixed args, no shell
			if err != nil {
				return fmt.Errorf("podman tag %s %s: %w: %s", src, dst, err, strings.TrimSpace(string(out)))
			}
			return nil
		},
		Exists: livePodmanImageExists,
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

// livePodmanImageExists asks podman whether the store holds ref; the verdict is
// classifyImageExists'.
func livePodmanImageExists(ref string) (bool, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("podman", "image", "exists", ref) // fixed args, no shell
	cmd.Stderr = &stderr
	return classifyImageExists(ref, cmd.Run(), stderr.String())
}

// classifyImageExists reads one `podman image exists` result. A held image exits 0. An
// absent one exits 1 with nothing on stderr. Podman also exits 1 when it cannot load
// its configuration, but then it prints the reason on stderr, so an exit 1 that said
// anything is a podman error and never "absent" (#498). Any other failure is an error
// too: never a guess either way.
func classifyImageExists(ref string, err error, stderr string) (bool, error) {
	var exit *exec.ExitError
	text := strings.TrimSpace(stderr)
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1 && text == "":
		return false, nil
	case text != "":
		return false, fmt.Errorf("podman image exists %s: %s", ref, text)
	}
	return false, fmt.Errorf("podman image exists %s: %w", ref, err)
}

// liveBuildMove moves a running subsystem onto a just-built image under the stack
// lock, through the same transaction `villa update` runs.
func liveBuildMove(ctx context.Context, t buildTarget, ref string, currentAbsent bool, out, errOut io.Writer) int {
	lock, err := acquireStackLock()
	if err != nil {
		fmt.Fprintf(errOut, "build: %v\n", err)
		return exitBlocked
	}
	defer func() { _ = lock.Release() }()
	return buildMove(ctx, liveUpdateFlowDeps(ctx), t, ref, currentAbsent, out, errOut)
}

// buildMove runs the update transaction for one built image. The pull step is a
// no-op: the build produced the image, and a localhost reference has no registry to
// pull from. Nothing here prunes the image the move supersedes: until the new one
// commits it is the rollback target, and after that it is the retained previous.
func buildMove(ctx context.Context, fd updateflow.Deps, t buildTarget, ref string, currentAbsent bool, out, errOut io.Writer) int {
	fd.Pull = func(context.Context, map[string]string) error { return nil }
	res := updateflow.Run(ctx, fd, []updateflow.Target{{
		Subsystem:          t.subsystem,
		Pins:               map[string]string{string(t.component): ref},
		CurrentImageAbsent: currentAbsent,
	}})
	if ctx.Err() != nil {
		return exitInterrupted
	}
	return printApplyResult(out, errOut, res)
}

// buildServiceImage materialises the target's context, builds it on base, names
// the image with its own digest-suffixed tag, and returns that digest-pinned
// reference. It records nothing: a failed build or an untrusted digest leaves the
// host resolving what it resolved before.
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
	staging := t.stagingTag()
	if err := d.Build(ctx, dir, serviceBuildArgs(staging, base), progress); err != nil {
		return "", fmt.Errorf("the image build failed: %w", err)
	}
	digest, err := d.Digest(ctx, staging)
	if err != nil {
		return "", fmt.Errorf("read the built image digest: %w", err)
	}
	if !sandboxDigestPattern.MatchString(digest) {
		return "", fmt.Errorf("podman reported %q as the built digest, want sha256:<64 hex>", digest)
	}
	tag := t.builtTag(digest)
	if err := d.Tag(ctx, staging, tag); err != nil {
		return "", fmt.Errorf("name the built image: %w", err)
	}
	return tag + "@" + digest, nil
}

// liveServiceImageBuilt is install's presence check: the image the subsystem's
// unit would name, the resolved pin, is in this host's image store. A subsystem
// with no villa-built image answers true.
func liveServiceImageBuilt(k subsystem.Kind) bool {
	t, ok := buildTargetFor(k)
	if !ok {
		return true
	}
	held, _ := livePodmanImageExists(liveServiceBuildDeps().Current(t.component))
	return held
}

// builtImage is a rendered unit that names a villa-built image.
type builtImage struct {
	unit, ref string
	target    buildTarget
}

// builtImagesIn returns the units that name a villa-built image: an image in a
// build target's repository.
func builtImagesIn(units []orchestrate.Unit) []builtImage {
	var found []builtImage
	for _, u := range units {
		for _, line := range strings.Split(u.Text, "\n") {
			ref, ok := strings.CutPrefix(strings.TrimSpace(line), "Image=")
			if !ok {
				continue
			}
			for _, t := range buildTargets() {
				if imageRepo(ref) == imageRepo(t.vetted()) {
					found = append(found, builtImage{unit: u.Name, ref: ref, target: t})
				}
			}
		}
	}
	return found
}

// checkBuiltImages refuses units that name a villa-built image the local store
// lacks. No registry holds one, so the unit's next start would fail; a store villa
// cannot read refuses too. It is every stack apply's CheckImages (ADR-0052).
func checkBuiltImages(units []orchestrate.Unit, exists func(ref string) (bool, error)) error {
	var missing []builtImage
	for _, b := range builtImagesIn(units) {
		held, err := exists(b.ref)
		if err != nil {
			return fmt.Errorf("refusing to write units: podman could not say whether %s, which %s names, is in this host's image store (a podman problem, not a missing build; check `podman info`): %w", b.ref, b.unit, err)
		}
		if !held {
			missing = append(missing, b)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	var msg strings.Builder
	msg.WriteString("refusing to write units that name an image this host does not hold.\n" +
		"A villa-built image is built on each host, so after an upgrade it is built once (ADR-0052):\n")
	for _, b := range missing {
		fmt.Fprintf(&msg, "  %s names %s\n", b.unit, b.ref)
	}
	msg.WriteString("\n")
	for _, b := range missing {
		fmt.Fprintf(&msg, "  villa build %-8s build it and move %s onto it\n", b.target.name, b.target.subsystem)
	}
	return errors.New(strings.TrimSuffix(msg.String(), "\n"))
}

// liveCheckBuiltImages is liveStackDeps' CheckImages.
func liveCheckBuiltImages(units []orchestrate.Unit) error {
	return checkBuiltImages(units, livePodmanImageExists)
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
			"and commits the pin or rolls back. That needs a running stack. When this host does not hold " +
			"the image the current pin names, as after an upgrade, no unit can be running it, so villa " +
			"proves the new image only; until then every stack apply refuses. With the subsystem off, the " +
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
	if refDigest(ref) == refDigest(t.vetted()) {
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
	blocked, err := absentOthers(t, cfg, d)
	if err != nil {
		fmt.Fprintf(errOut, "build: %v — the built image is %s, nothing recorded\n", err, ref)
		return exitBlocked
	}
	if len(blocked) > 0 {
		// Every stack apply renders every gated-on unit, so this move would be
		// refused on the other image's absence. The pin is recorded instead: it is
		// inert until a unit names it, and no apply writes one until the other build.
		if err := d.Record(t.component, ref); err != nil {
			fmt.Fprintf(errOut, "build: record the effective pin: %v\n", err)
			return exitBlocked
		}
		fmt.Fprintf(out, "recorded as the effective %s pin, not moved yet: %s's image is not on this host either,\n"+
			"and every stack apply refuses until it is.\n\n", t.component, blocked[0].subsystem)
		for _, o := range blocked {
			fmt.Fprintf(out, "  villa build %-8s its move rewrites %s's units too; `%s` proves them after\n", o.name, t.subsystem, t.proof)
		}
		return exitPass
	}
	current := d.Current(t.component)
	if refDigest(ref) == refDigest(current) {
		fmt.Fprintf(out, "nothing to move: %s already runs this image\n", t.subsystem)
		return exitPass
	}
	held, err := d.Exists(current)
	if err != nil {
		fmt.Fprintf(errOut, "build: %v — the built image is %s, nothing recorded\n", err, ref)
		return exitBlocked
	}
	if !held {
		// The upgrade case: the vetted digest is another host's build. No unit can
		// run a pin whose image is absent, so there is no current state to prove.
		fmt.Fprintf(out, "the current %s pin %s is not on this host, so villa proves the new image only\n", t.component, current)
	}
	return d.Move(ctx, t, ref, !held, out, errOut)
}

// absentOthers returns the other gated-on build targets whose current pin names an
// image this host does not hold.
func absentOthers(t buildTarget, cfg config.VillaConfig, d serviceBuildDeps) ([]buildTarget, error) {
	var absent []buildTarget
	for _, o := range buildTargets() {
		if o.name == t.name || !subsystem.On(cfg, o.subsystem) {
			continue
		}
		held, err := d.Exists(d.Current(o.component))
		if err != nil {
			return nil, err
		}
		if !held {
			absent = append(absent, o)
		}
	}
	return absent, nil
}

// buildTargetNames lists the subsystems `villa build` accepts.
func buildTargetNames() string {
	var names []string
	for _, t := range buildTargets() {
		names = append(names, t.name)
	}
	return strings.Join(names, ", ")
}
