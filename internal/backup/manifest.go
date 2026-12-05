package backup

import (
	"encoding/json"
	"fmt"
)

// manifest.go defines the self-describing backup Manifest: a
// schema-versioned JSON document recording the villa version, host fingerprint,
// both image digests (seam-sourced, never re-typed), the store schema
// versions, per-entry SHA-256 checksums, and the IDENTITIES of the excluded
// model weights (for re-pull; the weights themselves are excluded). The
// manifest is COUNTS/IDENTITY-ONLY by construction: no prompt/response/content
// text ever enters it (asserted structurally in manifest_test.go), mirroring the
// usage/metrics narrow-field discipline.

// backupSchemaVersion is the manifest's OWN self-version, INDEPENDENT of
// status.Report's reportSchemaVersion and of the usage/bench/recall store schema
// versions. It is NOT byte-frozen by any golden test (this phase ships no --json
// contract). Bump only on an incompatible manifest.json change; CompareSkew
// fail-closes on a manifest whose schema_version is unreadable or NEWER than
// this.
//
// Version history:
//   - v1 (Phase 16): the original five-entry archive (manifest/config/owui
//     volume/usage/bench) + version/digest/host/store-schema fields.
//   - v2 (Phase 23, doctrine): adds the OPTIONAL memory entries
//     (qdrant-volume.tar / recall-state.json) and the embedding_model /
//     embedding_dim / recall_schema_version manifest fields. The version
//     reflects the CONTRACT: an old villa fails closed on a v2 backup (it
//     cannot honor the memory entries); v1 backups STAY restorable because
//     the gate is m.SchemaVersion <= backupSchemaVersion.
//   - v3 (Phase 28): adds the OPTIONAL coding-agent coverage
//     the rendered crush.json archive entry and the ExcludedAgent identity
//     record (sha256 + version + pin sha256) of the EXCLUDED agent binary
//     (bytes never archived, exactly like model weights). Same
//     contract: an old villa fails closed on a v3 backup; v2/v1 backups stay
//     restorable (the gate is m.SchemaVersion <= backupSchemaVersion). An
//     agent-OFF backup records NO agent entry / NO ExcludedAgent and stays
//     byte-/layout-identical to a v2 archive (the bump only widens the contract
//     for an agent-ON backup).
//   - v4 (Phase 34): adds the OPTIONAL web-search coverage — the
//     RENDERED SearXNG settings.yml provenance archive entry (EntrySearxngSettings).
//     The settings.yml holds the rendered SEARXNG_SECRET, so restore re-writes it
//     0600-preserving (never widens the mode). The WebSearchEnabled GATE itself is
//     ALREADY archived via config.toml (web_search_enabled → EntryConfig), so this
//     bump adds the settings.yml provenance ONLY. Fetched EPHEMERAL web content is
//     EXCLUDED by design — no query/URL log entry is ever added. Same
//     contract: an old villa fails closed on a v4 backup; v3/v2/v1 backups stay
//     restorable (the gate is m.SchemaVersion <= backupSchemaVersion). A
//     web-search-OFF backup records NO settings.yml entry and stays
//     byte-/layout-identical to a v3 archive (the bump only widens the contract
//     for a web-search-ON backup).
//   - v5 (#275, ADR-0020): adds the OPTIONAL eval-baselines.json entry
//     (EntryEvalBaselines, the ADR-0018 baseline store) and the
//     eval_schema_version manifest field. The bump is REQUIRED, not cosmetic: a v4
//     villa verifies every member the manifest lists and then silently drops one it
//     does not know, so a v5 archive restored by a v4 villa would report success
//     without applying the baselines. Failing closed on it is the point. Same
//     contract as the earlier bumps: v4 and older backups stay restorable (the
//     gate is m.SchemaVersion <= backupSchemaVersion), and a backup of an install
//     with no eval-baselines.json records no entry.
//   - v6 (#407, ADR-0041): adds the OPTIONAL catalog-local.json entry
//     (EntryCatalogLocal, the catalog `villa catalog add` manages beside config.toml).
//     No new manifest field: the file carries its own schema_version, which
//     catalog.Load already checks. The bump is REQUIRED for the reason v5 gives: a v5
//     villa verifies every member the manifest lists and then silently drops one it
//     does not know, so a v6 archive restored by a v5 villa would report success
//     without the catalog, and the restored config would name a model no catalog
//     carries. v5 and older backups stay restorable, and a backup of a host with no
//     catalog-local.json records no entry.
//   - v7 (#463, ADR-0050): adds the OPTIONAL layouts.json entry (EntryLayouts, the
//     saved model layouts `villa layout save` writes under the data root). No new
//     manifest field: the file carries its own schema_version, which layout.Load
//     checks. The bump is REQUIRED for the reason v5 gives: a v6 villa would verify
//     the member and then drop it, reporting a restore that lost every layout as a
//     success. v6 and older backups stay restorable, and a backup of a host that never
//     saved a layout records no entry.
const backupSchemaVersion = 7

