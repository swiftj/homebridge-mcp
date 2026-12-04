package hbui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultTimeout = 30 * time.Second
	// maxErrorBody bounds the response body kept in an APIError.
	maxErrorBody = 2 << 10
	// maxJSONBody bounds a decoded JSON response, so a broken UI cannot exhaust memory.
	maxJSONBody = 32 << 20
	// minScrubLen is the shortest secret scrubbed from error text; shorter
	// strings would mangle ordinary words.
	minScrubLen = 4
	redacted    = "[REDACTED]"
)

// Config configures a Client.
type Config struct {
	// URL of the Homebridge UI, e.g. http://127.0.0.1:8581. Required.
	URL string
	// Token is a UI API token. When set, Username and Password are not used
	// and the token is never refreshed.
	Token string
	// Username and Password log in through POST /api/auth/login when Token is empty.
	Username string
	Password string
	// Timeout bounds each request. Zero means 30 seconds.
	Timeout time.Duration
	// HTTPClient sends the requests. Nil means a client with no timeout of
	// its own (Timeout applies per request).
	HTTPClient *http.Client
}

// Client talks to the Homebridge UI REST API. It is safe for concurrent use.
type Client struct {
	base        string // URL without trailing slashes
	host        string // host[:port], for messages
	insecure    bool   // plain http to a non-local host
	staticToken string
	username    string
	password    string
	timeout     time.Duration
	hc          *http.Client

	mu sync.Mutex
	// token is the current session token (login mode); gen counts its
	// replacements so a caller holding a stale token can tell whether someone
	// else has already renewed it.
	token   string
	gen     uint64
	renewal *renewal
}

// renewal is an in-flight login or refresh shared by concurrent callers.
type renewal struct {
	done chan struct{}
	err  error
}

// New validates cfg and returns a client. It does not contact Homebridge.
func New(cfg Config) (*Client, error) {
	raw := strings.TrimSpace(cfg.URL)
	if raw == "" {
		return nil, errors.New("hbui: Homebridge UI URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("hbui: Homebridge UI URL is not a valid URL: %q", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("hbui: Homebridge UI URL must use http or https, got %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("hbui: Homebridge UI URL has no host: %q", raw)
	}
	if u.User != nil {
		// Credentials in the URL would end up in every error message.
		return nil, errors.New("hbui: Homebridge UI URL must not contain credentials; use the token or username and password settings")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("hbui: Homebridge UI URL must not have a query or fragment")
	}
	if cfg.Token == "" {
		if cfg.Username == "" {
			return nil, errors.New("hbui: a Homebridge UI token, or a username and password, is required (username is missing)")
		}
		if cfg.Password == "" {
			return nil, errors.New("hbui: a Homebridge UI token, or a username and password, is required (password is missing)")
		}
	}
	if cfg.Timeout < 0 {
		return nil, fmt.Errorf("hbui: timeout must be positive, got %s", cfg.Timeout)
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{}
	}
	return &Client{
		base:        strings.TrimRight(raw, "/"),
		host:        u.Host,
		insecure:    insecureTransport(u),
		staticToken: cfg.Token,
		username:    cfg.Username,
		password:    cfg.Password,
		timeout:     timeout,
		hc:          hc,
	}, nil
}

// TransportWarning returns a warning to log at startup when credentials would
// cross the network unencrypted (plain http to a host that is not loopback,
// private-range, or .local), and "" otherwise.
func (c *Client) TransportWarning() string {
	if !c.insecure {
		return ""
	}
	return fmt.Sprintf("the Homebridge UI URL uses plain http to a non-local host (%s); Homebridge credentials will be sent unencrypted", c.host)
}

func insecureTransport(u *url.URL) bool {
	if u.Scheme != "http" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		if addr.IsLoopback() || addr.IsPrivate() {
			return false
		}
	}
	return true
}

// HomebridgeStatus is GET /api/status/homebridge.
func (c *Client) HomebridgeStatus(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	return out, c.getJSON(ctx, "/api/status/homebridge", &out)
}

// ServerInformation is GET /api/status/server-information.
func (c *Client) ServerInformation(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	return out, c.getJSON(ctx, "/api/status/server-information", &out)
}

// SystemMetric is GET /api/status/<metric>, returned undecoded.
func (c *Client) SystemMetric(ctx context.Context, metric SystemMetric) (json.RawMessage, error) {
	switch metric {
	case MetricCPU, MetricRAM, MetricNetwork, MetricUptime:
	default:
		return nil, fmt.Errorf("hbui: unknown system metric %q", string(metric))
	}
	var out json.RawMessage
	return out, c.getJSON(ctx, "/api/status/"+string(metric), &out)
}

