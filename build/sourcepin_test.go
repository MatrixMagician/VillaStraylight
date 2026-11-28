// Package build_test holds the checks that span every villa-built image's build
// context under build/.
package build_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// commitArg matches a Containerfile ARG that pins upstream source by commit.
var commitArg = regexp.MustCompile(`(?m)^ARG ([A-Z_]+_COMMIT)=(\S*)$`)

// TestServiceSourcesArePinnedByFullCommit: every build context that fetches
// upstream source pins it by a full 40-hex commit, fetches that commit rather than
// a tag or branch, and compares the checked-out HEAD to it exactly. A short prefix
// or a tag is a pin someone else can move, and the image villa vetted would no
// longer be the one a later build produces.
func TestServiceSourcesArePinnedByFullCommit(t *testing.T) {
	files, err := filepath.Glob("*/Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	full := regexp.MustCompile(`^[0-9a-f]{40}$`)
	pinned := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		fetches := strings.Contains(src, "git fetch")
		args := commitArg.FindAllStringSubmatch(src, -1)
		if fetches && len(args) == 0 {
			t.Errorf("%s fetches git source but pins no *_COMMIT ARG", f)
		}
		for _, m := range args {
			name, sha := m[1], m[2]
			pinned++
			if !full.MatchString(sha) {
				t.Errorf("%s: %s=%q is not a full 40-hex commit", f, name, sha)
			}
			if !strings.Contains(src, "git fetch -q --depth 1 origin ${"+name+"}") {
				t.Errorf("%s fetches something other than ${%s}; fetch the commit, not a tag or branch", f, name)
			}
			if !strings.Contains(src, `test "$(git rev-parse HEAD)" = "${`+name+`}"`) {
				t.Errorf("%s does not compare HEAD to ${%s} exactly", f, name)
			}
		}
		if strings.Contains(src, "origin tag ") {
			t.Errorf("%s fetches by tag", f)
		}
	}
	if pinned == 0 {
		t.Fatal("no build context pins a commit; the glob found nothing to check")
	}
}
