package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestEveryGuardedVerbOffersForce: the refusal offers --force, so every verb that can
// refuse for a busy unit must have the flag.
func TestEveryGuardedVerbOffersForce(t *testing.T) {
	for name, cmd := range map[string]*cobra.Command{
		"model swap":        newModelSwap(),
		"model resident rm": newModelResidentRm(),
		"backend set":       newBackendSet(),
		"speculation set":   newSpeculationSet(),
		"tools-mode enter":  newToolsModeEnter(),
		"tools-mode exit":   newToolsModeExit(),
		"coding-mode enter": newCodingModeEnter(),
		"coding-mode exit":  newCodingModeExit(),
	} {
		if cmd.Flags().Lookup("force") == nil {
			t.Errorf("%s has no --force flag", name)
		}
	}
}

// TestEveryUnitStoppingInferenceVerbGuardsBusy is the structural guard for #461: a verb
// that stops or restarts an inference unit reaches the busy guard, or it can cut a
// live request without saying so. Three facts hold the line:
//
//   - every swap verb (backend set, speculation set, tools-mode, coding-mode,
//     model swap, the dashboard's switch) runs through stackapply.Transact, whose frame
//     runs busyRefusal; the frame is tested in internal/stackapply;
//   - the frame's host, stackapply.TxDeps, is built in exactly one place in cmd/villa,
//     liveTxDeps, and that literal binds Busy, so no verb can ship an unguarded frame;
//   - `model resident rm`, the one verb that stops a unit outside the frame, calls
//     busyguard.Guard itself.
//
// A new unit-stopping verb that does neither fails here and must say why it is exempt.
func TestEveryUnitStoppingInferenceVerbGuardsBusy(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			ast.Inspect(decl, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				sel, ok := lit.Type.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "TxDeps" {
					return true
				}
				if fn == nil || fn.Name.Name != "liveTxDeps" {
					t.Errorf("%s builds a stackapply.TxDeps outside liveTxDeps; an unguarded frame can cut a live request (#461)", name)
					return true
				}
				bound := false
				for _, el := range lit.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Busy" {
							bound = true
						}
					}
				}
				if !bound {
					t.Errorf("%s: liveTxDeps must bind Busy", name)
				}
				return true
			})
		}
	}

	rm, err := os.ReadFile("model_resident.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rm), "busyguard.Guard(") {
		t.Error("`model resident rm` stops a unit outside the frame and must call busyguard.Guard")
	}
}
