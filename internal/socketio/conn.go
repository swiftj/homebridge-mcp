package socketio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultPath        = "/socket.io"
	defaultMaxPayload  = 1 << 20
	defaultEventBuffer = 256
	// defaultServerMax is Engine.IO's default maxPayload, used when the
	// open packet announces none.
	defaultServerMax = 1_000_000
	// separator joins packets in one polling payload.
	separator = "\x1e"
	// snippetLen bounds the body quoted in an HTTP status error.
	snippetLen = 200
)

// errPingTimeout is the cause of a long-poll that outlived the watchdog.
var errPingTimeout = errors.New("socketio: ping timeout")

// errBinary is returned for binary packets, which are not supported.
var errBinary = errors.New("socketio: binary packets are not supported")

// outPacket is one Engine.IO packet waiting to be posted. res, when not
// nil, receives the POST's outcome; it is buffered so the writer never
// blocks on it.
type outPacket struct {
	data string
	res  chan error
}

// openPacket is the Engine.IO handshake.
type openPacket struct {
	SID          string `json:"sid"`
	PingInterval int64  `json:"pingInterval"`
	PingTimeout  int64  `json:"pingTimeout"`
	MaxPayload   int64  `json:"maxPayload"`
}

// open validates cfg, performs the Engine.IO handshake and returns the
// connection (no context or goroutines yet) and any packets that came with
// the open packet.
func open(ctx context.Context, cfg Config) (*conn, []string, error) {
	base, err := url.Parse(cfg.URL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, nil, errors.New("socketio: URL must be an absolute http or https URL")
	}
	path := cfg.Path
	if path == "" {
		path = defaultPath
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if !strings.HasSuffix(path, "/") {
		path += "/"
	}
	ns := cfg.Namespace
	if !strings.HasPrefix(ns, "/") {
		ns = "/" + ns
	}
	nsPart := ""
	if ns != "/" {
		nsPart = ns + ","
	}
	maxBody := cfg.MaxPayload
	if maxBody <= 0 {
		maxBody = defaultMaxPayload
	}
	buf := cfg.EventBuffer
	if buf <= 0 {
		buf = defaultEventBuffer
	}
	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}

	c := &conn{
		client:    client,
		baseURL:   strings.TrimRight(cfg.URL, "/") + path,
		header:    cfg.Header.Clone(),
		ns:        ns,
		nsPart:    nsPart,
		secrets:   secretsOf(cfg),
		maxBody:   maxBody,
		events:    make(chan Event, buf),
		connected: make(chan error, 1),
		done:      make(chan struct{}),
		acks:      make(map[int]chan []json.RawMessage),
		wake:      make(chan struct{}, 1),
	}

	body, err := c.do(ctx, http.MethodGet, "")
	if err != nil {
		return nil, nil, err
	}
	pkts := strings.Split(body, separator)
	if !strings.HasPrefix(pkts[0], "0") {
		return nil, nil, fmt.Errorf("socketio: open: expected an open packet, got %s", quote(pkts[0]))
	}
	var op openPacket
	if err := json.Unmarshal([]byte(pkts[0][1:]), &op); err != nil {
		return nil, nil, fmt.Errorf("socketio: open: bad open packet: %w", err)
	}
	if op.SID == "" || op.PingInterval <= 0 || op.PingTimeout <= 0 {
		return nil, nil, fmt.Errorf("socketio: open: incomplete open packet %s", quote(pkts[0]))
	}
	c.sid = op.SID
	c.pingInterval = time.Duration(op.PingInterval) * time.Millisecond
	c.pingTimeout = time.Duration(op.PingTimeout) * time.Millisecond
	c.serverMax = defaultServerMax
	if op.MaxPayload > 0 && op.MaxPayload < int64(defaultServerMax) {
		c.serverMax = int(op.MaxPayload)
	}
	if t := client.Timeout; t != 0 && t <= c.pingInterval+c.pingTimeout {
		return nil, nil, fmt.Errorf("socketio: HTTPClient.Timeout %s is shorter than a long-poll (%s)", t, c.pingInterval+c.pingTimeout)
	}
	return c, pkts[1:], nil
}

