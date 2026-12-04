package mcpserver

import (
	"errors"
	"strings"
	"testing"
)

// testChildBridges is two child bridges as the Homebridge UI reports them,
// pairing codes included, so tests can check they never come out.
func testChildBridges() []map[string]any {
	return []map[string]any{
		{
			"username": "0E:4B:1A:22:9C:F1", "name": "Hue Bridge", "plugin": "homebridge-hue",
			"identifier": "Hue", "status": "ok", "paired": true, "pid": 4321.0, "port": 51830.0,
			"manuallyStopped": false, "pin": "031-45-154", "setupUri": "X-HM://0023ISYWYTEST",
			"matterPin": "20202021", "matterSetupUri": "MT:Y.K90AFN00KA0648G00",
			"hap": map[string]any{"enabled": true},
		},
		{
			"username": "AA:BB:CC:DD:EE:01", "name": "Ring", "plugin": "@scope/homebridge-ring",
			"identifier": "Ring", "status": "down", "paired": false, "port": 51831.0,
			"manuallyStopped": true, "pin": "111-22-333", "setupUri": "X-HM://SECRET",
		},
	}
}

// pairingLeaks lists the pairing values of testChildBridges found in s.
func pairingLeaks(s string) []string {
	var found []string
	for _, secret := range []string{"031-45-154", "0023ISYWYTEST", "20202021", "MT:Y.K90AFN00KA0648G00", "111-22-333", "X-HM://SECRET", "setupUri", `"pin"`, "matterPin"} {
		if strings.Contains(s, secret) {
			found = append(found, secret)
		}
	}
	return found
}

func TestListChildBridges(t *testing.T) {
	hb := &fakeHomebridge{childBridges: testChildBridges()}
	cs := connect(t, hb)
	wantReadOnly(t, toolByName(t, cs, "list_child_bridges"), true)

	res := call(t, cs, "list_child_bridges", nil)
	var got childBridgeList
	structured(t, res, &got)
	if len(got.ChildBridges) != 2 {
		t.Fatalf("got %d child bridges, want 2", len(got.ChildBridges))
	}
	hue := got.ChildBridges[0]
	if *hue.Username != "0E:4B:1A:22:9C:F1" || *hue.Name != "Hue Bridge" || *hue.Plugin != "homebridge-hue" ||
		*hue.Identifier != "Hue" || *hue.Status != "ok" || !*hue.Paired || *hue.PID != 4321 || *hue.Port != 51830 || hue.ManuallyStopped {
		t.Errorf("hue bridge = %+v", hue)
	}
	ring := got.ChildBridges[1]
	if ring.PID != nil || !ring.ManuallyStopped || *ring.Status != "down" {
		t.Errorf("ring bridge = %+v", ring)
	}

	raw := wantWrapped(t, text(res), "child-bridges")
	if !strings.HasPrefix(raw, "[") {
		t.Errorf("text block is not the bare array: %s", raw)
	}
	if leaks := pairingLeaks(raw); len(leaks) > 0 {
		t.Errorf("text leaks pairing data %v: %s", leaks, raw)
	}
	if leaks := pairingLeaks(jsonOf(t, res.StructuredContent)); len(leaks) > 0 {
		t.Errorf("structured content leaks pairing data %v", leaks)
	}
}

func TestListChildBridgesEmptyAndOddTypes(t *testing.T) {
	hb := &fakeHomebridge{childBridges: nil}
	res := call(t, connect(t, hb), "list_child_bridges", nil)
	var got childBridgeList
	structured(t, res, &got)
	if got.ChildBridges == nil || len(got.ChildBridges) != 0 || wantWrapped(t, text(res), "child-bridges") != "[]" {
		t.Errorf("empty list = %+v, text %q", got, text(res))
	}

	// Unexpected types must not fail the output schema.
	hb = &fakeHomebridge{childBridges: []map[string]any{{"username": 12.0, "pid": "abc", "port": 1.5, "paired": "yes"}}}
	res = call(t, connect(t, hb), "list_child_bridges", nil)
	structured(t, res, &got)
	b := got.ChildBridges[0]
	if *b.Username != "12" || b.PID != nil || b.Port != nil || b.Paired != nil || b.Name != nil {
		t.Errorf("odd bridge = %+v", b)
	}
}

func TestListChildBridgesError(t *testing.T) {
	hb := &fakeHomebridge{childBridgesErr: errors.New("connection refused")}
	wantError(t, call(t, connect(t, hb), "list_child_bridges", nil), "Error listing child bridges: connection refused")
}

func TestNormalizeDeviceID(t *testing.T) {
	for in, want := range map[string]string{
		"AA:BB:CC:DD:EE:FF": "aabbccddeeff",
		"aa:bb:cc:dd:ee:ff": "aabbccddeeff",
		"AABBCCDDEEFF":      "aabbccddeeff",
		"0e4b1a229cf1":      "0e4b1a229cf1",
	} {
		if got, ok := normalizeDeviceID(in); !ok || got != want {
			t.Errorf("normalizeDeviceID(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "AA:BB:CC:DD:EE", "AABBCCDDEEF", "AABBCCDDEEFG", "AA:BB:CC:DD:EE:FF:00", "AAB:BCC:DDE:EFF", "AA:BB:CC:DD:EEFF:", "AA-BB-CC-DD-EE-FF"} {
		if got, ok := normalizeDeviceID(in); ok {
			t.Errorf("normalizeDeviceID(%q) = %q, want refusal", in, got)
		}
	}
}
