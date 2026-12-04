package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// connectConfigSession serves New with the given options over the in-memory
// transport.
func connectConfigSession(t *testing.T, hb Homebridge, opts Options) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := New("test", hb, opts).Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// testConfigJSON is config.json as the Homebridge UI stores it, with secrets
// in the bridge, in an accessories block and nested in a platforms block.
const testConfigJSON = `{
    "bridge": {"name": "Homebridge", "username": "0E:12:34:56:78:9A", "port": 51826, "pin": "031-45-154"},
    "accessories": [{"accessory": "Lock", "name": "Door", "password": "door-pass"}],
    "platforms": [
        {"platform": "config", "name": "Config", "port": 8581},
        {"platform": "Cloud", "name": "Cloud", "account": {"user": "me", "refreshToken": "rt-123"},
         "devices": [{"id": "d1", "apiKey": "k-456", "label": "<b>"}], "interval": 1e3, "serial": 123456789012345678901234567890}
    ]
}`

const redactedConfigText = `{"bridge":{"name":"Homebridge","username":"0E:12:34:56:78:9A","port":51826,"pin":"__REDACTED__"},` +
	`"accessories":[{"accessory":"Lock","name":"Door","password":"__REDACTED__"}],` +
	`"platforms":[{"platform":"config","name":"Config","port":8581},` +
	`{"platform":"Cloud","name":"Cloud","account":{"user":"me","refreshToken":"__REDACTED__"},` +
	`"devices":[{"id":"d1","apiKey":"__REDACTED__","label":"<b>"}],"interval":1e3,"serial":123456789012345678901234567890}]}`

const rawConfigText = `{"bridge":{"name":"Homebridge","username":"0E:12:34:56:78:9A","port":51826,"pin":"031-45-154"},` +
	`"accessories":[{"accessory":"Lock","name":"Door","password":"door-pass"}],` +
	`"platforms":[{"platform":"config","name":"Config","port":8581},` +
	`{"platform":"Cloud","name":"Cloud","account":{"user":"me","refreshToken":"rt-123"},` +
	`"devices":[{"id":"d1","apiKey":"k-456","label":"<b>"}],"interval":1e3,"serial":123456789012345678901234567890}]}`

var secretsOptions = Options{Principal: auth.Principal{Name: "test", Scope: auth.ScopeAdmin}, AllowSecrets: true}

// configStructured decodes the structured content keeping numbers exact.
func configStructured(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	if res.IsError {
		t.Fatalf("tool error: %s", text(res))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("structured content %s: %v", raw, err)
	}
	return m
}

