package watchdog

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/jobs"
	"github.com/swiftj/homebridge-mcp/internal/notify"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

const min = time.Minute

func TestHomebridgeDown(t *testing.T) {
	tests := []struct {
		name       string
		forMinutes int
		recs       []recorder.Record
		evalAt     time.Duration
		want       string // summary, "" for no alert
	}{
		{"not yet", 2, []recorder.Record{hbStatus(t0, "ok"), hbStatus(t0.Add(min), "down")}, 2*min + 59*time.Second, ""},
		{"exactly ForMinutes", 2, []recorder.Record{hbStatus(t0.Add(min), "down")}, 3 * min, "Homebridge has been down for 2 minutes"},
		{"longer", 2, []recorder.Record{hbStatus(t0.Add(min), "down"), hbStatus(t0.Add(2*min), "down")}, 9 * min, "Homebridge has been down for 8 minutes"},
		{"zero ForMinutes", 0, []recorder.Record{hbStatus(t0.Add(min), "down")}, min + time.Second, "Homebridge has been down for less than a minute"},
		{"back up", 2, []recorder.Record{hbStatus(t0.Add(min), "down"), hbStatus(t0.Add(5*min), "ok")}, 9 * min, ""},
		{"pending", 2, []recorder.Record{hbStatus(t0.Add(min), "pending")}, 9 * min, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) { r.ForMinutes = tt.forMinutes })
			h.start()
			h.hist.add(tt.recs...)
			h.at(tt.evalAt)
			got := h.active(notify.RuleHomebridgeDown)
			if tt.want == "" {
				if len(got) != 0 {
					t.Fatalf("alerts %+v, want none", got)
				}
				return
			}
			if len(got) != 1 || got[0].Summary != tt.want || got[0].Subject != "homebridge" || got[0].Severity != notify.SeverityCritical {
				t.Fatalf("alerts %+v, want one with summary %q", got, tt.want)
			}
		})
	}
}

func TestHomebridgeDownStartsAndClears(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleHomebridgeDown, true, nil)
	h.start()
	h.hist.add(hbStatus(t0.Add(min), "down"))
	h.at(2 * min)
	if len(h.w.Active()) != 0 || len(h.sent.take()) != 0 {
		t.Fatal("alert before ForMinutes")
	}
	h.at(3 * min)
	a := h.one(notify.RuleHomebridgeDown)
	if a.ID != fmt.Sprintf("homebridge_down:homebridge:%d", t0.Add(3*min).Unix()) || !a.Started.Equal(t0.Add(3*min)) || a.Cleared != nil {
		t.Fatalf("alert %+v", a)
	}
	if got := events(h.sent.take()); !slices.Equal(got, []string{"started homebridge_down homebridge"}) {
		t.Fatalf("notifications %v", got)
	}
	if a := h.one(notify.RuleHomebridgeDown); len(a.Notified) != 1 || !a.Notified[0].OK || a.Notified[0].Event != EventStarted {
		t.Fatalf("deliveries %+v", a.Notified)
	}
	// Still down: nothing new.
	h.at(10 * min)
	if len(h.sent.take()) != 0 || len(h.w.Alerts(time.Time{})) != 1 {
		t.Fatal("a second alert or notification while still down")
	}
	h.hist.add(hbStatus(t0.Add(11*min), "pending"))
	h.at(12 * min)
	a = h.one(notify.RuleHomebridgeDown)
	if a.Cleared == nil || !a.Cleared.Equal(t0.Add(12*min)) || len(h.w.Active()) != 0 {
		t.Fatalf("not cleared: %+v", a)
	}
	calls := h.sent.take()
	if got := events(calls); !slices.Equal(got, []string{"cleared homebridge_down homebridge"}) {
		t.Fatalf("notifications %v", got)
	}
	if len(h.one(notify.RuleHomebridgeDown).Notified) != 2 {
		t.Fatal("the clear delivery is not recorded")
	}
	// Once per evaluation that changed something: the start (with its
	// delivery) and the clear.
	if n := h.changes.Load(); n != 2 {
		t.Fatalf("OnChange called %d times", n)
	}
}

