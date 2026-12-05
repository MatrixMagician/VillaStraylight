package layout

import (
	"reflect"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// layout_test.go guards what `villa layout ls` shows (ADR-0050): which saved layouts
// match the live config by equality of the six fields, with an unset speculation equal
// to off, and which name a model the catalog no longer carries.

func known(ids ...string) func(string) bool {
	return func(id string) bool {
		for _, k := range ids {
			if k == id {
				return true
			}
		}
		return false
	}
}

// TestListMarksEveryMatchingLayout: zero, one or several layouts can match, and a
// layout that differs in any one of the six fields does not.
func TestListMarksEveryMatchingLayout(t *testing.T) {
	live := twoSlotConfig()
	otherCtx := Of("ctx", live)
	otherCtx.Ctx = 8192
	otherPort := Of("port", live)
	otherPort.Resident[1].Port = 8084
	doc := Document{Layouts: []Layout{Of("work", live), otherCtx, Of("copy", live), otherPort}}

	var marked []string
	for _, e := range List(doc, live, known("chat", "coder", "small")) {
		if e.Status == StatusActive {
			marked = append(marked, e.Name)
		}
	}
	if !reflect.DeepEqual(marked, []string{"work", "copy"}) {
		t.Errorf("active = %v, want work and copy", marked)
	}
	none := live
	none.Vision = false
	for _, e := range List(doc, none, known("chat", "coder", "small")) {
		if e.Status == StatusActive {
			t.Errorf("%s is marked active against a config whose vision differs", e.Name)
		}
	}
}

// TestListTreatsUnsetSpeculationAsOff: both render no speculation, so a layout saved
// with one matches a live config with the other, either way round.
func TestListTreatsUnsetSpeculationAsOff(t *testing.T) {
	for _, pair := range [][2]string{{"", config.SpeculationOff}, {config.SpeculationOff, ""}} {
		saved, live := twoSlotConfig(), twoSlotConfig()
		saved.Speculation, live.Speculation = pair[0], pair[1]
		got := List(Document{Layouts: []Layout{Of("a", saved)}}, live, known("chat", "coder", "small"))
		if got[0].Status != StatusActive {
			t.Errorf("saved %q, live %q: status %q, want active", pair[0], pair[1], got[0].Status)
		}
	}
	saved, live := twoSlotConfig(), twoSlotConfig()
	saved.Speculation, live.Speculation = config.SpeculationNgram, ""
	if got := List(Document{Layouts: []Layout{Of("a", saved)}}, live, known("chat", "coder", "small")); got[0].Status == StatusActive {
		t.Error("ngram must not match an unset speculation")
	}
}

// TestListMarksAnUnresolvableLayout: a layout naming an id the catalog lacks is shown
// as unresolvable with the ids, never as a plain non-match, even if it equals the
// live config.
func TestListMarksAnUnresolvableLayout(t *testing.T) {
	live := twoSlotConfig()
	got := List(Document{Layouts: []Layout{Of("work", live)}}, live, known("chat"))
	if got[0].Status != StatusUnresolvable || !reflect.DeepEqual(got[0].Unresolvable, []string{"coder", "small"}) {
		t.Errorf("entry = %+v, want unresolvable naming coder and small", got[0])
	}
}
