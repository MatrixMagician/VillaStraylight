package dashboard

import (
	"os/exec"
	"testing"
)

// TestRailJS runs the Models rail's row folding over fixture rows with `node --test`,
// including the rule that an Unknown row renders as Unknown and never as 0 tok/s.
// Node is a test-only tool here (the binary ships no JS toolchain); a host without it
// skips rather than fails.
func TestRailJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	out, err := exec.Command(node, "--test", "testdata/rail.test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test failed: %v\n%s", err, out)
	}
}
