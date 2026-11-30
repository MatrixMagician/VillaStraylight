// Command villa-manifest-sign generates a signing keypair and signs pin manifests.
//
// It is a SEPARATE BINARY from villa, deliberately. It runs on the maintainer's
// machine beside the private key; villa itself only ever verifies. Shipping a sign
// verb inside the binary every user runs would put key-handling code on thousands
// of machines that will never hold a key, and would invite exactly the shortcut
// this design exists to prevent — dropping the key into CI so a workflow can sign.
//
// The key never touches CI. .github/workflows/release.yml deliberately does not
// sign: a key in Actions secrets is reachable by anyone who can land a workflow
// change, which would lower manifest trust to "repo write access" — precisely the
// property the compiled-in public key exists to avoid.
//
// Verbs:
//
//	villa-manifest-sign keygen  --out DIR         write a fresh ed25519 keypair
//	villa-manifest-sign build   --from PREV [--from-sig SIG] --serial N --valid-until T [--move ID]...
//	                                                         the next serial of PREV
//	villa-manifest-sign sign    --key FILE MANIFEST          write MANIFEST.sig
//	villa-manifest-sign check   MANIFEST                     allowlist-check without signing
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/manifest"
	"github.com/MatrixMagician/VillaStraylight/internal/manifestverify"
)

// verifyKey is the public key `check --sig` verifies against: the one compiled into
// villa. A var so a test can substitute a throwaway key; nothing else assigns it.
var verifyKey = manifestverify.PublicKey

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "villa-manifest-sign: %v\n", err)
		os.Exit(1)
	}
}

// run is the whole tool, seamed on its streams so the tests drive it as a user
// would rather than reaching past the CLI into helpers.
func run(args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		usage(errOut)
		return errors.New("no verb given")
	}
	switch args[0] {
	case "keygen":
		return runKeygen(args[1:], out)
	case "build":
		return runBuild(args[1:], out, errOut)
	case "sign":
		return runSign(args[1:], out)
	case "check":
		return runCheck(args[1:], out)
	case "-h", "--help", "help":
		usage(out)
		return nil
	default:
		usage(errOut)
		return fmt.Errorf("unknown verb %q", args[0])
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `villa-manifest-sign — sign villa pin manifests, offline.

  keygen --out DIR                       write ed25519.key (0600) and ed25519.pub
  build  --from PREV [--from-sig SIG] --serial N --valid-until DATE [--move ID]...
                                          write the next serial of PREV, the previous
                                          published pins.json, whose signature (default
                                          PREV.sig) must verify: its components only,
                                          each --move ID taking this build's vetted pin
  sign   --key FILE MANIFEST              write MANIFEST.sig beside MANIFEST
  check  [--sig FILE] MANIFEST            allowlist-check a manifest without signing;
                                          with --sig, also verify the signature against
                                          the compiled-in key (the CI and release gate)

The private key must live on this machine only. It must never reach CI, a shared
runner, or a secrets store a workflow can read.
`)
}

// runKeygen writes a fresh keypair.
//
// The private key is written at 0600 into a 0700 directory, and the tool REFUSES to
// overwrite an existing one. Overwriting a signing key is unrecoverable in the way
// that matters: every host that has seen a manifest signed by the old key keeps
// trusting only that key until a new villa ships, so a silent clobber would end
// manifest publishing until a release cycle completed.
func runKeygen(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	fs.SetOutput(out)
	dir := fs.String("out", "", "directory to write ed25519.key and ed25519.pub into")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("keygen: --out is required")
	}

	keyPath := filepath.Join(*dir, "ed25519.key")
	pubPath := filepath.Join(*dir, "ed25519.pub")
	for _, p := range []string{keyPath, pubPath} {
		if _, err := os.Stat(p); err == nil {
			return fmt.Errorf("keygen: %s already exists; refusing to overwrite a signing key — "+
				"every host that has seen a manifest signed by it trusts only that key until a new villa ships", p)
		}
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("keygen: %w", err)
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return fmt.Errorf("keygen: mkdir: %w", err)
	}
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return fmt.Errorf("keygen: write private key: %w", err)
	}
	if err := os.WriteFile(pubPath, []byte(hex.EncodeToString(pub)+"\n"), 0o644); err != nil {
		return fmt.Errorf("keygen: write public key: %w", err)
	}

	fmt.Fprintf(out, "wrote %s (0600) and %s\n", keyPath, pubPath)
	fmt.Fprintf(out, "\npublic key, to compile into villa:\n  %s\n", hex.EncodeToString(pub))
	fmt.Fprint(out, "\nBack the private key up offline. If it is lost, no further manifests can be\n"+
		"published until a villa release ships a new public key.\n")
	return nil
}

