// Package changes is the change history (docs/services.md, Change history
// and undo): one record per change made through the server, kept as plain
// files under <data-dir>/changes, with the data needed to undo it.
//
// Layout: <dir>/<id>.json holds the Entry (redacted, mode 0600). An entry
// with undo data also has <dir>/<id>.before.json and <dir>/<id>.after.json:
// for a config change the exact config.json bytes before and after it, for
// a scene change the scene before and after it (scenes.Encode). Config
// copies hold secrets, so they are mode 0600 and never leave the server; the
// directory itself is 0700. Every file is written with fsutil's atomic write.
package changes

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/fsutil"
	"github.com/swiftj/homebridge-mcp/internal/hbconfig"
)

// Kind of a change.
type Kind string

// Kinds.
const (
	KindConfig      Kind = "config"        // config.json written (undoable)
	KindRestart     Kind = "restart"       // Homebridge restarted
	KindChildBridge Kind = "child_bridge"  // a child bridge restarted, stopped or started
	KindCache       Kind = "cache"         // cached accessories removed
	KindBackup      Kind = "backup"        // an instance backup created
	KindScene       Kind = "scene"         // a scene saved, replaced or deleted (undoable)
	KindPlugin      Kind = "plugin"        // a plugin installed, updated or uninstalled
	KindRestore     Kind = "restore"       // an instance backup restored
	KindHomebridge  Kind = "homebridge"    // Homebridge (or its apt package) updated or rolled back
	KindNode        Kind = "node"          // Node.js changed or rolled back
	KindRebuild     Kind = "rebuild"       // native modules rebuilt
	KindNotify      Kind = "notifications" // a notification channel or alert rule changed
)

// Entry is one change.
type Entry struct {
	// ID is assigned by Record: sortable by time, unique, [0-9a-z-] only,
	// such as "20261204-040029-k3f9" (the UTC time of the entry to the
	// second, then 4 random base36 characters).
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

// Undo is the data that reverses a change: for a config change the exact
// config.json bytes before and after it, for a scene change the encoded
// scene before and after it ("null" where there was none).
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
	// KeepDays AND at least KeepCount newer entries exist, so the newest
	// KeepCount entries are always kept ("30 days or 200 changes, whichever
	// is more"). Defaults 30 and 200.
	KeepDays  int
	KeepCount int
	// Now replaces time.Now in tests.
	Now func() time.Time
}

// Store is the change history in one directory. It is safe for concurrent
// use by many sessions of one process.
//
// The entries are indexed in memory when the Store is opened, and the index
// is kept up to date by Record, MarkUndone and pruning, so List and Get do
// not read the directory. The index holds each entry as the bytes written to
// its file, so every caller gets its own decoded copy and an entry reads the
// same before and after a restart.
type Store struct {
	dir  string
	opts Options

	mu    sync.Mutex
	index []indexed      // newest first, ordered by newer
	byID  map[string]int // id to position in index
}

// indexed is one entry in the in-memory index.
type indexed struct {
	id   string
	time time.Time
	tool string
	data []byte // the entry file's contents
}

// Defaults for Options.
const (
	defaultKeepDays  = 30
	defaultKeepCount = 200
)

// File modes.
const (
	dirMode  = 0o700
	fileMode = 0o600
)

// maxEntrySize bounds how much of one entry file is read. Entries carry at
// most 100 changes and a diff, far below this.
const maxEntrySize = 16 << 20

// idTimeLayout is the time part of an id, in UTC.
const idTimeLayout = "20060102-150405"

// idSuffixLen is the number of random base36 characters at the end of an id.
const idSuffixLen = 4

// idAttempts bounds the retries for an unused id.
const idAttempts = 100

const base36 = "0123456789abcdefghijklmnopqrstuvwxyz"

