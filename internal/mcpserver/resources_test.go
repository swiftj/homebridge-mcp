package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

// jsonOf is v as JSON text.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func testPlugins() []map[string]any {
	return []map[string]any{
		{"name": "homebridge-hue", "installedVersion": "1.2.3", "latestVersion": "1.3.0", "updateAvailable": true},
		{"name": "@scope/homebridge-ring", "installedVersion": "12.0.0"},
		{"name": "homebridge-dummy", "installedVersion": "0.9.0"},
	}
}

func resourceHomebridge() *fakeHomebridge {
	return &fakeHomebridge{
		status: map[string]any{
			"status": "up", "paired": true, "packageVersion": "1.8.5",
			"pin": "031-45-154", "setupUri": "X-HM://0023ISYWYTEST",
			"matter": map[string]any{"enabled": true, "matterPin": "20202021", "matterSetupUri": "MT:Y.K90AFN00KA0648G00"},
		},
		childBridges: testChildBridges(),
		accessories:  testAccessories(),
		plugins:      testPlugins(),
	}
}

// readResource reads uri and returns its single content.
func readResource(t *testing.T, cs *mcp.ClientSession, uri string) *mcp.ResourceContents {
	t.Helper()
	res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatalf("read %s: %v", uri, err)
	}
	if len(res.Contents) != 1 {
		t.Fatalf("read %s: %d contents, want 1", uri, len(res.Contents))
	}
	c := res.Contents[0]
	if c.URI != uri {
		t.Errorf("content uri = %q, want %q", c.URI, uri)
	}
	return c
}

// readJSON reads a JSON resource into v.
func readJSON(t *testing.T, cs *mcp.ClientSession, uri string, v any) string {
	t.Helper()
	c := readResource(t, cs, uri)
	if c.MIMEType != "application/json" {
		t.Errorf("%s mimeType = %q, want application/json", uri, c.MIMEType)
	}
	if err := json.Unmarshal([]byte(c.Text), v); err != nil {
		t.Fatalf("%s: %v in %s", uri, err, c.Text)
	}
	return c.Text
}

// wantReadError reads uri, expects a JSON-RPC error with code, and returns
// its message.
func wantReadError(t *testing.T, cs *mcp.ClientSession, uri string, code int64) string {
	t.Helper()
	_, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: uri})
	if err == nil {
		t.Fatalf("read %s: want an error", uri)
	}
	var we *jsonrpc.Error
	if !errors.As(err, &we) {
		t.Fatalf("read %s: error %v (%T) is not a JSON-RPC error", uri, err, err)
	}
	if we.Code != code {
		t.Errorf("read %s: code %d, want %d (%s)", uri, we.Code, code, we.Message)
	}
	return we.Message
}

func TestResourceLists(t *testing.T) {
	for _, scope := range []auth.Scope{auth.ScopeRead, auth.ScopeControl, auth.ScopeAdmin} {
		t.Run(scope.String(), func(t *testing.T) {
			ctx := context.Background()
			serverT, clientT := mcp.NewInMemoryTransports()
			ss, err := New("test", resourceHomebridge(), Options{Principal: auth.Principal{Name: "t", Scope: scope}}).Connect(ctx, serverT, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ss.Close() }()
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientT, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cs.Close() }()

			caps := cs.InitializeResult().Capabilities
			if caps.Resources == nil || caps.Resources.Subscribe {
				t.Errorf("resources capability = %+v, want present without subscribe", caps.Resources)
			}
			if caps.Completions == nil {
				t.Error("completions capability missing")
			}

			res, err := cs.ListResources(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			var uris []string
			for _, r := range res.Resources {
				uris = append(uris, r.URI+" "+r.MIMEType)
				if r.Description == "" || r.Title == "" {
					t.Errorf("%s lacks a title or description", r.URI)
				}
			}
			slices.Sort(uris)
			want := []string{"homebridge://accessories application/json", "homebridge://logs/recent text/plain", "homebridge://status application/json"}
			if !slices.Equal(uris, want) {
				t.Errorf("resources = %v, want %v", uris, want)
			}

			tres, err := cs.ListResourceTemplates(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			var templates []string
			for _, r := range tres.ResourceTemplates {
				templates = append(templates, r.URITemplate+" "+r.MIMEType)
				if r.Description == "" || r.Title == "" {
					t.Errorf("%s lacks a title or description", r.URITemplate)
				}
			}
			slices.Sort(templates)
			wantT := []string{
				"homebridge://accessory/{uniqueId} application/json",
				"homebridge://child-bridge/{id} application/json",
				"homebridge://plugin/{+name} application/json",
			}
			if !slices.Equal(templates, wantT) {
				t.Errorf("templates = %v, want %v", templates, wantT)
			}
		})
	}
}

func TestNoResourcesWithoutHomebridge(t *testing.T) {
	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := New("test", nil, adminOptions).Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	caps := cs.InitializeResult().Capabilities
	if caps.Resources != nil || caps.Completions != nil {
		t.Errorf("capabilities without Homebridge = %+v", caps)
	}
}

func TestStatusResource(t *testing.T) {
	cs := connect(t, resourceHomebridge())
	var got struct {
		Status       map[string]any       `json:"status"`
		ChildBridges []childBridgeSummary `json:"childBridges"`
	}
	raw := readJSON(t, cs, statusURI, &got)
	if got.Status["status"] != "up" || got.Status["packageVersion"] != "1.8.5" || got.Status["paired"] != true {
		t.Errorf("status = %v", got.Status)
	}
	if len(got.ChildBridges) != 2 || *got.ChildBridges[0].Username != "0E:4B:1A:22:9C:F1" {
		t.Errorf("childBridges = %+v", got.ChildBridges)
	}
	if leaks := pairingLeaks(raw); len(leaks) > 0 {
		t.Errorf("status resource leaks pairing data %v: %s", leaks, raw)
	}
}

func TestAccessoriesResource(t *testing.T) {
	cs := connect(t, resourceHomebridge())
	var got []map[string]any
	readJSON(t, cs, accessoriesURI, &got)
	if len(got) != 4 {
		t.Fatalf("got %d accessories, want 4", len(got))
	}
	lamp := got[0]
	keys := make([]string, 0, len(lamp))
	for k := range lamp {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"serviceName", "type", "uniqueId", "values"}) {
		t.Errorf("accessory keys = %v", keys)
	}
	if lamp["uniqueId"] != "lamp" || lamp["serviceName"] != "Living Room Lamp" || lamp["type"] != "Lightbulb" {
		t.Errorf("lamp = %v", lamp)
	}
	if v, ok := got[2]["values"].(map[string]any); !ok || len(v) != 0 {
		t.Errorf("accessory without values = %v, want values {}", got[2])
	}
}