// runBuild writes the next serial of the published manifest: the previous serial's
// components, with the pins the releaser names moved to this build's vetted values.
//
// The previous serial is the base because it is the set every supported villa
// accepts (ADR-0053): an older binary refuses a whole manifest over one component
// its table lacks, so a new serial never names a component the base does not. A pin
// moves only when named with --move, because a value that differs in this build's
// table may need this build's render, and the manifest reaches older binaries too.
func runBuild(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	fs.SetOutput(out)
	from := fs.String("from", "", "the previous serial's published pins.json")
	fromSig := fs.String("from-sig", "", "the base's signature (default: the --from path plus .sig)")
	serial := fs.Uint64("serial", 0, "monotonic manifest serial, above the base's; never reuse or regress one")
	validUntil := fs.String("valid-until", "", "RFC3339 expiry, or a duration like 180d")
	move := map[string]bool{}
	fs.Func("move", "a component whose pin moves to this build's vetted value (repeatable)", func(id string) error {
		move[id] = true
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" {
		return errors.New("build: --from is required; start from the previous serial's published pins.json, " +
			"because a component it does not name may be one an older villa refuses (ADR-0053)")
	}
	if *serial == 0 {
		return errors.New("build: --serial is required and must be non-zero; zero means 'no floor', so a host would accept any replayed manifest")
	}
	if *validUntil == "" {
		return errors.New("build: --valid-until is required; a manifest with no expiry can be frozen and served forever")
	}
	until, err := parseUntil(*validUntil, time.Now())
	if err != nil {
		return fmt.Errorf("build: %w", err)
	}

	data, err := os.ReadFile(*from)
	if err != nil {
		return fmt.Errorf("build: read base manifest: %w", err)
	}
	// The signature is checked before any value is carried: the operator signs this
	// output offline, so an unverified base would turn a tampered pin into a signed one.
	if err := verifyBase(data, *from, *fromSig); err != nil {
		return err
	}
	base, err := manifest.Parse(data)
	if err != nil {
		return fmt.Errorf("build: base manifest: %w", err)
	}
	if *serial <= base.Serial {
		return fmt.Errorf("build: serial %d is not above the base's %d; a host that accepted serial %d refuses a lower one, "+
			"and two manifests sharing a serial leave the newer unusable", *serial, base.Serial, base.Serial)
	}

	doc, notes, err := nextSerial(base, *serial, until, move)
	if err != nil {
		return fmt.Errorf("build: %w", err)
	}
	if problems := manifest.CheckAllowlist(doc); len(problems) > 0 {
		return fmt.Errorf("build: this manifest would be refused on every host:\n%s", bullets(problems))
	}
	for _, n := range notes {
		fmt.Fprintln(errOut, n)
	}
	data, err = manifest.Marshal(doc)
	if err != nil {
		return err
	}
	_, err = out.Write(data)
	return err
}

// verifyBase checks the base manifest's detached signature against the compiled-in
// key, as `check --sig` does for its signature. It is the signature alone, not the
// allowlist: a base may name a component this build dropped, which nextSerial handles.
func verifyBase(data []byte, from, fromSig string) error {
	if fromSig == "" {
		fromSig = from + ".sig"
	}
	text, err := os.ReadFile(fromSig)
	if err != nil {
		return fmt.Errorf("build: read the base's signature: %w; download pins.json.sig beside pins.json, "+
			"or name it with --from-sig, because an unverified base could carry a tampered pin into a signed manifest", err)
	}
	sig, err := hex.DecodeString(strings.TrimSpace(string(text)))
	if err != nil {
		return fmt.Errorf("build: the base's signature is not valid hex: %w", err)
	}
	if err := manifest.Verify(verifyKey(), data, sig); err != nil {
		return fmt.Errorf("build: the base manifest's signature does not verify against the compiled-in key (%w); "+
			"refusing to carry its pins into a manifest you would sign", err)
	}
	return nil
}

// nextSerial derives the new document from base. Every base component this build
// still names is carried verbatim unless move names it, which takes this build's
// vetted row. A base component this build no longer names is dropped, since a host
// on this build would refuse it. notes tell the releaser about each drop and each
// carried pin this build vets differently.
func nextSerial(base manifest.Document, serial uint64, until time.Time, move map[string]bool) (manifest.Document, []string, error) {
	vetted := map[string]manifest.Component{}
	for _, c := range manifest.FromTable(serial, until).Components {
		vetted[c.ID] = c
	}
	named := map[string]bool{}
	for _, c := range base.Components {
		named[c.ID] = true
	}
	for _, id := range slices.Sorted(maps.Keys(move)) {
		if !named[id] {
			return manifest.Document{}, nil, fmt.Errorf("--move %s: serial %d does not name it, so an older villa may not know it; "+
				"its pin reaches hosts only through a villa release (ADR-0053)", id, base.Serial)
		}
	}

	doc := base
	// The build fields name the build that vetted the pins; the base's would claim
	// a release these pins were not vetted with.
	doc.VillaVersion, doc.VillaChecksum = "", ""
	doc.Serial = serial
	doc.ValidUntil = until.UTC().Format(time.RFC3339)
	doc.Components = nil
	var notes []string
	for _, c := range base.Components {
		v, ok := vetted[c.ID]
		switch {
		case !ok:
			notes = append(notes, fmt.Sprintf("dropped %s: this build's table no longer names it", c.ID))
		case move[c.ID]:
			doc.Components = append(doc.Components, v)
		default:
			doc.Components = append(doc.Components, c)
			if !reflect.DeepEqual(c, v) {
				notes = append(notes, fmt.Sprintf("kept %s at %s; this build vets %s (--move %s publishes it, unless its render changed with it)",
					c.ID, c.Ref, v.Ref, c.ID))
			}
		}
	}
	return doc, notes, nil
}

// parseUntil accepts an RFC3339 timestamp or a bare day count like "180d".
//
// The duration form exists because the window is measured in months and Go's
// time.ParseDuration tops out at hours, so a maintainer would otherwise be doing
// arithmetic on a calendar to pick a date — the kind of chore that ends in a
// six-DAY window when six months was meant.
func parseUntil(s string, now time.Time) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		var n int
		if _, err := fmt.Sscanf(days, "%d", &n); err == nil && n > 0 {
			return now.AddDate(0, 0, n), nil
		}
	}
	return time.Time{}, fmt.Errorf("--valid-until %q is neither an RFC3339 timestamp nor a day count like 180d", s)
}

