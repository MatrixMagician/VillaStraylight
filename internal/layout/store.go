package layout

// store.go is layouts.json, the saved layouts: one schema-versioned jsonstore document
// under villa's XDG data root, in the shape of evalstore, and a backup entry (ADR-0020).
//
// It is stricter than jsonstore's fail-closed read. An empty result there means
// "nothing saved", and a store written by a newer villa read that way would show no
// layouts and then be overwritten by the next save. So Load and Save both refuse a
// store that holds bytes this villa cannot read.

import (
	"errors"
	"fmt"

	"github.com/MatrixMagician/VillaStraylight/internal/jsonstore"
)

// schemaVersion is this store's own version. Bump only on an incompatible change.
const schemaVersion = 1

// filename is the document's base name under the data root.
const filename = "layouts.json"

// ErrUnreadable refuses a store that holds a document this villa cannot read.
var ErrUnreadable = errors.New("layouts.json cannot be read")

// Document is the whole layouts.json document, layouts in save order.
type Document struct {
	Layouts       []Layout `json:"layouts"`
	SchemaVersion int      `json:"schema_version"`
}

// GetSchemaVersion and SetSchemaVersion let jsonstore stamp and check the version.
func (d *Document) GetSchemaVersion() int  { return d.SchemaVersion }
func (d *Document) SetSchemaVersion(v int) { d.SchemaVersion = v }

var store = jsonstore.New[Document, *Document]("layout", filename, schemaVersion)

// StoreDeps is the store's injectable byte-I/O seam.
type StoreDeps = jsonstore.Deps

// SchemaVersion exposes the store's schema version, for the backup manifest and tests.
func SchemaVersion() int { return schemaVersion }

// Load reads the document. An absent store is empty; one holding bytes this villa
// cannot read (corrupt, or a newer schema) is ErrUnreadable.
func Load(d StoreDeps) (Document, error) {
	doc, err := store.Load(d)
	if err != nil || doc.SchemaVersion == schemaVersion {
		return doc, err
	}
	raw, err := d.ReadAll()
	if err != nil || len(raw) > 0 {
		return Document{}, fmt.Errorf("%w (corrupt, or written by a newer villa): move %s aside to start a new one", ErrUnreadable, filename)
	}
	return Document{}, nil
}

// Find returns the layout saved under name.
func (d Document) Find(name string) (Layout, bool) {
	for _, l := range d.Layouts {
		if l.Name == name {
			return l, true
		}
	}
	return Layout{}, false
}

// Save records l under its name, replacing a layout already saved under it in place,
// and reports whether it replaced one. An invalid name or an unreadable store writes
// nothing.
func Save(d StoreDeps, l Layout) (replaced bool, err error) {
	if err := ValidName(l.Name); err != nil {
		return false, err
	}
	doc, err := Load(d)
	if err != nil {
		return false, err
	}
	for i := range doc.Layouts {
		if doc.Layouts[i].Name == l.Name {
			doc.Layouts[i], replaced = l, true
		}
	}
	if !replaced {
		doc.Layouts = append(doc.Layouts, l)
	}
	return replaced, store.Save(d, doc)
}

// Path resolves layouts.json under the villa data root.
func Path() string { return store.Path() }

// WriteFileAtomic is the live WriteAll seam: a traversal-guarded temp+rename write at
// 0600 under a 0700 directory.
func WriteFileAtomic(path string, data []byte) error { return store.WriteFileAtomic(path, data) }
