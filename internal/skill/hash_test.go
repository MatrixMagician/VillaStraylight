package skill

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

func tree(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for p, c := range files {
		m[p] = &fstest.MapFile{Data: []byte(c), Mode: 0o644}
	}
	return m
}

func mustHash(t *testing.T, fsys fs.FS) Tree {
	t.Helper()
	tr, err := HashTree(fsys)
	if err != nil {
		t.Fatalf("HashTree: %v", err)
	}
	return tr
}

// TestHashTreeIsStableAndSensitive guards ADR-0051's approval record: the same
// tree hashes the same whatever order the filesystem lists it in, and a changed
// byte, a renamed file, a flipped executable bit and an added file each change it.
func TestHashTreeIsStableAndSensitive(t *testing.T) {
	base := map[string]string{"SKILL.md": "---\nname: x\n---\nbody", "scripts/run.py": "print(1)"}
	want := mustHash(t, tree(base))
	if again := mustHash(t, tree(base)); again.SHA256 != want.SHA256 {
		t.Fatalf("same tree, two hashes: %s vs %s", want.SHA256, again.SHA256)
	}
	if len(want.SHA256) != 64 {
		t.Fatalf("hash %q is not a hex sha256", want.SHA256)
	}

	edit := func(f func(m fstest.MapFS)) string {
		m := tree(base)
		f(m)
		return mustHash(t, m).SHA256
	}
	cases := map[string]func(m fstest.MapFS){
		"a changed byte": func(m fstest.MapFS) { m["scripts/run.py"].Data = []byte("print(2)") },
		"a renamed file": func(m fstest.MapFS) {
			m["scripts/go.py"] = m["scripts/run.py"]
			delete(m, "scripts/run.py")
		},
		"a flipped executable bit": func(m fstest.MapFS) { m["scripts/run.py"].Mode = 0o755 },
		"an added file":            func(m fstest.MapFS) { m["extra.md"] = &fstest.MapFile{Data: []byte("x"), Mode: 0o644} },
		// Moving a byte across the boundary between two files must not collide.
		"a byte moved between files": func(m fstest.MapFS) {
			m["SKILL.md"].Data = append(m["SKILL.md"].Data, 'p')
			m["scripts/run.py"].Data = []byte("rint(1)")
		},
	}
	for name, f := range cases {
		if got := edit(f); got == want.SHA256 {
			t.Errorf("%s did not change the hash", name)
		}
	}
}

// TestHashTreeListsEveryFileSorted guards the list `villa skill approve` prints:
// every regular file, by path, with its executable bit.
func TestHashTreeListsEveryFileSorted(t *testing.T) {
	m := tree(map[string]string{"b.md": "b", "SKILL.md": "s", "a/z.sh": "z"})
	m["a/z.sh"].Mode = 0o755
	got := mustHash(t, m).Files
	want := []File{{Path: "SKILL.md", Size: 1}, {Path: "a/z.sh", Exec: true, Size: 1}, {Path: "b.md", Size: 1}}
	if len(got) != len(want) {
		t.Fatalf("files = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("file %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestHashTreeRefusesAnythingButRegularFiles guards the tree the hash covers: a
// symlink or a device is named by path and never hashed, because Crush follows
// symlinks and the guest would resolve it somewhere the hash did not see.
func TestHashTreeRefusesAnythingButRegularFiles(t *testing.T) {
	for name, mode := range map[string]fs.FileMode{"a symlink": fs.ModeSymlink | 0o777, "a device": fs.ModeDevice | 0o600, "a fifo": fs.ModeNamedPipe | 0o600} {
		m := tree(map[string]string{"SKILL.md": "s"})
		m["scripts/odd"] = &fstest.MapFile{Mode: mode}
		_, err := HashTree(m)
		if err == nil {
			t.Fatalf("%s: HashTree accepted it", name)
		}
		if got := err.Error(); !strings.Contains(got, "scripts/odd") {
			t.Errorf("%s: error %q does not name the path", name, got)
		}
	}
}
