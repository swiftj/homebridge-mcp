package recorder

import (
	"math"
	"strings"
	"testing"
	"time"
)

func at(min int) time.Time { return day0.Add(time.Duration(min) * time.Minute) }

func event(t time.Time, name string, id string, data map[string]any) Record {
	return Record{Time: t, Kind: KindEvent, Event: name, ID: id, Data: data}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func storeWith(t *testing.T, now time.Time, recs ...Record) *Store {
	t.Helper()
	s := newStore(t, now)
	appendAll(t, s, recs...)
	return s
}

// oneSeries checks a History result has exactly one series and returns it.
func oneSeries(t *testing.T) func([]Series, error) Series {
	return func(got []Series, err error) Series {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 {
			t.Fatalf("got %d series: %+v", len(got), got)
		}
		return got[0]
	}
}

func TestHistorySeedAndAverage(t *testing.T) {
	// Window [60, 180): seed 10 at 30, 20 at 90.
	s := storeWith(t, at(300),
		val(at(30), "a", "T", 10.0),
		val(at(90), "a", "T", 20.0),
		val(at(100), "b", "T", 99.0), // another accessory
	)
	got, err := History(s, "a", "", at(60), at(180), 2)
	ser := oneSeries(t)(got, err)
	if ser.Type != "T" || ser.Count != 1 {
		t.Fatalf("series %+v", ser)
	}
	// 10 for 30 min, 20 for 90 min.
	if !near(ser.Avg, 17.5) {
		t.Errorf("avg %v", ser.Avg)
	}
	if ser.Min != (Point{At: at(60), Value: 10}) || ser.Max != (Point{At: at(90), Value: 20}) || ser.Last != (Point{At: at(90), Value: 20}) {
		t.Errorf("min/max/last %+v %+v %+v", ser.Min, ser.Max, ser.Last)
	}
	want := []Point{{At: at(60), Value: 15}, {At: at(120), Value: 20}}
	if len(ser.Points) != 2 || ser.Points[0] != want[0] || ser.Points[1] != want[1] {
		t.Errorf("points %+v", ser.Points)
	}

	// A value more than an hour before from does not seed.
	got, err = History(s, "a", "", at(160), at(180), 10)
	if err != nil || len(got) != 0 {
		t.Errorf("seed older than an hour: %+v %v", got, err)
	}

	// Only the seed: the value held through the window.
	got, err = History(s, "a", "", at(100), at(130), 3)
	ser = oneSeries(t)(got, err)
	if ser.Count != 0 || ser.Avg != 20 || len(ser.Points) != 3 || ser.Last.At != at(100) {
		t.Errorf("seed only: %+v", ser)
	}
}

func TestHistoryBoolsAndTypes(t *testing.T) {
	s := storeWith(t, at(300),
		val(at(0), "a", "On", true),
		val(at(0), "a", "Name", "Lamp"), // not a value
		val(at(0), "a", "Brightness", 40.0),
		val(at(90), "a", "On", false),
	)
	got, err := History(s, "a", "", at(0), at(120), 4)
	if err != nil || len(got) != 2 || got[0].Type != "Brightness" || got[1].Type != "On" {
		t.Fatalf("got %+v %v", got, err)
	}
	on := got[1]
	if !near(on.Avg, 0.75) || on.Min.Value != 0 || on.Max.Value != 1 || on.Last != (Point{At: at(90), Value: 0}) {
		t.Errorf("on %+v", on)
	}
	if len(on.Points) != 4 || on.Points[3].Value != 0 || on.Points[2].Value != 1 {
		t.Errorf("points %+v", on.Points)
	}

	ser := oneSeries(t)(History(s, "a", "Brightness", at(0), at(120), 4))
	if ser.Avg != 40 || ser.Count != 1 {
		t.Errorf("filtered %+v", ser)
	}
	if got, err := History(s, "nobody", "", at(0), at(120), 4); err != nil || got == nil || len(got) != 0 {
		t.Errorf("no data: %#v %v", got, err)
	}
}

func TestHistoryBuckets(t *testing.T) {
	var recs []Record
	for i := range 1000 {
		recs = append(recs, val(at(0).Add(time.Duration(i)*6*time.Second), HostID, HostCPULoad, float64(i%7)))
	}
	recs = append(recs, val(at(10), HostID, HostMemAvailable, 1e9))
	s := storeWith(t, at(300), recs...)
	for _, c := range []struct{ maxPoints, want int }{{10, 10}, {1, 2}, {1000, 500}} {
		ser := oneSeries(t)(History(s, HostID, HostCPULoad, at(0), at(100), c.maxPoints))
		if len(ser.Points) != c.want {
			t.Errorf("maxPoints %d: %d points", c.maxPoints, len(ser.Points))
		}
		if ser.Count != 1000 || ser.Min.Value != 0 || ser.Max.Value != 6 || ser.Last.Value != float64(999%7) {
			t.Errorf("stats %+v", ser)
		}
	}
	// Empty buckets are left out: the first value arrives at 90.
	s = storeWith(t, at(300), val(at(90), "a", "T", 5.0))
	ser := oneSeries(t)(History(s, "a", "", at(0), at(120), 4))
	if len(ser.Points) != 1 || ser.Points[0] != (Point{At: at(90), Value: 5}) {
		t.Errorf("points %+v", ser.Points)
	}
}

func TestHistoryEndOfRecording(t *testing.T) {
	recs := []Record{
		val(at(0), "a", "T", 5.0),
		val(at(30), "a", "T", 15.0),
		event(at(60), EventRecorderStop, "", nil),
	}
	s := storeWith(t, at(300), recs...)
	ser := oneSeries(t)(History(s, "a", "", at(0), at(120), 2))
	if !near(ser.Avg, 10) || len(ser.Points) != 1 {
		t.Errorf("stopped: %+v", ser)
	}
	// Recording resumed before to: the last value counts until to.
	s = storeWith(t, at(300), append(recs, event(at(90), EventRecorderStart, "", nil))...)
	ser = oneSeries(t)(History(s, "a", "", at(0), at(120), 2))
	if !near(ser.Avg, 12.5) {
		t.Errorf("resumed: %+v", ser)
	}
	// A seed from before a stop that is before from is not used.
	s = storeWith(t, at(300), val(at(0), "a", "T", 5.0), event(at(20), EventRecorderStop, "", nil),
		event(at(40), EventRecorderStart, "", nil), val(at(45), "a", "T", 7.0))
	ser = oneSeries(t)(History(s, "a", "", at(30), at(60), 2))
	if ser.Avg != 7 || ser.Min.Value != 7 {
		t.Errorf("stale seed used: %+v", ser)
	}
}

func TestCoverage(t *testing.T) {
	h := func(n float64) time.Time { return day0.Add(time.Duration(n * float64(time.Hour))) }
	s := storeWith(t, h(20),
		event(h(1), EventRecorderStart, "", nil),
		event(h(3), EventRecorderStop, "", nil),
		event(h(5), EventRecorderStart, "", nil), // crashes
		val(h(6), HostID, HostCPULoad, 1.0),
		event(h(7), EventRecorderStart, "", nil), // still running
	)
	// [0, 10h), now 9h: 2h + 1h + 2h.
	c, err := Coverage(s, h(0), h(10), h(9))
	if err != nil || !near(c, 0.5) {
		t.Errorf("coverage %v %v", c, err)
	}
	// Clipped: [2h, 6h) has 1h + 1h.
	if c, _ := Coverage(s, h(2), h(6), h(20)); !near(c, 0.5) {
		t.Errorf("clipped %v", c)
	}
	// After the crashed run's last record: not running until 7h.
	if c, _ := Coverage(s, h(6.5), h(7.5), h(20)); !near(c, 0.5) {
		t.Errorf("after crash %v", c)
	}
	// Nothing recorded.
	if c, _ := Coverage(newStore(t, h(20)), h(0), h(10), h(20)); c != 0 {
		t.Errorf("empty %v", c)
	}

	// A start two days before the window, with no records since.
	s = storeWith(t, h(80),
		event(h(0), EventRecorderStart, "", nil),
		val(h(1), HostID, HostCPULoad, 1.0),
		event(h(52), EventRecorderStop, "", nil),
	)
	if c, _ := Coverage(s, h(50), h(54), h(80)); !near(c, 0.5) {
		t.Errorf("look back %v", c)
	}
}

func cbRec(t time.Time, user, status string, pid int, manual bool) Record {
	d := map[string]any{"status": status, "manuallyStopped": manual, "name": "Bridge " + user[:2], "plugin": "homebridge-x"}
	if pid > 0 {
		d["pid"] = float64(pid)
	}
	return event(t, EventChildBridge, user, d)
}

func healthOf(t *testing.T, s Scanner, now time.Time, req Requested) []BridgeHealth {
	t.Helper()
	got, err := ChildBridgeHealth(s, day0, now.Add(time.Minute), now, req)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestChildBridgeRestartsAndCrashes(t *testing.T) {
	const u = "AA:BB:CC:DD:EE:01"
	now := at(100)
	s := storeWith(t, now,
		cbRec(at(0), u, "ok", 100, false),
		cbRec(at(10), u, "ok", 200, false),                   // restart by pid: crash
		cbRec(at(20), "aabbccddee01", "down", 0, false),      // same bridge
		cbRec(at(21), u, "pending", 0, false),                // still down
		cbRec(at(22), u, "ok", 300, false),                   // restart through down: crash
		cbRec(at(30), u, "down", 0, true),                    // manual stop
		cbRec(at(40), u, "ok", 400, false),                   // started: not a crash
		cbRec(at(50), "aa:bb:cc:dd:ee:01", "ok", 500, false), // requested below
	)
	req := func(user string, t time.Time) bool {
		r := at(49)
		return !r.Before(t.Add(-2*time.Minute)) && !r.After(t)
	}
	got := healthOf(t, s, now, req)
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	b := got[0]
	if b.RestartCount != 4 || b.CrashCount != 2 || b.Status != "ok" || *b.PID != 500 || b.Username != "aa:bb:cc:dd:ee:01" {
		t.Errorf("health %+v", b)
	}
	if b.UpSince == nil || !b.UpSince.Equal(at(50)) || b.LastCrashAt == nil || !b.LastCrashAt.Equal(at(22)) {
		t.Errorf("times %+v", b)
	}
	if len(b.RecentCrashes) != 2 || !b.RecentCrashes[0].Equal(at(22)) || b.CrashLoop {
		t.Errorf("crashes %+v", b.RecentCrashes)
	}
	// Without requested, the last restart is a crash too.
	if b := healthOf(t, s, now, nil)[0]; b.CrashCount != 3 {
		t.Errorf("nil requested: %+v", b)
	}
	// A request at the time it went down accounts for a slow restart.
	s = storeWith(t, now, cbRec(at(0), u, "ok", 1, false), cbRec(at(10), u, "down", 0, false), cbRec(at(15), u, "ok", 2, false))
	req = func(_ string, t time.Time) bool { return t.Equal(at(10)) }
	if b := healthOf(t, s, now, req)[0]; b.RestartCount != 1 || b.CrashCount != 0 {
		t.Errorf("requested at down: %+v", b)
	}
	// Down now: no uptime.
	s = storeWith(t, now, cbRec(at(0), u, "ok", 1, false), cbRec(at(10), u, "down", 0, true))
	if b := healthOf(t, s, now, nil)[0]; b.UpSince != nil || !b.ManuallyStopped || b.PID != nil {
		t.Errorf("down: %+v", b)
	}
}

func TestChildBridgeCrashLoop(t *testing.T) {
	const u = "AA:BB:CC:DD:EE:02"
	now := at(120)
	crashesAt := func(mins ...int) *Store {
		recs := []Record{cbRec(at(0), u, "ok", 1, false)}
		for i, m := range mins {
			recs = append(recs, cbRec(at(m), u, "ok", i+2, false))
		}
		return storeWith(t, now, recs...)
	}
	if b := healthOf(t, crashesAt(111, 115, 120), now, nil)[0]; !b.CrashLoop || b.CrashCount != 3 {
		t.Errorf("3 in 9 minutes: %+v", b)
	}
	if b := healthOf(t, crashesAt(110, 115, 120), now, nil)[0]; !b.CrashLoop {
		t.Errorf("3 in 10 minutes: %+v", b)
	}
	if b := healthOf(t, crashesAt(109, 115, 120), now, nil)[0]; b.CrashLoop {
		t.Errorf("3 in 11 minutes: %+v", b)
	}
	// A loop that ended long ago.
	if b := healthOf(t, crashesAt(10, 12, 14), now, nil)[0]; b.CrashLoop {
		t.Errorf("old loop: %+v", b)
	}

	// At most 20 recent crashes, newest first; sorted by name.
	var mins []int
	for i := range 25 {
		mins = append(mins, 5+i)
	}
	s := crashesAt(mins...)
	appendAll(t, s, cbRec(at(1), "00:11:22:33:44:55", "ok", 9, false))
	got := healthOf(t, s, now, nil)
	if len(got) != 2 || got[0].Name != "Bridge 00" {
		t.Fatalf("order %+v", got)
	}
	b := got[1]
	if b.CrashCount != 25 || len(b.RecentCrashes) != 20 || !b.RecentCrashes[0].Equal(at(29)) || !b.RecentCrashes[19].Equal(at(10)) {
		t.Errorf("recent %d %v", len(b.RecentCrashes), b.RecentCrashes)
	}
}

func TestUnresponsive(t *testing.T) {
	from, to := at(0), at(300)
	live := []AccessoryRef{
		{UniqueID: "k", ServiceName: "Kitchen Light", Group: "p2", Unreachable: true},
		{UniqueID: "h", ServiceName: "Hall Sensor", Group: "p1"},
		{UniqueID: "c", ServiceName: "Cellar Sensor", Group: "p1"},
		{UniqueID: "g", ServiceName: "Garage Door", Group: "p1"},
		{UniqueID: "d", ServiceName: "Garage Doorbell Light", Group: "p1"},
		{UniqueID: "tv", ServiceName: "TV", Group: "p1"},
		{UniqueID: "s", ServiceName: "Stale Temp", Group: "p3"},
		{UniqueID: "r", ServiceName: "Regular Temp", Group: "p3"},
		{UniqueID: "f", ServiceName: "Few Temp", Group: "p3"},
	}
	recs := []Record{
		event(at(10), EventUnreachable, "h", nil),
		event(at(10), EventUnreachable, "c", nil),
		event(at(20), EventReachable, "c", nil),
		{Time: at(30), Kind: KindLog, Data: map[string]any{"level": "warn", "plugin": "x", "text": "[x] garage door: timeout"}},
		{Time: at(40), Kind: KindLog, Data: map[string]any{"level": "error", "plugin": "x", "text": "[x] Failed to reach Garage Door (" + strings.Repeat("é", 150) + ")"}},
		{Time: at(50), Kind: KindLog, Data: map[string]any{"level": "error", "text": "TV off; Garage Doorbells fine"}},
	}
	// Stale: changes every 10 minutes until 60, then nothing until 300.
	// Regular: changes every 10 minutes throughout. Few: 5 changes only.
	for i := 0; i <= 29; i++ {
		v := float64(i % 2)
		if i <= 6 {
			recs = append(recs, val(at(i*10), "s", "CurrentTemperature", 20+v))
		} else {
			recs = append(recs, val(at(i*10), "s", "CurrentTemperature", 20.0)) // re-recorded, unchanged
		}
		recs = append(recs, val(at(i*10), "r", "CurrentTemperature", 20+v))
		if i <= 5 {
			recs = append(recs, val(at(i*10), "f", "CurrentTemperature", 20+v))
		}
	}
	s := storeWith(t, to, recs...)
	got, err := Unresponsive(s, from, to, live)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, f := range got {
		ids = append(ids, f.UniqueID)
	}
	if strings.Join(ids, " ") != "g h k s" {
		t.Fatalf("findings %v: %+v", ids, got)
	}
	g := got[0]
	if len(g.Reasons) != 1 || g.Reasons[0].Kind != ReasonLogErrors || !g.Reasons[0].At.Equal(at(40)) {
		t.Fatalf("garage %+v", g.Reasons)
	}
	d := g.Reasons[0].Detail
	if !strings.HasPrefix(d, "1 log error and 1 warning naming it; latest: ") || !strings.Contains(d, "Failed to reach") || len(d) > 300 || strings.Contains(d, "\\x") {
		t.Errorf("detail %q", d)
	}
	if r := got[1].Reasons; len(r) != 1 || r[0].Kind != ReasonUnreachable || !r[0].At.Equal(at(10)) {
		t.Errorf("hall %+v", r)
	}
	if r := got[2].Reasons; len(r) != 1 || r[0].Kind != ReasonUnreachable || r[0].Detail != "not answering now" {
		t.Errorf("kitchen %+v", r)
	}
	r := got[3].Reasons
	if len(r) != 1 || r[0].Kind != ReasonStale || !r[0].At.Equal(at(60)) ||
		r[0].Detail != "CurrentTemperature has not changed for 4h; it usually changes every 10m" {
		t.Errorf("stale %+v", r)
	}
}

func TestContainsWord(t *testing.T) {
	for _, c := range []struct {
		text, word string
		want       bool
	}{
		{"garage door open", "garage door", true},
		{"garage doors", "garage door", false},
		{"the garage door.", "garage door", true},
		{"mygarage door", "garage door", false},
		{"lamp_1 off", "lamp", false},
		{"lamp lamp_1", "lamp_1", true},
		{"[lamp (1)] x", "lamp (1)", true},
		{"élan lan", "lan", true},
		{"élan", "lan", false},
	} {
		if got := containsWord(c.text, c.word); got != c.want {
			t.Errorf("containsWord(%q, %q) = %v", c.text, c.word, got)
		}
	}
}

func TestLastSeen(t *testing.T) {
	snap := func(tm time.Time, names ...string) Record {
		var list []any
		for _, n := range names {
			list = append(list, map[string]any{"uniqueId": n, "serviceName": n + " Service", "name": n, "type": "Switch", "bridge": ""})
		}
		return event(tm, EventSnapshot, "", map[string]any{"accessories": list})
	}
	s := storeWith(t, at(300), snap(at(0), "A", "B"), snap(at(60), "A"), snap(at(400), "A"))
	got, err := LastSeen(s, at(0), at(120))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || !got["A"].Equal(at(60)) || !got["A Service"].Equal(at(60)) || !got["B"].Equal(at(0)) || !got["B Service"].Equal(at(0)) {
		t.Errorf("last seen %v", got)
	}
}
