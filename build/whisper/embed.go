// Package whisper carries villa-stt's build context as embedded files, so
// `villa build voice` and `villa install --voice` can build the whisper-server
// image from the shipped binary on a host that has no checkout of this repository
// (ADR-0052). The embed set is the Containerfile and nothing else.
package whisper

import "embed"

// Context is the build context written to a temporary directory before podman
// builds it.
//
//go:embed Containerfile
var Context embed.FS