func TestChildBridgeCrashLoop(t *testing.T) {
	const user = "0E:AA:BB:CC:DD:EE"
	crashes := []recorder.Record{
		bridge(t0, user, 100),
		bridge(t0.Add(1*min), user, 101),
		bridge(t0.Add(2*min), user, 102),
		bridge(t0.Add(3*min), user, 103),
	}
	t.Run("starts and clears", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleChildBridgeCrashLoop, true, nil)
		h.start()
		h.hist.add(crashes[:3]...)
		h.at(2*min + 30*time.Second)
		if len(h.w.Active()) != 0 {
			t.Fatal("alert after 2 crashes")
		}
		h.hist.add(crashes[3])
		h.at(3*min + 30*time.Second)
		got := h.active(notify.RuleChildBridgeCrashLoop)
		if len(got) != 1 || got[0].Subject != user || got[0].Severity != notify.SeverityCritical ||
			got[0].Summary != "Child bridge Hue (homebridge-hue) crashed 3 times in 10 minutes" {
			t.Fatalf("alerts %+v", got)
		}
		h.sent.take()
		h.at(10 * min)
		if len(h.active(notify.RuleChildBridgeCrashLoop)) != 1 {
			t.Fatal("cleared too early")
		}
		// At 11:30 the crash at 1:00 has left the window.
		h.at(11*min + 30*time.Second)
		if len(h.active(notify.RuleChildBridgeCrashLoop)) != 0 {
			t.Fatal("not cleared")
		}
		if got := events(h.sent.take()); !slices.Equal(got, []string{"cleared child_bridge_crash_loop " + user}) {
			t.Fatalf("notifications %v", got)
		}
	})
	t.Run("threshold", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleChildBridgeCrashLoop, true, func(r *notify.Rule) { r.Threshold = 4 })
		h.start()
		h.hist.add(crashes...)
		h.at(4 * min)
		if len(h.w.Active()) != 0 {
			t.Fatal("alert below threshold")
		}
	})
	t.Run("requested restarts", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleChildBridgeCrashLoop, true, nil)
		h.requested = func(string, time.Time) bool { return true }
		h.start()
		h.hist.add(crashes...)
		h.at(4 * min)
		if len(h.w.Active()) != 0 {
			t.Fatal("requested restarts counted as crashes")
		}
	})
}

func TestAccessoryUnresponsive(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleAccessoryUnresponsive, true, nil)
	h.start()
	h.hist.add(unreach(t0, "uid-lamp", "Desk Lamp"), unreach(t0.Add(5*min), "uid-plug", ""))
	h.at(29*min + 59*time.Second)
	if len(h.w.Active()) != 0 {
		t.Fatal("alert before ForMinutes")
	}
	h.hist.add(unreach(t0.Add(10*min), "uid-lamp", "Desk Lamp")) // again: keeps the first time
	h.at(30 * min)
	got := h.active(notify.RuleAccessoryUnresponsive)
	if len(got) != 1 || got[0].Subject != "uid-lamp" || got[0].Severity != notify.SeverityWarning ||
		got[0].Summary != "Accessory Desk Lamp has been unresponsive for 30 minutes" {
		t.Fatalf("alerts %+v", got)
	}
	h.at(36 * min)
	got = h.active(notify.RuleAccessoryUnresponsive)
	if len(got) != 2 || got[0].Subject != "uid-plug" || got[0].Summary != "Accessory uid-plug has been unresponsive for 31 minutes" {
		t.Fatalf("alerts %+v", got)
	}
	h.sent.take()
	h.hist.add(reach(t0.Add(40*min), "uid-lamp"))
	h.at(41 * min)
	got = h.active(notify.RuleAccessoryUnresponsive)
	if len(got) != 1 || got[0].Subject != "uid-plug" {
		t.Fatalf("alerts %+v", got)
	}
	if got := events(h.sent.take()); !slices.Equal(got, []string{"cleared accessory_unresponsive uid-lamp"}) {
		t.Fatalf("notifications %v", got)
	}
}

func TestLowDisk(t *testing.T) {
	const total = 100 * gib
	type sample struct{ free, total float64 }
	tests := []struct {
		name    string
		samples []sample // one per evaluation
		want    []bool   // active after each
	}{
		{"plenty", []sample{{50 * gib, total}}, []bool{false}},
		{"below threshold", []sample{{9.9 * gib, total}}, []bool{true}},
		{"at threshold", []sample{{10 * gib, total}}, []bool{false}},
		{"below 1 GiB", []sample{{0.9 * gib, 2 * gib}}, []bool{true}},
		{"hysteresis", []sample{{5 * gib, total}, {10.5 * gib, total}, {11 * gib, total}}, []bool{true, true, false}},
		{"hysteresis needs 1 GiB", []sample{{0.5 * gib, 2 * gib}, {0.99 * gib, 2 * gib}, {1 * gib, 2 * gib}}, []bool{true, true, false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.rules.set(notify.RuleLowDisk, true, nil)
			h.start()
			for i, s := range tt.samples {
				at := time.Duration(i+1) * min
				h.hist.add(host(t0.Add(at), recorder.HostDiskFree, s.free), host(t0.Add(at), recorder.HostDiskTotal, s.total))
				h.at(at + time.Second)
				got := h.active(notify.RuleLowDisk)
				if (len(got) == 1) != tt.want[i] {
					t.Fatalf("sample %d: alerts %+v, want active %v", i, got, tt.want[i])
				}
			}
		})
	}
	h := newHarness(t)
	h.rules.set(notify.RuleLowDisk, true, nil)
	h.start()
	h.hist.add(host(t0, recorder.HostDiskFree, 5*gib), host(t0, recorder.HostDiskTotal, 64*gib))
	h.at(min)
	if got := h.one(notify.RuleLowDisk); got.Summary != "Disk space is low: 7.8% free (5.0 GiB of 64.0 GiB)" ||
		got.Subject != "disk" || got.Severity != notify.SeverityCritical {
		t.Fatalf("alert %+v", got)
	}
}

