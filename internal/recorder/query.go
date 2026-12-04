package recorder

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// Point is one value at one time.
type Point struct {
	At    time.Time
	Value float64
}

// Series is the history of one characteristic (or host metric).
type Series struct {
	Type  string
	Count int // records in the window
	// Min, Max and Last are over the records in the window and the seed
	// value; a seed counts as at the start of the window.
	Min  Point
	Max  Point
	Last Point
	// Avg is time-weighted: each value counts until the next one, the last
	// until the end of the window (or the end of recording, when earlier).
	Avg float64
	// Points averages the values into at most maxPoints equal time buckets
	// across the window, each point at its bucket's start; empty buckets
	// are left out. Booleans count as 0 and 1. Each bucket's average is
	// time-weighted, like Avg.
	Points []Point
}

// History returns the series of id (an accessory uniqueId or HostID) in
// [from, to), one per characteristic type, sorted by type; only typ when it
// is not "". The value in force at from (the last value before it, within
// one hour, since values are re-recorded hourly) seeds each series so the
// average covers the whole window. maxPoints is clamped to 2-500.
//
// The end of recording is the latest EventRecorderStop before to, when it
// is at or after a series' last value and no EventRecorderStart follows it
// before to. A seed recorded before an EventRecorderStop that is itself
// before from is not used. No data gives an empty slice, not an error.
func History(s Scanner, id, typ string, from, to time.Time, maxPoints int) ([]Series, error) {
	out := []Series{}
	if !from.Before(to) {
		return out, nil
	}
	maxPoints = min(max(maxPoints, minPoints), maxPointsCap)
	h := &history{from: from, to: to, n: maxPoints, width: float64(to.Sub(from)) / float64(maxPoints), byType: map[string]*seriesAcc{}}

	err := s.Scan(from.Add(-seedLookback), to, func(r Record) bool {
		switch r.Kind {
		case KindEvent:
			switch r.Event {
			case EventRecorderStart:
				h.lastRec = recEvent{set: true, at: r.Time}
			case EventRecorderStop:
				h.lastRec = recEvent{set: true, stop: true, at: r.Time}
				if r.Time.Before(from) {
					for _, a := range h.byType {
						if a.hasSeed && !a.seed.At.After(r.Time) {
							a.hasSeed = false
						}
					}
				}
			}
		case KindValue:
			if r.ID != id || r.Type == "" || (typ != "" && r.Type != typ) {
				return true
			}
			v, ok := numeric(r.Value)
			if !ok {
				return true
			}
			a := h.acc(r.Type)
			if r.Time.Before(from) {
				if !a.started && (!a.hasSeed || !r.Time.Before(a.seed.At)) {
					a.seed, a.hasSeed = Point{At: r.Time, Value: v}, true
				}
				return true
			}
			h.add(a, r.Time, v)
		}
		return true
	})
	if err != nil {
		return nil, err
	}

	types := make([]string, 0, len(h.byType))
	for t := range h.byType {
		types = append(types, t)
	}
	slices.Sort(types)
	for _, t := range types {
		a := h.byType[t]
		if !a.started {
			if !a.hasSeed {
				continue
			}
			h.start(a)
		}
		end := to
		if h.lastRec.set && h.lastRec.stop && !h.lastRec.at.Before(a.cur.At) {
			end = h.lastRec.at
		}
		h.segment(a, a.cur.At, end, a.cur.Value)
		out = append(out, a.series(h))
	}
	return out, nil
}

// History limits.
const (
	minPoints    = 2
	maxPointsCap = 500
	seedLookback = time.Hour
)

// recEvent is the latest recorder start or stop seen.
type recEvent struct {
	set  bool
	stop bool
	at   time.Time
}

// history is the state of one History query.
type history struct {
	from, to time.Time
	n        int
	width    float64 // bucket width in nanoseconds
	byType   map[string]*seriesAcc
	lastRec  recEvent
}

// seriesAcc accumulates one series. Its size is O(maxPoints).
type seriesAcc struct {
	typ     string
	seed    Point
	hasSeed bool
	started bool
	count   int
	cur     Point // the value in force and since when
	min     Point
	max     Point
	last    Point
	sum     float64 // value × seconds
	dur     float64 // seconds
	bsum    []float64
	bdur    []float64
}

func (h *history) acc(typ string) *seriesAcc {
	a := h.byType[typ]
	if a == nil {
		a = &seriesAcc{typ: typ}
		h.byType[typ] = a
	}
	return a
}

// start begins a series at from, with its seed when there is one.
func (h *history) start(a *seriesAcc) {
	a.started = true
	a.bsum = make([]float64, h.n)
	a.bdur = make([]float64, h.n)
	if a.hasSeed {
		p := Point{At: h.from, Value: a.seed.Value}
		a.cur, a.min, a.max, a.last = p, p, p, p
	}
}

