package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock is a settable time source for the reload throttle.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func tokensPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "tokens.json")
}

func openStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	return s
}

// openStoreClock opens a store whose reload throttle runs on a fake clock.
func openStoreClock(t *testing.T, path string) (*Store, *fakeClock) {
	t.Helper()
	s := openStore(t, path)
	c := &fakeClock{t: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)}
	s.now = c.now
	return s, c
}

func hashHex(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

func writeFile(t *testing.T, path, data string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), perm); err != nil {
		t.Fatal(err)
	}
	// os.WriteFile leaves an existing file's mode alone.
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

func TestOpenStoreMissingFileIsEmpty(t *testing.T) {
	path := tokensPath(t)
	s := openStore(t, path)
	if got := s.List(); len(got) != 0 {
		t.Errorf("List = %v, want empty", got)
	}
	if _, ok := s.Authenticate("anything"); ok {
		t.Error("empty store accepted a token")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("OpenStore created the file: %v", err)
	}
}

func TestAddAndAuthenticate(t *testing.T) {
	path := tokensPath(t)
	s := openStore(t, path)
	tok, err := s.Add("laptop", ScopeControl)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	if !strings.HasPrefix(tok, TokenPrefix) {
		t.Errorf("token %q lacks prefix %q", tok, TokenPrefix)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(tok, TokenPrefix))
	if err != nil || len(raw) < 32 {
		t.Errorf("token body is not 32+ bytes of base64url: %v, %d bytes", err, len(raw))
	}

	tests := []struct {
		name   string
		token  string
		wantOK bool
	}{
		{name: "issued token", token: tok, wantOK: true},
		{name: "wrong token", token: TokenPrefix + "AAAA", wantOK: false},
		{name: "token minus last char", token: tok[:len(tok)-1], wantOK: false},
		{name: "empty token", token: "", wantOK: false},
		{name: "hash instead of token", token: hashHex(tok), wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ok := s.Authenticate(tt.token)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && (p != Principal{Name: "laptop", Scope: ScopeControl}) {
				t.Errorf("principal = %+v", p)
			}
		})
	}

	// Two tokens are never the same.
	tok2, err := s.Add("phone", ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	if tok2 == tok {
		t.Error("Add returned the same token twice")
	}
	if p, ok := s.Authenticate(tok2); !ok || p.Name != "phone" || p.Scope != ScopeRead {
		t.Errorf("second token: %+v, %v", p, ok)
	}
}

func TestEmptyTokenNeverMatches(t *testing.T) {
	// Even an entry holding the hash of the empty string must not match.
	path := tokensPath(t)
	writeFile(t, path, fmt.Sprintf(`{"version":1,"tokens":[{"name":"blank","scope":"admin","sha256":%q,"created":"2026-12-01T00:00:00Z"}]}`, hashHex("")), 0o600)
	s := openStore(t, path)
	if _, ok := s.Authenticate(""); ok {
		t.Error("empty token matched")
	}
}