func TestRecentLogsResource(t *testing.T) {
	var lines []string
	for i := range 250 {
		lines = append(lines, fmt.Sprintf("[1/2/2026, 10:00:%02d] line %d", i%60, i))
	}
	lines[249] = "\x1b[32m[1/2/2026, 10:01:00] [Hue] password=hunter2 done\x1b[0m"
	hb := &fakeHomebridge{logTail: hbui.LogTail{Text: strings.Join(lines, "\n") + "\n"}}
	cs := connect(t, hb)
	c := readResource(t, cs, recentLogsURI)
	if c.MIMEType != "text/plain" {
		t.Errorf("mimeType = %q", c.MIMEType)
	}
	if !strings.HasPrefix(c.Text, `<untrusted-data source="homebridge-log">`) || !strings.HasSuffix(c.Text, "</untrusted-data>") {
		t.Errorf("log text is not wrapped as untrusted: %.80s", c.Text)
	}
	if strings.Contains(c.Text, "line 49\n") || !strings.Contains(c.Text, "line 50\n") {
		t.Error("want exactly the last 200 lines")
	}
	if strings.Contains(c.Text, "hunter2") || strings.Contains(c.Text, "\x1b[") {
		t.Errorf("log text is not masked or still has colour: %s", c.Text[len(c.Text)-120:])
	}

	// Same text as get_recent_logs.
	if got := text(call(t, cs, "get_recent_logs", nil)); got != c.Text {
		t.Errorf("resource and get_recent_logs differ")
	}

	empty := connect(t, &fakeHomebridge{})
	if got := readResource(t, empty, recentLogsURI).Text; got != "The Homebridge log is empty." {
		t.Errorf("empty log = %q", got)
	}
}

func TestAccessoryTemplate(t *testing.T) {
	cs := connect(t, resourceHomebridge())
	var got map[string]any
	readJSON(t, cs, "homebridge://accessory/lamp", &got)
	if got["uniqueId"] != "lamp" || got["serviceCharacteristics"] == nil {
		t.Errorf("accessory = %v", got)
	}
	msg := wantReadError(t, cs, "homebridge://accessory/nope", jsonrpc.CodeInvalidParams)
	if !strings.Contains(msg, `"nope"`) {
		t.Errorf("unknown accessory message = %q", msg)
	}
	wantReadError(t, cs, "homebridge://accessory/", jsonrpc.CodeInvalidParams)

	failing := connect(t, &fakeHomebridge{accErr: errors.New("connection refused")})
	msg = wantReadError(t, failing, "homebridge://accessory/lamp", jsonrpc.CodeInternalError)
	if msg != "Error reading homebridge://accessory/lamp: connection refused" {
		t.Errorf("failure message = %q", msg)
	}
}

