package main

// dashboard_rail.go binds the dashboard's Models rail (#460) to the host: the list of
// inference units from the config, each unit's own keyed client for its /health,
// /metrics and /slots (ADR-0014), its systemd state, and its footprint as the resident
// admission sizes it. The fold into rows is the dashboard's; nothing here decides.

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/dashboard"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/metrics"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
)

// railDeps are the host reads the rail makes, injected so a test drives it without a
// systemd or a catalog.
type railDeps struct {
	ctx context.Context
	// state is a service's systemd active-state, "unknown" when it cannot be read.
	state func(service string) string
	// size is one model's footprint at ctx; ok=false when it cannot be sized.
	size func(model string, ctx int) (bytes uint64, ok bool)
}

// footprintTTL is how long a model's size is reused. Sizing probes the host (memory
// envelope, catalog), the answer moves only with the config, and the rail polls every
// 2.5 s.
const footprintTTL = time.Minute

// footprintCache memoizes railDeps.size per model and ctx for footprintTTL.
type footprintCache struct {
	size func(model string, ctx int) (uint64, bool)
	now  func() time.Time

	mu   sync.Mutex
	seen map[string]footprint
}

type footprint struct {
	bytes uint64
	ok    bool
	at    time.Time
}

func (c *footprintCache) bytes(model string, ctx int) (uint64, bool) {
	key := fmt.Sprintf("%s@%d", model, ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, hit := c.seen[key]; hit && c.now().Sub(f.at) < footprintTTL {
		return f.bytes, f.ok
	}
	b, ok := c.size(model, ctx)
	if c.seen == nil {
		c.seen = map[string]footprint{}
	}
	c.seen[key] = footprint{bytes: b, ok: ok, at: c.now()}
	return b, ok
}

// railUnits lists the units the rail shows for cfg: the served model first, then each
// resident slot, in config order. A resident slot reads through its own client; the
// primary's /metrics and /slots are the dashboard's own scrape, so only its /health is
// wired here.
func railUnits(cfg config.VillaConfig, d railDeps) []dashboard.Unit {
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	model, servedCtx := stackapply.ServedTarget(cfg)
	primary := inferenceClient(cfg)
	size, known := d.size(model, servedCtx)
	units := []dashboard.Unit{{
		Model:          model,
		Unit:           installServiceName,
		Primary:        true,
		FootprintBytes: size,
		FootprintKnown: known,
		State:          func() string { return d.state(installServiceName) },
		Health:         healthOf(ctx, primary),
	}}
	for _, r := range cfg.Resident {
		service := r.Model
		if name, err := orchestrate.ResidentUnitName(r.Model); err == nil {
			service = name + ".service"
		}
		c := residentClient(cfg, r)
		size, known := d.size(r.Model, r.Ctx)
		units = append(units, dashboard.Unit{
			Model:          r.Model,
			Unit:           service,
			FootprintBytes: size,
			FootprintKnown: known,
			State:          func() string { return d.state(service) },
			Health:         healthOf(ctx, c),
			Metrics:        func() (metrics.PerfSnapshot, bool) { return c.Perf(ctx) },
			Slots:          func() ([]metrics.Slot, bool) { return c.Slots(ctx) },
		})
	}
	return units
}

// healthOf is one unit's GET /health: the status code, and ok=false on a transport
// error (Unknown, as opposed to a 503 that says the model is still loading).
func healthOf(ctx context.Context, c inference.Client) func() (int, bool) {
	return func() (int, bool) {
		code, err := c.Health(ctx)
		return code, err == nil
	}
}

// liveRailUnits is Config.Units: the rail for the config as it is now. A config that
// no longer loads leaves the rail empty rather than showing units it cannot vouch for.
func liveRailUnits(ctx context.Context) func() []dashboard.Unit {
	sys := orchestrate.NewSystemd()
	sizes := &footprintCache{size: liveRailSize, now: time.Now}
	d := railDeps{
		ctx: ctx,
		state: func(service string) string {
			state, err := sys.IsActive(service)
			if err != nil || state == "" {
				return "unknown"
			}
			return state
		},
		size: sizes.bytes,
	}
	return func() []dashboard.Unit {
		cfg, err := config.LoadVilla()
		if err != nil || cfg.Model == "" {
			return nil
		}
		return railUnits(cfg, d)
	}
}

// liveRailSize sizes one model the way the resident admission does: the shared fit
// math, then weights + KV cache + its own prompt cache (slotBytes).
func liveRailSize(model string, ctx int) (uint64, bool) {
	cat, _, err := loadCatalog()
	if err != nil {
		return 0, false
	}
	m, ok := cat.FindByID(model)
	if !ok {
		return 0, false
	}
	rec := liveResidentFit(m, ctx)
	if rec.Model == "" {
		return 0, false
	}
	return slotBytes(rec), true
}
