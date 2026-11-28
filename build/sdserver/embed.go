// Package sdserver carries villa-image's build context as embedded files, so
// `villa build image` and `villa install --image` can build the sd-server image
// from the shipped binary on a host that has no checkout of this repository
// (ADR-0052). The embed set is the Containerfile and nothing else.
package sdserver

import "embed"

// Context is the build context written to a temporary directory before podman
// builds it.
//
//go:embed Containerfile
var Context embed.FS
