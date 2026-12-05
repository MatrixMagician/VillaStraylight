package main

// restore.go wires `villa restore <archive>`: the transactional
// apply of a backup archive — read+verify -> skew WARN-and-confirm -> capture ->
// quiesce -> clean-recreate-before-import -> restart -> offload-asserting prove ->
// rollback-on-failure. The pure transactional state-machine lives in internal/backup
// (Restore); this file is the thin cobra caller + liveRestoreDeps / liveRestoreInput
// wiring: config restored via config.SaveVilla (atomic temp+rename via
// pathsafe.WriteFileAtomic, 0600/0700, traversal-guarded — NEVER hand-write), the
// Open WebUI volume rm/import via the shared cmd-tier fixed-arg
// podman volume seam (podman_volume.go), the Quadlet recreate via
// orchestrate.Render->Reconcile->WriteUnits->DaemonReload (config is the single source
// of truth), EnsureVolume via an explicit `podman volume create` so import never
// hits "no volume with name" (RESEARCH OQ2-RESOLVED), and an offload-asserting Prove
// composing preflight + a status residency assert (a ready+health-200-but-residency-
// FAIL maps to a NON-pass -> rollback). runRestore RETURNS the exit code (the
// RunE wrapper calls os.Exit), mirroring runBackup/runUninstall. --json is intentionally
// NOT implemented this phase (deferred).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/backup"
	"github.com/MatrixMagician/VillaStraylight/internal/benchstore"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/evalstore"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/pathsafe"
	"github.com/MatrixMagician/VillaStraylight/internal/preflight"
	"github.com/MatrixMagician/VillaStraylight/internal/prove"
	"github.com/MatrixMagician/VillaStraylight/internal/recall"
	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
	"github.com/MatrixMagician/VillaStraylight/internal/usage"
)

// newRestore builds `villa restore <archive>`: the transactional restore. The archive
// path is a positional arg; --yes/--force bypass the skew confirmation gate.
func newRestore() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "restore <archive>",
		Short: "Restore the workspace from a backup .tar transactionally (capture -> swap -> prove -> rollback)",
		Long: "Restore a `villa backup` archive: verify its per-entry SHA-256 checksums (a corrupt archive or an " +
			"incompatible manifest is a fail-closed BLOCK with zero side effects), warn-and-confirm on version/digest/" +
			"store-schema skew or an unreadable eval-baselines.json it would replace (bypass with --yes/--force), " +
			"capture the current state for rollback, briefly stop Open " +
			"WebUI, restore config.toml + the usage/bench stores (usage.json, bench-reports.jsonl), clean-recreate the " +
			"Open WebUI data volume (openwebui-volume.tar: remove -> regenerate the Quadlet unit from the restored " +
			"config -> create -> import, so stale data never leaks through a merge), restart, and PROVE the restored " +
			"stack (preflight + GPU-residency-honest status). Entries beyond those are restored only when the archive " +
			"carries them: the Qdrant volume (qdrant-volume.tar) and the recall state (recall-state.json) when memory " +
			"is on, crush.json when the coding agent is on, the SearXNG settings (searxng-settings.yml) when web " +
			"search is on, and the eval baselines (eval-baselines.json) when present, replaced verbatim with a " +
			"warning naming any current baseline the archive lacks, and the managed catalog (catalog-local.json) " +
			"when present, replaced verbatim before the restart, and the saved model layouts (layouts.json) when " +
			"present, replaced verbatim (a layout saved after the backup is lost). Any " +
			"mutate error or a non-pass proof rolls back verbatim — a failed restore leaves the running stack intact. " +
			"Strictly local — no data leaves the box.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in, d, tmpDir, code := liveRestore(cmd, args[0], yes)
			// clean up the restore temp dir (it holds the exported Open WebUI
			// volume tar incl. webui.db) on BOTH the success and error paths. os.Exit
			// skips defers, so remove it explicitly before every exit. tmpDir is empty
			// when liveRestore returned before creating it (a pre-MkdirTemp error).
			cleanup := func() {
				if tmpDir != "" {
					_ = os.RemoveAll(tmpDir)
				}
			}
			if code != exitPass {
				cleanup()
				os.Exit(code)
				return nil
			}
			rc, preserveTmp := runRestore(cmd, args[0], in, d, tmpDir)
			// when the rollback did NOT fully complete, tmpDir holds the ONLY
			// copies of the prior volume data (rollback-owui.tar / rollback-qdrant.tar)
			// — deleting it would permanently lose the prior chat database. runRestore
			// already printed the preservation notice + recovery hint.
			if !preserveTmp {
				cleanup() // must survive until AFTER backup.Restore returns
			}
			os.Exit(rc)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "bypass the skew confirmation prompt (apply despite version/digest/schema skew)")
	// --force is the inherited global persistent flag (root.go); it also bypasses the
	// skew confirmation (read via the global `force` in liveRestore). Not re-registered
	// here to avoid a duplicate-flag panic.
	return cmd
}

