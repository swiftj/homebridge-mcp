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

func TestGetPairingInfo(t *testing.T) {
	pairing := map[string]any{
		"displayName": "Homebridge 1A2B",
		"pincode":     "031-45-154",
		"setupCode":   "X-HM://0024Z3V2F1A3B",
		"isPaired":    true,
	}
	hb := &fakeHomebridge{pairing: pairing}
	cs := connect(t, hb)
	tool := toolByName(t, cs, "get_pairing_info")
	wantReadOnly(t, tool, true)
	if !strings.Contains(tool.Description, "only when the user asks to pair") {
		t.Errorf("description does not restrict use: %q", tool.Description)
	}

	res := call(t, cs, "get_pairing_info", nil)
	var got map[string]any
	structured(t, res, &got)
	if !reflect.DeepEqual(got, pairing) {
		t.Errorf("structured = %v, want %v", got, pairing)
	}
	var fromText map[string]any
	if err := json.Unmarshal([]byte(text(res)), &fromText); err != nil || !reflect.DeepEqual(fromText, pairing) {
		t.Errorf("text = %s (%v)", text(res), err)
	}

	// isPaired is missing when Homebridge has not recorded any client yet.
	cs = connect(t, &fakeHomebridge{pairing: map[string]any{"displayName": "HB", "pincode": "031-45-154", "setupCode": nil}})
	structured(t, call(t, cs, "get_pairing_info", nil), &got)
	if got["pincode"] != "031-45-154" {
		t.Errorf("structured = %v", got)
	}
}

func TestGetPairingInfoErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			"no pairing file yet",
			&hbui.APIError{Status: 503, Method: "GET", Path: "/api/server/pairing", Body: `{"message":"Pairing Information Not Available Yet"}`},
			"Error getting pairing info: the main bridge has no pairing file yet, as Homebridge writes it on its first start; " +
				"check with get_homebridge_status that Homebridge is up and has finished starting, then try again",
		},
		{
			"not an admin account",
			&hbui.APIError{Status: 403, Method: "GET", Path: "/api/server/pairing", Body: "Forbidden resource"},
			"Error getting pairing info: Homebridge API error 403 GET /api/server/pairing: Forbidden resource",
		},
		{
			"missing route",
			&hbui.APIError{Status: 404, Method: "GET", Path: "/api/server/pairing", Body: `{"message":"Cannot GET /api/server/pairing"}`},
			"Pairing information is not available: this Homebridge UI has no GET /api/server/pairing",
		},
		{"transport", errors.New("connection refused"), "Error getting pairing info: connection refused"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cs := connect(t, &fakeHomebridge{pairingErr: tc.err})
			wantError(t, call(t, cs, "get_pairing_info", nil), tc.want)
		})
	}
}

// testCached is two cached accessories as GET /api/server/cached-accessories
// returns them: one of the main bridge, one of a child bridge.
func testCached() []map[string]any {
	return []map[string]any{
		{
			"plugin": "homebridge-hue", "platform": "Hue", "displayName": "Desk Lamp",
			"UUID": "0b1c2d3e-0000-4000-8000-000000000001", "category": 5.0,
			"context":    map[string]any{"bridgeId": "001788", "accessToken": "abc123secret", "nested": map[string]any{"password": "hunter22", "port": 80.0}},
			"services":   []any{map[string]any{"displayName": "Desk Lamp", "UUID": "00000043-0000-1000-8000-0026BB765291"}},
			"$cacheFile": "cachedAccessories",
		},
		{
			"plugin": "homebridge-ring", "platform": "Ring", "displayName": "Front Door",
			"UUID": "0b1c2d3e-0000-4000-8000-000000000002", "category": 17.0,
			"context":    map[string]any{"note": "Authorization: Bearer abcdefghijklmnop", "refresh_token": nil},
			"$cacheFile": "cachedAccessories.0E1F2A3B4C5D",
		},
	}
}

func TestGetCachedAccessoriesSummary(t *testing.T) {
	hb := &fakeHomebridge{cached: testCached()}
	cs := connect(t, hb)
	wantReadOnly(t, toolByName(t, cs, "get_cached_accessories"), true)

	res := call(t, cs, "get_cached_accessories", nil)
	var got struct {
		Accessories []map[string]any `json:"accessories"`
	}
	structured(t, res, &got)
	want := []map[string]any{
		{"UUID": "0b1c2d3e-0000-4000-8000-000000000001", "displayName": "Desk Lamp", "plugin": "homebridge-hue", "platform": "Hue", "category": 5.0, "cacheFile": "cachedAccessories"},
		{"UUID": "0b1c2d3e-0000-4000-8000-000000000002", "displayName": "Front Door", "plugin": "homebridge-ring", "platform": "Ring", "category": 17.0, "cacheFile": "cachedAccessories.0E1F2A3B4C5D"},
	}
	if !reflect.DeepEqual(got.Accessories, want) {
		t.Errorf("structured = %v\nwant %v", got.Accessories, want)
	}
	var fromText []map[string]any
	if err := json.Unmarshal([]byte(wantWrapped(t, text(res), "cached-accessories")), &fromText); err != nil || !reflect.DeepEqual(fromText, want) {
		t.Errorf("text = %s (%v), want the bare array", text(res), err)
	}
	if strings.Contains(text(res), "abc123secret") {
		t.Error("summary leaks context")
	}
}

