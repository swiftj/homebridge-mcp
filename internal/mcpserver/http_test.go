package mcpserver

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
)

// tokenAuth maps tokens to admin principals named after them in the map.
type tokenAuth map[string]string

func (a tokenAuth) Authenticate(token string) (auth.Principal, bool) {
	name, ok := a[token]
	if token == "" || !ok {
		return auth.Principal{}, false
	}
	return auth.Principal{Name: name, Scope: auth.ScopeAdmin}, true
}

var testAuth = tokenAuth{"s3cret": "alice", "other-s3cret": "bob"}

func newTestServer(p auth.Principal) *mcp.Server {
	return New("test", nil, Options{Principal: p})
}

// fakeClock is a settable clock for bad-token throttling.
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

// syncBuffer is a log destination safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// testEndpoint is an HTTP endpoint under test.
type testEndpoint struct {
	t       *testing.T
	url     string
	handler *httpHandler
	logs    *syncBuffer
}

// startHTTP serves NewHTTPHandler(cfg) on a loopback httptest server,
// filling in the authenticator, server builder and logger if unset.
func startHTTP(t *testing.T, cfg HTTPConfig) *testEndpoint {
	t.Helper()
	if cfg.Authenticator == nil {
		cfg.Authenticator = testAuth
	}
	if cfg.NewServer == nil {
		cfg.NewServer = newTestServer
	}
	logs := &syncBuffer{}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
	}
	h, err := NewHTTPHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return &testEndpoint{t: t, url: ts.URL + Path, handler: innerHandler(t, h), logs: logs}
}

// innerHandler digs the httpHandler out of the mux NewHTTPHandler returns.
func innerHandler(t *testing.T, h http.Handler) *httpHandler {
	t.Helper()
	mux, ok := h.(*http.ServeMux)
	if !ok {
		t.Fatalf("NewHTTPHandler returned %T, want *http.ServeMux", h)
	}
	inner, _ := mux.Handler(httptest.NewRequestWithContext(context.Background(), http.MethodPost, Path, nil))
	hh, ok := inner.(*httpHandler)
	if !ok {
		t.Fatalf("handler at %s is %T, want *httpHandler", Path, inner)
	}
	return hh
}