// runRestore drives the pure backup.Restore over the live (or test) Deps + input and
// maps the typed Result to an exit code + messages (clone of runBackendSet's mapping):
// Restored -> exitPass; Refused -> exitBlocked (a clean fail-closed/decline, zero side
// effects); RolledBack -> exitBlocked with the honest rollback reason; a bare Err ->
// exitBlocked. The body RETURNS the int (no os.Exit) so tests assert output + code.
// preserveTmp reports whether the caller must PRESERVE the restore temp dir:
// it is true exactly when the rollback did not fully complete — tmpDir then holds the
// ONLY copies of the prior volume data and deleting it would lose the prior chats.
func runRestore(cmd *cobra.Command, archivePath string, in backup.RestoreInput, d backup.RestoreDeps, tmpDir string) (code int, preserveTmp bool) {
	errOut := cmd.ErrOrStderr()

	// Restore captures, mutates and proves the stack in its own stopped-window flow;
	// it holds the stack lock (ADR-0010) for all of it. The skew prompt ran before
	// this, so an operator reading it does not hold every other mutation.
	lock, err := acquireStackLock()
	if err != nil {
		fmt.Fprintf(errOut, "restore: %v\n", err)
		return exitBlocked, false
	}
	defer func() { _ = lock.Release() }()

	res := backup.Restore(d, in)
	switch {
	case res.Refused:
		reportRefused(errOut, archivePath, res)
		return exitBlocked, false
	case res.RolledBack:
		return exitBlocked, reportRolledBack(errOut, archivePath, tmpDir, res)
	case res.Err != nil:
		fmt.Fprintf(errOut, "restore: applying %s failed at %q: %v\n", archivePath, res.FailedStep, res.Err)
		return exitBlocked, false
	}
	narrateRestored(cmd.OutOrStdout(), archivePath, res)
	return exitPass, false
}

// reportRefused prints a fail-closed refusal: the reason, else the failed step.
func reportRefused(errOut io.Writer, archivePath string, res backup.Result) {
	switch {
	case res.Reason != "":
		fmt.Fprintf(errOut, "restore: refusing to apply %s — %s\n", archivePath, res.Reason)
	case res.Err != nil:
		fmt.Fprintf(errOut, "restore: refusing to apply %s — %s failed: %v\n", archivePath, res.FailedStep, res.Err)
	default:
		fmt.Fprintf(errOut, "restore: refusing to apply %s\n", archivePath)
	}
}

// reportRolledBack prints a rolled-back restore and reports whether the rollback
// was INCOMPLETE, in which case the caller must preserve tmpDir.
func reportRolledBack(errOut io.Writer, archivePath, tmpDir string, res backup.Result) bool {
	fmt.Fprintf(errOut, "restore: applying %s failed at %q — rolled back; prior stack restored\n", archivePath, res.FailedStep)
	if res.Reason != "" {
		fmt.Fprintf(errOut, "  detail: %s\n", res.Reason)
	}
	if res.Err != nil {
		fmt.Fprintf(errOut, "  error:  %v\n", res.Err)
	}
	if !res.RollbackIncomplete {
		return false
	}
	reportPreserved(errOut, tmpDir)
	return true
}

// reportPreserved is the notice for an incomplete rollback: the captured prior state
// was NOT fully re-applied, so the rollback tars in tmpDir are the only copies of
// the prior Open WebUI (webui.db) / Qdrant volume data. Preserve them and tell the
// operator how to recover instead of silently deleting.
func reportPreserved(errOut io.Writer, tmpDir string) {
	if tmpDir == "" {
		return
	}
	fmt.Fprintf(errOut, "restore: PRESERVING %s — the rollback did not fully complete and this directory holds the ONLY copies of the prior volume data (rollback-owui.tar / rollback-qdrant.tar).\n", tmpDir)
	fmt.Fprintf(errOut, "  recover: fix the cause above, stop the affected service, then `podman volume import <volume> <rollback tar>`; remove the directory once the prior data is safe.\n")
}

