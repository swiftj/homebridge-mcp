package mcpserver

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
)

// Path is where the Streamable HTTP endpoint is served.
const Path = "/mcp"

// Defaults for HTTPConfig.
const (
	DefaultMaxSessions = 32
	DefaultIdleTimeout = 30 * time.Minute
)

// Bad-token throttling (docs/security.md, "Bad-token throttling").
const (
	// throttleFreeFailures is how many failed authentications an address
	// may make before it is locked out.
	throttleFreeFailures = 5
	// throttleFirstLockout is the lockout after the last free failure; each
	// further failure doubles it, up to throttleMaxLockout.
	throttleFirstLockout = time.Second
	throttleMaxLockout   = 5 * time.Minute
	// throttleMemory is how long an address's failures are remembered
	// after its last failure. It is longer than the longest lockout.
	throttleMemory = 15 * time.Minute
	// throttleMaxAddrs caps the addresses tracked at once; the address
	// that failed least recently is forgotten first.
	throttleMaxAddrs = 4096
)

// sessionIDHeader is the header the MCP Streamable HTTP transport carries
// the session id in.
const sessionIDHeader = "Mcp-Session-Id"

// HTTPConfig configures the Streamable HTTP endpoint.
type HTTPConfig struct {
	// Authenticator checks bearer tokens. Required.
	Authenticator auth.Authenticator
	// NewServer builds the MCP server for a new session opened by p.
	// Required.
	NewServer func(p auth.Principal) *mcp.Server
	// AllowedOrigins are browser origins allowed besides loopback and the
	// server's own addresses, e.g. "https://dash.example.com".
	AllowedOrigins []string
	// MaxSessions caps concurrent sessions. Zero means DefaultMaxSessions.
	MaxSessions int
	// IdleTimeout closes sessions without requests for this long. Zero
	// means DefaultIdleTimeout.
	IdleTimeout time.Duration
	// Logger receives security events (refused origins, throttled
	// addresses). Nil discards them.
	Logger *slog.Logger
	// Metrics, when set, is served at MetricsPath behind the same
	// throttling, origin and bearer checks, for a token of any scope.
	// MetricsPublic serves it without a token (the caller allows that only
	// on a loopback listener); throttling and the origin check still apply.
	Metrics       http.Handler
	MetricsPublic bool

	// now is the clock bad-token throttling uses. Nil means time.Now.
	// Tests set it.
	now func() time.Time
}

type requestKey struct{}

// requestInfo is what the checks in front of the SDK learned about a
// request, for the SDK's getServer callback.
type requestInfo struct {
	principal auth.Principal
	// ns is the session reservation of a new-session request, else nil.
	ns *newSession
}

// withRequestInfo returns r carrying info.
func withRequestInfo(r *http.Request, info requestInfo) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), requestKey{}, info))
}

// principalFrom returns the principal the request authenticated as.
func principalFrom(ctx context.Context) (auth.Principal, bool) {
	info, ok := ctx.Value(requestKey{}).(requestInfo)
	return info.principal, ok
}

