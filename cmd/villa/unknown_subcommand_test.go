package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// walkParents visits every command in the tree that has subcommands.
func walkParents(c *cobra.Command, fn func(*cobra.Command)) {
	if len(c.Commands()) > 0 {
		fn(c)
	}
	for _, sub := range c.Commands() {
		walkParents(sub, fn)
	}
}

// TestEveryParentRejectsAnUnknownSubcommand guards #499: a parent command must
// exit non-zero on a subcommand it does not have, never print its help and
// succeed. It walks the whole tree newRoot assembles, so a future parent
// cannot regress.
func TestEveryParentRejectsAnUnknownSubcommand(t *testing.T) {
	var paths [][]string
	walkParents(newRoot(), func(c *cobra.Command) {
		if !c.HasParent() {
			return
		}
		paths = append(paths, strings.Fields(c.CommandPath())[1:])
	})
	if len(paths) == 0 {
		t.Fatal("found no parent commands")
	}
	for _, p := range paths {
		root := newRoot()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append(append([]string{}, p...), "no-such-subcommand"))
		if err := root.Execute(); err == nil {
			t.Errorf("villa %s no-such-subcommand exited 0; want an unknown-command error", strings.Join(p, " "))
		}
	}
}

// TestBackendSetNamesTheRemoval guards #499: the removed `backend set` verb
// fails and points at ADR-0048.
func TestBackendSetNamesTheRemoval(t *testing.T) {
	root := newRoot()
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"backend", "set", "rocm"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "ADR-0048") || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("want a removal error naming ADR-0048, got %v", err)
	}
}