// secretsOf lists the values that must never appear in an error: string
// values of the auth payload and the configured header values.
func secretsOf(cfg Config) []string {
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			if len(v) >= 4 {
				out = append(out, v)
			}
		case map[string]any:
			for _, x := range v {
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]string:
			for _, x := range v {
				walk(x)
			}
		case []string:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(cfg.Auth)
	for _, vs := range cfg.Header {
		walk(vs)
	}
	return out
}

// Err says why the connection ended; nil while it is open.
func (c *conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// fail ends the connection with err (ErrClosed once Close has begun). Only
// the first call has an effect.
func (c *conn) fail(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	if c.closing.Load() {
		err = ErrClosed
	}
	c.err = err
	close(c.done)
	c.mu.Unlock()
	c.cancel()
}

// shutdown posts the goodbye packets (best effort, bounded by
// closeFlushTimeout), ends the connection and waits for its goroutines.
func (c *conn) shutdown(disconnect bool) {
	c.closeOnce.Do(func() {
		c.closing.Store(true)
		select {
		case <-c.done:
		default:
			if disconnect {
				c.enqueue("41"+c.nsPart, nil)
			}
			res := make(chan error, 1)
			c.enqueue("1", res)
			t := time.NewTimer(closeFlushTimeout)
			select {
			case err := <-res:
				_ = err // best effort
			case <-c.done:
			case <-t.C:
			}
			t.Stop()
		}
		c.fail(ErrClosed)
	})
	c.wg.Wait()
}

// enqueue queues one packet for the writer.
func (c *conn) enqueue(data string, res chan error) {
	c.qmu.Lock()
	c.queue = append(c.queue, outPacket{data: data, res: res})
	c.qmu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// send queues one packet and waits until it has been posted.
func (c *conn) send(ctx context.Context, data string) error {
	if err := c.Err(); err != nil {
		return err
	}
	res := make(chan error, 1)
	c.enqueue(data, res)
	select {
	case err := <-res:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		select {
		case err := <-res:
			return err
		default:
		}
		return c.Err()
	}
}

// eventPacket encodes an EVENT for the Engine.IO message: "42", the
// namespace part, the ack id when id >= 0, then [event, args...].
func eventPacket(nsPart string, id int, event string, args []any) (string, error) {
	arr := make([]any, 0, 1+len(args))
	arr = append(arr, event)
	arr = append(arr, args...)
	data, err := json.Marshal(arr)
	if err != nil {
		return "", fmt.Errorf("socketio: encode %q: %w", event, err)
	}
	var b strings.Builder
	b.WriteString("42")
	b.WriteString(nsPart)
	if id >= 0 {
		b.WriteString(strconv.Itoa(id))
	}
	b.Write(data)
	return b.String(), nil
}

// writeLoop posts queued packets (requests bound by ctx, the connection's
// context), batching what is queued into one payload
// no larger than the server's maxPayload. Only this goroutine posts, so
// the server sees one POST at a time.
func (c *conn) writeLoop(ctx context.Context) {
	defer c.wg.Done()
	for {
		select {
		case <-c.done:
			c.drain(nil)
			return
		case <-c.wake:
		}
		c.qmu.Lock()
		batch := c.queue
		c.queue = nil
		c.qmu.Unlock()
		for len(batch) > 0 {
			n, payload := takeBatch(batch, c.serverMax)
			err := c.post(ctx, payload)
			for _, p := range batch[:n] {
				if p.res != nil {
					p.res <- err
				}
			}
			batch = batch[n:]
			if err != nil {
				c.fail(err)
				c.drain(batch)
				return
			}
		}
	}
}

// drain tells the waiters of unsent packets that the connection ended.
func (c *conn) drain(batch []outPacket) {
	c.qmu.Lock()
	batch = append(batch, c.queue...)
	c.queue = nil
	c.qmu.Unlock()
	err := c.Err()
	for _, p := range batch {
		if p.res != nil {
			p.res <- err
		}
	}
}

// takeBatch joins the first packets of batch into one payload of at most
// limit bytes (always at least one packet) and says how many it took.
func takeBatch(batch []outPacket, limit int) (int, string) {
	var b strings.Builder
	n := 0
	for _, p := range batch {
		size := len(p.data)
		if n > 0 {
			size += len(separator)
		}
		if n > 0 && b.Len()+size > limit {
			break
		}
		if n > 0 {
			b.WriteString(separator)
		}
		b.WriteString(p.data)
		n++
	}
	return n, b.String()
}

// post sends one payload.
func (c *conn) post(ctx context.Context, payload string) error {
	ctx, cancel := context.WithTimeout(ctx, c.pingInterval+c.pingTimeout)
	defer cancel()
	_, err := c.do(ctx, http.MethodPost, payload)
	return err
}

// readLoop long-polls (requests bound by ctx, the connection's context), parses payloads and dispatches packets until the
// connection ends. It is the only sender on c.events and closes it.
func (c *conn) readLoop(ctx context.Context, initial []string) {
	defer c.wg.Done()
	defer close(c.events)
	var connected bool
	if !c.handle(initial, &connected) {
		return
	}
	last := time.Now()
	for {
		select {
		case <-c.done:
			return
		default:
		}
		window := c.pingInterval + c.pingTimeout
		pollCtx, cancel := context.WithDeadlineCause(ctx, last.Add(window), errPingTimeout)
		body, err := c.do(pollCtx, http.MethodGet, "")
		cause := context.Cause(pollCtx)
		cancel()
		if err != nil {
			if errors.Is(cause, errPingTimeout) {
				err = fmt.Errorf("%w: nothing from the server for %s", errPingTimeout, window)
			}
			c.fail(err)
			return
		}
		if body == "" {
			continue
		}
		last = time.Now()
		if !c.handle(strings.Split(body, separator), &connected) {
			return
		}
	}
}

// handle dispatches Engine.IO packets; false means the connection ended.
func (c *conn) handle(pkts []string, connected *bool) bool {
	for _, p := range pkts {
		if p == "" {
			c.fail(errors.New("socketio: empty packet in payload"))
			return false
		}
		switch p[0] {
		case '0', '3', '6': // late open, pong, noop
		case '1':
			c.fail(errors.New("socketio: server closed the session"))
			return false
		case '2':
			c.enqueue("3"+p[1:], nil)
		case '4':
			if err := c.message(p[1:], connected); err != nil {
				c.fail(err)
				return false
			}
		case 'b':
			c.fail(errBinary)
			return false
		default:
			c.fail(fmt.Errorf("socketio: unknown Engine.IO packet %s", quote(p)))
			return false
		}
	}
	return true
}

// message handles one socket.io packet. An error ends the connection.
func (c *conn) message(s string, connected *bool) error {
	if s == "" {
		return errors.New("socketio: empty socket.io packet")
	}
	typ, rest := s[0], s[1:]
	if typ == '5' || typ == '6' {
		return errBinary
	}
	ns := "/"
	if strings.HasPrefix(rest, "/") {
		if i := strings.IndexByte(rest, ','); i >= 0 {
			ns, rest = rest[:i], rest[i+1:]
		} else {
			ns, rest = rest, ""
		}
		if i := strings.IndexByte(ns, '?'); i >= 0 {
			ns = ns[:i]
		}
	}
	id := -1
	j := 0
	for j < len(rest) && j < 9 && rest[j] >= '0' && rest[j] <= '9' {
		j++
	}
	if j > 0 {
		id, _ = strconv.Atoi(rest[:j])
		rest = rest[j:]
	}
	if ns != c.ns {
		return nil
	}
	switch typ {
	case '0':
		if !*connected {
			*connected = true
			c.connected <- nil
		}
	case '1':
		return fmt.Errorf("socketio: server disconnected namespace %s", c.ns)
	case '2':
		var arr []json.RawMessage
		if err := json.Unmarshal([]byte(rest), &arr); err != nil || len(arr) == 0 {
			return fmt.Errorf("socketio: malformed event %s", quote(s))
		}
		var name string
		if err := json.Unmarshal(arr[0], &name); err != nil {
			return fmt.Errorf("socketio: malformed event %s", quote(s))
		}
		select {
		case c.events <- Event{Name: name, Args: arr[1:]}:
		default:
			c.dropped.Add(1)
		}
	case '3':
		var arr []json.RawMessage
		if err := json.Unmarshal([]byte(rest), &arr); err != nil {
			return fmt.Errorf("socketio: malformed ack %s", quote(s))
		}
		c.mu.Lock()
		ch := c.acks[id]
		delete(c.acks, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- arr
		}
	case '4':
		ce := connectError(rest)
		if !*connected {
			*connected = true
			c.connected <- ce
			return nil
		}
		return ce
	default:
		return fmt.Errorf("socketio: unknown socket.io packet %s", quote(s))
	}
	return nil
}

// connectError decodes a CONNECT_ERROR payload: {"message", "data"}, or a
// bare string from older servers.
func connectError(data string) *ConnectError {
	var obj struct {
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(data), &obj); err == nil && obj.Message != "" {
		return &ConnectError{Message: obj.Message, Data: obj.Data}
	}
	var s string
	if err := json.Unmarshal([]byte(data), &s); err == nil {
		return &ConnectError{Message: s}
	}
	return &ConnectError{Message: truncate(data)}
}

// pollURL is the polling endpoint, with the session id once known.
func (c *conn) pollURL() string {
	u := c.baseURL + "?EIO=4&transport=polling"
	if c.sid != "" {
		u += "&sid=" + url.QueryEscape(c.sid)
	}
	return u
}

// do sends one polling request and returns the body. Non-200 answers and
// bodies over maxBody are errors; errors never carry the auth payload or
// header values.
func (c *conn) do(ctx context.Context, method, payload string) (string, error) {
	what := method
	if c.sid == "" {
		what = "open"
	}
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.pollURL(), body)
	if err != nil {
		return "", c.errorf(err, "socketio: %s: %v", what, err)
	}
	for k, vs := range c.header {
		req.Header[k] = append([]string(nil), vs...)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return "", c.errorf(err, "socketio: %s: %v", what, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBody+1))
	if resp.StatusCode != http.StatusOK {
		return "", c.errorf(nil, "socketio: %s: HTTP %d: %s", what, resp.StatusCode, quote(string(data)))
	}
	if err != nil {
		return "", c.errorf(err, "socketio: %s: read body: %v", what, err)
	}
	if int64(len(data)) > c.maxBody {
		return "", fmt.Errorf("socketio: %s: response larger than %d bytes", what, c.maxBody)
	}
	return string(data), nil
}

// errorf builds an error whose text has the secrets removed; it unwraps
// to cause.
func (c *conn) errorf(cause error, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	for _, s := range c.secrets {
		msg = strings.ReplaceAll(msg, s, "[redacted]")
	}
	return &scrubbedError{msg: msg, cause: cause}
}

type scrubbedError struct {
	msg   string
	cause error
}

func (e *scrubbedError) Error() string { return e.msg }
func (e *scrubbedError) Unwrap() error { return e.cause }

// quote returns a bounded, quoted snippet of s for error messages.
func quote(s string) string { return strconv.Quote(truncate(s)) }

// truncate cuts s to snippetLen bytes on a rune boundary.
func truncate(s string) string {
	if len(s) <= snippetLen {
		return s
	}
	cut := snippetLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
