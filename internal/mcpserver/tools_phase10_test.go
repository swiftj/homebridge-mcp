package mcpserver

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/npm"
	"github.com/swiftj/homebridge-mcp/internal/promtext"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
	"github.com/swiftj/homebridge-mcp/internal/watchdog"
)

// logAt is a Homebridge log line at t (local time, as Homebridge writes it).
func logAt(t time.Time, rest string) string {
	return "[" + t.Local().Format("1/2/2006, 3:04:05 PM") + "] " + rest
}

func TestLogInsightsFromLog(t *testing.T) {
	now := time.Now()
	lines := []string{
		logAt(now.Add(-30*time.Hour), "[Hue] \x1b[31mError: bridge 10.0.0.5 timed out after 5000ms\x1b[39m"),
		logAt(now.Add(-3*time.Hour), "[Hue] \x1b[31mError: bridge 10.0.0.5 timed out after 5000ms\x1b[39m"),
		logAt(now.Add(-2*time.Hour), "[Hue] \x1b[31mError: bridge 10.0.0.6 timed out after 6000ms\x1b[39m"),
		logAt(now.Add(-1*time.Hour), "[Hue] \x1b[31mError: bridge 10.0.0.7 timed out after 7000ms\x1b[39m"),
		logAt(now.Add(-30*time.Minute), "[Hue] \x1b[31mError: bridge 10.0.0.8 timed out after 8000ms\x1b[39m"),
		logAt(now.Add(-20*time.Minute), "[Ring] \x1b[33mWarning: token refresh slow password=hunter22\x1b[39m"),
		logAt(now.Add(-10*time.Minute), "[Ring] all good"),
	}
	cs := connect(t, &fakeHomebridge{logTail: hbui.LogTail{Text: strings.Join(lines, "\n") + "\n"}})
	wantReadOnly(t, toolByName(t, cs, "get_log_insights"), true)
	var out logInsightsOutput
	res := call(t, cs, "get_log_insights", nil)
	structured(t, res, &out)
	if out.Source != "log" || !strings.Contains(out.Note, "recorder is off") || out.Lines != 6 {
		t.Errorf("out = %+v", out)
	}
	if len(out.Groups) != 2 {
		t.Fatalf("groups = %+v", out.Groups)
	}
	g := out.Groups[0]
	if g.Plugin != "Hue" || g.Level != "error" || g.Count != 4 || g.PreviousCount != 1 || g.Trend != "rising" {
		t.Errorf("hue group = %+v", g)
	}
	if strings.Contains(text(res), "hunter22") {
		t.Errorf("credential not masked: %s", text(res))
	}
	if out.Groups[1].Plugin != "Ring" || out.Groups[1].Trend != "new" {
		t.Errorf("ring group = %+v", out.Groups[1])
	}

	structured(t, call(t, cs, "get_log_insights", map[string]any{"level": "error", "plugin": "ring"}), &out)
	if len(out.Groups) != 0 {
		t.Errorf("filtered = %+v", out.Groups)
	}
	if res := call(t, cs, "get_log_insights", map[string]any{"hours": 200}); !res.IsError {
		t.Error("hours 200 accepted")
	}
}

func TestLogInsightsWithRecorder(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	rec := func(at time.Time, text string) recorder.Record {
		return recorder.Record{Time: at, Kind: recorder.KindLog, Data: map[string]any{"level": "error", "plugin": "Hue", "text": text}}
	}
	hist := memoryScanner{
		rec(now.Add(-60*time.Hour), "[Hue] Error: lamp 3 unreachable"), // outside both periods
		rec(now.Add(-26*time.Hour), "[Hue] Error: lamp 3 unreachable"),
		rec(now.Add(-2*time.Hour), "[Hue] Error: lamp 4 unreachable"),
	}
	tail := strings.Join([]string{
		logAt(now.Add(-2*time.Hour), "[Hue] \x1b[31mError: lamp 4 unreachable\x1b[39m"), // already recorded
		logAt(now.Add(-5*time.Minute), "[Hue] \x1b[31mError: lamp 5 unreachable\x1b[39m"),
	}, "\n") + "\n"
	cs := connectHistory(t, &fakeHomebridge{logTail: hbui.LogTail{Text: tail}}, hist, nil)
	var out logInsightsOutput
	structured(t, call(t, cs, "get_log_insights", nil), &out)
	if out.Source != "recorder" || out.Lines != 3 || len(out.Groups) != 1 {
		t.Fatalf("out = %+v", out)
	}
	if g := out.Groups[0]; g.Count != 2 || g.PreviousCount != 1 || g.Trend != "steady" {
		t.Errorf("group = %+v", g)
	}
}

