package backup

// layout_entry_test.go guards layouts.json as the registry's newest file row (ADR-0020,
// ADR-0050): the saved layouts are archived when the file exists, restored byte for
// byte and rolled back verbatim, a v6 archive that predates them still restores, and a
// v7 archive is refused by a v6 villa's gate, which would otherwise verify the member
// and then drop it.

import (
	"bytes"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/prove"
)

const layoutsDest = "/data/villa/layouts.json"

// layoutsArchive assembles a verified archive holding config.toml, the owui volume and a
// layouts.json entry.
func layoutsArchive(t *testing.T, doc []byte) []byte {
	t.Helper()
	data := []archiveEntry{
		{name: EntryConfig, data: validCfgTOML},
		{name: EntryOpenWebUIVolume, data: []byte("owui-data")},
		{name: EntryLayouts, data: doc},
	}
	members := append([]archiveEntry{{name: EntryManifest, data: manifestJSONFor(t, data)}}, data...)
	return rawMultiTar(t, members)
}

func layoutsInput(t *testing.T, arch, prior []byte) (*recDeps, RestoreInput) {
	t.Helper()
	r, in := baseInput(t, arch)
	in.Dests[EntryLayouts] = layoutsDest
	if prior != nil {
		r.readFile[layoutsDest] = prior
	}
	return r, in
}

// TestBackupArchivesTheLayouts: an offered layouts.json is the LAST member (registry
// order), checksummed, under manifest schema 7; an absent file is skipped, so a host
// that never saved a layout archives what it did before.
func TestBackupArchivesTheLayouts(t *testing.T) {
	doc := []byte(`{"layouts":[{"name":"work","model":"chat"}],"schema_version":1}`)
	f := newFakeDeps()
	f.files["/cfg/config.toml"] = []byte("model = \"x\"\n")
	f.files[layoutsDest] = doc

	var out bytes.Buffer
	in := baseBackupInput(&out)
	in.Sources[EntryLayouts] = layoutsDest
	if res, err := Backup(f.deps(), in); err != nil {
		t.Fatalf("Backup: %v (%+v)", err, res)
	}
	names := archiveNames(t, out.Bytes())
	if names[len(names)-1] != EntryLayouts {
		t.Fatalf("layouts.json must be the last member (registry order), got %v", names)
	}
	m := manifestFromArchive(t, out.Bytes())
	if m.SchemaVersion != 7 {
		t.Fatalf("manifest schema = %d, want 7", m.SchemaVersion)
	}
	var recorded bool
	for _, e := range m.Entries {
		recorded = recorded || (e.Name == EntryLayouts && e.SHA256 != "")
	}
	if !recorded {
		t.Fatalf("layouts.json has no checksum in %+v", m.Entries)
	}

	delete(f.files, layoutsDest)
	out.Reset()
	if res, err := Backup(f.deps(), in); err != nil {
		t.Fatalf("an absent layouts.json must be skipped, got %v (%+v)", err, res)
	}
	for _, n := range archiveNames(t, out.Bytes()) {
		if n == EntryLayouts {
			t.Fatal("an absent layouts.json must not be archived")
		}
	}
}

// TestRestoreRoundTripsTheLayouts: the archive's bytes land at the destination
// verbatim, and a failed cutover writes the replaced file back byte for byte.
func TestRestoreRoundTripsTheLayouts(t *testing.T) {
	archived := []byte(`{"layouts":[{"name":"work"}],"schema_version":1}` + "\n")
	r, in := layoutsInput(t, layoutsArchive(t, archived), []byte("saved after the backup"))
	res := Restore(r.deps(), in)
	if !res.Restored {
		t.Fatalf("want Restored, got %+v (calls %v)", res, r.calls)
	}
	if got := r.written[layoutsDest]; len(got) != 1 || !bytes.Equal(got[0], archived) {
		t.Fatalf("the archive's layouts must be written verbatim and once, got %q", got)
	}
	if o := res.Files[EntryLayouts]; !o.Restored || o.Skipped {
		t.Fatalf("layouts.json outcome = %+v, want restored", o)
	}

	prior := []byte("the operator's layouts")
	r, in = layoutsInput(t, layoutsArchive(t, archived), prior)
	r.prove = prove.Verdict{Status: prove.StatusFail}
	if res := Restore(r.deps(), in); !res.RolledBack {
		t.Fatalf("want RolledBack, got %+v", res)
	}
	if got := r.written[layoutsDest]; len(got) != 2 || !bytes.Equal(got[1], prior) {
		t.Fatalf("want the archive's file then the verbatim prior bytes, got %q", got)
	}
}

// TestRestoreV6ArchiveStillRestoresAndLeavesTheLayoutsAlone: schema 7 only widens the
// contract, so a v6 archive (no layouts entry) restores and leaves the host's layouts.
func TestRestoreV6ArchiveStillRestoresAndLeavesTheLayoutsAlone(t *testing.T) {
	m := baseManifest()
	m.SchemaVersion = 6
	arch := buildArchive(t, m, validCfgTOML, []byte("owui-data"), nil, nil, false)
	r, in := layoutsInput(t, arch, []byte("on the host"))
	if res := Restore(r.deps(), in); !res.Restored {
		t.Fatalf("a v6 archive must still restore, got %+v", res)
	}
	if _, touched := r.written[layoutsDest]; touched || indexOf(r.calls, "RemoveFile:"+layoutsDest) != -1 {
		t.Fatalf("an archive without the entry must leave the layouts alone, calls %v", r.calls)
	}
}

// TestAV7ArchiveIsRefusedByAV6Gate: a v6 villa verifies every member the manifest
// lists and then drops one it does not know, so the archive that carries layouts.json
// must be one its schema gate refuses, while this villa's gate accepts it.
func TestAV7ArchiveIsRefusedByAV6Gate(t *testing.T) {
	f := newFakeDeps()
	f.files["/cfg/config.toml"] = []byte("model = \"x\"\n")
	f.files[layoutsDest] = []byte(`{"layouts":[],"schema_version":1}`)
	var out bytes.Buffer
	in := baseBackupInput(&out)
	in.Sources[EntryLayouts] = layoutsDest
	if _, err := Backup(f.deps(), in); err != nil {
		t.Fatal(err)
	}
	v := manifestFromArchive(t, out.Bytes()).SchemaVersion
	if schemaAccepted(v, 6) {
		t.Errorf("a v6 gate accepts this archive's schema %d; it would drop layouts.json", v)
	}
	if !schemaAccepted(v, backupSchemaVersion) {
		t.Errorf("this villa's gate refuses its own schema %d", v)
	}
	for _, bad := range []int{0, -1, backupSchemaVersion + 1} {
		if schemaAccepted(bad, backupSchemaVersion) {
			t.Errorf("schema %d must be refused", bad)
		}
	}
}