// schemaAccepted is the manifest schema gate, newest being the newest schema the
// reading villa knows: an unreadable (<= 0) or newer schema is refused, every older
// one is accepted. Backup's skew check and Restore's read share it.
func schemaAccepted(v, newest int) bool { return v > 0 && v <= newest }

// Archive entry names (the deterministic outer-tar layout). manifest.json
// is FIRST so a reader parses the manifest before validating the rest. The bench
// store is a SINGLE append-only bench-reports.jsonl — exactly ONE entry / ONE
// checksum, never plural bench files. The two Phase-23 memory entries
// (qdrant-volume.tar / recall-state.json) are OPTIONAL: present only in a
// memory-on backup.
const (
	EntryManifest        = "manifest.json"
	EntryConfig          = "config.toml"
	EntryOpenWebUIVolume = "openwebui-volume.tar"
	EntryUsage           = "usage.json"
	EntryBenchReports    = "bench-reports.jsonl"
	EntryQdrantVolume    = "qdrant-volume.tar"
	EntryRecallState     = "recall-state.json"
	// EntryCrushConfig is the OPTIONAL Phase-28 coding-agent entry:
	// the RENDERED crush.json (the villa-authored agent config — kill switches +
	// loopback provider, no cloud credentials by construction, AGENT-02). Present
	// ONLY in an agent-on backup; checksummed and verified exactly like every other
	// archive member. The agent BINARY is NEVER an archive entry — only its identity
	// is recorded (ExcludedAgent), mirroring the excluded model weights.
	EntryCrushConfig = "crush.json"
	// EntrySearxngSettings is the OPTIONAL Phase-34 web-search entry: the
	// RENDERED SearXNG settings.yml provenance (the villa-authored search config
	// the bounded engine keep_only allowlist + render-time decisions). It holds the
	// rendered SEARXNG_SECRET, so restore re-writes it 0600-preserving (never widens
	// the mode). Present ONLY in a web-search-on backup; checksummed and
	// SHA-256-verified exactly like every other archive member. Fetched
	// EPHEMERAL web content is NEVER archived — no query/URL log entry exists by
	// design. The WebSearchEnabled gate itself rides in config.toml
	// (web_search_enabled to EntryConfig), so this is the settings.yml provenance only.
	EntrySearxngSettings = "searxng-settings.yml"
	// EntryEvalBaselines is the OPTIONAL eval baselines store (ADR-0018, #275):
	// eval-baselines.json under the villa data root. It is ungated (the eval verb is
	// always available) and archived whenever the file exists. A baseline records a
	// known-good state that cannot be re-recorded after the regression it exists to
	// catch, which is why it is a backup entry at all. Restore replaces the document
	// verbatim and warns about every current baseline the archive lacks.
	EntryEvalBaselines = "eval-baselines.json"
	// EntryCatalogLocal is the OPTIONAL managed catalog (ADR-0041): catalog-local.json
	// beside config.toml, the file `villa catalog add` creates when no catalog_path
	// names one. Losing it leaves config.toml naming an operator model that no catalog
	// carries, and every stack apply then fails closed. Only this fixed path is
	// archived: restore has to know where to write before it has read the archive's
	// config, so a catalog_path elsewhere on disk stays the operator's to back up.
	// Restore replaces the file verbatim, before the stack is restarted.
	EntryCatalogLocal = "catalog-local.json"
	// EntryLayouts is the OPTIONAL saved model layouts (ADR-0050): layouts.json under
	// the villa data root, written by `villa layout save`. It is ungated and archived
	// whenever the file exists. Restore replaces it verbatim, so a layout saved after
	// the backup is lost; the restored config.toml's own model fields come from
	// config.toml, not from here.
	EntryLayouts = "layouts.json"
)

// EntryChecksum is one archive member's name and its lowercase-hex SHA-256
// Identity only — no content.
type EntryChecksum struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// ExcludedModel is the IDENTITY of a model weight that the backup deliberately
// excludes, recorded so restore can report it for re-pull. It carries
// catalog id / quant / ctx / source ONLY — NEVER any prompt/response/content
// text (asserted by the reflect-over-allow-set + JSON-denylist test, cloned from
// metrics.TestParseSlotsReadsOnlyNarrowFields).
type ExcludedModel struct {
	ID     string `json:"id"`
	Quant  string `json:"quant"`
	Ctx    string `json:"ctx"`
	Source string `json:"source"`
}

