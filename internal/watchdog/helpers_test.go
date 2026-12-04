package watchdog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/jobs"
	"github.com/swiftj/homebridge-mcp/internal/notify"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

// t0 is when every test's watchdog is created.
var t0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

var digits = regexp.MustCompile(`[0-9]+`)

// TestMain replaces loginsights.Signature with a stand-in: the plugin in
// brackets and the text with numbers masked.
func TestMain(m *testing.M) {
	signature = func(plugin, text string) string {
		s := digits.ReplaceAllString(text, "<n>")
		if plugin != "" {
			s = "[" + plugin + "] " + s
		}
		return s
	}
	os.Exit(m.Run())
}

// memHistory is an in-memory recorder.Scanner.
type memHistory struct {
	mu    sync.Mutex
	recs  []recorder.Record
	scans [][2]time.Time
	err   error
}

func (m *memHistory) add(recs ...recorder.Record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recs = append(m.recs, recs...)
	slices.SortStableFunc(m.recs, func(a, b recorder.Record) int { return a.Time.Compare(b.Time) })
}

func (m *memHistory) Scan(from, to time.Time, fn func(recorder.Record) bool) error {
	m.mu.Lock()
	recs := slices.Clone(m.recs)
	m.scans = append(m.scans, [2]time.Time{from, to})
	err := m.err
	m.mu.Unlock()
	for _, r := range recs {
		if r.Time.Before(from) || !r.Time.Before(to) {
			continue
		}
		if !fn(r) {
			break
		}
	}
	return err
}

func (m *memHistory) setErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

// Record builders.
func hbStatus(t time.Time, status string) recorder.Record {
	return recorder.Record{Time: t, Kind: recorder.KindEvent, Event: recorder.EventHomebridgeStatus, Data: map[string]any{"status": status}}
}

func unreach(t time.Time, id, serviceName string) recorder.Record {
	r := recorder.Record{Time: t, Kind: recorder.KindEvent, Event: recorder.EventUnreachable, ID: id}
	if serviceName != "" {
		r.Data = map[string]any{"serviceName": serviceName}
	}
	return r
}

func reach(t time.Time, id string) recorder.Record {
	return recorder.Record{Time: t, Kind: recorder.KindEvent, Event: recorder.EventReachable, ID: id, Data: map[string]any{"serviceName": "x"}}
}

func host(t time.Time, metric string, v float64) recorder.Record {
	return recorder.Record{Time: t, Kind: recorder.KindValue, ID: recorder.HostID, Type: metric, Value: v}
}

func logLine(t time.Time, level, plugin, text string) recorder.Record {
	return recorder.Record{Time: t, Kind: recorder.KindLog, Data: map[string]any{"level": level, "plugin": plugin, "text": text}}
}

func bridge(t time.Time, user string, pid int) recorder.Record {
	return recorder.Record{Time: t, Kind: recorder.KindEvent, Event: recorder.EventChildBridge, ID: user,
		Data: map[string]any{"status": "ok", "pid": float64(pid), "manuallyStopped": false, "name": "Hue", "plugin": "homebridge-hue"}}
}

// fakeClock is a settable clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// ruleSet is a mutable rule list; every rule starts disabled.
type ruleSet struct {
	mu    sync.Mutex
	rules []notify.Rule
}

func newRuleSet() *ruleSet {
	rs := &ruleSet{rules: notify.DefaultRules()}
	for i := range rs.rules {
		rs.rules[i].Enabled = false
	}
	return rs
}

func (rs *ruleSet) get() []notify.Rule {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return slices.Clone(rs.rules)
}

// set enables (or, with on false, disables) a rule and changes it with fn.
func (rs *ruleSet) set(name string, on bool, fn func(*notify.Rule)) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for i := range rs.rules {
		if rs.rules[i].Name == name {
			rs.rules[i].Enabled = on
			if fn != nil {
				fn(&rs.rules[i])
			}
			if err := notify.ValidateRule(rs.rules[i]); err != nil {
				panic(err)
			}
			return
		}
	}
	panic("no rule " + name)
}