// restoreNarration is what `villa restore` prints for an optional file entry:
// restored (written), skipped (the archive carried it but this install has no
// destination wired, i.e. its subsystem is off) or absent (the archive did not
// carry it). Narration stays in the cmd tier, keyed by entry name (ADR-0012).
type restoreNarration struct {
	entry, restored, skipped, absent string
}

var (
	recallRestoreNarration = restoreNarration{
		entry:    backup.EntryRecallState,
		restored: "memory: recall state restored",
		skipped:  "memory: archive carried recall state but this install wired no destination — NOT applied",
		absent:   "memory: recall state not present in this backup — left untouched",
	}
	// crush.json: the archive CARRIED it but the current install is agent-off, so no
	// destination was wired and the entry was NOT applied. Report the skip honestly —
	// the restored config.toml may believe the agent is enabled while its crush.json
	// was never restored.
	crushRestoreNarration = restoreNarration{
		entry:    backup.EntryCrushConfig,
		restored: "coding agent: crush.json restored",
		skipped:  "coding agent: archive carried crush.json but the current install is agent-off — NOT applied; re-run `villa install --coding-agent` then restore, or it will not be applied",
		absent:   "coding agent: no agent config in this backup — left untouched",
	}
	// settings.yml: the rendered SearXNG provenance, restored 0600-preserving. Fetched
	// ephemeral web content was never archived by design.
	searxngRestoreNarration = restoreNarration{
		entry:    backup.EntrySearxngSettings,
		restored: "web search: settings.yml restored",
		skipped:  "web search: archive carried settings.yml but the current install is web-search-off — NOT applied; re-run `villa install` with web search enabled then restore, or it will not be applied",
		absent:   "web search: no settings.yml in this backup — left untouched",
	}
	// eval-baselines.json is replaced verbatim; the baselines that replacement loses
	// are named by narrateEvalDropped.
	evalRestoreNarration = restoreNarration{
		entry:    backup.EntryEvalBaselines,
		restored: "eval: baselines restored",
		skipped:  "eval: archive carried baselines but this install wired no destination — NOT applied",
		absent:   "eval: no baselines in this backup — left untouched",
	}
	// catalog-local.json is replaced verbatim before the restart, so the restored
	// config's model resolves through the catalog it was added to.
	catalogRestoreNarration = restoreNarration{
		entry:    backup.EntryCatalogLocal,
		restored: "catalog: catalog-local.json restored",
		skipped:  "catalog: archive carried catalog-local.json but this install wired no destination — NOT applied",
		absent:   "catalog: no catalog-local.json in this backup — left untouched",
	}
	// layouts.json is replaced verbatim: a layout saved after the backup is lost.
	layoutsRestoreNarration = restoreNarration{
		entry:    backup.EntryLayouts,
		restored: "layouts: layouts.json restored (a layout saved after this backup is gone)",
		skipped:  "layouts: archive carried layouts.json but this install wired no destination — NOT applied",
		absent:   "layouts: no layouts.json in this backup — left untouched",
	}
)

func narrateRestoredEntry(out io.Writer, n restoreNarration, res backup.Result) {
	outcome := res.Files[n.entry]
	line := n.absent
	switch {
	case outcome.Restored:
		line = n.restored
	case outcome.Skipped:
		line = n.skipped
	}
	fmt.Fprintln(out, line)
}

// narrateRestored reports a proven restore, honestly: what was applied, what was
// not in the backup, and what the operator still has to do.
func narrateRestored(out io.Writer, archivePath string, res backup.Result) {
	fmt.Fprintf(out, "restored %s — config + Open WebUI data + usage/bench stores applied, cutover proven\n", archivePath)
	fmt.Fprintf(out, "note: model weights are not in the backup; if inference fails to start, re-pull with `villa model pull <id>`\n")
	narrateRestoredQdrant(out, res)
	narrateRestoredEntry(out, recallRestoreNarration, res)
	narrateRestoredMemoryPosture(out, res)
	narrateRestoredEntry(out, crushRestoreNarration, res)
	narrateRestoredAgentIdentity(out, res)
	narrateRestoredEntry(out, searxngRestoreNarration, res)
	narrateRestoredEntry(out, evalRestoreNarration, res)
	narrateEvalDropped(out, res)
	narrateRestoredEntry(out, catalogRestoreNarration, res)
	narrateRestoredEntry(out, layoutsRestoreNarration, res)
	narrateEvalUnreadable(out, res)
}

