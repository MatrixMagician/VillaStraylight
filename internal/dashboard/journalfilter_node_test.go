package dashboard

import (
	"os/exec"
	"testing"
)

// TestJournalFilterJS runs the Journal panel's filter function over a fixture view
// with `node --test`. Node is a test-only tool here (the binary ships no JS
// toolchain); a host without it skips rather than fails.
func TestJournalFilterJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	out, err := exec.Command(node, "--test", "testdata/journalfilter.test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test failed: %v\n%s", err, out)
	}
}
