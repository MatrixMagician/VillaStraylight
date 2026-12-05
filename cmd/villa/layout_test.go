package main

// layout_test.go guards the `villa layout` verbs (ADR-0050): save records the live
// config's six fields under the stack lock and says when it replaces a layout, ls
// marks the live layout and an unresolvable one, and apply maps the frame's outcome
// to the exit code and the words the operator reads. The apply itself is
// internal/layout's, tested there against a fake frame.

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/layout"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/prove"
	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
	"github.com/MatrixMagician/VillaStraylight/internal/stacklock"
)

// layoutFixture is a live config and an in-memory layouts.json.
type layoutFixture struct {
	cfg        config.VillaConfig
	data       []byte
	writes     int
	proveFail  bool
	reconciled []config.VillaConfig
}

func newLayoutFixture() *layoutFixture {
	return &layoutFixture{cfg: config.VillaConfig{
		Model: "chat", Quant: "Q6_K", Ctx: 32768, Backend: "rocm", InferenceSecret: "s",
		Resident: []config.ResidentModel{{Model: "coder", Quant: "Q4", Ctx: 16384, Port: 8081}},
	}}
}

func (f *layoutFixture) deps() layoutDeps {
	tx := stackapply.TxDeps{
		Lock:       func() (*stacklock.Lock, error) { return nil, nil },
		LoadConfig: func() (config.VillaConfig, error) { return f.cfg, nil },
		SaveConfig: func(c config.VillaConfig) error { f.cfg = c; return nil },
		Capture:    func(config.VillaConfig) (map[string]string, error) { return map[string]string{}, nil },
		Apply: func(config.VillaConfig) (stackapply.Applied, error) {
			return stackapply.Applied{Changed: []orchestrate.Unit{{Name: "villa-llama.container"}}}, nil
		},
		Restore:      func(map[string]string) error { return nil },
		RemoveUnit:   func(string) error { return nil },
		DaemonReload: func() error { return nil },
		IsActive:     func(string) (string, error) { return "active", nil },
		Restart:      func(string) error { return nil },
		Stop:         func(string) error { return nil },
		Prove: func(context.Context, string) prove.Verdict {
			if f.proveFail {
				return prove.Verdict{Status: prove.StatusFail, Detail: "GTT-used below the floor"}
			}
			return prove.Verdict{Status: prove.StatusPass}
		},
		ProveSlot: func(context.Context, config.VillaConfig, config.ResidentModel) prove.Verdict {
			return prove.Verdict{Status: prove.StatusPass}
		},
		Service: installServiceName,
	}
	known := map[string]bool{"chat": true, "coder": true, "small": true}
	return layoutDeps{
		store: layout.StoreDeps{
			ReadAll:  func() ([]byte, error) { return f.data, nil },
			WriteAll: func(b []byte) error { f.writes++; f.data = append([]byte(nil), b...); return nil },
		},
		loadConfig: func() (config.VillaConfig, error) { return f.cfg, nil },
		known:      func(id string) bool { return known[id] },
		apply: func(io.Writer) layout.Deps {
			return layout.Deps{
				Tx:      tx,
				Resolve: func(id string) (catalog.Model, bool) { return catalog.Model{ID: id}, known[id] },
				SizePrimary: func(config.VillaConfig) layout.Primary {
					return layout.Primary{Bytes: 10 << 30, Envelope: 64 << 30, Headroom: 2 << 30, Port: 8080, Service: installServiceName}
				},
				SizeSlot:     func(config.VillaConfig, config.ResidentModel) (uint64, error) { return 10 << 30, nil },
				IsDownloaded: func(catalog.Model) bool { return true },
				Pull:         func(catalog.Model) error { return nil },
			}
		},
		reconcile: func(_, _ io.Writer, cfg config.VillaConfig) { f.reconciled = append(f.reconciled, cfg) },
	}
}

func layoutCmd() (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	cmd := &cobra.Command{Use: "layout"}
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	return cmd, &out, &errOut
}

// TestLayoutVerbsAreRegistered: save, apply and ls are reachable under `villa layout`,
// and apply offers --force for the busy guard's refusal.
func TestLayoutVerbsAreRegistered(t *testing.T) {
	noun, _, err := newRoot().Find([]string{"layout"})
	if err != nil || noun.Name() != "layout" {
		t.Fatalf("`villa layout` is not registered: %v", err)
	}
	found := map[string]*cobra.Command{}
	for _, c := range noun.Commands() {
		found[c.Name()] = c
	}
	for _, verb := range []string{"save", "apply", "ls"} {
		if found[verb] == nil {
			t.Errorf("`villa layout %s` is not registered", verb)
		}
	}
	if a := found["apply"]; a != nil && a.Flags().Lookup("force") == nil {
		t.Error("`villa layout apply` has no --force flag")
	}
}

