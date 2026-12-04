package mcpserver

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

func lightAccessory(id, name string, on bool, brightness float64) hbui.Accessory {
	return hbui.Accessory{
		UniqueID: id, ServiceName: name, Type: "Lightbulb",
		AccessoryInformation: map[string]any{"Manufacturer": "Acme"},
		ServiceCharacteristics: []hbui.CharacteristicInfo{
			{Type: "On", Format: "bool", CanWrite: ptr(true), Value: on},
			{Type: "Brightness", Format: "int", CanWrite: ptr(true), Value: brightness, MinValue: ptr(0.0), MaxValue: ptr(100.0), MinStep: ptr(1.0)},
			{Type: "Name", Format: "string", CanWrite: ptr(false), Value: name},
		},
	}
}

func lockAccessory(id, name string) hbui.Accessory {
	return hbui.Accessory{
		UniqueID: id, ServiceName: name, Type: "LockMechanism",
		ServiceCharacteristics: []hbui.CharacteristicInfo{
			{Type: "LockCurrentState", Format: "uint8", CanWrite: ptr(false), Value: float64(1)},
			{Type: "LockTargetState", Format: "uint8", CanWrite: ptr(true), Value: float64(1), MinValue: ptr(0.0), MaxValue: ptr(1.0), MinStep: ptr(1.0), ValidValues: []float64{0, 1}},
		},
	}
}

// echoSet answers a write with the accessory showing the new value.
func echoSet(hb *fakeHomebridge) func(string, string, any) (hbui.Accessory, error) {
	return func(id, ct string, v any) (hbui.Accessory, error) {
		for _, a := range hb.accessories {
			if a.UniqueID == id {
				out := a
				out.ServiceCharacteristics = slices.Clone(a.ServiceCharacteristics)
				for i := range out.ServiceCharacteristics {
					if out.ServiceCharacteristics[i].Type == ct {
						out.ServiceCharacteristics[i].Value = v
					}
				}
				return out, nil
			}
		}
		return hbui.Accessory{}, errors.New("unknown")
	}
}

func controlHomebridge() *fakeHomebridge {
	hb := &fakeHomebridge{accessories: []hbui.Accessory{
		lightAccessory("l1", "Desk Lamp", false, 10),
		lightAccessory("l2", "Ceiling", true, 80),
		lockAccessory("k1", "Front Door"),
	}}
	hb.setFunc = echoSet(hb)
	return hb
}

func TestSetAccessory(t *testing.T) {
	hb := controlHomebridge()
	cs := connect(t, hb)
	res := call(t, cs, "set_accessory", map[string]any{"uniqueId": "l1", "characteristicType": "brightness", "value": "60"})
	if res.IsError {
		t.Fatalf("error: %s", text(res))
	}
	var got setResult
	structured(t, res, &got)
	if got.CharacteristicType != "Brightness" || got.Previous != float64(10) || got.Requested != float64(60) || got.Current != float64(60) {
		t.Errorf("result = %+v", got)
	}
	wantWrapped(t, text(res), "accessory")
	if w := hb.writes(); len(w) != 1 || w[0] != (fakeSet{"l1", "Brightness", int64(60)}) {
		t.Errorf("writes = %+v", w)
	}
}

func TestSetAccessoryRefusals(t *testing.T) {
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"uniqueId": "l1", "characteristicType": "Brightness", "value": 150}, "from 0 to 100"},
		{map[string]any{"uniqueId": "l1", "characteristicType": "Hue", "value": 1}, "writable: On, Brightness"},
		{map[string]any{"uniqueId": "l1", "characteristicType": "Name", "value": "x"}, "no writable characteristic"},
		{map[string]any{"uniqueId": "k1", "characteristicType": "LockTargetState", "value": 0}, "use set_security_accessory"},
		{map[string]any{"uniqueId": "l1", "characteristicType": "LockTargetState", "value": 0}, "use set_security_accessory"},
		{map[string]any{"uniqueId": "nope", "characteristicType": "On", "value": true}, "Error setting accessory"},
	} {
		hb := controlHomebridge()
		res := call(t, connect(t, hb), "set_accessory", tc.args)
		if !res.IsError || !strings.Contains(text(res), tc.want) {
			t.Errorf("%v: %q, want error containing %q", tc.args, text(res), tc.want)
		}
		if len(hb.writes()) != 0 {
			t.Errorf("%v: wrote %v", tc.args, hb.writes())
		}
	}
}

