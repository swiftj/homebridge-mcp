package mcpserver

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

var historyTools = []string{"find_unresponsive_accessories", "get_accessory_history", "get_child_bridge_health", "get_host_health"}

func connectHistory(t *testing.T, hb Homebridge, hist memoryScanner, history ChangeLog) *mcp.ClientSession {
	t.Helper()
	slices.SortStableFunc(hist, func(a, b recorder.Record) int { return a.Time.Compare(b.Time) })
	opts := Options{Principal: auth.Principal{Name: "t", Scope: auth.ScopeRead}, History: hist, HistoryDays: 7, Changes: history}
	return connectPolicy(t, New("test", hb, opts), nil)
}

func value(at time.Time, id, typ string, v any) recorder.Record {
	return recorder.Record{Time: at, Kind: recorder.KindValue, ID: id, Type: typ, Value: v}
}

func event(at time.Time, name, id string, data map[string]any) recorder.Record {
	return recorder.Record{Time: at, Kind: recorder.KindEvent, Event: name, ID: id, Data: data}
}

func TestHistoryToolsOnlyWithRecorder(t *testing.T) {
	without := toolNames(t, connect(t, &fakeHomebridge{}))
	for _, name := range historyTools {
		if slices.Contains(without, name) {
			t.Errorf("%s registered without the recorder", name)
		}
	}
	cs := connectHistory(t, &fakeHomebridge{}, nil, nil)
	for _, name := range historyTools {
		wantReadOnly(t, toolByName(t, cs, name), true)
	}
}

func TestAccessoryHistory(t *testing.T) {
	now := time.Now().UTC()
	hb := &fakeHomebridge{accessories: []hbui.Accessory{{UniqueID: "acc1", ServiceName: "Hall", ServiceCharacteristics: []hbui.CharacteristicInfo{
		{Type: "CurrentTemperature", Value: 22.0, Description: "Current Temperature", Unit: "celsius"},
	}}}}
	hist := memoryScanner{
		event(now.Add(-3*time.Hour), recorder.EventRecorderStart, "", nil),
		value(now.Add(-2*time.Hour), "acc1", "CurrentTemperature", 20.0),
		value(now.Add(-1*time.Hour), "acc1", "CurrentTemperature", 22.004),
		value(now.Add(-1*time.Hour), "other", "CurrentTemperature", 99.0),
	}
	cs := connectHistory(t, hb, hist, nil)

	var out historyOutput
	structured(t, call(t, cs, "get_accessory_history", map[string]any{"uniqueId": "acc1", "hours": 6}), &out)
	if out.Hours != 6 || len(out.Series) != 1 || out.Note != "" || out.Coverage == nil || *out.Coverage != 0.5 {
		t.Fatalf("out = %+v", out)
	}
	s := out.Series[0]
	if s.Type != "CurrentTemperature" || s.Description != "Current Temperature" || s.Unit != "celsius" || s.Count != 2 ||
		s.Min.Value != 20 || s.Max.Value != 22 || s.Last.Value != 22 || !strings.HasSuffix(s.Last.At, "Z") || len(s.Last.At) != 17 {
		t.Errorf("series = %+v", s)
	}
	if s.Avg != 21 {
		t.Errorf("avg = %v, want 21 (an hour each at 20 and 22)", s.Avg)
	}

	structured(t, call(t, cs, "get_accessory_history", map[string]any{"uniqueId": "nope", "hours": 1000}), &out)
	if len(out.Series) != 0 || out.Hours != 168 || !strings.Contains(out.Note, "capped") || !strings.Contains(out.Note, "no values") {
		t.Errorf("empty = %+v", out)
	}

	hist = append(hist, value(now.Add(-time.Hour), recorder.HostID, recorder.HostDiskFree, 5e9))
	cs = connectHistory(t, hb, hist, nil)
	structured(t, call(t, cs, "get_accessory_history", map[string]any{"uniqueId": "@host"}), &out)
	if len(out.Series) != 1 || out.Series[0].Unit != "bytes" {
		t.Errorf("host = %+v", out)
	}
}

func TestFindUnresponsiveAccessories(t *testing.T) {
	now := time.Now().UTC()
	instance := func(name, username string) map[string]any {
		return map[string]any{"instance": map[string]any{"name": name, "username": username}}
	}
	hb := &fakeHomebridge{
		childBridges: []map[string]any{{"username": "0E:11:22:33:44:55", "name": "Hue", "plugin": "homebridge-hue", "status": "ok"}},
		accessories: []hbui.Accessory{
			{UniqueID: "a1", ServiceName: "Porch Light", Type: "Lightbulb", Raw: instance("Hue", "0E:11:22:33:44:55"),
				ServiceCharacteristics: []hbui.CharacteristicInfo{{Type: "On", Value: nil}}},
			{UniqueID: "a2", ServiceName: "Garage Sensor", Type: "ContactSensor", Raw: instance("Homebridge", "0E:AA:BB:CC:DD:EE"),
				ServiceCharacteristics: []hbui.CharacteristicInfo{{Type: "ContactSensorState", Value: 0.0}}},
			{UniqueID: "a3", ServiceName: "Kitchen", Type: "Lightbulb", Raw: instance("Homebridge", "0E:AA:BB:CC:DD:EE"),
				ServiceCharacteristics: []hbui.CharacteristicInfo{{Type: "On", Value: true}}},
		},
	}
	hist := memoryScanner{
		event(now.Add(-5*time.Hour), recorder.EventRecorderStart, "", nil),
		{Time: now.Add(-time.Hour), Kind: recorder.KindLog, Data: map[string]any{"level": "error", "plugin": "homebridge-x", "text": "Garage Sensor did not respond"}},
	}
	cs := connectHistory(t, hb, hist, nil)
	var out unresponsiveOutput
	structured(t, call(t, cs, "find_unresponsive_accessories", nil), &out)
	if out.Hours != 24 || out.Checked != 3 || len(out.Groups) != 2 {
		t.Fatalf("out = %+v", out)
	}
	if g := out.Groups[0]; g.Group != "Homebridge" || len(g.Accessories) != 1 || g.Accessories[0].UniqueID != "a2" ||
		g.Accessories[0].Reasons[0].Kind != recorder.ReasonLogErrors {
		t.Errorf("group 0 = %+v", g)
	}
	if g := out.Groups[1]; g.Group != "homebridge-hue" || g.Accessories[0].UniqueID != "a1" || g.Accessories[0].Reasons[0].Kind != recorder.ReasonUnreachable {
		t.Errorf("group 1 = %+v", g)
	}

	structured(t, call(t, cs, "find_unresponsive_accessories", map[string]any{"plugin": "HOMEBRIDGE-HUE"}), &out)
	if out.Checked != 1 || len(out.Groups) != 1 {
		t.Errorf("filtered = %+v", out)
	}
	hb.accErr = &hbui.APIError{Status: 500}
	if res := call(t, cs, "find_unresponsive_accessories", nil); !res.IsError {
		t.Error("no error without live accessories")
	}
}

