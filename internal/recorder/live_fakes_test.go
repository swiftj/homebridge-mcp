package recorder

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/socketio"
)

// memStore is an in-memory appender.
type memStore struct {
	mu     sync.Mutex
	recs   []Record
	prunes int
}

func (m *memStore) Append(recs ...Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recs = append(m.recs, recs...)
	return nil
}

func (m *memStore) Scan(from, to time.Time, fn func(Record) bool) error {
	for _, r := range m.all() {
		if !r.Time.Before(from) && r.Time.Before(to) && !fn(r) {
			break
		}
	}
	return nil
}

func (m *memStore) Prune() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prunes++
	return nil
}

func (m *memStore) all() []Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.recs)
}

func (m *memStore) pruneCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.prunes
}

// filter returns the records matching keep.
func (m *memStore) filter(keep func(Record) bool) []Record {
	var out []Record
	for _, r := range m.all() {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

func (m *memStore) events(name string) []Record {
	return m.filter(func(r Record) bool { return r.Kind == KindEvent && r.Event == name })
}

func (m *memStore) values(id, typ string) []Record {
	return m.filter(func(r Record) bool { return r.Kind == KindValue && r.ID == id && r.Type == typ })
}

func (m *memStore) logs() []Record {
	return m.filter(func(r Record) bool { return r.Kind == KindLog })
}

func (m *memStore) feedModes(feed string) []string {
	var out []string
	for _, r := range m.events(EventFeed) {
		if r.Data["feed"] == feed {
			out = append(out, r.Data["mode"].(string))
		}
	}
	return out
}

// fakeSocket is a Socket driven by the test.
type fakeSocket struct {
	ns     string
	events chan socketio.Event
	done   chan struct{}
	once   sync.Once
	ack    func(event string) ([]json.RawMessage, error)

	mu     sync.Mutex
	emits  []string
	err    error
	closed bool
}

func newFakeSocket(ns string) *fakeSocket {
	return &fakeSocket{ns: ns, events: make(chan socketio.Event, 64), done: make(chan struct{})}
}

func (s *fakeSocket) Emit(_ context.Context, event string, _ ...any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emits = append(s.emits, event)
	return nil
}

func (s *fakeSocket) EmitAck(_ context.Context, event string, _ ...any) ([]json.RawMessage, error) {
	s.mu.Lock()
	s.emits = append(s.emits, event)
	s.mu.Unlock()
	if s.ack != nil {
		return s.ack(event)
	}
	return nil, errors.New("no ack")
}

func (s *fakeSocket) Events() <-chan socketio.Event { return s.events }
func (s *fakeSocket) Done() <-chan struct{}         { return s.done }

func (s *fakeSocket) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *fakeSocket) Close() error {
	s.end(socketio.ErrClosed)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

// end ends the connection with err, as a dropped connection does.
func (s *fakeSocket) end(err error) {
	s.once.Do(func() {
		s.mu.Lock()
		s.err = err
		s.mu.Unlock()
		close(s.done)
	})
}

func (s *fakeSocket) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *fakeSocket) emitted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.emits)
}

// send pushes an event; each arg is marshalled as one argument.
func (s *fakeSocket) send(t *testing.T, name string, args ...any) {
	t.Helper()
	ev := socketio.Event{Name: name}
	for _, a := range args {
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		ev.Args = append(ev.Args, b)
	}
	s.events <- ev
}

// fakeDialer hands out what the test offers per namespace; a Dial waits
// until something is offered or its context ends.
type fakeDialer struct {
	mu     sync.Mutex
	queues map[string]chan dialResult
	// down namespaces refuse at once when nothing is offered.
	down map[string]bool
}

type dialResult struct {
	s   *fakeSocket
	err error
}

func (d *fakeDialer) queue(ns string) chan dialResult {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.queues == nil {
		d.queues = map[string]chan dialResult{}
	}
	q, ok := d.queues[ns]
	if !ok {
		q = make(chan dialResult, 16)
		d.queues[ns] = q
	}
	return q
}

func (d *fakeDialer) Dial(ctx context.Context, ns string) (Socket, error) {
	d.mu.Lock()
	down := d.down[ns]
	d.mu.Unlock()
	if down {
		select {
		case res := <-d.queue(ns):
			if res.err != nil {
				return nil, res.err
			}
			return res.s, nil
		default:
			return nil, errors.New("connection refused")
		}
	}
	select {
	case res := <-d.queue(ns):
		if res.err != nil {
			return nil, res.err
		}
		return res.s, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (d *fakeDialer) offer(ns string) *fakeSocket {
	s := newFakeSocket(ns)
	d.queue(ns) <- dialResult{s: s}
	return s
}

// refuse makes the next Dial of ns fail with err, and later ones fail
// until a socket is offered.
func (d *fakeDialer) refuse(ns string, err error) {
	d.mu.Lock()
	if d.down == nil {
		d.down = map[string]bool{}
	}
	d.down[ns] = true
	d.mu.Unlock()
	d.queue(ns) <- dialResult{err: err}
}

// fakeSource is a Source with settable answers.
type fakeSource struct {
	mu          sync.Mutex
	accessories []hbui.Accessory
	bridges     []map[string]any
	status      map[string]any
	cpu, ram    string
	tail        hbui.LogTail
	calls       map[string]int
}

func (f *fakeSource) count(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[name]++
}

func (f *fakeSource) callCount(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func (f *fakeSource) Accessories(context.Context) ([]hbui.Accessory, error) {
	f.count("accessories")
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.accessories), nil
}

func (f *fakeSource) setAccessories(list ...hbui.Accessory) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accessories = list
}

func (f *fakeSource) ChildBridges(context.Context) ([]map[string]any, error) {
	f.count("bridges")
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.bridges), nil
}