func configDecodeExact(t *testing.T, s string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func configInputProps(t *testing.T, tool *mcp.Tool) map[string]any {
	t.Helper()
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s.Properties
}

func TestGetConfigRedacted(t *testing.T) {
	hb := &fakeHomebridge{config: json.RawMessage(testConfigJSON)}
	cs := connect(t, hb)
	tool := toolByName(t, cs, "get_config")
	wantReadOnly(t, tool, true)
	if _, ok := configInputProps(t, tool)["includeSecrets"]; ok {
		t.Error("includeSecrets is in the schema without -allow-secrets")
	}

	res := call(t, cs, "get_config", nil)
	if got := text(res); got != redactedConfigText {
		t.Errorf("text =\n%s\nwant\n%s", got, redactedConfigText)
	}
	if got, want := configStructured(t, res), configDecodeExact(t, redactedConfigText); !reflect.DeepEqual(got, want) {
		t.Errorf("structured = %v\nwant %v", got, want)
	}

	// Asking for secrets anyway, outside the schema, changes nothing.
	res = call(t, cs, "get_config", map[string]any{"includeSecrets": true})
	if got := text(res); got != redactedConfigText {
		t.Errorf("includeSecrets without -allow-secrets returned:\n%s", got)
	}
	for _, secret := range []string{"031-45-154", "door-pass", "rt-123", "k-456"} {
		if strings.Contains(text(res), secret) {
			t.Errorf("secret %q returned", secret)
		}
	}
}

func TestGetConfigIncludeSecrets(t *testing.T) {
	hb := &fakeHomebridge{config: json.RawMessage(testConfigJSON)}
	cs := connectConfigSession(t, hb, secretsOptions)
	tool := toolByName(t, cs, "get_config")
	prop, ok := configInputProps(t, tool)["includeSecrets"].(map[string]any)
	if !ok || prop["type"] != "boolean" {
		t.Fatalf("includeSecrets property = %v, want a boolean", configInputProps(t, tool)["includeSecrets"])
	}

	if got := text(call(t, cs, "get_config", nil)); got != redactedConfigText {
		t.Errorf("default is not redacted:\n%s", got)
	}
	if got := text(call(t, cs, "get_config", map[string]any{"includeSecrets": false})); got != redactedConfigText {
		t.Errorf("includeSecrets false is not redacted:\n%s", got)
	}
	res := call(t, cs, "get_config", map[string]any{"includeSecrets": true})
	if got := text(res); got != rawConfigText {
		t.Errorf("includeSecrets true =\n%s\nwant\n%s", got, rawConfigText)
	}
	if got, want := configStructured(t, res), configDecodeExact(t, rawConfigText); !reflect.DeepEqual(got, want) {
		t.Errorf("structured = %v\nwant %v", got, want)
	}
}

func TestGetConfigSecretsRefused(t *testing.T) {
	tests := []struct {
		name string
		opts Options
	}{
		{"admin without allow-secrets", adminOptions},
		{"read-only admin with allow-secrets", Options{Principal: auth.Principal{Name: "a", Scope: auth.ScopeAdmin}, AllowSecrets: true, ReadOnly: true}},
		{"control session with allow-secrets", Options{Principal: auth.Principal{Name: "c", Scope: auth.ScopeControl}, AllowSecrets: true}},
		{"read session with allow-secrets", Options{Principal: auth.Principal{Name: "r", Scope: auth.ScopeRead}, AllowSecrets: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hb := &fakeHomebridge{config: json.RawMessage(testConfigJSON)}
			cs := connectConfigSession(t, hb, tc.opts)
			if _, ok := configInputProps(t, toolByName(t, cs, "get_config"))["includeSecrets"]; ok {
				t.Error("includeSecrets offered")
			}
			if got := text(call(t, cs, "get_config", map[string]any{"includeSecrets": true})); got != redactedConfigText {
				t.Errorf("got secrets:\n%s", got)
			}
		})
	}
}

func TestGetConfigErrors(t *testing.T) {
	forbidden := &hbui.APIError{Status: 403, Method: "GET", Path: "/api/config-editor", Body: "Forbidden resource"}
	hb := &fakeHomebridge{configErr: forbidden}
	res := call(t, connect(t, hb), "get_config", nil)
	wantError(t, res, "Error getting config: the Homebridge UI refused the request because the account homebridge-mcp signs in with "+
		"is not a Homebridge UI administrator; give that user admin rights in the Homebridge UI "+
		"(Homebridge API error 403 GET /api/config-editor: Forbidden resource)")

	hb = &fakeHomebridge{configErr: errors.New("connect: connection refused")}
	wantError(t, call(t, connect(t, hb), "get_config", nil), "Error getting config: connect: connection refused")

	hb = &fakeHomebridge{config: json.RawMessage(`[1,2]`)}
	res = call(t, connect(t, hb), "get_config", nil)
	if !res.IsError || !strings.Contains(text(res), "expected a JSON object") {
		t.Errorf("array config: %s", text(res))
	}
}

func testConfigBackups(n int) []hbui.ConfigBackup {
	// Oldest first, the opposite of what the tool returns.
	out := make([]hbui.ConfigBackup, n)
	for i := range n {
		ms := strconv.FormatInt(1_700_000_000_000+int64(i)*60_000, 10)
		out[i] = hbui.ConfigBackup{ID: ms, Timestamp: "t" + ms, File: "config.json." + ms}
	}
	return out
}

func TestListConfigBackups(t *testing.T) {
	hb := &fakeHomebridge{configBackups: testConfigBackups(30)}
	cs := connect(t, hb)
	wantReadOnly(t, toolByName(t, cs, "list_config_backups"), true)

	res := call(t, cs, "list_config_backups", nil)
	var got configBackupList
	structured(t, res, &got)
	if got.Total != 30 || len(got.Backups) != 20 {
		t.Fatalf("total %d, %d backups; want 30 and the default 20", got.Total, len(got.Backups))
	}
	if got.Backups[0].ID != "1700001740000" || got.Backups[19].ID != "1700000600000" {
		t.Errorf("not newest first: first %s, last %s", got.Backups[0].ID, got.Backups[19].ID)
	}
	if got.Backups[0].Timestamp != "t1700001740000" {
		t.Errorf("timestamp = %q", got.Backups[0].Timestamp)
	}
	var fromText configBackupList
	if err := json.Unmarshal([]byte(text(res)), &fromText); err != nil || !reflect.DeepEqual(fromText, got) {
		t.Errorf("text = %s (%v), want the structured object", text(res), err)
	}

	for _, tc := range []struct {
		limit any
		want  int
	}{{1, 1}, {5, 5}, {500, 30}} {
		var out configBackupList
		structured(t, call(t, cs, "list_config_backups", map[string]any{"limit": tc.limit}), &out)
		if len(out.Backups) != tc.want || out.Total != 30 {
			t.Errorf("limit %v: %d backups, total %d; want %d", tc.limit, len(out.Backups), out.Total, tc.want)
		}
	}
	for _, bad := range []any{0, 501, -1, 2.5, "10"} {
		if res := call(t, cs, "list_config_backups", map[string]any{"limit": bad}); !res.IsError {
			t.Errorf("limit %v accepted: %s", bad, text(res))
		}
	}
}

func TestListConfigBackupsSortsAndEmpty(t *testing.T) {
	hb := &fakeHomebridge{configBackups: []hbui.ConfigBackup{
		{ID: "1700000000000", Timestamp: "2023-11-14T22:13:20.000Z"},
		{ID: "odd", Timestamp: "2024-01-01T00:00:00.000Z"},
		{ID: "1800000000000", Timestamp: "2027-01-15T08:00:00.000Z"},
		{ID: "junk", Timestamp: "junk"},
	}}
	var got configBackupList
	structured(t, call(t, connect(t, hb), "list_config_backups", nil), &got)
	var ids []string
	for _, b := range got.Backups {
		ids = append(ids, b.ID)
	}
	if want := []string{"1800000000000", "odd", "1700000000000", "junk"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("order = %v, want %v", ids, want)
	}

	hb = &fakeHomebridge{}
	res := call(t, connect(t, hb), "list_config_backups", nil)
	structured(t, res, &got)
	if got.Total != 0 || got.Backups == nil || len(got.Backups) != 0 {
		t.Errorf("empty list = %+v", got)
	}
	if text(res) != `{"total":0,"backups":[]}` {
		t.Errorf("text = %s", text(res))
	}

	hb = &fakeHomebridge{configBackupErr: &hbui.APIError{Status: 403, Method: "GET", Path: "/api/config-editor/backups", Body: "Forbidden resource"}}
	res = call(t, connect(t, hb), "list_config_backups", nil)
	if !res.IsError || !strings.HasPrefix(text(res), "Error listing config backups: the Homebridge UI refused the request because the account homebridge-mcp signs in with is not a Homebridge UI administrator") {
		t.Errorf("403: %s", text(res))
	}
}
