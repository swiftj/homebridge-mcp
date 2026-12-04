package recorder

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const bridgeUser = "0E:11:22:33:44:55"

func TestRunConfigErrors(t *testing.T) {
	ctx := context.Background()
	if err := Run(ctx, Config{Source: &fakeSource{}}); err == nil {
		t.Error("Run without Store: want an error")
	}
	if err := run(ctx, Config{}, runOptions{store: &memStore{}}); err == nil {
		t.Error("run without Source: want an error")
	}
	if err := run(ctx, Config{Source: &fakeSource{}, Interval: -time.Second}, runOptions{store: &memStore{}}); err == nil {
		t.Error("negative Interval: want an error")
	}
}

func TestRunStartAndStop(t *testing.T) {
	h := newHarness(t)
	h.src.setAccessories(decoded(t,
		service("lamp", "Lamp", bridgeUser, "On", true, "Brightness", 40.0, "Name", "Lamp"),
		service("fan", "Fan", "AA:AA:AA:AA:AA:AA", "On", false),
	)...)
	h.src.bridges = []map[string]any{{
		"username": bridgeUser, "status": "ok", "pid": 100.0, "manuallyStopped": false,
		"name": "Hue bridge", "plugin": "homebridge-hue",
	}}
	h.src.setStatus("ok")
	h.start()

	waitFor(t, "start records", func() bool { return len(h.store.events(EventChildBridge)) == 1 })
	h.stop()

	recs := h.store.all()
	if recs[0].Event != EventRecorderStart {
		t.Fatalf("first record = %+v, want recorder_start", recs[0])
	}
	if last := recs[len(recs)-1]; last.Event != EventRecorderStop {
		t.Fatalf("last record = %+v, want recorder_stop", last)
	}
	// Order at start: values, snapshot, status, bridges.
	var order []string
	for _, r := range recs[1:] {
		switch {
		case r.Kind == KindValue && r.ID != HostID:
			order = append(order, "value:"+r.ID+"."+r.Type)
		case r.Kind == KindEvent && r.Event != EventRecorderStop:
			order = append(order, r.Event)
		}
	}
	want := []string{"value:lamp.On", "value:lamp.Brightness", "value:fan.On", EventSnapshot, EventHomebridgeStatus, EventChildBridge}
	if !slices.Equal(order, want) {
		t.Fatalf("start order = %v, want %v", order, want)
	}

	snap := h.store.events(EventSnapshot)[0].Data["accessories"].([]any)
	if len(snap) != 2 {
		t.Fatalf("snapshot has %d accessories", len(snap))
	}
	fan, lamp := snap[0].(map[string]any), snap[1].(map[string]any)
	if lamp["uniqueId"] != "lamp" || lamp["bridge"] != bridgeUser || lamp["name"] != "Lamp accessory" || lamp["type"] != "Lightbulb" {
		t.Errorf("lamp snapshot = %v", lamp)
	}
	if fan["bridge"] != "" {
		t.Errorf("fan on the main bridge: bridge = %q, want empty", fan["bridge"])
	}
	if st := h.store.events(EventHomebridgeStatus)[0].Data["status"]; st != "ok" {
		t.Errorf("status = %v", st)
	}
	b := h.store.events(EventChildBridge)[0]
	if b.ID != bridgeUser || b.Data["pid"] != 100.0 || b.Data["status"] != "ok" || b.Data["plugin"] != "homebridge-hue" {
		t.Errorf("child bridge record = %+v", b)
	}
	if h.store.values("lamp", "Name") != nil {
		t.Error("string characteristic recorded")
	}
}

