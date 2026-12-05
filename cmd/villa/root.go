package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
)

// cmdContext returns the command's context, falling back to Background when it is
// nil.
//
// cobra leaves Context() nil on a Command that was never Execute()d, which is how
// the cmd-tier tests construct one. The live path (main's ExecuteContext) always
// supplies the real SIGINT/SIGTERM-cancelled context, so this fallback only ever
// applies to a directly-invoked run body.
func cmdContext(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

// Global persistent flags shared by all villa subcommands.
//
// jsonOut — emit the structured --json contract (the Phase 5 dashboard struct).
// verbose — -v/--verbose: show per-value provenance (which tool/sysfs path).
// force — reserved for plan 03's preflight override; registered now so
//
//	the flag surface is stable from day one.
var (
	jsonOut bool
	verbose bool
	force   bool
)

// newRoot builds the villa cobra command tree: the root command, its persistent
// global flags, and the registered subcommands. Later plans register recommend
// and preflight here alongside detect.
func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "villa",
		Short:         "VillaStraylight — local AI server control plane",
		Long:          "villa detects the host hardware, recommends a fitting model/quant/context, and gates installs behind a preflight check — strictly local, zero telemetry.",
		Version:       villaVersion(),
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	pf := root.PersistentFlags()
	pf.BoolVar(&jsonOut, "json", false, "emit structured JSON output")
	pf.BoolVarP(&verbose, "verbose", "v", false, "show provenance for each detected value")
	pf.BoolVar(&force, "force", false, "override blocking preflight checks (auditable)")

	root.AddCommand(newDetect(), newRecommend(), newPreflight(), newModel(), newInference(), newInstall(),
		newUp(), newDown(), newRestart(), newLogs(), newConfig(), newStatus(), newDoctor(), newVerify(), newRecall(), newDashboard(), newWebsafe(), newInferproxy(), newGateway(), newToolsServe(), newBackend(), newSpeculation(), newToolsMode(), newCodingMode(), newCode(), newBench(), newEval(), newBackup(), newRestore(), newUninstall(), newUpdate(), newWorkspace(), newSkill(), newSandbox(), newBuild(), newSandboxBridge(), newWork(), newResearch(), newTask(), newCatalog(), newLayout())

	rejectUnknownSubcommands(root)
	return root
}

// removedSubcommands names a verb that was removed from a parent, keyed by the
// parent's command path then the verb, so the error says why instead of only
// "unknown command".
var removedSubcommands = map[string]string{
	"villa backend set": "`villa backend set` was removed: ROCm 10.0 is the only inference backend (ADR-0048); use `villa backend show`",
}

// rejectUnknownSubcommands makes every parent command (subcommands, no Run of
// its own) fail on a subcommand it does not have, instead of cobra's default of
// printing help and exiting 0 (#499). A bare parent still prints its help. It
// walks the whole tree, so a future parent is covered without wiring.
func rejectUnknownSubcommands(c *cobra.Command) {
	for _, sub := range c.Commands() {
		rejectUnknownSubcommands(sub)
	}
	if len(c.Commands()) == 0 || c.Runnable() {
		return
	}
	c.Args = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return nil
		}
		if msg, ok := removedSubcommands[cmd.CommandPath()+" "+args[0]]; ok {
			return errors.New(msg)
		}
		return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
	}
	c.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
}
