package recorder

import "time"

// StoreOptions tune a Store. Zero values mean the defaults.
type StoreOptions struct {
	// Days of history kept (-history-days); default 7. A day file is
	// deleted when its whole day is older than Days days.
	Days int
	// Now replaces time.Now in tests.
	Now func() time.Time
}

// Store is the history in one directory: one file per UTC day,
// YYYY-MM-DD.jsonl, one JSON Record per line, mode 0600, directory 0700.
// Appends are plain appends (O_APPEND), not atomic rewrites: a crash can
// leave a torn last line, which Scan skips. Safe for concurrent use.
type Store struct {
	dir  string
	opts StoreOptions
}

// OpenStore opens (creating it, mode 0700) the history in dir, which must
// be an absolute path and not a symlink.
func OpenStore(dir string, opts StoreOptions) (*Store, error) {
	panic("recorder.OpenStore: not implemented")
}

// Append writes records to the day files of their (UTC) times. Records
// with a zero Time get Now. Lines longer than 64 KiB are refused.
func (s *Store) Append(recs ...Record) error {
	panic("recorder.Store.Append: not implemented")
}

// Scan implements Scanner. It reads only the day files the window touches,
// line by line (never a whole file into memory), skipping lines that do not
// parse. Records within one file are assumed to be in time order, as Append
// writes them; a record that is out of order is still delivered.
func (s *Store) Scan(from, to time.Time, fn func(Record) bool) error {
	panic("recorder.Store.Scan: not implemented")
}

// Prune deletes day files older than the retention period.
func (s *Store) Prune() error {
	panic("recorder.Store.Prune: not implemented")
}

// Days is the retention period in days.
func (s *Store) Days() int {
	panic("recorder.Store.Days: not implemented")
}