func TestTokensFileFormat(t *testing.T) {
	path := tokensPath(t)
	s, clock := openStoreClock(t, path)
	tok, err := s.Add("laptop", ScopeAdmin)
	if err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %04o, want 0600", fi.Mode().Perm())
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), tok) || strings.Contains(string(data), strings.TrimPrefix(tok, TokenPrefix)) {
		t.Fatal("tokens file contains the token")
	}
	var f struct {
		Version int `json:"version"`
		Tokens  []struct {
			Name    string    `json:"name"`
			Scope   string    `json:"scope"`
			SHA256  string    `json:"sha256"`
			Created time.Time `json:"created"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if f.Version != 1 || len(f.Tokens) != 1 {
		t.Fatalf("file = %+v", f)
	}
	e := f.Tokens[0]
	if e.Name != "laptop" || e.Scope != "admin" || e.SHA256 != hashHex(tok) || !e.Created.Equal(clock.now()) {
		t.Errorf("entry = %+v", e)
	}
	assertNoTempFiles(t, filepath.Dir(path))
}

func TestAddErrors(t *testing.T) {
	path := tokensPath(t)
	s := openStore(t, path)
	if _, err := s.Add("taken", ScopeRead); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		tname   string
		scope   Scope
		wantErr string
	}{
		{name: "duplicate name", tname: "taken", scope: ScopeAdmin, wantErr: "already exists"},
		{name: "empty name", tname: "", scope: ScopeRead, wantErr: "empty"},
		{name: "space in name", tname: "my laptop", scope: ScopeRead, wantErr: "character"},
		{name: "slash in name", tname: "a/b", scope: ScopeRead, wantErr: "character"},
		{name: "non-ASCII name", tname: "café", scope: ScopeRead, wantErr: "character"},
		{name: "name too long", tname: strings.Repeat("a", 65), scope: ScopeRead, wantErr: "longer"},
		{name: "zero scope", tname: "new", scope: 0, wantErr: "invalid scope"},
		{name: "out of range scope", tname: "new", scope: ScopeAdmin + 1, wantErr: "invalid scope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tok, err := s.Add(tt.tname, tt.scope)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Add error = %v, want one containing %q", err, tt.wantErr)
			}
			if tok != "" {
				t.Errorf("Add returned a token with an error")
			}
		})
	}
	if got := s.List(); len(got) != 1 {
		t.Errorf("failed adds changed the store: %v", got)
	}
}

func TestValidateTokenName(t *testing.T) {
	tests := []struct {
		name string
		ok   bool
	}{
		{"a", true},
		{"laptop", true},
		{"Claude-Desktop_2.0", true},
		{strings.Repeat("x", 64), true},
		{"", false},
		{strings.Repeat("x", 65), false},
		{"has space", false},
		{"semi;colon", false},
		{"new\nline", false},
		{"ünïcode", false},
	}
	for _, tt := range tests {
		if err := ValidateTokenName(tt.name); (err == nil) != tt.ok {
			t.Errorf("ValidateTokenName(%q) = %v, want ok %v", tt.name, err, tt.ok)
		}
	}
}

func TestListSortedAndPersisted(t *testing.T) {
	path := tokensPath(t)
	s := openStore(t, path)
	for _, n := range []string{"zeta", "alpha", "Mid", "beta"} {
		if _, err := s.Add(n, ScopeRead); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"Mid", "alpha", "beta", "zeta"}
	check := func(s *Store) {
		t.Helper()
		got := s.List()
		if len(got) != len(want) {
			t.Fatalf("List = %v", got)
		}
		for i, ti := range got {
			if ti.Name != want[i] || ti.Scope != ScopeRead || ti.Created.IsZero() {
				t.Errorf("List[%d] = %+v, want name %q", i, ti, want[i])
			}
		}
	}
	check(s)
	check(openStore(t, path)) // a fresh process sees the same tokens
}

func TestRevoke(t *testing.T) {
	path := tokensPath(t)
	s := openStore(t, path)
	keep, err := s.Add("keep", ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := s.Add("gone", ScopeAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke("gone"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, ok := s.Authenticate(gone); ok {
		t.Error("revoked token still accepted")
	}
	if _, ok := s.Authenticate(keep); !ok {
		t.Error("other token no longer accepted")
	}
	if err := s.Revoke("gone"); err == nil || !strings.Contains(err.Error(), "no token named") {
		t.Errorf("second Revoke error = %v", err)
	}
	if err := s.Revoke("never"); err == nil {
		t.Error("Revoke of an unknown name succeeded")
	}
	if _, ok := openStore(t, path).Authenticate(gone); ok {
		t.Error("revoked token accepted after reopening")
	}
	assertNoTempFiles(t, filepath.Dir(path))
}

func TestAddCreatesDataDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "tokens.json")
	s := openStore(t, path)
	if _, err := s.Add("first", ScopeRead); err != nil {
		t.Fatalf("Add: %v", err)
	}
	fi, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("data directory mode = %04o, want 0700", fi.Mode().Perm())
	}
}

func TestOpenStoreRefusesLoosePermissions(t *testing.T) {
	valid := `{"version":1,"tokens":[]}`
	tests := []struct {
		perm os.FileMode
		ok   bool
	}{
		{0o600, true},
		{0o400, true},
		{0o644, false},
		{0o640, false},
		{0o604, false},
		{0o620, false},
		{0o602, false},
		{0o660, false},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%04o", tt.perm), func(t *testing.T) {
			path := tokensPath(t)
			writeFile(t, path, valid, tt.perm)
			_, err := OpenStore(path)
			if tt.ok {
				if err != nil {
					t.Fatalf("OpenStore: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("OpenStore accepted the file")
			}
			if !strings.Contains(err.Error(), "chmod 600 "+path) {
				t.Errorf("error %q does not say which chmod to run", err)
			}
		})
	}
}

func TestOpenStoreRefusesNonRegularFile(t *testing.T) {
	path := tokensPath(t)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(path); err == nil {
		t.Fatal("OpenStore accepted a directory")
	}
}

func TestOpenStoreRefusesInvalidFile(t *testing.T) {
	h1, h2 := hashHex("one"), hashHex("two")
	entry := func(name, scope, hash string) string {
		return fmt.Sprintf(`{"name":%q,"scope":%q,"sha256":%q,"created":"2026-12-01T00:00:00Z"}`, name, scope, hash)
	}
	file := func(entries ...string) string {
		return `{"version":1,"tokens":[` + strings.Join(entries, ",") + `]}`
	}
	tests := []struct {
		name    string
		data    string
		wantErr string
	}{
		{name: "not JSON", data: "nope", wantErr: "invalid JSON"},
		{name: "empty file", data: "", wantErr: "invalid JSON"},
		{name: "trailing data", data: file() + " {}", wantErr: "after the top-level"},
		{name: "unknown field", data: `{"version":1,"tokens":[],"extra":true}`, wantErr: "invalid JSON"},
		{name: "plain token field", data: `{"version":1,"tokens":[{"name":"a","scope":"read","sha256":"` + h1 + `","token":"x"}]}`, wantErr: "invalid JSON"},
		{name: "missing version", data: `{"tokens":[]}`, wantErr: "version"},
		{name: "future version", data: `{"version":2,"tokens":[]}`, wantErr: "version"},
		{name: "bad scope", data: file(entry("a", "superuser", h1)), wantErr: "unknown scope"},
		{name: "empty scope", data: file(entry("a", "", h1)), wantErr: "unknown scope"},
		{name: "bad name", data: file(entry("a b", "read", h1)), wantErr: "character"},
		{name: "empty name", data: file(entry("", "read", h1)), wantErr: "empty"},
		{name: "duplicate name", data: file(entry("a", "read", h1), entry("a", "admin", h2)), wantErr: "more than once"},
		{name: "duplicate hash", data: file(entry("a", "read", h1), entry("b", "admin", h1)), wantErr: "same hash"},
		{name: "short hash", data: file(entry("a", "read", h1[:63])), wantErr: "64 hex digits"},
		{name: "long hash", data: file(entry("a", "read", h1+"0")), wantErr: "64 hex digits"},
		{name: "non-hex hash", data: file(entry("a", "read", strings.Repeat("g", 64))), wantErr: "not valid hex"},
		{name: "missing hash", data: `{"version":1,"tokens":[{"name":"a","scope":"read"}]}`, wantErr: "64 hex digits"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := tokensPath(t)
			writeFile(t, path, tt.data, 0o600)
			_, err := OpenStore(path)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("OpenStore error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestOpenStoreAcceptsUppercaseHash(t *testing.T) {
	path := tokensPath(t)
	writeFile(t, path, fmt.Sprintf(`{"version":1,"tokens":[{"name":"a","scope":"read","sha256":%q,"created":"2026-12-01T00:00:00Z"}]}`, strings.ToUpper(hashHex("tok"))), 0o600)
	if _, ok := openStore(t, path).Authenticate("tok"); !ok {
		t.Error("token with an upper-case hash entry not accepted")
	}
}

func TestReloadAfterExternalChange(t *testing.T) {
	path := tokensPath(t)
	server, clock := openStoreClock(t, path)
	cli := openStore(t, path) // stands in for "homebridge-mcp token ..."

	tok, err := cli.Add("laptop", ScopeAdmin)
	if err != nil {
		t.Fatal(err)
	}
	// The first Authenticate looks at the file, so the new token is seen.
	if _, ok := server.Authenticate(tok); !ok {
		t.Fatal("server did not pick up a token added by another process")
	}

	if err := cli.Revoke("laptop"); err != nil {
		t.Fatal(err)
	}
	// Within the same second the server does not look again.
	if _, ok := server.Authenticate(tok); !ok {
		t.Fatal("server looked at the file again within the throttle interval")
	}
	clock.advance(time.Second)
	if _, ok := server.Authenticate(tok); ok {
		t.Fatal("revoked token still accepted after the throttle interval")
	}

	// A token added under the same name is a new token.
	tok2, err := cli.Add("laptop", ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	if p, ok := server.Authenticate(tok2); !ok || p.Scope != ScopeRead {
		t.Errorf("re-added token: %+v, %v", p, ok)
	}
	if _, ok := server.Authenticate(tok); ok {
		t.Error("old token accepted after re-adding the name")
	}

	// List and Add on the server see external changes without waiting.
	if _, err := cli.Add("phone", ScopeRead); err != nil {
		t.Fatal(err)
	}
	if got := server.List(); len(got) != 2 {
		t.Errorf("server List = %v, want 2 tokens", got)
	}
	if _, err := server.Add("phone", ScopeRead); err == nil {
		t.Error("server Add ignored a name added by another process")
	}
}

func TestReloadFailsClosed(t *testing.T) {
	path := tokensPath(t)
	s, clock := openStoreClock(t, path)
	tok, err := s.Add("laptop", ScopeAdmin)
	if err != nil {
		t.Fatal(err)
	}

	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	restore := func() { writeFile(t, path, string(good), 0o600) }

	tests := []struct {
		name  string
		spoil func()
	}{
		{name: "loose permissions", spoil: func() { mustChmod(t, path, 0o644) }},
		{name: "invalid contents", spoil: func() { writeFile(t, path, "garbage", 0o600) }},
		{name: "bad scope", spoil: func() {
			writeFile(t, path, strings.Replace(string(good), `"admin"`, `"root"`, 1), 0o600)
		}},
		{name: "replaced by a directory", spoil: func() {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.spoil()
			clock.advance(time.Second)
			if _, ok := s.Authenticate(tok); ok {
				t.Fatal("token accepted from a file that failed to load")
			}
			if s.Err() == nil {
				t.Error("Err is nil after a failed reload")
			}
			if got := s.List(); len(got) != 0 {
				t.Errorf("List after a failed reload = %v", got)
			}
			if _, err := s.Add("other", ScopeRead); err == nil {
				t.Error("Add wrote over a file that failed to load")
			}
			if err := s.Revoke("laptop"); err == nil {
				t.Error("Revoke wrote over a file that failed to load")
			}

			if fi, err := os.Stat(path); err == nil && fi.IsDir() {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			restore()
			clock.advance(time.Second)
			if _, ok := s.Authenticate(tok); !ok {
				t.Error("token not accepted after the file was fixed")
			}
			if err := s.Err(); err != nil {
				t.Errorf("Err after a good reload = %v", err)
			}
		})
	}
}

func TestDeletedFileRevokesAll(t *testing.T) {
	path := tokensPath(t)
	s, clock := openStoreClock(t, path)
	tok, err := s.Add("laptop", ScopeAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	if _, ok := s.Authenticate(tok); ok {
		t.Error("token accepted after the tokens file was deleted")
	}
	if err := s.Err(); err != nil {
		t.Errorf("a missing file is not an error, got %v", err)
	}
}

func TestStoreConcurrentUse(t *testing.T) {
	path := tokensPath(t)
	s := openStore(t, path)
	s.checkEvery = 0 // look at the file on every call
	tok, err := s.Add("steady", ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	cli := openStore(t, path)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				if _, ok := s.Authenticate(tok); !ok {
					t.Error("steady token rejected during concurrent changes")
					return
				}
			}
		})
	}
	wg.Go(func() {
		for i := range 20 {
			name := fmt.Sprintf("t%d", i)
			if _, err := s.Add(name, ScopeRead); err != nil {
				t.Error(err)
				return
			}
			if err := s.Revoke(name); err != nil {
				t.Error(err)
				return
			}
			_ = s.List()
		}
	})
	wg.Go(func() {
		for range 50 {
			_ = cli.List()
		}
	})
	wg.Wait()
	assertNoTempFiles(t, filepath.Dir(path))
}

func mustChmod(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

// assertNoTempFiles fails if dir holds anything but tokens.json.
func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "tokens.json" {
			t.Errorf("unexpected file %q left in %s", e.Name(), dir)
		}
	}
}