func TestChildBridgeHealthTool(t *testing.T) {
	now := time.Now().UTC()
	bridge := func(at time.Time, pid int) recorder.Record {
		return event(at, recorder.EventChildBridge, "0E:11:22:33:44:55",
			map[string]any{"status": "ok", "pid": float64(pid), "manuallyStopped": false, "name": "Hue", "plugin": "homebridge-hue"})
	}
	hist := memoryScanner{
		event(now.Add(-2*time.Hour), recorder.EventRecorderStart, "", nil),
		bridge(now.Add(-2*time.Hour), 100),
		bridge(now.Add(-90*time.Minute), 200), // requested below
		bridge(now.Add(-30*time.Minute), 300), // a crash
	}
	history := &memoryChanges{}
	_, _ = history.Record(changes.Entry{Time: now.Add(-91 * time.Minute), Kind: changes.KindChildBridge,
		Details: map[string]any{"deviceId": "0E1122334455", "action": "restart"}}, nil)
	cs := connectHistory(t, &fakeHomebridge{}, hist, history)

	var out bridgeHealthOutput
	structured(t, call(t, cs, "get_child_bridge_health", nil), &out)
	if out.CrashLoop.Crashes != 3 || out.CrashLoop.WindowMinutes != 10 || len(out.Bridges) != 1 {
		t.Fatalf("out = %+v", out)
	}
	b := out.Bridges[0]
	if b.RestartCount != 2 || b.CrashCount != 1 || b.CrashLoop || b.PID == nil || *b.PID != 300 ||
		b.Uptime == nil || *b.Uptime < 1790 || *b.Uptime > 1810 || len(b.RecentCrashes) != 1 || b.LastCrashAt == nil {
		t.Errorf("bridge = %+v", b)
	}

	structured(t, call(t, cs, "get_child_bridge_health", map[string]any{"deviceId": "0e:aa:bb:cc:dd:ee"}), &out)
	if len(out.Bridges) != 0 || !strings.Contains(out.Note, "no events") {
		t.Errorf("other bridge = %+v", out)
	}
	wantError(t, call(t, cs, "get_child_bridge_health", map[string]any{"deviceId": "nope"}),
		`Error getting child bridge health: "nope" is not a child bridge deviceId; give its username from list_child_bridges (AA:BB:CC:DD:EE:FF or 12 hex digits)`)
}

func TestHostHealth(t *testing.T) {
	now := time.Now().UTC()
	hb := &fakeHomebridge{
		config: json.RawMessage(`{"bridge":{"name":"HB","advertiser":"bonjour-hap"}}`),
		metrics: map[hbui.SystemMetric]string{
			hbui.MetricRAM: `{"mem":{"total":4000000000,"available":2000000000}}`,
			hbui.MetricCPU: `{"currentLoad":5,"cpuTemperature":{"main":72.5}}`,
		},
	}
	hist := memoryScanner{
		event(now.Add(-48*time.Hour), recorder.EventRecorderStart, "", nil),
		value(now.Add(-48*time.Hour), recorder.HostID, recorder.HostDiskTotal, 32e9),
		value(now.Add(-48*time.Hour), recorder.HostID, recorder.HostDiskFree, 3e9),
		value(now.Add(-time.Hour), recorder.HostID, recorder.HostDiskFree, 2e9),
		value(now.Add(-time.Hour), recorder.HostID, recorder.HostLogSize, 500e3),
	}
	cs := connectHistory(t, hb, hist, nil)
	var out hostHealthOutput
	structured(t, call(t, cs, "get_host_health", nil), &out)
	got := map[string]healthItem{}
	for _, it := range out.Items {
		got[it.Name] = it
	}
	want := map[string]string{"disk": healthCritical, "memory": healthOK, "logSize": healthOK, "mdns": healthWarn, "temperature": healthWarn}
	for name, status := range want {
		if got[name].Status != status {
			t.Errorf("%s = %+v, want %s", name, got[name], status)
		}
	}
	if out.Status != healthCritical || !strings.Contains(got["disk"].Trend, "per day") {
		t.Errorf("out = %+v", out)
	}
}
