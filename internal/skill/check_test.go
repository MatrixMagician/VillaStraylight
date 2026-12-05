package skill

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

func skillMD(name string) string {
	return "---\nname: " + name + "\ndescription: does a thing\n---\nSteps.\n"
}

func goodSkill(name string) fstest.MapFS {
	return fstest.MapFS{"SKILL.md": &fstest.MapFile{Data: []byte(skillMD(name)), Mode: 0o644}}
}

// TestCheckAcceptsAWellFormedSkill is the control for the refusals below: a
// directory with a SKILL.md whose name is the directory's own is hashed.
func TestCheckAcceptsAWellFormedSkill(t *testing.T) {
	tr, err := Check("release-notes", goodSkill("release-notes"))
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if tr.SHA256 == "" || len(tr.Files) != 1 || tr.Files[0].Path != "SKILL.md" {
		t.Errorf("tree = %+v", tr)
	}
}

// TestCheckRefusesWhatCrushWouldRejectOrHide guards the approve refusals of ADR-0051
// (acceptance 2): a symlink or non-regular file (by path), a SKILL.md name that
// differs from the directory, a name over 64 characters or outside letters, digits
// and hyphens, and each embedded name that disabled_skills would hide. The message
// names the path or the name, so the operator knows what to fix.
func TestCheckRefusesWhatCrushWouldRejectOrHide(t *testing.T) {
	withSymlink := goodSkill("notes")
	withSymlink["scripts/link"] = &fstest.MapFile{Mode: fs.ModeSymlink | 0o777, Data: []byte("/etc/passwd")}
	withDevice := goodSkill("notes")
	withDevice["dev"] = &fstest.MapFile{Mode: fs.ModeDevice | 0o600}
	noSkillMD := fstest.MapFS{"README.md": &fstest.MapFile{Data: []byte("x"), Mode: 0o644}}
	long := strings.Repeat("a", 65)

	cases := []struct {
		label string
		name  string
		fsys  fs.FS
		want  string // a substring of the refusal
	}{
		{"a symlink", "notes", withSymlink, "scripts/link"},
		{"a non-regular file", "notes", withDevice, "dev"},
		{"a name that differs from the directory", "notes", goodSkill("other"), `"other"`},
		{"a name over 64 characters", long, goodSkill(long), "64"},
		{"a name with a path separator", "a/b", goodSkill("a/b"), `"a/b"`},
		{"a name with a space", "my skill", goodSkill("my skill"), `"my skill"`},
		{"an empty name", "", goodSkill(""), "name"},
		{"no SKILL.md", "notes", noSkillMD, "SKILL.md"},
		{"crush-config", "crush-config", goodSkill("crush-config"), "crush-config"},
		{"crush-hooks", "crush-hooks", goodSkill("crush-hooks"), "crush-hooks"},
		{"jq", "jq", goodSkill("jq"), "jq"},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			_, err := Check(tc.name, tc.fsys)
			if err == nil {
				t.Fatalf("Check accepted %s", tc.label)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("refusal %q does not name %q", err, tc.want)
			}
		})
	}
}

// TestCheckReadsTheNameFromTheFrontmatterOnly guards the parse: a "name:" line in
// the body is not the skill's name, and a quoted name is read unquoted.
func TestCheckReadsTheNameFromTheFrontmatterOnly(t *testing.T) {
	quoted := fstest.MapFS{"SKILL.md": &fstest.MapFile{Data: []byte("---\nname: \"notes\"\ndescription: d\n---\nname: other\n"), Mode: 0o644}}
	if _, err := Check("notes", quoted); err != nil {
		t.Errorf("a quoted frontmatter name was refused: %v", err)
	}
	bodyOnly := fstest.MapFS{"SKILL.md": &fstest.MapFile{Data: []byte("name: notes\nno frontmatter\n"), Mode: 0o644}}
	if _, err := Check("notes", bodyOnly); err == nil {
		t.Error("a name outside the frontmatter was accepted")
	}
}
