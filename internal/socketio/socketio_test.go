package socketio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeServer implements just enough of an Engine.IO v4 polling server with
// socket.io v5 namespaces for the client's tests. It holds one session.
type fakeServer struct {
	t   *testing.T
	srv *httptest.Server

	pingInterval int // ms
	pingTimeout  int // ms

	stop chan struct{}
	wake chan struct{}

	mu sync.Mutex
	// out is queued for the client; a poll takes all of it as one payload.
	out []string
	// silent holds polls without pinging.
	silent bool
	// openStatus/openBody replace the open answer when openStatus != 0;
	// pollStatus replaces later poll answers.
	openStatus int
	openBody   string
	pollStatus int
	// noConnect leaves CONNECT unanswered.
	noConnect bool
	// received is every packet the client posted, in order.
	received []string
	// auth is the CONNECT payload per namespace.
	auth map[string]map[string]any
	// missingHeader counts requests without the test header.
	missingHeader int

	posting       atomic.Int32
	maxConcurrent atomic.Int32
}

const testSID = "sid-123"

func newFake(t *testing.T) *fakeServer {
	f := &fakeServer{
		t:            t,
		pingInterval: 100,
		pingTimeout:  2000,
		stop:         make(chan struct{}),
		wake:         make(chan struct{}, 1),
		auth:         map[string]map[string]any{},
	}
	f.srv = httptest.NewServer(f)
	return f
}

func (f *fakeServer) close() {
	close(f.stop)
	f.srv.Close()
}

// push queues packets for the client, all in one payload if the client is
// polling.
func (f *fakeServer) push(pkts ...string) {
	f.mu.Lock()
	f.out = append(f.out, pkts...)
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *fakeServer) set(fn func(f *fakeServer)) {
	f.mu.Lock()
	fn(f)
	f.mu.Unlock()
}

func (f *fakeServer) got(pkt string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.received, pkt)
}

