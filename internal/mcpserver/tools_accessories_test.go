package mcpserver

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

func boolPtr(b bool) *bool { return &b }

func f64Ptr(f float64) *float64 { return &f }

func testAccessories() []hbui.Accessory {
	return []hbui.Accessory{
		{
			UniqueID: "lamp", ServiceName: "Living Room Lamp", Type: "Lightbulb",
			AccessoryInformation: map[string]any{"Manufacturer": "Philips Hue", "Model": "LCT015"},
			Values:               map[string]any{"On": true, "Brightness": 80.0},
			ServiceCharacteristics: []hbui.CharacteristicInfo{
				{Type: "On", Value: true, Format: "bool", CanWrite: boolPtr(true)},
				{Type: "Brightness", Value: 80.0, Format: "int", CanWrite: boolPtr(true), MinValue: f64Ptr(0), MaxValue: f64Ptr(100), MinStep: f64Ptr(1), Unit: "percentage"},
			},
		},
		{
			UniqueID: "plug", ServiceName: "Kitchen Plug", Type: "Switch",
			AccessoryInformation: map[string]any{"Manufacturer": "TP-Link", "Model": "HS100"},
			Values:               map[string]any{"On": false},
		},
		{
			UniqueID: "thermo", ServiceName: "Hallway Thermostat", Type: "Thermostat",
			AccessoryInformation: map[string]any{"Manufacturer": "ecobee Inc."},
		},
		{
			UniqueID: "strip", ServiceName: "Kitchen Light Strip", Type: "Lightbulb",
			AccessoryInformation: map[string]any{"Manufacturer": "Philips Hue", "Model": "LST002"},
			Values:               map[string]any{"On": false},
		},
	}
}

func testLayout() []hbui.Room {
	var living, kitchen hbui.Room
	living.Name = "Living Room"
	kitchen.Name = "Kitchen"
	for _, id := range []string{"lamp", "thermo"} {
		living.Services = append(living.Services, struct {
			UniqueID   string `json:"uniqueId"`
			CustomName string `json:"customName,omitempty"`
		}{UniqueID: id})
	}
	for _, id := range []string{"plug", "strip"} {
		kitchen.Services = append(kitchen.Services, struct {
			UniqueID   string `json:"uniqueId"`
			CustomName string `json:"customName,omitempty"`
		}{UniqueID: id})
	}
	return []hbui.Room{living, kitchen}
}

func listIDs(t *testing.T, hb *fakeHomebridge, args map[string]any) []string {
	t.Helper()
	res := call(t, connect(t, hb), "list_accessories", args)
	var got accessoryList
	structured(t, res, &got)
	ids := []string{}
	for _, a := range got.Accessories {
		ids = append(ids, a.UniqueID)
	}
	return ids
}