// ExcludedAgent is the IDENTITY of the coding-agent (Crush) binary that the
// backup deliberately EXCLUDES, recorded so restore can re-stage
// it (re-download the pinned release) and refuse-with-remediation on identity
// drift — exactly the ExcludedModel model-weights pattern. It carries
// the on-disk binary's SHA-256, the pinned policy version, and the policy's
// pinned binary SHA-256 ONLY — NEVER any prompt/response/content text (asserted
// by the reflect-over-allow-set + JSON-denylist test, cloned from
// TestExcludedModelHasNoContentFields). The binary BYTES are never archived.
type ExcludedAgent struct {
	// SHA256 is the lowercase-hex SHA-256 of the on-disk villa-owned crush binary
	// at backup time (identity for the restore re-stage verify).
	SHA256 string `json:"sha256"`
	// Version is the pinned Crush release recorded for re-stage (e.g. "v0.76.0"),
	// sourced from the embedded crush-policy.json by the cmd tier.
	Version string `json:"version"`
	// PinSHA256 is the policy-pinned EXTRACTED-binary SHA-256 (CrushAsset
	// BinarySHA256) — the expected identity restore re-stages against. A drift
	// between SHA256 and PinSHA256 is surfaced for the operator; "" means the pin
	// was not yet recorded on-hardware (the typed-Unknown sentinel — never a false
	// confident drift).
	PinSHA256 string `json:"pin_sha256"`
}

// HostFingerprint is the plain-string host identity recorded for skew compare
// Plain strings on purpose: the pure core does NOT import internal/detect
// — the cmd layer flattens its HostProfile into these fields when building the
// ManifestInput (keeps backup free of detect, SeamGrepGate-clean).
type HostFingerprint struct {
	Arch   string `json:"arch"`
	IGPU   string `json:"igpu"`
	Kernel string `json:"kernel"`
}

// Manifest is the self-describing backup document. Fields are APPEND-ONLY
// with SchemaVersion as the LAST field (mirrors usage.Totals /
// benchstore) — new fields append ABOVE it; bump backupSchemaVersion on a
// breaking change.
type Manifest struct {
	// CreatedAt is the backup timestamp (RFC3339).
	CreatedAt string `json:"created_at"`
	// VillaVersion is the build-stamped villa binary version (cmd/villa version.go;
	// OQ1).
	VillaVersion string `json:"villa_version"`
	// Host is the host fingerprint (arch / iGPU / kernel) for skew compare.
	Host HostFingerprint `json:"host"`
	// InferenceImage is the digest-pinned inference backend image, sourced from
	// inference.BackendFor(cfg.Backend).Image() by the caller — NEVER a literal here
	// (D-10).
	InferenceImage string `json:"inference_image"`
	// OpenWebUIImage is the digest-pinned Open WebUI image, sourced from
	// orchestrate.OpenWebUIImage by the caller — NEVER a literal here.
	OpenWebUIImage string `json:"openwebui_image"`
	// ConfigSchemaVersion / UsageSchemaVersion / BenchSchemaVersion are the store
	// schema versions. Plain ints populated from ManifestInput; the REAL
	// usage/bench values are sourced by the cmd tier via the Plan-02 accessors
	// (usage.SchemaVersion() / benchstore.SavedReportSchemaVersion()) — this pure
	// core only carries the fields.
	ConfigSchemaVersion int `json:"config_schema_version"`
	UsageSchemaVersion  int `json:"usage_schema_version"`
	BenchSchemaVersion  int `json:"bench_schema_version"`
	// Entries are the per-archive-member SHA-256 checksums (one per entry; the
	// single bench-reports.jsonl carries exactly one).
	Entries []EntryChecksum `json:"entries"`
	// ExcludedModels are the identities of the excluded model weights (for re-pull,
	// Identity only.
	ExcludedModels []ExcludedModel `json:"excluded_models,omitempty"`
	// EmbeddingModel / EmbeddingDim record the embedding model id and its
	// LOAD-BEARING vector dimension at backup time (Phase 23), sourced
	// from config (the single source of truth). Recorded ONLY on a memory-on
	// backup; omitted otherwise so an old/memory-off backup never carries a
	// fabricated embedding claim (the "not recorded" typed-Unknown convention
	// CompareSkew raises NO alarm on an empty model).
	EmbeddingModel string `json:"embedding_model,omitempty"`
	EmbeddingDim   int    `json:"embedding_dim,omitempty"`
	// RecallSchemaVersion is the recall store's own schema version at backup time
	// (recall.SchemaVersion(), accessor-sourced — Phase 23). Zero means "not
	// recorded" (memory-off / pre-v2 backup) and never blocks.
	RecallSchemaVersion int `json:"recall_schema_version,omitempty"`
	// EvalSchemaVersion is the eval baselines store's own schema version at backup
	// time (evalstore.SchemaVersion(), accessor-sourced — #275). Zero means "not
	// recorded" (a pre-v5 backup) and never blocks.
	EvalSchemaVersion int `json:"eval_schema_version,omitempty"`
	// ExcludedAgent is the IDENTITY of the EXCLUDED coding-agent binary (Phase 28,
	// recorded ONLY on an agent-on backup so restore can re-stage it
	// and fail-closed on identity drift — the binary bytes are NEVER archived
	// (clone of ExcludedModels weights exclusion). A *ExcludedAgent +
	// omitempty: an agent-off backup OMITS the key entirely, so the archive stays
	// byte-/layout-identical to a v2 manifest (never a fabricated agent claim).
	ExcludedAgent *ExcludedAgent `json:"excluded_agent,omitempty"`
	// SchemaVersion is the manifest's own self-version. APPEND-ONLY: this stays the
	// LAST field; new fields go ABOVE it.
	SchemaVersion int `json:"schema_version"`
}