// NewHTTPHandler serves MCP over Streamable HTTP at [Path].
//
// Every request goes through these checks, in order:
//
//  1. Bad-token throttling: an address locked out after repeated failed
//     authentications gets 429 with Retry-After, before its token is looked
//     at.
//  2. Origin: a browser request from an origin that is not loopback, not
//     the server's own address and not in AllowedOrigins gets 403. This
//     runs before authentication so that a web page cannot lock the user's
//     own address out by sending bad tokens from the user's browser, and so
//     that CORS preflights (which carry no token) are not counted as
//     failures.
//  3. Bearer token: a missing or wrong token gets 401 and counts as a
//     failure for the client address; a good one clears the address.
//  4. Sessions: a request for a session opened by another principal gets
//     403; a request that would open a session beyond MaxSessions gets 503.
//
// Each new session gets its own server built for the token's principal.
func NewHTTPHandler(cfg HTTPConfig) (http.Handler, error) {
	if cfg.Authenticator == nil || cfg.NewServer == nil {
		return nil, errors.New("mcpserver: HTTPConfig needs an Authenticator and NewServer")
	}
	origins, err := newOriginPolicy(cfg.AllowedOrigins)
	if err != nil {
		return nil, err
	}
	idle := cfg.IdleTimeout
	if idle <= 0 {
		idle = DefaultIdleTimeout
	}
	maxSessions := cfg.MaxSessions
	if maxSessions <= 0 {
		maxSessions = DefaultMaxSessions
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	now := cfg.now
	if now == nil {
		now = time.Now
	}

	h := &httpHandler{
		auth:     cfg.Authenticator,
		origins:  origins,
		throttle: newThrottle(throttleMaxAddrs, now, log),
		sessions: newSessionTracker(maxSessions),
		log:      log,
	}
	// The SDK keeps its DNS rebinding protection (a request that reaches a
	// loopback listener with a non-loopback Host is refused with 403); it is
	// not disabled here. Its own cross-origin option is deprecated and left
	// unset: h.origins replaces it.
	h.sdk = mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p, ok := principalFrom(r.Context())
		if !ok {
			return nil
		}
		s := cfg.NewServer(p)
		if info, _ := r.Context().Value(requestKey{}).(requestInfo); info.ns != nil {
			h.sessions.setServer(info.ns, s)
		}
		return s
	}, &mcp.StreamableHTTPOptions{SessionTimeout: idle})

	mux := http.NewServeMux()
	mux.Handle(Path, h)
	if cfg.Metrics != nil {
		mux.Handle(MetricsPath, &metricsGate{h: h, next: cfg.Metrics, public: cfg.MetricsPublic})
	}
	return mux, nil
}

// metricsGate puts /metrics behind the handler's throttling, origin and
// bearer checks.
type metricsGate struct {
	h      *httpHandler
	next   http.Handler
	public bool
}

func (g *metricsGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	addr := clientAddr(r)
	if wait, locked := g.h.throttle.lockedOut(addr); locked {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
		http.Error(w, "too many failed authentications; retry later", http.StatusTooManyRequests)
		return
	}
	if _, ok := g.h.origins.allow(r); !ok {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return
	}
	if !g.public {
		if _, ok := bearerPrincipal(g.h.auth, r); !ok {
			g.h.throttle.fail(addr)
			w.Header().Set("WWW-Authenticate", `Bearer realm="homebridge-mcp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		g.h.throttle.succeed(addr)
	}
	g.next.ServeHTTP(w, r)
}

// httpHandler applies the security checks in front of the SDK's handler.
type httpHandler struct {
	auth     auth.Authenticator
	origins  *originPolicy
	throttle *throttle
	sessions *sessionTracker
	log      *slog.Logger
	sdk      http.Handler
}

func (h *httpHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	addr := clientAddr(r)

	if wait, locked := h.throttle.lockedOut(addr); locked {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
		http.Error(w, "too many failed authentications; retry later", http.StatusTooManyRequests)
		return
	}

	if why, ok := h.origins.allow(r); !ok {
		h.log.Warn("refused cross-origin request",
			"addr", addr, "origin", r.Header.Get("Origin"),
			"secFetchSite", r.Header.Get("Sec-Fetch-Site"), "reason", why)
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return
	}

	p, ok := bearerPrincipal(h.auth, r)
	if !ok {
		h.throttle.fail(addr)
		w.Header().Set("WWW-Authenticate", `Bearer realm="homebridge-mcp"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	h.throttle.succeed(addr)

	if id := r.Header.Get(sessionIDHeader); id != "" {
		// Unknown ids are left to the SDK, which answers 404 so the client
		// starts a new session.
		if owner, known := h.sessions.owner(id); known && owner != p.Name {
			h.log.Warn("refused request for another principal's session",
				"addr", addr, "principal", p.Name, "owner", owner)
			http.Error(w, "session belongs to another token", http.StatusForbidden)
			return
		}
		h.sdk.ServeHTTP(w, withRequestInfo(r, requestInfo{principal: p}))
		return
	}
	if r.Method != http.MethodPost {
		// GET and DELETE without a session id never open a session; the SDK
		// answers them with 400.
		h.sdk.ServeHTTP(w, withRequestInfo(r, requestInfo{principal: p}))
		return
	}

	ns, ok := h.sessions.reserve(p.Name)
	if !ok {
		h.log.Warn("refused new session: session limit reached", "addr", addr, "principal", p.Name)
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many open sessions; close one or retry later", http.StatusServiceUnavailable)
		return
	}
	defer h.sessions.settle(ns)
	h.sdk.ServeHTTP(&sessionCapture{ResponseWriter: w, tracker: h.sessions, ns: ns},
		withRequestInfo(r, requestInfo{principal: p, ns: ns}))
}

// bearerPrincipal returns the principal of the request's bearer token.
func bearerPrincipal(a auth.Authenticator, r *http.Request) (auth.Principal, bool) {
	scheme, presented, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return auth.Principal{}, false
	}
	return a.Authenticate(strings.TrimSpace(presented))
}

// clientAddr is the address bad-token throttling counts failures against:
// the IP of the connection's peer. X-Forwarded-For and similar headers are
// ignored because any client can set them.
func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.WithZone("").Unmap().String()
	}
	return host
}