// narrateEvalDropped warns about every eval baseline the restore replaced away.
// Restore replaces eval-baselines.json verbatim (merging would break the verbatim
// rollback), and ADR-0018 says a baseline cannot be re-recorded after the
// regression it exists to catch, so the loss is named, never silent.
func narrateEvalDropped(out io.Writer, res backup.Result) {
	if len(res.EvalDropped) == 0 {
		return
	}
	fmt.Fprintf(out, "warning: eval baselines not in this backup were replaced and are gone: %s — a baseline cannot be re-recorded once a regression has happened (ADR-0018)\n", strings.Join(res.EvalDropped, ", "))
}

// narrateEvalUnreadable keeps the WARN for an eval-baselines.json the restore could
// not read and replaced anyway, confirmed at the skew gate or bypassed with
// --yes/--force (#281): none of its baselines could be named by narrateEvalDropped.
func narrateEvalUnreadable(out io.Writer, res backup.Result) {
	if res.EvalUnreadable == "" {
		return
	}
	fmt.Fprintf(out, "warning: eval-baselines.json was unreadable (%s) and has been replaced by the backup's — any eval baseline it held is gone and could not be named (ADR-0018)\n", res.EvalUnreadable)
}

// liveEvalKeysOf names the baselines an eval-baselines.json document holds, reading
// it exactly as the store does, so internal/backup stays free of eval and evalstore.
// A document the store would not read (corrupt, or another schema version — the
// ones evalstore.Put refuses to overwrite) is an error saying why, never an empty
// list that would pass for a store with no baselines (#281). An empty document is
// readable and holds none.
func liveEvalKeysOf(doc []byte) ([]string, error) {
	d, err := evalstore.Load(evalstore.Deps{ReadAll: func() ([]byte, error) { return doc, nil }})
	if err != nil {
		return nil, err
	}
	if len(doc) > 0 && d.SchemaVersion != evalstore.SchemaVersion() {
		return nil, evalUnreadableWhy(doc)
	}
	keys := make([]string, 0, len(d.Baselines))
	for _, b := range d.Baselines {
		keys = append(keys, fmt.Sprintf("%s %s (suite v%d)", b.Key.Model, b.Key.Quant, b.Key.SuiteVersion))
	}
	return keys, nil
}

// evalUnreadableWhy says why the store does not read doc: it carries a schema_version
// other than this villa's (a newer villa wrote it), or else it is corrupt.
func evalUnreadableWhy(doc []byte) error {
	var probe struct {
		SchemaVersion int `json:"schema_version"`
	}
	if json.Unmarshal(doc, &probe) != nil || probe.SchemaVersion == evalstore.SchemaVersion() {
		return errors.New("it is corrupt")
	}
	return fmt.Errorf("it carries schema_version %d and this villa reads only schema_version %d",
		probe.SchemaVersion, evalstore.SchemaVersion())
}

// narrateRestoredQdrant is the honest Phase-23 memory reporting (OQ1: report, never
// extend Prove — the memory stack is NOT covered by the cutover proof; verify it
// explicitly).
func narrateRestoredQdrant(out io.Writer, res backup.Result) {
	if res.QdrantRestored {
		fmt.Fprintf(out, "memory: Qdrant volume restored — verify with `villa doctor`; if a dimension skew was confirmed at restore, run `villa recall index --rebuild`\n")
		return
	}
	fmt.Fprintf(out, "memory volume not present in this backup — existing Qdrant data left untouched\n")
}

// narrateRestoredMemoryPosture: the restored config is the single source of truth
// for the stack shape (Pitfall 5). Stale memory unit files are NOT removed by the
// reconcile (it writes changed units only) — existing behavior, reported not "fixed".
func narrateRestoredMemoryPosture(out io.Writer, res backup.Result) {
	posture := "disabled"
	if res.RestoredMemoryEnabled {
		posture = "enabled"
	}
	fmt.Fprintf(out, "memory stack: %s (restored config); note: a reconcile does not remove stale unit files — bring services up with `villa up`\n", posture)
}

// narrateRestoredAgentIdentity surfaces the EXCLUDED agent binary identity for
// re-stage (the binary bytes were never in the archive, exactly like model weights —
// re-download the pinned release; identity verify is fail-closed on drift).
func narrateRestoredAgentIdentity(out io.Writer, res backup.Result) {
	if res.ExcludedAgent == nil {
		return
	}
	fmt.Fprintf(out, "coding agent: binary not in the backup (identity recorded) — re-stage the pinned release with `villa install --coding-agent` (pinned %s); the re-stage verifies identity and refuses on drift\n", res.ExcludedAgent.Version)
}