func TestHighMemory(t *testing.T) {
	const total = 1000.0
	mem := func(h *harness, at time.Duration, usedPct float64) {
		h.hist.add(host(t0.Add(at), recorder.HostMemTotal, total),
			host(t0.Add(at), recorder.HostMemAvailable, total*(100-usedPct)/100))
	}
	t.Run("ForMinutes edge", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleHighMemory, true, nil)
		h.start()
		mem(h, 0, 50)
		for i := 1; i <= 10; i++ {
			mem(h, time.Duration(i)*min, 95)
		}
		h.at(10*min + time.Second) // above from 1:00 to 10:00: 9 minutes
		if len(h.w.Active()) != 0 {
			t.Fatal("alert after 9 minutes")
		}
		mem(h, 11*min, 92)
		h.at(11*min + time.Second)
		got := h.active(notify.RuleHighMemory)
		if len(got) != 1 || got[0].Subject != "memory" || got[0].Severity != notify.SeverityWarning ||
			got[0].Summary != "Memory use has been above 90% for 10 minutes (92% used)" {
			t.Fatalf("alerts %+v", got)
		}
		mem(h, 12*min, 91)
		h.at(12*min + time.Second)
		if len(h.active(notify.RuleHighMemory)) != 1 {
			t.Fatal("cleared while above")
		}
		mem(h, 13*min, 90) // at the threshold
		h.at(13*min + time.Second)
		if len(h.active(notify.RuleHighMemory)) != 0 {
			t.Fatal("not cleared at the threshold")
		}
	})
	t.Run("two samples needed", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleHighMemory, true, func(r *notify.Rule) { r.ForMinutes = 0 })
		h.start()
		mem(h, min, 99)
		h.at(min + time.Second)
		if len(h.w.Active()) != 0 {
			t.Fatal("alert after one sample")
		}
		mem(h, 2*min, 99)
		h.at(2*min + time.Second)
		if len(h.w.Active()) != 1 {
			t.Fatal("no alert after two samples")
		}
	})
	t.Run("dip resets", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleHighMemory, true, func(r *notify.Rule) { r.ForMinutes = 5 })
		h.start()
		for i := 0; i <= 10; i++ {
			used := 95.0
			if i == 4 {
				used = 80
			}
			mem(h, time.Duration(i)*min, used)
		}
		h.at(9*min + 30*time.Second) // above 5:00 to 9:00
		if len(h.w.Active()) != 0 {
			t.Fatal("the dip did not reset the run")
		}
		h.at(10*min + 30*time.Second)
		if len(h.w.Active()) != 1 {
			t.Fatal("no alert after 5 minutes above")
		}
	})
}

func TestCooldown(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) { r.ForMinutes = 0 })
	h.start()
	h.hist.add(hbStatus(t0, "down"), hbStatus(t0.Add(5*min), "ok"), hbStatus(t0.Add(10*min), "down"), hbStatus(t0.Add(15*min), "ok"))
	h.at(time.Minute)
	h.at(6 * min)
	if got := events(h.sent.take()); len(got) != 2 {
		t.Fatalf("notifications %v", got)
	}
	// Down again 10 minutes after the first start notification: within
	// the 60-minute cooldown.
	h.at(11 * min)
	a := h.active(notify.RuleHomebridgeDown)
	if len(a) != 1 || a[0].Held != heldCooldown {
		t.Fatalf("alerts %+v", a)
	}
	h.at(16 * min)
	if got := h.sent.take(); len(got) != 0 {
		t.Fatalf("notified during the cooldown: %v", events(got))
	}
	// After the cooldown (the first start was sent at 1:00).
	h.hist.add(hbStatus(t0.Add(60*min), "down"))
	h.at(61 * min)
	if got := events(h.sent.take()); !slices.Equal(got, []string{"started homebridge_down homebridge"}) {
		t.Fatalf("notifications %v", got)
	}

	// A cooldown of 0 never holds.
	h2 := newHarness(t)
	h2.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) { r.ForMinutes, r.CooldownMinutes = 0, 0 })
	h2.start()
	h2.hist.add(hbStatus(t0, "down"), hbStatus(t0.Add(5*min), "ok"), hbStatus(t0.Add(10*min), "down"))
	h2.at(min)
	h2.at(6 * min)
	h2.at(11 * min)
	if got := events(h2.sent.take()); len(got) != 3 {
		t.Fatalf("notifications %v", got)
	}
}

