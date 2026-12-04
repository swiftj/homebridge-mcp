package hbui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

const (
	testUser     = "admin"
	testPassword = "s3cret-pa55word"
)

// fakeUI is a Homebridge UI that issues numbered tokens ("tok1", "tok2", …)
// and accepts only the tokens in valid.
type fakeUI struct {
	t *testing.T

	mu    sync.Mutex
	next  int
	valid map[string]bool

	logins, refreshes, unauthorized atomic.Int32

	// refreshFails makes POST /api/auth/refresh answer 401.
	refreshFails bool
	// beforeRefresh, if set, runs at the start of POST /api/auth/refresh.
	beforeRefresh func()
	// beforeReject, if set, runs before a request with a bad token gets 401.
	beforeReject func()
	// routes handles every other path once the bearer token is accepted.
	routes http.Handler
}

func newFakeUI(t *testing.T, routes http.Handler) (*fakeUI, *httptest.Server) {
	t.Helper()
	f := &fakeUI{t: t, valid: map[string]bool{}, routes: routes}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeUI) issue() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	tok := fmt.Sprintf("tok%d", f.next)
	f.valid[tok] = true
	return tok
}

// expire invalidates every token issued so far.
func (f *fakeUI) expire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valid = map[string]bool{}
}

func (f *fakeUI) bearer(r *http.Request) (string, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	defer f.mu.Unlock()
	return tok, ok && f.valid[tok]
}

