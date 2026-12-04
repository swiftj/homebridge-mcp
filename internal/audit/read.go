package audit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// maxRotated bounds how many rotated files Read looks for.
const maxRotated = 100

// Filter selects audit entries. Zero fields match everything.
type Filter struct {
	// Since keeps entries at or after this time.
	Since time.Time
	// Tool keeps entries for this tool name (exact match).
	Tool string
	// Principal keeps entries made by this token name (exact match).
	Principal string
	// Limit is the most entries returned; zero or less means no limit.
	Limit int
}

func (f Filter) match(e Entry) bool {
	if !f.Since.IsZero() && e.Time.Before(f.Since) {
		return false
	}
	if f.Tool != "" && e.Tool != f.Tool {
		return false
	}
	if f.Principal != "" && e.Principal != f.Principal {
		return false
	}
	return true
}

// Read returns the audit entries that match filter, newest first, from the
// log at path and its rotated files (path.1, path.2, … until one is missing).
// Lines that are not valid entries are skipped. A missing log gives no
// entries and no error.
func Read(path string, filter Filter) ([]Entry, error) {
	var out []Entry
	for i := 0; i <= maxRotated; i++ {
		name := path
		if i > 0 {
			name = rotatedName(path, i)
		}
		entries, err := readFile(name)
		if errors.Is(err, os.ErrNotExist) {
			if i == 0 {
				continue // a fresh rotation may leave only rotated files
			}
			break
		}
		if err != nil {
			return out, err
		}
		for j := len(entries) - 1; j >= 0; j-- {
			if !filter.match(entries[j]) {
				continue
			}
			out = append(out, entries[j])
			if filter.Limit > 0 && len(out) >= filter.Limit {
				return out, nil
			}
		}
	}
	return out, nil
}

// readFile parses every valid entry in one file, oldest first.
func readFile(name string) ([]Entry, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var entries []Entry
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			var e Entry
			if json.Unmarshal(line, &e) == nil && e.Tool != "" && !e.Time.IsZero() {
				entries = append(entries, e)
			}
		}
		if errors.Is(err, io.EOF) {
			return entries, nil
		}
		if err != nil {
			return entries, fmt.Errorf("audit: read %s: %w", name, err)
		}
	}
}