func TestListAccessories(t *testing.T) {
	hb := &fakeHomebridge{accessories: testAccessories(), layout: testLayout()}
	cs := connect(t, hb)
	wantReadOnly(t, toolByName(t, cs, "list_accessories"), true)

	res := call(t, cs, "list_accessories", nil)
	var got accessoryList
	structured(t, res, &got)
	hue, lct, tplink, hs100, ecobee, lst := "Philips Hue", "LCT015", "TP-Link", "HS100", "ecobee Inc.", "LST002"
	want := accessoryList{Accessories: []accessorySummary{
		{UniqueID: "lamp", ServiceName: "Living Room Lamp", Type: "Lightbulb", Manufacturer: &hue, Model: &lct, Values: map[string]any{"On": true, "Brightness": 80.0}},
		{UniqueID: "plug", ServiceName: "Kitchen Plug", Type: "Switch", Manufacturer: &tplink, Model: &hs100, Values: map[string]any{"On": false}},
		{UniqueID: "thermo", ServiceName: "Hallway Thermostat", Type: "Thermostat", Manufacturer: &ecobee, Model: nil, Values: map[string]any{}},
		{UniqueID: "strip", ServiceName: "Kitchen Light Strip", Type: "Lightbulb", Manufacturer: &hue, Model: &lst, Values: map[string]any{"On": false}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("structured = %+v\nwant %+v", got, want)
	}
	// The text block is the bare list.
	var fromText []accessorySummary
	if err := json.Unmarshal([]byte(wantWrapped(t, text(res), "accessories")), &fromText); err != nil || !reflect.DeepEqual(fromText, want.Accessories) {
		t.Errorf("text = %s (%v), want the bare list", text(res), err)
	}
	if n := hb.called("AccessoryLayout"); n != 0 {
		t.Errorf("layout fetched %d times without a room filter", n)
	}
}

func TestListAccessoriesFilters(t *testing.T) {
	tests := []struct {
		name       string
		args       map[string]any
		want       []string
		wantLayout bool
	}{
		{"room, case-insensitive", map[string]any{"room": "kitchen"}, []string{"plug", "strip"}, true},
		{"type, exact and case-insensitive", map[string]any{"type": "lightbulb"}, []string{"lamp", "strip"}, false},
		{"type is not a contains match", map[string]any{"type": "Light"}, []string{}, false},
		{"manufacturer contains", map[string]any{"manufacturer": "hue"}, []string{"lamp", "strip"}, false},
		{"excludeManufacturer contains", map[string]any{"excludeManufacturer": "PHILIPS"}, []string{"plug", "thermo"}, false},
		{"name contains", map[string]any{"name": "kitchen"}, []string{"plug", "strip"}, false},
		{"room and type", map[string]any{"room": "Kitchen", "type": "Lightbulb"}, []string{"strip"}, true},
		{"room and excludeManufacturer", map[string]any{"room": "Living Room", "excludeManufacturer": "hue"}, []string{"thermo"}, true},
		{"manufacturer and name", map[string]any{"manufacturer": "Philips", "name": "lamp"}, []string{"lamp"}, false},
		{"all filters", map[string]any{"room": "kitchen", "type": "Switch", "manufacturer": "tp", "excludeManufacturer": "hue", "name": "plug"}, []string{"plug"}, true},
		{"no match", map[string]any{"name": "garage"}, []string{}, false},
		{"empty strings do not filter", map[string]any{"room": "", "type": "", "name": ""}, []string{"lamp", "plug", "thermo", "strip"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hb := &fakeHomebridge{accessories: testAccessories(), layout: testLayout()}
			if got := listIDs(t, hb, tc.args); !slices.Equal(got, tc.want) {
				t.Errorf("ids = %v, want %v", got, tc.want)
			}
			if got := hb.called("AccessoryLayout") > 0; got != tc.wantLayout {
				t.Errorf("layout fetched = %v, want %v", got, tc.wantLayout)
			}
		})
	}
}

func TestListAccessoriesErrors(t *testing.T) {
	hb := &fakeHomebridge{accessories: testAccessories(), layout: testLayout()}
	wantError(t, call(t, connect(t, hb), "list_accessories", map[string]any{"room": "Garage"}),
		`No room named "Garage". Rooms: Living Room, Kitchen`)

	hb = &fakeHomebridge{accErr: errors.New("connect: connection refused")}
	wantError(t, call(t, connect(t, hb), "list_accessories", nil), "Error listing accessories: connect: connection refused")

	hb = &fakeHomebridge{accessories: testAccessories(), layoutErr: errors.New("layout unavailable")}
	wantError(t, call(t, connect(t, hb), "list_accessories", map[string]any{"room": "Kitchen"}), "Error listing accessories: layout unavailable")

	// A wrongly typed filter is refused by the input schema, as an isError result.
	res := call(t, connect(t, hb), "list_accessories", map[string]any{"room": 3})
	if !res.IsError {
		t.Errorf("numeric room accepted: %s", text(res))
	}
}

func TestGetAccessory(t *testing.T) {
	hb := &fakeHomebridge{accessories: testAccessories()}
	cs := connect(t, hb)
	tool := toolByName(t, cs, "get_accessory")
	wantReadOnly(t, tool, true)

	res := call(t, cs, "get_accessory", map[string]any{"uniqueId": "lamp"})
	var got map[string]any
	structured(t, res, &got)
	want := map[string]any{
		"uniqueId":             "lamp",
		"serviceName":          "Living Room Lamp",
		"type":                 "Lightbulb",
		"accessoryInformation": map[string]any{"Manufacturer": "Philips Hue", "Model": "LCT015"},
		"values":               map[string]any{"On": true, "Brightness": 80.0},
		"serviceCharacteristics": []any{
			map[string]any{"type": "On", "value": true, "format": "bool", "canWrite": true},
			map[string]any{"type": "Brightness", "value": 80.0, "format": "int", "canWrite": true, "minValue": 0.0, "maxValue": 100.0, "minStep": 1.0, "unit": "percentage"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("structured = %v\nwant %v", got, want)
	}
	var fromText map[string]any
	if err := json.Unmarshal([]byte(wantWrapped(t, text(res), "accessory")), &fromText); err != nil || !reflect.DeepEqual(fromText, want) {
		t.Errorf("text = %s (%v), want the accessory object", text(res), err)
	}

	wantError(t, call(t, cs, "get_accessory", map[string]any{"uniqueId": "nope"}),
		"Error getting accessory: Homebridge API error 404 GET /api/accessories/nope: Accessory not found")

	for _, args := range []map[string]any{nil, {"uniqueId": ""}} {
		if res := call(t, cs, "get_accessory", args); !res.IsError {
			t.Errorf("args %v accepted: %s", args, text(res))
		}
	}
	if n := hb.called("Accessory"); n != 2 {
		t.Errorf("Accessory called %d times, want 2 (invalid arguments must not reach Homebridge)", n)
	}
}

func TestGetAccessoryPassesRawFieldsThrough(t *testing.T) {
	hb := &fakeHomebridge{accessories: []hbui.Accessory{{
		UniqueID: "u1",
		Raw:      map[string]any{"uniqueId": "u1", "aid": 2.0, "humanType": "Lightbulb"},
	}}}
	var got map[string]any
	structured(t, call(t, connect(t, hb), "get_accessory", map[string]any{"uniqueId": "u1"}), &got)
	if got["aid"] != 2.0 || got["humanType"] != "Lightbulb" {
		t.Errorf("structured content = %v, want the raw fields", got)
	}
}

func layoutFromJSON(t *testing.T, s string) []hbui.Room {
	t.Helper()
	var rooms []hbui.Room
	if err := json.Unmarshal([]byte(s), &rooms); err != nil {
		t.Fatal(err)
	}
	return rooms
}

func TestGetAccessoryLayout(t *testing.T) {
	accessories := append(testAccessories(), hbui.Accessory{UniqueID: "fan", ServiceName: "Ceiling Fan", Type: "Fan"})
	layout := layoutFromJSON(t, `[
		{"name": "Living Room", "services": [{"uniqueId": "lamp", "customName": "Big Lamp"}, {"uniqueId": "gone"}, {"uniqueId": "thermo"}]},
		{"name": "Kitchen", "services": [{"uniqueId": "plug"}, {"uniqueId": "strip"}, {"uniqueId": "lamp"}]},
		{"name": "Garage", "services": []}
	]`)
	hb := &fakeHomebridge{accessories: accessories, layout: layout}
	cs := connect(t, hb)
	wantReadOnly(t, toolByName(t, cs, "get_accessory_layout"), true)

	res := call(t, cs, "get_accessory_layout", nil)
	var got accessoryLayout
	structured(t, res, &got)
	hue, tplink, ecobee := "Philips Hue", "TP-Link", "ecobee Inc."
	want := accessoryLayout{
		Rooms: []layoutRoom{
			{Name: "Living Room", Services: []layoutService{
				{UniqueID: "lamp", ServiceName: "Living Room Lamp", CustomName: "Big Lamp", Type: "Lightbulb", Manufacturer: &hue},
				{UniqueID: "thermo", ServiceName: "Hallway Thermostat", Type: "Thermostat", Manufacturer: &ecobee},
			}},
			{Name: "Kitchen", Services: []layoutService{
				{UniqueID: "plug", ServiceName: "Kitchen Plug", Type: "Switch", Manufacturer: &tplink},
				{UniqueID: "strip", ServiceName: "Kitchen Light Strip", Type: "Lightbulb", Manufacturer: &hue},
			}},
			{Name: "Garage", Services: []layoutService{}},
		},
		Unplaced: []layoutService{{UniqueID: "fan", ServiceName: "Ceiling Fan", Type: "Fan"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("structured = %+v\nwant %+v", got, want)
	}
	var fromText accessoryLayout
	if err := json.Unmarshal([]byte(wantWrapped(t, text(res), "accessory-layout")), &fromText); err != nil || !reflect.DeepEqual(fromText, want) {
		t.Errorf("text = %s (%v), want the structured object", text(res), err)
	}
	if hb.called("AccessoryLayout") != 1 || hb.called("Accessories") != 1 {
		t.Errorf("calls = %v", hb.calls)
	}
}

func TestGetAccessoryLayoutEmpty(t *testing.T) {
	// No layout saved yet: the UI answers one empty default room.
	hb := &fakeHomebridge{accessories: testAccessories()[:1], layout: layoutFromJSON(t, `[{"name": "Default Room", "isDefault": true, "services": []}]`)}
	var got accessoryLayout
	structured(t, call(t, connect(t, hb), "get_accessory_layout", nil), &got)
	if len(got.Rooms) != 1 || got.Rooms[0].Name != "Default Room" || len(got.Rooms[0].Services) != 0 ||
		len(got.Unplaced) != 1 || got.Unplaced[0].UniqueID != "lamp" {
		t.Errorf("structured = %+v", got)
	}

	// Nothing at all still gives arrays, never null.
	res := call(t, connect(t, &fakeHomebridge{}), "get_accessory_layout", nil)
	if s := wantWrapped(t, text(res), "accessory-layout"); s != `{"rooms":[],"unplaced":[]}` {
		t.Errorf("text = %s", s)
	}
}

func TestGetAccessoryLayoutErrors(t *testing.T) {
	cs := connect(t, &fakeHomebridge{accErr: errors.New("boom")})
	wantError(t, call(t, cs, "get_accessory_layout", nil), "Error getting accessory layout: boom")

	cs = connect(t, &fakeHomebridge{layoutErr: &hbui.APIError{Status: 500, Method: "GET", Path: "/api/accessories/layout", Body: "bad"}})
	wantError(t, call(t, cs, "get_accessory_layout", nil), "Error getting accessory layout: Homebridge API error 500 GET /api/accessories/layout: bad")
}