// retryAfterSeconds rounds a wait up to whole seconds, at least 1.
func retryAfterSeconds(d time.Duration) int {
	s := int((d + time.Second - 1) / time.Second)
	return max(s, 1)
}

// ---- Origin policy --------------------------------------------------------

// originPolicy decides which browser requests are allowed (docs/security.md,
// "Origin checks"). Requests without an Origin header come from non-browser
// clients and are allowed, unless Sec-Fetch-Site shows a browser sent them
// from another site.
type originPolicy struct {
	allowed map[string]bool // normalised scheme://host[:port]
}

func newOriginPolicy(origins []string) (*originPolicy, error) {
	p := &originPolicy{allowed: make(map[string]bool, len(origins))}
	for _, o := range origins {
		n, _, ok := normaliseOrigin(o)
		if !ok {
			return nil, fmt.Errorf("mcpserver: allowed origin %q is not of the form scheme://host[:port]", o)
		}
		p.allowed[n] = true
	}
	return p, nil
}

// allow reports whether r may proceed and, if not, why.
func (p *originPolicy) allow(r *http.Request) (string, bool) {
	origin := r.Header.Get("Origin")
	if origin == "" {
		// Browsers send Origin on every cross-origin fetch and on every
		// POST, so a request without it is either from a non-browser client
		// or a same-origin or user-initiated browser request. Sec-Fetch-Site
		// catches the rest.
		switch r.Header.Get("Sec-Fetch-Site") {
		case "", "same-origin", "none":
			return "", true
		}
		return "Sec-Fetch-Site shows a request from another site", false
	}
	n, host, ok := normaliseOrigin(origin)
	if !ok {
		return "malformed or opaque origin", false
	}
	if isLoopbackHost(host) {
		return "", true
	}
	if p.allowed[n] {
		return "", true
	}
	if isOwnOrigin(r, n, host) {
		return "", true
	}
	return "origin is not loopback, the server's own address or an allowed origin", false
}

// isOwnOrigin reports whether origin (normalised, with hostname host) is the
// server's own address: the same scheme and Host the request was sent to,
// where that Host is the IP address the connection arrived on. A DNS name is
// not enough, even when it matches Host, because under DNS rebinding an
// attacker's name points at this server and its pages are then
// "same-origin"; names must be listed in AllowedOrigins instead.
func isOwnOrigin(r *http.Request, origin, host string) bool {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	self, _, ok := normaliseOrigin(scheme + "://" + r.Host)
	if !ok || self != origin {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || local == nil {
		return false
	}
	lhost, _, err := net.SplitHostPort(local.String())
	if err != nil {
		return false
	}
	lip, err := netip.ParseAddr(lhost)
	if err != nil {
		return false
	}
	return lip.WithZone("").Unmap() == ip.WithZone("").Unmap()
}

// normaliseOrigin returns origin as lowercase scheme://host[:port] with the
// scheme's default port dropped, and its hostname (IPv6 without brackets).
// Only http and https origins without path, query or credentials are
// accepted; "null" and other opaque origins are not.
func normaliseOrigin(origin string) (normalised, hostname string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || u.Opaque != "" {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	hostname = strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", "", false
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "", "", false
		}
	}
	h := hostname
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	if port != "" {
		h += ":" + port
	}
	return scheme + "://" + h, hostname, true
}