// runSign checks the manifest and writes a detached signature beside it.
//
// The allowlist check runs FIRST and refuses to sign on any violation. A manifest
// that oversteps is refused on every host, so catching it here costs one command
// and catching it later costs a publishing cycle plus every user's confusion.
func runSign(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	fs.SetOutput(out)
	keyPath := fs.String("key", "", "path to the ed25519 private key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *keyPath == "" {
		return errors.New("sign: --key is required")
	}
	if fs.NArg() != 1 {
		return errors.New("sign: exactly one manifest path is required")
	}
	path := fs.Arg(0)

	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("sign: read manifest: %w", err)
	}
	doc, err := manifest.Parse(data)
	if err != nil {
		return fmt.Errorf("sign: %w", err)
	}
	if problems := manifest.CheckAllowlist(doc); len(problems) > 0 {
		return fmt.Errorf("sign: refusing to sign a manifest that would be refused on every host:\n%s", bullets(problems))
	}

	key, err := loadPrivateKey(*keyPath)
	if err != nil {
		return err
	}
	sig, err := manifest.Sign(key, data)
	if err != nil {
		return err
	}

	sigPath := path + ".sig"
	if err := os.WriteFile(sigPath, []byte(hex.EncodeToString(sig)+"\n"), 0o644); err != nil {
		return fmt.Errorf("sign: write signature: %w", err)
	}
	fmt.Fprintf(out, "signed %s (serial %d, valid until %s)\nwrote %s\n", path, doc.Serial, doc.ValidUntil, sigPath)
	return nil
}