func (f *fakeServer) count(pkt string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.received {
		if p == pkt {
			n++
		}
	}
	return n
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if r.URL.Path != "/socket.io/" || q.Get("EIO") != "4" || q.Get("transport") != "polling" {
		http.Error(w, "bad request "+r.URL.String(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	if r.Header.Get("X-Test") != "yes" {
		f.missingHeader++
	}
	f.mu.Unlock()
	sid := q.Get("sid")
	switch {
	case sid == "" && r.Method == http.MethodGet:
		f.open(w)
	case sid != testSID:
		http.Error(w, `{"code":1,"message":"Session ID unknown"}`, http.StatusBadRequest)
	case r.Method == http.MethodGet:
		f.poll(w, r)
	case r.Method == http.MethodPost:
		f.post(w, r)
	default:
		http.Error(w, "method", http.StatusMethodNotAllowed)
	}
}

func (f *fakeServer) open(w http.ResponseWriter) {
	f.mu.Lock()
	status, body := f.openStatus, f.openBody
	interval, timeout := f.pingInterval, f.pingTimeout
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return
	}
	op, _ := json.Marshal(map[string]any{
		"sid": testSID, "upgrades": []string{"websocket"},
		"pingInterval": interval, "pingTimeout": timeout, "maxPayload": 1000000,
	})
	_, _ = io.WriteString(w, "0"+string(op))
}

func (f *fakeServer) poll(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	interval := f.pingInterval
	f.mu.Unlock()
	timer := time.NewTimer(time.Duration(interval) * time.Millisecond)
	defer timer.Stop()
	for {
		f.mu.Lock()
		if f.pollStatus != 0 {
			status := f.pollStatus
			f.mu.Unlock()
			http.Error(w, "poll refused", status)
			return
		}
		if len(f.out) > 0 {
			payload := strings.Join(f.out, "\x1e")
			f.out = nil
			f.mu.Unlock()
			_, _ = io.WriteString(w, payload)
			return
		}
		silent := f.silent
		f.mu.Unlock()
		select {
		case <-f.wake:
		case <-timer.C:
			if !silent {
				_, _ = io.WriteString(w, "2")
				return
			}
		case <-r.Context().Done():
			return
		case <-f.stop:
			return
		}
	}
}

// sioPacket is a socket.io packet as the fake server reads it.
type sioPacket struct {
	typ  byte
	ns   string
	id   int
	data string
}

func parseSIO(s string) sioPacket {
	p := sioPacket{typ: s[0], ns: "/", id: -1}
	rest := s[1:]
	if strings.HasPrefix(rest, "/") {
		i := strings.IndexByte(rest, ',')
		if i < 0 {
			p.ns, rest = rest, ""
		} else {
			p.ns, rest = rest[:i], rest[i+1:]
		}
	}
	j := 0
	for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
		j++
	}
	if j > 0 {
		p.id, _ = strconv.Atoi(rest[:j])
		rest = rest[j:]
	}
	p.data = rest
	return p
}

func nsPrefix(ns string) string {
	if ns == "/" {
		return ""
	}
	return ns + ","
}

func (f *fakeServer) post(w http.ResponseWriter, r *http.Request) {
	n := f.posting.Add(1)
	defer f.posting.Add(-1)
	for {
		m := f.maxConcurrent.Load()
		if n <= m || f.maxConcurrent.CompareAndSwap(m, n) {
			break
		}
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		http.Error(w, "content type "+ct, http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	for _, pkt := range strings.Split(string(body), "\x1e") {
		f.mu.Lock()
		f.received = append(f.received, pkt)
		noConnect := f.noConnect
		f.mu.Unlock()
		if !strings.HasPrefix(pkt, "4") || len(pkt) < 2 {
			continue
		}
		p := parseSIO(pkt[1:])
		switch p.typ {
		case '0':
			var auth map[string]any
			if p.data != "" {
				if err := json.Unmarshal([]byte(p.data), &auth); err != nil {
					f.t.Errorf("bad auth %q: %v", p.data, err)
				}
			}
			f.mu.Lock()
			f.auth[p.ns] = auth
			f.mu.Unlock()
			switch {
			case noConnect:
			case auth["token"] == "bad":
				f.push("44" + nsPrefix(p.ns) + `{"message":"invalid token","data":{"code":401}}`)
			default:
				f.push("40" + nsPrefix(p.ns) + `{"sid":"sock-1"}`)
			}
		case '2':
			var arr []json.RawMessage
			if err := json.Unmarshal([]byte(p.data), &arr); err != nil || len(arr) == 0 {
				f.t.Errorf("bad event %q", pkt)
				continue
			}
			var name string
			_ = json.Unmarshal(arr[0], &name)
			if name == "noack" || p.id < 0 {
				continue
			}
			args, _ := json.Marshal(arr[1:])
			f.push("43" + nsPrefix(p.ns) + strconv.Itoa(p.id) + string(args))
		}
	}
	_, _ = io.WriteString(w, "ok")
}

// setup starts a fake server and returns it with an HTTP client of its
// own; at cleanup it checks that no goroutine outlives the test.
func setup(t *testing.T) (*fakeServer, *http.Client) {
	t.Helper()
	base := runtime.NumGoroutine()
	t.Cleanup(func() {
		deadline := time.Now().Add(3 * time.Second)
		for runtime.NumGoroutine() > base {
			if time.Now().After(deadline) {
				buf := make([]byte, 1<<20)
				n := runtime.Stack(buf, true)
				t.Fatalf("goroutines: %d, baseline %d\n%s", runtime.NumGoroutine(), base, buf[:n])
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	f := newFake(t)
	tr := &http.Transport{}
	t.Cleanup(func() {
		f.close()
		tr.CloseIdleConnections()
	})
	return f, &http.Client{Transport: tr}
}

func config(f *fakeServer, hc *http.Client, ns string) Config {
	return Config{
		URL:        f.srv.URL,
		Namespace:  ns,
		Auth:       map[string]any{"token": "tok-1"},
		Header:     http.Header{"X-Test": {"yes"}},
		HTTPClient: hc,
	}
}

func dial(t *testing.T, cfg Config) *Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, cfg)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitDone(t *testing.T, c *Conn) error {
	t.Helper()
	select {
	case <-c.Done():
		return c.Err()
	case <-time.After(5 * time.Second):
		t.Fatal("connection did not end")
		return nil
	}
}

func nextEvent(t *testing.T, c *Conn) Event {
	t.Helper()
	select {
	case ev, ok := <-c.Events():
		if !ok {
			t.Fatalf("Events closed: %v", c.Err())
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
		return Event{}
	}
}

func ackCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestConnectNamespaceWithAuth(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "accessories"))
	if c.Err() != nil {
		t.Fatalf("Err = %v", c.Err())
	}
	if !f.got(`40/accessories,{"token":"tok-1"}`) {
		t.Fatalf("connect packet not received: %q", f.received)
	}
	f.mu.Lock()
	tok := f.auth["/accessories"]["token"]
	f.mu.Unlock()
	if tok != "tok-1" {
		t.Fatalf("server saw token %v", tok)
	}
	// Exercise a few more requests, then check the header on all of them.
	if _, err := c.EmitAck(ackCtx(t), "echo"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	missing := f.missingHeader
	f.mu.Unlock()
	if missing != 0 {
		t.Fatalf("%d requests without the configured header", missing)
	}
}

func TestConnectMainNamespaceNoAuth(t *testing.T) {
	f, hc := setup(t)
	cfg := config(f, hc, "")
	cfg.Auth = nil
	c := dial(t, cfg)
	if !f.got("40") {
		t.Fatalf("connect packet not received: %q", f.received)
	}
	res, err := c.EmitAck(ackCtx(t), "echo", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || string(res[0]) != "1" {
		t.Fatalf("ack = %s", res)
	}
	if !f.got(`420["echo",1]`) {
		t.Fatalf("event packet not received: %q", f.received)
	}
}

func TestConnectError(t *testing.T) {
	f, hc := setup(t)
	cfg := config(f, hc, "/status")
	cfg.Auth = map[string]any{"token": "bad"}
	c, err := Dial(context.Background(), cfg)
	if c != nil {
		t.Fatal("Dial returned a connection")
	}
	var ce *ConnectError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want *ConnectError", err)
	}
	if ce.Message != "invalid token" || string(ce.Data) != `{"code":401}` {
		t.Fatalf("ConnectError = %+v", ce)
	}
}

func TestDialContextCancelled(t *testing.T) {
	f, hc := setup(t)
	f.set(func(f *fakeServer) { f.noConnect = true })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := Dial(ctx, config(f, hc, "/status"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestEmit(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/log"))
	if err := c.Emit(ackCtx(t), "tail-log", map[string]int{"cols": 200, "rows": 50}); err != nil {
		t.Fatal(err)
	}
	if !f.got(`42/log,["tail-log",{"cols":200,"rows":50}]`) {
		t.Fatalf("event not received: %q", f.received)
	}
}

func TestEmitAckRoundTrip(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/accessories"))
	res, err := c.EmitAck(ackCtx(t), "get", "a", 2, true)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(res))
	for i, r := range res {
		got[i] = string(r)
	}
	if strings.Join(got, " ") != `"a" 2 true` {
		t.Fatalf("ack = %v", got)
	}
	// Ack ids increase per connection.
	if _, err := c.EmitAck(ackCtx(t), "get"); err != nil {
		t.Fatal(err)
	}
	if !f.got(`42/accessories,0["get","a",2,true]`) || !f.got(`42/accessories,1["get"]`) {
		t.Fatalf("packets: %q", f.received)
	}
}

func TestConcurrentEmitAck(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/accessories"))
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := c.EmitAck(ackCtx(t), "echo", i)
			if err != nil {
				errs <- err
				return
			}
			if len(res) != 1 || string(res[0]) != strconv.Itoa(i) {
				errs <- fmt.Errorf("ack for %d = %s", i, res)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if m := f.maxConcurrent.Load(); m > 1 {
		t.Fatalf("%d concurrent POSTs", m)
	}
}

func TestEventsInOrderMultiplePacketsPerPayload(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/accessories"))
	// One payload: three events, a noop, a pong, an event for another
	// namespace (ignored) and an event asking for an ack.
	f.push(
		`42/accessories,["accessories-data",1]`,
		`42/accessories,["accessories-data",2]`,
		"6",
		`42/other,["elsewhere"]`,
		"3",
		`42/accessories,["accessories-data",3]`,
		`42/accessories,7["needs-ack",{"x":[1,2]}]`,
	)
	for i := 1; i <= 3; i++ {
		ev := nextEvent(t, c)
		if ev.Name != "accessories-data" || len(ev.Args) != 1 || string(ev.Args[0]) != strconv.Itoa(i) {
			t.Fatalf("event %d = %s %s", i, ev.Name, ev.Args)
		}
	}
	ev := nextEvent(t, c)
	if ev.Name != "needs-ack" || string(ev.Args[0]) != `{"x":[1,2]}` {
		t.Fatalf("event = %s %s", ev.Name, ev.Args)
	}
	if c.Err() != nil {
		t.Fatal(c.Err())
	}
}

func TestEventWithoutArgs(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/"))
	f.push(`42["bare"]`)
	ev := nextEvent(t, c)
	if ev.Name != "bare" || len(ev.Args) != 0 {
		t.Fatalf("event = %+v", ev)
	}
}

func TestPingAnswered(t *testing.T) {
	f, hc := setup(t)
	f.set(func(f *fakeServer) { f.pingInterval, f.pingTimeout = 30, 200 })
	c := dial(t, config(f, hc, "/status"))
	// Several ping cycles, each longer than the watchdog would allow
	// without traffic if pongs or polls stopped.
	waitFor(t, "three pongs", func() bool { return f.count("3") >= 3 })
	time.Sleep(300 * time.Millisecond)
	if c.Err() != nil {
		t.Fatalf("Err = %v", c.Err())
	}
}

func TestPingTimeout(t *testing.T) {
	f, hc := setup(t)
	f.set(func(f *fakeServer) { f.pingInterval, f.pingTimeout, f.silent = 50, 50, true })
	c := dial(t, config(f, hc, "/status"))
	err := waitDone(t, c)
	if !errors.Is(err, errPingTimeout) {
		t.Fatalf("Err = %v", err)
	}
	if _, ok := <-c.Events(); ok {
		t.Fatal("Events not closed")
	}
}

func TestServerClose(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/status"))
	pending := make(chan error, 1)
	go func() {
		_, err := c.EmitAck(context.Background(), "noack")
		pending <- err
	}()
	waitFor(t, "noack event", func() bool { return f.got(`42/status,0["noack"]`) })
	f.push("1")
	err := waitDone(t, c)
	if err == nil || !strings.Contains(err.Error(), "server closed") {
		t.Fatalf("Err = %v", err)
	}
	select {
	case perr := <-pending:
		if !errors.Is(perr, err) {
			t.Fatalf("pending EmitAck err = %v, want %v", perr, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending EmitAck did not fail")
	}
	if eerr := c.Emit(context.Background(), "x"); !errors.Is(eerr, err) {
		t.Fatalf("Emit after end = %v", eerr)
	}
}

func TestServerDisconnectNamespace(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/status"))
	f.push(`41/other,`) // another namespace: ignored
	f.push(`41/status,`)
	err := waitDone(t, c)
	if err == nil || !strings.Contains(err.Error(), "disconnected namespace /status") {
		t.Fatalf("Err = %v", err)
	}
}

func TestCloseIdempotent(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/accessories"))
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(c.Err(), ErrClosed) {
		t.Fatalf("Err = %v", c.Err())
	}
	select {
	case <-c.Done():
	default:
		t.Fatal("Done not closed")
	}
	if !f.got("41/accessories,") || !f.got("1") {
		t.Fatalf("goodbye packets not received: %q", f.received)
	}
	if _, err := c.EmitAck(context.Background(), "x"); !errors.Is(err, ErrClosed) {
		t.Fatalf("EmitAck after Close = %v", err)
	}
	if err := c.Emit(context.Background(), "x"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Emit after Close = %v", err)
	}
	if _, ok := <-c.Events(); ok {
		t.Fatal("Events not closed")
	}
}

func TestCloseConcurrent(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/accessories"))
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = c.Close()
		}()
	}
	wg.Wait()
	if !errors.Is(c.Err(), ErrClosed) {
		t.Fatalf("Err = %v", c.Err())
	}
}

func TestEmitAckContextCancelled(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/accessories"))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.EmitAck(ctx, "noack"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	// The connection is still usable.
	if _, err := c.EmitAck(ackCtx(t), "echo"); err != nil {
		t.Fatal(err)
	}
	c.impl.mu.Lock()
	pending := len(c.impl.acks)
	c.impl.mu.Unlock()
	if pending != 0 {
		t.Fatalf("%d pending acks left", pending)
	}
}

func TestEventsDroppedWhenFull(t *testing.T) {
	f, hc := setup(t)
	cfg := config(f, hc, "/accessories")
	cfg.EventBuffer = 2
	c := dial(t, cfg)
	for i := range 5 {
		f.push(fmt.Sprintf(`42/accessories,["e",%d]`, i))
	}
	// The ACK comes after the events, so once it arrives all were read.
	if _, err := c.EmitAck(ackCtx(t), "sync"); err != nil {
		t.Fatal(err)
	}
	if d := c.Dropped(); d != 3 {
		t.Fatalf("Dropped = %d", d)
	}
	for i := range 2 {
		ev := nextEvent(t, c)
		if string(ev.Args[0]) != strconv.Itoa(i) {
			t.Fatalf("event %d = %s", i, ev.Args[0])
		}
	}
}

func TestOversizedPayload(t *testing.T) {
	f, hc := setup(t)
	cfg := config(f, hc, "/log")
	cfg.MaxPayload = 200
	c := dial(t, cfg)
	f.push(`42/log,["stdout","` + strings.Repeat("x", 400) + `"]`)
	err := waitDone(t, c)
	if err == nil || !strings.Contains(err.Error(), "larger than 200 bytes") {
		t.Fatalf("Err = %v", err)
	}
}

func TestNon200OnOpen(t *testing.T) {
	f, hc := setup(t)
	const token = "secret-token-value"
	f.set(func(f *fakeServer) {
		f.openStatus = http.StatusForbidden
		f.openBody = "forbidden for " + token + strings.Repeat("!", 1000)
	})
	cfg := config(f, hc, "/status")
	cfg.Auth = map[string]any{"token": token}
	_, err := Dial(context.Background(), cfg)
	if err == nil {
		t.Fatal("Dial succeeded")
	}
	msg := err.Error()
	if !strings.Contains(msg, "HTTP 403") || !strings.Contains(msg, "forbidden for") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(msg, token) {
		t.Fatalf("token in error: %v", err)
	}
	if len(msg) > 400 {
		t.Fatalf("error not bounded: %d bytes", len(msg))
	}
}

func TestNon200OnPoll(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/status"))
	f.set(func(f *fakeServer) { f.pollStatus = http.StatusInternalServerError })
	f.push("6") // release the held poll; the next one fails
	err := waitDone(t, c)
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("Err = %v", err)
	}
}

func TestBinaryRefused(t *testing.T) {
	for _, pkt := range []string{
		`451-/accessories,["bin",{"_placeholder":true,"num":0}]`,
		`461-/accessories,0[{"_placeholder":true,"num":0}]`,
		"bAQID",
	} {
		t.Run(pkt[:2], func(t *testing.T) {
			f, hc := setup(t)
			c := dial(t, config(f, hc, "/accessories"))
			f.push(pkt)
			if err := waitDone(t, c); !errors.Is(err, errBinary) {
				t.Fatalf("Err = %v", err)
			}
		})
	}
}

func TestUnicode(t *testing.T) {
	f, hc := setup(t)
	c := dial(t, config(f, hc, "/accessories"))
	// Includes the payload separator, which JSON must escape.
	text := "Wohnzimmer – Lampe ☃ 🏠 \x1e end"
	res, err := c.EmitAck(ackCtx(t), "echo", text)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := json.Unmarshal(res[0], &got); err != nil || got != text {
		t.Fatalf("ack = %q (%v)", got, err)
	}
	f.push(`42/accessories,["name","Küche 💡 \u001e"]`)
	ev := nextEvent(t, c)
	if err := json.Unmarshal(ev.Args[0], &got); err != nil || got != "Küche 💡 \x1e" {
		t.Fatalf("event arg = %q (%v)", got, err)
	}
}

func TestBadConfig(t *testing.T) {
	for _, u := range []string{"", "127.0.0.1:8581", "ftp://host/"} {
		if _, err := Dial(context.Background(), Config{URL: u}); err == nil {
			t.Errorf("Dial(%q) succeeded", u)
		}
	}
	f, hc := setup(t)
	_, err := Dial(context.Background(), Config{URL: f.srv.URL, HTTPClient: &http.Client{Transport: hc.Transport, Timeout: time.Second}})
	if err == nil || !strings.Contains(err.Error(), "Timeout") {
		t.Fatalf("short client timeout: err = %v", err)
	}
}

func TestTakeBatch(t *testing.T) {
	batch := []outPacket{{data: "aaaa"}, {data: "bbbb"}, {data: "cccccccccc"}}
	n, p := takeBatch(batch, 9)
	if n != 2 || p != "aaaa\x1ebbbb" {
		t.Fatalf("takeBatch = %d %q", n, p)
	}
	n, p = takeBatch(batch[2:], 4)
	if n != 1 || p != "cccccccccc" {
		t.Fatalf("takeBatch oversized = %d %q", n, p)
	}
}
