package skill

// state.go is skills.json: the operator's approvals, one name and one tree hash
// each, a jsonstore document under the villa data root. Load fails closed to no
// approvals, so a lost or corrupt file mounts nothing rather than everything.

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"

	"github.com/MatrixMagician/VillaStraylight/internal/jsonstore"
)

// schemaVersion is skills.json's own self-version, independent of every other
// store's. Bump only on an incompatible change to the document.
const schemaVersion = 1

// Approval is one approval: the skill's directory name and the hash of its tree
// at the moment the operator approved it.
type Approval struct {
	Name       string `json:"name"`
	SHA256     string `json:"sha256"`
	ApprovedAt string `json:"approved_at,omitempty"`
}

// State is the whole skills.json document, approvals sorted by name.
type State struct {
	SchemaVersion int        `json:"schema_version"`
	Skills        []Approval `json:"skills"`
}

// GetSchemaVersion and SetSchemaVersion let jsonstore stamp and check the version.
func (s *State) GetSchemaVersion() int  { return s.SchemaVersion }
func (s *State) SetSchemaVersion(v int) { s.SchemaVersion = v }

// Approve returns s with a recorded, replacing any earlier approval of the name.
func (s State) Approve(a Approval) State {
	out := State{SchemaVersion: s.SchemaVersion}
	for _, e := range s.Skills {
		if e.Name != a.Name {
			out.Skills = append(out.Skills, e)
		}
	}
	out.Skills = append(out.Skills, a)
	sort.Slice(out.Skills, func(i, j int) bool { return out.Skills[i].Name < out.Skills[j].Name })
	return out
}

// Revoke returns s without the approval of name, and that approval. ok is false
// when name has none, so the caller can refuse rather than report a removal that
// did not happen.
func (s State) Revoke(name string) (State, Approval, bool) {
	rec, ok := s.Get(name)
	if !ok {
		return s, Approval{}, false
	}
	out := State{SchemaVersion: s.SchemaVersion}
	for _, e := range s.Skills {
		if e.Name != name {
			out.Skills = append(out.Skills, e)
		}
	}
	return out, rec, true
}

// Get returns the approval recorded for name.
func (s State) Get(name string) (Approval, bool) {
	for _, e := range s.Skills {
		if e.Name == name {
			return e, true
		}
	}
	return Approval{}, false
}

var store = jsonstore.New[State, *State]("skill", "skills.json", schemaVersion)

// Deps is the byte-I/O seam skills.json is read and written through.
type Deps = jsonstore.Deps

// Load reads skills.json, failing closed to no approvals.
func Load(d Deps) (State, error) { return store.Load(d) }

// Save stamps the schema version and writes the whole document.
func Save(d Deps, s State) error { return store.Save(d, s) }

// Path is skills.json under the villa data root.
func Path() string { return store.Path() }

// WriteFileAtomic is the live WriteAll seam the cmd tier wires.
func WriteFileAtomic(path string, data []byte) error { return store.WriteFileAtomic(path, data) }

// Verdict is what a skill directory is against the approvals.
type Verdict string

// The verdicts.
const (
	// Approved is a directory whose tree hashes to the recorded value.
	Approved Verdict = "approved"
	// Changed is a directory approved earlier whose bytes are not the recorded ones.
	Changed Verdict = "changed"
	// Unapproved is a directory nobody approved.
	Unapproved Verdict = "unapproved"
	// Missing is an approval whose directory is gone.
	Missing Verdict = "missing"
	// Refused is a directory `villa skill approve` would refuse, by name or, when
	// nothing is approved under it, by content. It is not mounted and ls offers
	// no approval for it; Err is the reason.
	Refused Verdict = "refused"
	// Unreadable is a directory villa could not read, the typed-Unknown: it is
	// not mounted and not called changed.
	Unreadable Verdict = "unreadable"
)

// Status is one skill as ls and doctor report it.
type Status struct {
	Name    string
	Verdict Verdict
	// Err is the cause of an Unreadable or Refused verdict.
	Err string
}

// ListDeps is the host seam Statuses reads the skills directory through.
type ListDeps struct {
	// Names lists the skill directories, nil with no error when the skills
	// directory does not exist.
	Names func() ([]string, error)
	// Open returns one skill directory as a filesystem rooted at it, refusing a
	// symlinked or non-directory root.
	Open func(name string) (fs.FS, error)
}

// Statuses folds the skills directory against st, sorted by name. A listing
// error other than an absent directory is returned.
func Statuses(d ListDeps, st State) ([]Status, error) {
	names, err := d.Names()
	if err != nil {
		return nil, fmt.Errorf("list the skills directory: %w", err)
	}
	var out []Status
	for _, n := range names {
		s := Status{Name: n}
		rec, approved := st.Get(n)
		if err := ValidName(n); err != nil {
			s.Verdict, s.Err = Refused, err.Error()
			out = append(out, s)
			continue
		}
		fsys, err := d.Open(n)
		var tr Tree
		if err == nil && approved {
			tr, err = HashTree(fsys)
		} else if err == nil {
			// Never approved: ask approve's own question, so ls never offers a
			// command that would refuse. A permission error stays Unknown.
			tr, err = Check(n, fsys)
			if err != nil && !errors.Is(err, fs.ErrPermission) {
				s.Verdict, s.Err = Refused, err.Error()
				out = append(out, s)
				continue
			}
		}
		switch {
		case err != nil:
			s.Verdict, s.Err = Unreadable, err.Error()
		case !approved:
			s.Verdict = Unapproved
		case tr.SHA256 == rec.SHA256:
			s.Verdict = Approved
		default:
			s.Verdict = Changed
		}
		out = append(out, s)
	}
	for _, a := range st.Skills {
		if !slices.Contains(names, a.Name) {
			out = append(out, Status{Name: a.Name, Verdict: Missing})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