// liveRestoreDests is backup.RestoreInput.Dests for this host and config: the
// destination of every file entry whose restore gate is on. The gate is the
// AUTHORITATIVE persisted one (the current config, mirroring the backup side), so an
// agent-off or web-search-off restore makes ZERO crush.json / settings.yml writes
// even if an archive carries the entry.
func liveRestoreDests(cfg config.VillaConfig, errOut io.Writer) map[string]string {
	return fileEntryPaths(cfg, errOut, "restore", func(s fileEntrySite) siteRule { return s.restore })
}

// resolveArchive is the absolute archive path, checked readable BEFORE any side
// effect.
func resolveArchive(archivePath string) (string, error) {
	absArchive, err := filepath.Abs(filepath.Clean(archivePath))
	if err != nil {
		return "", fmt.Errorf("bad archive path %q: %w", archivePath, err)
	}
	if _, err := os.Stat(absArchive); err != nil {
		return "", fmt.Errorf("cannot read archive %q: %w", absArchive, err)
	}
	return absArchive, nil
}

// liveCurrentInstall is the current-install facts for the skew compare:
// seam-sourced digests (never re-typed), accessor-sourced store schema versions, the
// flattened host fingerprint, and the embedding identity for the Phase-23 dimension
// skew (config is the single source of truth).
func liveCurrentInstall(cfg config.VillaConfig) (backup.CurrentInstall, error) {
	be, err := inference.BackendFor(cfg.Backend)
	if err != nil {
		return backup.CurrentInstall{}, fmt.Errorf("resolve backend %q: %w", cfg.Backend, err)
	}
	return backup.CurrentInstall{
		VillaVersion:        villaVersion(),
		InferenceImage:      be.Image(),
		OpenWebUIImage:      orchestrate.OpenWebUIImage(),
		Host:                liveHostFingerprint(),
		ConfigSchemaVersion: 0, // VillaConfig carries no schema_version field (not recorded).
		UsageSchemaVersion:  usage.SchemaVersion(),
		BenchSchemaVersion:  benchstore.SavedReportSchemaVersion(),
		EvalSchemaVersion:   evalstore.SchemaVersion(),
		EmbeddingModel:      cfg.EmbeddingModel,
		EmbeddingDim:        cfg.EmbeddingDim,
		RecallSchemaVersion: recall.SchemaVersion(),
	}, nil
}

// liveRestore resolves + traversal-validates the archive path, gathers the
// seam-/accessor-sourced current-install facts for the skew compare, and assembles the
// live RestoreInput + liveRestoreDeps. It RETURNS exitPass on success, or a non-pass
// code (with a stderr message already printed) when the archive path or config cannot
// be resolved BEFORE any side effect. The returned tmpDir is the restore temp dir
// (holding the extracted/rollback volume tars); the caller MUST remove it after
// backup.Restore returns. tmpDir is "" on every pre-MkdirTemp error path.
func liveRestore(cmd *cobra.Command, archivePath string, bypass bool) (backup.RestoreInput, backup.RestoreDeps, string, int) {
	errOut := cmd.ErrOrStderr()
	in, tmpDir, err := buildRestoreInput(archivePath, bypass, errOut)
	if err != nil {
		fmt.Fprintf(errOut, "restore: %v\n", err)
		return backup.RestoreInput{}, backup.RestoreDeps{}, "", exitBlocked
	}
	return in, liveRestoreDeps(), tmpDir, exitPass
}

// buildRestoreInput assembles the live RestoreInput. Making the temp dir is the
// LAST fallible step, so every error return carries an empty tmpDir. The dir holds
// the extracted + rollback volume tars; the caller removes it after backup.Restore
// returns — it contains the exported Open WebUI volume tar, which holds the user's
// chat database (webui.db).
func buildRestoreInput(archivePath string, bypass bool, errOut io.Writer) (backup.RestoreInput, string, error) {
	absArchive, err := resolveArchive(archivePath)
	if err != nil {
		return backup.RestoreInput{}, "", err
	}
	cfg, err := config.LoadVilla()
	if err != nil {
		return backup.RestoreInput{}, "", fmt.Errorf("load config: %w", err)
	}
	cur, err := liveCurrentInstall(cfg)
	if err != nil {
		return backup.RestoreInput{}, "", err
	}
	tmpDir, err := os.MkdirTemp("", "villa-restore-*")
	if err != nil {
		return backup.RestoreInput{}, "", fmt.Errorf("temp dir: %w", err)
	}
	return newRestoreInput(absArchive, tmpDir, bypass, cur, liveRestoreDests(cfg, errOut), errOut), tmpDir, nil
}

