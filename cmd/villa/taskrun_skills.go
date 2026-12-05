package main

// taskrun_skills.go binds a task launch's skill staging to the host (ADR-0051):
// the approved skills are copied into a directory beside the task record, hashed
// there, and only what matches its approval is mounted. The pure rules are
// internal/skill's; this file owns the writes.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/MatrixMagician/VillaStraylight/internal/pathsafe"
	"github.com/MatrixMagician/VillaStraylight/internal/skill"
	"github.com/MatrixMagician/VillaStraylight/internal/taskrun"
	"github.com/MatrixMagician/VillaStraylight/internal/taskstore"
)

// liveStageSkills is the runner's StageSkills seam: skills.json and the real skills
// directory in, a staged directory under the task store out.
func liveStageSkills(store taskstore.Store) func(string) (taskrun.SkillStaging, error) {
	return func(id string) (taskrun.SkillStaging, error) {
		st, err := liveLoadSkills()
		if err != nil {
			return taskrun.SkillStaging{}, fmt.Errorf("read skills.json: %w", err)
		}
		return stageSkillsOnDisk(st, liveOpenSkill, pathsafe.DataRoot(), store.SkillsDir(id))
	}
}

// stageSkillsOnDisk stages every approval in st into stageRoot. dataRoot bounds the
// writes (pathsafe.WriteFileAtomic). With nothing approved, or nothing that
// survived, no directory is left and Dir is empty, so the render adds no mount.
func stageSkillsOnDisk(st skill.State, open func(string) (fs.FS, error), dataRoot, stageRoot string) (taskrun.SkillStaging, error) {
	if len(st.Skills) == 0 {
		return taskrun.SkillStaging{}, nil
	}
	// A fresh directory every launch: nothing a previous attempt left may be mounted.
	if err := os.RemoveAll(stageRoot); err != nil {
		return taskrun.SkillStaging{}, fmt.Errorf("clear %s: %w", stageRoot, err)
	}
	if err := os.MkdirAll(stageRoot, 0o755); err != nil {
		return taskrun.SkillStaging{}, fmt.Errorf("create %s: %w", stageRoot, err)
	}
	res := skill.Stage(skill.StageDeps{
		Open: open,
		Write: func(name, rel string, data []byte, exec bool) error {
			path := filepath.Join(stageRoot, name, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if exec {
				mode = 0o755
			}
			return pathsafe.WriteFileAtomic(dataRoot, path, data, mode)
		},
		Staged:  func(name string) fs.FS { return os.DirFS(filepath.Join(stageRoot, name)) },
		Discard: func(name string) error { return os.RemoveAll(filepath.Join(stageRoot, name)) },
	}, st)

	out := taskrun.SkillStaging{}
	for _, m := range res.Mounted {
		out.Mounted = append(out.Mounted, taskstore.SkillRef{Name: m.Name, SHA256: m.SHA256})
	}
	for _, s := range res.Skipped {
		out.Skipped = append(out.Skipped, s.Name+": "+s.Reason)
	}
	if len(out.Mounted) == 0 {
		if err := os.RemoveAll(stageRoot); err != nil {
			return taskrun.SkillStaging{}, fmt.Errorf("clear %s: %w", stageRoot, err)
		}
		return out, nil
	}
	out.Dir = stageRoot
	return out, nil
}
