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
	// TokenSource supplies the bearer tokens, for example service tokens.
	// When it is set, Username and Password must be empty.
	TokenSource TokenSource
	// Username and Password log in through POST /api/auth/login when
	// TokenSource is nil. Use a dedicated Homebridge UI user.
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
	base     string // URL without trailing slashes
	host     string // host[:port], for messages
	insecure bool   // plain http to a non-local host
	src      TokenSource
	password string // scrubbed from errors; empty with an external TokenSource
	timeout  time.Duration
	hc       *http.Client

	mu sync.Mutex
	// sent holds the last tokens this client sent, newest first, so they can
	// be scrubbed from error text.
	sent [2]string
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
		return nil, errors.New("hbui: Homebridge UI URL must not contain credentials; use the username and password settings or a token source")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("hbui: Homebridge UI URL must not have a query or fragment")
	}
	if cfg.TokenSource != nil {
		if cfg.Username != "" || cfg.Password != "" {
			return nil, errors.New("hbui: give either a token source or a username and password, not both")
		}
	} else {
		if cfg.Username == "" {
			return nil, errors.New("hbui: a token source, or a username and password, is required (username is missing)")
		}
		if cfg.Password == "" {
			return nil, errors.New("hbui: a token source, or a username and password, is required (password is missing)")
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
	c := &Client{
		base:     strings.TrimRight(raw, "/"),
		host:     u.Host,
		insecure: insecureTransport(u),
		src:      cfg.TokenSource,
		timeout:  timeout,
		hc:       hc,
	}
	if c.src == nil {
		c.password = cfg.Password
		c.src = newLoginSource(c, cfg.Username, cfg.Password)
	}
	return c, nil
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
	case MetricCPU, MetricRAM, MetricNetwork, MetricUptime, MetricHomebridgeVersion:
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

// do sends an authenticated request. A 401 invalidates the token and, if
// the token source then offers a different one, retries once with it. A
// non-2xx answer becomes an *APIError. On success the caller closes the body.
func (c *Client) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	token, err := c.token(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := c.send(ctx, method, path, body, token)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		c.src.Invalidate(token)
		next, err := c.token(ctx)
		if err != nil {
			discard(resp)
			return nil, err
		}
		if next != token {
			discard(resp)
			if resp, err = c.send(ctx, method, path, body, next); err != nil {
				return nil, err
			}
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

// token asks the token source for a token and remembers it for scrubbing. A
// source's error is passed on with any credential in its text removed.
func (c *Client) token(ctx context.Context) (string, error) {
	tok, err := c.src.Token(ctx)
	if err != nil {
		if msg := c.scrub(err.Error()); msg != err.Error() {
			return "", errors.New(msg)
		}
		return "", err
	}
	if tok == "" {
		return "", errors.New("the Homebridge UI token source returned an empty token")
	}
	c.mu.Lock()
	if c.sent[0] != tok {
		c.sent[1], c.sent[0] = c.sent[0], tok
	}
	c.mu.Unlock()
	return tok, nil
}

// scrub removes this client's credentials from text that goes into an error.
func (c *Client) scrub(s string) string {
	c.mu.Lock()
	sent := c.sent
	c.mu.Unlock()
	secrets := []string{c.password, sent[0], sent[1]}
	if ls, ok := c.src.(*loginSource); ok {
		// The session token may be newer than anything sent yet.
		secrets = append(secrets, ls.current())
	}
	for _, secret := range secrets {
		if len(secret) >= minScrubLen {
			s = strings.ReplaceAll(s, secret, redacted)
		}
	}
	return s
}
