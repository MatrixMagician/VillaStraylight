package whisper_test

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	whisperctx "github.com/MatrixMagician/VillaStraylight/build/whisper"
)

// TestEmbeddedContextMatchesDisk guards the promise that the image villa builds is
// the image this directory describes: the embed is a compile-time copy, so a
// Containerfile edited without a rebuild would ship a context a reviewer never read.
func TestEmbeddedContextMatchesDisk(t *testing.T) {
	var seen []string
	err := fs.WalkDir(whisperctx.Context, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		seen = append(seen, path)
		embedded, _ := fs.ReadFile(whisperctx.Context, path)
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
// from: the base is passed in, never defaulted; whisper.cpp is the v1.9.6 release
// commit, fetched by its full SHA; the build targets gfx1151 through HIP; the devel packages
// follow the base's own ROCm release; ffmpeg is in the runtime stage because
// --convert shells out to it; and the build stage is byte-identical to sd-server's,
// so the two builds share it in podman's layer cache.
func TestContainerfileBuildsTheVettedSource(t *testing.T) {
	b, err := os.ReadFile("Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, want := range []string{
		"ARG BASE\n",
		"ARG WHISPER_COMMIT=96ec4d9823e9d0211944172da35f9f29134af990\n",
		"-DGGML_HIP=ON",
		"-DGPU_TARGETS=gfx1151",
		`"amdrocm-core-devel10.0-gfx1151-${v}"`,
		"install ffmpeg-free",
		`ENTRYPOINT ["/usr/local/bin/whisper-server"]`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Containerfile does not carry %q", want)
		}
	}
	if strings.Contains(src, "ARG BASE=") {
		t.Error("Containerfile defaults BASE; the base must be the resolved backend-rocm-10.0 pin villa passes")
	}

	sd, err := os.ReadFile("../sdserver/Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	if stage := develStage(string(sd)); stage == "" || stage != develStage(src) {
		t.Error("the build stage's RUN differs from build/sdserver's; the two builds would stop sharing it")
	}
}

// develStage returns the first RUN instruction after `FROM ${BASE} AS build`.
func develStage(src string) string {
	_, after, ok := strings.Cut(src, "FROM ${BASE} AS build\n")
	if !ok {
		return ""
	}
	i := strings.Index(after, "RUN ")
	if i < 0 {
		return ""
	}
	run := after[i:]
	end := strings.Index(run, "\n\n")
	if end < 0 {
		return run
	}
	return run[:end]
}
