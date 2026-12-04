package mcpserver

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/scenes"
)

var sceneTools = []string{"delete_scene", "list_scenes", "run_scene", "save_scene"}

func sceneStore(t *testing.T) *scenes.Store {
	t.Helper()
	s, err := scenes.Open(filepath.Join(t.TempDir(), "scenes.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sceneHomebridge() *fakeHomebridge {
	lamp := lightAccessory("l1", "Desk Lamp", true, 40)
	lamp.ServiceCharacteristics = append(lamp.ServiceCharacteristics,
		hbui.CharacteristicInfo{Type: "Identify", Format: "bool", CanWrite: ptr(true), Value: false},
		hbui.CharacteristicInfo{Type: "AdaptiveLightingControl", Format: "tlv8", CanWrite: ptr(true), Value: "AQID"},
		hbui.CharacteristicInfo{Type: "ConfiguredName", Format: "string", CanWrite: ptr(true), Value: "Desk"},
	)
	hb := &fakeHomebridge{accessories: []hbui.Accessory{
		lamp,
		lightAccessory("l2", "Ceiling", false, 80),
		lockAccessory("k1", "Front Door"),
	}}
	hb.setFunc = echoSet(hb)
	return hb
}

type sceneSession struct {
	cs    *mcp.ClientSession
	asked []string
}

func connectScenes(t *testing.T, hb Homebridge, store *scenes.Store, history ChangeLog, scope auth.Scope) *sceneSession {
	t.Helper()
	o := &sceneSession{}
	s := New("test", hb, Options{
		Principal:   auth.Principal{Name: "tok", Scope: scope},
		Elicitation: true,
		Changes:     history,
		Scenes:      store,
	})
	o.cs = connectPolicy(t, s, func(req *mcp.ElicitRequest) string {
		o.asked = append(o.asked, req.Params.Message)
		return "accept"
	})
	return o
}

func TestSceneToolsByScope(t *testing.T) {
	if names := toolNames(t, connect(t, &fakeHomebridge{})); slices.ContainsFunc(sceneTools, func(n string) bool { return slices.Contains(names, n) }) {
		t.Errorf("scene tools without a store: %v", names)
	}
	store := sceneStore(t)
	for scope, want := range map[auth.Scope][]string{
		auth.ScopeRead:    {"list_scenes"},
		auth.ScopeControl: {"list_scenes", "run_scene"},
		auth.ScopeAdmin:   sceneTools,
	} {
		names := toolNames(t, connectScenes(t, &fakeHomebridge{}, store, nil, scope).cs)
		var got []string
		for _, n := range names {
			if slices.Contains(sceneTools, n) {
				got = append(got, n)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%v: scene tools = %v, want %v", scope, got, want)
		}
	}
	cs := connectScenes(t, &fakeHomebridge{}, store, nil, auth.ScopeAdmin).cs
	wantReadOnly(t, toolByName(t, cs, "list_scenes"), true)
	if tool := toolByName(t, cs, "delete_scene"); tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint {
		t.Error("delete_scene is not destructive")
	}
}

func TestSaveScene(t *testing.T) {
	hb := sceneHomebridge()
	store := sceneStore(t)
	history := &memoryChanges{}
	o := connectScenes(t, hb, store, history, auth.ScopeAdmin)

	var dry saveSceneOutput
	structured(t, call(t, o.cs, "save_scene", map[string]any{"name": "  Evening ", "uniqueIds": []string{"l1", "l2", "k1", "nope", "l1"}, "dryRun": true}), &dry)
	if !dry.DryRun || dry.Name != "Evening" || len(dry.Actions) != 4 || dry.Replaces || len(store.List()) != 0 {
		t.Fatalf("dry = %+v", dry)
	}
	if a := dry.Actions[0]; a.UniqueID != "l1" || a.CharacteristicType != "On" || a.Value != true {
		t.Errorf("action 0 = %+v", a)
	}
	if a := dry.Actions[1]; a.CharacteristicType != "Brightness" || a.Value != 40.0 {
		t.Errorf("action 1 = %+v", a)
	}
	reasons := map[string]string{}
	for _, s := range dry.Skipped {
		reasons[s.UniqueID+"/"+s.CharacteristicType] = s.Reason
	}
	if len(dry.Skipped) != 2 || !strings.Contains(reasons["k1/"], "never captured") || reasons["nope/"] != "no accessory with this uniqueId" {
		t.Errorf("skipped = %+v", dry.Skipped)
	}

	// Named characteristics: identity and binary ones are reported.
	structured(t, call(t, o.cs, "save_scene", map[string]any{"name": "x", "uniqueIds": []string{"l1"},
		"characteristics": []string{"on", "identify", "AdaptiveLightingControl", "Hue"}, "dryRun": true}), &dry)
	if len(dry.Actions) != 1 || len(dry.Skipped) != 3 {
		t.Errorf("named = %+v", dry)
	}

	var out saveSceneOutput
	structured(t, call(t, o.cs, "save_scene", map[string]any{"name": "Evening", "uniqueIds": []string{"l1", "l2"}}), &out)
	if out.Created == nil || out.Created.ID != "evening" || len(out.Created.Actions) != 4 || out.Replaces || out.ChangeID == "" {
		t.Fatalf("out = %+v", out)
	}
	e := onlyEntry(t, history)
	if e.Kind != changes.KindScene || !e.Undoable || e.Tool != "save_scene" || e.Summary != `Saved scene "Evening" (4 actions)` {
		t.Errorf("entry = %+v", e)
	}
	if len(o.asked) != 0 {
		t.Errorf("save asked %q", o.asked)
	}

	structured(t, call(t, o.cs, "save_scene", map[string]any{"name": "EVENING", "uniqueIds": []string{"l2"}, "characteristics": []string{"On"}}), &out)
	if !out.Replaces || out.Created.ID != "evening" || out.Created.Name != "EVENING" || len(store.List()) != 1 {
		t.Errorf("replace = %+v", out)
	}

	wantError(t, call(t, o.cs, "save_scene", map[string]any{"name": "Door", "uniqueIds": []string{"k1"}}),
		`Error saving scene: nothing to capture from these accessories; `+untrusted("accessories", `"Front Door": a lock, garage door or security system; these are never captured`))
	if len(hb.writes()) != 0 {
		t.Errorf("saving wrote %+v", hb.writes())
	}
}

func TestRunScene(t *testing.T) {
	hb := sceneHomebridge()
	store := sceneStore(t)
	if _, _, err := store.Save("Evening", []scenes.Action{
		{UniqueID: "l1", CharacteristicType: "On", Value: false},
		{UniqueID: "l2", CharacteristicType: "brightness", Value: 30.0},
		{UniqueID: "gone", CharacteristicType: "On", Value: true},
		{UniqueID: "l1", CharacteristicType: "Brightness", Value: 250.0},
	}); err != nil {
		t.Fatal(err)
	}
	cs := connectScenes(t, hb, store, nil, auth.ScopeControl).cs
	wantError(t, call(t, cs, "run_scene", map[string]any{"scene": "Morning"}),
		`Error running scene: no scene "Morning"; scenes: `+untrusted("scenes", `"Evening" (evening)`))

	var out runSceneOutput
	structured(t, call(t, cs, "run_scene", map[string]any{"scene": "evening"}), &out)
	if out.OK || out.SceneID != "evening" || len(out.Results) != 4 {
		t.Fatalf("out = %+v", out)
	}
	if r := out.Results[1]; !r.OK || r.CharacteristicType != "Brightness" || r.Value != 30.0 || r.ServiceName != "Ceiling" {
		t.Errorf("result 1 = %+v", r)
	}
	if r := out.Results[2]; r.OK || !strings.Contains(r.Error, "no accessory") {
		t.Errorf("result 2 = %+v", r)
	}
	if r := out.Results[3]; r.OK || r.Error == "" {
		t.Errorf("result 3 = %+v", r)
	}
	if w := hb.writes(); len(w) != 2 || w[0].UniqueID != "l1" || w[1].Type != "Brightness" {
		t.Errorf("writes = %+v", w)
	}
	sc, _ := store.Get("evening")
	if sc.LastRun == nil || sc.LastRun.OK || sc.LastRun.Trigger != scenes.TriggerManual {
		t.Errorf("lastRun = %+v", sc.LastRun)
	}

	// A failing write does not stop the next one.
	hb.setFunc = func(id, ct string, v any) (hbui.Accessory, error) {
		if id == "l1" {
			return hbui.Accessory{}, errors.New("device offline")
		}
		return echoSet(hb)(id, ct, v)
	}
	if _, _, err := store.Save("Two", []scenes.Action{{UniqueID: "l1", CharacteristicType: "On", Value: true}, {UniqueID: "l2", CharacteristicType: "On", Value: true}}); err != nil {
		t.Fatal(err)
	}
	structured(t, call(t, cs, "run_scene", map[string]any{"scene": "two"}), &out)
	if out.OK || out.Results[0].Error != "device offline" || !out.Results[1].OK {
		t.Errorf("partial = %+v", out)
	}

	// A security write anywhere refuses the whole scene.
	if _, _, err := store.Save("Leave", []scenes.Action{{UniqueID: "l2", CharacteristicType: "On", Value: false}, {UniqueID: "k1", CharacteristicType: "LockTargetState", Value: 1.0}}); err != nil {
		t.Fatal(err)
	}
	before := len(hb.writes())
	res := call(t, cs, "run_scene", map[string]any{"scene": "Leave"})
	if !res.IsError || !strings.Contains(text(res), "refused whole") || len(hb.writes()) != before {
		t.Errorf("security scene: %s, writes %+v", text(res), hb.writes()[before:])
	}
}

func TestDeleteAndUndoScenes(t *testing.T) {
	hb := sceneHomebridge()
	store := sceneStore(t)
	history := &memoryChanges{}
	o := connectScenes(t, hb, store, history, auth.ScopeAdmin)

	var saved saveSceneOutput
	structured(t, call(t, o.cs, "save_scene", map[string]any{"name": "Evening", "uniqueIds": []string{"l1"}}), &saved)
	firstSave := saved.ChangeID

	var dry deleteSceneOutput
	structured(t, call(t, o.cs, "delete_scene", map[string]any{"scene": "Evening", "dryRun": true}), &dry)
	if !dry.DryRun || dry.Scene == nil || len(store.List()) != 1 || len(o.asked) != 0 {
		t.Fatalf("dry = %+v", dry)
	}
	var del deleteSceneOutput
	structured(t, call(t, o.cs, "delete_scene", map[string]any{"scene": "evening"}), &del)
	if del.Deleted == nil || len(store.List()) != 0 || len(o.asked) != 1 || o.asked[0] != `Confirm: Delete scene "Evening" (2 actions)` {
		t.Fatalf("delete = %+v, asked %q", del, o.asked)
	}

	// Undo the delete: the scene is back.
	var undo configWriteResult
	structured(t, call(t, o.cs, "undo_last_change", map[string]any{"dryRun": true}), &undo)
	if !undo.DryRun || !undo.Changed || !strings.Contains(undo.Diff, "Evening") || len(store.List()) != 0 {
		t.Fatalf("undo dry = %+v", undo)
	}
	structured(t, call(t, o.cs, "undo_last_change", nil), &undo)
	if sc, ok := store.Get("evening"); !ok || len(sc.Actions) != 2 || undo.ChangeID == "" {
		t.Fatalf("undo = %+v", undo)
	}
	if e, _ := history.Get(del.ChangeID); e.UndoneBy != undo.ChangeID {
		t.Errorf("delete entry = %+v", e)
	}

	// Save it again with other actions: the first save cannot be undone
	// while that later change stands...
	structured(t, call(t, o.cs, "save_scene", map[string]any{"name": "Evening", "uniqueIds": []string{"l1"}, "characteristics": []string{"On"}}), &saved)
	res := call(t, o.cs, "undo_change", map[string]any{"id": firstSave})
	if !res.IsError || !strings.Contains(text(res), "was changed after change") {
		t.Errorf("conflict: %s", text(res))
	}
	// ...unless forced: undoing a creation removes the scene.
	structured(t, call(t, o.cs, "undo_change", map[string]any{"id": firstSave, "force": true}), &undo)
	if len(store.List()) != 0 {
		t.Errorf("forced undo left %+v", store.List())
	}

	// Undoing that undo brings back the scene as it was just before it.
	structured(t, call(t, o.cs, "undo_change", map[string]any{"id": undo.ChangeID}), &undo)
	if sc, ok := store.Get("evening"); !ok || len(sc.Actions) != 1 {
		t.Errorf("undo of undo: %+v", sc)
	}
}

func TestSceneResource(t *testing.T) {
	store := sceneStore(t)
	if _, _, err := store.Save("Movie Night", []scenes.Action{{UniqueID: "l1", CharacteristicType: "On", Value: false}}); err != nil {
		t.Fatal(err)
	}
	cs := connectScenes(t, sceneHomebridge(), store, nil, auth.ScopeRead).cs
	res, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "homebridge://scene/movie-night"})
	if err != nil || len(res.Contents) != 1 || !strings.Contains(res.Contents[0].Text, `"name":"Movie Night"`) {
		t.Fatalf("read = %+v, %v", res, err)
	}
	if _, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "homebridge://scene/nope"}); err == nil || !strings.Contains(err.Error(), "no scene") {
		t.Errorf("unknown scene: %v", err)
	}
	if got := complete(t, cs, "homebridge://scene/{id}", "id", "movie"); !slices.Equal(got.Values, []string{"movie-night"}) {
		t.Errorf("completion = %+v", got)
	}
}