func (f *fakeSource) HomebridgeStatus(context.Context) (map[string]any, error) {
	f.count("status")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status == nil {
		return nil, errors.New("no status")
	}
	return f.status, nil
}

func (f *fakeSource) setStatus(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = map[string]any{"status": s}
}

func (f *fakeSource) SystemMetric(_ context.Context, m hbui.SystemMetric) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case m == hbui.MetricCPU && f.cpu != "":
		return json.RawMessage(f.cpu), nil
	case m == hbui.MetricRAM && f.ram != "":
		return json.RawMessage(f.ram), nil
	}
	return nil, errors.New("no metric")
}

func (f *fakeSource) LogTail(context.Context, int, bool) (hbui.LogTail, error) {
	f.count("log")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tail.Text == "" {
		return hbui.LogTail{}, errors.New("no log")
	}
	return f.tail, nil
}

func (f *fakeSource) setTail(text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tail = hbui.LogTail{Text: text}
}

// fakeHost is a HostStat with fixed answers.
type fakeHost struct{}

func (fakeHost) Disk(string) (uint64, uint64, error) { return 1000, 4000, nil }
func (fakeHost) FileSize(string) (int64, error)      { return 12345, nil }

// fakeClock is a settable Now.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// service builds an accessory service as the Homebridge UI sends it.
// chars alternates characteristic type and value.
func service(id, name, instance string, chars ...any) map[string]any {
	var list []any
	for i := 0; i+1 < len(chars); i += 2 {
		list = append(list, map[string]any{"type": chars[i], "value": chars[i+1]})
	}
	return map[string]any{
		"uniqueId":               id,
		"serviceName":            name,
		"type":                   "Lightbulb",
		"accessoryInformation":   map[string]any{"Name": name + " accessory"},
		"serviceCharacteristics": list,
		"instance":               map[string]any{"name": "bridge", "username": instance},
	}
}

// decoded turns service maps into hbui.Accessory values, Raw included.
func decoded(t *testing.T, svcs ...map[string]any) []hbui.Accessory {
	t.Helper()
	b, err := json.Marshal(svcs)
	if err != nil {
		t.Fatal(err)
	}
	var out []hbui.Accessory
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// changeLog collects OnChange calls.
type changeLog struct {
	mu  sync.Mutex
	all []Change
}

func (c *changeLog) add(ch Change) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.all = append(c.all, ch)
}

func (c *changeLog) count(kind, id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, ch := range c.all {
		if ch.Kind == kind && (id == "" || ch.ID == id) {
			n++
		}
	}
	return n
}

// harness runs the live loop against fakes.
type harness struct {
	t       *testing.T
	store   *memStore
	src     *fakeSource
	dial    *fakeDialer
	clock   *fakeClock
	changes *changeLog
	cfg     Config
	opts    runOptions
	cancel  context.CancelFunc
	done    chan error
}

var testStart = time.Date(2026, 12, 4, 10, 0, 30, 0, time.UTC)

func newHarness(t *testing.T) *harness {
	h := &harness{
		t:       t,
		store:   &memStore{},
		src:     &fakeSource{},
		dial:    &fakeDialer{},
		clock:   &fakeClock{t: testStart},
		changes: &changeLog{},
	}
	h.cfg = Config{
		Dial:     h.dial.Dial,
		Source:   h.src,
		Interval: 20 * time.Millisecond,
		Host:     fakeHost{},
		OnChange: h.changes.add,
		Now:      h.clock.Now,
	}
	h.opts = runOptions{
		store:      h.store,
		backoffMin: 5 * time.Millisecond,
		backoffMax: 40 * time.Millisecond,
		silence:    50 * time.Millisecond,
		logRate:    150 * time.Millisecond,
		hourly:     time.Hour,
		opTimeout:  10 * time.Second,
		ackTimeout: time.Second,
		loc:        time.UTC,
	}
	return h
}

func (h *harness) start() {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.done = make(chan error, 1)
	go func() { h.done <- run(ctx, h.cfg, h.opts) }()
	h.t.Cleanup(func() {
		if h.cancel != nil {
			h.stop()
		}
	})
}

func (h *harness) stop() {
	h.t.Helper()
	h.cancel()
	h.cancel = nil
	select {
	case err := <-h.done:
		if err != nil {
			h.t.Fatalf("run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		h.t.Fatal("run did not return after cancel")
	}
}

// waitFor waits until cond holds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}
