package main

// layout.go wires `villa layout save|apply|ls` (ADR-0050): a saved, named snapshot of
// the six config fields that say which models are loaded, applied in one swap
// transaction. internal/layout owns the store, the matching and the apply's Change;
// this file binds them to the host and renders.

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/layout"
	"github.com/MatrixMagician/VillaStraylight/internal/recommend"
	"github.com/MatrixMagician/VillaStraylight/internal/residentset"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
)

// layoutDeps is the host the three verbs run against.
type layoutDeps struct {
	store      layout.StoreDeps
	loadConfig func() (config.VillaConfig, error)
	// known reports whether the catalog carries a model id.
	known func(id string) bool
	// apply builds the apply's host; out is where a pull is announced.
	apply func(out io.Writer) layout.Deps
	// reconcile points Open WebUI's stored connection list at cfg's servers after a
	// switch; a failure there warns and never rolls back.
	reconcile func(out, errOut io.Writer, cfg config.VillaConfig)
}

// newLayout builds the `villa layout` noun.
func newLayout() *cobra.Command {
	noun := &cobra.Command{
		Use:   "layout",
		Short: "Save and switch whole model layouts: primary, resident slots, speculation",
		Long: "A layout is a named snapshot of the six config.toml fields that say which models are loaded: " +
			"model, quant, ctx, speculation, vision and the resident slots with their ports. `apply` switches to " +
			"one in a single transaction that fits as a whole or is refused, and proves or rolls back as a whole. " +
			"A layout owns nothing else: not tools mode, coding mode, the backend, a port or a secret.",
		Args: cobra.NoArgs,
	}
	noun.AddCommand(newLayoutSave(), newLayoutApply(), newLayoutLs())
	return noun
}

func newLayoutSave() *cobra.Command {
	return &cobra.Command{
		Use:   "save <name>",
		Short: "Save the live model layout under a name, replacing one of that name",
		Long: "Record the live config's model, quant, ctx, speculation, vision and resident slots in layouts.json " +
			"under <name> (lowercase letters, digits and single hyphens). The config is read under the stack lock, " +
			"so a swap in flight is never recorded half done. Nothing running changes.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			os.Exit(runLayoutSave(cmd, args[0], liveLayoutDeps(cmdContext(cmd))))
			return nil
		},
	}
}

func newLayoutApply() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "apply <name>",
		Short: "Switch to a saved layout in one transaction: fit, pull, restart, prove or roll back",
		Long: "Refuse unless the whole layout fits the memory envelope (the primary at its saved ctx, speculation " +
			"and vision, then each resident slot in saved order), pull missing weights, then write the six fields, " +
			"stop the slots the layout drops, start the ones it adds, restart the primary and prove it and every " +
			"slot it started. Any failure rolls the whole layout back. Refused while coding mode is on.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			os.Exit(runLayoutApply(cmd, args[0], force, liveLayoutDeps(cmdContext(cmd))))
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "stop or restart a unit even if it is mid-request (the request is cut)")
	return cmd
}

func newLayoutLs() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List saved layouts and mark the live one",
		Long: "Print every saved layout with its primary, ctx, speculation, vision and resident slots. A layout " +
			"whose six fields equal the live config's is marked active (an unset speculation equals off); one " +
			"naming a model the catalog no longer carries is marked unresolvable. Read-only.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			os.Exit(runLayoutLs(cmd, liveLayoutDeps(cmdContext(cmd))))
			return nil
		},
	}
}

// runLayoutSave records the live layout under name and RETURNS the exit code. It
// holds the stack lock (ADR-0010) across the config read.
func runLayoutSave(cmd *cobra.Command, name string, d layoutDeps) int {
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	if err := layout.ValidName(name); err != nil {
		fmt.Fprintf(errOut, "layout save: %v\n", err)
		return exitBlocked
	}
	lock, err := acquireStackLock()
	if err != nil {
		fmt.Fprintf(errOut, "layout save: %v\n", err)
		return exitBlocked
	}
	defer func() { _ = lock.Release() }()

	cfg, err := d.loadConfig()
	if err != nil {
		fmt.Fprintf(errOut, "layout save: load config: %v\n", err)
		return exitBlocked
	}
	if cfg.Model == "" {
		fmt.Fprintln(errOut, "layout save: no primary model is configured — run `villa install` or `villa recommend --save` first")
		return exitBlocked
	}
	l := layout.Of(name, cfg)
	replaced, err := layout.Save(d.store, l)
	if err != nil {
		fmt.Fprintf(errOut, "layout save: %v\n", err)
		return exitBlocked
	}
	verb := "saved"
	if replaced {
		verb = "replaced"
	}
	fmt.Fprintf(out, "%s layout %s: %s\n", verb, name, describe(l))
	return exitPass
}

