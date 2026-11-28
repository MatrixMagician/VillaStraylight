package doctor

// built_images.go is the built-images finding (ADR-0052): a villa-built service
// image is built on each host, never pulled, so the image a rendered unit names can
// be absent, typically after an upgrade moved the vetted digest to one only the dev
// host built. While it is absent every stack apply refuses, so the finding names
// the unit, the reference and the `villa build` command that builds it.

import (
	"fmt"
	"strings"

	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
)

// BuiltImage is one rendered unit that names a villa-built image, and whether this
// host's image store holds it. Build is the command that builds it.
type BuiltImage struct {
	Unit, Ref, Build string
	Held             bool
}

// builtImagesFinding folds the store's answer for the rendered units. No rendered
// unit naming a villa-built image is no finding, never a PASS-by-default.
func (d Deps) builtImagesFinding(units []orchestrate.Unit) (Finding, bool) {
	if d.BuiltImages == nil {
		return Finding{}, false
	}
	f := Finding{
		ID:         "built-images",
		Name:       "Villa-built images",
		Provenance: "podman image exists, per villa-built image a rendered unit names",
	}
	images, err := d.BuiltImages(units)
	if err != nil {
		f.Tier, f.Status = tierWarn, statusWarn
		f.Detail = "could not read whether this host holds the villa-built images its units name: " + err.Error()
		f.Remediation = "check `podman image ls`, then re-run `villa doctor`"
		f.Raw = err.Error()
		return f, true
	}
	if len(images) == 0 {
		return Finding{}, false
	}
	var held, missing, builds []string
	for _, b := range images {
		if b.Held {
			held = append(held, b.Unit)
			continue
		}
		missing = append(missing, fmt.Sprintf("%s names %s", b.Unit, b.Ref))
		builds = append(builds, "`"+b.Build+"`")
	}
	f.Tier = tierBlock
	if len(missing) == 0 {
		f.Status = statusPass
		f.Detail = "this host holds the image each villa-built unit names: " + strings.Join(held, ", ")
		return f, true
	}
	f.Status = statusFail
	f.Detail = strings.Join(missing, "; ") + ", which this host's image store does not hold; " +
		"every stack apply refuses until it is built"
	f.Remediation = "run " + strings.Join(builds, " and ") + ": a villa-built image is built on each host, once after an upgrade"
	return f, true
}