// isLoopbackHost reports whether hostname is localhost or a loopback IP
// (127.0.0.0/8, ::1, or an IPv4-mapped loopback).
func isLoopbackHost(hostname string) bool {
	if hostname == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(hostname)
	return err == nil && ip.Unmap().IsLoopback()
}

// ---- Bad-token throttling -------------------------------------------------

// throttle counts failed authentications per client address and locks out
// addresses that fail too often. Its memory is bounded: records expire
// throttleMemory after their last failure, and at most max addresses are
// tracked, the least recently failed being forgotten first.
type throttle struct {
	mu     sync.Mutex
	now    func() time.Time
	log    *slog.Logger
	max    int
	order  *list.List // of *addrRecord, least recently failed first
	byAddr map[string]*list.Element
}

type addrRecord struct {
	addr     string
	failures int
	last     time.Time // time of the last failure
	until    time.Time // end of the current lockout, if any
}

func newThrottle(maxAddrs int, now func() time.Time, log *slog.Logger) *throttle {
	return &throttle{now: now, log: log, max: maxAddrs, order: list.New(), byAddr: make(map[string]*list.Element)}
}

// lockedOut reports whether addr is locked out and for how much longer.
func (t *throttle) lockedOut(addr string) (time.Duration, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.pruneLocked(now)
	e, ok := t.byAddr[addr]
	if !ok {
		return 0, false
	}
	rec := e.Value.(*addrRecord)
	if now.Before(rec.until) {
		return rec.until.Sub(now), true
	}
	return 0, false
}

// fail records a failed authentication from addr and starts or extends its
// lockout once it has used up its free failures.
func (t *throttle) fail(addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.pruneLocked(now)
	var rec *addrRecord
	if e, ok := t.byAddr[addr]; ok {
		rec = e.Value.(*addrRecord)
		t.order.MoveToBack(e)
	} else {
		for t.order.Len() >= t.max {
			t.removeLocked(t.order.Front())
		}
		rec = &addrRecord{addr: addr}
		t.byAddr[addr] = t.order.PushBack(rec)
	}
	rec.failures++
	rec.last = now
	if rec.failures < throttleFreeFailures {
		return
	}
	lockout := throttleMaxLockout
	if shift := rec.failures - throttleFreeFailures; shift < 20 {
		lockout = min(throttleFirstLockout<<shift, throttleMaxLockout)
	}
	rec.until = now.Add(lockout)
	t.log.Warn("locking out address after failed authentications",
		"addr", addr, "failures", rec.failures, "lockout", lockout)
}

// succeed forgets addr's failures.
func (t *throttle) succeed(addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.byAddr[addr]; ok {
		t.removeLocked(e)
	}
}

// pruneLocked drops records whose last failure is older than
// throttleMemory. The list is in failure order, so it stops at the first
// record still remembered.
func (t *throttle) pruneLocked(now time.Time) {
	for e := t.order.Front(); e != nil; e = t.order.Front() {
		rec := e.Value.(*addrRecord)
		if now.Sub(rec.last) < throttleMemory || now.Before(rec.until) {
			return
		}
		t.removeLocked(e)
	}
}

func (t *throttle) removeLocked(e *list.Element) {
	delete(t.byAddr, e.Value.(*addrRecord).addr)
	t.order.Remove(e)
}

// ---- Sessions -------------------------------------------------------------