// Accessories is GET /api/accessories.
func (c *Client) Accessories(ctx context.Context) ([]Accessory, error) {
	var out []Accessory
	return out, c.getJSON(ctx, "/api/accessories", &out)
}

// Accessory is GET /api/accessories/{uniqueId}.
func (c *Client) Accessory(ctx context.Context, uniqueID string) (Accessory, error) {
	if uniqueID == "" {
		return Accessory{}, errors.New("hbui: accessory uniqueId is required")
	}
	var out Accessory
	return out, c.getJSON(ctx, "/api/accessories/"+url.PathEscape(uniqueID), &out)
}

// AccessoryLayout is GET /api/accessories/layout.
func (c *Client) AccessoryLayout(ctx context.Context) ([]Room, error) {
	var out []Room
	return out, c.getJSON(ctx, "/api/accessories/layout", &out)
}

// LogTail streams GET /api/platform-tools/hb-service/log/download and keeps
// only its last maxBytes. colour asks the UI to keep ANSI colour codes
// (?colour=yes), the only place Homebridge shows a line's level.
func (c *Client) LogTail(ctx context.Context, maxBytes int, colour bool) (LogTail, error) {
	if maxBytes <= 0 {
		return LogTail{}, fmt.Errorf("hbui: maxBytes must be positive, got %d", maxBytes)
	}
	path := "/api/platform-tools/hb-service/log/download"
	if colour {
		path += "?colour=yes"
	}
	resp, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return LogTail{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	tail, total, err := readTail(resp.Body, maxBytes)
	if err != nil {
		return LogTail{}, c.transportError(ctx, http.MethodGet, path, err)
	}
	truncated := total > int64(maxBytes)
	if truncated {
		// The cut may fall inside a multi-byte character; drop its remains.
		for i := 0; i < utf8.UTFMax && len(tail) > 0 && !utf8.RuneStart(tail[0]); i++ {
			tail = tail[1:]
		}
	}
	return LogTail{Text: string(tail), Truncated: truncated}, nil
}

// readTail reads r to the end and returns its last maxBytes and its total
// length. Memory stays below about twice maxBytes whatever r's length.
func readTail(r io.Reader, maxBytes int) ([]byte, int64, error) {
	chunk := make([]byte, 32<<10)
	var buf []byte
	var total int64
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			total += int64(n)
			data := chunk[:n]
			if len(data) >= maxBytes {
				// This chunk alone covers the tail.
				buf = append(buf[:0], data[len(data)-maxBytes:]...)
			} else {
				if len(buf)+len(data) > 2*maxBytes {
					keep := maxBytes - len(data)
					copy(buf, buf[len(buf)-keep:])
					buf = buf[:keep]
				}
				buf = append(buf, data...)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, total, err
		}
	}
	if len(buf) > maxBytes {
		buf = buf[len(buf)-maxBytes:]
	}
	return buf, total, nil
}

// ── Transport ───────────────────────────────────────────────────

// getJSON sends an authenticated GET and decodes the JSON answer into v.
func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	resp, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return c.decode(ctx, resp, http.MethodGet, path, v)
}

func (c *Client) decode(ctx context.Context, resp *http.Response, method, path string, v any) error {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody+1))
	if err != nil {
		return c.transportError(ctx, method, path, err)
	}
	if len(data) > maxJSONBody {
		return fmt.Errorf("response from Homebridge to %s %s is larger than %d MiB", method, path, maxJSONBody>>20)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("invalid JSON from Homebridge (%s %s): %w", method, path, err)
	}
	return nil
}

// do sends an authenticated request. In login mode a 401 renews the session
// (refresh, else a full login) and retries once. A non-2xx answer becomes an
// *APIError. On success the caller closes the body.
func (c *Client) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	token, gen, err := c.currentToken(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := c.send(ctx, method, path, body, token)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.staticToken == "" {
		discard(resp)
		if err := c.renew(ctx, gen); err != nil {
			return nil, err
		}
		if token, _, err = c.currentToken(ctx); err != nil {
			return nil, err
		}
		if resp, err = c.send(ctx, method, path, body, token); err != nil {
			return nil, err
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, c.apiError(resp, method, path)
	}
	return resp, nil
}

// send performs one HTTP request bounded by the client timeout. The returned
// body cancels the timeout when closed.
func (c *Client) send(ctx context.Context, method, path string, body []byte, token string) (*http.Response, error) {
	rctx, cancel := context.WithTimeout(ctx, c.timeout)
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(rctx, method, c.base+path, rd)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("hbui: cannot build request %s %s: %w", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		cancel()
		return nil, c.transportError(ctx, method, path, err)
	}
	resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// transportError turns a network failure into a readable error naming the
// method and path. ctx is the caller's context, not the per-request one, so
// the caller giving up is told apart from Homebridge being slow.
func (c *Client) transportError(ctx context.Context, method, path string, err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		err = uerr.Err // url.Error repeats the whole URL; the message names it already
	}
	if cerr := ctx.Err(); cerr != nil {
		// The caller gave up (or its own deadline passed), not our timeout.
		return fmt.Errorf("request to Homebridge cancelled (%s %s): %w", method, path, cerr)
	}
	var nerr interface{ Timeout() bool }
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &nerr) && nerr.Timeout()) {
		return fmt.Errorf("no answer from Homebridge within %s (%s %s): %w", c.timeout, method, path, context.DeadlineExceeded)
	}
	return fmt.Errorf("cannot reach Homebridge at %s (%s %s): %s", c.base, method, path, c.scrub(err.Error()))
}