// fakeJobs is a JobSource.
type fakeJobs struct {
	mu   sync.Mutex
	jobs []jobs.Job
	err  error
}

func (f *fakeJobs) add(j jobs.Job) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = append(f.jobs, j)
}

func (f *fakeJobs) List(limit int, status jobs.Status) ([]jobs.Job, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, 0, f.err
	}
	var out []jobs.Job
	for _, j := range f.jobs {
		if status == "" || j.Status == status {
			out = append(out, j)
		}
	}
	return out, len(out), nil
}

func job(id string, kind jobs.Kind, status jobs.Status, name string, finished time.Time) jobs.Job {
	f := finished
	return jobs.Job{ID: id, Kind: kind, Status: status, Args: map[string]any{"name": name},
		StartedAt: finished.Add(-time.Minute), FinishedAt: &f, Error: "it broke"}
}

// call is one Notify call.
type call struct {
	alert Alert
	event string
}

// notifier records Notify calls and answers with reply (one OK delivery by
// default).
type notifier struct {
	mu    sync.Mutex
	calls []call
	reply func(a Alert, event string) []Delivery
}

func (n *notifier) notify(_ context.Context, a Alert, event string) []Delivery {
	n.mu.Lock()
	n.calls = append(n.calls, call{a, event})
	reply := n.reply
	n.mu.Unlock()
	if reply != nil {
		return reply(a, event)
	}
	return []Delivery{{Channel: notify.TypeNtfy, Event: event, Time: time.Now(), OK: true}}
}

func (n *notifier) take() []call {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := n.calls
	n.calls = nil
	return c
}

// harness is one watchdog under test with its fakes.
type harness struct {
	t         *testing.T
	clock     *fakeClock
	hist      *memHistory
	rules     *ruleSet
	jobs      *fakeJobs
	sent      *notifier
	path      string
	changes   atomic.Int32
	requested recorder.Requested
	loc       *time.Location
	w         *Watchdog
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{
		t:     t,
		clock: &fakeClock{t: t0},
		hist:  &memHistory{},
		rules: newRuleSet(),
		jobs:  &fakeJobs{},
		sent:  &notifier{},
		path:  filepath.Join(t.TempDir(), "data", "alerts.json"),
		loc:   time.UTC,
	}
}

// start creates the watchdog (again, after a restart).
func (h *harness) start() *Watchdog {
	h.t.Helper()
	w, err := New(h.config())
	if err != nil {
		h.t.Fatalf("New: %v", err)
	}
	h.w = w
	return w
}

func (h *harness) config() Config {
	return Config{
		History:   h.hist,
		Rules:     h.rules.get,
		Jobs:      h.jobs,
		Requested: h.requested,
		Notify:    h.sent.notify,
		StatePath: h.path,
		Location:  h.loc,
		OnChange:  func() { h.changes.Add(1) },
		Now:       h.clock.Now,
	}
}

// at evaluates at t0+d.
func (h *harness) at(d time.Duration) {
	h.t.Helper()
	h.clock.set(t0.Add(d))
	h.w.Evaluate(context.Background())
}

// active returns the active alerts of a rule.
func (h *harness) active(rule string) []Alert {
	var out []Alert
	for _, a := range h.w.Active() {
		if a.Rule == rule {
			out = append(out, a)
		}
	}
	return out
}

// one returns the only alert of a rule among all alerts.
func (h *harness) one(rule string) Alert {
	h.t.Helper()
	var out []Alert
	for _, a := range h.w.Alerts(time.Time{}) {
		if a.Rule == rule {
			out = append(out, a)
		}
	}
	if len(out) != 1 {
		h.t.Fatalf("%d %s alerts, want 1: %+v", len(out), rule, out)
	}
	return out[0]
}

func events(calls []call) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.event+" "+c.alert.Rule+" "+c.alert.Subject)
	}
	return out
}

var errScan = errors.New("scan failed")
