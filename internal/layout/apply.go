package layout

// apply.go is `villa layout apply` (ADR-0050): one Change run in the swap transaction
// frame, so the whole layout fits or is refused, and switches or rolls back, as one.
//
// The Change resolves every model through the catalog, fit-checks the whole layout,
// pulls missing weights, and returns the config with the six fields replaced. Every
// refusal happens there, before the frame captures or saves anything. The frame then
// stops the slots the layout drops, starts the ones it adds, restarts the primary,
// proves the primary and every slot it started, and rolls the whole layout back on
// any failure.
//
// Apply never changes a saved value: ADR-0024's fallback to default_ctx does not run,
// so a layout that fit when it was saved and does not fit now is refused, and the live
// config after a switch matches the layout it was given.

import (
	"fmt"
	"strings"

	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/residentset"
	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
)

// Primary is the primary sized the way the render serves it.
type Primary struct {
	// Bytes is the primary server's footprint: weights, KV, prompt cache, and the draft
	// and projector when it serves them. The headroom is not in it.
	Bytes uint64
	// Envelope is the usable memory envelope after the subsystem reservations, and
	// Headroom the one reserve the whole set shares.
	Envelope, Headroom uint64
	// Port and Service are where the primary serves, so a slot that claims either is
	// refused as a collision.
	Port    int
	Service string
	// Refusal is why the primary cannot be served as the layout asks (it does not fit
	// alone, or a speculation or projector the entry cannot serve), or "".
	Refusal string
}

// Deps is the host an apply runs against. cmd/villa wires the live frame, the catalog,
// recommend's fit math and the verified downloader; tests wire fakes. OnPull may be nil.
type Deps struct {
	Tx      stackapply.TxDeps
	Resolve func(id string) (catalog.Model, bool)
	// SizePrimary sizes target's primary at its saved ctx, speculation and vision, under
	// the live tools mode.
	SizePrimary func(target config.VillaConfig) Primary
	// SizeSlot sizes one resident slot of target, the way `model resident add` does.
	SizeSlot     func(target config.VillaConfig, slot config.ResidentModel) (uint64, error)
	IsDownloaded func(catalog.Model) bool
	Pull         func(catalog.Model) error
	OnPull       func(catalog.Model)
}

// Apply runs l as one swap transaction and returns the frame's outcome.
func Apply(d Deps, l Layout) stackapply.Outcome {
	return stackapply.Transact(d.Tx, func(cfg config.VillaConfig) (config.VillaConfig, *stackapply.Outcome) {
		refuse := func(format string, a ...any) (config.VillaConfig, *stackapply.Outcome) {
			return cfg, &stackapply.Outcome{Refused: true, Reason: fmt.Sprintf(format, a...)}
		}
		if subsystem.CodingModeOn(cfg) {
			return refuse("coding mode is on, and it owns the served model through its own swap — run `villa coding-mode exit`, then apply %s", l.Name)
		}
		if l.Matches(cfg) {
			return cfg, &stackapply.Outcome{NoOp: true}
		}
		models, unknown := resolve(d, l)
		if len(unknown) > 0 {
			return refuse("layout %s names %s, not in the catalog — check `catalog_path`, or save the layout again", l.Name, strings.Join(unknown, ", "))
		}
		target := l.Over(cfg)
		if reason := fit(d, target); reason != "" {
			return refuse("layout %s does not fit: %s", l.Name, reason)
		}
		for _, m := range models {
			if d.IsDownloaded(m) {
				continue
			}
			if d.OnPull != nil {
				d.OnPull(m)
			}
			if err := d.Pull(m); err != nil {
				return cfg, &stackapply.Outcome{FailedStep: "pull", Err: fmt.Errorf("pull %s: %w", m.ID, err)}
			}
		}
		return target, nil
	})
}

// resolve looks up every model l names, the primary first, and lists the ids the
// catalog lacks.
func resolve(d Deps, l Layout) (models []catalog.Model, unknown []string) {
	for _, id := range l.Models() {
		m, ok := d.Resolve(id)
		if !ok {
			unknown = append(unknown, id)
			continue
		}
		models = append(models, m)
	}
	return models, unknown
}

// fit is the one calculation over the whole layout: the primary sized as the render
// serves it, then each slot admitted through residentset.Admit in saved order with
// eviction off. It returns the first refusal, naming the model and the shortfall, or "".
func fit(d Deps, target config.VillaConfig) string {
	p := d.SizePrimary(target)
	if p.Refusal != "" {
		return fmt.Sprintf("the primary %s: %s", target.Model, p.Refusal)
	}
	set := residentset.Set{Envelope: p.Envelope, Slots: []residentset.Slot{{
		Model: target.Model, Quant: target.Quant, Ctx: target.Ctx, Port: p.Port, Unit: p.Service, Primary: true, Bytes: p.Bytes,
	}}}
	policy := residentset.Policy{HeadroomBytes: p.Headroom}
	seen := map[string]bool{target.Model: true}
	for _, r := range target.Resident {
		if seen[r.Model] {
			return fmt.Sprintf("%s is listed twice (a model is loaded once, as the primary or as one slot)", r.Model)
		}
		seen[r.Model] = true
		bytes, err := d.SizeSlot(target, r)
		if err != nil {
			return err.Error()
		}
		unit, err := orchestrate.ResidentUnitName(r.Model)
		if err != nil {
			return err.Error()
		}
		candidate := residentset.Slot{Model: r.Model, Quant: r.Quant, Ctx: r.Ctx, Port: r.Port, Unit: unit + ".service", Bytes: bytes}
		if _, refusal := residentset.Admit(set, candidate, policy); refusal.Reason != "" {
			remediation := refusal.Remediation
			if refusal.Reason == residentset.ReasonEvictionDisallowed {
				// A layout is applied with eviction off, so the admission text's own
				// "retry with eviction allowed" names an option the operator does not have.
				remediation = "remove a slot from the layout, or save one with smaller models"
			}
			return fmt.Sprintf("resident %s (%s) needs %s, and %s is free beside the models before it — %s",
				r.Model, refusal.Reason, gibs(bytes), gibs(residentset.Free(set, policy)), remediation)
		}
		set.Slots = append(set.Slots, candidate)
	}
	return ""
}

// gibs renders a byte count for a refusal line.
func gibs(b uint64) string { return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30)) }