// TestLayoutSaveRecordsTheLiveLayoutAndSaysWhenItReplaces: a save writes the six
// fields, and a second save under the same name replaces it and says so.
func TestLayoutSaveRecordsTheLiveLayoutAndSaysWhenItReplaces(t *testing.T) {
	f := newLayoutFixture()
	cmd, out, errOut := layoutCmd()
	if code := runLayoutSave(cmd, "work", f.deps()); code != exitPass {
		t.Fatalf("exit = %d (stderr %q)", code, errOut.String())
	}
	if !strings.Contains(out.String(), "saved layout work") || strings.Contains(out.String(), "replaced") {
		t.Errorf("stdout = %q, want a new save reported", out.String())
	}
	doc, err := layout.Load(f.deps().store)
	if l, ok := doc.Find("work"); err != nil || !ok || !l.Matches(f.cfg) {
		t.Fatalf("stored = %+v, %v; want the live six fields", doc, err)
	}

	cmd, out, _ = layoutCmd()
	f.cfg.Ctx = 8192
	if code := runLayoutSave(cmd, "work", f.deps()); code != exitPass || !strings.Contains(out.String(), "replaced layout work") {
		t.Errorf("exit = %d stdout = %q, want the replacement reported", code, out.String())
	}
}

// TestLayoutSaveRefusesAnInvalidName: nothing is written for a name a layout may not
// carry.
func TestLayoutSaveRefusesAnInvalidName(t *testing.T) {
	f := newLayoutFixture()
	cmd, _, errOut := layoutCmd()
	if code := runLayoutSave(cmd, "../Work", f.deps()); code != exitBlocked || f.writes != 0 {
		t.Fatalf("exit = %d writes = %d, want a refusal with nothing written", code, f.writes)
	}
	if !strings.Contains(errOut.String(), "lowercase") {
		t.Errorf("stderr = %q, want the naming rule", errOut.String())
	}
}

// TestLayoutSaveWaitsForTheStackLock: save reads the config under the stack lock, so
// it never records a config a swap in flight is about to roll back.
func TestLayoutSaveWaitsForTheStackLock(t *testing.T) {
	f := newLayoutFixture()
	requireWaitsForStackLock(t, func() {
		cmd, _, _ := layoutCmd()
		runLayoutSave(cmd, "work", f.deps())
	})
}

// TestLayoutLsMarksTheLiveAndTheUnresolvable: ls lists every layout, marks the one
// the live config matches, and names the ids of one the catalog cannot resolve.
func TestLayoutLsMarksTheLiveAndTheUnresolvable(t *testing.T) {
	f := newLayoutFixture()
	d := f.deps()
	gone := f.cfg
	gone.Resident = []config.ResidentModel{{Model: "vanished", Port: 8082}}
	for _, l := range []layout.Layout{layout.Of("work", f.cfg), layout.Of("chat-only", config.VillaConfig{Model: "chat"}), layout.Of("old", gone)} {
		if _, err := layout.Save(d.store, l); err != nil {
			t.Fatal(err)
		}
	}
	cmd, out, _ := layoutCmd()
	if code := runLayoutLs(cmd, d); code != exitPass {
		t.Fatalf("exit = %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("ls printed %d lines, want a header and three layouts:\n%s", len(lines), out.String())
	}
	for _, want := range []struct{ name, mark string }{{"work", "active"}, {"old", "unresolvable: vanished"}} {
		found := false
		for _, line := range lines {
			found = found || (strings.HasPrefix(line, want.name+" ") && strings.Contains(line, want.mark))
		}
		if !found {
			t.Errorf("no line for %s marked %q:\n%s", want.name, want.mark, out.String())
		}
	}
	if strings.Contains(lines[2], "active") {
		t.Errorf("chat-only is not the live layout: %q", lines[2])
	}
}

// TestLayoutApplyMapsTheOutcome: a switch exits 0 and reconciles the chat UI, an
// unknown name and a failed proof exit 1 with words the operator can act on.
func TestLayoutApplyMapsTheOutcome(t *testing.T) {
	f := newLayoutFixture()
	d := f.deps()
	small := f.cfg
	small.Resident = []config.ResidentModel{{Model: "small", Port: 8082}}
	if _, err := layout.Save(d.store, layout.Of("small", small)); err != nil {
		t.Fatal(err)
	}

	cmd, out, errOut := layoutCmd()
	if code := runLayoutApply(cmd, "small", false, d); code != exitPass {
		t.Fatalf("exit = %d (stderr %q)", code, errOut.String())
	}
	if !strings.Contains(out.String(), "switched to layout small") || len(f.reconciled) != 1 {
		t.Errorf("stdout = %q reconciled %d, want the switch reported and the chat UI reconciled", out.String(), len(f.reconciled))
	}

	cmd, out, _ = layoutCmd()
	if code := runLayoutApply(cmd, "small", false, d); code != exitPass || !strings.Contains(out.String(), "already live") {
		t.Errorf("exit = %d stdout = %q, want the live layout reported as a no-op", code, out.String())
	}

	cmd, _, errOut = layoutCmd()
	if code := runLayoutApply(cmd, "nope", false, d); code != exitBlocked || !strings.Contains(errOut.String(), "villa layout ls") {
		t.Errorf("exit = %d stderr = %q, want an unknown name refused with the way to list", code, errOut.String())
	}

	f.proveFail = true
	if _, err := layout.Save(d.store, layout.Of("work", newLayoutFixture().cfg)); err != nil {
		t.Fatal(err)
	}
	cmd, _, errOut = layoutCmd()
	if code := runLayoutApply(cmd, "work", false, d); code != exitBlocked ||
		!strings.Contains(errOut.String(), "rolled back") || !strings.Contains(errOut.String(), "GTT-used below the floor") {
		t.Errorf("exit = %d stderr = %q, want the rollback and the proof detail", code, errOut.String())
	}
}