func TestRunAccessoriesFeed(t *testing.T) {
	h := newHarness(t)
	h.src.setAccessories(decoded(t, service("lamp", "Lamp", "", "On", false, "Brightness", 10.0))...)
	sock := h.dial.offer("/accessories")
	h.start()

	waitFor(t, "subscription", func() bool { return slices.Contains(sock.emitted(), "get-accessories") })
	// Connected but no data yet: not push.
	if modes := h.store.feedModes("accessories"); len(modes) != 0 {
		t.Fatalf("modes before data = %v", modes)
	}
	sock.send(t, "accessories-data", []any{service("lamp", "Lamp", "", "On", false, "Brightness", 10.0)})
	waitFor(t, "push mode", func() bool { return slices.Equal(h.store.feedModes("accessories"), []string{"push"}) })

	sock.send(t, "accessories-data", []any{service("lamp", "Lamp", "", "On", true, "Brightness", 10.0)})
	waitFor(t, "On=true", func() bool { return len(h.store.values("lamp", "On")) == 2 })
	if got := h.store.values("lamp", "On")[1].Value; got != true {
		t.Errorf("On = %v", got)
	}
	if n := len(h.store.values("lamp", "Brightness")); n != 1 {
		t.Errorf("unchanged Brightness recorded %d times, want 1", n)
	}
	waitFor(t, "ChangeAccessory", func() bool { return h.changes.count(ChangeAccessory, "lamp") >= 2 })

	// All values null: unreachable; then back: reachable, values again.
	sock.send(t, "accessories-data", []any{service("lamp", "Lamp", "", "On", nil, "Brightness", nil)})
	waitFor(t, "unreachable", func() bool { return len(h.store.events(EventUnreachable)) == 1 })
	sock.send(t, "accessories-data", []any{service("lamp", "Lamp", "", "On", true, "Brightness", 10.0)})
	waitFor(t, "reachable", func() bool { return len(h.store.events(EventReachable)) == 1 })
	if n := len(h.store.values("lamp", "Brightness")); n != 2 {
		t.Errorf("Brightness after reachable recorded %d times, want 2", n)
	}
	u := h.store.events(EventUnreachable)[0]
	if u.ID != "lamp" || u.Data["serviceName"] != "Lamp" {
		t.Errorf("unreachable = %+v", u)
	}

	// A service never seen with values is not unreachable.
	sock.send(t, "accessories-data", []any{service("new", "New", "", "On", nil)})
	sock.send(t, "accessory-control-failure", "\x1b[31mfailed to set On: token=abc123\x1b[0m")
	waitFor(t, "control failure", func() bool { return len(h.store.events(EventControlFailure)) == 1 })
	if msg := h.store.events(EventControlFailure)[0].Data["message"]; msg != "failed to set On: token=__REDACTED__" {
		t.Errorf("control failure message = %q", msg)
	}
	if n := len(h.store.events(EventUnreachable)); n != 1 {
		t.Errorf("unreachable events = %d, want 1", n)
	}

	// Reload required: ask again.
	sock.send(t, "accessories-reload-required")
	waitFor(t, "re-request", func() bool {
		return len(slices.DeleteFunc(sock.emitted(), func(s string) bool { return s != "get-accessories" })) == 2
	})
	h.stop()
	if !sock.isClosed() {
		t.Error("socket not closed at stop")
	}
}

func TestRunAccessoriesFeedSilent(t *testing.T) {
	h := newHarness(t)
	h.src.setAccessories(decoded(t, service("lamp", "Lamp", "", "On", false))...)
	sock := h.dial.offer("/accessories")
	h.start()

	waitFor(t, "poll mode", func() bool { return slices.Equal(h.store.feedModes("accessories"), []string{"poll"}) })
	if !sock.isClosed() {
		t.Error("silent socket not closed")
	}
	ev := h.store.events(EventFeed)[0]
	if !strings.Contains(ev.Data["reason"].(string), "no data") {
		t.Errorf("reason = %q", ev.Data["reason"])
	}
	// Polling: a changed value is recorded.
	h.src.setAccessories(decoded(t, service("lamp", "Lamp", "", "On", true))...)
	waitFor(t, "polled change", func() bool { return len(h.store.values("lamp", "On")) == 2 })
}