func (f *fakeUI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/auth/login":
		f.logins.Add(1)
		var creds struct{ Username, Password string }
		if err := json.NewDecoder(r.Body).Decode(&creds); err != nil || r.Method != http.MethodPost {
			http.Error(w, "bad login request", http.StatusBadRequest)
			return
		}
		if creds.Username != testUser || creds.Password != testPassword {
			http.Error(w, `{"message":"Invalid username or password"}`, http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]any{"access_token": f.issue(), "token_type": "Bearer", "expires_in": 28800})
	case "/api/auth/refresh":
		f.refreshes.Add(1)
		if f.beforeRefresh != nil {
			f.beforeRefresh()
		}
		// The real UI accepts the expired token here; it identifies the session.
		if f.refreshFails || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer tok") {
			http.Error(w, `{"message":"Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]any{"access_token": f.issue()})
	default:
		if _, ok := f.bearer(r); !ok {
			f.unauthorized.Add(1)
			if f.beforeReject != nil {
				f.beforeReject()
			}
			http.Error(w, `{"message":"Unauthorized","statusCode":401}`, http.StatusUnauthorized)
			return
		}
		f.routes.ServeHTTP(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func accessoriesHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/accessories", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, []map[string]any{{
			"uniqueId":    "abc",
			"serviceName": "Lamp",
			"type":        "Lightbulb",
			"serviceCharacteristics": []map[string]any{
				{"type": "On", "value": true, "format": "bool", "canWrite": true},
				{"type": "Brightness", "value": 40, "format": "int", "minValue": 0, "maxValue": 100, "minStep": 1},
			},
			"values": map[string]any{"On": true},
		}})
	})
	return mux
}

func loginClient(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	c, err := New(Config{URL: srv.URL, Username: testUser, Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLoginThenRequest(t *testing.T) {
	f, srv := newFakeUI(t, accessoriesHandler())
	c := loginClient(t, srv)
	ctx := context.Background()

	accs, err := c.Accessories(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(accs) != 1 || accs[0].UniqueID != "abc" || accs[0].ServiceName != "Lamp" {
		t.Fatalf("accessories = %+v", accs)
	}
	ch := accs[0].ServiceCharacteristics
	if len(ch) != 2 || ch[1].MaxValue == nil || *ch[1].MaxValue != 100 || ch[0].CanWrite == nil || !*ch[0].CanWrite {
		t.Fatalf("characteristics = %+v", ch)
	}
	if _, err := c.Accessories(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.logins.Load(); n != 1 {
		t.Errorf("logins = %d, want 1 (the session is reused)", n)
	}
	if n := f.refreshes.Load(); n != 0 {
		t.Errorf("refreshes = %d, want 0", n)
	}
}

func TestLoginFailureIsAPIError(t *testing.T) {
	_, srv := newFakeUI(t, accessoriesHandler())
	c, err := New(Config{URL: srv.URL, Username: testUser, Password: "wrong-password"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Accessories(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized || apiErr.Path != "/api/auth/login" {
		t.Fatalf("err = %v, want a 401 APIError for the login", err)
	}
}

// staticSource always hands out the same token and cannot renew it.
type staticSource string

func static(tok string) staticSource { return staticSource(tok) }

func (s staticSource) Token(context.Context) (string, error) { return string(s), nil }
func (staticSource) Invalidate(string)                       {}

func TestStaticTokenSentAndNotRefreshed(t *testing.T) {
	var seen atomic.Value
	var auths atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/auth/") {
			auths.Add(1)
		}
		seen.Store(r.Header.Get("Authorization"))
		http.Error(w, `{"message":"Unauthorized"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()

	c, err := New(Config{URL: srv.URL, TokenSource: static("static_token_value")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.HomebridgeStatus(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("err = %v, want a 401 APIError", err)
	}
	if got := seen.Load(); got != "Bearer static_token_value" {
		t.Errorf("Authorization = %q", got)
	}
	if n := auths.Load(); n != 0 {
		t.Errorf("auth endpoint calls = %d, want 0 with a static token", n)
	}
}

func TestRefreshOn401ThenRetry(t *testing.T) {
	f, srv := newFakeUI(t, accessoriesHandler())
	c := loginClient(t, srv)
	ctx := context.Background()
	if _, err := c.Accessories(ctx); err != nil {
		t.Fatal(err)
	}
	f.expire()
	if _, err := c.Accessories(ctx); err != nil {
		t.Fatal(err)
	}
	if l, r := f.logins.Load(), f.refreshes.Load(); l != 1 || r != 1 {
		t.Errorf("logins = %d, refreshes = %d; want 1 and 1", l, r)
	}
}

func TestRefreshFailsFallsBackToLogin(t *testing.T) {
	f, srv := newFakeUI(t, accessoriesHandler())
	f.refreshFails = true
	c := loginClient(t, srv)
	ctx := context.Background()
	if _, err := c.Accessories(ctx); err != nil {
		t.Fatal(err)
	}
	f.expire()
	if _, err := c.Accessories(ctx); err != nil {
		t.Fatal(err)
	}
	if l, r := f.logins.Load(), f.refreshes.Load(); l != 2 || r != 1 {
		t.Errorf("logins = %d, refreshes = %d; want 2 and 1", l, r)
	}
}

func TestRetryOnlyOnce(t *testing.T) {
	var calls atomic.Int32
	f, srv := newFakeUI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, `{"message":"Unauthorized"}`, http.StatusUnauthorized)
	}))
	c := loginClient(t, srv)
	_, err := c.Accessories(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("err = %v, want a 401 APIError", err)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("route calls = %d, want 2 (one retry)", n)
	}
	if r := f.refreshes.Load(); r != 1 {
		t.Errorf("refreshes = %d, want 1", r)
	}
}

