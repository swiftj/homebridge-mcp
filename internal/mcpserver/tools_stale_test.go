package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

func staleHomebridge() *fakeHomebridge {
	return &fakeHomebridge{
		plugins: []map[string]any{{"name": "homebridge-hue"}, {"name": "@scope/homebridge-ring"}},
		config: json.RawMessage(`{"bridge":{"name":"HB"},"platforms":[
			{"platform":"Hue"},{"platform":"@scope/homebridge-ring.Ring"}]}`),
		cached: []map[string]any{
			{"UUID": "u-lamp", "displayName": "Lamp", "plugin": "homebridge-hue", "platform": "Hue", "$cacheFile": "cachedAccessories"},
			{"UUID": "u-door", "displayName": "Front Door", "plugin": "@scope/homebridge-ring", "platform": "Ring", "$cacheFile": "cachedAccessories.0E1122334455"},
			{"UUID": "u-old", "displayName": "Old Plug", "plugin": "homebridge-gone", "platform": "Gone", "$cacheFile": "cachedAccessories"},
			{"UUID": "u-nest", "displayName": "Thermostat", "plugin": "homebridge-hue", "platform": "Nest", "$cacheFile": "cachedAccessories"},
		},
	}
}

func TestFindStaleCachedAccessories(t *testing.T) {
	hb := staleHomebridge()
	cs := connect(t, hb)
	wantReadOnly(t, toolByName(t, cs, "find_stale_cached_accessories"), true)
	var out findStaleOutput
	structured(t, call(t, cs, "find_stale_cached_accessories", nil), &out)
	if out.Checked != 4 || len(out.Stale) != 2 || !strings.Contains(out.Note, "recorder") {
		t.Fatalf("out = %+v", out)
	}
	if a := out.Stale[0]; a.UUID != "u-old" || len(a.Reasons) != 1 || a.Reasons[0].Kind != staleNoPlugin {
		t.Errorf("stale[0] = %+v", a)
	}
	if a := out.Stale[1]; a.UUID != "u-nest" || a.Reasons[0].Kind != staleNoPlatform || !strings.Contains(a.Reasons[0].Detail, "Nest") {
		t.Errorf("stale[1] = %+v", a)
	}
}

func TestRemoveStaleCachedAccessories(t *testing.T) {
	hb := staleHomebridge()
	history := &memoryChanges{}
	o := connectOps(t, hb, history, "accept")

	var dry removeStaleOutput
	structured(t, call(t, o.cs, "remove_stale_cached_accessories", map[string]any{"dryRun": true}), &dry)
	if !dry.DryRun || len(dry.WouldRemove) != 2 || len(hb.writeOps()) != 0 || len(o.asked) != 0 {
		t.Fatalf("dry = %+v", dry)
	}

	wantError(t, call(t, o.cs, "remove_stale_cached_accessories", map[string]any{"uuids": []string{"u-old", "u-lamp"}}),
		"Error removing stale cached accessories: not stale (or not cached): u-lamp; find_stale_cached_accessories lists the stale ones")
	if len(hb.writeOps()) != 0 {
		t.Fatal("removed despite a non-stale uuid")
	}

	var out removeStaleOutput
	structured(t, call(t, o.cs, "remove_stale_cached_accessories", map[string]any{"uuids": []string{"U-OLD"}}), &out)
	if len(out.Removed) != 1 || out.Removed[0].UUID != "u-old" || out.ChangeID == "" {
		t.Fatalf("out = %+v", out)
	}
	if len(o.asked) != 1 || !strings.Contains(o.asked[0], `Remove 1 stale cached accessories: "Old Plug"`) {
		t.Errorf("asked = %q", o.asked)
	}
	ops := hb.writeOps()
	if len(ops) != 1 || ops[0].Method != "RemoveCachedAccessory" || ops[0].Args[0] != "u-old" || ops[0].Args[1] != "" {
		t.Errorf("ops = %+v", ops)
	}
	e := onlyEntry(t, history)
	if e.Kind != changes.KindCache || e.Tool != "remove_stale_cached_accessories" || e.Undoable {
		t.Errorf("entry = %+v", e)
	}

	// Declined: nothing removed.
	hb2 := staleHomebridge()
	o2 := connectOps(t, hb2, &memoryChanges{}, "decline")
	res := call(t, o2.cs, "remove_stale_cached_accessories", nil)
	if res.IsError || !strings.HasPrefix(text(res), "Not run:") || len(hb2.writeOps()) != 0 {
		t.Errorf("declined: %q, ops %+v", text(res), hb2.writeOps())
	}
}

