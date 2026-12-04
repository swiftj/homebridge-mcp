package uitoken

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0"

var testNow = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// verify checks a token the way the Homebridge UI does, independently of
// Mint: HS256 over header.payload with the key's bytes, then the claims.
func verify(t *testing.T, token, key string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	var header map[string]any
	decodePart(t, parts[0], &header)
	if header["alg"] != "HS256" || header["typ"] != "JWT" || len(header) != 2 {
		t.Errorf("header = %v", header)
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("signature encoding: %v", err)
	}
	if !hmac.Equal(sig, mac.Sum(nil)) {
		t.Fatal("signature does not verify")
	}
	var claims map[string]any
	decodePart(t, parts[1], &claims)
	sum := sha256.Sum256([]byte(key))
	if claims["instanceId"] != hex.EncodeToString(sum[:]) {
		t.Errorf("instanceId = %v", claims["instanceId"])
	}
	return claims
}

func decodePart(t *testing.T, part string, v any) {
	t.Helper()
	if strings.ContainsAny(part, "+/=") {
		t.Errorf("part %q is not raw base64url", part)
	}
	data, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatal(err)
	}
}

func TestMint(t *testing.T) {
	tok, err := Mint(testKey, "homebridge-mcp", true, MaxTTL, testNow)
	if err != nil {
		t.Fatal(err)
	}
	c := verify(t, tok, testKey)
	if c["service"] != "homebridge-mcp" || c["admin"] != true {
		t.Errorf("claims = %v", c)
	}
	iat, exp := c["iat"].(float64), c["exp"].(float64)
	if int64(iat) != testNow.Unix() || exp-iat != 300 {
		t.Errorf("iat = %v, exp = %v", iat, exp)
	}
	if len(c) != 5 {
		t.Errorf("unexpected claims: %v", c)
	}

	// Non-admin, a short life, and a now with a fraction of a second.
	tok, err = Mint(testKey, "x", false, 90*time.Second+500*time.Millisecond, testNow.Add(700*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	c = verify(t, tok, testKey)
	if c["admin"] != false || c["exp"].(float64)-c["iat"].(float64) != 90 {
		t.Errorf("claims = %v", c)
	}

	// The wrong key does not verify.
	other := strings.Repeat("a", 64)
	mac := hmac.New(sha256.New, []byte(other))
	parts := strings.Split(tok, ".")
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) == parts[2] {
		t.Error("token verifies with another key")
	}
}

func TestMintRejects(t *testing.T) {
	cases := []struct {
		name, key, service string
		ttl                time.Duration
		want               string
	}{
		{"no key", "", "s", time.Minute, "key is empty"},
		{"no service", testKey, "", time.Minute, "service name"},
		{"blank service", testKey, "  ", time.Minute, "service name"},
		{"zero ttl", testKey, "s", 0, "at least 1s"},
		{"negative ttl", testKey, "s", -time.Minute, "at least 1s"},
		{"long ttl", testKey, "s", MaxTTL + time.Second, "at most 5m0s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tok, err := Mint(tc.key, tc.service, true, tc.ttl, testNow)
			if err == nil || tok != "" || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Mint = %q, %v; want an error containing %q", tok, err, tc.want)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Errorf("error leaks the key: %v", err)
			}
		})
	}
}

func TestExpiry(t *testing.T) {
	tok, _ := Mint(testKey, "s", true, MaxTTL, testNow)
	exp, err := Expiry(tok)
	if err != nil || !exp.Equal(testNow.Add(MaxTTL)) {
		t.Fatalf("Expiry = %v, %v", exp, err)
	}
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, bad := range map[string]string{
		"one part":     "abc",
		"empty part":   "a..c",
		"not base64":   "a.b$c.d",
		"not json":     "a." + enc("nope") + ".c",
		"no exp":       "a." + enc(`{"iat":1}`) + ".c",
		"fraction exp": "a." + enc(`{"exp":1.5}`) + ".c",
		"string exp":   "a." + enc(`{"exp":"soon"}`) + ".c",
	} {
		if _, err := Expiry(bad); err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), bad) {
			t.Errorf("%s: error repeats the token: %v", name, err)
		}
	}
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), ".uix-secrets")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadSecret(t *testing.T) {
	key, err := ReadSecret(writeFile(t, `{"secretKey":"`+testKey+`"}`+"\n"))
	if err != nil || key != testKey {
		t.Fatalf("ReadSecret = %q, %v", key, err)
	}

	cases := map[string]string{
		`{}`:                        "has no secretKey",
		`{"secretKey":""}`:          "empty secretKey",
		`{"secretKey":12345678}`:    "not a JSON object",
		`{"secretKey":"` + testKey:  "not a JSON object",
		`not json ` + testKey:       "not a JSON object",
		`["` + testKey + `"]`:       "not a JSON object",
		`{"secretKey":null}`:        "has no secretKey",
		strings.Repeat(" ", 65<<10): "larger than",
	}
	for content, want := range cases {
		_, err := ReadSecret(writeFile(t, content))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.30q: err = %v, want %q", content, err, want)
			continue
		}
		if strings.Contains(err.Error(), testKey) {
			t.Errorf("%.30q: error leaks the key: %v", content, err)
		}
	}

	if _, err := ReadSecret(filepath.Join(t.TempDir(), "missing")); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("missing: err = %v", err)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		p := writeFile(t, `{"secretKey":"`+testKey+`"}`)
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSecret(p); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("unreadable: err = %v", err)
		}
	}
}

