package main

// skill.go wires `villa skill approve|ls|revoke` (ADR-0051): the cmd-tier surface over
// internal/skill. A workspace task mounts only the skills the operator approved
// by hash, and these verbs are how the operator says which.
//
// Skills live under $XDG_CONFIG_HOME/villa/skills/<name>/, a directory only a task
// reads; `villa code` keeps Crush's own host directories. approve records the
// sha256 of the tree in skills.json. None touches the stack, so none
// takes the stack lock.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/skill"
)

// skillDeps are the seams the verbs read and write through, so a test drives
// them with an in-memory directory and skills.json.
type skillDeps struct {
	load func() (skill.State, error)
	save func(skill.State) error
	list skill.ListDeps
	now  func() time.Time
}

// liveSkillDeps wires skillDeps to the real skills directory and skills.json.
func liveSkillDeps() *skillDeps {
	return &skillDeps{
		load: liveLoadSkills,
		save: func(s skill.State) error {
			return skill.Save(skill.Deps{WriteAll: func(b []byte) error { return skill.WriteFileAtomic(skill.Path(), b) }}, s)
		},
		list: liveSkillListDeps(),
		now:  time.Now,
	}
}

// liveLoadSkills reads skills.json, failing closed to no approvals.
func liveLoadSkills() (skill.State, error) {
	return skill.Load(skill.Deps{ReadAll: storeReader(skill.Path())})
}

// liveSkillListDeps binds skill.ListDeps to the skills directory. A skill
// directory that is itself a symlink or not a directory is refused at Open, so
// neither approve nor a launch ever reads through it.
func liveSkillListDeps() skill.ListDeps {
	return skill.ListDeps{
		Names: func() ([]string, error) {
			dir, err := config.SkillsDir()
			if err != nil {
				return nil, err
			}
			entries, err := os.ReadDir(dir)
			if errors.Is(err, fs.ErrNotExist) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			var names []string
			for _, e := range entries {
				// A symlinked entry is listed so Open can refuse it by name.
				if e.IsDir() || e.Type()&fs.ModeSymlink != 0 {
					names = append(names, e.Name())
				}
			}
			return names, nil
		},
		Open: liveOpenSkill,
	}
}

// liveOpenSkill opens one skill directory under the real skills directory.
func liveOpenSkill(name string) (fs.FS, error) {
	dir, err := config.SkillsDir()
	if err != nil {
		return nil, err
	}
	return liveOpenSkillAt(dir)(name)
}

// liveOpenSkillAt opens one skill directory under dir as a filesystem rooted at
// it, refusing a name that is not a single path element and a root that is a
// symlink or not a directory.
func liveOpenSkillAt(dir string) func(string) (fs.FS, error) {
	return func(name string) (fs.FS, error) {
		if name == "" || name != filepath.Base(name) {
			return nil, fmt.Errorf("%q is not a skill directory name", name)
		}
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a directory (a skill directory must not be a symlink)", path)
		}
		return os.DirFS(path), nil
	}
}

// liveDoctorSkills is doctor's ApprovedSkills seam: the same fold `villa skill ls`
// prints, over the real skills directory and skills.json.
func liveDoctorSkills() ([]skill.Status, error) {
	st, err := liveLoadSkills()
	if err != nil {
		return nil, fmt.Errorf("read skills.json: %w", err)
	}
	return skill.Statuses(liveSkillListDeps(), st)
}

// newSkill builds the `villa skill` noun.
func newSkill() *cobra.Command {
	c := &cobra.Command{
		Use:   "skill",
		Short: "Approve the skills a workspace task may load",
		Long: "A workspace task mounts only the skills you approved by hash (ADR-0051). Put a skill, a " +
			"directory holding a SKILL.md, under $XDG_CONFIG_HOME/villa/skills/<name>/, then approve it. " +
			"A skill edited after approval is not mounted until you approve it again.",
		Args: cobra.NoArgs,
	}
	c.AddCommand(newSkillApprove(), newSkillLs(), newSkillRevoke())
	return c
}

func newSkillApprove() *cobra.Command {
	return &cobra.Command{
		Use:   "approve <name>",
		Short: "Record the hash of a skill so tasks may mount it",
		Long: "Hash the skill directory (every regular file: its path, its executable bit and its bytes), " +
			"print the file list and the hash recorded, and write it to skills.json. Refuses a tree holding a " +
			"symlink or a non-regular file, a name Crush would reject, and the names crush-config, " +
			"crush-hooks and jq. Approving records the bytes you saw; it is not a review.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			os.Exit(runSkillApprove(cmd, args[0], liveSkillDeps()))
			return nil
		},
	}
}

