// Package scenes is the scene store (docs/services.md, Scenes): named lists
// of characteristic writes kept by this server in one file,
// <data-dir>/scenes.json, and managed only through it.
//
// The file is {"version": 1, "scenes": [...]}, mode 0600, written with
// fsutil's atomic write after every change; its directory is created with
// mode 0700 when missing. The store keeps the scenes in memory and is safe
// for concurrent use by every session of one process. Run one server per
// data directory.
//
// The package is pure storage: it knows nothing of Homebridge. Capturing
// values, the security rules and running scenes are the tools' job
// (internal/mcpserver).
package scenes

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/swiftj/homebridge-mcp/internal/fsutil"
)

// Limits.
const (
	// MaxActions is the most actions one scene holds.
	MaxActions = 50
	// MaxScenes is the most scenes the store holds.
	MaxScenes = 200
	// MaxNameLen is the longest name, in characters, after trimming.
	MaxNameLen = 64
	// MaxStringValue is the longest string value, in bytes.
	MaxStringValue = 256
	// maxFileSize bounds how much of scenes.json is read.
	maxFileSize = 16 << 20

	// maxSlugLen is the longest id Slug produces; Save may add "-N".
	maxSlugLen = 48
	// maxKeyLen bounds uniqueId and characteristicType, in bytes.
	maxKeyLen = 256
	// maxSuffix is the largest "-N" Save adds.
	maxSuffix = 999
	// fileVersion is the version of the file format.
	fileVersion = 1
	// File modes.
	dirMode  = 0o700
	fileMode = 0o600
)

// TriggerManual is the trigger of a run started with run_scene.
const TriggerManual = "manual"

// Action is one characteristic write.
type Action struct {
	UniqueID           string `json:"uniqueId"`
	CharacteristicType string `json:"characteristicType"`
	// Value is a bool, a number or a string (at most MaxStringValue bytes);
	// never nil. Numbers are float64 after a round trip through the file;
	// the tools convert them again against the characteristic when the
	// scene runs.
	Value any `json:"value"`
}

// LastRun is the outcome of the newest run.
type LastRun struct {
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	Trigger string    `json:"trigger"`
}

// Scene is one saved scene.
type Scene struct {
	// ID is derived from the name by Slug and unique in the store; it does
	// not change when the scene is replaced under a name that differs only
	// in case.
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Actions []Action `json:"actions"`
	// Schedules is always empty (encoded as []): scheduling is left to
	// HomeKit automations.
	Schedules []any    `json:"schedules"`
	LastRun   *LastRun `json:"lastRun"`
}

// Errors.
var (
	// ErrNotFound is returned for an unknown scene.
	ErrNotFound = errors.New("no such scene")
	// ErrFull is returned by Save when the store holds MaxScenes scenes and
	// the name is new.
	ErrFull = errors.New("the scene store is full")
)

// Slug derives an id from a name: lower case, every run of characters
// other than a-z and 0-9 (after folding ASCII letters) becomes one "-",
// no "-" at either end, at most 48 characters (cut at a "-" boundary where
// possible, never ending in "-"). A name with nothing left gives "scene".
// Non-ASCII letters are dropped, not transliterated.
//
// A last part made only of digits reads as the "-N" suffix ValidID allows,
// so one that is not a valid suffix (such as "-1" or "-2024") is joined to
// the part before it: "Party 2024" gives "party2024".
func Slug(name string) string {
	var b strings.Builder
	dash := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if ('a' <= c && c <= 'z') || ('0' <= c && c <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteByte(c)
		} else {
			dash = true
		}
	}
	s := b.String()
	if len(s) > maxSlugLen {
		switch i := strings.LastIndexByte(s[:maxSlugLen], '-'); {
		case s[maxSlugLen] == '-':
			s = s[:maxSlugLen]
		case i > 0:
			s = s[:i]
		default:
			s = s[:maxSlugLen]
		}
	}
	for {
		i := strings.LastIndexByte(s, '-')
		if i < 0 || !allDigits(s[i+1:]) || validSuffix(s[i+1:]) {
			break
		}
		s = s[:i] + s[i+1:]
	}
	if s == "" {
		return "scene"
	}
	return s
}

