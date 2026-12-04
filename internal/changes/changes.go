// Package changes is the change history (docs/services.md, Change history
// and undo): one record per change made through the server, kept as plain
// files under <data-dir>/changes, with the data needed to undo it.
//
// Layout: <dir>/<id>.json holds the Entry (redacted, mode 0600). An entry
// with undo data also has <dir>/<id>.before.json and <dir>/<id>.after.json,
// the exact config.json bytes before and after the change. Those hold
// secrets, so they are mode 0600 and never leave the server; the directory
// itself is 0700. Every file is written with fsutil's atomic write.
package changes

import (
	"errors"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/hbconfig"
)

// Kind of a change.
type Kind string

// Kinds.
const (
	KindConfig      Kind = "config"       // config.json written (undoable)
	KindRestart     Kind = "restart"      // Homebridge restarted
	KindChildBridge Kind = "child_bridge" // a child bridge restarted, stopped or started
	KindCache       Kind = "cache"        // cached accessories removed
	KindBackup      Kind = "backup"       // an instance backup created
)

// Entry is one change.
type Entry struct {
	// ID is assigned by Record: sortable by time, unique, [0-9a-z-] only,
	// such as "20261204-040029-k3f9".
	ID   string    `json:"id"`
	Time time.Time `json:"time"` // assigned by Record when zero (UTC)
	Tool string    `json:"tool"`
	// By is the token name of the principal ("stdio" over stdio).
	By      string `json:"by"`
	Summary string `json:"summary"` // one line
	Kind    Kind   `json:"kind"`
	// Undoable is set by the caller; Record forces it false when no undo
	// data is given.
	Undoable bool `json:"undoable"`
	// UndoneBy is the id of the change that undid this one.
	UndoneBy string `json:"undoneBy,omitempty"`
	// Undoes is the id of the change this one undid.
	Undoes string `json:"undoes,omitempty"`
	// Changes and Diff describe a config change, redacted by the caller.
	// Changes is capped by the caller at 100 entries.
	Changes          []hbconfig.Change `json:"changes,omitempty"`
	ChangesTruncated bool              `json:"changesTruncated,omitempty"`
	Diff             string            `json:"diff,omitempty"`
	// ConfigBackupID is the Homebridge UI config backup taken before the
	// write, when known.
	ConfigBackupID string `json:"configBackupId,omitempty"`
	// Details holds tool-specific facts (a child bridge id, a cached
	// accessory uuid, a backup file name), redacted by the caller.
	Details map[string]any `json:"details,omitempty"`
	// JobID of the job that made the change, if any (roadmap phase 8).
	JobID string `json:"jobId,omitempty"`
}

// Undo is the data that reverses a config change: the exact config.json
// bytes before and after it.
type Undo struct {
	Before []byte
	After  []byte
}

// Query selects entries for List. Zero values select everything.
type Query struct {
	Limit int       // at most this many, newest first; 0: no limit
	Since time.Time // only entries at or after this time
	Tool  string    // only entries of this tool
}

// ErrNotFound is returned for an unknown or pruned id.
var ErrNotFound = errors.New("no change with this id")

// Options tune a Store. Zero values mean the documented defaults.
type Options struct {
	// KeepDays and KeepCount: an entry is pruned only when it is older than
	// KeepDays AND more than KeepCount newer entries exist ("30 days or 200
	// changes, whichever is more"). Defaults 30 and 200.
	KeepDays  int
	KeepCount int
	// Now replaces time.Now in tests.
	Now func() time.Time
}

// Store is the change history in one directory. It is safe for concurrent
// use by many sessions of one process.
type Store struct {
	dir  string
	opts Options
}

// Open opens (creating it with mode 0700 when missing) the change history
// in dir, which must be an absolute path. It refuses a dir that is a
// symlink or not a directory. Open prunes once.
func Open(dir string, opts Options) (*Store, error) {
	panic("changes.Open: not implemented")
}

// Record stores e, with undo data u when not nil, and returns it with ID
// and Time filled in. A nil u forces Undoable false. Record prunes old
// entries afterwards; a pruning failure does not fail the record.
func (s *Store) Record(e Entry, u *Undo) (Entry, error) {
	panic("changes.Store.Record: not implemented")
}

// List returns the entries q selects, newest first, and how many match in
// total before Limit. Entry files that cannot be read or parsed are
// skipped.
func (s *Store) List(q Query) ([]Entry, int, error) {
	panic("changes.Store.List: not implemented")
}

// Get returns one entry, or ErrNotFound. ids not of the Record form are
// ErrNotFound without touching the disk.
func (s *Store) Get(id string) (Entry, error) {
	panic("changes.Store.Get: not implemented")
}

// UndoData returns the undo data of an entry, or ErrNotFound when the entry
// or its undo files are missing.
func (s *Store) UndoData(id string) (*Undo, error) {
	panic("changes.Store.UndoData: not implemented")
}

// MarkUndone records that the change undoneBy undid id. It fails with
// ErrNotFound for an unknown id and refuses an id that is already undone.
func (s *Store) MarkUndone(id, undoneBy string) error {
	panic("changes.Store.MarkUndone: not implemented")
}
