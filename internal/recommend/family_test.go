package recommend

import (
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/inference"
)

// TestDefaultBackendResolves: recommend names its backend as a string rather than
// importing the seam's choice, so the two can drift. A recommended name BackendFor
// refuses would hand install a config no stack apply can render.
func TestDefaultBackendResolves(t *testing.T) {
	if _, err := inference.BackendFor(defaultBackend); err != nil {
		t.Errorf("recommend's default backend %q does not resolve: %v", defaultBackend, err)
	}
}