const (
	initializeBody  = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`
	initializedBody = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	listToolsBody   = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
)

// request is one raw HTTP request to the endpoint.
type request struct {
	method  string // default POST
	token   string // sent as a bearer token when non-empty
	session string
	origin  string
	headers map[string]string
	body    string
}

// response is what came back for a request, its body already read.
type response struct {
	StatusCode int
	Header     http.Header
}

// do sends rq and returns the response and its body.
func (e *testEndpoint) do(rq request) (response, string) {
	e.t.Helper()
	method := rq.method
	if method == "" {
		method = http.MethodPost
	}
	var body io.Reader
	if rq.body != "" {
		body = strings.NewReader(rq.body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, e.url, body)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	if rq.token != "" {
		req.Header.Set("Authorization", "Bearer "+rq.token)
	}
	if rq.session != "" {
		req.Header.Set(sessionIDHeader, rq.session)
	}
	if rq.origin != "" {
		req.Header.Set("Origin", rq.origin)
	}
	for k, v := range rq.headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		e.t.Fatal(err)
	}
	return response{StatusCode: resp.StatusCode, Header: resp.Header}, string(b)
}

// open initializes a session as token and returns its id.
func (e *testEndpoint) open(token string) string {
	e.t.Helper()
	resp, body := e.do(request{token: token, body: initializeBody})
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("initialize: status %d: %s", resp.StatusCode, body)
	}
	id := resp.Header.Get(sessionIDHeader)
	if id == "" {
		e.t.Fatal("initialize response has no session id")
	}
	if resp, body := e.do(request{token: token, session: id, body: initializedBody}); resp.StatusCode != http.StatusAccepted {
		e.t.Fatalf("initialized notification: status %d: %s", resp.StatusCode, body)
	}
	return id
}

// waitOpen waits until the endpoint counts want sessions.
func (e *testEndpoint) waitOpen(want int) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := e.handler.sessions.open()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("open sessions = %d, want %d", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestHTTPRequiresConfig(t *testing.T) {
	if _, err := NewHTTPHandler(HTTPConfig{NewServer: newTestServer}); err == nil {
		t.Error("NewHTTPHandler accepted a config without an Authenticator")
	}
	if _, err := NewHTTPHandler(HTTPConfig{Authenticator: testAuth}); err == nil {
		t.Error("NewHTTPHandler accepted a config without NewServer")
	}
	for _, bad := range []string{"*", "null", "dash.example.com", "ftp://dash.example.com", "https://dash.example.com/path", "https://u:p@dash.example.com", "https://dash.example.com:99999"} {
		if _, err := NewHTTPHandler(HTTPConfig{Authenticator: testAuth, NewServer: newTestServer, AllowedOrigins: []string{bad}}); err == nil {
			t.Errorf("NewHTTPHandler accepted allowed origin %q", bad)
		}
	}
}

func TestHTTPAuth(t *testing.T) {
	e := startHTTP(t, HTTPConfig{})
	tests := []struct {
		name, auth string
		want       int
	}{
		{"correct token", "Bearer s3cret", http.StatusOK},
		{"scheme is case-insensitive", "bearer s3cret", http.StatusOK},
		// Five failures: the fifth is still answered 401.
		{"no header", "", http.StatusUnauthorized},
		{"wrong token", "Bearer nope", http.StatusUnauthorized},
		{"wrong scheme", "Basic s3cret", http.StatusUnauthorized},
		{"token only", "s3cret", http.StatusUnauthorized},
		{"empty bearer", "Bearer ", http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := e.do(request{headers: map[string]string{"Authorization": tc.auth}, body: initializeBody})
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.want == http.StatusUnauthorized && resp.Header.Get("WWW-Authenticate") == "" {
				t.Error("401 without WWW-Authenticate")
			}
		})
	}
}

// TestHTTPSDKClient drives the endpoint with the SDK's own client: the
// session works end to end and closing it frees its slot.
func TestHTTPSDKClient(t *testing.T) {
	e := startHTTP(t, HTTPConfig{})
	ctx := context.Background()
	transport := &mcp.StreamableClientTransport{
		Endpoint:   e.url,
		HTTPClient: &http.Client{Transport: bearerTransport("s3cret")},
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools.Tools) == 0 {
		t.Fatal("no tools")
	}
	e.waitOpen(1)
	if err := cs.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	e.waitOpen(0)
}

type bearerTransport string

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func TestHTTPThrottle(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)}
	e := startHTTP(t, HTTPConfig{now: clock.now})
	bad := request{token: "wrong-token-value", body: initializeBody}
	good := request{token: "s3cret", body: initializeBody}

	expect := func(rq request, status int, retryAfter string) {
		t.Helper()
		resp, body := e.do(rq)
		if resp.StatusCode != status {
			t.Fatalf("status = %d, want %d (%s)", resp.StatusCode, status, body)
		}
		if got := resp.Header.Get("Retry-After"); got != retryAfter {
			t.Fatalf("Retry-After = %q, want %q", got, retryAfter)
		}
	}

	for range throttleFreeFailures {
		expect(bad, http.StatusUnauthorized, "")
	}
	// Locked out for 1 s: even the right token is refused unchecked.
	expect(good, http.StatusTooManyRequests, "1")
	expect(bad, http.StatusTooManyRequests, "1")
	clock.advance(time.Second)
	// The next failure doubles the lockout.
	expect(bad, http.StatusUnauthorized, "")
	expect(bad, http.StatusTooManyRequests, "2")
	clock.advance(time.Second)
	expect(bad, http.StatusTooManyRequests, "1")
	clock.advance(time.Second)
	expect(bad, http.StatusUnauthorized, "")
	expect(bad, http.StatusTooManyRequests, "4")
	clock.advance(4 * time.Second)

	// A success resets the address: it gets its free failures back.
	expect(good, http.StatusOK, "")
	for range throttleFreeFailures {
		expect(bad, http.StatusUnauthorized, "")
	}
	expect(bad, http.StatusTooManyRequests, "1")

	// The lockout stops doubling at the cap.
	for range 20 {
		clock.advance(throttleMaxLockout)
		expect(bad, http.StatusUnauthorized, "")
	}
	expect(bad, http.StatusTooManyRequests, strconv.Itoa(int(throttleMaxLockout/time.Second)))

	// Failures are forgotten some time after the last one.
	clock.advance(throttleMemory)
	expect(bad, http.StatusUnauthorized, "")

	logs := e.logs.String()
	if !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "locking out address") {
		t.Errorf("no lockout warning logged:\n%s", logs)
	}
	if strings.Contains(logs, "wrong-token-value") || strings.Contains(logs, "s3cret") {
		t.Errorf("a token was logged:\n%s", logs)
	}
}

func TestThrottleMemoryBounded(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)}
	th := newThrottle(3, clock.now, slog.New(slog.DiscardHandler))
	lockOut := func(addr string) {
		for range throttleFreeFailures {
			th.fail(addr)
		}
	}
	lockOut("10.0.0.1")
	clock.advance(time.Millisecond)
	th.fail("10.0.0.2")
	clock.advance(time.Millisecond)
	th.fail("10.0.0.3")
	clock.advance(time.Millisecond)
	if _, locked := th.lockedOut("10.0.0.1"); !locked {
		t.Fatal("10.0.0.1 is not locked out")
	}
	// A fourth address evicts the one that failed least recently.
	th.fail("10.0.0.4")
	if n := len(th.byAddr); n != 3 || th.order.Len() != 3 {
		t.Fatalf("tracking %d addresses (list %d), want 3", n, th.order.Len())
	}
	if _, ok := th.byAddr["10.0.0.1"]; ok {
		t.Error("oldest address was not evicted")
	}
	// Expired records are dropped.
	clock.advance(throttleMemory)
	th.fail("10.0.0.5")
	if n := len(th.byAddr); n != 1 {
		t.Errorf("tracking %d addresses after expiry, want 1", n)
	}

	// The full-size cap holds too.
	big := newThrottle(throttleMaxAddrs, clock.now, slog.New(slog.DiscardHandler))
	for i := range throttleMaxAddrs + 100 {
		big.fail("192.0.2." + strconv.Itoa(i))
	}
	if n := len(big.byAddr); n != throttleMaxAddrs {
		t.Errorf("tracking %d addresses, want %d", n, throttleMaxAddrs)
	}
}

func TestClientAddr(t *testing.T) {
	for remote, want := range map[string]string{
		"192.0.2.1:1234":         "192.0.2.1",
		"[::1]:1234":             "::1",
		"[::ffff:192.0.2.1]:80":  "192.0.2.1",
		"[fe80::1%en0]:80":       "fe80::1",
		"not-an-address":         "not-an-address",
		"[2001:db8::1]:443":      "2001:db8::1",
		"[2001:DB8:0:0::1]:8582": "2001:db8::1",
	} {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, Path, nil)
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
		if got := clientAddr(r); got != want {
			t.Errorf("clientAddr(%q) = %q, want %q", remote, got, want)
		}
	}
}

func TestHTTPOrigin(t *testing.T) {
	e := startHTTP(t, HTTPConfig{AllowedOrigins: []string{"https://Dash.Example.com", "http://[2001:db8::7]:8080"}})
	tests := []struct {
		name, origin, secFetchSite string
		want                       int
	}{
		{"no origin", "", "", http.StatusOK},
		{"no origin, same-origin fetch", "", "same-origin", http.StatusOK},
		{"no origin, user-initiated", "", "none", http.StatusOK},
		{"no origin, cross-site fetch", "", "cross-site", http.StatusForbidden},
		{"no origin, same-site fetch", "", "same-site", http.StatusForbidden},
		{"localhost", "http://localhost:3000", "cross-site", http.StatusOK},
		{"localhost upper case", "HTTP://LOCALHOST", "", http.StatusOK},
		{"127.0.0.1", "http://127.0.0.1", "", http.StatusOK},
		{"127/8", "https://127.5.6.7:9000", "", http.StatusOK},
		{"::1", "http://[::1]:8080", "", http.StatusOK},
		{"allowed origin", "https://dash.example.com", "cross-site", http.StatusOK},
		{"allowed origin with default port", "https://dash.example.com:443", "", http.StatusOK},
		{"allowed IPv6 origin", "http://[2001:DB8::7]:8080", "", http.StatusOK},
		{"allowed host, other scheme", "http://dash.example.com", "", http.StatusForbidden},
		{"allowed host, other port", "https://dash.example.com:8443", "", http.StatusForbidden},
		{"other site", "https://evil.example", "cross-site", http.StatusForbidden},
		{"localhost lookalike", "http://localhost.evil.example", "", http.StatusForbidden},
		{"loopback lookalike", "http://127.0.0.1.evil.example", "", http.StatusForbidden},
		{"opaque origin", "null", "", http.StatusForbidden},
		{"garbage", "::::", "", http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := map[string]string{}
			if tc.secFetchSite != "" {
				h["Sec-Fetch-Site"] = tc.secFetchSite
			}
			resp, body := e.do(request{token: "s3cret", origin: tc.origin, headers: h, body: initializeBody})
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d (%s)", resp.StatusCode, tc.want, body)
			}
		})
	}
	if !strings.Contains(e.logs.String(), "refused cross-origin request") {
		t.Errorf("refused origin not logged:\n%s", e.logs.String())
	}
}

// TestHTTPOriginBeforeAuth checks that refused browser requests do not count
// as failed authentications, so a web page cannot lock the user out.
func TestHTTPOriginBeforeAuth(t *testing.T) {
	e := startHTTP(t, HTTPConfig{})
	for range 3 * throttleFreeFailures {
		resp, _ := e.do(request{token: "guess", origin: "https://evil.example", body: initializeBody})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.StatusCode)
		}
		resp, _ = e.do(request{method: http.MethodOptions, origin: "https://evil.example"})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("preflight status = %d, want 403", resp.StatusCode)
		}
	}
	if resp, _ := e.do(request{token: "s3cret", body: initializeBody}); resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

// TestHTTPOwnAddress checks same-origin requests sent to the server's own
// IP address, which a loopback test server cannot show.
func TestHTTPOwnAddress(t *testing.T) {
	h, err := NewHTTPHandler(HTTPConfig{Authenticator: testAuth, NewServer: newTestServer})
	if err != nil {
		t.Fatal(err)
	}
	local := &net.TCPAddr{IP: net.ParseIP("192.168.1.10"), Port: 8582}
	tests := []struct {
		name, host, origin string
		want               int
	}{
		{"own address", "192.168.1.10:8582", "http://192.168.1.10:8582", http.StatusOK},
		{"own address, default port", "192.168.1.10", "http://192.168.1.10:80", http.StatusOK},
		{"own address, other port", "192.168.1.10:8582", "http://192.168.1.10:9000", http.StatusForbidden},
		{"own address, other scheme", "192.168.1.10:8582", "https://192.168.1.10:8582", http.StatusForbidden},
		{"another address", "192.168.1.10:8582", "http://192.168.1.11:8582", http.StatusForbidden},
		{"same-origin IP that is not ours", "192.168.1.99:8582", "http://192.168.1.99:8582", http.StatusForbidden},
		{"same-origin DNS name", "homebridge.lan:8582", "http://homebridge.lan:8582", http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, Path, strings.NewReader(initializeBody))
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, net.Addr(local)))
			r.Host = tc.host
			r.RemoteAddr = "192.168.1.20:50000"
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "application/json, text/event-stream")
			r.Header.Set("Authorization", "Bearer s3cret")
			r.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Errorf("status = %d, want %d (%s)", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

// TestHTTPDNSRebinding checks that the SDK's DNS rebinding protection is
// still on: a loopback listener refuses a non-loopback Host.
func TestHTTPDNSRebinding(t *testing.T) {
	e := startHTTP(t, HTTPConfig{})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, e.url, strings.NewReader(initializeBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "attacker.example"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer s3cret")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", res.StatusCode)
	}
}

func TestHTTPSessionCap(t *testing.T) {
	e := startHTTP(t, HTTPConfig{MaxSessions: 2})
	a := e.open("s3cret")
	e.open("other-s3cret")
	e.waitOpen(2)

	resp, body := e.do(request{token: "s3cret", body: initializeBody})
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("third session: status %d, want 503 (%s)", resp.StatusCode, body)
	}
	// Requests within existing sessions still work at the cap.
	if resp, body := e.do(request{token: "s3cret", session: a, body: listToolsBody}); resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list at the cap: status %d (%s)", resp.StatusCode, body)
	}

	if resp, body := e.do(request{method: http.MethodDelete, token: "s3cret", session: a}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE: status %d (%s)", resp.StatusCode, body)
	}
	e.waitOpen(1)
	e.open("s3cret")
	e.waitOpen(2)

	// The deleted session is gone; the SDK answers 404 for it.
	if resp, _ := e.do(request{token: "s3cret", session: a, body: listToolsBody}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("deleted session: status %d, want 404", resp.StatusCode)
	}
}

// TestHTTPSessionCapConcurrent opens many sessions at once and checks the
// cap is never overshot.
func TestHTTPSessionCapConcurrent(t *testing.T) {
	const limit = 4
	e := startHTTP(t, HTTPConfig{MaxSessions: limit})
	var mu sync.Mutex
	codes := map[int]int{}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			resp, _ := e.do(request{token: "s3cret", body: initializeBody})
			mu.Lock()
			codes[resp.StatusCode]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if codes[http.StatusOK] != limit || codes[http.StatusServiceUnavailable] != 20-limit {
		t.Errorf("status counts = %v, want %d x 200 and %d x 503", codes, limit, 20-limit)
	}
	e.waitOpen(limit)
}

func TestHTTPFailedInitializeFreesSlot(t *testing.T) {
	e := startHTTP(t, HTTPConfig{MaxSessions: 1})
	// A POST without a session id that is not initialize gets no session.
	resp, body := e.do(request{token: "s3cret", body: listToolsBody})
	if resp.StatusCode == http.StatusServiceUnavailable {
		t.Fatalf("status 503 (%s)", body)
	}
	e.waitOpen(0)
	// A malformed body gets no session either.
	e.do(request{token: "s3cret", body: "{"})
	e.waitOpen(0)
	e.open("s3cret")
}

func TestHTTPIdleTimeoutFreesSlot(t *testing.T) {
	e := startHTTP(t, HTTPConfig{MaxSessions: 1, IdleTimeout: 100 * time.Millisecond})
	a := e.open("s3cret")
	if resp, _ := e.do(request{token: "s3cret", body: initializeBody}); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("second session: status %d, want 503", resp.StatusCode)
	}
	e.waitOpen(0)
	if _, known := e.handler.sessions.owner(a); known {
		t.Error("expired session is still bound")
	}
	if resp, _ := e.do(request{token: "s3cret", session: a, body: listToolsBody}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("expired session: status %d, want 404", resp.StatusCode)
	}
	e.open("s3cret")
}

func TestHTTPSessionBinding(t *testing.T) {
	e := startHTTP(t, HTTPConfig{})
	a := e.open("s3cret")

	// The same token keeps using its session.
	resp, body := e.do(request{token: "s3cret", session: a, body: listToolsBody})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "get_mcp_server_info") {
		t.Fatalf("owner tools/list: status %d (%s)", resp.StatusCode, body)
	}

	// Another valid token cannot use it, read from it or end it.
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		rq := request{method: method, token: "other-s3cret", session: a}
		if method == http.MethodPost {
			rq.body = listToolsBody
		}
		if resp, body := e.do(rq); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s by another token: status %d, want 403 (%s)", method, resp.StatusCode, body)
		}
	}
	if !strings.Contains(e.logs.String(), "another principal's session") {
		t.Errorf("hijack attempt not logged:\n%s", e.logs.String())
	}

	// The session survived the attempts.
	if resp, _ := e.do(request{token: "s3cret", session: a, body: listToolsBody}); resp.StatusCode != http.StatusOK {
		t.Errorf("owner after hijack attempts: status %d", resp.StatusCode)
	}

	// Unknown ids are left to the SDK.
	if resp, _ := e.do(request{token: "other-s3cret", session: "no-such-session", body: listToolsBody}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown session: status %d, want 404", resp.StatusCode)
	}
}

func TestNormaliseOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://Example.COM":     "https://example.com",
		"https://example.com:443": "https://example.com",
		"http://example.com:80":   "http://example.com",
		"http://example.com:443":  "http://example.com:443",
		"https://example.com/":    "https://example.com",
		"http://[::1]:80":         "http://[::1]",
		"http://[2001:DB8::1]:81": "http://[2001:db8::1]:81",
	} {
		got, _, ok := normaliseOrigin(in)
		if !ok || got != want {
			t.Errorf("normaliseOrigin(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}
