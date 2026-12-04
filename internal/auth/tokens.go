package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/fsutil"
)

// TokenPrefix starts every token the tokens file issues, so a leaked token is
// easy to recognise in logs, pastes and secret scanners.
const TokenPrefix = "hbmcp_"

// tokenBytes is how much randomness goes into a token.
const tokenBytes = 32

// tokensFileVersion is the format version written to and required in the
// tokens file.
const tokensFileVersion = 1

// maxTokensFileSize bounds how much of the tokens file is read. A real file
// with hundreds of entries is a few tens of kilobytes.
const maxTokensFileSize = 1 << 20

// maxTokenNameLen is the longest token name accepted.
const maxTokenNameLen = 64

// defaultCheckEvery is how often Authenticate looks at the tokens file for
// changes made by another process.
const defaultCheckEvery = time.Second

// TokenInfo describes one token in the tokens file. It never holds the token
// or its hash.
type TokenInfo struct {
	Name    string
	Scope   Scope
	Created time.Time
}

// tokensFile is the JSON layout of the tokens file.
type tokensFile struct {
	Version int          `json:"version"`
	Tokens  []tokenEntry `json:"tokens"`
}

// tokenEntry is one token as stored on disk.
type tokenEntry struct {
	Name    string    `json:"name"`
	Scope   string    `json:"scope"`
	SHA256  string    `json:"sha256"`
	Created time.Time `json:"created"`
}

// token is one loaded entry.
type token struct {
	name    string
	scope   Scope
	hash    [sha256.Size]byte
	created time.Time
}

// fileStamp identifies one version of the tokens file on disk.
type fileStamp struct {
	exists bool
	info   fs.FileInfo
}

// same reports whether s and o describe the same, unchanged file. An atomic
// replace gives the file a new identity, so a rewrite is noticed even when
// the size and modification time happen to match.
func (s fileStamp) same(o fileStamp) bool {
	if s.exists != o.exists {
		return false
	}
	if !s.exists {
		return true
	}
	return os.SameFile(s.info, o.info) &&
		s.info.Size() == o.info.Size() &&
		s.info.ModTime().Equal(o.info.ModTime()) &&
		s.info.Mode() == o.info.Mode()
}

// Store is the tokens file: named tokens, each with a scope, kept as SHA-256
// hashes. It is an Authenticator and is safe for concurrent use.
//
// The file is the source of truth. Changes made by another process, such as
// "homebridge-mcp token revoke", take effect in a running server without a
// restart: Authenticate looks at the file at most once a second and reloads
// it when it has changed.
//
// If a reload fails (the file was made group- or world-accessible, or holds
// invalid JSON or entries), the store fails closed: it accepts no token from
// the file until a later reload succeeds, and Err reports why. Keeping the
// previous tokens instead could keep a revoked token working. A missing file
// is not an error; it is an empty store, so deleting the file revokes every
// token in it.
//
// Two processes adding or revoking tokens at the same moment can overwrite
// each other's change; each change is written atomically, so the file is
// never corrupted.
type Store struct {
	path       string
	checkEvery time.Duration
	now        func() time.Time

	mu        sync.Mutex
	tokens    []token
	stamp     fileStamp
	lastCheck time.Time
	err       error // the last reload error, or nil
}

// OpenStore loads the tokens file at path. A missing file gives an empty
// store; the file is created by the first Add. OpenStore refuses a file that
// other users can read or write, a file that is not valid, and a path that is
// not a regular file.
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, checkEvery: defaultCheckEvery, now: time.Now}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

// Path returns the tokens file's path.
func (s *Store) Path() string { return s.path }

// Err returns the error from the latest reload, or nil if it succeeded.
// While Err is not nil the store accepts no tokens.
func (s *Store) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Authenticate returns the principal for token if it is in the tokens file.
//
// The token is hashed once and its hash compared, in constant time, with the
// hash of every entry, without stopping at a match, so the time taken does
// not reveal whether or which entry matched. An empty token matches nothing.
func (s *Store) Authenticate(tok string) (Principal, bool) {
	h := sha256.Sum256([]byte(tok))

	s.mu.Lock()
	defer s.mu.Unlock()
	s.maybeReloadLocked()

	found := -1
	for i := range s.tokens {
		eq := subtle.ConstantTimeCompare(h[:], s.tokens[i].hash[:])
		// Take the first match without branching on it.
		first := eq & subtle.ConstantTimeEq(int32(found), -1)
		found = subtle.ConstantTimeSelect(first, i, found)
	}
	if found < 0 || tok == "" {
		return Principal{}, false
	}
	t := s.tokens[found]
	return Principal{Name: t.name, Scope: t.scope}, true
}