// ManifestInput is the plain-data assembly input for BuildManifest — pure data,
// no I/O. The caller (cmd tier) gathers the version, host facts, the two
// seam-sourced digests, the three store schema versions, the computed entry
// checksums, and the excluded-model identities, then BuildManifest stamps the
// schema_version and timestamp into a Manifest.
type ManifestInput struct {
	CreatedAt           string
	VillaVersion        string
	Host                HostFingerprint
	InferenceImage      string
	OpenWebUIImage      string
	ConfigSchemaVersion int
	UsageSchemaVersion  int
	BenchSchemaVersion  int
	Entries             []EntryChecksum
	ExcludedModels      []ExcludedModel
	// EmbeddingModel / EmbeddingDim / RecallSchemaVersion are the Phase-23
	// memory-stack fields: config-sourced model id + dimension and the
	// accessor-sourced recall store schema. Zero values mean "not recorded"
	// (memory-off backup) and are omitted from the marshaled manifest.
	EmbeddingModel      string
	EmbeddingDim        int
	RecallSchemaVersion int
	// EvalSchemaVersion is the eval baselines store schema (#275), accessor-sourced.
	EvalSchemaVersion int
	// ExcludedAgent is the Phase-28 coding-agent identity record:
	// the cmd tier sets it ONLY on an agent-on backup (nil otherwise, so the
	// manifest omits the key and the archive stays v2-layout-identical). Identity
	// only — the binary bytes are never archived.
	ExcludedAgent *ExcludedAgent
}

// BuildManifest is the pure assembly of a Manifest from plain-data input. It
// stamps the manifest's OWN backupSchemaVersion (never trusts a caller-supplied
// value for it) and copies the input fields through. No host I/O.
func BuildManifest(in ManifestInput) Manifest {
	return Manifest{
		CreatedAt:           in.CreatedAt,
		VillaVersion:        in.VillaVersion,
		Host:                in.Host,
		InferenceImage:      in.InferenceImage,
		OpenWebUIImage:      in.OpenWebUIImage,
		ConfigSchemaVersion: in.ConfigSchemaVersion,
		UsageSchemaVersion:  in.UsageSchemaVersion,
		BenchSchemaVersion:  in.BenchSchemaVersion,
		Entries:             in.Entries,
		ExcludedModels:      in.ExcludedModels,
		EmbeddingModel:      in.EmbeddingModel,
		EmbeddingDim:        in.EmbeddingDim,
		RecallSchemaVersion: in.RecallSchemaVersion,
		EvalSchemaVersion:   in.EvalSchemaVersion,
		ExcludedAgent:       in.ExcludedAgent,
		SchemaVersion:       backupSchemaVersion,
	}
}

// marshalManifest serializes a Manifest to indented JSON for the manifest.json
// archive entry. Indented for human readability (this phase ships human-readable
// output only); the manifest is NOT byte-frozen by any golden test.
func marshalManifest(m Manifest) ([]byte, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("backup: marshal manifest: %w", err)
	}
	return b, nil
}

// parseManifest deserializes the manifest.json archive entry back into a Manifest
// (the inverse of marshalManifest), used by the restore read+verify pass.
// A malformed manifest is a real error — restore turns it into a fail-closed BLOCK.
func parseManifest(data []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("backup: parse manifest: %w", err)
	}
	return m, nil
}