// add takes a value recorded at t in the window.
func (h *history) add(a *seriesAcc, t time.Time, v float64) {
	if !a.started {
		h.start(a)
		if !a.hasSeed {
			p := Point{At: t, Value: v}
			a.cur, a.min, a.max, a.last = p, p, p, p
		}
	}
	if t.Before(a.cur.At) {
		t = a.cur.At // out of order: counts from the latest time seen
	}
	h.segment(a, a.cur.At, t, a.cur.Value)
	p := Point{At: t, Value: v}
	a.cur, a.last = p, p
	a.count++
	if v < a.min.Value {
		a.min = p
	}
	if v > a.max.Value {
		a.max = p
	}
}

// segment adds value v held over [t0, t1) to the totals and the buckets.
func (h *history) segment(a *seriesAcc, t0, t1 time.Time, v float64) {
	if t0.Before(h.from) {
		t0 = h.from
	}
	if t1.After(h.to) {
		t1 = h.to
	}
	if !t1.After(t0) {
		return
	}
	start, end := float64(t0.Sub(h.from)), float64(t1.Sub(h.from))
	secs := (end - start) / float64(time.Second)
	a.sum += v * secs
	a.dur += secs
	for i := min(int(start/h.width), h.n-1); i < h.n; i++ {
		bs, be := float64(i)*h.width, float64(i+1)*h.width
		if i == h.n-1 {
			be = math.Inf(1)
		}
		if bs >= end {
			break
		}
		o := (min(end, be) - max(start, bs)) / float64(time.Second)
		if o > 0 {
			a.bsum[i] += v * o
			a.bdur[i] += o
		}
	}
}

// series finishes the accumulated series.
func (a *seriesAcc) series(h *history) Series {
	s := Series{Type: a.typ, Count: a.count, Min: a.min, Max: a.max, Last: a.last, Avg: a.last.Value, Points: []Point{}}
	if a.dur > 0 {
		s.Avg = a.sum / a.dur
	}
	for i := range h.n {
		if a.bdur[i] > 0 {
			s.Points = append(s.Points, Point{At: h.bucketStart(i), Value: a.bsum[i] / a.bdur[i]})
		}
	}
	if len(s.Points) == 0 {
		// A value that held for no time (recorded at the very end of
		// recording) still shows up once.
		i := min(int(float64(a.last.At.Sub(h.from))/h.width), h.n-1)
		s.Points = append(s.Points, Point{At: h.bucketStart(i), Value: a.last.Value})
	}
	return s
}

func (h *history) bucketStart(i int) time.Time {
	return h.from.Add(time.Duration(float64(i) * h.width))
}