func TestSecurityAudit(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.Mkdir(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tokens := filepath.Join(dataDir, "tokens.json")
	if err := os.WriteFile(tokens, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hb := &fakeHomebridge{
		config: json.RawMessage(`{"bridge":{"name":"HB","pin":"031-45-154"},"platforms":[
			{"platform":"config","port":8581},
			{"platform":"Hue","users":[{"password":"s3cret-hue"}]}]}`),
		uiSettings: map[string]any{"formAuth": false, "env": map[string]any{"enableTerminalAccess": true, "enableAccessories": true}},
		plugins: []map[string]any{
			{"name": "homebridge-config-ui-x", "installedVersion": "5.30.2", "verifiedPlugin": true},
			{"name": "homebridge-hue", "installedVersion": "1.0.0", "verifiedPlugin": true},
			{"name": "homebridge-old", "installedVersion": "0.1.0"},
		},
	}
	fn := &fakeNPM{packuments: map[string]*npm.Packument{
		"homebridge-hue": {Name: "homebridge-hue", DistTags: map[string]string{"latest": "1.2.0"},
			Versions: map[string]npm.VersionInfo{"1.0.0": {Version: "1.0.0"}, "1.2.0": {Version: "1.2.0"}},
			Time:     map[string]time.Time{"1.2.0": time.Now().Add(-24 * time.Hour)}},
		"homebridge-old": {Name: "homebridge-old", DistTags: map[string]string{"latest": "0.1.0"},
			Versions: map[string]npm.VersionInfo{"0.1.0": {Version: "0.1.0"}},
			Time:     map[string]time.Time{"0.1.0": time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)}},
	}, advisories: map[string][]npm.Advisory{
		"homebridge-hue@1.0.0": {{ID: 1, Title: "Token leak", Severity: "high", URL: "https://github.com/advisories/x", VulnerableVersions: "<1.1.0"}},
	}}
	opts := Options{
		Principal: auth.Principal{Name: "r", Scope: auth.ScopeRead}, NPM: fn,
		Exposure: Exposure{HTTP: true, Host: "0.0.0.0", DataDir: dataDir, TokensFile: tokens},
	}
	cs := connectPolicy(t, New("test", hb, opts), nil)
	tool := toolByName(t, cs, "run_security_audit")
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
		t.Errorf("annotations = %+v", tool.Annotations)
	}
	var out auditOutput
	res := call(t, cs, "run_security_audit", nil)
	structured(t, res, &out)
	byCheck := map[string][]finding{}
	for _, f := range out.Findings {
		byCheck[f.Check] = append(byCheck[f.Check], f)
	}
	for _, c := range []string{"ui-exposed", "ui-terminal", "ui-auth-off", "insecure-mode", "server-exposed", "data-dir-permissions", "tokens-file-permissions", "plugin-unverified", "plugin-unmaintained", "plugin-vulnerability", "config-secrets"} {
		if len(byCheck[c]) == 0 {
			t.Errorf("no %s finding in %+v", c, out.Findings)
		}
	}
	if v := byCheck["plugin-vulnerability"]; len(v) == 1 && (v[0].Severity != sevHigh || !strings.Contains(v[0].Fix, "1.2.0")) {
		t.Errorf("vulnerability = %+v", v[0])
	}
	if u := byCheck["plugin-unverified"]; len(u) != 1 || u[0].Plugin != "homebridge-old" {
		t.Errorf("unverified = %+v", u)
	}
	if s := byCheck["config-secrets"]; len(s) == 1 && (!strings.Contains(s[0].Evidence, "platform Hue (password)") || strings.Contains(s[0].Evidence, "pin")) {
		t.Errorf("config secrets = %+v", s[0])
	}
	if strings.Contains(text(res), "s3cret-hue") {
		t.Error("secret value in audit output")
	}
	for i := 1; i < len(out.Findings); i++ {
		if severityOrder[out.Findings[i-1].Severity] > severityOrder[out.Findings[i].Severity] {
			t.Errorf("findings out of order at %d", i)
		}
	}
	if out.Counts[sevHigh] < 4 || len(out.Skipped) != 0 {
		t.Errorf("counts = %v, skipped = %v", out.Counts, out.Skipped)
	}

	// Without npm lookups, and with safe settings and files.
	hb.config = json.RawMessage(`{"platforms":[{"platform":"config","port":8581,"host":"127.0.0.1"}]}`)
	hb.uiSettings = map[string]any{"formAuth": true, "env": map[string]any{}}
	_ = os.Chmod(tokens, 0o600)
	_ = os.Chmod(dataDir, 0o700)
	opts.Exposure.TLS = true
	cs = connectPolicy(t, New("test", hb, opts), nil)
	structured(t, call(t, cs, "run_security_audit", map[string]any{"checkVulnerabilities": false}), &out)
	for _, f := range out.Findings {
		if f.Check != "plugin-unverified" {
			t.Errorf("unexpected finding %+v", f)
		}
	}

	hb.uiSettingsErr = &hbui.APIError{Status: 403}
	structured(t, call(t, cs, "run_security_audit", map[string]any{"checkVulnerabilities": false}), &out)
	if len(out.Skipped) != 1 || !strings.Contains(out.Skipped[0], "terminal") {
		t.Errorf("skipped = %v", out.Skipped)
	}
}