func TestRunFeedFailureAndRecovery(t *testing.T) {
	h := newHarness(t)
	h.src.setAccessories(decoded(t, service("lamp", "Lamp", "", "On", false))...)
	h.dial.refuse("/accessories", errors.New("dial refused: password=hunter2"))
	h.start()

	waitFor(t, "poll mode", func() bool { return slices.Equal(h.store.feedModes("accessories"), []string{"poll"}) })
	reason := h.store.events(EventFeed)[0].Data["reason"].(string)
	if !strings.Contains(reason, "dial refused") || strings.Contains(reason, "hunter2") {
		t.Errorf("reason = %q", reason)
	}
	polls := h.src.callCount("accessories")
	waitFor(t, "polling", func() bool { return h.src.callCount("accessories") > polls })

	// Back to push.
	sock := h.dial.offer("/accessories")
	waitFor(t, "subscription", func() bool { return len(sock.emitted()) == 1 })
	sock.send(t, "accessories-data", []any{service("lamp", "Lamp", "", "On", false)})
	waitFor(t, "push mode", func() bool { return slices.Equal(h.store.feedModes("accessories"), []string{"poll", "push"}) })

	// The connection drops: poll again at once.
	polls = h.src.callCount("accessories")
	h.src.setAccessories(decoded(t, service("lamp", "Lamp", "", "On", true))...)
	sock.end(errors.New("boom"))
	waitFor(t, "poll again", func() bool {
		return slices.Equal(h.store.feedModes("accessories"), []string{"poll", "push", "poll"})
	})
	evs := h.store.events(EventFeed)
	if r := evs[len(evs)-1].Data["reason"].(string); !strings.Contains(r, "boom") {
		t.Errorf("reason = %q", r)
	}
	waitFor(t, "polled change", func() bool { return len(h.store.values("lamp", "On")) == 2 })
	if h.src.callCount("accessories") <= polls {
		t.Error("no poll after the drop")
	}
}

func TestRunNoDialerPolls(t *testing.T) {
	h := newHarness(t)
	h.cfg.Dial = nil
	h.src.setStatus("ok")
	h.start()
	for _, f := range []string{"accessories", "status", "child-bridges", "log"} {
		waitFor(t, f+" poll mode", func() bool { return slices.Equal(h.store.feedModes(f), []string{"poll"}) })
	}
	h.src.setStatus("down")
	waitFor(t, "polled status", func() bool { return len(h.store.events(EventHomebridgeStatus)) == 2 })
}

func TestRunOnPoll(t *testing.T) {
	h := newHarness(t)
	h.cfg.Dial = nil
	var mu sync.Mutex
	polls := map[string]int{}
	failed := map[string]int{}
	h.cfg.OnPoll = func(feed string, took time.Duration, err error) {
		mu.Lock()
		defer mu.Unlock()
		if took < 0 {
			t.Errorf("%s took %v", feed, took)
		}
		polls[feed]++
		if err != nil {
			failed[feed]++
		}
	}
	h.start() // no status set: its polls fail
	waitFor(t, "every feed polled", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return polls["accessories"] > 0 && polls["status"] > 0 && polls["child-bridges"] > 0 && polls["log"] > 0
	})
	mu.Lock()
	defer mu.Unlock()
	if failed["status"] == 0 || failed["accessories"] != 0 {
		t.Errorf("failed = %v", failed)
	}
}

func TestRunStatusFeed(t *testing.T) {
	h := newHarness(t)
	h.src.setStatus("ok")
	sock := h.dial.offer("/status")
	h.start()

	waitFor(t, "push mode", func() bool { return slices.Equal(h.store.feedModes("status"), []string{"push"}) })
	if !slices.Equal(sock.emitted(), []string{"monitor-server-status"}) {
		t.Errorf("emitted %v", sock.emitted())
	}
	sock.send(t, "homebridge-status", map[string]any{"status": "ok", "port": 51826})
	sock.send(t, "homebridge-status", map[string]any{"status": "down"})
	waitFor(t, "down", func() bool { return len(h.store.events(EventHomebridgeStatus)) == 2 })
	if st := h.store.events(EventHomebridgeStatus)[1].Data["status"]; st != "down" {
		t.Errorf("status = %v", st)
	}
	waitFor(t, "ChangeStatus", func() bool { return h.changes.count(ChangeStatus, "") >= 2 })
}