// numeric is a recorded value as a number: float64 as is, bool as 0 or 1.
// Anything else (including NaN and infinities) is not a value.
func numeric(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// Coverage is the share (0-1) of [from, to) the recorder was running,
// from EventRecorderStart and EventRecorderStop. A start with no matching
// stop runs until the last record before the next start, or until to (or
// now, when earlier) if it is the latest start before to.
//
// To find a start before from, Coverage looks back one day at a time, at
// most the Scanner's Days() (7 when it has no Days method).
func Coverage(s Scanner, from, to, now time.Time) (float64, error) {
	if !from.Before(to) {
		return 0, nil
	}
	c := &coverage{from: from, to: to}

	// The state at from: the latest start or stop before it.
	lookback := defaultDays
	if d, ok := s.(interface{ Days() int }); ok && d.Days() > 0 {
		lookback = d.Days()
	}
	for k := 1; k <= lookback; k++ {
		var (
			last        recEvent
			lastRecord  time.Time
			chunkRecord bool
		)
		err := s.Scan(from.Add(-time.Duration(k)*day), from.Add(-time.Duration(k-1)*day), func(r Record) bool {
			if r.Time.After(lastRecord) {
				lastRecord = r.Time
			}
			chunkRecord = true
			if r.Kind == KindEvent && (r.Event == EventRecorderStart || r.Event == EventRecorderStop) {
				last = recEvent{set: true, stop: r.Event == EventRecorderStop, at: r.Time}
			}
			return true
		})
		if err != nil {
			return 0, err
		}
		if chunkRecord && c.lastRecord.IsZero() {
			c.lastRecord = lastRecord // the last record before from
		}
		if last.set {
			if !last.stop {
				c.running, c.runStart = true, last.at
			}
			break
		}
	}

	err := s.Scan(from, to, func(r Record) bool {
		if r.Kind == KindEvent {
			switch r.Event {
			case EventRecorderStart:
				if c.running {
					c.add(c.runStart, c.lastRecord) // a crash
				}
				c.running, c.runStart = true, r.Time
			case EventRecorderStop:
				if c.running {
					c.add(c.runStart, r.Time)
					c.running = false
				}
			}
		}
		if r.Time.After(c.lastRecord) {
			c.lastRecord = r.Time
		}
		return true
	})
	if err != nil {
		return 0, err
	}
	if c.running {
		c.add(c.runStart, minTime(to, now))
	}
	share := c.covered.Seconds() / to.Sub(from).Seconds()
	return min(max(share, 0), 1), nil
}

// coverage is the state of one Coverage query.
type coverage struct {
	from, to   time.Time
	running    bool
	runStart   time.Time
	lastRecord time.Time
	covered    time.Duration
}

// add counts [a, b) clipped to the window.
func (c *coverage) add(a, b time.Time) {
	if a.Before(c.from) {
		a = c.from
	}
	if b.After(c.to) {
		b = c.to
	}
	if b.After(a) {
		c.covered += b.Sub(a)
	}
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// BridgeHealth is the health of one child bridge over a window.
type BridgeHealth struct {
	Username        string
	Name            string
	Plugin          string
	Status          string // latest reported
	PID             *int   // latest reported
	ManuallyStopped bool
	UpSince         *time.Time // the last restart (or first seen up); nil when not up
	RestartCount    int
	CrashCount      int
	RecentCrashes   []time.Time // crashes in the window, newest first, at most 20
	LastCrashAt     *time.Time
	// CrashLoop: CrashLoopCount or more crashes within CrashLoopWindow,
	// ending at or after now minus CrashLoopWindow.
	CrashLoop bool
}

// The crash loop rule (docs/services.md, Child-bridge health).
const (
	CrashLoopCount  = 3
	CrashLoopWindow = 10 * time.Minute
)

// Requested reports whether a restart or stop of the child bridge username
// was requested (through this server or the Homebridge UI) in the 2
// minutes up to at (at-2m <= request time <= at), so the restart is not a
// crash. Callers answer from the change history; nil means none were
// requested.
type Requested func(username string, at time.Time) bool

// maxRecentCrashes bounds BridgeHealth.RecentCrashes.
const maxRecentCrashes = 20

// ChildBridgeHealth works out restarts, crashes, crash loops and uptime per
// child bridge from EventChildBridge records in [from, to):
//
//   - A restart is a new pid, or a status change through "down" (or a
//     stop) back to "ok".
//   - A crash is a restart that requested does not account for (within 2
//     minutes before it) and that was not preceded by manuallyStopped.
//     requested is asked about the time of the restart and, for a restart
//     through "down", also about the time the bridge went down.
//   - Bridges are keyed by username compared ignoring case and colons,
//     sorted by name.
func ChildBridgeHealth(s Scanner, from, to, now time.Time, requested Requested) ([]BridgeHealth, error) {
	bridges := map[string]*bridgeAcc{}
	err := s.Scan(from, to, func(r Record) bool {
		if r.Kind != KindEvent || r.Event != EventChildBridge || r.ID == "" {
			return true
		}
		key := normalizeUsername(r.ID)
		b := bridges[key]
		if b == nil {
			b = &bridgeAcc{}
			bridges[key] = b
		}
		b.add(r, now, requested)
		return true
	})
	if err != nil {
		return nil, err
	}
	out := make([]BridgeHealth, 0, len(bridges))
	for _, b := range bridges {
		h := b.h
		if h.Status != "ok" {
			h.UpSince = nil
		}
		slices.Reverse(h.RecentCrashes)
		out = append(out, h)
	}
	slices.SortFunc(out, func(a, b BridgeHealth) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(normalizeUsername(a.Username), normalizeUsername(b.Username)))
	})
	return out, nil
}

// bridgeAcc accumulates one child bridge.
type bridgeAcc struct {
	h        BridgeHealth // RecentCrashes oldest first until the end
	lastPID  *int         // the last pid reported
	wentDown bool         // down or stopped since it was last up
	downAt   time.Time
	manual   bool        // manuallyStopped since it was last up
	prev     []time.Time // the last CrashLoopCount-1 crashes
}

func (b *bridgeAcc) add(r Record, now time.Time, requested Requested) {
	t := r.Time
	status, _ := r.Data["status"].(string)
	pid := pidOf(r.Data["pid"])
	ms, hasMS := r.Data["manuallyStopped"].(bool)

	h := &b.h
	h.Username = r.ID
	if name, _ := r.Data["name"].(string); name != "" {
		h.Name = name
	}
	if plugin, _ := r.Data["plugin"].(string); plugin != "" {
		h.Plugin = plugin
	}
	if status != "" {
		h.Status = status
	}
	h.PID = pid
	if hasMS {
		h.ManuallyStopped = ms
	}

	restart := (pid != nil && b.lastPID != nil && *pid != *b.lastPID) ||
		(status == "ok" && b.wentDown)
	isDown := status == "down" || status == "stopped" || (hasMS && ms)
	if hasMS && ms {
		b.manual = true
	}
	if pid != nil {
		b.lastPID = pid
	}

	switch {
	case restart:
		h.RestartCount++
		up := t
		h.UpSince = &up
		asked := requested != nil && (requested(h.Username, t) || (b.wentDown && requested(h.Username, b.downAt)))
		if !b.manual && !asked {
			b.crash(t, now)
		}
		b.wentDown, b.manual = false, hasMS && ms
	case isDown:
		if !b.wentDown {
			b.wentDown, b.downAt = true, t
		}
		h.UpSince = nil
	case status == "ok" && h.UpSince == nil:
		up := t
		h.UpSince = &up
	}
}