// runLayoutApply switches to the layout saved under name and RETURNS the exit code.
// The frame holds the stack lock from its config read to its last restart.
func runLayoutApply(cmd *cobra.Command, name string, force bool, d layoutDeps) int {
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	doc, err := layout.Load(d.store)
	if err != nil {
		fmt.Fprintf(errOut, "layout apply: %v\n", err)
		return exitBlocked
	}
	l, ok := doc.Find(name)
	if !ok {
		fmt.Fprintf(errOut, "layout apply: no layout named %q — run `villa layout ls`\n", name)
		return exitBlocked
	}

	deps := d.apply(out)
	deps.Tx.Force = force
	o := layout.Apply(deps, l)
	switch {
	case o.NoOp:
		fmt.Fprintf(out, "layout %s is already live — nothing to do\n", name)
		return exitPass
	case o.Switched:
		fmt.Fprintf(out, "switched to layout %s: %s — every server it started is proven resident\n", name, describe(l))
		if cfg, err := deps.Tx.LoadConfig(); err == nil {
			d.reconcile(out, errOut, cfg)
		}
		return exitPass
	case o.RolledBack:
		fmt.Fprintf(errOut, "layout apply: %s failed at %q — rolled back to the prior layout\n", name, o.FailedStep)
		if o.Reason != "" {
			fmt.Fprintf(errOut, "  detail: %s\n", o.Reason)
		}
		if o.Err != nil {
			fmt.Fprintf(errOut, "  error:  %v\n", o.Err)
		}
	case o.Refused && o.Err == nil:
		fmt.Fprintf(errOut, "layout apply: refusing — %s\n", o.Reason)
	default:
		fmt.Fprintf(errOut, "layout apply: %s failed: %v\n", cmp.Or(o.FailedStep, "apply"), o.Err)
	}
	return exitBlocked
}