func TestGetCachedAccessoriesOddValues(t *testing.T) {
	// Missing and oddly typed fields must not fail the output schema.
	cached := []map[string]any{{"UUID": 12.0, "category": "five", "displayName": nil}, nil}
	var got struct {
		Accessories []map[string]any `json:"accessories"`
	}
	structured(t, call(t, connect(t, &fakeHomebridge{cached: cached}), "get_cached_accessories", nil), &got)
	want := []map[string]any{{"UUID": "12", "displayName": nil, "plugin": nil, "platform": nil, "category": nil, "cacheFile": nil}}
	if !reflect.DeepEqual(got.Accessories, want) {
		t.Errorf("structured = %v, want %v", got.Accessories, want)
	}

	res := call(t, connect(t, &fakeHomebridge{}), "get_cached_accessories", nil)
	if s := wantWrapped(t, text(res), "cached-accessories"); s != "[]" {
		t.Errorf("empty cache text = %s", s)
	}
}

func TestGetCachedAccessoriesVerbose(t *testing.T) {
	cached := testCached()
	cs := connect(t, &fakeHomebridge{cached: cached})
	res := call(t, cs, "get_cached_accessories", map[string]any{"verbose": true})
	var got struct {
		Accessories []map[string]any `json:"accessories"`
	}
	structured(t, res, &got)
	if len(got.Accessories) != 2 {
		t.Fatalf("got %d accessories", len(got.Accessories))
	}
	first := got.Accessories[0]
	ctx := first["context"].(map[string]any)
	if ctx["accessToken"] != "__REDACTED__" || ctx["bridgeId"] != "001788" {
		t.Errorf("context = %v, want the token redacted and the rest kept", ctx)
	}
	if nested := ctx["nested"].(map[string]any); nested["password"] != "__REDACTED__" || nested["port"] != 80.0 {
		t.Errorf("nested = %v", nested)
	}
	if first["$cacheFile"] != "cachedAccessories" || first["services"] == nil || first["category"] != 5.0 {
		t.Errorf("full object not kept: %v", first)
	}
	second := got.Accessories[1]["context"].(map[string]any)
	if s := second["note"].(string); strings.Contains(s, "abcdefghijklmnop") {
		t.Errorf("credential in free text not masked: %q", s)
	}
	if second["refresh_token"] != nil {
		t.Errorf("null secret = %v, want null kept", second["refresh_token"])
	}
	for _, leak := range []string{"abc123secret", "hunter22", "abcdefghijklmnop"} {
		if strings.Contains(text(res), leak) {
			t.Errorf("text leaks %q", leak)
		}
	}
	// The client's objects are left intact.
	if cached[0]["context"].(map[string]any)["accessToken"] != "abc123secret" {
		t.Error("the client's object was modified")
	}
}

func TestGetCachedAccessoriesErrors(t *testing.T) {
	cs := connect(t, &fakeHomebridge{cachedErr: &hbui.APIError{Status: 403, Method: "GET", Path: "/api/server/cached-accessories", Body: "Forbidden resource"}})
	wantError(t, call(t, cs, "get_cached_accessories", nil), "Error getting cached accessories: Homebridge API error 403 GET /api/server/cached-accessories: Forbidden resource")

	cs = connect(t, &fakeHomebridge{cachedErr: &hbui.APIError{Status: 404, Method: "GET", Path: "/api/server/cached-accessories", Body: "Cannot GET /api/server/cached-accessories"}})
	wantError(t, call(t, cs, "get_cached_accessories", nil), "The accessory cache is not available: this Homebridge UI has no GET /api/server/cached-accessories")

	// A 404 from an existing route is a real failure, not a missing route.
	cs = connect(t, &fakeHomebridge{cachedErr: &hbui.APIError{Status: 404, Method: "GET", Path: "/api/server/cached-accessories", Body: `{"message":"Not Found"}`}})
	wantError(t, call(t, cs, "get_cached_accessories", nil), `Error getting cached accessories: Homebridge API error 404 GET /api/server/cached-accessories: {"message":"Not Found"}`)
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
