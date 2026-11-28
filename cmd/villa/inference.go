package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/busyguard"
	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/recommend"
	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
)

// inference.go wires the user-facing close of the Phase-2 slice: the `inference`
// noun with `run` and `validate` subcommands. The noun is `inference` so it
// reads distinctly from the Phase-3 lifecycle verbs (up/down/restart/install/status)
// and reuses the preflight exit-code contract (0 pass / 2 warn / 1 fail) + the
// global --json flag. The Verdict→exit mapping + table/JSON rendering live ENTIRELY
// here; internal/inference.Validate stays a pure library (no os.Exit/print).

// inferenceClient builds the control plane's authenticated inference client
// (ADR-0014) for the host-published inference unit, from a loaded config. It and
// inNetworkInferenceClient are the only places the api key is read to CALL
// llama-server: every route villa uses goes through the value they return, so no
// caller holds an endpoint string plus a key, and none can drift back to a 401 by
// omitting it (#252). TestInferenceReachedOnlyThroughClient holds that line.
func inferenceClient(cfg config.VillaConfig) inference.Client {
	return inference.HostClient(cfg.InferenceSecret)
}

// inNetworkInferenceClient is the same client addressed by container DNS on
// villa-closed, the only network villa-llama joins (ADR-0043), for a probe that runs
// inside a --network helper container (runProbeCurlIn), where 127.0.0.1 is the
// helper's own loopback.
func inNetworkInferenceClient(cfg config.VillaConfig) inference.Client {
	return inference.NewClient(orchestrate.LlamaInNetworkRoot(), cfg.InferenceSecret)
}

// busyProbeTimeout bounds the one /slots read the busy guard makes (#461). The unit
// is local, so a read that takes longer is unreadable, which warns and proceeds.
const busyProbeTimeout = 3 * time.Second

// servedBusy is the busy guard's live probe for the primary inference unit: its
// /slots through inferenceClient, named for the model cfg serves (coding mode serves
// the coder). It is stackapply.TxDeps.Busy's binding.
func servedBusy(cfg config.VillaConfig) busyguard.Verdict {
	model, _ := stackapply.ServedTarget(cfg)
	return busyOf(inferenceClient(cfg), model)
}

// residentBusy is the same probe for one resident slot, on the slot's own port.
func residentBusy(cfg config.VillaConfig, r config.ResidentModel) busyguard.Verdict {
	return busyOf(residentClient(cfg, r), r.Model)
}

// residentClient is the authenticated client for one resident slot, on the slot's own
// host loopback port (ADR-0014).
func residentClient(cfg config.VillaConfig, r config.ResidentModel) inference.Client {
	return inference.HostClientOnPort(r.Port, cfg.InferenceSecret)
}

// busyOf reads c's /slots and folds it for the unit serving model.
func busyOf(c inference.Client, model string) busyguard.Verdict {
	ctx, cancel := context.WithTimeout(context.Background(), busyProbeTimeout)
	defer cancel()
	slots, ok := c.Slots(ctx)
	return busyguard.Check(model, slots, ok)
}

// warnToStderr is the guard's warning sink: the CLI's stderr, or the dashboard
// service's journal.
func warnToStderr(msg string) { fmt.Fprintln(os.Stderr, msg) }

// validateFn is the validation seam. It defaults to runValidation (which wires the
// real container Runner + live sysfs reads) and is overridden in tests so the verb's
// success path is exercisable without a live iGPU.
var validateFn = runValidation

// newInference builds the `villa inference` noun and its run/validate subcommands.
func newInference() *cobra.Command {
	inf := &cobra.Command{
		Use:   "inference",
		Short: "Run and validate local llama-server inference on the detected GPU",
		Long: "Start the recommended model in a rootless container and prove the iGPU offload " +
			"engaged. `validate` additionally runs a real chat completion and a near-max-context " +
			"stress probe, printing a pass/warn/fail verdict. Strictly local; the API binds loopback only.",
		Args: cobra.NoArgs,
	}
	inf.AddCommand(newInferenceRun(), newInferenceValidate())
	return inf
}

// newInferenceRun builds `villa inference run <name>`: start + readiness + offload
// assert + chat, WITHOUT the near-ceiling stress probe (the lighter run path).
func newInferenceRun() *cobra.Command {
	return &cobra.Command{
		Use:   "run <name>",
		Short: "Run a model and assert GPU offload + a chat completion (no ceiling probe)",
		Long: "Resolve <name> through the catalog, start llama-server in a Vulkan-RADV container, " +
			"poll readiness, assert the dual GPU-offload proof, and run a real chat completion. " +
			"Exits 0 (offload proven + chat OK), 2 (offload unverifiable), or 1 (CPU fallback).",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			os.Exit(runInference(cmd, args[0], false))
			return nil
		},
	}
}

