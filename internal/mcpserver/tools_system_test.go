package mcpserver

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

const (
	cpuJSON     = `{"currentLoad":12.345,"cpuLoadHistory":[10,20,"x",30.06],"cpuTemperature":{"main":48.26}}`
	ramJSON     = `{"mem":{"total":8589934592,"available":2147483648},"memoryUsageHistory":[1,2]}`
	networkJSON = `{"net":{"iface":"eth0","operstate":"up","rx_sec":2048,"tx_sec":512.5}}`
	uptimeJSON  = `{"time":{"current":1764720000123,"uptime":86400.6,"timezone":"Europe/Paris"},"processUptime":3600.4}`
)

func allMetrics() map[hbui.SystemMetric]string {
	return map[hbui.SystemMetric]string{
		hbui.MetricCPU:     cpuJSON,
		hbui.MetricRAM:     ramJSON,
		hbui.MetricNetwork: networkJSON,
		hbui.MetricUptime:  uptimeJSON,
	}
}

// systemInfoText calls get_system_info and decodes its JSON text.
func systemInfoText(t *testing.T, hb *fakeHomebridge) map[string]any {
	t.Helper()
	res := call(t, connect(t, hb), "get_system_info", nil)
	if res.IsError {
		t.Fatalf("tool error: %s", text(res))
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(text(res)), &got); err != nil {
		t.Fatalf("text %q: %v", text(res), err)
	}
	return got
}

func TestGetSystemInfo(t *testing.T) {
	hb := &fakeHomebridge{metrics: allMetrics()}
	cs := connect(t, hb)
	wantReadOnly(t, toolByName(t, cs, "get_system_info"), false)

	res := call(t, cs, "get_system_info", nil)
	if res.IsError || res.StructuredContent != nil {
		t.Fatalf("want a plain text result, got %+v", res)
	}
	want := `{"cpu":{"loadPercent":12.3,"recentAvgLoadPercent":20,"recentMaxLoadPercent":30.1,"temperatureC":48.3},` +
		`"memory":{"totalMB":8192,"availableMB":2048,"usedPercent":75},` +
		`"network":{"interface":"eth0","state":"up","receivedKBps":2,"sentKBps":0.5},` +
		`"uptime":{"hostSeconds":86401,"homebridgeUiSeconds":3600,"serverTime":"2025-12-03T00:00:00.123Z","timezone":"Europe/Paris"}}`
	if got := text(res); got != want {
		t.Errorf("text\n got %s\nwant %s", got, want)
	}
	for _, m := range []hbui.SystemMetric{hbui.MetricCPU, hbui.MetricRAM, hbui.MetricNetwork, hbui.MetricUptime} {
		if n := hb.called("SystemMetric:" + string(m)); n != 1 {
			t.Errorf("%s fetched %d times, want 1", m, n)
		}
	}
}

func TestGetSystemInfoPartialFailure(t *testing.T) {
	metrics := allMetrics()
	delete(metrics, hbui.MetricNetwork)
	hb := &fakeHomebridge{
		metrics: metrics,
		metricErrs: map[hbui.SystemMetric]error{
			hbui.MetricRAM:     errors.New("Homebridge API error 500 GET /api/status/ram: boom"),
			hbui.MetricNetwork: errors.New("timeout"),
		},
	}
	got := systemInfoText(t, hb)
	if _, ok := got["memory"]; ok {
		t.Error("memory reported although its route failed")
	}
	if _, ok := got["network"]; ok {
		t.Error("network reported although its route failed")
	}
	if _, ok := got["cpu"]; !ok {
		t.Error("cpu missing")
	}
	if _, ok := got["note"]; ok {
		t.Error("a failed memory route must not read as monitoring off")
	}
	wantErrs := map[string]any{"memory": "Homebridge API error 500 GET /api/status/ram: boom", "network": "timeout"}
	if !reflect.DeepEqual(got["errors"], wantErrs) {
		t.Errorf("errors = %v, want %v", got["errors"], wantErrs)
	}
}

func TestGetSystemInfoAllFail(t *testing.T) {
	hb := &fakeHomebridge{metricErrs: map[hbui.SystemMetric]error{
		hbui.MetricCPU:     errors.New("cpu down"),
		hbui.MetricRAM:     errors.New("ram down"),
		hbui.MetricNetwork: errors.New("network down"),
		hbui.MetricUptime:  errors.New("uptime down"),
	}}
	wantError(t, call(t, connect(t, hb), "get_system_info", nil), "Error getting system info: cpu down")
}

func TestGetSystemInfoMonitoringOff(t *testing.T) {
	hb := &fakeHomebridge{metrics: map[hbui.SystemMetric]string{
		hbui.MetricCPU:     `{"currentLoad":0,"cpuLoadHistory":[],"cpuTemperature":{"main":-1}}`,
		hbui.MetricRAM:     `{"mem":null,"memoryUsageHistory":[]}`,
		hbui.MetricNetwork: networkJSON,
		hbui.MetricUptime:  uptimeJSON,
	}}
	got := systemInfoText(t, hb)
	if _, ok := got["cpu"]; ok {
		t.Error("cpu reported while monitoring is off")
	}
	if _, ok := got["memory"]; ok {
		t.Error("memory reported while monitoring is off")
	}
	if got["note"] != monitoringOffNote {
		t.Errorf("note = %v", got["note"])
	}
	if _, ok := got["network"]; !ok {
		t.Error("network missing")
	}
}

func TestSummarizeSystemInfoNulls(t *testing.T) {
	// Missing or non-numeric fields are null; a negative temperature is
	// unknown; memory with total 0 is left out.
	info := systemInfo{values: map[string]any{
		"cpu":     map[string]any{"currentLoad": "high", "cpuTemperature": map[string]any{"main": -1.0}},
		"memory":  map[string]any{"mem": map[string]any{"total": 0.0}},
		"network": map[string]any{"net": map[string]any{}},
		"uptime":  map[string]any{},
	}, errors: map[string]string{}}
	s, err := summarizeSystemInfo(info)
	if err != nil {
		t.Fatal(err)
	}
	got, err := jsonText(s)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"cpu":{"loadPercent":null,"recentAvgLoadPercent":null,"recentMaxLoadPercent":null,"temperatureC":null},` +
		`"network":{"interface":null,"state":null,"receivedKBps":null,"sentKBps":null},` +
		`"uptime":{"hostSeconds":null,"homebridgeUiSeconds":null,"serverTime":null,"timezone":null}}`
	if got != want {
		t.Errorf("summary\n got %s\nwant %s", got, want)
	}
}

func TestISOTime(t *testing.T) {
	tests := []struct {
		ms   float64
		want string
	}{
		{0, "1970-01-01T00:00:00.000Z"},
		{1764720000123.9, "2025-12-03T00:00:00.123Z"},
		{-62198755200000, "-000001-01-01T00:00:00.000Z"},
		{253402300800000, "+010000-01-01T00:00:00.000Z"},
	}
	for _, tc := range tests {
		got, err := isoTime(tc.ms)
		if err != nil || got != tc.want {
			t.Errorf("isoTime(%v) = %q, %v; want %q", tc.ms, got, err, tc.want)
		}
	}
	if _, err := isoTime(8.64e15 + 1); err == nil {
		t.Error("out-of-range time accepted")
	}
}