func TestRunChildBridgeFeed(t *testing.T) {
	h := newHarness(t)
	bridge := func(status string, pid any, stopped bool) map[string]any {
		m := map[string]any{"username": bridgeUser, "status": status, "manuallyStopped": stopped,
			"name": "Hue", "plugin": "homebridge-hue", "paired": true, "port": 51830.0, "identifier": "x"}
		if pid != nil {
			m["pid"] = pid
		}
		return m
	}
	h.src.bridges = []map[string]any{bridge("ok", 100.0, false)}
	sock := h.dial.offer("/child-bridges")
	sock.ack = func(string) ([]json.RawMessage, error) {
		b, _ := json.Marshal([]any{bridge("ok", 100.0, false)})
		return []json.RawMessage{b}, nil
	}
	h.start()

	waitFor(t, "push mode", func() bool { return slices.Equal(h.store.feedModes("child-bridges"), []string{"push"}) })
	if !slices.Equal(sock.emitted(), []string{"monitor-child-bridge-status", "get-homebridge-child-bridge-status"}) {
		t.Errorf("emitted %v", sock.emitted())
	}
	sock.send(t, "child-bridge-status-update", bridge("ok", 100.0, false)) // unchanged
	sock.send(t, "child-bridge-status-update", bridge("ok", 200.0, false)) // new process
	sock.send(t, "child-bridge-status-update", bridge("stopped", nil, true))
	waitFor(t, "bridge events", func() bool { return len(h.store.events(EventChildBridge)) == 3 })
	evs := h.store.events(EventChildBridge)
	if evs[1].Data["pid"] != 200.0 {
		t.Errorf("pid = %v", evs[1].Data["pid"])
	}
	if _, has := evs[2].Data["pid"]; has || evs[2].Data["manuallyStopped"] != true || evs[2].Data["status"] != "stopped" {
		t.Errorf("stopped bridge = %+v", evs[2].Data)
	}
	waitFor(t, "ChangeStatus", func() bool { return h.changes.count(ChangeStatus, "") >= 3 })
}

func TestRunLogFeed(t *testing.T) {
	h := newHarness(t)
	// Already stored by an earlier run.
	old := "[2026-12-04 10:00:00] [Hue] Warning: old"
	h.store.recs = append(h.store.recs, Record{Time: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), Kind: KindLog,
		Data: map[string]any{"level": "warn", "plugin": "Hue", "text": old}})
	sock := h.dial.offer("/log")
	h.start()
	waitFor(t, "push mode", func() bool { return slices.Equal(h.store.feedModes("log"), []string{"push"}) })
	if !slices.Equal(sock.emitted(), []string{"tail-log"}) {
		t.Errorf("emitted %v", sock.emitted())
	}

	// The tail: an older line, the stored one, info, then a new warning.
	sock.send(t, "stdout", "[2026-12-04 09:59:00] [Hue] Warning: older\r\n"+
		old+"\r\n"+
		"[2026-12-04 10:00:05] [Homebridge] Homebridge is running\n\r"+
		"[2026-12-04 10:00:06] [Hue] Warning: new one\r\n")
	waitFor(t, "new warning", func() bool { return len(h.store.logs()) == 2 })

	// Live: a red error split across chunks, with a secret, and a stack line.
	sock.send(t, "stdout", "\x1b[31m[2026-12-04 10:00:20] [Ring] Error: login failed pass")
	sock.send(t, "stdout", "word=hunter2\x1b[0m\r\n    at Object.login (ring.js:1:1)\r\n[2026-12-04 10:00:21] [Ring] all good\r\n")
	waitFor(t, "error lines", func() bool { return len(h.store.logs()) == 4 })

	logs := h.store.logs()
	if logs[1].Data["text"] != "[2026-12-04 10:00:06] [Hue] Warning: new one" || logs[1].Data["level"] != "warn" || logs[1].Data["plugin"] != "Hue" {
		t.Errorf("warning = %+v", logs[1].Data)
	}
	if !logs[1].Time.Equal(time.Date(2026, 12, 4, 10, 0, 6, 0, time.UTC)) {
		t.Errorf("warning time = %v, want the line's time", logs[1].Time)
	}
	if logs[2].Data["text"] != "[2026-12-04 10:00:20] [Ring] Error: login failed password=__REDACTED__" || logs[2].Data["level"] != "error" {
		t.Errorf("error = %+v", logs[2].Data)
	}
	if logs[3].Data["text"] != "at Object.login (ring.js:1:1)" || logs[3].Data["level"] != "error" || logs[3].Data["plugin"] != "Ring" {
		t.Errorf("stack line = %+v", logs[3].Data)
	}
	for _, r := range logs {
		if strings.Contains(r.Data["text"].(string), "\x1b") || strings.Contains(r.Data["text"].(string), "hunter2") {
			t.Errorf("unclean text %q", r.Data["text"])
		}
	}

	// Reconnect: the tail repeats what is stored; nothing new.
	sock2 := h.dial.offer("/log")
	sock.end(errors.New("gone"))
	waitFor(t, "second subscription", func() bool { return len(sock2.emitted()) == 1 })
	sock2.send(t, "stdout", "[2026-12-04 10:00:06] [Hue] Warning: new one\r\n"+
		"\x1b[31m[2026-12-04 10:00:20] [Ring] Error: login failed password=hunter2\x1b[0m\r\n"+
		"    at Object.login (ring.js:1:1)\r\n")
	sock2.send(t, "stdout", "[2026-12-04 10:01:00] [Hue] Warning: later\r\n")
	waitFor(t, "later warning", func() bool { return len(h.store.logs()) == 5 })
	if got := h.store.logs()[4].Data["text"]; got != "[2026-12-04 10:01:00] [Hue] Warning: later" {
		t.Errorf("after reconnect stored %q", got)
	}
}

