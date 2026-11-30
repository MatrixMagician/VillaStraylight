package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// removedNames is every backend name ADR-0048 removed.
var removedNames = []string{"rocm-7.2.4", "rocm-6.4.4", "rocm-6.4.4-rocwmma", "vulkan"} // ADR-0048

// TestRemovedBackendLoadsAsROCm guards ADR-0048's migration read: a config naming a
// removed backend loads as backend "rocm" and says which name it replaced, on every
// parse path, so no caller ever resolves a removed name.
func TestRemovedBackendLoadsAsROCm(t *testing.T) {
	for _, name := range removedNames {
		t.Run(name, func(t *testing.T) {
			body := "model = \"m\"\nbackend = \"" + name + "\"\n"
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			fromDir, err := LoadVillaFrom(dir)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := Parse([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			for path, cfg := range map[string]VillaConfig{"LoadVillaFrom": fromDir, "Parse": parsed} {
				if cfg.Backend != "rocm" || cfg.RemovedBackend != name {
					t.Errorf("%s: Backend=%q RemovedBackend=%q, want rocm and %q", path, cfg.Backend, cfg.RemovedBackend, name)
				}
			}
		})
	}
}

// TestRemovedBackendSaveKeepsTheOldNameUntilApplied guards the rollback half of the
// migration: a save of a config whose migration has not been applied writes the
// removed name back, so a failed cutover restores the bytes the operator had. Only
// a save with RemovedBackend cleared, which the transaction frame does on commit,
// writes rocm.
func TestRemovedBackendSaveKeepsTheOldNameUntilApplied(t *testing.T) {
	for _, name := range removedNames {
		t.Run(name, func(t *testing.T) {
			cfg, err := Parse([]byte("backend = \"" + name + "\"\n"))
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := SaveVillaTo(dir, cfg); err != nil {
				t.Fatal(err)
			}
			if got := readBackendLine(t, dir); got != `backend = "`+name+`"` {
				t.Errorf("unapplied save wrote %s, want the removed name kept", got)
			}

			cfg.RemovedBackend = ""
			if err := SaveVillaTo(dir, cfg); err != nil {
				t.Fatal(err)
			}
			if got := readBackendLine(t, dir); got != `backend = "rocm"` {
				t.Errorf("applied save wrote %s, want backend = \"rocm\"", got)
			}
			after, err := LoadVillaFrom(dir)
			if err != nil {
				t.Fatal(err)
			}
			if after.RemovedBackend != "" {
				t.Errorf("after the applied save RemovedBackend = %q, want empty", after.RemovedBackend)
			}
		})
	}
}

// TestLiveBackendNamesAreNotMigrated: the names that still resolve, and a name that
// was never a backend, load as written. An unknown name is BackendFor's to refuse
// (fail closed), never this read's to rewrite.
func TestLiveBackendNamesAreNotMigrated(t *testing.T) {
	for _, name := range []string{"", "rocm", "rocm-10.0", "metal", "rocm-6.4.5"} {
		cfg, err := Parse([]byte("backend = \"" + name + "\"\n"))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Backend != name || cfg.RemovedBackend != "" {
			t.Errorf("%q: Backend=%q RemovedBackend=%q, want it unchanged and no migration", name, cfg.Backend, cfg.RemovedBackend)
		}
	}
}

func readBackendLine(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "backend") {
			return line
		}
	}
	return ""
}
