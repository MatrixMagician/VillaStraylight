package skill

import (
	"bufio"
	"bytes"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

// maxNameLen is Crush's bound on a skill name (v0.101.0 internal/skills/skills.go).
const maxNameLen = 64

// namePattern is the characters Crush accepts in a skill name: letters, digits
// and hyphens. The name must also equal the directory name.
var namePattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// embeddedNames are the three skills Crush ships. A task's crush.json lists them
// in disabled_skills, which matches by name across every discovered skill, so an
// approved skill of one of these names would be hidden from the task.
var embeddedNames = []string{"crush-config", "crush-hooks", "jq"}

// ValidName refuses a name Crush would reject or disabled_skills would hide.
func ValidName(name string) error {
	switch {
	case name == "":
		return fmt.Errorf("a skill needs a name")
	case len(name) > maxNameLen:
		return fmt.Errorf("skill name %q is over %d characters", name, maxNameLen)
	case !namePattern.MatchString(name):
		return fmt.Errorf("skill name %q holds a character other than a letter, digit or hyphen", name)
	case slices.Contains(embeddedNames, name):
		return fmt.Errorf("skill name %q is one of Crush's embedded skills, which every task hides; pick another name", name)
	}
	return nil
}

// Check is what `villa skill approve` applies before it records anything: the
// directory name is a valid skill name, SKILL.md exists and names the same skill,
// and the tree holds only regular files. It returns the tree the hash covers.
func Check(name string, fsys fs.FS) (Tree, error) {
	if err := ValidName(name); err != nil {
		return Tree{}, err
	}
	md, err := fs.ReadFile(fsys, "SKILL.md")
	if err != nil {
		return Tree{}, fmt.Errorf("skill %q has no readable SKILL.md: %w", name, err)
	}
	declared := frontmatterName(md)
	if declared == "" {
		return Tree{}, fmt.Errorf("skill %q: SKILL.md has no name in its frontmatter", name)
	}
	if declared != name {
		return Tree{}, fmt.Errorf("skill directory %q holds a SKILL.md that names the skill %q; Crush requires the two to match", name, declared)
	}
	tr, err := HashTree(fsys)
	if err != nil {
		return Tree{}, fmt.Errorf("skill %q: %w", name, err)
	}
	return tr, nil
}

// frontmatterName reads the name key out of the leading "---" block, and only
// there. It is not a YAML parser: the one key a skill's identity rests on is a
// scalar, optionally quoted.
func frontmatterName(md []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(md))
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "---" {
		return ""
	}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "---" {
			return ""
		}
		if v, ok := strings.CutPrefix(line, "name:"); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}