// ValidID reports whether id has the form Slug produces, optionally with a
// "-N" suffix (N from 2 to 999) as Save adds to keep ids unique.
//
// A last part made only of digits is always read as such a suffix, so
// "movie-night-1" and "movie-night-1000" are refused.
func ValidID(id string) bool {
	if id == "" || id[0] == '-' || id[len(id)-1] == '-' || strings.Contains(id, "--") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if ('a' > c || c > 'z') && ('0' > c || c > '9') && c != '-' {
			return false
		}
	}
	if i := strings.LastIndexByte(id, '-'); i >= 0 && allDigits(id[i+1:]) {
		return validSuffix(id[i+1:]) && i <= maxSlugLen
	}
	return len(id) <= maxSlugLen
}

// allDigits reports whether s is a non-empty run of 0-9.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// validSuffix reports whether s (digits) is a suffix Save can add: 2 to
// maxSuffix, no leading zero.
func validSuffix(s string) bool {
	if s == "" || s[0] == '0' || len(s) > 3 {
		return false
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 2 && n <= maxSuffix
}

// CleanName trims name and checks it: 1 to MaxNameLen characters, valid
// UTF-8, no control characters. It returns the trimmed name.
func CleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("scenes: the name is empty")
	}
	if !utf8.ValidString(name) {
		return "", errors.New("scenes: the name is not valid UTF-8")
	}
	if n := utf8.RuneCountInString(name); n > MaxNameLen {
		return "", fmt.Errorf("scenes: the name is %d characters, more than %d", n, MaxNameLen)
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", errors.New("scenes: the name contains control characters")
	}
	return name, nil
}

// ValidateActions checks a list of actions: 1 to MaxActions of them, each
// with a non-empty uniqueId and characteristicType (at most 256 bytes
// each, no control characters), and a value that is a bool, a number
// (float64, int, int64 or json.Number; NaN and infinities refused) or a
// string of at most MaxStringValue bytes. The same uniqueId and
// characteristicType (ignoring case) twice is refused.
func ValidateActions(actions []Action) error {
	_, err := cleanActions(actions)
	return err
}

// cleanActions checks actions as ValidateActions does and returns a copy
// with every value normalised (numbers as float64).
func cleanActions(actions []Action) ([]Action, error) {
	if len(actions) == 0 {
		return nil, errors.New("scenes: a scene needs at least one action")
	}
	if len(actions) > MaxActions {
		return nil, fmt.Errorf("scenes: %d actions, more than %d", len(actions), MaxActions)
	}
	out := make([]Action, len(actions))
	seen := make(map[string]int, len(actions))
	for i, a := range actions {
		if err := checkKey("uniqueId", a.UniqueID); err != nil {
			return nil, fmt.Errorf("scenes: action %d: %w", i+1, err)
		}
		if err := checkKey("characteristicType", a.CharacteristicType); err != nil {
			return nil, fmt.Errorf("scenes: action %d: %w", i+1, err)
		}
		v, err := normValue(a.Value)
		if err != nil {
			return nil, fmt.Errorf("scenes: action %d (%s %s): %w", i+1, a.UniqueID, a.CharacteristicType, err)
		}
		key := strings.ToLower(a.UniqueID) + "\x00" + strings.ToLower(a.CharacteristicType)
		if j, dup := seen[key]; dup {
			return nil, fmt.Errorf("scenes: actions %d and %d both write %s of %s", j+1, i+1, a.CharacteristicType, a.UniqueID)
		}
		seen[key] = i
		out[i] = Action{UniqueID: a.UniqueID, CharacteristicType: a.CharacteristicType, Value: v}
	}
	return out, nil
}

// checkKey checks a uniqueId or characteristicType.
func checkKey(field, s string) error {
	switch {
	case s == "":
		return fmt.Errorf("%s is empty", field)
	case len(s) > maxKeyLen:
		return fmt.Errorf("%s is %d bytes, more than %d", field, len(s), maxKeyLen)
	case !utf8.ValidString(s):
		return fmt.Errorf("%s is not valid UTF-8", field)
	case strings.IndexFunc(s, unicode.IsControl) >= 0:
		return fmt.Errorf("%s contains control characters", field)
	}
	return nil
}

