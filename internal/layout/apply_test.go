package layout

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/prove"
	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
	"github.com/MatrixMagician/VillaStraylight/internal/stacklock"
)

// apply_test.go guards `villa layout apply` (ADR-0050) against a fake frame: a layout
// that does not fit, names an id the catalog lacks, or meets coding mode refuses
// before anything is saved; a layout equal to the live config is a NoOp; and a failed
// proof puts back all six fields and every unit byte for byte.

const gib = uint64(1) << 30

// host is a fake stack: a config, the unit files on disk and the frame's effects.
type host struct {
	cfg      config.VillaConfig
	units    map[string]string
	saves    int
	pulled   []string
	onDisk   map[string]bool
	proveErr bool
	// down names the services that are stopped; every other one runs.
	down  map[string]bool
	calls []string
}

// slotBytes and the envelope below: primary 20 GiB, coder 30, small 8, in a 64 GiB
// envelope with 4 GiB of headroom, so primary + coder + small = 58 is refused (60
// usable) only once a slot grows.
var sizes = map[string]uint64{"chat": 20 * gib, "coder": 30 * gib, "small": 8 * gib, "huge": 50 * gib}

func newHost() *host {
	h := &host{
		cfg: config.VillaConfig{
			Model: "chat", Quant: "Q6_K", Ctx: 32768, Backend: "rocm", InferenceSecret: "s",
			Resident: []config.ResidentModel{{Model: "small", Quant: "Q8_0", Ctx: 8192, Port: 8081}},
		},
		onDisk: map[string]bool{"chat": true, "coder": true, "small": true, "huge": true},
	}
	h.units = render(h.cfg)
	return h
}

// render is the fake stack's unit set for cfg: one unit per server, its text naming
// what it serves, so a unit that changed is visible byte for byte.
func render(cfg config.VillaConfig) map[string]string {
	units := map[string]string{"villa-llama.container": "serve " + cfg.Model + " " + cfg.Speculation}
	for _, r := range cfg.Resident {
		name, _ := orchestrate.ResidentUnitName(r.Model)
		units[name+".container"] = "serve " + r.Model
	}
	if cfg.Gateway {
		// The gateway's table is every served model id, rendered into its unit (ADR-0049).
		table := cfg.Model
		for _, r := range cfg.Resident {
			table += " " + r.Model
		}
		units["villa-gateway.container"] = "route " + table
	}
	return units
}

func (h *host) deps() Deps {
	tx := stackapply.TxDeps{
		Lock:       func() (*stacklock.Lock, error) { return nil, nil },
		LoadConfig: func() (config.VillaConfig, error) { return h.cfg, nil },
		SaveConfig: func(c config.VillaConfig) error { h.saves++; h.cfg = c; return nil },
		Capture:    func(config.VillaConfig) (map[string]string, error) { return maps.Clone(h.units), nil },
		Apply: func(c config.VillaConfig) (stackapply.Applied, error) {
			var out stackapply.Applied
			for name, text := range render(c) {
				if h.units[name] != text {
					h.units[name] = text
					out.Changed = append(out.Changed, orchestrate.Unit{Name: name, Text: text})
				}
			}
			return out, nil
		},
		Restore: func(m map[string]string) error {
			maps.Copy(h.units, m)
			return nil
		},
		RemoveUnit:   func(name string) error { delete(h.units, name); return nil },
		DaemonReload: func() error { return nil },
		IsActive: func(svc string) (string, error) {
			if h.down[svc] {
				return "inactive", nil
			}
			return "active", nil
		},
		Restart: func(svc string) error { h.calls = append(h.calls, "restart:"+svc); return nil },
		Stop:    func(svc string) error { h.calls = append(h.calls, "stop:"+svc); return nil },
		Prove: func(context.Context, string) prove.Verdict {
			if h.proveErr {
				return prove.Verdict{Status: prove.StatusFail, Detail: "not resident"}
			}
			return prove.Verdict{Status: prove.StatusPass}
		},
		ProveSlot: func(context.Context, config.VillaConfig, config.ResidentModel) prove.Verdict {
			return prove.Verdict{Status: prove.StatusPass}
		},
		Service: "villa-llama.service",
	}
	return Deps{
		Tx: tx,
		Resolve: func(id string) (catalog.Model, bool) {
			_, ok := sizes[id]
			return catalog.Model{ID: id}, ok
		},
		SizePrimary: func(target config.VillaConfig) Primary {
			return Primary{Bytes: sizes[target.Model], Envelope: 64 * gib, Headroom: 4 * gib, Port: 8080, Service: "villa-llama.service"}
		},
		SizeSlot:     func(_ config.VillaConfig, r config.ResidentModel) (uint64, error) { return sizes[r.Model], nil },
		IsDownloaded: func(m catalog.Model) bool { return h.onDisk[m.ID] },
		Pull: func(m catalog.Model) error {
			h.pulled = append(h.pulled, m.ID)
			return nil
		},
	}
}