// idPattern matches the ids Record assigns, and nothing that could name a
// path outside the directory.
var idPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-z]{4}$`)

// validID reports whether id has the form Record assigns.
func validID(id string) bool {
	return idPattern.MatchString(id)
}

// Open opens (creating it with mode 0700 when missing) the change history
// in dir, which must be an absolute path. It refuses a dir that is a
// symlink or not a directory, and narrows an existing directory with a
// wider mode to 0700. Open prunes once; a pruning failure does not fail
// Open.
func Open(dir string, opts Options) (*Store, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("changes: directory %q is not an absolute path", dir)
	}
	dir = filepath.Clean(dir)
	if opts.KeepDays <= 0 {
		opts.KeepDays = defaultKeepDays
	}
	if opts.KeepCount <= 0 {
		opts.KeepCount = defaultKeepCount
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(dir), dirMode); err != nil {
			return nil, fmt.Errorf("changes: create parent directory: %w", err)
		}
		if err := os.Mkdir(dir, dirMode); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("changes: create directory: %w", err)
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return nil, fmt.Errorf("changes: %w", err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("changes: %s is a symbolic link", dir)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("changes: %s is not a directory", dir)
	}
	if fi.Mode().Perm() != dirMode {
		if err := os.Chmod(dir, dirMode); err != nil {
			return nil, fmt.Errorf("changes: set directory mode: %w", err)
		}
	}

	s := &Store{dir: dir, opts: opts, byID: map[string]int{}}
	if err := s.load(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	_ = s.pruneLocked() // best effort; the next Record tries again
	s.mu.Unlock()
	return s, nil
}

// load reads every entry file into the index. Files that cannot be read or
// parsed, or whose content does not match their name, are skipped.
func (s *Store) load() error {
	des, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("changes: read directory: %w", err)
	}
	for _, de := range des {
		id, ok := strings.CutSuffix(de.Name(), ".json")
		if !ok || !validID(id) || !de.Type().IsRegular() {
			continue
		}
		data, err := readFile(s.entryPath(id))
		if err != nil {
			continue
		}
		var e Entry
		if err := json.Unmarshal(data, &e); err != nil || e.ID != id || e.Time.IsZero() {
			continue
		}
		s.index = append(s.index, indexed{id: id, time: e.Time, tool: e.Tool, data: data})
	}
	s.sortLocked()
	return nil
}

// readFile reads a regular file of at most maxEntrySize bytes, refusing
// anything else (a symlink included).
func readFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxEntrySize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxEntrySize {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxEntrySize)
	}
	return data, nil
}

// newer orders entries newest first: by time, then by id for entries with
// the same time.
func newer(a, b indexed) int {
	if c := b.time.Compare(a.time); c != 0 {
		return c
	}
	return strings.Compare(b.id, a.id)
}

// sortLocked sorts the index and rebuilds byID.
func (s *Store) sortLocked() {
	slices.SortFunc(s.index, newer)
	clear(s.byID)
	for i, it := range s.index {
		s.byID[it.id] = i
	}
}

func (s *Store) entryPath(id string) string  { return filepath.Join(s.dir, id+".json") }
func (s *Store) beforePath(id string) string { return filepath.Join(s.dir, id+".before.json") }
func (s *Store) afterPath(id string) string  { return filepath.Join(s.dir, id+".after.json") }

// newIDLocked returns an unused id for an entry at t.
func (s *Store) newIDLocked(t time.Time) (string, error) {
	prefix := t.UTC().Format(idTimeLayout) + "-"
	for range idAttempts {
		var b strings.Builder
		b.WriteString(prefix)
		for range idSuffixLen {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(len(base36))))
			if err != nil {
				return "", fmt.Errorf("changes: random id: %w", err)
			}
			b.WriteByte(base36[n.Int64()])
		}
		id := b.String()
		if _, taken := s.byID[id]; taken {
			continue
		}
		// An unreadable entry, or another process using the same
		// directory, may hold it.
		if exists(s.entryPath(id)) || exists(s.beforePath(id)) || exists(s.afterPath(id)) {
			continue
		}
		return id, nil
	}
	return "", errors.New("changes: no unused id found")
}

// exists reports whether anything is at path.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// Record stores e, with undo data u when not nil, and returns it with ID
// and Time filled in. Any ID in e is replaced, and Time is converted to UTC.
// When Record assigns the time and it is not after the newest entry's (less
// than a second before it, as with a coarse clock), it is set 1ns after the
// newest, so List keeps the recording order.
// A nil u forces Undoable false. The undo files are written before the entry
// file, so an entry never points at missing undo files. Record prunes old
// entries afterwards; a pruning failure does not fail the record.
//
// The Entry returned is e as given, with ID, Time and Undoable set. List and
// Get return entries as decoded from their files, where the values in
// Changes and Details are plain encoding/json values (map[string]any, []any,
// float64 and so on) rather than hbconfig's value model.
func (s *Store) Record(e Entry, u *Undo) (Entry, error) {
	if u == nil {
		e.Undoable = false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if e.Time.IsZero() {
		e.Time = s.opts.Now()
		// Keep the recording order for entries made within the clock's
		// resolution: a time not after the newest entry's (by less than a
		// second, so a clock step back is not papered over) becomes 1ns
		// after it.
		if len(s.index) > 0 {
			newest := s.index[0].time
			if !e.Time.After(newest) && newest.Sub(e.Time) < time.Second {
				e.Time = newest.Add(time.Nanosecond)
			}
		}
	}
	e.Time = e.Time.UTC()

	id, err := s.newIDLocked(e.Time)
	if err != nil {
		return Entry{}, err
	}
	e.ID = id
	data, err := marshalEntry(e)
	if err != nil {
		return Entry{}, err
	}
	if u != nil {
		if err := fsutil.WriteFileAtomic(s.beforePath(id), u.Before, fileMode); err != nil {
			return Entry{}, fmt.Errorf("changes: %w", err)
		}
		if err := fsutil.WriteFileAtomic(s.afterPath(id), u.After, fileMode); err != nil {
			_ = os.Remove(s.beforePath(id))
			return Entry{}, fmt.Errorf("changes: %w", err)
		}
	}
	if err := fsutil.WriteFileAtomic(s.entryPath(id), data, fileMode); err != nil {
		if u != nil {
			_ = os.Remove(s.beforePath(id))
			_ = os.Remove(s.afterPath(id))
		}
		return Entry{}, fmt.Errorf("changes: %w", err)
	}
	s.index = append(s.index, indexed{id: id, time: e.Time, tool: e.Tool, data: data})
	s.sortLocked()
	_ = s.pruneLocked() // best effort
	return e, nil
}

// marshalEntry encodes an entry as written to its file.
func marshalEntry(e Entry) ([]byte, error) {
	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("changes: encode entry: %w", err)
	}
	return append(data, '\n'), nil
}

// decode returns the entry an index item holds.
func decode(it indexed) (Entry, error) {
	var e Entry
	if err := json.Unmarshal(it.data, &e); err != nil {
		return Entry{}, fmt.Errorf("changes: decode entry %s: %w", it.id, err)
	}
	return e, nil
}

// List returns the entries q selects, newest first, and how many match in
// total before Limit. Entry files that cannot be read or parsed are
// skipped.
func (s *Store) List(q Query) ([]Entry, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := []Entry{}
	total := 0
	for _, it := range s.index {
		if !q.Since.IsZero() && it.time.Before(q.Since) {
			break // the index is newest first, so nothing later matches
		}
		if q.Tool != "" && it.tool != q.Tool {
			continue
		}
		total++
		if q.Limit > 0 && len(out) >= q.Limit {
			continue
		}
		e, err := decode(it)
		if err != nil {
			total-- // cannot happen: the index holds only parsed entries
			continue
		}
		out = append(out, e)
	}
	return out, total, nil
}

// Get returns one entry, or ErrNotFound. ids not of the Record form are
// ErrNotFound without touching the disk.
func (s *Store) Get(id string) (Entry, error) {
	if !validID(id) {
		return Entry{}, ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.byID[id]
	if !ok {
		return Entry{}, ErrNotFound
	}
	return decode(s.index[i])
}

// UndoData returns the undo data of an entry, or ErrNotFound when the entry
// or its undo files are missing.
func (s *Store) UndoData(id string) (*Undo, error) {
	if !validID(id) {
		return nil, ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byID[id]; !ok {
		return nil, ErrNotFound
	}
	before, err := readFile(s.beforePath(id))
	if err != nil {
		return nil, notFound(err)
	}
	after, err := readFile(s.afterPath(id))
	if err != nil {
		return nil, notFound(err)
	}
	return &Undo{Before: before, After: after}, nil
}

// notFound maps a missing file to ErrNotFound.
func notFound(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return fmt.Errorf("changes: %w", err)
}

// MarkUndone records that the change undoneBy undid id, rewriting the entry
// file atomically. It fails with ErrNotFound for an unknown id, refuses an
// id that is already undone, and refuses an undoneBy that is not of the
// Record form.
func (s *Store) MarkUndone(id, undoneBy string) error {
	if !validID(id) {
		return ErrNotFound
	}
	if !validID(undoneBy) {
		return fmt.Errorf("changes: %q is not a change id", undoneBy)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.byID[id]
	if !ok {
		return ErrNotFound
	}
	e, err := decode(s.index[i])
	if err != nil {
		return err
	}
	if e.UndoneBy != "" {
		return fmt.Errorf("changes: change %s was already undone by %s", id, e.UndoneBy)
	}
	e.UndoneBy = undoneBy
	data, err := marshalEntry(e)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(s.entryPath(id), data, fileMode); err != nil {
		return fmt.Errorf("changes: %w", err)
	}
	s.index[i].data = data
	return nil
}

// pruneLocked removes the entries that are older than KeepDays and have more
// than KeepCount newer entries, with their undo files. It also removes undo
// files older than KeepDays that have no entry (left by a crash between
// writing them and the entry). An entry that cannot be removed stays in the
// index.
func (s *Store) pruneLocked() error {
	cutoff := s.opts.Now().Add(-time.Duration(s.opts.KeepDays) * 24 * time.Hour)
	var errs []error
	keep := make([]indexed, 0, len(s.index))
	for i, it := range s.index {
		if i < s.opts.KeepCount || !it.time.Before(cutoff) {
			keep = append(keep, it)
			continue
		}
		// The entry goes first: undo files without an entry are harmless
		// and removed later as orphans.
		if err := removeIfExists(s.entryPath(it.id)); err != nil {
			errs = append(errs, err)
			keep = append(keep, it)
			continue
		}
		errs = append(errs, removeIfExists(s.beforePath(it.id)), removeIfExists(s.afterPath(it.id)))
	}
	if len(keep) != len(s.index) {
		s.index = keep
		s.sortLocked()
	}
	errs = append(errs, s.removeOrphansLocked(cutoff))
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("changes: prune: %w", err)
	}
	return nil
}

// removeOrphansLocked removes undo files that have no entry file and whose
// id time is before cutoff. Newer orphans are left alone: another process
// using the same directory may be between writing undo files and the entry.
func (s *Store) removeOrphansLocked(cutoff time.Time) error {
	des, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, de := range des {
		name := de.Name()
		id, ok := strings.CutSuffix(name, ".before.json")
		if !ok {
			id, ok = strings.CutSuffix(name, ".after.json")
		}
		if !ok || !validID(id) {
			continue
		}
		if _, indexed := s.byID[id]; indexed || exists(s.entryPath(id)) {
			continue
		}
		t, err := time.Parse(idTimeLayout, id[:len(idTimeLayout)])
		if err != nil || !t.Before(cutoff) {
			continue
		}
		errs = append(errs, removeIfExists(filepath.Join(s.dir, name)))
	}
	return errors.Join(errs...)
}

// removeIfExists removes path, ignoring a missing file.
func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