func TestSetAccessoryReportsWriteFailure(t *testing.T) {
	hb := controlHomebridge()
	hb.setFunc = func(string, string, any) (hbui.Accessory, error) {
		return hbui.Accessory{}, &hbui.APIError{Status: 400, Method: "PUT", Path: "/api/accessories/l1", Body: `{"message":"device offline"}`}
	}
	res := call(t, connect(t, hb), "set_accessory", map[string]any{"uniqueId": "l1", "characteristicType": "On", "value": true})
	if !res.IsError || !strings.Contains(text(res), "device offline") {
		t.Errorf("result = %q", text(res))
	}
}

// connectAs connects a client with the given principal; elicit answers
// confirmations when not nil.
func connectAs(t *testing.T, hb Homebridge, p auth.Principal, elicit func(*mcp.ElicitRequest) string) *mcp.ClientSession {
	t.Helper()
	s := New("test", hb, Options{Principal: p, Elicitation: true})
	return connectPolicy(t, s, elicit)
}

func TestSecurityAccessoryNeedsAdminAndConfirmation(t *testing.T) {
	hb := controlHomebridge()
	control := connectAs(t, hb, auth.Principal{Name: "c", Scope: auth.ScopeControl}, nil)
	if names := toolNames(t, control); slices.Contains(names, "set_security_accessory") || !slices.Contains(names, "set_accessory") {
		t.Errorf("control tools = %v", names)
	}

	var asked string
	admin := connectAs(t, hb, auth.Principal{Name: "a", Scope: auth.ScopeAdmin}, func(req *mcp.ElicitRequest) string {
		asked = req.Params.Message
		return "decline"
	})
	res := call(t, admin, "set_security_accessory", map[string]any{"uniqueId": "k1", "characteristicType": "LockTargetState", "value": 0})
	if res.IsError || !strings.HasPrefix(text(res), "Not run:") || len(hb.writes()) != 0 {
		t.Fatalf("declined: %q, writes %v", text(res), hb.writes())
	}
	if asked != `Confirm: Unlock "Front Door"` {
		t.Errorf("question = %q", asked)
	}
}

func TestSecurityAccessoryConfirmed(t *testing.T) {
	hb := controlHomebridge()
	admin := connectAs(t, hb, auth.Principal{Name: "a", Scope: auth.ScopeAdmin}, func(*mcp.ElicitRequest) string { return "accept" })
	res := call(t, admin, "set_security_accessory", map[string]any{"uniqueId": "k1", "characteristicType": "locktargetstate", "value": "0"})
	if res.IsError {
		t.Fatalf("error: %s", text(res))
	}
	if w := hb.writes(); len(w) != 1 || w[0] != (fakeSet{"k1", "LockTargetState", int64(0)}) {
		t.Errorf("writes = %+v", w)
	}
}

func TestSecurityAccessoryRefusals(t *testing.T) {
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"uniqueId": "l1", "characteristicType": "On", "value": true}, "use set_accessory"},
		{map[string]any{"uniqueId": "k1", "characteristicType": "LockTargetState", "value": 2}, "one of 0, 1"},
		{map[string]any{"uniqueId": "k1", "characteristicType": "LockCurrentState", "value": 0}, "no writable characteristic"},
	} {
		hb := controlHomebridge()
		admin := connectAs(t, hb, auth.Principal{Name: "a", Scope: auth.ScopeAdmin}, func(*mcp.ElicitRequest) string {
			t.Errorf("%v: asked to confirm an invalid write", tc.args)
			return "accept"
		})
		res := call(t, admin, "set_security_accessory", tc.args)
		if !res.IsError || !strings.Contains(text(res), tc.want) || len(hb.writes()) != 0 {
			t.Errorf("%v: %q (writes %v), want error containing %q", tc.args, text(res), hb.writes(), tc.want)
		}
	}
}

func TestSecurityActionWords(t *testing.T) {
	door := hbui.Accessory{ServiceName: "Garage"}
	alarm := hbui.Accessory{ServiceName: "House"}
	for _, tc := range []struct {
		p    plannedWrite
		want string
	}{
		{plannedWrite{door, hbui.CharacteristicInfo{Type: "TargetDoorState"}, int64(0)}, `Open "Garage"`},
		{plannedWrite{door, hbui.CharacteristicInfo{Type: "TargetDoorState"}, int64(1)}, `Close "Garage"`},
		{plannedWrite{alarm, hbui.CharacteristicInfo{Type: "SecuritySystemTargetState"}, int64(3)}, `Disarm "House"`},
		{plannedWrite{alarm, hbui.CharacteristicInfo{Type: "SecuritySystemTargetState"}, int64(1)}, `Arm "House" in away mode`},
		{plannedWrite{alarm, hbui.CharacteristicInfo{Type: "Name"}, "x"}, `Set Name of "House" to x`},
		{plannedWrite{hbui.Accessory{ServiceName: strings.Repeat("a", 100)}, hbui.CharacteristicInfo{Type: "LockTargetState"}, int64(1)}, `Lock "` + strings.Repeat("a", 60) + `…"`},
	} {
		if got := securityAction(tc.p); got != tc.want {
			t.Errorf("securityAction = %q, want %q", got, tc.want)
		}
	}
}