// memoryScanner is an in-memory recorder history.
type memoryScanner []recorder.Record

func (m memoryScanner) Scan(from, to time.Time, fn func(recorder.Record) bool) error {
	for _, r := range m {
		if !r.Time.Before(from) && r.Time.Before(to) && !fn(r) {
			return nil
		}
	}
	return nil
}

func snapshot(at time.Time, names ...string) recorder.Record {
	list := make([]any, 0, len(names))
	for _, n := range names {
		list = append(list, map[string]any{"uniqueId": "id-" + n, "serviceName": n, "name": n, "type": "Lightbulb", "bridge": ""})
	}
	return recorder.Record{Time: at, Kind: recorder.KindEvent, Event: recorder.EventSnapshot, Data: map[string]any{"accessories": list}}
}

func TestStaleAgeTest(t *testing.T) {
	now := time.Now().UTC()
	day := 24 * time.Hour
	hb := staleHomebridge()
	hb.accessories = []hbui.Accessory{{UniqueID: "id-lamp", ServiceName: "Lamp"}}
	hist := memoryScanner{
		snapshot(now.Add(-6*day), "Lamp", "Front Door", "Thermostat"),
		snapshot(now.Add(-1*day), "Lamp", "Thermostat"),
	}
	opts := Options{Principal: auth.Principal{Name: "t", Scope: auth.ScopeRead}, History: hist, HistoryDays: 7}
	cs := connectPolicy(t, New("test", hb, opts), nil)

	var out findStaleOutput
	structured(t, call(t, cs, "find_stale_cached_accessories", map[string]any{"olderThanDays": 3}), &out)
	if out.Note != "" {
		t.Fatalf("note = %q", out.Note)
	}
	byUUID := map[string]staleAccessory{}
	for _, a := range out.Stale {
		byUUID[a.UUID] = a
	}
	// Front Door: last seen 6 days ago; Old Plug: never seen; Thermostat
	// seen yesterday (stale only for its platform); Lamp is live.
	if a := byUUID["u-door"]; len(a.Reasons) != 1 || a.Reasons[0].Kind != staleAbsent || !strings.Contains(a.Reasons[0].Detail, "since") {
		t.Errorf("door = %+v", a)
	}
	if a := byUUID["u-old"]; len(a.Reasons) != 2 || a.Reasons[1].Kind != staleAbsent {
		t.Errorf("old = %+v", a)
	}
	if a := byUUID["u-nest"]; len(a.Reasons) != 1 || a.Reasons[0].Kind != staleNoPlatform {
		t.Errorf("nest = %+v", a)
	}
	if _, ok := byUUID["u-lamp"]; ok {
		t.Error("live lamp reported stale")
	}

	// History that does not reach back far enough skips the age test.
	structured(t, call(t, cs, "find_stale_cached_accessories", map[string]any{"olderThanDays": 7}), &out)
	if !strings.Contains(out.Note, "does not reach back") {
		t.Errorf("note = %q", out.Note)
	}
	structured(t, call(t, cs, "find_stale_cached_accessories", map[string]any{"olderThanDays": 30}), &out)
	if !strings.Contains(out.Note, "keeps 7 days") {
		t.Errorf("note = %q", out.Note)
	}
	// No live accessories: skipped.
	hb.accErr = &hbui.APIError{Status: 404}
	structured(t, call(t, cs, "find_stale_cached_accessories", map[string]any{"olderThanDays": 3}), &out)
	if !strings.Contains(out.Note, "insecure mode") {
		t.Errorf("note = %q", out.Note)
	}
}
