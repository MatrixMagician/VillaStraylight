package sdserver_test

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	sdctx "github.com/MatrixMagician/VillaStraylight/build/sdserver"
)

// TestEmbeddedContextMatchesDisk guards the promise that the image villa builds is
// the image this directory describes: the embed is a compile-time copy, so a
// Containerfile edited without a rebuild would ship a context a reviewer never read.
func TestEmbeddedContextMatchesDisk(t *testing.T) {
	var seen []string
	err := fs.WalkDir(sdctx.Context, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		seen = append(seen, path)
		embedded, _ := fs.ReadFile(sdctx.Context, path)
		onDisk, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if string(embedded) != string(onDisk) {
			t.Errorf("%s: the embedded copy differs from the file on disk", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the embedded context: %v", err)
	}
	if !slices.Equal(seen, []string{"Containerfile"}) {
		t.Errorf("embedded context = %v, want only the Containerfile", seen)
	}
}

// TestContainerfileBuildsTheVettedSource pins the inputs the vetted digest came
// from: the base is passed in, never defaulted; the sd.cpp commit is e16d26a, which
// still eager-loads and prints the placement line the image proof reads (#492);
// the build targets gfx1151 through HIP; the devel packages follow the base's own
// ROCm release.
func TestContainerfileBuildsTheVettedSource(t *testing.T) {
	b, err := os.ReadFile("Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, want := range []string{
		"ARG BASE\n",
		"ARG SD_COMMIT=e16d26a96a1bf59824d12cc26352aa36c25c2252\n",
		"-DSD_HIPBLAS=ON",
		"-DGPU_TARGETS=gfx1151",
		`"amdrocm-core-devel10.0-gfx1151-${v}"`,
		`ENTRYPOINT ["/usr/local/bin/sd-server"]`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Containerfile does not carry %q", want)
		}
	}
	if strings.Contains(src, "ARG BASE=") {
		t.Error("Containerfile defaults BASE; the base must be the resolved backend-rocm-10.0 pin villa passes")
	}
}