// newRestoreInput is the pure assembly. The qdrant volume identity is seam-sourced;
// its tars live in the SAME -cleaned tmpDir (they hold chat-derived vectors, same
// sensitivity as webui.db); the existence check is TRI-STATE for restore: the core
// fail-closes when the archive carries a qdrant entry but existence is UNKNOWN —
// never the backup-side fail-soft collapse of Unknown into a confident "absent".
func newRestoreInput(absArchive, tmpDir string, bypass bool, cur backup.CurrentInstall, dests map[string]string, errOut io.Writer) backup.RestoreInput {
	in := backup.RestoreInput{
		OpenArchive:         func() (io.ReadCloser, error) { return os.Open(absArchive) },
		Current:             cur,
		Consent:             liveSkewConsent,
		Bypass:              bypass || force,
		OpenWebUIVolumeName: orchestrate.OpenWebUIVolumeName(),
		TempVolumeTar:       filepath.Join(tmpDir, "restore-owui.tar"),
		RollbackVolumeTar:   filepath.Join(tmpDir, "rollback-owui.tar"),
		Dests:               dests,
		EvalKeysOf:          liveEvalKeysOf,
		QdrantVolumeName:    orchestrate.QdrantVolumeName(),
		TempQdrantTar:       filepath.Join(tmpDir, "restore-qdrant.tar"),
		RollbackQdrantTar:   filepath.Join(tmpDir, "rollback-qdrant.tar"),
	}
	in.QdrantVolumeExists, in.QdrantVolumeUnknown = volumeExistsTri(orchestrate.QdrantVolumeName(), errOut)
	return in
}

// liveSkewConsent prints the assembled skew WARN+remediation prompt and reads a y/N
// answer. A non-interactive session declines (consent is opt-IN — the user must pass
// --yes/--force to apply over skew non-interactively). Clones the uninstall.go
// stdinIsInteractive + promptConsent gate.
func liveSkewConsent(prompt string) bool {
	if !stdinIsInteractive() {
		fmt.Fprint(os.Stderr, prompt)
		fmt.Fprintln(os.Stderr, "\nnot interactive — declining (re-run with --yes/--force to apply over skew)")
		return false
	}
	return promptConsent(prompt)
}