func TestMetrics(t *testing.T) {
	hb := &fakeHomebridge{
		status:       map[string]any{"status": "ok"},
		childBridges: []map[string]any{{"username": "0E:AA:BB:CC:DD:EE", "name": "Hue \"Bridge\"", "plugin": "homebridge-hue", "status": "ok"}, {"username": "0E:11", "name": "Ring", "plugin": "homebridge-ring", "status": "down"}},
		accessories: []hbui.Accessory{{UniqueID: "acc1", ServiceName: "Hall", Type: "TemperatureSensor", ServiceCharacteristics: []hbui.CharacteristicInfo{
			{Type: "CurrentTemperature", Value: 21.5}, {Type: "StatusActive", Value: true}, {Type: "Name", Value: "Hall"},
		}}},
		layout: []hbui.Room{{Name: "Downstairs", Services: []struct {
			UniqueID   string `json:"uniqueId"`
			CustomName string `json:"customName,omitempty"`
		}{{UniqueID: "acc1"}}}},
	}
	counters := &promtext.Counters{}
	counters.Inc(MetricToolCalls, promtext.Label{Name: "tool", Value: "list_accessories"}, promtext.Label{Name: "outcome", Value: "ok"})
	now := time.Now()
	hist := memoryScanner{
		{Time: now.Add(-2 * time.Minute), Kind: recorder.KindValue, ID: recorder.HostID, Type: "diskFree", Value: 5e9},
		{Time: now.Add(-1 * time.Minute), Kind: recorder.KindValue, ID: recorder.HostID, Type: "diskFree", Value: 4e9},
		event(now.Add(-3*time.Hour), recorder.EventRecorderStart, "", nil),
		event(now.Add(-3*time.Hour), recorder.EventChildBridge, "0E:AA:BB:CC:DD:EE",
			map[string]any{"status": "ok", "pid": float64(1), "name": "Hue", "plugin": "homebridge-hue"}),
		event(now.Add(-time.Hour), recorder.EventChildBridge, "0E:AA:BB:CC:DD:EE",
			map[string]any{"status": "ok", "pid": float64(2), "name": "Hue", "plugin": "homebridge-hue"}),
	}
	poll := RecorderPollCounter(counters)
	poll("status", 1500*time.Millisecond, nil)
	poll("status", 500*time.Millisecond, errors.New("down"))
	alerts := fakeAlerts{all: []watchdog.Alert{{Rule: "low_disk"}}}
	h := MetricsHandler(MetricsSource{HB: hb, History: hist, Counters: counters, Alerts: alerts})

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, MetricsPath, nil))
	body := rr.Body.String()
	if rr.Code != 200 || rr.Header().Get("Content-Type") != promtext.ContentType {
		t.Fatalf("status %d, %s", rr.Code, body)
	}
	for _, want := range []string{
		"homebridge_up 1\n",
		`homebridge_child_bridge_up{username="0E:AA:BB:CC:DD:EE",name="Hue \"Bridge\"",plugin="homebridge-hue"} 1`,
		`homebridge_child_bridge_up{username="0E:11",name="Ring",plugin="homebridge-ring"} 0`,
		`homebridge_characteristic{unique_id="acc1",accessory="Hall",service="TemperatureSensor",characteristic="CurrentTemperature",room="Downstairs"} 21.5`,
		`characteristic="StatusActive",room="Downstairs"} 1`,
		"homebridge_host_disk_free_bytes 4e+09\n",
		`homebridge_mcp_tool_calls_total{outcome="ok",tool="list_accessories"} 1`,
		`homebridge_mcp_alerts_active{rule="low_disk"} 1`,
		"homebridge_mcp_scrape_ok 1\n",
		`homebridge_child_bridge_restarts{username="0E:AA:BB:CC:DD:EE",name="Hue",plugin="homebridge-hue"} 1`,
		`homebridge_child_bridge_crashes{username="0E:AA:BB:CC:DD:EE",name="Hue",plugin="homebridge-hue"} 1`,
		`homebridge_child_bridge_crash_loop{username="0E:AA:BB:CC:DD:EE",name="Hue",plugin="homebridge-hue"} 0`,
		`homebridge_child_bridge_uptime_seconds{username="0E:AA:BB:CC:DD:EE",name="Hue",plugin="homebridge-hue"} 360`,
		`homebridge_mcp_recorder_polls_total{feed="status",outcome="error"} 1`,
		`homebridge_mcp_recorder_polls_total{feed="status",outcome="ok"} 1`,
		`homebridge_mcp_recorder_poll_seconds_total{feed="status"} 2`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
	if strings.Contains(body, `characteristic="Name"`) {
		t.Error("string characteristic exported")
	}

	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, MetricsPath, nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d", rr.Code)
	}
}