func TestPluginTemplate(t *testing.T) {
	cs := connect(t, resourceHomebridge())
	var got struct {
		Name             string               `json:"name"`
		InstalledVersion string               `json:"installedVersion"`
		ChildBridges     []childBridgeSummary `json:"childBridges"`
	}
	raw := readJSON(t, cs, "homebridge://plugin/homebridge-hue", &got)
	if got.Name != "homebridge-hue" || got.InstalledVersion != "1.2.3" || len(got.ChildBridges) != 1 || *got.ChildBridges[0].Name != "Hue Bridge" {
		t.Errorf("plugin = %+v", got)
	}
	if leaks := pairingLeaks(raw); len(leaks) > 0 {
		t.Errorf("plugin resource leaks pairing data %v", leaks)
	}

	// Scoped names, written plainly or percent-encoded.
	for _, uri := range []string{"homebridge://plugin/@scope/homebridge-ring", "homebridge://plugin/%40scope%2Fhomebridge-ring"} {
		got.ChildBridges = nil
		readJSON(t, cs, uri, &got)
		if got.Name != "@scope/homebridge-ring" || len(got.ChildBridges) != 1 || *got.ChildBridges[0].Username != "AA:BB:CC:DD:EE:01" {
			t.Errorf("%s = %+v", uri, got)
		}
	}

	// A plugin without child bridges still lists an empty array.
	var dummy map[string]any
	readJSON(t, cs, "homebridge://plugin/homebridge-dummy", &dummy)
	if b, ok := dummy["childBridges"].([]any); !ok || len(b) != 0 {
		t.Errorf("dummy childBridges = %v", dummy["childBridges"])
	}

	msg := wantReadError(t, cs, "homebridge://plugin/homebridge-missing", jsonrpc.CodeInvalidParams)
	if !strings.Contains(msg, "no installed plugin") {
		t.Errorf("unknown plugin message = %q", msg)
	}
	for _, uri := range []string{"homebridge://plugin/Homebridge-Hue", "homebridge://plugin/", "homebridge://plugin/../etc"} {
		msg := wantReadError(t, cs, uri, jsonrpc.CodeInvalidParams)
		if !strings.Contains(msg, "not a valid plugin name") {
			t.Errorf("%s message = %q", uri, msg)
		}
	}
}

func TestChildBridgeTemplate(t *testing.T) {
	cs := connect(t, resourceHomebridge())
	for _, id := range []string{"0E%3A4B%3A1A%3A22%3A9C%3AF1", "0e%3a4b%3a1a%3a22%3a9c%3af1", "0E4B1A229CF1", "0e4b1a229cf1"} {
		var got childBridgeSummary
		raw := readJSON(t, cs, "homebridge://child-bridge/"+id, &got)
		if got.Username == nil || *got.Username != "0E:4B:1A:22:9C:F1" || *got.Plugin != "homebridge-hue" {
			t.Errorf("%s = %+v", id, got)
		}
		if leaks := pairingLeaks(raw); len(leaks) > 0 {
			t.Errorf("%s leaks pairing data %v", id, leaks)
		}
	}

	msg := wantReadError(t, cs, "homebridge://child-bridge/112233445566", jsonrpc.CodeInvalidParams)
	if !strings.Contains(msg, "no child bridge") {
		t.Errorf("unknown bridge message = %q", msg)
	}
	msg = wantReadError(t, cs, "homebridge://child-bridge/not-a-mac", jsonrpc.CodeInvalidParams)
	if !strings.Contains(msg, "not a child bridge username") {
		t.Errorf("bad id message = %q", msg)
	}
	// Raw colons do not match the {id} template, so the SDK itself refuses
	// the URI, with the same invalid-params code.
	wantReadError(t, cs, "homebridge://child-bridge/0E:4B:1A:22:9C:F1", jsonrpc.CodeInvalidParams)
}

func complete(t *testing.T, cs *mcp.ClientSession, template, arg, value string) mcp.CompletionResultDetails {
	t.Helper()
	res, err := cs.Complete(context.Background(), &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/resource", URI: template},
		Argument: mcp.CompleteParamsArgument{Name: arg, Value: value},
	})
	if err != nil {
		t.Fatalf("complete %s %s: %v", template, arg, err)
	}
	return res.Completion
}