func TestConcurrent401sShareOneRenewal(t *testing.T) {
	const callers = 16
	f, srv := newFakeUI(t, accessoriesHandler())
	c := loginClient(t, srv)
	ctx := context.Background()
	if _, err := c.Accessories(ctx); err != nil {
		t.Fatal(err)
	}
	f.expire()

	// Hold every 401, and the refresh, until all callers have sent the
	// expired token, so all of them invalidate it and ask for a token while
	// one renewal is in flight.
	allRejected := make(chan struct{})
	base := f.unauthorized.Load()
	go func() {
		defer close(allRejected)
		deadline := time.Now().Add(5 * time.Second)
		for f.unauthorized.Load()-base < callers && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}()
	f.beforeRefresh = func() { <-allRejected }
	f.beforeReject = func() { <-allRejected }

	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Go(func() {
			if _, err := c.Accessories(ctx); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := f.unauthorized.Load() - base; got != callers {
		t.Errorf("401s = %d, want %d", got, callers)
	}
	if l, r := f.logins.Load(), f.refreshes.Load(); l != 1 || r != 1 {
		t.Errorf("logins = %d, refreshes = %d; want 1 and 1", l, r)
	}

	// A caller whose stale token was already replaced does not renew again.
	c.src.Invalidate("tok1")
	if _, err := c.Accessories(ctx); err != nil {
		t.Fatal(err)
	}
	if r := f.refreshes.Load(); r != 1 {
		t.Errorf("refreshes after a stale renew = %d, want 1", r)
	}
}

func TestConcurrentFirstLoginShared(t *testing.T) {
	f, srv := newFakeUI(t, accessoriesHandler())
	c := loginClient(t, srv)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if _, err := c.Accessories(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	// Callers that read the empty token before the first login finished
	// share it; at worst a late one starts nothing new because the
	// generation moved on.
	if l := f.logins.Load(); l != 1 {
		t.Errorf("logins = %d, want 1", l)
	}
}

func TestAPIErrorAndMissingRoute(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/accessories/nope", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"accessory not found","error":"Not Found","statusCode":404}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"message":"Cannot %s %s","error":"Not Found","statusCode":404}`, r.Method, r.URL.Path)
	})
	_, srv := newFakeUI(t, mux)
	c := loginClient(t, srv)
	ctx := context.Background()

	_, err := c.AccessoryLayout(ctx)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if apiErr.Status != 404 || apiErr.Method != "GET" || apiErr.Path != "/api/accessories/layout" {
		t.Errorf("APIError = %+v", apiErr)
	}
	if !strings.Contains(apiErr.Body, "Cannot GET /api/accessories/layout") || !apiErr.MissingRoute() {
		t.Errorf("body %q: MissingRoute = %v, want true", apiErr.Body, apiErr.MissingRoute())
	}
	if !strings.Contains(err.Error(), "Homebridge API error 404 GET /api/accessories/layout") {
		t.Errorf("message = %q", err.Error())
	}

	_, err = c.Accessory(ctx, "nope")
	if !errors.As(err, &apiErr) || apiErr.Status != 404 || apiErr.MissingRoute() {
		t.Errorf("existing route's 404: err = %v, MissingRoute should be false", err)
	}
}

func TestErrorBodyTruncated(t *testing.T) {
	_, srv := newFakeUI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(bytes.Repeat([]byte("x"), 100<<10))
	}))
	c := loginClient(t, srv)
	_, err := c.HomebridgeStatus(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 500 {
		t.Fatalf("err = %v", err)
	}
	if len(apiErr.Body) > maxErrorBody+64 {
		t.Errorf("body length = %d, want about %d", len(apiErr.Body), maxErrorBody)
	}
	if !strings.HasSuffix(apiErr.Body, "(truncated)") {
		t.Errorf("body does not say it was truncated: %q", apiErr.Body[len(apiErr.Body)-40:])
	}
}

func TestJSONBodyCapped(t *testing.T) {
	_, srv := newFakeUI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"pad":"`)
		chunk := bytes.Repeat([]byte("a"), 1<<20)
		for range maxJSONBody>>20 + 1 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
		_, _ = io.WriteString(w, `"}`)
	}))
	c := loginClient(t, srv)
	_, err := c.ServerInformation(context.Background())
	if err == nil || !strings.Contains(err.Error(), "larger than 32 MiB") {
		t.Fatalf("err = %v, want a size error", err)
	}
}

func TestTimeoutMessage(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	c, err := New(Config{URL: srv.URL, TokenSource: static("fixed_token_1234"), Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Accessories(context.Background())
	want := "no answer from Homebridge within 50ms (GET /api/accessories)"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err does not wrap context.DeadlineExceeded")
	}

	// The caller's own cancellation is reported as such.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c2, _ := New(Config{URL: srv.URL, TokenSource: static("fixed_token_1234")})
	_, err = c2.Accessories(ctx)
	if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "cancelled (GET /api/accessories)") {
		t.Errorf("cancelled: err = %v", err)
	}
}

func TestTimeoutWhileStreamingBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "partial log line\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c, _ := New(Config{URL: srv.URL, TokenSource: static("fixed_token_1234"), Timeout: 50 * time.Millisecond})
	_, err := c.LogTail(context.Background(), 1024, false)
	if err == nil || !strings.Contains(err.Error(), "no answer from Homebridge within 50ms (GET /api/platform-tools/hb-service/log/download)") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c, err := New(Config{URL: url + "/", Username: testUser, Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Accessories(context.Background())
	want := fmt.Sprintf("cannot reach Homebridge at %s (POST /api/auth/login)", url)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Errorf("error leaks the password: %v", err)
	}
}