// work is the layout an agent session wants: the coder beside the chat model, the
// small model dropped.
func work() Layout {
	return Layout{Name: "work", Model: "chat", Quant: "Q6_K", Ctx: 32768, Speculation: "ngram",
		Resident: []Slot{{Model: "coder", Quant: "Q4_K_M", Ctx: 16384, Port: 8082}}}
}

// TestApplySwitchesToTheLayout: the six fields land as saved, every other field stays,
// the dropped slot is stopped and the added one started, all in one transaction.
func TestApplySwitchesToTheLayout(t *testing.T) {
	h := newHost()
	o := Apply(h.deps(), work())
	if !o.Switched {
		t.Fatalf("Outcome = %+v, want Switched", o)
	}
	if !work().Matches(h.cfg) || h.cfg.InferenceSecret != "s" || h.cfg.Backend != "rocm" {
		t.Errorf("config = %+v, want the layout's six fields and the rest untouched", h.cfg)
	}
	if h.saves != 1 {
		t.Errorf("saved %d times, want once", h.saves)
	}
	for _, want := range []string{"stop:villa-llama-small.service", "restart:villa-llama-coder.service"} {
		if !slices.Contains(h.calls, want) {
			t.Errorf("calls %v lack %s", h.calls, want)
		}
	}
}

// TestApplyRefusesALayoutThatDoesNotFitBeforeAnySave: the fit is one calculation over
// the whole layout, primary first and then each slot through residentset.Admit, and a
// refusal names the model and the shortfall before anything is saved or pulled.
func TestApplyRefusesALayoutThatDoesNotFitBeforeAnySave(t *testing.T) {
	cases := []struct {
		name   string
		layout Layout
		want   []string
	}{
		{"a slot over what is left", Layout{Name: "x", Model: "chat",
			Resident: []Slot{{Model: "coder", Port: 8082}, {Model: "small", Port: 8083}, {Model: "huge", Port: 8084}}},
			[]string{"huge", "50.0 GiB", "2.0 GiB is free", "remove a slot"}},
		{"a slot beside a large primary", Layout{Name: "x", Model: "huge", Resident: []Slot{{Model: "coder", Port: 8082}}},
			[]string{"coder", "30.0 GiB"}},
		{"a slot on the primary's port", Layout{Name: "x", Model: "chat", Resident: []Slot{{Model: "small", Port: 8080}}},
			[]string{"small", "port"}},
		{"the primary listed again as a slot", Layout{Name: "x", Model: "chat", Resident: []Slot{{Model: "chat", Port: 8082}}},
			[]string{"chat", "twice"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost()
			h.onDisk = map[string]bool{}
			before := h.cfg
			o := Apply(h.deps(), tc.layout)
			if !o.Refused {
				t.Fatalf("Outcome = %+v, want Refused", o)
			}
			for _, want := range tc.want {
				if !strings.Contains(o.Reason, want) {
					t.Errorf("reason %q lacks %q", o.Reason, want)
				}
			}
			if strings.Contains(o.Reason, "eviction allowed") {
				t.Errorf("reason %q offers eviction, which a layout apply never does (ADR-0050)", o.Reason)
			}
			if h.saves != 0 || len(h.pulled) != 0 || !reflect.DeepEqual(h.cfg, before) {
				t.Errorf("a refused layout saved %d times and pulled %v", h.saves, h.pulled)
			}
		})
	}
}

// TestApplyRefusesAPrimaryTheRenderCannotServe: a primary refusal (a speculation the
// entry is not qualified for, a projector that does not fit) is the apply's refusal,
// naming the model, and nothing is saved.
func TestApplyRefusesAPrimaryTheRenderCannotServe(t *testing.T) {
	h := newHost()
	d := h.deps()
	d.SizePrimary = func(config.VillaConfig) Primary {
		return Primary{Refusal: "speculation: draft is not qualified for chat — refusing"}
	}
	o := Apply(d, work())
	if !o.Refused || !strings.Contains(o.Reason, "chat") || !strings.Contains(o.Reason, "draft") || h.saves != 0 {
		t.Fatalf("Outcome = %+v (saves %d), want a refusal naming the primary", o, h.saves)
	}
}

