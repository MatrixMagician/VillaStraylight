// Package skill is the pure core of the approved-skill feature (ADR-0051): the
// tree hash an approval records, the refusals `villa skill approve` applies, the
// skills.json document, and the launch-time staging that makes the hash the
// thing a task is actually given.
//
// A skill is a directory with a SKILL.md. Crush advertises each one in the system
// prompt as a procedure to follow, so a task mounts only the skills whose exact
// bytes the operator approved. The package does no host I/O of its own: trees
// arrive as an io/fs.FS and staging writes through a Deps seam, so every rule is
// testable with an in-memory filesystem.
package skill

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
)

// File is one regular file of a skill tree, as `villa skill approve` lists it.
type File struct {
	// Path is the slash-separated path relative to the skill directory.
	Path string
	// Exec is whether any executable bit is set.
	Exec bool
	Size int64
}

// Tree is a skill directory as the hash sees it: every regular file in sorted
// path order, and the sha256 over them.
type Tree struct {
	Files  []File
	SHA256 string
}

// HashTree hashes every regular file under fsys in sorted path order: its
// relative path, its executable bit and its bytes, each framed so that bytes
// moving between two files change the hash. A symlink or any other non-regular
// entry is an error naming its path: Crush follows symlinks, and the guest would
// resolve one to somewhere the hash never read. Empty directories are not part of
// the tree.
func HashTree(fsys fs.FS) (Tree, error) {
	var files []File
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file (%s)", path, d.Type())
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files = append(files, File{Path: path, Exec: info.Mode()&0o111 != 0, Size: info.Size()})
		return nil
	})
	if err != nil {
		return Tree{}, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	h := sha256.New()
	for i, f := range files {
		data, err := fs.ReadFile(fsys, f.Path)
		if err != nil {
			return Tree{}, fmt.Errorf("read %s: %w", f.Path, err)
		}
		exec := 0
		if f.Exec {
			exec = 1
		}
		// The size the hash frames is the bytes read, not the listed size, so a
		// file that changes between the walk and the read still hashes what it was.
		files[i].Size = int64(len(data))
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00", f.Path, exec, len(data))
		h.Write(data)
	}
	return Tree{Files: files, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}