func TestPathEscaping(t *testing.T) {
	var gotURI atomic.Value
	_, srv := newFakeUI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURI.Store(r.RequestURI)
		writeJSON(w, map[string]any{"uniqueId": "a/b c?d#e"})
	}))
	c := loginClient(t, srv)
	acc, err := c.Accessory(context.Background(), "a/b c?d#e")
	if err != nil {
		t.Fatal(err)
	}
	if want := "/api/accessories/a%2Fb%20c%3Fd%23e"; gotURI.Load() != want {
		t.Errorf("request URI = %q, want %q", gotURI.Load(), want)
	}
	if acc.UniqueID != "a/b c?d#e" {
		t.Errorf("uniqueId = %q", acc.UniqueID)
	}
	if _, err := c.Accessory(context.Background(), ""); err == nil {
		t.Error("empty uniqueId accepted")
	}
}

func TestSystemMetric(t *testing.T) {
	_, srv := newFakeUI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status/ram":
			writeJSON(w, map[string]any{"mem": map[string]any{"total": 1024}})
		case "/api/status/homebridge-version":
			writeJSON(w, map[string]any{"name": "homebridge", "installedVersion": "1.8.4"})
		default:
			http.NotFound(w, r)
		}
	}))
	c := loginClient(t, srv)
	raw, err := c.SystemMetric(context.Background(), MetricRAM)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw) || !strings.Contains(string(raw), `"total":1024`) {
		t.Errorf("raw = %s", raw)
	}
	raw, err = c.SystemMetric(context.Background(), MetricHomebridgeVersion)
	if err != nil || !strings.Contains(string(raw), `"installedVersion":"1.8.4"`) {
		t.Errorf("homebridge-version = %s, %v", raw, err)
	}
	if _, err := c.SystemMetric(context.Background(), "../auth/login"); err == nil {
		t.Error("unknown metric accepted")
	}
}

func logServer(t *testing.T, log []byte) (*fakeUI, *httptest.Server, *atomic.Value) {
	t.Helper()
	var query atomic.Value
	f, srv := newFakeUI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/platform-tools/hb-service/log/download" {
			http.NotFound(w, r)
			return
		}
		query.Store(r.URL.RawQuery)
		w.Header().Set("Content-Type", "text/plain")
		// Write in uneven chunks, flushing, so the client really streams.
		for rest := log; len(rest) > 0; {
			n := min(len(rest), 7919)
			if _, err := w.Write(rest[:n]); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			rest = rest[n:]
		}
	}))
	return f, srv, &query
}

func TestLogTailTruncated(t *testing.T) {
	var b bytes.Buffer
	for i := 0; b.Len() < 8<<20; i++ {
		fmt.Fprintf(&b, "[12/3/2026, 10:00:00] [Homebridge] line %d\n", i)
	}
	log := b.Bytes()
	_, srv, query := logServer(t, log)
	c := loginClient(t, srv)

	const maxBytes = 4096
	tail, err := c.LogTail(context.Background(), maxBytes, true)
	if err != nil {
		t.Fatal(err)
	}
	if !tail.Truncated {
		t.Error("Truncated = false for a log far larger than maxBytes")
	}
	if want := string(log[len(log)-maxBytes:]); tail.Text != want {
		t.Errorf("tail mismatch: got %d bytes ending %q", len(tail.Text), tail.Text[max(0, len(tail.Text)-60):])
	}
	if q := query.Load(); q != "colour=yes" {
		t.Errorf("query = %q, want colour=yes", q)
	}
}

func TestLogTailSmallNotTruncated(t *testing.T) {
	log := []byte("[Homebridge] one\n[Homebridge] two\n")
	_, srv, query := logServer(t, log)
	c := loginClient(t, srv)
	tail, err := c.LogTail(context.Background(), 1<<20, false)
	if err != nil {
		t.Fatal(err)
	}
	if tail.Truncated || tail.Text != string(log) {
		t.Errorf("tail = %+v", tail)
	}
	if q := query.Load(); q != "" {
		t.Errorf("query = %q, want none", q)
	}
	// Exactly maxBytes is not truncated either.
	tail, err = c.LogTail(context.Background(), len(log), false)
	if err != nil || tail.Truncated || tail.Text != string(log) {
		t.Errorf("exact size: tail = %+v, err = %v", tail, err)
	}
	if _, err := c.LogTail(context.Background(), 0, false); err == nil {
		t.Error("maxBytes 0 accepted")
	}
}