func TestRunLogPoll(t *testing.T) {
	h := newHarness(t)
	h.dial.refuse("/log", errors.New("no log socket"))
	h.src.setTail("[2026-12-04 10:00:00] [Hue] Warning: one\n[2026-12-04 10:00:01] [Hue] fine\n")
	h.start()

	waitFor(t, "poll mode", func() bool { return slices.Equal(h.store.feedModes("log"), []string{"poll"}) })
	waitFor(t, "first line", func() bool { return len(h.store.logs()) == 1 })
	n := h.src.callCount("log")
	waitFor(t, "more polls", func() bool { return h.src.callCount("log") >= n+3 })
	if got := len(h.store.logs()); got != 1 {
		t.Fatalf("after repeated polls %d lines, want 1", got)
	}
	h.src.setTail("[2026-12-04 10:00:00] [Hue] Warning: one\n[2026-12-04 10:00:01] [Hue] fine\n[2026-12-04 10:00:02] [Hue] Error: two\n")
	waitFor(t, "second line", func() bool { return len(h.store.logs()) == 2 })
	n = h.src.callCount("log")
	waitFor(t, "more polls", func() bool { return h.src.callCount("log") >= n+3 })
	if got := len(h.store.logs()); got != 2 {
		t.Fatalf("after repeated polls %d lines, want 2", got)
	}
}

func TestRunLogChangeRateLimit(t *testing.T) {
	h := newHarness(t)
	sock := h.dial.offer("/log")
	h.start()
	waitFor(t, "push mode", func() bool { return slices.Equal(h.store.feedModes("log"), []string{"push"}) })

	sock.send(t, "stdout", "[2026-12-04 10:00:00] [Hue] Warning: a\n")
	waitFor(t, "first ChangeLog", func() bool { return h.changes.count(ChangeLog, "") == 1 })
	sock.send(t, "stdout", "[2026-12-04 10:00:01] [Hue] Warning: b\n")
	sock.send(t, "stdout", "[2026-12-04 10:00:02] [Hue] Warning: c\n")
	waitFor(t, "lines", func() bool { return len(h.store.logs()) == 3 })
	if n := h.changes.count(ChangeLog, ""); n != 1 {
		t.Fatalf("ChangeLog within the period = %d, want 1", n)
	}
	waitFor(t, "deferred ChangeLog", func() bool { return h.changes.count(ChangeLog, "") == 2 })
	time.Sleep(2 * h.opts.logRate)
	if n := h.changes.count(ChangeLog, ""); n != 2 {
		t.Fatalf("ChangeLog = %d, want 2", n)
	}
}

