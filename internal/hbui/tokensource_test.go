package hbui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/uitoken"
)

// The service token sources satisfy TokenSource without importing hbui.
var _ TokenSource = (*uitoken.Source)(nil)

// countingSource hands out "svc1", "svc2", … and moves on after Invalidate.
type countingSource struct {
	mu          sync.Mutex
	n           int
	invalidated []string
	err         error
}

func (s *countingSource) Token(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return "", s.err
	}
	if s.n == 0 {
		s.n = 1
	}
	return fmt.Sprintf("svc%d", s.n), nil
}

func (s *countingSource) Invalidate(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidated = append(s.invalidated, tok)
	if tok == fmt.Sprintf("svc%d", s.n) {
		s.n++
	}
}

// bearerServer accepts only the bearer tokens in accept and records every
// token it was sent.
func bearerServer(t *testing.T, accept ...string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/auth/") {
			t.Errorf("unexpected auth request %s", r.URL.Path)
		}
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		seen = append(seen, tok)
		mu.Unlock()
		for _, a := range accept {
			if tok == a {
				writeJSON(w, map[string]any{"status": "up"})
				return
			}
		}
		http.Error(w, `{"message":"Unauthorized"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func TestTokenSourceRetriesOnceWithNewToken(t *testing.T) {
	srv, seen := bearerServer(t, "svc2")
	src := &countingSource{}
	c, err := New(Config{URL: srv.URL, TokenSource: src})
	if err != nil {
		t.Fatal(err)
	}
	st, err := c.HomebridgeStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st["status"] != "up" {
		t.Errorf("status = %v", st)
	}
	if got := strings.Join(seen(), ","); got != "svc1,svc2" {
		t.Errorf("tokens sent = %s, want svc1,svc2", got)
	}
	if got := strings.Join(src.invalidated, ","); got != "svc1" {
		t.Errorf("invalidated = %s, want svc1", got)
	}
}

func TestTokenSourceRetryOnlyOnce(t *testing.T) {
	srv, seen := bearerServer(t)
	src := &countingSource{}
	c, _ := New(Config{URL: srv.URL, TokenSource: src})
	_, err := c.HomebridgeStatus(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("err = %v, want a 401 APIError", err)
	}
	if got := strings.Join(seen(), ","); got != "svc1,svc2" {
		t.Errorf("tokens sent = %s, want svc1,svc2 (one retry)", got)
	}
}

func TestTokenSourceErrorScrubbed(t *testing.T) {
	srv, _ := bearerServer(t, "svc1")
	src := &countingSource{}
	c, _ := New(Config{URL: srv.URL, TokenSource: src})
	if _, err := c.HomebridgeStatus(context.Background()); err != nil {
		t.Fatal(err)
	}

	// A source whose error repeats a token it handed out.
	src.err = errors.New("helper failed after printing svc1")
	_, err := c.HomebridgeStatus(context.Background())
	if err == nil || strings.Contains(err.Error(), "svc1") || !strings.Contains(err.Error(), redacted) {
		t.Fatalf("err = %v, want the token redacted", err)
	}

	// An error with nothing to scrub is passed on as is.
	sentinel := errors.New("helper not installed")
	src.err = sentinel
	if _, err := c.HomebridgeStatus(context.Background()); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the source's error", err)
	}
}

func TestTokenSourceEmptyToken(t *testing.T) {
	srv, seen := bearerServer(t)
	c, _ := New(Config{URL: srv.URL, TokenSource: static("")})
	if _, err := c.HomebridgeStatus(context.Background()); err == nil || !strings.Contains(err.Error(), "empty token") {
		t.Fatalf("err = %v", err)
	}
	if n := len(seen()); n != 0 {
		t.Errorf("requests = %d, want 0", n)
	}
}

func TestTokenSourceAndPasswordExclusive(t *testing.T) {
	_, err := New(Config{URL: "http://127.0.0.1:8581", TokenSource: static("t"), Username: "u", Password: "p"})
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("err = %v", err)
	}
}

func TestRefusedLoginNotRetried(t *testing.T) {
	f, srv := newFakeUI(t, accessoriesHandler())
	c, _ := New(Config{URL: srv.URL, Username: testUser, Password: "wrong-password"})
	ls := c.src.(*loginSource)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	ls.now = func() time.Time { return now }
	ctx := context.Background()

	_, err := c.Accessories(ctx)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("first: err = %v, want a 401 APIError", err)
	}
	for range 3 {
		_, err = c.Accessories(ctx)
		if err == nil || !strings.Contains(err.Error(), "not logging in to Homebridge again") || !errors.As(err, &apiErr) {
			t.Fatalf("again: err = %v", err)
		}
	}
	if n := f.logins.Load(); n != 1 {
		t.Errorf("logins = %d, want 1 after a refused login", n)
	}
	if strings.Contains(err.Error(), "wrong-password") {
		t.Errorf("error leaks the password: %v", err)
	}

	// After the pause one more attempt is made.
	now = now.Add(refusedLoginPause)
	if _, err := c.Accessories(ctx); err == nil {
		t.Fatal("wrong password accepted")
	}
	if n := f.logins.Load(); n != 2 {
		t.Errorf("logins after the pause = %d, want 2", n)
	}
}

func TestUnreachableLoginIsRetried(t *testing.T) {
	var up atomic.Bool
	f, _ := newFakeUI(t, accessoriesHandler())
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		f.ServeHTTP(w, r)
	}))
	defer gate.Close()
	c := loginClient(t, gate)
	if _, err := c.Accessories(context.Background()); err == nil {
		t.Fatal("no error while the UI is down")
	}
	up.Store(true)
	if _, err := c.Accessories(context.Background()); err != nil {
		t.Fatalf("after the UI came up: %v", err)
	}
}