func TestLogTailDropsSplitRune(t *testing.T) {
	log := []byte("aaaa" + "é" + "bcd") // é is two bytes
	_, srv, _ := logServer(t, log)
	c := loginClient(t, srv)
	tail, err := c.LogTail(context.Background(), 4, false) // cuts é in half
	if err != nil {
		t.Fatal(err)
	}
	if !tail.Truncated || tail.Text != "bcd" {
		t.Errorf("tail = %+v, want truncated \"bcd\"", tail)
	}
}

func TestReadTail(t *testing.T) {
	data := make([]byte, 300_000)
	for i := range data {
		data[i] = byte('a' + i%26)
	}
	readers := map[string]func([]byte) io.Reader{
		"plain":   func(b []byte) io.Reader { return bytes.NewReader(b) },
		"onebyte": func(b []byte) io.Reader { return iotest.OneByteReader(bytes.NewReader(b)) },
		"half":    func(b []byte) io.Reader { return iotest.HalfReader(bytes.NewReader(b)) },
	}
	for name, mk := range readers {
		for _, size := range []int{0, 1, 999, 70_000, 300_000} {
			for _, maxBytes := range []int{1, 1000, 32 << 10, 100_000, 400_000} {
				if name == "onebyte" && size > 70_000 {
					continue
				}
				src := data[:size]
				got, total, err := readTail(mk(src), maxBytes)
				if err != nil {
					t.Fatal(err)
				}
				want := src[max(0, len(src)-maxBytes):]
				if total != int64(size) || !bytes.Equal(got, want) {
					t.Errorf("%s size=%d max=%d: got %d bytes (total %d), want %d", name, size, maxBytes, len(got), total, len(want))
				}
				if cap(got) > 2*maxBytes+32<<10 {
					t.Errorf("%s size=%d max=%d: buffer grew to %d", name, size, maxBytes, cap(got))
				}
			}
		}
	}
}

func TestNewValidation(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"no url", Config{TokenSource: static("t")}, "URL is required"},
		{"bad url", Config{URL: "http://[::1", TokenSource: static("t")}, "not a valid URL"},
		{"ftp", Config{URL: "ftp://example.com", TokenSource: static("t")}, "http or https"},
		{"no scheme", Config{URL: "127.0.0.1:8581", TokenSource: static("t")}, ""},
		{"no host", Config{URL: "http://", TokenSource: static("t")}, "no host"},
		{"userinfo", Config{URL: "http://u:p@127.0.0.1:8581", TokenSource: static("t")}, "must not contain credentials"},
		{"query", Config{URL: "http://127.0.0.1:8581?x=1", TokenSource: static("t")}, "query"},
		{"no creds", Config{URL: "http://127.0.0.1:8581"}, "username is missing"},
		{"no password", Config{URL: "http://127.0.0.1:8581", Username: "admin"}, "password is missing"},
		{"negative timeout", Config{URL: "http://127.0.0.1:8581", TokenSource: static("t"), Timeout: -time.Second}, "timeout"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New(tc.cfg)
			if err == nil {
				t.Fatalf("New accepted %+v", tc.cfg)
			}
			if c != nil {
				t.Error("non-nil client with an error")
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %q, want it to contain %q", err, tc.want)
			}
			if strings.Contains(err.Error(), ":p@") {
				t.Errorf("err leaks URL credentials: %q", err)
			}
		})
	}

	c, err := New(Config{URL: " https://hb.example.com:8581/// ", Username: "u", Password: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if c.base != "https://hb.example.com:8581" || c.timeout != 30*time.Second || c.hc == nil {
		t.Errorf("defaults: base=%q timeout=%s", c.base, c.timeout)
	}
}

func TestNewDoesNotContactHomebridge(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	if _, err := New(Config{URL: srv.URL, Username: "u", Password: "p"}); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Error("New contacted Homebridge")
	}
}

