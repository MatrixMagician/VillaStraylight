package layout

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// store_test.go guards layouts.json (ADR-0050): a saved layout reads back with its six
// fields intact, a name outside the allowed alphabet is refused, a store this villa
// cannot read is refused rather than read as empty or overwritten, and a save over a
// name replaces that layout.

// memory is a buffer-backed store seam that counts writes.
type memory struct {
	data   []byte
	writes int
}

func (m *memory) deps() StoreDeps {
	return StoreDeps{
		ReadAll:  func() ([]byte, error) { return m.data, nil },
		WriteAll: func(b []byte) error { m.writes++; m.data = append([]byte(nil), b...); return nil },
	}
}

// twoSlotConfig is a live config with every layout field set and fields a layout does
// not own set too, so a test can tell the two apart.
func twoSlotConfig() config.VillaConfig {
	return config.VillaConfig{
		Model: "chat", Quant: "Q6_K", Ctx: 32768, Speculation: config.SpeculationNgram, Vision: true,
		Resident: []config.ResidentModel{
			{Model: "coder", Quant: "Q4_K_M", Ctx: 16384, Port: 8081},
			{Model: "small", Quant: "Q8_0", Ctx: 8192, Port: 8083},
		},
		Backend: "rocm", InferenceSecret: "secret", DashboardPort: 8888, ToolsMode: true,
	}
}

// TestSaveThenLoadRoundTripsTheSixFields: what Save records is what Load returns, field
// for field, and nothing a layout does not own is stored.
func TestSaveThenLoadRoundTripsTheSixFields(t *testing.T) {
	m := &memory{}
	want := Of("work", twoSlotConfig())
	if replaced, err := Save(m.deps(), want); err != nil || replaced {
		t.Fatalf("Save = %v, %v; want a new layout and no error", replaced, err)
	}
	doc, err := Load(m.deps())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got, ok := doc.Find("work")
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("Find(work) = %+v, %v; want %+v", got, ok, want)
	}
	if got.Model != "chat" || got.Quant != "Q6_K" || got.Ctx != 32768 || got.Speculation != "ngram" || !got.Vision ||
		len(got.Resident) != 2 || got.Resident[1] != (Slot{Model: "small", Quant: "Q8_0", Ctx: 8192, Port: 8083}) {
		t.Fatalf("layout = %+v, want the six fields of the config", got)
	}
	if !json.Valid(m.data) {
		t.Fatalf("layouts.json is not JSON: %s", m.data)
	}
	for _, leaked := range []string{"secret", "8888", "rocm", "tools_mode"} {
		if strings.Contains(string(m.data), leaked) {
			t.Errorf("layouts.json carries %q, a field a layout does not own: %s", leaked, m.data)
		}
	}
	if doc.SchemaVersion != SchemaVersion() {
		t.Errorf("schema_version = %d, want %d", doc.SchemaVersion, SchemaVersion())
	}
}

// TestSaveRefusesAnInvalidName: a name is lowercase letters, digits and hyphens, so it
// can never carry a path or a shell metacharacter. Nothing is written for a refused one.
func TestSaveRefusesAnInvalidName(t *testing.T) {
	for _, name := range []string{"", "Work", "two words", "../etc", "a/b", "-lead", "trail-", "a--b", "ünï", "x;rm"} {
		m := &memory{}
		if _, err := Save(m.deps(), Of(name, twoSlotConfig())); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Save(%q) err = %v, want ErrInvalidName", name, err)
		}
		if m.writes != 0 {
			t.Errorf("Save(%q) wrote the store", name)
		}
	}
	for _, name := range []string{"work", "a", "chat-2", "x9-y"} {
		if err := ValidName(name); err != nil {
			t.Errorf("ValidName(%q) = %v, want nil", name, err)
		}
	}
}

// TestANewerSchemaIsRefused: a store written by a newer villa is neither read as
// empty (every layout would vanish from ls) nor overwritten by a save.
func TestANewerSchemaIsRefused(t *testing.T) {
	for _, data := range []string{`{"layouts":[],"schema_version":99}`, `{not json`} {
		m := &memory{data: []byte(data)}
		if _, err := Load(m.deps()); !errors.Is(err, ErrUnreadable) {
			t.Errorf("Load(%s) err = %v, want ErrUnreadable", data, err)
		}
		if _, err := Save(m.deps(), Of("work", twoSlotConfig())); !errors.Is(err, ErrUnreadable) {
			t.Errorf("Save over %s err = %v, want ErrUnreadable", data, err)
		}
		if m.writes != 0 || string(m.data) != data {
			t.Errorf("a store this villa cannot read was overwritten: %s", m.data)
		}
	}
	if doc, err := Load((&memory{}).deps()); err != nil || len(doc.Layouts) != 0 {
		t.Errorf("an absent store must load empty, got %+v, %v", doc, err)
	}
}

// TestSaveOverANameReplacesIt: a save under an existing name replaces that layout in
// place, says so, and leaves the others alone.
func TestSaveOverANameReplacesIt(t *testing.T) {
	m := &memory{}
	if _, err := Save(m.deps(), Of("work", twoSlotConfig())); err != nil {
		t.Fatal(err)
	}
	chat := twoSlotConfig()
	chat.Resident = nil
	if _, err := Save(m.deps(), Of("chat", chat)); err != nil {
		t.Fatal(err)
	}
	next := twoSlotConfig()
	next.Ctx = 8192
	replaced, err := Save(m.deps(), Of("work", next))
	if err != nil || !replaced {
		t.Fatalf("Save over work = %v, %v; want replaced", replaced, err)
	}
	doc, _ := Load(m.deps())
	if len(doc.Layouts) != 2 || doc.Layouts[0].Name != "work" || doc.Layouts[0].Ctx != 8192 || doc.Layouts[1].Name != "chat" {
		t.Fatalf("layouts = %+v, want work replaced in place and chat kept", doc.Layouts)
	}
}