func TestQuietHours(t *testing.T) {
	quiet := func(r *notify.Rule) {
		r.ForMinutes = 0
		r.QuietHours = &notify.QuietHours{Start: "12:30", End: "13:00"}
	}
	t.Run("held then sent", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleHomebridgeDown, true, quiet)
		h.start()
		h.hist.add(hbStatus(t0.Add(40*min), "down"))
		h.at(41 * min)
		if a := h.one(notify.RuleHomebridgeDown); a.Held != heldQuiet || len(h.sent.take()) != 0 {
			t.Fatalf("not held: %+v", a)
		}
		h.at(59 * min)
		if len(h.sent.take()) != 0 {
			t.Fatal("sent in quiet hours")
		}
		h.at(60 * min)
		if got := events(h.sent.take()); !slices.Equal(got, []string{"started homebridge_down homebridge"}) {
			t.Fatalf("notifications %v", got)
		}
		if a := h.one(notify.RuleHomebridgeDown); a.Held != "" || len(a.Notified) != 1 {
			t.Fatalf("alert %+v", a)
		}
	})
	t.Run("dropped when cleared", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleHomebridgeDown, true, quiet)
		h.start()
		h.hist.add(hbStatus(t0.Add(40*min), "down"), hbStatus(t0.Add(45*min), "ok"))
		h.at(41 * min)
		h.at(46 * min)
		h.at(61 * min)
		if got := h.sent.take(); len(got) != 0 {
			t.Fatalf("notifications %v", events(got))
		}
		if a := h.one(notify.RuleHomebridgeDown); a.Held != "" || a.Cleared == nil || len(a.Notified) != 0 {
			t.Fatalf("alert %+v", a)
		}
	})
	t.Run("clear held", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleHomebridgeDown, true, quiet)
		h.start()
		h.hist.add(hbStatus(t0.Add(20*min), "down"), hbStatus(t0.Add(45*min), "ok"))
		h.at(21 * min)
		if got := events(h.sent.take()); len(got) != 1 {
			t.Fatalf("notifications %v", got)
		}
		h.at(46 * min)
		if a := h.one(notify.RuleHomebridgeDown); a.Cleared == nil || a.Held != heldQuiet || len(h.sent.take()) != 0 {
			t.Fatalf("clear not held: %+v", a)
		}
		h.at(61 * min)
		if got := events(h.sent.take()); !slices.Equal(got, []string{"cleared homebridge_down homebridge"}) {
			t.Fatalf("notifications %v", got)
		}
	})
	t.Run("location", func(t *testing.T) {
		h := newHarness(t)
		// 12:40 UTC is 13:40 in UTC+1: outside 12:30-13:00 there.
		h.loc = time.FixedZone("UTC+1", 3600)
		h.rules.set(notify.RuleHomebridgeDown, true, quiet)
		h.start()
		h.hist.add(hbStatus(t0.Add(40*min), "down"))
		h.at(41 * min)
		if got := h.sent.take(); len(got) != 1 {
			t.Fatalf("notifications %v", events(got))
		}
	})
}

func TestDisableRule(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) { r.ForMinutes = 0 })
	h.start()
	h.hist.add(hbStatus(t0, "down"))
	h.at(min)
	h.sent.take()
	before := h.changes.Load()
	h.rules.set(notify.RuleHomebridgeDown, false, nil)
	h.at(2 * min)
	a := h.one(notify.RuleHomebridgeDown)
	if a.Cleared == nil || len(h.w.Active()) != 0 {
		t.Fatalf("not cleared: %+v", a)
	}
	if got := h.sent.take(); len(got) != 0 {
		t.Fatalf("notified: %v", events(got))
	}
	if h.changes.Load() != before+1 {
		t.Fatal("OnChange not called")
	}
	// Enabled again: a new alert.
	h.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) { r.ForMinutes, r.CooldownMinutes = 0, 0 })
	h.at(3 * min)
	if len(h.w.Active()) != 1 || len(h.w.Alerts(time.Time{})) != 2 {
		t.Fatal("no new alert after enabling")
	}
}

