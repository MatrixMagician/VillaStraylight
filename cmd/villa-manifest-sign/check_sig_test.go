package main

// check_sig_test.go covers `check --sig`, the gate CI and release.yml run against the
// published pin manifest. Keys are throwaway and generated per test.

import (
	"crypto/ed25519"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/manifest"
)

// signedFixture signs data with a throwaway key, points the tool's verification key
// at it for the test, and returns the manifest and signature paths.
func signedFixture(t *testing.T, data []byte) (manifestPath, sigPath string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	sig, err := manifest.Sign(priv, data)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	old := verifyKey
	verifyKey = func() ed25519.PublicKey { return pub }
	t.Cleanup(func() { verifyKey = old })

	dir := t.TempDir()
	manifestPath = filepath.Join(dir, "pins.json")
	sigPath = manifestPath + ".sig"
	if err := os.WriteFile(manifestPath, data, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(sigPath, []byte(hex.EncodeToString(sig)+"\n"), 0o644); err != nil {
		t.Fatalf("write sig: %v", err)
	}
	return manifestPath, sigPath
}

// TestCheckSigPassesACarriedManifestThatMatchesTheTable guards the gate's green
// path: a correctly signed manifest the compiled-in table still accepts.
func TestCheckSigPassesACarriedManifestThatMatchesTheTable(t *testing.T) {
	data, err := manifest.Marshal(manifest.FromTable(2, futureExpiry()))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	path, sig := signedFixture(t, data)
	out, err := runTool(t, "check", "--sig", sig, path)
	if err != nil {
		t.Fatalf("check --sig: %v\n%s", err, out)
	}
	if !strings.Contains(out, "signature verified") {
		t.Errorf("output does not say the signature was verified: %q", out)
	}
}

// TestCheckSigNamesAComponentTheTableNoLongerHas guards the point of the gate: a
// release whose table dropped a component the signed manifest names would have every
// host refuse that manifest, so the check fails naming the component and says a new
// serial must be signed.
func TestCheckSigNamesAComponentTheTableNoLongerHas(t *testing.T) {
	doc := manifest.FromTable(2, futureExpiry())
	doc.Components = append(doc.Components, manifest.Component{
		ID: "removed-component", Registry: "docker.io", Shape: "rolling_digest",
		Ref: "docker.io/x/y@sha256:00",
	})
	data, err := manifest.Marshal(doc)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	path, sig := signedFixture(t, data)
	out, err := runTool(t, "check", "--sig", sig, path)
	if err == nil {
		t.Fatalf("check --sig accepted a manifest naming a component the table lacks:\n%s", out)
	}
	for _, want := range []string{"removed-component", "new serial", "signed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q: %v", want, err)
		}
	}
}

// TestCheckSigRefusesATamperedManifest: the gate is only meaningful on authentic
// bytes, so a signature that does not verify fails it.
func TestCheckSigRefusesATamperedManifest(t *testing.T) {
	data, err := manifest.Marshal(manifest.FromTable(2, futureExpiry()))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	path, sig := signedFixture(t, data)
	if err := os.WriteFile(path, append(data, ' '), 0o644); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if _, err := runTool(t, "check", "--sig", sig, path); err == nil {
		t.Error("check --sig accepted a manifest whose bytes changed after signing")
	}
}

// TestCheckSigIgnoresExpiry: a host treats an expired manifest as absent, not as a
// fault, so the gate must not turn into a calendar that blocks releases.
func TestCheckSigIgnoresExpiry(t *testing.T) {
	data, err := manifest.Marshal(manifest.FromTable(2, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	path, sig := signedFixture(t, data)
	if out, err := runTool(t, "check", "--sig", sig, path); err != nil {
		t.Fatalf("expired manifest failed the gate: %v\n%s", err, out)
	}
}