func TestMetricsHTTPAuth(t *testing.T) {
	metrics := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok_metric 1\n") })
	get := func(h http.Handler, token string) int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, MetricsPath, nil)
		req.RemoteAddr = "127.0.0.1:5555"
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}
	off, err := NewHTTPHandler(HTTPConfig{Authenticator: testAuth, NewServer: newTestServer})
	if err != nil {
		t.Fatal(err)
	}
	if code := get(off, "s3cret"); code != http.StatusNotFound {
		t.Errorf("metrics off: %d", code)
	}
	h, err := NewHTTPHandler(HTTPConfig{Authenticator: testAuth, NewServer: newTestServer, Metrics: metrics})
	if err != nil {
		t.Fatal(err)
	}
	if code := get(h, ""); code != http.StatusUnauthorized {
		t.Errorf("no token: %d", code)
	}
	if code := get(h, "wrong"); code != http.StatusUnauthorized {
		t.Errorf("wrong token: %d", code)
	}
	if code := get(h, "s3cret"); code != http.StatusOK {
		t.Errorf("token: %d", code)
	}
	pub, err := NewHTTPHandler(HTTPConfig{Authenticator: testAuth, NewServer: newTestServer, Metrics: metrics, MetricsPublic: true})
	if err != nil {
		t.Fatal(err)
	}
	if code := get(pub, ""); code != http.StatusOK {
		t.Errorf("public: %d", code)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, MetricsPath, nil)
	req.Header.Set("Origin", "https://evil.example.com")
	rr := httptest.NewRecorder()
	pub.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("cross-origin: %d", rr.Code)
	}
}

func TestToolCallCounter(t *testing.T) {
	counters := &promtext.Counters{}
	opts := adminOptions
	opts.Metrics = counters
	cs := connectPolicy(t, New("test", &fakeHomebridge{status: map[string]any{"status": "ok"}, logErr: errors.New("no log")}, opts), nil)
	call(t, cs, "get_homebridge_status", nil)
	call(t, cs, "get_recent_logs", nil)
	got := counters.Snapshot(MetricToolCalls)
	var seen []string
	for _, c := range got {
		var tool, outcome string
		for _, l := range c.Labels {
			switch l.Name {
			case "tool":
				tool = l.Value
			case "outcome":
				outcome = l.Value
			}
		}
		seen = append(seen, tool+"="+outcome)
	}
	slices.Sort(seen)
	if !slices.Contains(seen, "get_homebridge_status=ok") || !slices.Contains(seen, "get_recent_logs=error") {
		t.Errorf("counters = %v", seen)
	}
}