// List returns every token's name, scope and creation time, sorted by name.
// It reloads the file first, so it reflects changes made by other processes;
// if that reload fails it returns nothing (see Err).
func (s *Store) List() []TokenInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadIfChangedLocked() // a failure empties the store and sets s.err
	out := make([]TokenInfo, 0, len(s.tokens))
	for _, t := range s.tokens {
		out = append(out, TokenInfo{Name: t.name, Scope: t.scope, Created: t.created})
	}
	slices.SortFunc(out, func(a, b TokenInfo) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Add creates a token called name with scope and saves the tokens file. It
// returns the token, which is shown to the user once and never stored; only
// its hash is saved. Add fails if name is not a valid token name, is already
// in use, or scope is not valid.
//
// Tokens are TokenPrefix followed by 32 random bytes from crypto/rand,
// base64url-encoded without padding.
func (s *Store) Add(name string, scope Scope) (string, error) {
	if err := ValidateTokenName(name); err != nil {
		return "", err
	}
	if !scope.Valid() {
		return "", fmt.Errorf("invalid scope %v: use read, control or admin", scope)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadIfChangedLocked(); err != nil {
		return "", err
	}
	for _, t := range s.tokens {
		if t.name == name {
			return "", fmt.Errorf("a token named %q already exists: revoke it first or choose another name", name)
		}
	}

	tok, err := newToken()
	if err != nil {
		return "", err
	}
	next := slices.Clone(s.tokens)
	next = append(next, token{
		name:    name,
		scope:   scope,
		hash:    sha256.Sum256([]byte(tok)),
		created: s.now().UTC().Truncate(time.Second),
	})
	if err := s.saveLocked(next); err != nil {
		return "", err
	}
	return tok, nil
}

// Revoke removes the token called name and saves the tokens file. It fails
// if there is no such token.
func (s *Store) Revoke(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadIfChangedLocked(); err != nil {
		return err
	}
	i := slices.IndexFunc(s.tokens, func(t token) bool { return t.name == name })
	if i < 0 {
		return fmt.Errorf("no token named %q", name)
	}
	next := slices.Delete(slices.Clone(s.tokens), i, i+1)
	return s.saveLocked(next)
}

// ValidateTokenName reports whether name can name a token: 1 to 64
// characters, each a letter, digit, '.', '_' or '-'.
func ValidateTokenName(name string) error {
	if name == "" {
		return errors.New("token name is empty")
	}
	if len(name) > maxTokenNameLen {
		return fmt.Errorf("token name is longer than %d characters", maxTokenNameLen)
	}
	for _, c := range []byte(name) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9',
			c == '.', c == '_', c == '-':
		default:
			return fmt.Errorf("token name %q has a character other than letters, digits, '.', '_' and '-'", name)
		}
	}
	return nil
}

// newToken returns a fresh random token.
func newToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return TokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// maybeReloadLocked reloads the file if it has changed, but looks at it at
// most once per checkEvery. Errors are kept in s.err.
func (s *Store) maybeReloadLocked() {
	now := s.now()
	if d := now.Sub(s.lastCheck); !s.lastCheck.IsZero() && d >= 0 && d < s.checkEvery {
		return
	}
	s.lastCheck = now
	_ = s.reloadIfChangedLocked()
}

// reloadIfChangedLocked reloads the file unless it is unchanged since the
// last successful load. After a failed load it always tries again.
func (s *Store) reloadIfChangedLocked() error {
	if s.err == nil {
		st, err := statTokensFile(s.path)
		if err == nil && st.same(s.stamp) {
			return nil
		}
	}
	return s.reloadLocked()
}

// reloadLocked reads and validates the file. On failure the store is
// emptied, so it fails closed, and the error is kept in s.err.
func (s *Store) reloadLocked() error {
	tokens, st, err := loadTokensFile(s.path)
	if err != nil {
		s.tokens, s.stamp, s.err = nil, fileStamp{}, err
		return err
	}
	s.tokens, s.stamp, s.err = tokens, st, nil
	return nil
}