// liveRestoreDeps wires the pure backup.Restore seam to the real host: config
// load/save (SaveVilla — atomic temp+rename, 0600/0700, traversal-guarded), the shared fixed-arg
// podman volume export/import/rm + an explicit ensure-create, the Quadlet recreate
// (Render->Reconcile->WriteUnits->DaemonReload from the restored config), the systemd
// stop/start/restart seam, atomic data-dir writes via usage.WriteFileAtomic, and the
// offload-asserting liveRestoreProve as the cutover gate.
func liveRestoreDeps() backup.RestoreDeps {
	sys := orchestrate.NewSystemd()
	return backup.RestoreDeps{
		OpenWebUIServiceName: openWebUIServiceName,
		// QdrantServiceName mirrors liveDeps: derived from the orchestrate
		// unit-name accessor, never a re-typed literal.
		QdrantServiceName: unitServiceName(orchestrate.QdrantContainerUnitName()),
		LoadConfig:        config.LoadVilla,
		SaveConfig:        config.SaveVilla, // atomic temp+rename, 0600/0700, traversal-guarded — NEVER hand-write
		VolumeExport: func(name, outPath string) error {
			if err := requirePodman(); err != nil {
				return err
			}
			stderr, err := podmanVolume(volumeExportArgs(name, outPath))
			if err != nil {
				return fmt.Errorf("podman volume export %s: %w: %s", name, err, stderr)
			}
			return nil
		},
		VolumeImport: func(name, src string) error {
			if err := requirePodman(); err != nil {
				return err
			}
			stderr, err := podmanVolume(volumeImportArgs(name, src))
			if err != nil {
				return fmt.Errorf("podman volume import %s: %w: %s", name, err, stderr)
			}
			return nil
		},
		VolumeRm: func(name string) error {
			if err := requirePodman(); err != nil {
				return err
			}
			// Tolerate an already-absent volume (clean-recreate is idempotent) by
			// inspecting the not-found stderr — `podman volume rm` has no tolerance flag
			// (mirrors removeVolumesLive).
			stderr, err := podmanVolume(volumeRmArgs(name))
			if err == nil {
				return nil
			}
			if isVolumeNotFound(stderr) {
				return nil
			}
			return fmt.Errorf("podman volume rm %s: %w: %s", name, err, stderr)
		},
		EnsureVolume: func(name string) error {
			if err := requirePodman(); err != nil {
				return err
			}
			// Explicit idempotent `podman volume create` so the subsequent import has a
			// target — import does NOT auto-create (RESEARCH OQ2-RESOLVED). An
			// already-exists is a harmless no-op.
			stderr, err := podmanVolume([]string{"volume", "create", name})
			if err == nil {
				return nil
			}
			if isVolumeAlreadyExists(stderr) {
				return nil
			}
			return fmt.Errorf("podman volume create %s: %w: %s", name, err, stderr)
		},
		ReconcileAndWrite: func(c config.VillaConfig) (bool, error) {
			// write the 0600 websafe.env bearer the restored web-search units
			// reference via EnvironmentFile=. Phase 31 makes BOTH the OWUI unit and the
			// villa-websafe unit carry EnvironmentFile={websafe.env} whenever
			// cfg.WebSearchEnabled — but restore only restores config.toml, never the 0600
			// env files (they live outside the backup archive). On a fresh-host restore of a
			// web-search backup, `systemctl start villa-openwebui.service` would then fail on
			// the absent EnvironmentFile target. Mirror install.go step 9a: when the restored
			// config has web search on AND carries the bearer, render+write the 0600 file
			// BEFORE the units are activated/started. Fail closed with remediation when the
			// secret is absent rather than starting into a missing-file failure. This write is
			// done BEFORE the apply so it lands even when the unit text is already current
			// (same-host restore) — it must exist regardless of unit churn.
			// (The SearXNG secret-env/settings share the same restore gap; this fix is scoped
			// to websafe to match the finding — the OWUI EnvironmentFile dependency is the
			// Phase-31-introduced regression.)
			if err := restoreWriteWebsafeSecretEnv(c, orchestrate.WriteWebsafeSecretEnv); err != nil {
				return false, err
			}
			applied, err := stackapply.Apply(liveStackDeps(), c)
			return !applied.Empty(), err
		},
		Stop:     sys.Stop,
		Start:    sys.Start,
		ReadFile: os.ReadFile,
		// WriteFile is the ONE write seam the restore core drives, for every
		// destination it restores. The core does not choose the guard — this wiring
		// does, by destination, which is why collapsing the five per-filename fields
		// lost nothing:
		//
		//   - a path under the villa data store goes through the store-root-guarded
		//     atomic writer (usage.WriteFileAtomic);
		//   - every other path (the restore temp dir, ~/.config/crush/crush.json, the
		//     villa SearXNG settings.yml) is guarded within its OWN parent instead.
		//     Routing those through the store-root guard rejected the legitimate write
		//     and broke restore on a real host, which is why the distinction exists.
		//
		// Every destination is 0600 under a 0700 directory, and must stay 0600: both
		// crush.json and settings.yml carry generated secrets (the provider key and the
		// rendered SEARXNG_SECRET), so the mode is never widened.
		WriteFile: liveRestoreWriteFile,
		// RemoveFile: delete a data-dir artifact the forward path created
		// where none existed before, to restore the prior (absent) state verbatim on
		// rollback. Tolerate an already-absent file (it is the goal state).
		RemoveFile: func(path string) error {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
			return nil
		},
		Prove: liveRestoreProve,
	}
}