// newInferenceValidate builds `villa inference validate <name>`: the full slice
// run + offload assert + chat + the near-max-context ceiling probe.
func newInferenceValidate() *cobra.Command {
	return &cobra.Command{
		Use:   "validate <name>",
		Short: "Validate a model end-to-end: offload proof + chat + near-max-context ceiling probe",
		Long: "The full Phase-2 validation: resolve <name>, run llama-server in a Vulkan-RADV " +
			"container, assert the dual GPU-offload proof, run a real chat completion, and push a " +
			"second run toward the context ceiling to surface OOM/long-context cliffs at validation " +
			"time. Exits 0 (pass), 2 (warn — unverifiable signal or a ceiling cliff), or 1 (CPU fallback).",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			os.Exit(runInference(cmd, args[0], true))
			return nil
		},
	}
}

// runInference resolves the catalog name, runs Validate via the seam, and maps the
// Verdict to an exit code. It RETURNS the code (no os.Exit) so tests can drive it.
// withCeiling toggles the near-max-context stress probe (validate=true, run=false).
func runInference(cmd *cobra.Command, name string, withCeiling bool) int {
	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()

	cat, warnings, err := loadCatalog()
	if err != nil {
		fmt.Fprintf(errOut, "inference: catalog load failed: %v\n", err)
		return exitBlocked
	}
	for _, w := range warnings {
		fmt.Fprintf(errOut, "warning: %s\n", w)
	}

	// Resolve the name THROUGH the catalog — never as a filesystem path.
	m, ok := cat.FindByID(name)
	if !ok {
		fmt.Fprintf(errOut, "inference: unknown model %q — run `villa recommend` to see catalog names\n", name)
		return exitBlocked
	}

	v := validateFn(cmd.Context(), m, withCeiling)
	return renderInference(out, v, jsonOut, verbose)
}

// runValidation is the production validation path: it builds the real container
// Runner + Vulkan Backend, resolves the recommend-chosen ctx + fit terms, wires the
// live sysfs GTT reader and a ceiling Runner factory, and calls the pure
// inference.Validate. It is the validateFn default (replaced in tests).
func runValidation(ctx context.Context, m catalog.Model, withCeiling bool) inference.Verdict {
	// Resolve the backend from config the SAME way every live deps-wiring site does
	// (config.LoadVilla — A1 resolved). runValidation takes no cfg today, so load it
	// here rather than invent a signature change. A config-load failure is a FAIL,
	// never a silent Vulkan default (T-6-07, mirrors the refusal below).
	cfg, err := config.LoadVilla()
	if err != nil {
		return inference.Verdict{
			Status:      inference.StatusFail,
			Detail:      fmt.Sprintf("cannot validate: load config failed: %v", err),
			Remediation: "ensure config.toml is readable (see `villa status`); re-run `villa install` if it is missing",
			Provenance:  "config.LoadVilla",
		}
	}
	// Fail closed on an unknown/typo'd backend value — BackendFor never coerces to a
	// silent default. `backend = "rocm"` flips the whole validate path here.
	backend, err := inference.BackendFor(cfg.Backend)
	if err != nil {
		return inference.Verdict{
			Status:      inference.StatusFail,
			Detail:      fmt.Sprintf("cannot validate: %v", err),
			Remediation: "set backend = \"vulkan\" (default) or \"rocm\" in config.toml",
			Provenance:  "inference.BackendFor",
		}
	}
	dir := modelsDir()

	// Recompute the fit terms for THIS model so the ceiling stress math has the
	// recommend-chosen ctx + envelope. Probe the host and pick for this model.
	profile := detect.Probe()
	cat := catalog.Catalog{Models: []catalog.Model{m}}
	// Memory inputs from the already-loaded persisted config: the ceiling
	// stress math sizes against the same shrunken envelope recommend showed.
	rec := recommend.Pick(profile, cat, recommend.Overrides{Model: m.ID},
		recommend.ReservationsFor(cfg))

	// Guard the recommend refusal path: when the memory envelope is
	// undeterminable Pick returns a zero Recommendation (Model:"", ContextLen:0,
	// WeightBytes:0). Starting llama-server with -c 0 and feeding WeightBytes:0 into
	// the sysfs assert (whose zero-weight guard degrades to WARN) would mask a real
	// CPU fallback. Refuse up front with a clear FAIL instead.
	if rec.Model == "" || rec.ContextLen <= 0 || rec.WeightBytes == 0 {
		return inference.Verdict{
			Status:      inference.StatusFail,
			Detail:      "cannot validate: no fitting configuration for this model on this host (memory envelope undeterminable — recommend refused)",
			Remediation: "run `villa recommend` to inspect the fit; ensure the GPU/memory envelope is detectable (see `villa detect`)",
			Provenance:  "recommend.Pick",
		}
	}

	// GHSA-qxg9 (ADR-0011): start the transient container WITH the same bearer
	// every rendered Quadlet unit's EnvironmentFile= carries, via --env-file (never
	// the key value on the podman command line). Only wired when a secret AND its
	// env file both already exist — an unmigrated host (cfg.InferenceSecret == "",
	// or a manually deleted file) gets the pre-existing byte-identical args rather
	// than a hard `podman run --env-file <missing>` failure.
	secretEnvFile := liveSecretEnvFileFor(cfg.InferenceSecret)

	spec := inference.RunSpec{
		ContainerName: "villa-inference-validate",
		ModelFile:     m.PrimaryFile(),
		ModelsDir:     dir,
		ContextLen:    rec.ContextLen,
		SecretEnvFile: secretEnvFile,
	}
	runner := inference.NewContainerRunner(backend, spec)

	in := inference.ValidateInput{
		Model:         m,
		ModelsDir:     dir,
		ContextLen:    rec.ContextLen,
		WeightBytes:   rec.WeightBytes,
		KVCacheBytes:  rec.KVCacheBytes,
		HeadroomBytes: rec.HeadroomBytes,
		EnvelopeBytes: rec.UsableEnvelopeBytes,
		Runner:        runner,
		ReadGTTUsed:   detect.GTTUsedBytes,
		Markers:       backend.ResidencyProof(),
		Vision:        cfg.Vision,
		DraftExpected: liveDraftExpected(cfg),
		// The run publishes on the host loopback endpoint and is started with the
		// same key (secretEnvFile), so the chat probe goes through the host client.
		Client: inferenceClient(cfg),
	}
	if withCeiling {
		in.NewCeilingRunner = func(stress inference.RunSpec) inference.Runner {
			stress.ModelsDir = dir
			stress.ContainerName = "villa-inference-ceiling"
			stress.ModelFile = m.PrimaryFile()
			stress.SecretEnvFile = secretEnvFile
			return inference.NewContainerRunner(backend, stress)
		}
	}
	return inference.Validate(ctx, in)
}