// normValue checks an action value and returns it as stored: a bool, a
// string (valid UTF-8, so it survives the file unchanged) or a finite
// float64. Every integer kind and float32 are accepted besides the types
// ValidateActions names.
func normValue(v any) (any, error) {
	var f float64
	switch x := v.(type) {
	case nil:
		return nil, errors.New("the value is missing")
	case bool:
		return x, nil
	case string:
		if len(x) > MaxStringValue {
			return nil, fmt.Errorf("the value is %d bytes, more than %d", len(x), MaxStringValue)
		}
		if !utf8.ValidString(x) {
			return nil, errors.New("the value is not valid UTF-8")
		}
		return x, nil
	case float64:
		f = x
	case float32:
		f = float64(x)
	case int:
		f = float64(x)
	case int8:
		f = float64(x)
	case int16:
		f = float64(x)
	case int32:
		f = float64(x)
	case int64:
		f = float64(x)
	case uint:
		f = float64(x)
	case uint8:
		f = float64(x)
	case uint16:
		f = float64(x)
	case uint32:
		f = float64(x)
	case uint64:
		f = float64(x)
	case json.Number:
		var err error
		if f, err = strconv.ParseFloat(string(x), 64); err != nil {
			return nil, fmt.Errorf("the value %q is not a number", string(x))
		}
	default:
		return nil, fmt.Errorf("the value is a %T, not a bool, number or string", v)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, errors.New("the value is not a finite number")
	}
	return f, nil
}

// Same reports whether a and b are the same scene ignoring LastRun: both
// nil, or equal id, name and actions (values compared as JSON). It is how
// undo tells whether a scene changed since a change was recorded.
func Same(a, b *Scene) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.ID != b.ID || a.Name != b.Name || len(a.Actions) != len(b.Actions) {
		return false
	}
	for i := range a.Actions {
		x, y := a.Actions[i], b.Actions[i]
		if x.UniqueID != y.UniqueID || x.CharacteristicType != y.CharacteristicType {
			return false
		}
		vx, vy := valueJSON(x.Value), valueJSON(y.Value)
		if vx == nil || vy == nil || !bytes.Equal(vx, vy) {
			return false
		}
	}
	return true
}

// valueJSON is v as JSON after normalisation, so 1, 1.0 and
// json.Number("1.0") compare equal; nil for a value that cannot be encoded.
func valueJSON(v any) []byte {
	if n, err := normValue(v); err == nil {
		v = n
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return data
}

// Encode returns sc as JSON for a change-history undo file, "null" for nil.
//
// Values are normalised as the store keeps them. A scene that cannot be
// encoded at all (a NaN value, say, which the store never holds) also gives
// "null".
func Encode(sc *Scene) []byte {
	if sc == nil {
		return []byte("null")
	}
	c := cloneScene(*sc)
	for i, a := range c.Actions {
		if v, err := normValue(a.Value); err == nil {
			c.Actions[i].Value = v
		}
	}
	data, err := json.Marshal(c)
	if err != nil {
		return []byte("null")
	}
	return data
}

// Decode parses what Encode wrote: nil for "null". The scene is checked as
// Put checks it.
func Decode(data []byte) (*Scene, error) {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil, nil
	}
	var sc Scene
	if err := json.Unmarshal(data, &sc); err != nil {
		return nil, fmt.Errorf("scenes: decode scene: %w", err)
	}
	clean, err := cleanScene(sc)
	if err != nil {
		return nil, err
	}
	return &clean, nil
}

// cleanScene checks a whole scene as Put does (all but the checks against
// the other scenes) and returns a copy as stored: normalised values, a
// UTC LastRun time and empty Schedules.
func cleanScene(sc Scene) (Scene, error) {
	if !ValidID(sc.ID) {
		return Scene{}, fmt.Errorf("scenes: invalid scene id %q", sc.ID)
	}
	name, err := CleanName(sc.Name)
	if err != nil {
		return Scene{}, fmt.Errorf("%w (scene %s)", err, sc.ID)
	}
	if name != sc.Name {
		return Scene{}, fmt.Errorf("scenes: scene %s: the name has surrounding spaces", sc.ID)
	}
	actions, err := cleanActions(sc.Actions)
	if err != nil {
		return Scene{}, fmt.Errorf("%w (scene %s)", err, sc.ID)
	}
	out := Scene{ID: sc.ID, Name: name, Actions: actions, Schedules: []any{}}
	if sc.LastRun != nil {
		lr := cleanRun(*sc.LastRun)
		out.LastRun = &lr
	}
	return out, nil
}

// cleanRun returns run with its time in UTC and without a monotonic
// reading, as it reads back from the file.
func cleanRun(run LastRun) LastRun {
	run.At = run.At.UTC().Round(0)
	return run
}

