// Package layout is a saved, named model layout (ADR-0050): a whole-field snapshot of
// the six config.toml fields that say which models are loaded, `model`, `quant`, `ctx`,
// `speculation`, `vision` and the whole `resident` list, applied in one swap
// transaction.
//
// The set of fields is closed. A layout cannot carry a port villa serves on, a secret,
// a subsystem gate, tools mode, coding mode or the backend, so applying one written
// long ago never revokes a workspace grant or restores a rotated secret. An unset field
// is stored as unset, so applying a layout saved without speculation turns it off.
//
// The package does no host I/O of its own: the store's bytes arrive through
// jsonstore's Deps and the apply's host effects through Deps (apply.go).
package layout

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
)

// Slot is one resident slot of a layout, with its port: ports are explicit in config so
// removing a middle slot never renumbers the ones after it, and a layout keeps them.
type Slot struct {
	Model string `json:"model"`
	Quant string `json:"quant"`
	Ctx   int    `json:"ctx"`
	Port  int    `json:"port"`
}

// Layout is one saved layout: its name and the six fields it owns.
type Layout struct {
	Name        string `json:"name"`
	Model       string `json:"model"`
	Quant       string `json:"quant"`
	Ctx         int    `json:"ctx"`
	Speculation string `json:"speculation"`
	Vision      bool   `json:"vision"`
	Resident    []Slot `json:"resident"`
}

// ErrInvalidName refuses a name outside lowercase letters, digits and single hyphens.
var ErrInvalidName = errors.New("invalid layout name")

// namePattern is lowercase alphanumeric words joined by single hyphens, so a name is
// never a path, a flag or a shell word.
var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// maxNameLen bounds a name so a table column cannot be blown out by one.
const maxNameLen = 64

// ValidName refuses a name a layout may not carry.
func ValidName(name string) error {
	if len(name) > maxNameLen || !namePattern.MatchString(name) {
		return fmt.Errorf("%w %q: use lowercase letters, digits and single hyphens (at most %d characters)", ErrInvalidName, name, maxNameLen)
	}
	return nil
}

// Of snapshots cfg's six layout fields under name.
func Of(name string, cfg config.VillaConfig) Layout {
	l := Layout{Name: name, Model: cfg.Model, Quant: cfg.Quant, Ctx: cfg.Ctx, Speculation: cfg.Speculation, Vision: cfg.Vision}
	for _, r := range cfg.Resident {
		l.Resident = append(l.Resident, Slot(r))
	}
	return l
}

// Over returns cfg with its six layout fields replaced by l's and every other field
// left as it was. The values are written verbatim: apply never adjusts one.
func (l Layout) Over(cfg config.VillaConfig) config.VillaConfig {
	cfg.Model, cfg.Quant, cfg.Ctx, cfg.Speculation, cfg.Vision = l.Model, l.Quant, l.Ctx, l.Speculation, l.Vision
	cfg.Resident = nil
	for _, s := range l.Resident {
		cfg.Resident = append(cfg.Resident, config.ResidentModel(s))
	}
	return cfg
}

// Matches reports whether cfg's six fields equal l's, with an unset speculation equal
// to off, since that is what both render.
func (l Layout) Matches(cfg config.VillaConfig) bool {
	o := Of(l.Name, cfg)
	spec := func(s string) string { return cmp.Or(s, config.SpeculationOff) }
	return l.Model == o.Model && l.Quant == o.Quant && l.Ctx == o.Ctx && l.Vision == o.Vision &&
		spec(l.Speculation) == spec(o.Speculation) && slices.Equal(l.Resident, o.Resident)
}

// Status is what `villa layout ls` says about one saved layout.
type Status string

const (
	// StatusActive: the live config's six fields equal the layout's.
	StatusActive Status = "active"
	// StatusUnresolvable: the layout names a model the catalog no longer carries, so
	// it cannot be applied until the catalog has it again.
	StatusUnresolvable Status = "unresolvable"
	// StatusSaved: neither of the above.
	StatusSaved Status = ""
)

// Entry is one row of `villa layout ls`.
type Entry struct {
	Layout
	Status Status
	// Unresolvable lists the ids the catalog lacks, for StatusUnresolvable.
	Unresolvable []string
}

// List marks each saved layout against the live config cfg. known reports whether
// the catalog carries a model id. An unresolvable layout is marked so even when it
// equals cfg: it names a model nothing can serve.
func List(doc Document, cfg config.VillaConfig, known func(id string) bool) []Entry {
	entries := make([]Entry, 0, len(doc.Layouts))
	for _, l := range doc.Layouts {
		e := Entry{Layout: l}
		for _, id := range l.Models() {
			if !known(id) {
				e.Unresolvable = append(e.Unresolvable, id)
			}
		}
		switch {
		case len(e.Unresolvable) > 0:
			e.Status = StatusUnresolvable
		case l.Matches(cfg):
			e.Status = StatusActive
		}
		entries = append(entries, e)
	}
	return entries
}

// Models lists the catalog ids l names, the primary first.
func (l Layout) Models() []string {
	ids := []string{l.Model}
	for _, s := range l.Resident {
		ids = append(ids, s.Model)
	}
	return ids
}