// clock is a settable time for sources.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestSecretsFileSource(t *testing.T) {
	path := writeFile(t, `{"secretKey":"`+testKey+`"}`)
	s, err := NewSecretsFileSource(path, "", true)
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: testNow}
	s.now = clk.now
	ctx := context.Background()

	tok1, err := s.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c := verify(t, tok1, testKey)
	if c["service"] != DefaultService || c["admin"] != true {
		t.Errorf("claims = %v", c)
	}

	// Cached until RenewBefore its expiry.
	clk.advance(MaxTTL - RenewBefore - time.Second)
	if tok, _ := s.Token(ctx); tok != tok1 {
		t.Error("token replaced too early")
	}
	clk.advance(time.Second)
	tok2, _ := s.Token(ctx)
	if tok2 == tok1 {
		t.Error("token not replaced before expiry")
	}

	// Invalidate replaces the current token only.
	s.Invalidate(tok1)
	if tok, _ := s.Token(ctx); tok != tok2 {
		t.Error("an old token's Invalidate replaced the current one")
	}
	clk.advance(time.Second)
	s.Invalidate(tok2)
	tok3, _ := s.Token(ctx)
	if tok3 == tok2 {
		t.Error("Invalidate did not replace the token")
	}

	// The key is read at each mint: a rotated key is picked up.
	newKey := strings.Repeat("b", 64)
	if err := os.WriteFile(path, []byte(`{"secretKey":"`+newKey+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Invalidate(tok3)
	tok4, _ := s.Token(ctx)
	verify(t, tok4, newKey)

	// A key file that cannot be read is an error naming the file.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.Invalidate(tok4)
	if _, err := s.Token(ctx); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("err = %v", err)
	}

	if _, err := NewSecretsFileSource("", "", true); err == nil {
		t.Error("empty path accepted")
	}
	if _, err := NewSecretsFileSource(path, "  ", true); err == nil {
		t.Error("blank service accepted")
	}
}

// fakeRunner answers with fixed output and records what it was asked to run.
type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	limit int
	out   func() ([]byte, error)
	block chan struct{}
}

func (r *fakeRunner) Output(ctx context.Context, argv []string, limit int) ([]byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, append([]string(nil), argv...))
	r.limit = limit
	r.mu.Unlock()
	if r.block != nil {
		select {
		case <-r.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return r.out()
}

func (r *fakeRunner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

var helperArgv = []string{"sudo", "-n", "/usr/local/bin/homebridge-mcp", "helper", "mint-ui-token"}

func TestHelperSource(t *testing.T) {
	clk := &clock{t: testNow}
	r := &fakeRunner{out: func() ([]byte, error) {
		tok, err := Mint(testKey, "homebridge-mcp", true, MaxTTL, clk.now())
		return []byte(tok + "\n"), err
	}}
	argv := append([]string(nil), helperArgv...)
	s, err := NewHelperSource(r, argv)
	if err != nil {
		t.Fatal(err)
	}
	argv[0] = "changed" // the source keeps its own copy
	s.now = clk.now
	ctx := context.Background()

	tok1, err := s.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	verify(t, tok1, testKey)
	if strings.Contains(tok1, "\n") {
		t.Error("newline kept")
	}
	if got := strings.Join(r.calls[0], " "); got != strings.Join(helperArgv, " ") {
		t.Errorf("argv = %q", got)
	}
	if r.limit != maxHelperOutput {
		t.Errorf("limit = %d", r.limit)
	}

	if tok, _ := s.Token(ctx); tok != tok1 || r.count() != 1 {
		t.Error("token not cached")
	}
	clk.advance(MaxTTL - RenewBefore)
	if tok, _ := s.Token(ctx); tok == tok1 || r.count() != 2 {
		t.Error("token not renewed before expiry")
	}
	tok2, _ := s.Token(ctx)
	clk.advance(time.Second)
	s.Invalidate(tok2)
	if tok, _ := s.Token(ctx); tok == tok2 || r.count() != 3 {
		t.Error("token not renewed after Invalidate")
	}
}

func TestHelperSourceBadOutput(t *testing.T) {
	good, _ := Mint(testKey, "s", true, MaxTTL, testNow)
	expired, _ := Mint(testKey, "s", true, MaxTTL, testNow.Add(-time.Hour))
	cases := []struct {
		name string
		out  string
		err  error
		want string
	}{
		{"runner error", "", errors.New("exit status 1: sudo: a password is required"), "a password is required"},
		{"empty", "", nil, "printed no token"},
		{"blank line", "\n", nil, "printed no token"},
		{"two lines", good + "\n" + good + "\n", nil, "more than one line"},
		{"garbage", "Error: cannot read key\n", nil, "not a usable token"},
		{"expired", expired + "\n", nil, "already expired"},
		{"too long", strings.Repeat("a", maxHelperOutput+1), nil, "more than"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{out: func() ([]byte, error) { return []byte(tc.out), tc.err }}
			s, _ := NewHelperSource(r, helperArgv)
			s.now = func() time.Time { return testNow }
			tok, err := s.Token(context.Background())
			if err == nil || tok != "" || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Token = %q, %v; want an error containing %q", tok, err, tc.want)
			}
			if strings.Contains(err.Error(), good) || strings.Contains(err.Error(), expired) {
				t.Errorf("error repeats the token: %v", err)
			}
		})
	}

	// A token with a CRLF ending is accepted.
	r := &fakeRunner{out: func() ([]byte, error) { return []byte(good + "\r\n"), nil }}
	s, _ := NewHelperSource(r, helperArgv)
	s.now = func() time.Time { return testNow }
	if tok, err := s.Token(context.Background()); err != nil || tok != good {
		t.Errorf("CRLF: %q, %v", tok, err)
	}

	if _, err := NewHelperSource(r, nil); err == nil {
		t.Error("empty argv accepted")
	}
	if _, err := NewHelperSource(nil, []string{""}); err == nil {
		t.Error("empty program accepted")
	}
}