// runSkillApprove RETURNS the exit code (no os.Exit) so tests assert output and code.
func runSkillApprove(cmd *cobra.Command, name string, d *skillDeps) int {
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	fsys, err := d.list.Open(name)
	if err != nil {
		fmt.Fprintf(errOut, "skill approve: %v\n", err)
		return exitBlocked
	}
	tree, err := skill.Check(name, fsys)
	if err != nil {
		fmt.Fprintf(errOut, "skill approve: refused: %v\n", err)
		return exitBlocked
	}
	st, err := d.load()
	if err != nil {
		fmt.Fprintf(errOut, "skill approve: read skills.json: %v\n", err)
		return exitBlocked
	}
	rec := skill.Approval{Name: name, SHA256: tree.SHA256, ApprovedAt: d.now().UTC().Format(time.RFC3339)}
	if err := d.save(st.Approve(rec)); err != nil {
		fmt.Fprintf(errOut, "skill approve: write skills.json: %v\n", err)
		return exitBlocked
	}
	fmt.Fprintf(out, "approved %s: %d files\n", name, len(tree.Files))
	for _, f := range tree.Files {
		mark := ""
		if f.Exec {
			mark = "  (executable)"
		}
		fmt.Fprintf(out, "  %s  %d bytes%s\n", f.Path, f.Size, mark)
	}
	fmt.Fprintf(out, "sha256 %s\n", tree.SHA256)
	return exitPass
}

func newSkillLs() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List skill directories and whether each is approved",
		Long: "Show each directory under the skills directory as approved, changed since approval, " +
			"refused (approve would reject it, with the reason), " +
			"unapproved or unreadable, and each approval whose directory is gone. Only an approved skill " +
			"is mounted into a task. --json emits the same rows as a schema-versioned document.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			os.Exit(runSkillLs(cmd, jsonOut, liveSkillDeps()))
			return nil
		},
	}
}

// skillLsSchema is `villa skill ls --json`'s own version, frozen by
// testdata/skill-ls.golden.json. Evolve append-only and bump it.
const skillLsSchema = 1

// skillLsJSON is the --json document: the same rows the table prints.
type skillLsJSON struct {
	SchemaVersion int          `json:"schema_version"`
	Skills        []skillLsRow `json:"skills"`
}

// skillLsRow is one directory or approval. Reason is the cause of an unreadable or
// refused verdict and is absent otherwise.
type skillLsRow struct {
	Name    string `json:"name"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
}

// runSkillLs RETURNS the exit code (no os.Exit) so tests assert output and code.
func runSkillLs(cmd *cobra.Command, asJSON bool, d *skillDeps) int {
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	st, err := d.load()
	if err != nil {
		fmt.Fprintf(errOut, "skill ls: read skills.json: %v\n", err)
		return exitBlocked
	}
	rows, err := skill.Statuses(d.list, st)
	if err != nil {
		fmt.Fprintf(errOut, "skill ls: %v\n", err)
		return exitBlocked
	}
	if asJSON {
		doc := skillLsJSON{SchemaVersion: skillLsSchema, Skills: []skillLsRow{}}
		for _, r := range rows {
			doc.Skills = append(doc.Skills, skillLsRow{Name: r.Name, Verdict: string(r.Verdict), Reason: r.Err})
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			fmt.Fprintf(errOut, "skill ls: encode: %v\n", err)
			return exitBlocked
		}
		return exitPass
	}
	if len(rows) == 0 {
		fmt.Fprintln(out, "no skills")
		return exitPass
	}
	for _, r := range rows {
		line := fmt.Sprintf("%-32s %s", r.Name, r.Verdict)
		switch r.Verdict {
		case skill.Changed, skill.Unapproved:
			line += "  (not mounted; run `villa skill approve " + r.Name + "`)"
		case skill.Missing:
			line += "  (no directory under the skills directory)"
		case skill.Unreadable:
			line += "  (" + r.Err + ")"
		case skill.Refused:
			line += "  (cannot be approved: " + r.Err + ")"
		}
		fmt.Fprintln(out, line)
	}
	return exitPass
}

func newSkillRevoke() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <name>",
		Short: "Withdraw the approval of a skill",
		Long: "Remove the approval recorded for a skill from skills.json, so no task mounts it. Use it " +
			"when a skill's directory is gone or the skill is retired. The directory itself is not touched. " +
			"Refuses a name that has no approval.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			os.Exit(runSkillRevoke(cmd, args[0], liveSkillDeps()))
			return nil
		},
	}
}

// runSkillRevoke RETURNS the exit code (no os.Exit) so tests assert output and code.
// The name is not validated: a hand-edited approval of an odd name must be
// withdrawable too.
func runSkillRevoke(cmd *cobra.Command, name string, d *skillDeps) int {
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	st, err := d.load()
	if err != nil {
		fmt.Fprintf(errOut, "skill revoke: read skills.json: %v\n", err)
		return exitBlocked
	}
	next, rec, ok := st.Revoke(name)
	if !ok {
		fmt.Fprintf(errOut, "skill revoke: no approval recorded for %q (`villa skill ls` lists them)\n", name)
		return exitBlocked
	}
	if err := d.save(next); err != nil {
		fmt.Fprintf(errOut, "skill revoke: write skills.json: %v\n", err)
		return exitBlocked
	}
	fmt.Fprintf(out, "revoked %s (approved %s, sha256 %s); its directory is untouched\n", name, rec.ApprovedAt, rec.SHA256)
	return exitPass
}