func TestRunHostSamples(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cpu      string
		wantTemp bool
	}{
		{"with temperature", `{"cpuLoadHistory":[1,2],"currentLoad":12.5,"cpuTemperature":{"main":48.2,"cores":[]}}`, true},
		{"sensor unread", `{"currentLoad":12.5,"cpuTemperature":{"main":-1}}`, false},
		{"no temperature", `{"currentLoad":12.5}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.StoragePath = "/var/lib/homebridge"
			h.cfg.LogPath = "/var/lib/homebridge/homebridge.log"
			h.src.cpu = tc.cpu
			h.src.ram = `{"mem":{"total":4000000000,"available":1500000000,"free":1},"memoryHistory":[]}`
			h.start()
			waitFor(t, "samples", func() bool { return len(h.store.values(HostID, HostLogSize)) >= 2 })
			h.stop()
			want := map[string]float64{
				HostCPULoad: 12.5, HostMemTotal: 4e9, HostMemAvailable: 1.5e9,
				HostDiskFree: 1000, HostDiskTotal: 4000, HostLogSize: 12345,
			}
			if tc.wantTemp {
				want[HostCPUTemp] = 48.2
			}
			for metric, v := range want {
				got := h.store.values(HostID, metric)
				if len(got) == 0 || got[0].Value != v {
					t.Errorf("%s = %v, want %v", metric, got, v)
				}
			}
			if !tc.wantTemp && len(h.store.values(HostID, HostCPUTemp)) > 0 {
				t.Error("cpuTemp recorded without a reading")
			}
		})
	}
}

func TestRunHostSamplesMissing(t *testing.T) {
	h := newHarness(t)
	h.src.cpu = `{"cpuLoadHistory":[]}`
	h.src.ram = `{"mem":null}`
	h.start()
	time.Sleep(5 * h.cfg.Interval)
	h.stop()
	if got := h.store.filter(func(r Record) bool { return r.ID == HostID }); len(got) != 0 {
		t.Errorf("host samples without data: %v", got)
	}
}

func TestRunHourlyAndPrune(t *testing.T) {
	h := newHarness(t)
	h.src.setAccessories(decoded(t, service("lamp", "Lamp", "", "On", true))...)
	h.start()
	waitFor(t, "start snapshot", func() bool { return len(h.store.events(EventSnapshot)) == 1 })
	time.Sleep(3 * h.cfg.Interval)
	if n := len(h.store.events(EventSnapshot)); n != 1 {
		t.Fatalf("snapshots before an hour = %d", n)
	}
	if h.store.pruneCount() != 0 {
		t.Fatal("pruned before midnight")
	}

	h.clock.Advance(time.Hour)
	waitFor(t, "hourly snapshot", func() bool { return len(h.store.events(EventSnapshot)) == 2 })
	if n := len(h.store.values("lamp", "On")); n != 2 {
		t.Errorf("hourly re-record: On recorded %d times, want 2", n)
	}

	h.clock.Advance(14 * time.Hour) // past UTC midnight
	waitFor(t, "prune", func() bool { return h.store.pruneCount() == 1 })
	time.Sleep(3 * h.cfg.Interval)
	if n := h.store.pruneCount(); n != 1 {
		t.Errorf("pruned %d times on one day change", n)
	}
}

func TestRunNoGoroutineLeak(t *testing.T) {
	before := runtime.NumGoroutine()
	h := newHarness(t)
	h.src.setStatus("ok")
	acc := h.dial.offer("/accessories")
	h.dial.offer("/status")
	h.dial.offer("/child-bridges")
	logSock := h.dial.offer("/log")
	h.start()
	waitFor(t, "subscriptions", func() bool { return len(acc.emitted()) == 1 && len(logSock.emitted()) == 1 })
	// Leave a ChangeLog pending.
	logSock.send(t, "stdout", "[2026-12-04 10:00:00] [Hue] Warning: a\n")
	waitFor(t, "first ChangeLog", func() bool { return h.changes.count(ChangeLog, "") == 1 })
	logSock.send(t, "stdout", "[2026-12-04 10:00:01] [Hue] Warning: b\n")
	waitFor(t, "lines", func() bool { return len(h.store.logs()) == 2 })
	h.stop()
	calls := h.changes.count(ChangeLog, "")
	waitFor(t, "goroutines to end", func() bool { return runtime.NumGoroutine() <= before })
	time.Sleep(2 * h.opts.logRate)
	if n := h.changes.count(ChangeLog, ""); n != calls {
		t.Errorf("OnChange called after Run returned")
	}
}

func TestOSHost(t *testing.T) {
	dir := t.TempDir()
	free, total, err := osHost{}.Disk(dir)
	if err != nil || total == 0 || free > total {
		t.Fatalf("Disk = %d, %d, %v", free, total, err)
	}
	path := dir + "/homebridge.log"
	if err := os.WriteFile(path, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := (osHost{}).FileSize(path); err != nil || n != 5 {
		t.Fatalf("FileSize = %d, %v", n, err)
	}
}

func TestSplitAndCut(t *testing.T) {
	if got := splitLines("a\r\nb\n\rc\n"); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("splitLines = %q", got)
	}
	if got := cut("héllo", 2); got != "h" {
		t.Errorf("cut = %q", got)
	}
}
