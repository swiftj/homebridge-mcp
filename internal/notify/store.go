package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/fsutil"
)

const (
	// maxFileSize bounds notifications.json.
	maxFileSize = 1 << 20
	// fileVersion is the version of the file format.
	fileVersion = 1
	// File modes.
	dirMode  = 0o700
	fileMode = 0o600
)

// storeFile is the layout notifications.json is written in.
type storeFile struct {
	Version  int                `json:"version"`
	Channels map[string]Channel `json:"channels"`
	Rules    map[string]Rule    `json:"rules"`
}

// readFile is the layout notifications.json is read in: rules stay raw so
// each can be decoded over its default.
type readFile struct {
	Version  *int                       `json:"version"`
	Channels map[string]Channel         `json:"channels"`
	Rules    map[string]json.RawMessage `json:"rules"`
}

func openStore(path string) (*Store, error) {
	path = filepath.Clean(path)
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return nil, fmt.Errorf("notify: create directory: %w", err)
	}
	s := &Store{path: path, now: time.Now, channels: map[string]Channel{}, rules: map[string]Rule{}}
	data, err := readStoreFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("notify: %w", err)
	}
	if err := s.parse(data); err != nil {
		return nil, fmt.Errorf("notify: %w (in %s)", err, path)
	}
	return s, nil
}

// readStoreFile reads the store file: a regular file (not a symbolic link)
// of at most maxFileSize bytes. A mode wider than fileMode is narrowed.
func readStoreFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symbolic link", path)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Size() > maxFileSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxFileSize)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxFileSize)
	}
	if fi.Mode().Perm()&^fileMode != 0 {
		if err := f.Chmod(fileMode); err != nil {
			return nil, fmt.Errorf("set mode of %s: %w", path, err)
		}
	}
	return data, nil
}

// parse fills s from the file's contents. Errors never echo a setting
// value.
func (s *Store) parse(data []byte) error {
	var f readFile
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("damaged file: %w", err)
	}
	if f.Version == nil || *f.Version != fileVersion {
		v := 0
		if f.Version != nil {
			v = *f.Version
		}
		return fmt.Errorf("unknown file version %d", v)
	}
	for key, c := range f.Channels {
		if c.Type != key {
			return fmt.Errorf("stored channel %s has type %s", quoteKey(key), quoteKey(c.Type))
		}
		c = cloneChannel(c)
		if err := ValidateChannel(c); err != nil {
			return fmt.Errorf("stored channel: %w", err)
		}
		s.channels[key] = c
	}
	for key, raw := range f.Rules {
		r, ok := DefaultRule(key)
		if !ok {
			return fmt.Errorf("stored rule: unknown rule %s", quoteKey(key))
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("stored rule %s: %w", key, err)
		}
		if r.Name != key {
			return fmt.Errorf("stored rule %s has name %s", key, quoteKey(r.Name))
		}
		if err := ValidateRule(r); err != nil {
			return fmt.Errorf("stored rule: %w", err)
		}
		s.rules[key] = r
	}
	return nil
}

// commitLocked writes channels and rules to the file and, once written,
// makes them the store's. On error the store is unchanged. The maps must
// not be modified afterwards.
func (s *Store) commitLocked(channels map[string]Channel, rules map[string]Rule) error {
	f := storeFile{Version: fileVersion, Channels: channels, Rules: rules}
	if f.Channels == nil {
		f.Channels = map[string]Channel{}
	}
	if f.Rules == nil {
		f.Rules = map[string]Rule{}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("notify: encode: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(s.path), dirMode); err != nil {
		return fmt.Errorf("notify: create directory: %w", err)
	}
	if err := fsutil.WriteFileAtomic(s.path, data, fileMode); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	s.channels, s.rules = f.Channels, f.Rules
	return nil
}