func TestSetAccessoriesDryRunAndRun(t *testing.T) {
	hb := controlHomebridge()
	cs := connect(t, hb)
	args := map[string]any{"filter": map[string]any{"type": "lightbulb"}, "characteristicType": "On", "value": false, "dryRun": true}
	res := call(t, cs, "set_accessories", args)
	if res.IsError {
		t.Fatalf("dry run: %s", text(res))
	}
	var dry batchOutput
	structured(t, res, &dry)
	if !dry.DryRun || dry.WouldChange == nil || *dry.WouldChange != 2 || len(dry.Planned) != 2 || len(hb.writes()) != 0 {
		t.Fatalf("dry run = %+v, writes %v", dry, hb.writes())
	}

	args["dryRun"] = false
	res = call(t, cs, "set_accessories", args)
	var run batchOutput
	structured(t, res, &run)
	if res.IsError || run.Changed == nil || *run.Changed != 2 || *run.Failed != 0 || len(run.Results) != 2 {
		t.Fatalf("run = %+v (%s)", run, text(res))
	}
	if len(hb.writes()) != 2 {
		t.Errorf("writes = %v", hb.writes())
	}
}

func TestSetAccessoriesSkipsAndLimits(t *testing.T) {
	hb := controlHomebridge()
	cs := connect(t, hb)
	res := call(t, cs, "set_accessories", map[string]any{
		"uniqueIds": []string{"l1", "l1", "k1", "ghost", "l2"}, "characteristicType": "Brightness", "value": 50, "dryRun": true,
	})
	var out batchOutput
	structured(t, res, &out)
	if *out.WouldChange != 2 || len(out.Skipped) != 2 {
		t.Fatalf("out = %+v", out)
	}
	reasons := fmt.Sprint(out.Skipped)
	if !strings.Contains(reasons, "set_security_accessory") || !strings.Contains(reasons, "no accessory with this uniqueId") {
		t.Errorf("skipped = %v", reasons)
	}

	res = call(t, cs, "set_accessories", map[string]any{"uniqueIds": []string{"l1", "l2"}, "characteristicType": "On", "value": true, "maxTargets": 1})
	if !res.IsError || !strings.Contains(text(res), "set maxTargets to 2") {
		t.Errorf("limit: %q", text(res))
	}
	for _, bad := range []map[string]any{
		{"characteristicType": "On", "value": true},
		{"uniqueIds": []string{"l1"}, "filter": map[string]any{}, "characteristicType": "On", "value": true},
		{"uniqueIds": []string{"k1"}, "characteristicType": "LockTargetState", "value": 0},
		{"filter": map[string]any{"room": "Attic"}, "characteristicType": "On", "value": true},
	} {
		if res := call(t, cs, "set_accessories", bad); !res.IsError {
			t.Errorf("%v accepted: %s", bad, text(res))
		}
	}
	if len(hb.writes()) != 0 {
		t.Errorf("writes = %v", hb.writes())
	}
}

func TestSetAccessoriesPartialFailure(t *testing.T) {
	hb := controlHomebridge()
	echo := echoSet(hb)
	hb.setFunc = func(id, ct string, v any) (hbui.Accessory, error) {
		if id == "l2" {
			return hbui.Accessory{}, errors.New("timed out")
		}
		return echo(id, ct, v)
	}
	res := call(t, connect(t, hb), "set_accessories", map[string]any{"uniqueIds": []string{"l1", "l2"}, "characteristicType": "On", "value": true})
	var out batchOutput
	structured(t, res, &out)
	if res.IsError || *out.Changed != 1 || *out.Failed != 1 {
		t.Fatalf("out = %+v", out)
	}
}

func TestControlToolsAreAudited(t *testing.T) {
	hb := controlHomebridge()
	sink := &memorySink{}
	s := New("test", hb, Options{Principal: auth.Principal{Name: "laptop", Scope: auth.ScopeControl}, Audit: sink})
	cs := connectPolicy(t, s, nil)
	call(t, cs, "set_accessory", map[string]any{"uniqueId": "l1", "characteristicType": "On", "value": true})
	call(t, cs, "list_accessories", nil)
	if e := sink.all(); len(e) != 1 || e[0].Tool != "set_accessory" || !e[0].OK {
		t.Errorf("audit = %+v", e)
	}
}