// sessionTracker counts open sessions against the cap and remembers which
// principal opened each one.
//
// How sessions are counted: a POST without a session id reserves a slot
// before it reaches the SDK, so concurrent new-session requests cannot
// overshoot the cap. The SDK builds the session's server through the
// getServer callback, which records the server against the reservation.
// When the SDK writes the response headers carrying Mcp-Session-Id, the
// session is found in that server's Sessions() and bound to the principal
// before the client can see the id. After the SDK returns, any other
// session the server holds is adopted the same way, and a reservation that
// produced no session is released. Each adopted session has a goroutine
// waiting on ServerSession.Wait, which returns once the session's
// connection is closed, whatever closed it: DELETE, the SDK's idle
// timeout, a failed initialization, or keepalive failure. The goroutine
// then calls Close (idempotent) so the SDK drops the session too, and frees
// the slot and the binding.
type sessionTracker struct {
	mu     sync.Mutex
	max    int
	active int               // reserved slots plus live sessions
	owners map[string]string // session id -> principal name
}

// newSession is one new-session request's reservation.
type newSession struct {
	principal string
	server    *mcp.Server
	adopted   map[*mcp.ServerSession]bool
}

func newSessionTracker(maxSessions int) *sessionTracker {
	return &sessionTracker{max: maxSessions, owners: make(map[string]string)}
}

// reserve takes a slot for a new session, or reports that none is free.
func (t *sessionTracker) reserve(principal string) (*newSession, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active >= t.max {
		return nil, false
	}
	t.active++
	return &newSession{principal: principal, adopted: make(map[*mcp.ServerSession]bool)}, true
}

func (t *sessionTracker) setServer(ns *newSession, s *mcp.Server) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ns.server = s
}

// owner returns the principal that opened session id, if it is open.
func (t *sessionTracker) owner(id string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p, ok := t.owners[id]
	return p, ok
}

// adoptID binds the session with id from ns's server to ns's principal.
func (t *sessionTracker) adoptID(ns *newSession, id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ns.server == nil {
		return
	}
	for ss := range ns.server.Sessions() {
		if ss.ID() == id {
			t.adoptLocked(ns, ss)
		}
	}
}

// settle adopts any session ns's server still holds and releases the
// reservation if no session came of it.
func (t *sessionTracker) settle(ns *newSession) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ns.server != nil {
		for ss := range ns.server.Sessions() {
			t.adoptLocked(ns, ss)
		}
	}
	if len(ns.adopted) == 0 {
		t.active--
	}
}

func (t *sessionTracker) adoptLocked(ns *newSession, ss *mcp.ServerSession) {
	if ns.adopted[ss] {
		return
	}
	if len(ns.adopted) > 0 {
		// The reservation covers one session; NewServer returning a
		// shared server could expose more.
		t.active++
	}
	ns.adopted[ss] = true
	id := ss.ID()
	if id != "" {
		t.owners[id] = ns.principal
	}
	go func() {
		_ = ss.Wait()
		_ = ss.Close()
		t.mu.Lock()
		defer t.mu.Unlock()
		if id != "" {
			delete(t.owners, id)
		}
		t.active--
	}()
}

// open returns the number of reserved and open sessions.
func (t *sessionTracker) open() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.active
}

// sessionCapture binds a new session as soon as the SDK sets its
// Mcp-Session-Id response header, before the client can read the id.
type sessionCapture struct {
	http.ResponseWriter
	tracker *sessionTracker
	ns      *newSession
	seen    bool
}

func (c *sessionCapture) capture() {
	if c.seen {
		return
	}
	c.seen = true
	if id := c.Header().Get(sessionIDHeader); id != "" {
		c.tracker.adoptID(c.ns, id)
	}
}

func (c *sessionCapture) WriteHeader(code int) {
	c.capture()
	c.ResponseWriter.WriteHeader(code)
}

func (c *sessionCapture) Write(b []byte) (int, error) {
	c.capture()
	return c.ResponseWriter.Write(b)
}

// FlushError commits the headers, so it captures the session id first.
func (c *sessionCapture) FlushError() error {
	c.capture()
	return http.NewResponseController(c.ResponseWriter).Flush()
}

// Flush is FlushError for callers that use http.Flusher.
func (c *sessionCapture) Flush() { _ = c.FlushError() }

// Unwrap lets http.ResponseController reach the underlying writer.
func (c *sessionCapture) Unwrap() http.ResponseWriter { return c.ResponseWriter }
