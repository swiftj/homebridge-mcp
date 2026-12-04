package mcpserver

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

func TestGetHomebridgeStatus(t *testing.T) {
	status := map[string]any{
		"status":            "up",
		"consolePort":       8581.0,
		"port":              51826.0,
		"pin":               "031-45-154",
		"setupUri":          "X-HM://0024Z3V2F1A3B",
		"setupCode":         "X-HM://0024Z3V2F1A3B",
		"setupId":           "1A3B",
		"qrCode":            "data:image/png;base64,AAAA",
		"manualPairingCode": "3497-011-2332",
		"matterPin":         "20202021",
		"matterSetupUri":    "MT:Y.K90AFN00KA0648G00",
		"matter": map[string]any{
			"enabled":           true,
			"port":              5540.0,
			"pin":               "20202021",
			"setupUri":          "MT:Y.K90AFN00KA0648G00",
			"manualPairingCode": "3497-011-2332",
			"qrCode":            "data:image/png;base64,BBBB",
		},
	}
	hb := &fakeHomebridge{status: status}
	cs := connect(t, hb)
	wantReadOnly(t, toolByName(t, cs, "get_homebridge_status"), true)

	res := call(t, cs, "get_homebridge_status", nil)
	var got map[string]any
	structured(t, res, &got)
	want := map[string]any{
		"status":      "up",
		"consolePort": 8581.0,
		"port":        51826.0,
		"matter":      map[string]any{"enabled": true, "port": 5540.0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("structured = %v\nwant %v", got, want)
	}
	var fromText map[string]any
	if err := json.Unmarshal([]byte(text(res)), &fromText); err != nil || !reflect.DeepEqual(fromText, want) {
		t.Errorf("text = %s (%v), want the same object as the structured content", text(res), err)
	}
	if _, ok := status["pin"]; !ok {
		t.Error("the client's status object was modified")
	}
	if m := status["matter"].(map[string]any); m["pin"] == nil {
		t.Error("the client's nested matter object was modified")
	}
}

func TestGetHomebridgeStatusErrors(t *testing.T) {
	cs := connect(t, &fakeHomebridge{statusErr: errors.New("connect: connection refused")})
	wantError(t, call(t, cs, "get_homebridge_status", nil), "Error getting Homebridge status: connect: connection refused")

	ue := &hbui.UnsupportedError{Feature: "Status", Method: "GET", Path: "/api/status/homebridge"}
	cs = connect(t, &fakeHomebridge{statusErr: ue})
	wantError(t, call(t, cs, "get_homebridge_status", nil), ue.Error())
}

func TestGetServerStatus(t *testing.T) {
	info := map[string]any{
		"serviceUser":              "homebridge",
		"homebridgeConfigJsonPath": "/var/lib/homebridge/config.json",
		"nodeVersion":              "v22.12.0",
		"os":                       map[string]any{"platform": "linux", "distro": "Ubuntu"},
		"runningInDocker":          false,
		"time":                     map[string]any{"timezone": "Europe/Paris"},
		"note":                     "<b>bold</b> & more",
	}
	cs := connect(t, &fakeHomebridge{serverInfo: info})
	wantReadOnly(t, toolByName(t, cs, "get_server_status"), true)

	res := call(t, cs, "get_server_status", nil)
	var got map[string]any
	structured(t, res, &got)
	if !reflect.DeepEqual(got, info) {
		t.Errorf("structured = %v\nwant %v", got, info)
	}
	// Free text keeps "<" and "&" readable, as JSON.stringify does.
	if s := text(res); !strings.Contains(s, `"<b>bold</b> & more"`) {
		t.Errorf("text = %s, want unescaped HTML characters", s)
	}

	cs = connect(t, &fakeHomebridge{serverErr: &hbui.APIError{Status: 403, Method: "GET", Path: "/api/server", Body: "Forbidden"}})
	wantError(t, call(t, cs, "get_server_status", nil), "Error getting server info: Homebridge API error 403 GET /api/server: Forbidden")
}

func TestGetServerStatusNull(t *testing.T) {
	// A JSON null answer decodes to a nil map; it is wrapped, not sent as null.
	cs := connect(t, &fakeHomebridge{})
	var got map[string]any
	structured(t, call(t, cs, "get_server_status", nil), &got)
	if !reflect.DeepEqual(got, map[string]any{"value": nil}) {
		t.Errorf("structured = %v, want {value: null}", got)
	}
}