// liveRestoreWriteFile writes one restored artifact at 0600 under a 0700 directory,
// picking the containment guard from the destination.
//
// A path inside the villa data store goes through the store-root-guarded atomic
// writer. Anything else — the restore temp dir, the coding-agent config, the SearXNG
// settings — is guarded within its own parent instead, because the store-root guard
// would reject it: that mismatch is exactly what broke restore on a real host when
// the /tmp staging write was routed through the store writer.
//
// The mode is 0600 for every destination and is never widened; two of these files
// carry generated secrets.
func liveRestoreWriteFile(path string, data []byte) error {
	if pathsafe.Inside(path, pathsafe.DataRoot()) == nil {
		return usage.WriteFileAtomic(path, data)
	}

	dir := filepath.Dir(path)
	if err := assertWithinDir(path, dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("restore: create dir for %s: %w", filepath.Base(path), err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("restore: write %s: %w", filepath.Base(path), err)
	}
	return nil
}

// liveRestoreProve is the offload-asserting restore-cutover gate (backup.RestoreDeps.Prove).
// It adds the ONE thing restore proves that the other cutovers do not: the target
// must still satisfy the ROCm preflight gate against the resolved image digest,
// because the restored config may describe a host-prep state this host no longer has.
// A BLOCK there is a prove FAIL -> rollback.
//
// Residency itself is proven by liveProve, which drives the shared
// internal/residency protocol. Restore neither re-implements the drive nor copies its
// verdict field by field any more: both sides speak the one prove.Verdict, so a
// ready+health-200-but-residency-FAIL or a silent CPU fallback stays a non-pass and the
// core rolls back. All backend markers stay behind the inference seam. It adds NO new
// outbound (status no_telemetry preserved).
func liveRestoreProve(target string) prove.Verdict {
	// (preflight) The restored host must still pass the ROCm preflight against the
	// resolved image digest; a BLOCK is a prove FAIL.
	be, err := inference.BackendFor(target)
	if err != nil {
		return prove.Verdict{Status: prove.StatusFail, Detail: err.Error()}
	}
	for _, c := range preflight.RunROCmForImage(detect.Probe(), be.Image()) {
		// Fail the prove on the BLOCK tier using the EXACT canonical predicate
		// `villa preflight`/install gates an install on (renderPreflight,
		// cmd/villa/preflight.go: r.Status == StatusFail && r.Tier == TierBlock).
		// In the preflight enum (internal/preflight/preflight.go) BLOCK is a TIER,
		// not a distinct Status: StatusFail is "a confident known-bad" and is
		// "only meaningful on TierBlock checks" — a BLOCK-tier check that cannot be
		// EVALUATED downgrades to StatusWarn, never StatusFail. So this pairs
		// the two conjuncts to mirror the install gate verbatim and stay auditable;
		// a WARN-tier or could-not-verify result is intentionally NOT a prove fail.
		if c.Status == preflight.StatusFail && c.Tier == preflight.TierBlock {
			return prove.Verdict{Status: prove.StatusFail, Detail: "ROCm preflight: " + c.Detail}
		}
	}

	// (status residency) Bounded readiness + real generation probe + GPU-residency proof.
	return liveProve(context.Background(), target)
}

// restoreWriteWebsafeSecretEnv writes the 0600 websafe.env bearer the restored
// web-search units reference via EnvironmentFile=. It is a no-op when the restored
// config has web search OFF (byte-identical to a pre-Phase-31 restore). When web search is
// ON it fails closed with remediation if the restored config carries no bearer (the env
// file would otherwise be absent and `systemctl start villa-openwebui.service` would fail
// on the missing EnvironmentFile), else renders + writes the 0600 file via the injected
// write seam. The seam is orchestrate.WriteWebsafeSecretEnv in the live wiring and a fake
// in restore_test.go (the env-file render/write path is proven in orchestrate tests; this
// helper guards the restore GATE — write-on, fail-closed-on-missing-secret, no-op-off).
func restoreWriteWebsafeSecretEnv(c config.VillaConfig, writeEnv func(name, text string) error) error {
	if !subsystem.WebSearchOn(c) {
		return nil
	}
	if c.WebLoaderSecret == "" {
		return fmt.Errorf("restore: restored config has web search enabled but no web loader secret — refusing to start into a missing websafe.env EnvironmentFile; re-run `villa install` to regenerate the bearer")
	}
	envName, envText := orchestrate.RenderWebsafeSecretEnv(c.WebLoaderSecret)
	if err := writeEnv(envName, envText); err != nil {
		return fmt.Errorf("restore: write websafe secret env: %w", err)
	}
	return nil
}

// isVolumeNotFound recognises the `podman volume rm` not-found stderr so the
// clean-recreate stays idempotent (mirrors removeVolumesLive's inspection).
func isVolumeNotFound(stderr string) bool {
	low := strings.ToLower(stderr)
	return strings.Contains(low, "no such volume") || strings.Contains(low, "no volume with name")
}

// isVolumeAlreadyExists recognises the `podman volume create` already-exists stderr so
// the explicit ensure-create is a harmless no-op when the Quadlet generator already
// materialized the volume (RESEARCH OQ2-RESOLVED).
func isVolumeAlreadyExists(stderr string) bool {
	low := strings.ToLower(stderr)
	return strings.Contains(low, "already exists") || strings.Contains(low, "already in use")
}
