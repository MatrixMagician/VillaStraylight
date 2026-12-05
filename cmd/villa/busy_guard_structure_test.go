package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestEveryGuardedVerbOffersForce: the refusal offers --force, so every verb that can
// refuse for a busy unit must have the flag.
func TestEveryGuardedVerbOffersForce(t *testing.T) {
	for name, cmd := range map[string]*cobra.Command{
		"model swap":         newModelSwap(),
		"model resident add": newModelResidentAdd(),
		"model resident rm":  newModelResidentRm(),
		"speculation set":    newSpeculationSet(),
		"tools-mode enter":   newToolsModeEnter(),
		"tools-mode exit":    newToolsModeExit(),
		"coding-mode enter":  newCodingModeEnter(),
		"coding-mode exit":   newCodingModeExit(),
	} {
		if cmd.Flags().Lookup("force") == nil {
			t.Errorf("%s has no --force flag", name)
		}
	}
}

// TestEveryUnitStoppingInferenceVerbGuardsBusy is the structural guard for #461: a verb
// that stops or restarts an inference unit reaches the busy guard, or it can cut a
// live request without saying so. Two facts hold the line:
//
//   - every swap verb (speculation set, tools-mode, coding-mode, model swap, the
//     dashboard's switch, `model resident add|rm` and `layout apply`, ADR-0050) runs
//     through stackapply.Transact, whose frame runs busyRefusal for the served unit and
//     every slot the change stops; the frame is tested in internal/stackapply;
//   - the frame's host, stackapply.TxDeps, is built in exactly one place in cmd/villa,
//     liveTxDeps, and that literal binds Busy and BusySlot, so no verb can ship an
//     unguarded frame.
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
				bound := map[string]bool{}
				for _, el := range lit.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok {
							bound[k.Name] = true
						}
					}
				}
				for _, field := range []string{"Busy", "BusySlot"} {
					if !bound[field] {
						t.Errorf("%s: liveTxDeps must bind %s", name, field)
					}
				}
				return true
			})
		}
	}
}