// liveSecretEnvFileFor resolves the host path of the 0600 llama.env bearer file
// for the transient validate/run container (GHSA-qxg9, ADR-0011), returning ""
// when there is no secret yet (an unmigrated host) or the file is not actually
// on disk — either way, ContainerArgs then renders the pre-existing,
// byte-identical args instead of a --env-file pointing at nothing.
func liveSecretEnvFileFor(secret string) string {
	if secret == "" {
		return ""
	}
	path, err := orchestrate.InferenceSecretEnvHostPath()
	if err != nil {
		return ""
	}
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

// renderInference writes the Verdict (table or --json) and RETURNS the exit code
// (it does not call os.Exit) so tests can assert both the output and the mapped
// code. It is the single place that interprets the Verdict status as an exit code:
// PASS=0, WARN=2, FAIL=1 — the same scriptable contract as preflight.
func renderInference(w io.Writer, v inference.Verdict, asJSON, withProvenance bool) int {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
	} else {
		renderInferenceTable(w, v, withProvenance)
	}

	switch v.Status {
	case inference.StatusPass:
		return exitPass
	case inference.StatusWarn:
		return exitWarn
	default: // StatusFail
		return exitBlocked
	}
}

// renderInferenceTable writes the verdict as an aligned human table: the status
// word, the detail, the remediation (on non-PASS), the observed GTT delta, and
// with provenance — the per-signal sources.
func renderInferenceTable(w io.Writer, v inference.Verdict, withProvenance bool) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "verdict\t%s\n", v.Status)
	fmt.Fprintf(tw, "detail\t%s\n", v.Detail)
	if v.Status != inference.StatusPass && v.Remediation != "" {
		fmt.Fprintf(tw, "remediation\t%s\n", v.Remediation)
	}
	if v.GTTDeltaBytes > 0 {
		fmt.Fprintf(tw, "gtt delta\t%s\n", gib(v.GTTDeltaBytes))
	}
	if withProvenance {
		fmt.Fprintf(tw, "log offload\t%s\n", boolSignal(v.LogOffload))
		fmt.Fprintf(tw, "sysfs offload\t%s\n", boolSignal(v.SysfsOffload))
		fmt.Fprintf(tw, "provenance\t%s\n", v.Provenance)
		if v.Raw != "" {
			fmt.Fprintf(tw, "raw\t%s\n", v.Raw)
		}
	}
	_ = tw.Flush()
}

// boolSignal renders a typed-Unknown offload signal for the provenance table.
func boolSignal(b detect.Bool) string {
	if !b.Known {
		return "unknown (" + b.Source + ")"
	}
	if b.Value {
		return "yes (" + b.Source + ")"
	}
	return "no (" + b.Source + ")"
}
