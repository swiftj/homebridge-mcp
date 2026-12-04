package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/swiftj/homebridge-mcp/internal/hblog"
	"github.com/swiftj/homebridge-mcp/internal/redact"
)

const (
	// FileName is the audit log's name inside the data directory.
	FileName = "audit.jsonl"
	// DefaultMaxBytes is the size at which the log is rotated.
	DefaultMaxBytes = 5 << 20
	// DefaultKeep is how many rotated files are kept.
	DefaultKeep = 3
	// MaxErrorRunes is the longest error text stored, in characters,
	// including the truncation mark.
	MaxErrorRunes = 500
	// truncationMark ends an error text that was cut short.
	truncationMark = "…"
)

// Config configures a Logger.
type Config struct {
	// Path is the audit log file, normally <data-dir>/audit.jsonl.
	Path string
	// MaxBytes is the size the file may reach before it is rotated. Zero or
	// less means DefaultMaxBytes.
	MaxBytes int64
	// Keep is the number of rotated files kept (audit.jsonl.1 is the newest).
	// Zero or less means DefaultKeep.
	Keep int
	// Now returns the current time; nil means time.Now. Tests set it.
	Now func() time.Time
}

// Logger is the audit Sink that appends entries to a JSON lines file,
// redacting arguments and masking errors first. It is safe for concurrent
// use.
type Logger struct {
	path     string
	maxBytes int64
	keep     int
	now      func() time.Time

	mu   sync.Mutex
	f    *os.File
	size int64
}

var _ Sink = (*Logger)(nil)

// Open opens (creating if needed) the audit log described by cfg. The file is
// created with mode 0600, and an existing file is tightened to 0600; a
// missing parent directory is created with mode 0700.
func Open(cfg Config) (*Logger, error) {
	if cfg.Path == "" {
		return nil, errors.New("audit: no log path")
	}
	l := &Logger{path: cfg.Path, maxBytes: cfg.MaxBytes, keep: cfg.Keep, now: cfg.Now}
	if l.maxBytes <= 0 {
		l.maxBytes = DefaultMaxBytes
	}
	if l.keep <= 0 {
		l.keep = DefaultKeep
	}
	if l.now == nil {
		l.now = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o700); err != nil {
		return nil, fmt.Errorf("audit: create log directory: %w", err)
	}
	if err := l.openFile(); err != nil {
		return nil, err
	}
	return l, nil
}

// openFile opens l.path for appending and records its current size.
func (l *Logger) openFile() error {
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("audit: open log: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("audit: set log mode: %w", err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("audit: stat log: %w", err)
	}
	l.f, l.size = f, st.Size()
	return nil
}

// Path returns the file the logger writes to.
func (l *Logger) Path() string { return l.path }

// Record writes e as one JSON line. Args are redacted with redact.Args, Error
// is masked with hblog.MaskSecrets and cut to MaxErrorRunes characters, and a
// zero Time is set to now. Times are stored in UTC. The file is rotated first
// when the line would take it past the size limit. If rotation fails the entry
// is still written, and the rotation error is returned. The context is not
// used: an entry is written even for a call whose context was cancelled.
func (l *Logger) Record(_ context.Context, e Entry) error {
	if e.Time.IsZero() {
		e.Time = l.now()
	}
	e.Time = e.Time.UTC()
	e.Args = redact.Args(e.Args)
	e.Error = TruncateError(hblog.MaskSecrets(e.Error))
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("audit: encode entry: %w", err)
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return fmt.Errorf("audit: %w", os.ErrClosed)
	}
	var rotErr error
	if l.size > 0 && l.size+int64(len(line)) > l.maxBytes {
		rotErr = l.rotate()
		if l.f == nil {
			return rotErr
		}
	}
	n, err := l.f.Write(line)
	l.size += int64(n)
	if err != nil {
		return errors.Join(rotErr, fmt.Errorf("audit: write entry: %w", err))
	}
	return rotErr
}

// rotate shifts audit.jsonl.N to .N+1 (dropping the one past Keep), renames
// the current file to .1 and opens a new current file. It is called with
// l.mu held. When a rename fails, the current file is reopened so writing
// can continue; l.f is nil only when that reopen fails too.
func (l *Logger) rotate() error {
	var errs []error
	if err := l.f.Close(); err != nil {
		errs = append(errs, fmt.Errorf("audit: close log for rotation: %w", err))
	}
	l.f = nil
	if err := os.Remove(rotatedName(l.path, l.keep)); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, fmt.Errorf("audit: remove oldest log: %w", err))
	}
	for i := l.keep - 1; i >= 1; i-- {
		if err := os.Rename(rotatedName(l.path, i), rotatedName(l.path, i+1)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("audit: rotate log: %w", err))
		}
	}
	if err := os.Rename(l.path, rotatedName(l.path, 1)); err != nil {
		errs = append(errs, fmt.Errorf("audit: rotate log: %w", err))
	}
	if err := l.openFile(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// rotatedName is the name of the n-th rotated file: audit.jsonl.n.
func rotatedName(path string, n int) string {
	return path + "." + strconv.Itoa(n)
}

// Close closes the log file. Record fails after Close.
func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// Read returns the entries in this logger's files that match filter, newest
// first. It holds the logger's lock, so it never sees a rotation half done.
func (l *Logger) Read(filter Filter) ([]Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return Read(l.path, filter)
}

// TruncateError cuts s to at most MaxErrorRunes characters, ending a cut text
// with "…". It never splits a multi-byte character.
func TruncateError(s string) string {
	if utf8.RuneCountInString(s) <= MaxErrorRunes {
		return s
	}
	keep := MaxErrorRunes - utf8.RuneCountInString(truncationMark)
	i := 0
	for n := 0; n < keep; n++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i] + truncationMark
}