// crash counts a crash at t and checks the crash loop rule.
func (b *bridgeAcc) crash(t, now time.Time) {
	h := &b.h
	h.CrashCount++
	at := t
	h.LastCrashAt = &at
	h.RecentCrashes = append(h.RecentCrashes, t)
	if len(h.RecentCrashes) > maxRecentCrashes {
		h.RecentCrashes = slices.Delete(h.RecentCrashes, 0, len(h.RecentCrashes)-maxRecentCrashes)
	}
	if len(b.prev) == CrashLoopCount-1 && t.Sub(b.prev[0]) <= CrashLoopWindow && !t.Before(now.Add(-CrashLoopWindow)) {
		h.CrashLoop = true
	}
	b.prev = append(b.prev, t)
	if len(b.prev) > CrashLoopCount-1 {
		b.prev = b.prev[1:]
	}
}

// pidOf is a reported pid: a whole positive number, or nil.
func pidOf(v any) *int {
	f, ok := v.(float64)
	if !ok || f <= 0 || f != math.Trunc(f) || f > math.MaxInt32 {
		return nil
	}
	p := int(f)
	return &p
}

// normalizeUsername is the key of a child bridge: the username in lower
// case without colons.
func normalizeUsername(u string) string {
	b := make([]byte, 0, len(u))
	for i := 0; i < len(u); i++ {
		c := u[i]
		if c == ':' {
			continue
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		b = append(b, c)
	}
	return string(b)
}

// AccessoryRef names a live accessory service for Unresponsive.
type AccessoryRef struct {
	UniqueID    string
	ServiceName string
	Type        string
	// Group is the plugin (for a child bridge) or bridge name the
	// accessory belongs to; results are grouped by it.
	Group string
	// Unreachable is true when its characteristics answer with no values
	// now.
	Unreachable bool
}

// Reason is one piece of evidence.
type Reason struct {
	Kind   string // ReasonUnreachable, ReasonLogErrors, ReasonStale
	Detail string
	At     time.Time // when it was last seen
}

// Reasons.
const (
	ReasonUnreachable = "unreachable" // not answering now, or unreachable events in the window
	ReasonLogErrors   = "log_errors"  // log errors or warnings naming the accessory
	ReasonStale       = "stale_value" // a usually-changing value has not changed for much longer than usual
)

// Finding is one accessory that may not be responding.
type Finding struct {
	AccessoryRef
	Reasons []Reason
}

// Unresponsive returns the live accessories with evidence of not
// responding in [from, to), sorted by Group then ServiceName:
//
//   - ReasonUnreachable: ref.Unreachable, or EventUnreachable records for
//     it in the window not followed by EventReachable.
//   - ReasonLogErrors: KindLog records whose text contains the service name
//     (whole words, case-insensitive, names of at least 3 characters); the
//     detail counts them and quotes the latest, cut to 200 bytes.
//   - ReasonStale: a numeric characteristic that changed at least 6 times
//     in the window but whose last change is older than 4 times its median
//     interval between changes, and at least 1 hour.
//
// Reasons come in that order, one ReasonStale per stale characteristic.
// Ages are measured to to; the median is over the latest 200 intervals.
func Unresponsive(s Scanner, from, to time.Time, live []AccessoryRef) ([]Finding, error) {
	return unresponsive(s, from, to, live)
}

// LastSeen returns, for each accessory name (accessory information Name,
// and service name) in EventSnapshot records of [from, to), the time of
// the latest snapshot that listed it.
func LastSeen(s Scanner, from, to time.Time) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	err := s.Scan(from, to, func(r Record) bool {
		if r.Kind != KindEvent || r.Event != EventSnapshot {
			return true
		}
		list, _ := r.Data["accessories"].([]any)
		for _, item := range list {
			m, _ := item.(map[string]any)
			for _, k := range []string{"name", "serviceName"} {
				name, _ := m[k].(string)
				if name == "" {
					continue
				}
				if seen, ok := out[name]; !ok || r.Time.After(seen) {
					out[name] = r.Time
				}
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
