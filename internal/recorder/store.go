package recorder

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"syscall"
	"time"
)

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
// leave a torn last line, which Scan skips (and the next Append ends with a
// newline first, so the torn line does not swallow the next record). Safe
// for concurrent use.
type Store struct {
	dir  string
	opts StoreOptions

	// mu serialises appends and pruning. Scans do not take it: they read
	// only complete lines and skip a partial last line.
	mu sync.Mutex
}

// Defaults and limits.
const (
	defaultDays = 7
	// maxLine is the longest line Append writes, without the newline.
	maxLine = 64 << 10
	// readBufSize is Scan's read buffer; a longer line is skipped.
	readBufSize = 128 << 10
	// File modes.
	storeDirMode  = 0o700
	storeFileMode = 0o600
	day           = 24 * time.Hour
	dayLayout     = "2006-01-02"
	dayExt        = ".jsonl"
)

// dayFilePattern matches day file names; anything else in the directory is
// ignored.
var dayFilePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}\.jsonl$`)

// OpenStore opens (creating it, mode 0700) the history in dir, which must
// be an absolute path and not a symlink.
func OpenStore(dir string, opts StoreOptions) (*Store, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("recorder: directory %q is not an absolute path", dir)
	}
	dir = filepath.Clean(dir)
	if opts.Days <= 0 {
		opts.Days = defaultDays
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(dir), storeDirMode); err != nil {
			return nil, fmt.Errorf("recorder: create parent directory: %w", err)
		}
		if err := os.Mkdir(dir, storeDirMode); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("recorder: create directory: %w", err)
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return nil, fmt.Errorf("recorder: %w", err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("recorder: %s is a symbolic link", dir)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("recorder: %s is not a directory", dir)
	}
	if fi.Mode().Perm() != storeDirMode {
		if err := os.Chmod(dir, storeDirMode); err != nil {
			return nil, fmt.Errorf("recorder: set directory mode: %w", err)
		}
	}
	return &Store{dir: dir, opts: opts}, nil
}

// dayName is the file name of the UTC day of t.
func dayName(t time.Time) string {
	return t.UTC().Format(dayLayout) + dayExt
}

// parseDayName returns the start of the day a file name stands for.
func parseDayName(name string) (time.Time, bool) {
	if !dayFilePattern.MatchString(name) {
		return time.Time{}, false
	}
	d, err := time.Parse(dayLayout, name[:len(dayLayout)])
	if err != nil {
		return time.Time{}, false
	}
	return d, true
}

// Append writes records to the day files of their (UTC) times. Records
// with a zero Time get Now. Lines longer than 64 KiB are refused: the
// other records are still written and an error names the refused ones.
func (s *Store) Append(recs ...Record) error {
	if len(recs) == 0 {
		return nil
	}
	var (
		order   []string // day file names in order of first appearance
		batches = map[string]*bytes.Buffer{}
		errs    []error
	)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now()
	for i, r := range recs {
		if r.Time.IsZero() {
			r.Time = now
		}
		r.Time = r.Time.UTC()
		line, err := json.Marshal(r)
		if err != nil {
			errs = append(errs, fmt.Errorf("recorder: record %d: %w", i, err))
			continue
		}
		if len(line) > maxLine {
			errs = append(errs, fmt.Errorf("recorder: record %d (%s %s) is %d bytes, more than %d", i, r.Kind, r.ID, len(line), maxLine))
			continue
		}
		name := dayName(r.Time)
		b, ok := batches[name]
		if !ok {
			b = &bytes.Buffer{}
			batches[name] = b
			order = append(order, name)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	for _, name := range order {
		if err := s.appendFile(name, batches[name].Bytes()); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// appendFile appends data, complete lines, to the day file name. If the
// file ends in a torn line, a newline goes first.
func (s *Store) appendFile(name string, data []byte) error {
	f, err := os.OpenFile(filepath.Join(s.dir, name),
		os.O_RDWR|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, storeFileMode)
	if err != nil {
		return fmt.Errorf("recorder: open %s: %w", name, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("recorder: stat %s: %w", name, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("recorder: %s is not a regular file", name)
	}
	if fi.Mode().Perm() != storeFileMode {
		if err := f.Chmod(storeFileMode); err != nil {
			return fmt.Errorf("recorder: set mode of %s: %w", name, err)
		}
	}
	if size := fi.Size(); size > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, size-1); err == nil && last[0] != '\n' {
			data = append([]byte{'\n'}, data...)
		}
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("recorder: write %s: %w", name, err)
	}
	return nil
}

// dayFile is one day file in the directory.
type dayFile struct {
	name  string
	start time.Time
}

// dayFiles lists the day files, oldest first.
func (s *Store) dayFiles() ([]dayFile, error) {
	des, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("recorder: read directory: %w", err)
	}
	var out []dayFile
	for _, de := range des {
		start, ok := parseDayName(de.Name())
		if !ok || !de.Type().IsRegular() {
			continue
		}
		out = append(out, dayFile{name: de.Name(), start: start})
	}
	slices.SortFunc(out, func(a, b dayFile) int { return a.start.Compare(b.start) })
	return out, nil
}

// Scan implements Scanner. It reads only the day files the window touches,
// line by line (never a whole file into memory), skipping lines that do not
// parse or are longer than 128 KiB. Records within one file are assumed to
// be in time order, as Append writes them; a record that is out of order is
// still delivered, in file order.
func (s *Store) Scan(from, to time.Time, fn func(Record) bool) error {
	if !from.Before(to) {
		return nil
	}
	files, err := s.dayFiles()
	if err != nil {
		return err
	}
	for _, df := range files {
		if !df.start.Before(to) || !df.start.Add(day).After(from) {
			continue
		}
		more, err := s.scanFile(df.name, from, to, fn)
		if err != nil {
			return err
		}
		if !more {
			return nil
		}
	}
	return nil
}

// scanFile delivers the records of one day file in [from, to). It returns
// false when fn asked to stop.
func (s *Store) scanFile(name string, from, to time.Time, fn func(Record) bool) (bool, error) {
	f, err := os.OpenFile(filepath.Join(s.dir, name), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil // pruned meanwhile
	}
	if err != nil {
		return false, fmt.Errorf("recorder: open %s: %w", name, err)
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return true, nil
	}
	br := bufio.NewReaderSize(f, readBufSize)
	skipping := false // inside a line longer than the buffer
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			skipping = true
			continue
		}
		if skipping {
			// The end of the over-long line: drop it.
			skipping = false
			line = nil
		}
		if len(line) > 0 {
			var r Record
			if json.Unmarshal(line, &r) == nil && !r.Time.IsZero() &&
				!r.Time.Before(from) && r.Time.Before(to) {
				if !fn(r) {
					return false, nil
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return true, nil
			}
			return false, fmt.Errorf("recorder: read %s: %w", name, err)
		}
	}
}

// Prune deletes day files older than the retention period: those whose
// whole day ended more than Days days before now. Files with other names
// are left alone.
func (s *Store) Prune() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	files, err := s.dayFiles()
	if err != nil {
		return err
	}
	cutoff := s.opts.Now().Add(-time.Duration(s.opts.Days) * day)
	var errs []error
	for _, df := range files {
		if df.start.Add(day).After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, df.name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("recorder: prune %s: %w", df.name, err))
		}
	}
	return errors.Join(errs...)
}

// Days is the retention period in days.
func (s *Store) Days() int {
	return s.opts.Days
}