// cloneScene returns a copy of sc sharing nothing mutable with it.
// Values are scalars, so copying the actions slice is enough.
func cloneScene(sc Scene) Scene {
	sc.Actions = slices.Clone(sc.Actions)
	sc.Schedules = []any{}
	if sc.LastRun != nil {
		lr := *sc.LastRun
		sc.LastRun = &lr
	}
	return sc
}

// nameKey is the form names are compared and sorted in: case ignored.
func nameKey(name string) string {
	return strings.ToLower(name)
}

// Store is the scene store in one file.
type Store struct {
	path string

	// mu guards scenes. Mutations build a new slice, write it and only
	// then swap it in; the scenes in it are never modified in place.
	mu     sync.RWMutex
	scenes []Scene // sorted as List returns them
}

// Open opens the store at path, an absolute file path (normally
// <data-dir>/scenes.json). A missing file is an empty store (the file is
// written at the first change); the parent directory is created with mode
// 0700 when missing. Open refuses a path that is a symbolic link or not a
// regular file, a file larger than maxFileSize, a damaged file (bad JSON,
// an unknown version, an invalid scene or duplicate ids or names) rather
// than lose scenes, and narrows a wider file mode to 0600.
func Open(path string) (*Store, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("scenes: path %q is not an absolute path", path)
	}
	path = filepath.Clean(path)
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return nil, fmt.Errorf("scenes: create directory: %w", err)
	}
	s := &Store{path: path}
	data, err := readStoreFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scenes: %w", err)
	}
	scenes, err := parseFile(data)
	if err != nil {
		return nil, fmt.Errorf("%w (in %s)", err, path)
	}
	s.scenes = scenes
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

// storeFile is the layout of scenes.json.
type storeFile struct {
	Version int     `json:"version"`
	Scenes  []Scene `json:"scenes"`
}

// parseFile parses and checks the store file, returning the scenes sorted.
func parseFile(data []byte) ([]Scene, error) {
	var f storeFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("scenes: damaged file: %w", err)
	}
	if f.Version != fileVersion {
		return nil, fmt.Errorf("scenes: unknown file version %d", f.Version)
	}
	ids := make(map[string]bool, len(f.Scenes))
	names := make(map[string]string, len(f.Scenes))
	out := make([]Scene, 0, len(f.Scenes))
	for _, sc := range f.Scenes {
		clean, err := cleanScene(sc)
		if err != nil {
			return nil, err
		}
		if ids[clean.ID] {
			return nil, fmt.Errorf("scenes: duplicate scene id %q", clean.ID)
		}
		ids[clean.ID] = true
		key := nameKey(clean.Name)
		if other, dup := names[key]; dup {
			return nil, fmt.Errorf("scenes: scenes %s and %s have the same name", other, clean.ID)
		}
		names[key] = clean.ID
		out = append(out, clean)
	}
	sortScenes(out)
	return out, nil
}