func TestCompletions(t *testing.T) {
	cs := connect(t, resourceHomebridge())

	if got := complete(t, cs, pluginTemplate, "name", "RING"); !slices.Equal(got.Values, []string{"@scope/homebridge-ring"}) {
		t.Errorf("plugin completion = %+v", got)
	}
	if got := complete(t, cs, pluginTemplate, "name", ""); len(got.Values) != 3 || got.HasMore {
		t.Errorf("all plugins = %+v", got)
	}
	if got := complete(t, cs, childBridgeTemplate, "id", "ee:0"); !slices.Equal(got.Values, []string{"AA:BB:CC:DD:EE:01"}) {
		t.Errorf("child bridge completion = %+v", got)
	}
	// Accessories match on uniqueId or service name.
	if got := complete(t, cs, accessoryTemplate, "uniqueId", "kitchen"); !slices.Equal(got.Values, []string{"plug", "strip"}) {
		t.Errorf("accessory completion by name = %+v", got)
	}
	if got := complete(t, cs, accessoryTemplate, "uniqueId", "HERM"); !slices.Equal(got.Values, []string{"thermo"}) {
		t.Errorf("accessory completion by id = %+v", got)
	}
	// Unknown argument or template: no values.
	if got := complete(t, cs, accessoryTemplate, "other", ""); len(got.Values) != 0 {
		t.Errorf("unknown argument = %+v", got)
	}
	if got := complete(t, cs, "homebridge://scene/{id}", "id", ""); len(got.Values) != 0 {
		t.Errorf("unknown template = %+v", got)
	}
}

func TestCompletionsCap(t *testing.T) {
	hb := resourceHomebridge()
	hb.plugins = nil
	for i := range 70 {
		hb.plugins = append(hb.plugins, map[string]any{"name": fmt.Sprintf("homebridge-p%02d", i)})
	}
	cs := connect(t, hb)
	got := complete(t, cs, pluginTemplate, "name", "homebridge")
	if len(got.Values) != maxCompletions || !got.HasMore || got.Total != 70 {
		t.Errorf("capped completion: %d values, hasMore %v, total %d", len(got.Values), got.HasMore, got.Total)
	}
}

func TestCompletionFailure(t *testing.T) {
	cs := connect(t, &fakeHomebridge{pluginsErr: errors.New("connection refused")})
	_, err := cs.Complete(context.Background(), &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/resource", URI: pluginTemplate},
		Argument: mcp.CompleteParamsArgument{Name: "name", Value: ""},
	})
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("completion failure = %v", err)
	}
}

func TestChildBridgeTemplateHealth(t *testing.T) {
	now := time.Now().UTC()
	bridge := func(at time.Time, pid int) recorder.Record {
		return event(at, recorder.EventChildBridge, "0E:4B:1A:22:9C:F1",
			map[string]any{"status": "ok", "pid": float64(pid), "manuallyStopped": false, "name": "Hue", "plugin": "homebridge-hue"})
	}
	hist := memoryScanner{
		event(now.Add(-2*time.Hour), recorder.EventRecorderStart, "", nil),
		bridge(now.Add(-2*time.Hour), 100),
		bridge(now.Add(-30*time.Minute), 200), // a crash
	}
	cs := connectHistory(t, resourceHomebridge(), hist, &memoryChanges{})

	var got childBridgeWithHealth
	readJSON(t, cs, "homebridge://child-bridge/0e4b1a229cf1", &got)
	if got.Username == nil || *got.Username != "0E:4B:1A:22:9C:F1" || got.Health == nil ||
		got.Health.CrashCount != 1 || got.Health.RestartCount != 1 || got.Health.Uptime == nil {
		t.Fatalf("got = %+v health %+v", got, got.Health)
	}

	// A bridge the recorder has no events for has null health.
	var raw map[string]any
	readJSON(t, cs, "homebridge://child-bridge/AABBCCDDEE01", &raw)
	if h, ok := raw["health"]; !ok || h != nil {
		t.Errorf("health of an unrecorded bridge = %v (present %v)", h, ok)
	}

	// Without the recorder there is no health field.
	raw = nil
	readJSON(t, connect(t, resourceHomebridge()), "homebridge://child-bridge/0e4b1a229cf1", &raw)
	if _, ok := raw["health"]; ok {
		t.Errorf("health without the recorder: %v", raw)
	}
}

func TestChangesResource(t *testing.T) {
	history := &memoryChanges{}
	now := time.Now().UTC()
	for i := range 25 {
		_, _ = history.Record(changes.Entry{Time: now.Add(time.Duration(i-30) * time.Minute), Tool: "restart_homebridge",
			By: "laptop", Summary: fmt.Sprintf("change %d", i), Kind: changes.KindRestart}, nil)
	}
	cs := connectHistory(t, &fakeHomebridge{}, nil, history)
	var got changeList
	readJSON(t, cs, changesURI, &got)
	if got.Total != 25 || len(got.Changes) != changesDefaultLimit || got.Changes[0].Summary != "change 24" || got.Changes[0].By != "laptop" {
		t.Errorf("got total %d, %d changes, first %+v", got.Total, len(got.Changes), got.Changes[0])
	}

	// Without the change history the resource is not offered.
	res, err := connect(t, &fakeHomebridge{}).ListResources(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Resources {
		if r.URI == changesURI {
			t.Error("changes resource offered without a change history")
		}
	}
}