// TestApplyRefusesAnUnknownID: a layout names catalog ids; one the catalog no longer
// carries refuses, naming every such id, with nothing saved.
func TestApplyRefusesAnUnknownID(t *testing.T) {
	h := newHost()
	l := work()
	l.Resident = append(l.Resident, Slot{Model: "gone", Port: 8083})
	l.Model = "vanished"
	o := Apply(h.deps(), l)
	if !o.Refused || !strings.Contains(o.Reason, "vanished") || !strings.Contains(o.Reason, "gone") {
		t.Fatalf("Outcome = %+v, want a refusal naming both ids", o)
	}
	if h.saves != 0 {
		t.Errorf("an unknown id saved the config")
	}
}

// TestApplyRefusesWhileCodingModeIsOn: coding mode owns villa-llama's served model and
// crush.json through its own swap, so a layout refuses and names the way out.
func TestApplyRefusesWhileCodingModeIsOn(t *testing.T) {
	h := newHost()
	h.cfg.CodingMode = true
	h.cfg.AgentEnabled = true
	o := Apply(h.deps(), work())
	if !o.Refused || !strings.Contains(o.Reason, "villa coding-mode exit") || h.saves != 0 {
		t.Fatalf("Outcome = %+v (saves %d), want a coding-mode refusal", o, h.saves)
	}
}

// TestApplyOfTheLiveLayoutIsANoOp: save then apply changes nothing, so nothing is
// saved, restarted or proven.
func TestApplyOfTheLiveLayoutIsANoOp(t *testing.T) {
	h := newHost()
	o := Apply(h.deps(), Of("now", h.cfg))
	if !o.NoOp || h.saves != 0 || len(h.calls) != 0 {
		t.Fatalf("Outcome = %+v saves %d calls %v, want a NoOp", o, h.saves, h.calls)
	}
}

// TestApplyPullsMissingWeightsAfterTheFit: every model the layout names that is not on
// disk is pulled inside the Change, after the fit and before the capture; a failed
// pull stops the apply with nothing saved.
func TestApplyPullsMissingWeightsAfterTheFit(t *testing.T) {
	h := newHost()
	h.onDisk = map[string]bool{"chat": true}
	var announced []string
	d := h.deps()
	d.OnPull = func(m catalog.Model) { announced = append(announced, m.ID) }
	if o := Apply(d, work()); !o.Switched {
		t.Fatalf("Outcome = %+v, want Switched", o)
	}
	if !reflect.DeepEqual(h.pulled, []string{"coder"}) || !reflect.DeepEqual(announced, []string{"coder"}) {
		t.Errorf("pulled %v announced %v, want only the missing coder", h.pulled, announced)
	}

	h = newHost()
	h.onDisk = map[string]bool{}
	d = h.deps()
	d.Pull = func(catalog.Model) error { return errors.New("offline") }
	o := Apply(d, work())
	if o.FailedStep != "pull" || o.Err == nil || h.saves != 0 {
		t.Errorf("Outcome = %+v (saves %d), want a pull failure with nothing saved", o, h.saves)
	}
}

// TestApplyRollsBackEverySixFieldsAndEveryUnit (step 5): a failed proof restores the
// prior config's six fields and every unit file byte for byte, and removes the unit of
// the slot the layout added.
func TestApplyRollsBackEverySixFieldsAndEveryUnit(t *testing.T) {
	h := newHost()
	h.cfg.Vision = true
	h.cfg.Speculation = config.SpeculationDraft
	h.units = render(h.cfg)
	prior, priorUnits := h.cfg, maps.Clone(h.units)
	h.proveErr = true
	o := Apply(h.deps(), work())
	if !o.RolledBack || o.FailedStep != "prove" {
		t.Fatalf("Outcome = %+v, want a rollback at prove", o)
	}
	if !reflect.DeepEqual(h.cfg, prior) {
		t.Errorf("config after rollback = %+v, want the prior %+v", h.cfg, prior)
	}
	if !reflect.DeepEqual(h.units, priorUnits) {
		t.Errorf("units after rollback = %v, want the prior %v byte for byte", h.units, priorUnits)
	}
}