func TestHelperSourceShortLivedToken(t *testing.T) {
	clk := &clock{t: testNow}
	r := &fakeRunner{out: func() ([]byte, error) {
		tok, err := Mint(testKey, "s", true, 30*time.Second, clk.now())
		return []byte(tok), err
	}}
	s, _ := NewHelperSource(r, helperArgv)
	s.now = clk.now
	tok1, err := s.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	clk.advance(14 * time.Second)
	if tok, _ := s.Token(context.Background()); tok != tok1 {
		t.Error("a short-lived token was not used for half its life")
	}
	clk.advance(time.Second)
	if tok, _ := s.Token(context.Background()); tok == tok1 {
		t.Error("a short-lived token was used past half its life")
	}
}

func TestSourceConcurrentCallersShareOneMint(t *testing.T) {
	r := &fakeRunner{block: make(chan struct{}), out: func() ([]byte, error) {
		tok, err := Mint(testKey, "s", true, MaxTTL, testNow)
		return []byte(tok), err
	}}
	s, _ := NewHelperSource(r, helperArgv)
	s.now = func() time.Time { return testNow }

	var wg sync.WaitGroup
	var fails atomic.Int32
	for range 16 {
		wg.Go(func() {
			if _, err := s.Token(context.Background()); err != nil {
				fails.Add(1)
			}
		})
	}
	// A caller that gives up while the helper runs is released.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	for r.count() == 0 {
		time.Sleep(time.Millisecond)
	}
	if _, err := s.Token(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled caller: err = %v", err)
	}
	// Invalidate does not wait for the helper.
	s.Invalidate("whatever")
	close(r.block)
	wg.Wait()
	if fails.Load() != 0 {
		t.Errorf("%d callers failed", fails.Load())
	}
	if n := r.count(); n != 1 {
		t.Errorf("helper runs = %d, want 1", n)
	}
}

func TestExecRunner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	ctx := context.Background()
	var r ExecRunner
	out, err := r.Output(ctx, []string{"/bin/sh", "-c", "printf 'tok\\n'"}, 64)
	if err != nil || string(out) != "tok\n" {
		t.Fatalf("Output = %q, %v", out, err)
	}
	// Arguments are passed as they are, never through a shell.
	out, err = r.Output(ctx, []string{"/bin/echo", "$HOME;", "`id`"}, 64)
	if err != nil || string(out) != "$HOME; `id`\n" {
		t.Fatalf("echo = %q, %v", out, err)
	}
	if _, err := r.Output(ctx, []string{"/bin/sh", "-c", "echo nope >&2; exit 3"}, 64); err == nil ||
		!strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "nope") {
		t.Errorf("failure: err = %v", err)
	}
	if _, err := r.Output(ctx, []string{"/bin/sh", "-c", "head -c 1000 /dev/zero"}, 100); err == nil || !strings.Contains(err.Error(), "more than 100 bytes") {
		t.Errorf("too much output: err = %v", err)
	}
	tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := r.Output(tctx, []string{"/bin/sleep", "10"}, 64); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout: err = %v", err)
	}
	if _, err := r.Output(ctx, nil, 64); err == nil {
		t.Error("empty argv accepted")
	}
}