// sortScenes sorts by name ignoring case, then by id.
func sortScenes(scenes []Scene) {
	slices.SortFunc(scenes, func(a, b Scene) int {
		if c := strings.Compare(nameKey(a.Name), nameKey(b.Name)); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// commitLocked sorts scenes, writes them to the file and, once written,
// makes them the store's scenes. On error the store is unchanged. scenes
// must not share its backing array with s.scenes.
func (s *Store) commitLocked(scenes []Scene) error {
	sortScenes(scenes)
	f := storeFile{Version: fileVersion, Scenes: make([]Scene, len(scenes))}
	for i, sc := range scenes {
		sc.Schedules = []any{}
		f.Scenes[i] = sc
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("scenes: encode: %w", err)
	}
	data = append(data, '\n')
	if err := fsutil.WriteFileAtomic(s.path, data, fileMode); err != nil {
		return fmt.Errorf("scenes: %w", err)
	}
	s.scenes = scenes
	return nil
}

// indexLocked returns the index of the scene with this id, or -1.
func (s *Store) indexLocked(id string) int {
	return slices.IndexFunc(s.scenes, func(sc Scene) bool { return sc.ID == id })
}

// List returns every scene, sorted by name ignoring case. Callers get
// copies.
func (s *Store) List() []Scene {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Scene, len(s.scenes))
	for i, sc := range s.scenes {
		out[i] = cloneScene(sc)
	}
	return out
}

// Find returns the scene whose id equals ref, or else whose name equals
// ref, both ignoring case and surrounding spaces.
func (s *Store) Find(ref string) (Scene, bool) {
	key := strings.ToLower(strings.TrimSpace(ref))
	if key == "" {
		return Scene{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sc := range s.scenes {
		if sc.ID == key {
			return cloneScene(sc), true
		}
	}
	for _, sc := range s.scenes {
		if nameKey(sc.Name) == key {
			return cloneScene(sc), true
		}
	}
	return Scene{}, false
}

// Get returns the scene with this id (exact match).
func (s *Store) Get(id string) (Scene, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if i := s.indexLocked(id); i >= 0 {
		return cloneScene(s.scenes[i]), true
	}
	return Scene{}, false
}

// Save stores a scene under name (cleaned with CleanName) with actions
// (checked with ValidateActions). A scene with the same name ignoring case
// is replaced: it keeps its id, takes the new name's spelling and actions,
// and its LastRun is cleared; previous is the scene it replaced. A new name
// gets Slug(name), with "-2", "-3" and so on added when another scene has
// that id; ErrFull when the store holds MaxScenes scenes. The file is
// written before Save returns; on a write error nothing changes.
func (s *Store) Save(name string, actions []Action) (saved Scene, previous *Scene, err error) {
	name, err = CleanName(name)
	if err != nil {
		return Scene{}, nil, err
	}
	acts, err := cleanActions(actions)
	if err != nil {
		return Scene{}, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.Clone(s.scenes)
	key := nameKey(name)
	sc := Scene{Name: name, Actions: acts, Schedules: []any{}}
	if i := slices.IndexFunc(next, func(x Scene) bool { return nameKey(x.Name) == key }); i >= 0 {
		prev := cloneScene(next[i])
		previous = &prev
		sc.ID = next[i].ID
		next[i] = sc
	} else {
		if len(next) >= MaxScenes {
			return Scene{}, nil, fmt.Errorf("scenes: %w (%d scenes)", ErrFull, MaxScenes)
		}
		if sc.ID, err = s.newIDLocked(Slug(name)); err != nil {
			return Scene{}, nil, err
		}
		next = append(next, sc)
	}
	if err := s.commitLocked(next); err != nil {
		return Scene{}, nil, err
	}
	return cloneScene(sc), previous, nil
}

// newIDLocked returns base, or base with the lowest free "-N" suffix.
func (s *Store) newIDLocked(base string) (string, error) {
	if s.indexLocked(base) < 0 {
		return base, nil
	}
	for n := 2; n <= maxSuffix; n++ {
		if id := base + "-" + strconv.Itoa(n); s.indexLocked(id) < 0 {
			return id, nil
		}
	}
	return "", fmt.Errorf("scenes: no free id for %q", base)
}

// Put stores sc exactly as given, LastRun included, under sc.ID, replacing
// a scene with that id or adding it. It is for undo. sc must be valid:
// ValidID(sc.ID), a clean name, valid actions, no other scene (another id)
// with the same name ignoring case, and room for it (ErrFull).
// Schedules is reset to empty.
func (s *Store) Put(sc Scene) error {
	clean, err := cleanScene(sc)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := nameKey(clean.Name)
	for _, x := range s.scenes {
		if x.ID != clean.ID && nameKey(x.Name) == key {
			return fmt.Errorf("scenes: scene %s already has the name %q", x.ID, x.Name)
		}
	}
	next := slices.Clone(s.scenes)
	if i := s.indexLocked(clean.ID); i >= 0 {
		next[i] = clean
	} else {
		if len(next) >= MaxScenes {
			return fmt.Errorf("scenes: %w (%d scenes)", ErrFull, MaxScenes)
		}
		next = append(next, clean)
	}
	return s.commitLocked(next)
}

// Delete removes the scene with this id and returns it, or ErrNotFound.
func (s *Store) Delete(id string) (Scene, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(id)
	if i < 0 {
		return Scene{}, fmt.Errorf("scenes: %w: %q", ErrNotFound, id)
	}
	old := cloneScene(s.scenes[i])
	next := slices.Delete(slices.Clone(s.scenes), i, i+1)
	if err := s.commitLocked(next); err != nil {
		return Scene{}, err
	}
	return old, nil
}

// SetLastRun records the outcome of a run of the scene with this id, or
// returns ErrNotFound when it is gone (deleted while running).
func (s *Store) SetLastRun(id string, run LastRun) error {
	run = cleanRun(run)
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(id)
	if i < 0 {
		return fmt.Errorf("scenes: %w: %q", ErrNotFound, id)
	}
	next := slices.Clone(s.scenes)
	next[i].LastRun = &run
	return s.commitLocked(next)
}