func TestTransportWarning(t *testing.T) {
	cases := map[string]bool{
		"https://hb.example.com":        false,
		"https://203.0.113.5:8581":      false,
		"http://127.0.0.1:8581":         false,
		"http://127.1.2.3:8581":         false,
		"http://localhost:8581":         false,
		"http://homebridge.local:8581":  false,
		"http://10.0.0.5:8581":          false,
		"http://172.16.0.1:8581":        false,
		"http://172.31.255.1:8581":      false,
		"http://192.168.1.20:8581":      false,
		"http://[::1]:8581":             false,
		"http://[fd12:3456::1]:8581":    false,
		"http://hb.example.com:8581":    true,
		"http://203.0.113.5:8581":       true,
		"http://172.32.0.1:8581":        true,
		"http://[2001:db8::1]:8581":     true,
		"http://homebridge.local.evil":  true,
		"http://localhost.example.com/": true,
	}
	for url, wantWarn := range cases {
		c, err := New(Config{URL: url, TokenSource: static("t")})
		if err != nil {
			t.Fatalf("%s: %v", url, err)
		}
		w := c.TransportWarning()
		if (w != "") != wantWarn {
			t.Errorf("%s: warning = %q, want warning %v", url, w, wantWarn)
		}
		if wantWarn && !strings.Contains(w, "unencrypted") {
			t.Errorf("%s: warning = %q", url, w)
		}
	}
}

func TestNoSecretsInErrors(t *testing.T) {
	const token = "very_secret_token"
	// A UI that echoes everything it received into its error bodies.
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, "auth=%q body=%s", r.Header.Get("Authorization"), body)
	}))
	defer echo.Close()

	check := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		for _, secret := range []string{testPassword, token} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: error leaks a secret: %v", name, err)
			}
		}
	}

	c, _ := New(Config{URL: echo.URL, Username: testUser, Password: testPassword})
	_, err := c.Accessories(context.Background())
	check("login echo", err)
	if !strings.Contains(err.Error(), redacted) {
		t.Errorf("expected the echoed password to be redacted: %v", err)
	}

	c, _ = New(Config{URL: echo.URL, TokenSource: static(token)})
	_, err = c.Accessories(context.Background())
	check("token echo", err)

	// The session token of a login client is scrubbed too.
	_, srv := newFakeUI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, r.Header.Get("Authorization"))
	}))
	c = loginClient(t, srv)
	_, err = c.HomebridgeStatus(context.Background())
	check("session echo", err)
	if strings.Contains(err.Error(), "tok1") {
		t.Errorf("error leaks the session token: %v", err)
	}
}

func TestAccessoryKeepsRawFields(t *testing.T) {
	var a Accessory
	if err := json.Unmarshal([]byte(`{"uniqueId":"u1","serviceName":"Lamp","aid":2,"humanType":"Lightbulb"}`), &a); err != nil {
		t.Fatal(err)
	}
	if a.UniqueID != "u1" || a.ServiceName != "Lamp" {
		t.Errorf("typed fields = %+v", a)
	}
	if a.Raw["aid"] != float64(2) || a.Raw["humanType"] != "Lightbulb" {
		t.Errorf("Raw = %v, want aid and humanType kept", a.Raw)
	}
}

func TestNodeJS(t *testing.T) {
	_, srv := newFakeUI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status/nodejs" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, map[string]any{"currentVersion": "v22.11.0", "latestVersion": "v22.12.0", "updateAvailable": true,
			"installPath": "/opt/homebridge/bin", "npmVersion": "v10.9.0", "architecture": "arm64", "supportsNodeJs24": true})
	}))
	c := loginClient(t, srv)
	info, err := c.NodeJS(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.CurrentVersion != "v22.11.0" || !info.UpdateAvailable || info.InstallPath != "/opt/homebridge/bin" || info.Architecture != "arm64" {
		t.Errorf("info = %+v", info)
	}
}

func TestUISettings(t *testing.T) {
	_, srv := newFakeUI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/auth/settings" || r.Header.Get("Authorization") == "" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, map[string]any{"formAuth": true, "env": map[string]any{"enableTerminalAccess": true, "enableAccessories": true}})
	}))
	c := loginClient(t, srv)
	got, err := c.UISettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	env, _ := got["env"].(map[string]any)
	if got["formAuth"] != true || env["enableTerminalAccess"] != true {
		t.Errorf("settings = %v", got)
	}
}
