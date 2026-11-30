package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
)

// up.go wires `villa up [service]`: reconcile config→units and start the
// stack — or only the named service. It reuses the Plan-01 orchestrate core and
// the Plan-02 install reconcile pattern, so an unchanged config is a TRUE no-op
// and a hand-edited config.toml converges exactly the changed units on the
// next `up`. A changed unit whose service is already running is RESTARTED (#210:
// `systemctl start` on an active unit is a no-op, so the written unit would
// otherwise never be applied). --dry-run prints the rendered changed units and
// writes nothing. runUp RETURNS the exit code; the RunE wrapper calls os.Exit.

// upOpts are the per-invocation flags for `villa up`.
type upOpts struct {
	// dryRun prints the rendered changed units and writes/starts nothing.
	dryRun bool
}

// newUp builds `villa up [service]`: reconcile + start the whole stack (or one
// service), idempotent and --dry-run aware.
func newUp() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "up [service]",
		Short: "Reconcile config into units and start the stack (or one service)",
		Long: "Render Quadlet units from config.toml, write only what changed, daemon-reload, and start " +
			"the stack — or just the named service. A running service whose unit changed is restarted, " +
			"in place, so the change is applied; a running service whose unit did not change is left alone. " +
			"A service that is not running is started even when its unit did not change; " +
			"a second run with unchanged config and a running stack is a true no-op. " +
			"--dry-run prints the rendered changes and writes nothing. " +
			"A config.toml that names a removed backend (ADR-0048) is first moved to rocm, with a residency proof. " +
			"Strictly local.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			code := runUp(cmd, upOpts{dryRun: dryRun}, args, liveLifecycleDeps())
			os.Exit(code)
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the rendered changes without writing or starting anything")
	return cmd
}

// runUp executes the up flow and RETURNS the exit code (0/2/1) — it never calls
// os.Exit, so tests drive it. It renders the stack, validates an optional
// [service] arg against the known service set BEFORE any seam fires,
// reconciles against disk, and starts the targeted service(s) that are not running.
// Unchanged units with every target running is a true no-op.
func runUp(cmd *cobra.Command, opts upOpts, args []string, d *lifecycleDeps) int {
	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()

	// The apply heals the inference secret with a config write, so a real run holds
	// the stack lock (ADR-0010) from its first config read; a dry run writes nothing.
	// A removed backend name is applied first, in its own transaction.
	if !opts.dryRun {
		if !d.applyRemovedBackend(out, errOut, "up") {
			return exitBlocked
		}
		lock, err := acquireStackLock()
		if err != nil {
			fmt.Fprintf(errOut, "up: %v\n", err)
			return exitBlocked
		}
		defer func() { _ = lock.Release() }()
	}

	cfg, err := d.loadConfig()
	if err != nil {
		fmt.Fprintf(errOut, "up: load config: %v\n", err)
		return exitBlocked
	}
	units, err := stackapply.Render(d.stack, cfg)
	if err != nil {
		fmt.Fprintf(errOut, "up: %v\n", err)
		return exitBlocked
	}

	// Validate the target BEFORE touching disk/systemd so an unknown service fires
	// zero seam calls.
	targets, ok := resolveTargets(errOut, args, managedServices(units))
	if !ok {
		return exitBlocked
	}

	if opts.dryRun {
		plan, err := stackapply.Plan(d.stack, cfg)
		if err != nil {
			fmt.Fprintf(errOut, "up: %v\n", err)
			return exitBlocked
		}
		pending, err := stackapply.SettingsPending(d.stack, cfg)
		if err != nil {
			fmt.Fprintf(errOut, "up: %v\n", err)
			return exitBlocked
		}
		return printDryRun(out, plan, pending)
	}

	applied, err := d.applyStack(out, cfg)
	if err != nil {
		fmt.Fprintf(errOut, "up: %v\n", err)
		return exitBlocked
	}

	changedUnits := map[string]bool{}
	for _, u := range applied.Changed {
		changedUnits[u.Name] = true
	}
	// Matching units say nothing about whether the services run, so the loop runs
	// even when nothing was written: a stopped service is started (#399).
	acted := false
	for _, svc := range targets {
		state, err := d.isActive(svc)
		if err != nil {
			fmt.Fprintf(errOut, "up: is-active %s: %v\n", svc, err)
			return exitBlocked
		}
		running := state == "active" || state == "activating" || state == "reloading"
		unitChanged := changedUnits[strings.TrimSuffix(svc, ".service")+".container"] ||
			(applied.SettingsChanged && svc == searxngServiceName)
		switch {
		case running && unitChanged:
			if err := d.restart(svc); err != nil {
				fmt.Fprintf(errOut, "up: restart %s failed: %v\n", svc, err)
				return exitBlocked
			}
			fmt.Fprintf(out, "restarted %s\n", svc)
			acted = true
		case running:
			// An unchanged unit under a running service: nothing to apply.
		default:
			if err := d.start(svc); err != nil {
				fmt.Fprintf(errOut, "up: start %s failed: %v\n", svc, err)
				return exitBlocked
			}
			fmt.Fprintf(out, "started %s\n", svc)
			acted = true
		}
	}
	if applied.Empty() && !acted {
		fmt.Fprintf(out, "no changes — stack already matches config\n")
	}
	return exitPass
}