// runCheck allowlist-checks a manifest without touching the key, so a maintainer
// can iterate on a draft without the key present.
func runCheck(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(out)
	sigPath := fs.String("sig", "", "signature file: verify it against the compiled-in key, as a host would")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("check: exactly one manifest path is required")
	}
	data, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return fmt.Errorf("check: read manifest: %w", err)
	}
	if *sigPath != "" {
		return checkCarried(data, *sigPath, out)
	}
	doc, err := manifest.Parse(data)
	if err != nil {
		return fmt.Errorf("check: %w", err)
	}
	if problems := manifest.CheckAllowlist(doc); len(problems) > 0 {
		return fmt.Errorf("check: this manifest would be refused on every host:\n%s", bullets(problems))
	}
	fmt.Fprintf(out, "ok: %d components, serial %d, valid until %s\n", len(doc.Components), doc.Serial, doc.ValidUntil)
	return nil
}

// checkCarried is the gate for an already-published manifest: it reaches the verdict
// a host would, so a signature that does not verify, or a component this build's
// table no longer carries, fails here instead of on every installed host.
//
// Expiry is out of scope. A host treats an expired manifest as absent, which is not a
// fault, and a gate that failed on the calendar would block releases for a reason
// unrelated to the change under test. The clock is the zero time, before any
// valid_until, so only the signature and the allowlist can fail it.
func checkCarried(data []byte, sigPath string, out io.Writer) error {
	text, err := os.ReadFile(sigPath)
	if err != nil {
		return fmt.Errorf("check: read signature: %w", err)
	}
	// The published signature is hex text, as `sign` writes it.
	sig, err := hex.DecodeString(strings.TrimSpace(string(text)))
	if err != nil {
		return fmt.Errorf("check: the signature is not valid hex: %w", err)
	}
	v := manifestverify.Verify(manifestverify.Input{
		Data:      data,
		Signature: sig,
		PublicKey: verifyKey(),
		Now:       time.Time{},
	})
	if v.Outcome != manifestverify.Accepted {
		return fmt.Errorf("check: the published pin manifest is refused (%s): %s\n"+
			"Every host refuses a manifest this build cannot accept, so a new serial must be signed "+
			"offline and published (docs/RELEASING.md) before this change ships", v.Reason, v.Message)
	}
	fmt.Fprintf(out, "ok: signature verified, %d components, serial %d, accepted by this build's allowlist\n",
		len(v.Doc.Components), v.Doc.Serial)
	return nil
}

// loadPrivateKey reads a hex-encoded ed25519 private key and warns when its file
// mode is wider than owner-only.
//
// A warning rather than a refusal: the mode may be wide because of a restore or an
// unusual umask, and refusing to sign would push the maintainer toward working
// around the tool. Saying so is what a maintainer can act on.
func loadPrivateKey(path string) (ed25519.PrivateKey, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("sign: stat key: %w", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		fmt.Fprintf(os.Stderr, "warning: %s is mode %o — a signing key should be 0600\n", path, perm)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("sign: read key: %w", err)
	}
	decoded, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, fmt.Errorf("sign: decode key: %w", err)
	}
	if len(decoded) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("sign: key is %d bytes, want %d", len(decoded), ed25519.PrivateKeySize)
	}
	return ed25519.PrivateKey(decoded), nil
}

// bullets renders a problem list one per line, so a maintainer fixes all of them in
// one pass rather than discovering them one round trip at a time.
func bullets(problems []error) string {
	var b strings.Builder
	for _, p := range problems {
		b.WriteString("  - ")
		b.WriteString(p.Error())
		b.WriteString("\n")
	}
	return b.String()
}