// saveLocked writes tokens to the file with mode 0600 and makes them the
// store's tokens.
func (s *Store) saveLocked(tokens []token) error {
	f := tokensFile{Version: tokensFileVersion, Tokens: make([]tokenEntry, 0, len(tokens))}
	for _, t := range tokens {
		f.Tokens = append(f.Tokens, tokenEntry{
			Name:    t.name,
			Scope:   t.scope.String(),
			SHA256:  hex.EncodeToString(t.hash[:]),
			Created: t.created,
		})
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("encode tokens file: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create directory for tokens file: %w", err)
	}
	if err := fsutil.WriteFileAtomic(s.path, data, 0o600); err != nil {
		return fmt.Errorf("save tokens file: %w", err)
	}
	st, err := statTokensFile(s.path)
	if err != nil {
		return fmt.Errorf("save tokens file: %w", err)
	}
	s.tokens, s.stamp, s.err = tokens, st, nil
	return nil
}

// statTokensFile returns the stamp of the file at path. A missing file is a
// stamp with exists false, not an error.
func statTokensFile(path string) (fileStamp, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fileStamp{}, nil
	}
	if err != nil {
		return fileStamp{}, fmt.Errorf("tokens file: %w", err)
	}
	return fileStamp{exists: true, info: fi}, nil
}

// loadTokensFile reads, checks and parses the tokens file. A missing file
// gives no tokens and no error.
func loadTokensFile(path string) ([]token, fileStamp, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fileStamp{}, nil
	}
	if err != nil {
		return nil, fileStamp{}, fmt.Errorf("open tokens file: %w", err)
	}
	defer func() { _ = f.Close() }()

	// Check the file that was opened, not the path, so it cannot be swapped
	// between the check and the read.
	fi, err := f.Stat()
	if err != nil {
		return nil, fileStamp{}, fmt.Errorf("tokens file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fileStamp{}, fmt.Errorf("tokens file %s is not a regular file", path)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return nil, fileStamp{}, fmt.Errorf("tokens file %s can be read or written by other users (mode %04o); restrict it with: chmod 600 %s", path, perm, path)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxTokensFileSize+1))
	if err != nil {
		return nil, fileStamp{}, fmt.Errorf("read tokens file: %w", err)
	}
	if len(data) > maxTokensFileSize {
		return nil, fileStamp{}, fmt.Errorf("tokens file %s is larger than %d bytes", path, maxTokensFileSize)
	}
	tokens, err := parseTokensFile(data)
	if err != nil {
		return nil, fileStamp{}, fmt.Errorf("tokens file %s: %w", path, err)
	}
	return tokens, fileStamp{exists: true, info: fi}, nil
}

// parseTokensFile decodes and validates the tokens file's contents.
func parseTokensFile(data []byte) ([]token, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f tokensFile
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid JSON: unexpected data after the top-level object")
	}
	if f.Version != tokensFileVersion {
		return nil, fmt.Errorf("unsupported version %d (want %d)", f.Version, tokensFileVersion)
	}

	tokens := make([]token, 0, len(f.Tokens))
	names := make(map[string]bool, len(f.Tokens))
	hashes := make(map[[sha256.Size]byte]string, len(f.Tokens))
	for i, e := range f.Tokens {
		if err := ValidateTokenName(e.Name); err != nil {
			return nil, fmt.Errorf("entry %d: %w", i+1, err)
		}
		if names[e.Name] {
			return nil, fmt.Errorf("entry %d: name %q is used more than once", i+1, e.Name)
		}
		names[e.Name] = true
		scope, err := ParseScope(e.Scope)
		if err != nil {
			return nil, fmt.Errorf("entry %q: %w", e.Name, err)
		}
		hash, err := parseHash(e.SHA256)
		if err != nil {
			return nil, fmt.Errorf("entry %q: %w", e.Name, err)
		}
		if other, dup := hashes[hash]; dup {
			return nil, fmt.Errorf("entry %q: same hash as entry %q", e.Name, other)
		}
		hashes[hash] = e.Name
		tokens = append(tokens, token{name: e.Name, scope: scope, hash: hash, created: e.Created})
	}
	return tokens, nil
}

// parseHash decodes a SHA-256 hash written as 64 hex digits.
func parseHash(s string) ([sha256.Size]byte, error) {
	var h [sha256.Size]byte
	if len(s) != hex.EncodedLen(sha256.Size) {
		return h, fmt.Errorf("sha256 must be %d hex digits", hex.EncodedLen(sha256.Size))
	}
	if _, err := hex.Decode(h[:], []byte(s)); err != nil {
		return h, errors.New("sha256 is not valid hex")
	}
	return h, nil
}
