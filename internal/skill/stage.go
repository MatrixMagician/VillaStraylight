package skill

// stage.go is the launch half of ADR-0051. A bind mount shows the host's later
// edits and :ro stops only the guest, so a task is never handed the approved
// directory itself. The launch copies each approved skill into a directory beside
// the task record, hashes the COPY, and mounts the copy: the hash it compares with
// the approval is taken over the bytes the task can read.

import (
	"fmt"
	"io/fs"
)

// StageDeps is the host seam staging copies through.
type StageDeps struct {
	// Open returns one approved skill's source directory as a filesystem.
	Open func(name string) (fs.FS, error)
	// Write puts one file into the staged copy of name, creating its directories.
	Write func(name, rel string, data []byte, exec bool) error
	// Staged returns the staged copy of name as a filesystem, for the hash.
	Staged func(name string) fs.FS
	// Discard removes the staged copy of name.
	Discard func(name string) error
}

// Ref is a skill a task was given: its name and the sha256 villa read over the
// staged bytes. The task record lists these.
type Ref struct {
	Name   string
	SHA256 string
}

// Skip is an approved skill a task was not given, with the reason the task log
// names.
type Skip struct {
	Name   string
	Reason string
}

// Staged is the outcome of one launch's staging.
type Staged struct {
	Mounted []Ref
	Skipped []Skip
}

// Stage copies every approved skill into the staged area and keeps the ones whose
// staged bytes hash to the approval. A skill that is gone, unreadable, holds a
// non-regular file, fails to write, or hashes to something else is discarded from
// the staged area and returned in Skipped, as is an approval whose name fails
// ValidName, which no seam ever sees: a task never mounts a skill it cannot
// prove is the approved one.
func Stage(d StageDeps, st State) Staged {
	var out Staged
	for _, a := range st.Skills {
		// skills.json is checked only when `villa skill approve` writes it, so a
		// hand-edited name is untrusted here, and this is the one place the
		// document's names enter a path: refuse before any seam sees it.
		if err := ValidName(a.Name); err != nil {
			out.Skipped = append(out.Skipped, Skip{Name: a.Name, Reason: "not staged: " + err.Error()})
			continue
		}
		sha, err := stageOne(d, a)
		if err != nil {
			_ = d.Discard(a.Name)
			out.Skipped = append(out.Skipped, Skip{Name: a.Name, Reason: err.Error()})
			continue
		}
		out.Mounted = append(out.Mounted, Ref{Name: a.Name, SHA256: sha})
	}
	return out
}

func stageOne(d StageDeps, a Approval) (string, error) {
	src, err := d.Open(a.Name)
	if err != nil {
		return "", fmt.Errorf("could not be read: %w", err)
	}
	// Copy in a walk of its own rather than from HashTree's file list: the bytes
	// that matter are the ones landing in the staged copy, and the hash below is
	// taken over those.
	err = fs.WalkDir(src, ".", func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			return nil
		}
		if !e.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file (%s)", path, e.Type())
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		data, err := fs.ReadFile(src, path)
		if err != nil {
			return err
		}
		return d.Write(a.Name, path, data, info.Mode()&0o111 != 0)
	})
	if err != nil {
		return "", fmt.Errorf("could not be staged: %w", err)
	}
	tr, err := HashTree(d.Staged(a.Name))
	if err != nil {
		return "", fmt.Errorf("the staged copy could not be hashed: %w", err)
	}
	if tr.SHA256 != a.SHA256 {
		return "", fmt.Errorf("changed since it was approved (approved %s, found %s); run `villa skill approve %s` to approve the new bytes", short(a.SHA256), short(tr.SHA256), a.Name)
	}
	return tr.SHA256, nil
}

// short is the first 12 hex digits of a hash, enough to tell two apart in a log.
func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