// runLayoutLs lists every saved layout and RETURNS the exit code.
func runLayoutLs(cmd *cobra.Command, d layoutDeps) int {
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	doc, err := layout.Load(d.store)
	if err != nil {
		fmt.Fprintf(errOut, "layout ls: %v\n", err)
		return exitBlocked
	}
	cfg, err := d.loadConfig()
	if err != nil {
		fmt.Fprintf(errOut, "layout ls: load config: %v\n", err)
		return exitBlocked
	}
	if len(doc.Layouts) == 0 {
		fmt.Fprintln(out, "no layouts saved — save the live one with `villa layout save <name>`")
		return exitPass
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tPRIMARY\tCTX\tSPECULATION\tVISION\tRESIDENT\tSTATUS")
	for _, e := range layout.List(doc, cfg, d.known) {
		status := string(e.Status)
		if e.Status == layout.StatusUnresolvable {
			status += ": " + strings.Join(e.Unresolvable, ", ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\t%s\n", e.Name, e.Model, e.Ctx,
			cmp.Or(e.Speculation, config.SpeculationOff), onOff[e.Vision], slotList(e.Resident), status)
	}
	if err := tw.Flush(); err != nil {
		fmt.Fprintf(errOut, "layout ls: %v\n", err)
		return exitBlocked
	}
	return exitPass
}

// describe is one line naming what a layout loads.
func describe(l layout.Layout) string {
	return fmt.Sprintf("%s at ctx %d, speculation %s, vision %s, resident %s",
		l.Model, l.Ctx, cmp.Or(l.Speculation, config.SpeculationOff), onOff[l.Vision], slotList(l.Resident))
}

// slotList renders a layout's slots as model:port, or "none".
func slotList(slots []layout.Slot) string {
	if len(slots) == 0 {
		return "none"
	}
	parts := make([]string, len(slots))
	for i, s := range slots {
		parts[i] = fmt.Sprintf("%s:%d", s.Model, s.Port)
	}
	return strings.Join(parts, ",")
}

// liveLayoutDeps wires the layout verbs to the real host: layouts.json under the data
// root, the live config and catalog, and an apply over the live transaction frame,
// recommend's fit math and the verified downloader. ctx interrupts a pull.
func liveLayoutDeps(ctx context.Context) layoutDeps {
	path := layout.Path()
	return layoutDeps{
		store: layout.StoreDeps{
			ReadAll:  storeReader(path),
			WriteAll: func(data []byte) error { return layout.WriteFileAtomic(path, data) },
		},
		loadConfig: config.LoadVilla,
		known: func(id string) bool {
			cat, _, err := loadCatalog()
			if err != nil {
				return false
			}
			_, ok := cat.FindByID(id)
			return ok
		},
		apply: func(out io.Writer) layout.Deps { return liveLayoutApplyDeps(ctx, out) },
		reconcile: func(out, errOut io.Writer, cfg config.VillaConfig) {
			liveResidentDeps(ctx).reconcileChatEndpoints(out, errOut, cfg)
		},
	}
}

// liveLayoutApplyDeps is the apply's host. The host is probed at most once per apply,
// however many models the layout sizes.
func liveLayoutApplyDeps(ctx context.Context, out io.Writer) layout.Deps {
	probe := sync.OnceValue(detect.Probe)
	withCatalog := func(do func(cat catalog.Catalog)) error {
		cat, _, err := loadCatalog()
		if err != nil {
			return fmt.Errorf("load model catalog: %w", err)
		}
		do(cat)
		return nil
	}
	return layout.Deps{
		Tx: liveTxDeps(acquireStackLock),
		Resolve: func(id string) (m catalog.Model, ok bool) {
			_ = withCatalog(func(cat catalog.Catalog) { m, ok = cat.FindByID(id) })
			return m, ok
		},
		SizePrimary: func(target config.VillaConfig) (p layout.Primary) {
			if err := withCatalog(func(cat catalog.Catalog) { p = layoutPrimary(probe(), cat, target) }); err != nil {
				return layout.Primary{Refusal: err.Error()}
			}
			return p
		},
		// A slot is sized the way `model resident add` sizes one (residentSlot).
		SizeSlot: func(target config.VillaConfig, r config.ResidentModel) (uint64, error) {
			var slot residentset.Slot
			var err error
			if cerr := withCatalog(func(cat catalog.Catalog) {
				d := &residentDeps{resolveCatalog: cat.FindByID, fit: residentFitFor(probe(), cat, recommend.ReservationsFor(target))}
				slot, err = d.residentSlot(r, false)
			}); cerr != nil {
				return 0, cerr
			}
			return slot.Bytes, err
		},
		IsDownloaded: modelOnDisk,
		Pull: func(m catalog.Model) error {
			dir := modelsDir()
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			return pullFn(ctx, m, dir)
		},
		OnPull: func(m catalog.Model) { fmt.Fprintf(out, "pulling %s (not yet downloaded)...\n", m.ID) },
	}
}

// layoutPrimary sizes target's primary the way the render serves it (ADR-0050): at the
// saved ctx (unset means the entry's default), floored at the entry's agent ctx in
// tools mode, with the saved speculation (unset renders off) and vision, beside the
// subsystem reservations. The resident slots are not in it; the layout's fit admits
// them one by one after it. Coding mode never reaches here: apply refuses it first.
func layoutPrimary(profile detect.HostProfile, cat catalog.Catalog, target config.VillaConfig) layout.Primary {
	m, ok := cat.FindByID(target.Model)
	if !ok {
		return layout.Primary{Refusal: "not in the catalog"}
	}
	ctx := cmp.Or(target.Ctx, m.DefaultCtx)
	tools := ""
	if subsystem.ToolsOn(target) && m.AgentCtx > ctx {
		ctx = m.AgentCtx
		tools = fmt.Sprintf(" (tools mode is on, so it is served at its agent ctx %d)", ctx)
	}
	spec := cmp.Or(target.Speculation, config.SpeculationOff)
	rec := recommend.Pick(profile, cat, recommend.Overrides{Model: m.ID, Ctx: ctx, Speculation: spec}, recommend.ReservationsFor(target))
	p := layout.Primary{
		Envelope: rec.UsableEnvelopeBytes, Headroom: rec.HeadroomBytes,
		Port: inference.ServerPort(), Service: installServiceName,
	}
	switch {
	case !rec.Fits:
		p.Refusal = fitDetail(rec)
		if rec.TotalBytes <= rec.UsableEnvelopeBytes {
			for _, n := range rec.Notes {
				if strings.HasPrefix(n, "speculation:") {
					p.Refusal = n
					break
				}
			}
		}
		p.Refusal += tools
		return p
	case target.Vision && !rec.Vision:
		p.Refusal = "vision is on in the layout, but no projector for " + m.ID + " fits beside it" + tools
		return p
	}
	p.Bytes = rec.TotalBytes - rec.HeadroomBytes
	if !target.Vision {
		p.Bytes -= min(rec.ProjectorBytes, p.Bytes)
	}
	return p
}