func TestRestart(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleHomebridgeDown, true, nil)
	h.start()
	h.hist.add(hbStatus(t0, "down"))
	h.at(5 * min)
	first := h.one(notify.RuleHomebridgeDown)
	if len(h.sent.take()) != 1 {
		t.Fatal("not notified")
	}

	fi, err := os.Stat(h.path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	data, _ := os.ReadFile(h.path)
	var st map[string]any
	if err := json.Unmarshal(data, &st); err != nil || st["version"] != float64(1) {
		t.Fatalf("state %s: %v", data, err)
	}

	// Unchanged evaluations do not write.
	mt := fi.ModTime()
	if err := os.Chtimes(h.path, mt.Add(-time.Hour), mt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.at(6 * min)
	if fi2, _ := os.Stat(h.path); !fi2.ModTime().Equal(mt.Add(-time.Hour)) {
		t.Fatal("state written without a change")
	}

	// Restart: still down.
	h.clock.set(t0.Add(10 * min))
	h.start()
	if got := h.w.Active(); len(got) != 1 || got[0].ID != first.ID {
		t.Fatalf("after restart %+v", got)
	}
	h.at(10 * min)
	if got := h.w.Active(); len(got) != 1 || got[0].ID != first.ID {
		t.Fatalf("after restart and evaluation %+v", got)
	}
	if got := h.sent.take(); len(got) != 0 {
		t.Fatalf("re-notified: %v", events(got))
	}
	// Clears normally, with a clear notification.
	h.hist.add(hbStatus(t0.Add(11*min), "ok"))
	h.at(12 * min)
	if got := events(h.sent.take()); !slices.Equal(got, []string{"cleared homebridge_down homebridge"}) {
		t.Fatalf("notifications %v", got)
	}

	// The cooldown survives a restart too.
	h.start()
	h.hist.add(hbStatus(t0.Add(13*min), "down"))
	h.at(20 * min)
	if a := h.active(notify.RuleHomebridgeDown); len(a) != 1 || a[0].Held != heldCooldown {
		t.Fatalf("alerts %+v", a)
	}
}

func TestStateFile(t *testing.T) {
	h := newHarness(t)
	if err := os.MkdirAll(h.path[:strings.LastIndex(h.path, "/")], 0o700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{`, `{"version": 2}`, `{"version": 1, "alerts": [{"id": ""}]}`} {
		if err := os.WriteFile(h.path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(h.config()); err == nil {
			t.Errorf("New accepted %s", bad)
		}
	}
	if _, err := New(Config{History: h.hist, Rules: h.rules.get}); err == nil {
		t.Error("New without StatePath")
	}
}

func TestPrune(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) { r.ForMinutes = 0 })
	h.start()
	h.hist.add(hbStatus(t0, "down"), hbStatus(t0.Add(5*min), "ok"))
	h.at(min)
	h.at(6 * min)
	if len(h.w.Alerts(time.Time{})) != 1 {
		t.Fatal("no alert")
	}
	if len(h.w.Alerts(t0.Add(7*min))) != 0 {
		t.Fatal("Alerts(since) returned an alert cleared before since")
	}
	h.at(6*min + 7*24*time.Hour)
	if len(h.w.Alerts(time.Time{})) != 1 {
		t.Fatal("dropped at exactly 7 days")
	}
	h.at(7*min + 7*24*time.Hour)
	if len(h.w.Alerts(time.Time{})) != 0 {
		t.Fatal("not dropped after 7 days")
	}
	data, _ := os.ReadFile(h.path)
	if strings.Contains(string(data), "homebridge_down:") {
		t.Fatalf("dropped alert still in the state file: %s", data)
	}
}

func TestUpgradeFailed(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleUpgradeFailed, true, nil)
	h.jobs.add(job("old", jobs.KindPluginUpdate, jobs.StatusFailed, "homebridge-hue", t0.Add(-time.Hour)))
	h.start()
	h.at(min)
	if len(h.w.Alerts(time.Time{})) != 0 {
		t.Fatal("a job that finished before the first run was alerted")
	}
	h.jobs.add(job("j1", jobs.KindPluginUpdate, jobs.StatusFailed, "homebridge-hue", t0.Add(2*min)))
	h.jobs.add(job("j2", jobs.KindNodeUpgrade, jobs.StatusRolledBack, "", t0.Add(3*min)))
	h.jobs.add(job("j3", jobs.KindPluginInstall, jobs.StatusSucceeded, "x", t0.Add(3*min)))
	h.at(4 * min)
	all := h.w.Alerts(time.Time{})
	if len(all) != 2 || len(h.w.Active()) != 0 {
		t.Fatalf("alerts %+v", all)
	}
	j2, j1 := all[0], all[1]
	if j1.Subject != "j1" || j1.Severity != notify.SeverityCritical || j1.Summary != "Plugin update of homebridge-hue failed" ||
		!j1.Started.Equal(t0.Add(2*min)) || j1.Cleared == nil || !j1.Cleared.Equal(j1.Started) || j1.Details["error"] != "it broke" {
		t.Fatalf("j1 alert %+v", j1)
	}
	if j2.Subject != "j2" || j2.Severity != notify.SeverityWarning || j2.Summary != "Node.js upgrade failed and was rolled back" {
		t.Fatalf("j2 alert %+v", j2)
	}
	got := events(h.sent.take())
	slices.Sort(got)
	if !slices.Equal(got, []string{"started upgrade_failed j1", "started upgrade_failed j2"}) {
		t.Fatalf("notifications %v", got)
	}
	h.at(5 * min)
	h.start()
	h.at(6 * min)
	if got := h.sent.take(); len(got) != 0 || len(h.w.Alerts(time.Time{})) != 2 {
		t.Fatalf("alerted again: %v", events(got))
	}

	// Disabled: the job is looked at but not alerted, now or later.
	h.rules.set(notify.RuleUpgradeFailed, false, nil)
	h.jobs.add(job("j4", jobs.KindRebuild, jobs.StatusFailed, "", t0.Add(7*min)))
	h.at(8 * min)
	h.rules.set(notify.RuleUpgradeFailed, true, nil)
	h.at(9 * min)
	if len(h.w.Alerts(time.Time{})) != 2 {
		t.Fatal("a job finished while the rule was disabled was alerted")
	}
}

func TestUpgradeFailedQuietHours(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleUpgradeFailed, true, func(r *notify.Rule) {
		r.QuietHours = &notify.QuietHours{Start: "12:00", End: "12:30"}
	})
	h.start()
	h.jobs.add(job("j1", jobs.KindPluginUpdate, jobs.StatusFailed, "homebridge-hue", t0.Add(2*min)))
	h.at(3 * min)
	if a := h.one(notify.RuleUpgradeFailed); a.Held != heldQuiet || len(h.sent.take()) != 0 {
		t.Fatalf("alert %+v", a)
	}
	h.at(30 * min)
	if got := events(h.sent.take()); !slices.Equal(got, []string{"started upgrade_failed j1"}) {
		t.Fatalf("notifications %v", got)
	}
	h.at(31 * min)
	if got := h.sent.take(); len(got) != 0 {
		t.Fatalf("notified twice: %v", events(got))
	}
}

func TestNewError(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleNewError, true, func(r *notify.Rule) { r.CooldownMinutes = 0 })
	h.hist.add(
		logLine(t0.Add(-3*24*time.Hour), "error", "Hue", "bridge 1 timed out"),
		logLine(t0.Add(-8*24*time.Hour), "error", "Hue", "old problem 1"),
		logLine(t0.Add(-time.Hour), "error", "Hue", "seen before the first run 1"),
	)
	h.start()
	h.at(min)
	if len(h.w.Alerts(time.Time{})) != 0 {
		t.Fatal("history before the first run was alerted")
	}
	h.hist.add(
		logLine(t0.Add(2*min), "error", "Hue", "bridge 2 timed out"),            // known
		logLine(t0.Add(2*min), "warn", "Hue", "a warning 1"),                    // not an error
		logLine(t0.Add(3*min), "error", "Hue", "old problem 2"),                 // last seen 8 days ago
		logLine(t0.Add(3*min), "error", "", "Unhandled rejection 7"),            // new
		logLine(t0.Add(4*min), "error", "", "Unhandled rejection 8"),            // same signature, same evaluation
		logLine(t0.Add(4*min), "error", "Hue", "seen before the first run 2"),   // known
		logLine(t0.Add(4*min), "error", "Nest", "a different plugin's error 3"), // new
	)
	h.at(5 * min)
	all := h.w.Alerts(time.Time{})
	var subjects []string
	for _, a := range all {
		subjects = append(subjects, a.Subject)
		if a.Cleared == nil || a.Severity != notify.SeverityWarning {
			t.Errorf("alert %+v", a)
		}
	}
	slices.Sort(subjects)
	want := []string{"Unhandled rejection <n>", "[Hue] old problem <n>", "[Nest] a different plugin's error <n>"}
	if !slices.Equal(subjects, want) {
		t.Fatalf("subjects %q, want %q", subjects, want)
	}
	for _, a := range all {
		if a.Subject == "[Hue] old problem <n>" &&
			(a.Summary != "New error in the Homebridge log: [Hue] old problem <n>" || a.Details["example"] != "old problem 2" ||
				!a.Started.Equal(t0.Add(3*min))) {
			t.Fatalf("alert %+v", a)
		}
	}
	if got := h.sent.take(); len(got) != 3 {
		t.Fatalf("notifications %v", events(got))
	}
	// Next time they are known.
	h.hist.add(logLine(t0.Add(6*min), "error", "", "Unhandled rejection 9"))
	h.at(7 * min)
	if len(h.w.Alerts(time.Time{})) != 3 {
		t.Fatal("a known signature was alerted")
	}
}

func TestNewErrorCap(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleNewError, true, func(r *notify.Rule) { r.CooldownMinutes = 0 })
	h.start()
	for i := range 13 {
		h.hist.add(logLine(t0.Add(time.Duration(i)*time.Second), "error", "", "problem "+strings.Repeat("x", i+1)))
	}
	h.at(min)
	all := h.w.Alerts(time.Time{})
	if len(all) != maxNewErrors {
		t.Fatalf("%d alerts", len(all))
	}
	// Newest first: the last of the ten is the one started last.
	if all[0].Details["more"] != 3 || all[0].Subject != "problem xxxxxxxxxx" {
		t.Fatalf("last alert %+v", all[0])
	}
	for _, a := range all[1:] {
		if _, ok := a.Details["more"]; ok {
			t.Fatalf("more on %+v", a)
		}
	}
	if got := h.sent.take(); len(got) != maxNewErrors {
		t.Fatalf("%d notifications", len(got))
	}
}

func TestIncrementalScan(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleNewError, true, func(r *notify.Rule) { r.CooldownMinutes = 0 })
	h.start()
	// A line at exactly the time of the first evaluation is read by the
	// second, once.
	h.hist.add(logLine(t0.Add(min), "error", "", "boundary"))
	h.at(min)
	if len(h.w.Alerts(time.Time{})) != 0 {
		t.Fatal("a line at now was read")
	}
	h.at(2 * min)
	h.at(3 * min)
	if n := len(h.w.Alerts(time.Time{})); n != 1 {
		t.Fatalf("%d alerts", n)
	}
	h.hist.mu.Lock()
	scans := slices.Clone(h.hist.scans)
	h.hist.mu.Unlock()
	want := [][2]time.Time{
		{t0.Add(min - 7*24*time.Hour), t0.Add(min)},
		{t0.Add(min), t0.Add(2 * min)},
		{t0.Add(2 * min), t0.Add(3 * min)},
	}
	if !slices.Equal(scans, want) {
		t.Fatalf("scans %v, want %v", scans, want)
	}

	// A failed scan is read again.
	h.hist.setErr(errScan)
	h.hist.add(logLine(t0.Add(3*min+time.Second), "error", "", "after the failure"))
	h.at(4 * min)
	h.hist.setErr(nil)
	h.at(5 * min)
	if n := len(h.w.Alerts(time.Time{})); n != 2 {
		t.Fatalf("%d alerts after a failed scan", n)
	}
	h.at(6 * min)
	if n := len(h.w.Alerts(time.Time{})); n != 2 {
		t.Fatalf("%d alerts", n)
	}
}

func TestFirstReadLooksBack24Hours(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleHomebridgeDown, true, nil)
	h.rules.set(notify.RuleAccessoryUnresponsive, true, nil)
	h.hist.add(hbStatus(t0.Add(-25*time.Hour), "down"), unreach(t0.Add(-2*time.Hour), "uid", "Lamp"))
	h.start()
	h.at(0)
	got := h.w.Active()
	if len(got) != 1 || got[0].Rule != notify.RuleAccessoryUnresponsive || got[0].Summary != "Accessory Lamp has been unresponsive for 2 hours" {
		t.Fatalf("alerts %+v", got)
	}
}

func TestNotifyFailures(t *testing.T) {
	t.Run("panic", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) { r.ForMinutes = 0 })
		h.sent.reply = func(Alert, string) []Delivery { panic("boom") }
		h.start()
		h.hist.add(hbStatus(t0, "down"), hbStatus(t0.Add(5*min), "ok"))
		h.at(min)
		h.at(2 * min)
		h.at(6 * min)
		if got := events(h.sent.take()); !slices.Equal(got, []string{"started homebridge_down homebridge"}) {
			t.Fatalf("calls %v", got)
		}
		if a := h.one(notify.RuleHomebridgeDown); len(a.Notified) != 0 || a.Cleared == nil {
			t.Fatalf("alert %+v", a)
		}
	})
	t.Run("failed delivery", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) { r.ForMinutes = 0 })
		h.sent.reply = func(_ Alert, ev string) []Delivery {
			return []Delivery{{Channel: "webhook", Event: ev, Time: t0, OK: false, Error: "HTTP 500"}}
		}
		h.start()
		h.hist.add(hbStatus(t0, "down"), hbStatus(t0.Add(5*min), "ok"), hbStatus(t0.Add(10*min), "down"))
		h.at(min)
		h.at(6 * min)
		h.at(11 * min)
		// No clear (the start reached no channel), and no cooldown.
		if got := events(h.sent.take()); !slices.Equal(got, []string{"started homebridge_down homebridge", "started homebridge_down homebridge"}) {
			t.Fatalf("calls %v", got)
		}
		if a := h.w.Alerts(time.Time{}); len(a) != 2 || len(a[1].Notified) != 1 || a[1].Notified[0].Error != "HTTP 500" {
			t.Fatalf("alerts %+v", a)
		}
	})
	t.Run("no notifier", func(t *testing.T) {
		h := newHarness(t)
		h.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) { r.ForMinutes = 0 })
		cfg := h.config()
		cfg.Notify = nil
		w, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		h.w = w
		h.hist.add(hbStatus(t0, "down"))
		h.at(min)
		if len(w.Active()) != 1 {
			t.Fatal("no alert without a notifier")
		}
	})
}

func TestMessage(t *testing.T) {
	cleared := t0.Add(95 * min)
	a := Alert{ID: "x", Rule: notify.RuleLowDisk, Subject: "disk", Summary: "Disk space is low: 5% free (1.0 GiB of 20.0 GiB)",
		Severity: notify.SeverityCritical, Started: t0, Cleared: &cleared}
	m := Message(a, EventStarted)
	want := notify.Message{
		Title:    "Homebridge alert: Disk space is low: 5% free (1.0 GiB of 20.0 GiB)",
		Body:     "Disk space is low: 5% free (1.0 GiB of 20.0 GiB)\nStarted: 2026-12-04 12:00 UTC\nRule: low_disk\nSubject: disk",
		Severity: notify.SeverityCritical,
		Time:     t0,
		Tags:     []string{"homebridge", "rule:low_disk"},
	}
	if m.Title != want.Title || m.Body != want.Body || m.Severity != want.Severity || !m.Time.Equal(want.Time) || !slices.Equal(m.Tags, want.Tags) {
		t.Fatalf("started message %+v", m)
	}
	m = Message(a, EventCleared)
	if m.Title != "Resolved: Disk space is low: 5% free (1.0 GiB of 20.0 GiB)" || m.Severity != notify.SeverityResolved || !m.Time.Equal(cleared) ||
		m.Body != "Disk space is low: 5% free (1.0 GiB of 20.0 GiB)\nStarted: 2026-12-04 12:00 UTC\nCleared: 2026-12-04 13:35 UTC (after 95 minutes)\nRule: low_disk\nSubject: disk" {
		t.Fatalf("cleared message %+v", m)
	}
}

func TestMinutes(t *testing.T) {
	for d, want := range map[time.Duration]string{
		20 * time.Second:       "less than a minute",
		40 * time.Second:       "1 minute",
		2*min + 29*time.Second: "2 minutes",
		119 * min:              "119 minutes",
		120 * min:              "2 hours",
		121 * min:              "2 hours 1 minute",
		185 * min:              "3 hours 5 minutes",
	} {
		if got := minutes(d); got != want {
			t.Errorf("minutes(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestRun(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) { r.ForMinutes = 0 })
	h.hist.add(hbStatus(t0.Add(-time.Minute), "down"))
	cfg := h.config()
	cfg.Interval = time.Millisecond
	w, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- w.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(w.Active()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(w.Active()) != 1 {
		t.Fatal("Run did not evaluate")
	}
}

func TestConcurrentUse(t *testing.T) {
	h := newHarness(t)
	for _, name := range notify.RuleNames {
		h.rules.set(name, true, nil)
	}
	h.start()
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				at := t0.Add(time.Duration(g*50+i) * time.Second)
				h.hist.add(hbStatus(at, []string{"down", "ok"}[i%2]), logLine(at, "error", "", fmt.Sprintf("e%c", 'a'+i)),
					host(at, recorder.HostDiskFree, 1), host(at, recorder.HostDiskTotal, 100))
				h.clock.set(at)
				h.w.Evaluate(context.Background())
				_ = h.w.Active()
				for _, a := range h.w.Alerts(time.Time{}) {
					_ = Message(a, EventCleared)
				}
			}
		}()
	}
	wg.Wait()
	// The rules toggled concurrently too.
	h.rules.set(notify.RuleLowDisk, false, nil)
	h.at(time.Hour)
	for _, a := range h.w.Active() {
		if a.Rule == notify.RuleLowDisk {
			t.Fatal("low_disk still active after disabling")
		}
	}
}

func TestEvaluateCancelled(t *testing.T) {
	h := newHarness(t)
	h.start()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.w.Evaluate(ctx)
	h.hist.mu.Lock()
	defer h.hist.mu.Unlock()
	if len(h.hist.scans) != 0 {
		t.Fatal("evaluated with a cancelled context")
	}
}

func TestPruneJobs(t *testing.T) {
	h := newHarness(t)
	w := h.start()
	w.mu.Lock()
	w.jobsSeen["ancient"] = t0.Add(-9 * 24 * time.Hour)
	for i := range maxJobs + 5 {
		w.jobsSeen[fmt.Sprintf("j%04d", i)] = t0.Add(time.Duration(i) * time.Second)
	}
	changed := w.pruneLocked(t0.Add(time.Hour))
	n, since := len(w.jobsSeen), w.jobsSince
	_, ancient := w.jobsSeen["ancient"]
	_, oldest := w.jobsSeen["j0004"]
	_, kept := w.jobsSeen["j0005"]
	w.mu.Unlock()
	if !changed || n != maxJobs || ancient || oldest || !kept {
		t.Fatalf("changed %v, %d ids, ancient %v, j0004 %v, j0005 %v", changed, n, ancient, oldest, kept)
	}
	if want := t0.Add(4*time.Second + time.Nanosecond); !since.Equal(want) {
		t.Fatalf("jobsSince %v, want %v", since, want)
	}
	// A forgotten job is not alerted again.
	h.rules.set(notify.RuleUpgradeFailed, true, nil)
	h.jobs.add(job("j0002", jobs.KindPluginUpdate, jobs.StatusFailed, "x", t0.Add(2*time.Second)))
	h.at(2 * time.Hour)
	if len(w.Alerts(time.Time{})) != 0 {
		t.Fatal("a forgotten job was alerted")
	}
}

func TestDisableDropsHeld(t *testing.T) {
	h := newHarness(t)
	h.rules.set(notify.RuleHomebridgeDown, true, func(r *notify.Rule) {
		r.ForMinutes = 0
		r.QuietHours = &notify.QuietHours{Start: "12:30", End: "13:00"}
	})
	h.start()
	h.hist.add(hbStatus(t0.Add(10*min), "down"), hbStatus(t0.Add(35*min), "ok"))
	h.at(11 * min)
	h.at(36 * min) // the clear is held
	h.rules.set(notify.RuleHomebridgeDown, false, nil)
	h.at(37 * min)
	h.rules.set(notify.RuleHomebridgeDown, true, nil)
	h.at(61 * min)
	if got := events(h.sent.take()); !slices.Equal(got, []string{"started homebridge_down homebridge"}) {
		t.Fatalf("notifications %v", got)
	}
}

func TestCut(t *testing.T) {
	if got := cut("héllo", 2); got != "h…" {
		t.Fatalf("cut = %q", got)
	}
	if got := cut("hello", 5); got != "hello" {
		t.Fatalf("cut = %q", got)
	}
}