func (c *Client) apiError(resp *http.Response, method, path string) *APIError {
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody+1))
	body := string(data)
	if len(data) > maxErrorBody {
		body = strings.ToValidUTF8(string(data[:maxErrorBody]), "") + "… (truncated)"
	}
	return &APIError{Status: resp.StatusCode, Method: method, Path: path, Body: c.scrub(body)}
}

// discard drains a little of an unwanted body, so the connection can be
// reused, and closes it.
func discard(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

// scrub removes this client's credentials from text that goes into an error.
func (c *Client) scrub(s string) string {
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	for _, secret := range []string{c.password, c.staticToken, token} {
		if len(secret) >= minScrubLen {
			s = strings.ReplaceAll(s, secret, redacted)
		}
	}
	return s
}

// ── Authentication ──────────────────────────────────────────────

// currentToken returns the token to send and its generation, logging in
// first if there is no session yet.
func (c *Client) currentToken(ctx context.Context) (string, uint64, error) {
	if c.staticToken != "" {
		return c.staticToken, 0, nil
	}
	for {
		c.mu.Lock()
		token, gen := c.token, c.gen
		c.mu.Unlock()
		if token != "" {
			return token, gen, nil
		}
		if err := c.renew(ctx, gen); err != nil {
			return "", 0, err
		}
	}
}

// renew replaces the token of generation stale. Concurrent callers share one
// renewal, and a caller whose token another caller has already replaced
// returns at once.
func (c *Client) renew(ctx context.Context, stale uint64) error {
	c.mu.Lock()
	if c.gen != stale {
		c.mu.Unlock()
		return nil
	}
	r := c.renewal
	if r == nil {
		r = &renewal{done: make(chan struct{})}
		c.renewal = r
		old := c.token
		// The renewal outlives a caller that gives up, since others may be
		// waiting on it; each of its requests is still bounded by the timeout.
		go c.runRenewal(context.WithoutCancel(ctx), r, old)
	}
	c.mu.Unlock()
	select {
	case <-r.done:
		return r.err
	case <-ctx.Done():
		return fmt.Errorf("waiting for the Homebridge login: %w", ctx.Err())
	}
}

func (c *Client) runRenewal(ctx context.Context, r *renewal, old string) {
	token, err := "", error(nil)
	if old != "" {
		token, err = c.refresh(ctx, old)
	}
	if old == "" || err != nil {
		token, err = c.login(ctx)
	}
	c.mu.Lock()
	if err == nil {
		c.token = token
		c.gen++
	}
	r.err = err
	c.renewal = nil
	c.mu.Unlock()
	close(r.done)
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
}

func (c *Client) login(ctx context.Context) (string, error) {
	const path = "/api/auth/login"
	body, err := json.Marshal(map[string]string{"username": c.username, "password": c.password})
	if err != nil {
		return "", fmt.Errorf("hbui: cannot encode login request: %w", err)
	}
	token, err := c.tokenRequest(ctx, path, body, "")
	if err != nil {
		return "", fmt.Errorf("logging in to Homebridge: %w", err)
	}
	return token, nil
}

func (c *Client) refresh(ctx context.Context, old string) (string, error) {
	return c.tokenRequest(ctx, "/api/auth/refresh", []byte("{}"), old)
}

func (c *Client) tokenRequest(ctx context.Context, path string, body []byte, bearer string) (string, error) {
	resp, err := c.send(ctx, http.MethodPost, path, body, bearer)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", c.apiError(resp, http.MethodPost, path)
	}
	defer func() { _ = resp.Body.Close() }()
	var tr tokenResponse
	if err := c.decode(ctx, resp, http.MethodPost, path, &tr); err != nil {
		return "", err
	}
	if tr.AccessToken == "" {
		return "", fmt.Errorf("no access_token in the Homebridge answer to POST %s", path)
	}
	return tr.AccessToken, nil
}
