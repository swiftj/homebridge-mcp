package mcpserver

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hbconfig"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

const testConfig = `{
    "bridge": {
        "name": "Homebridge",
        "username": "0E:11:22:33:44:55",
        "port": 51826,
        "pin": "031-45-154"
    },
    "platforms": [
        {
            "platform": "config",
            "name": "Config",
            "port": 8581
        },
        {
            "platform": "Hue",
            "name": "Hue",
            "host": "10.0.0.2",
            "password": "hunter2"
        },
        {
            "platform": "Camera-ffmpeg",
            "name": "Cameras",
            "cameras": []
        }
    ],
    "accessories": []
}`

const hueSchema = `{"pluginAlias":"Hue","pluginType":"platform","schema":{"type":"object","properties":{
	"name":{"type":"string","required":true},
	"host":{"type":"string"},
	"password":{"type":"string"},
	"brightness":{"type":"integer","minimum":0,"maximum":100}}}}`

func configHomebridge() *fakeHomebridge {
	return &fakeHomebridge{
		config: json.RawMessage(testConfig),
		plugins: []map[string]any{
			{"name": "homebridge-config-ui-x", "displayName": "Homebridge UI"},
			{"name": "homebridge-hue", "displayName": "Homebridge Hue"},
			{"name": "homebridge-camera-ffmpeg", "displayName": "Camera FFmpeg"},
		},
		schemas: map[string]json.RawMessage{"homebridge-hue": json.RawMessage(hueSchema)},
		aliases: map[string]hbui.PluginAlias{
			"homebridge-camera-ffmpeg": {PluginAlias: "Camera-ffmpeg", PluginType: "platform"},
			"homebridge-config-ui-x":   {PluginAlias: "config", PluginType: "platform"},
		},
	}
}

// connectWriter connects an admin session with a change history; elicit
// answers confirmations ("accept" when nil).
func connectWriter(t *testing.T, hb Homebridge, mem *memoryChanges, elicit func(*mcp.ElicitRequest) string) *mcp.ClientSession {
	t.Helper()
	if elicit == nil {
		elicit = func(*mcp.ElicitRequest) string { return "accept" }
	}
	opts := Options{Principal: auth.Principal{Name: "laptop", Scope: auth.ScopeAdmin}, Elicitation: true, Changes: mem, ReservedPorts: []int{8581}}
	return connectPolicy(t, New("test", hb, opts), elicit)
}

func saved(t *testing.T, hb *fakeHomebridge) []*hbconfig.Object {
	t.Helper()
	var out []*hbconfig.Object
	for _, op := range hb.writeOps() {
		if op.Method != "SaveConfig" {
			continue
		}
		cfg, err := hbconfig.ParseObject([]byte(op.Args[0].(string)))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, cfg)
	}
	return out
}

func block(t *testing.T, cfg *hbconfig.Object, i int) *hbconfig.Object {
	t.Helper()
	arr, _ := lastValue(cfg, "platforms").([]any)
	return arr[i].(*hbconfig.Object)
}

func redactedConfig(t *testing.T) map[string]any {
	t.Helper()
	cfg, _ := hbconfig.ParseObject([]byte(testConfig))
	b, _ := hbconfig.MarshalCompact(hbconfig.Redact(cfg))
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func TestUpdateConfigDryRunWritesNothing(t *testing.T) {
	hb, mem := configHomebridge(), &memoryChanges{}
	asked := false
	cs := connectWriter(t, hb, mem, func(*mcp.ElicitRequest) string { asked = true; return "accept" })
	cfg := redactedConfig(t)
	cfg["bridge"].(map[string]any)["name"] = "Home"
	res := call(t, cs, "update_config", map[string]any{"config": cfg, "dryRun": true})
	var out configWriteResult
	structured(t, res, &out)
	if !out.DryRun || !out.Changed || len(out.Changes) != 1 || out.Changes[0].Path != "bridge.name" {
		t.Fatalf("preview = %+v", out)
	}
	if !strings.Contains(out.Diff, `+    "name": "Home"`) && !strings.Contains(out.Diff, `+    "name": "Home",`) {
		t.Errorf("diff = %s", out.Diff)
	}
	if strings.Contains(text(res), "hunter2") {
		t.Error("preview leaks a secret")
	}
	if asked || len(hb.writeOps()) != 0 || len(mem.all()) != 0 {
		t.Errorf("dry run asked=%v ops=%v changes=%v", asked, hb.writeOps(), mem.all())
	}
}

func TestUpdateConfigRestoresSecretsAndRecords(t *testing.T) {
	hb, mem := configHomebridge(), &memoryChanges{}
	cs := connectWriter(t, hb, mem, nil)
	cfg := redactedConfig(t)
	cfg["platforms"].([]any)[1].(map[string]any)["host"] = "10.0.0.3"
	res := call(t, cs, "update_config", map[string]any{"config": cfg})
	var out configWriteResult
	structured(t, res, &out)
	writes := saved(t, hb)
	if len(writes) != 1 {
		t.Fatalf("writes = %d", len(writes))
	}
	hue := block(t, writes[0], 1)
	if lastValue(hue, "password") != "hunter2" || lastValue(hue, "host") != "10.0.0.3" {
		t.Errorf("written Hue block = %v", hue)
	}
	entries := mem.all()
	if len(entries) != 1 || out.ChangeID != entries[0].ID || !entries[0].Undoable || entries[0].Kind != changes.KindConfig || entries[0].Tool != "update_config" || entries[0].By != "laptop" {
		t.Fatalf("history = %+v, result %+v", entries, out)
	}
	if strings.Contains(entries[0].Diff, "hunter2") {
		t.Error("history diff leaks a secret")
	}
	if out.ConfigBackupID == "" || !strings.Contains(out.Note, "restart_homebridge") {
		t.Errorf("result = %+v", out)
	}
	u, err := mem.UndoData(entries[0].ID)
	if err != nil || string(u.Before) != testConfig {
		t.Errorf("undo before = %q, %v", u.Before, err)
	}
}

func TestConfigWriteRefusals(t *testing.T) {
	cfg := redactedConfig(t)
	dupPort := redactedConfig(t)
	dupPort["platforms"].([]any)[1].(map[string]any)["_bridge"] = map[string]any{"username": "0E:AA:BB:CC:DD:EE", "port": 51826}
	badSchema := redactedConfig(t)
	badSchema["platforms"].([]any)[1].(map[string]any)["brightness"] = 500
	noBridge := redactedConfig(t)
	delete(noBridge, "bridge")
	stray := redactedConfig(t)
	stray["platforms"].([]any)[2].(map[string]any)["token"] = hbconfig.Marker
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"no bridge", map[string]any{"config": noBridge}, "bridge object"},
		{"duplicate port", map[string]any{"config": dupPort}, "not be valid"},
		{"schema", map[string]any{"config": badSchema}, "not be valid"},
		{"stray marker", map[string]any{"config": stray}, "no stored value"},
		{"unchanged", map[string]any{"config": cfg}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hb, mem := configHomebridge(), &memoryChanges{}
			res := call(t, connectWriter(t, hb, mem, nil), "update_config", tc.args)
			if tc.want == "" {
				if res.IsError || !strings.Contains(text(res), "Nothing to change") {
					t.Errorf("unchanged: %s", text(res))
				}
			} else if !res.IsError || !strings.Contains(text(res), tc.want) {
				t.Errorf("%s, want error containing %q", text(res), tc.want)
			}
			if len(hb.writeOps()) != 0 || len(mem.all()) != 0 {
				t.Errorf("wrote %v", hb.writeOps())
			}
		})
	}
}

func TestConfigWriteDeclined(t *testing.T) {
	hb, mem := configHomebridge(), &memoryChanges{}
	var question string
	cs := connectWriter(t, hb, mem, func(r *mcp.ElicitRequest) string { question = r.Params.Message; return "decline" })
	res := call(t, cs, "patch_config", map[string]any{"platform": "hue", "patch": map[string]any{"host": "10.0.0.9"}})
	if res.IsError || !strings.HasPrefix(text(res), "Not run:") || len(hb.writeOps()) != 0 {
		t.Fatalf("declined: %s %v", text(res), hb.writeOps())
	}
	if question != `Confirm: Change platform "Hue" (Hue) in config.json` {
		t.Errorf("question = %q", question)
	}
}

func TestPatchConfig(t *testing.T) {
	hb, mem := configHomebridge(), &memoryChanges{}
	cs := connectWriter(t, hb, mem, nil)
	res := call(t, cs, "patch_config", map[string]any{"platform": "Hue", "patch": map[string]any{"brightness": 50, "host": nil, "password": hbconfig.Marker}})
	var out configWriteResult
	structured(t, res, &out)
	hue := block(t, saved(t, hb)[0], 1)
	if lastValue(hue, "password") != "hunter2" || lastValue(hue, "host") != nil || lastValue(hue, "brightness") != json.Number("50") {
		t.Errorf("patched block = %v", hue)
	}
	upd, _ := json.Marshal(out.Updated)
	if !strings.Contains(string(upd), hbconfig.Marker) || strings.Contains(string(upd), "hunter2") {
		t.Errorf("updated = %s", upd)
	}

	for _, bad := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"platform": "Hue", "patch": map[string]any{"platform": "Other"}}, "cannot change"},
		{map[string]any{"platform": "Nope", "patch": map[string]any{}}, "no platform block matches"},
		{map[string]any{"platform": "Hue", "accessory": "x", "patch": map[string]any{}}, "exactly one"},
		{map[string]any{"platform": "Hue", "patch": []any{1}}, "object"},
	} {
		res := call(t, cs, "patch_config", bad.args)
		if !res.IsError || !strings.Contains(text(res), bad.want) {
			t.Errorf("%v: %s", bad.args, text(res))
		}
	}
}

func TestRestoreConfig(t *testing.T) {
	hb, mem := configHomebridge(), &memoryChanges{}
	old := strings.Replace(testConfig, `"name": "Homebridge"`, `"name": "Old"`, 1)
	hb.backupContent = map[string]json.RawMessage{"1700000000000": json.RawMessage(old), "1700000000001": json.RawMessage(`{"platforms":[]}`)}
	cs := connectWriter(t, hb, mem, nil)
	res := call(t, cs, "restore_config", map[string]any{"backupId": "1700000000000"})
	var out configWriteResult
	structured(t, res, &out)
	b, _ := lastValue(saved(t, hb)[0], "bridge").(*hbconfig.Object)
	if lastValue(b, "name") != "Old" {
		t.Errorf("restored bridge = %v", b)
	}
	for id, want := range map[string]string{"1700000000001": "no bridge object", "12ab": "pattern", "999": "404"} {
		if res := call(t, cs, "restore_config", map[string]any{"backupId": id}); !res.IsError || !strings.Contains(text(res), want) {
			t.Errorf("%s: %s", id, text(res))
		}
	}
}

func TestSetPluginEnabled(t *testing.T) {
	hb, mem := configHomebridge(), &memoryChanges{}
	cs := connectWriter(t, hb, mem, nil)
	res := call(t, cs, "set_plugin_enabled", map[string]any{"name": "homebridge-hue", "enabled": false, "dryRun": true})
	var out configWriteResult
	structured(t, res, &out)
	if !out.Changed || len(out.Changes) != 1 || out.Changes[0].Path != "disabledPlugins" {
		t.Fatalf("preview = %+v", out)
	}
	call(t, cs, "set_plugin_enabled", map[string]any{"name": "homebridge-hue", "enabled": false})
	ops := hb.writeOps()
	if len(ops) != 1 || ops[0].Method != "SetPluginEnabled" || ops[0].Args[0] != "homebridge-hue" || ops[0].Args[1] != false {
		t.Errorf("ops = %v", ops)
	}
	if e := mem.all(); len(e) != 1 || e[0].Summary != "Disabled plugin homebridge-hue" {
		t.Errorf("history = %+v", e)
	}
	if res := call(t, cs, "set_plugin_enabled", map[string]any{"name": "homebridge-nope", "enabled": true}); !res.IsError || !strings.Contains(text(res), "not installed") {
		t.Errorf("not installed: %s", text(res))
	}
}

var usernameRE = regexp.MustCompile(`^0E(:[0-9A-F]{2}){5}$`)

func TestConfigureChildBridge(t *testing.T) {
	hb, mem := configHomebridge(), &memoryChanges{}
	cs := connectWriter(t, hb, mem, nil)
	call(t, cs, "configure_child_bridge", map[string]any{"platform": "Camera-ffmpeg", "enabled": true})
	writes := saved(t, hb)
	if len(writes) != 1 {
		t.Fatalf("writes = %d", len(writes))
	}
	br, _ := lastValue(block(t, writes[0], 2), "_bridge").(*hbconfig.Object)
	if br == nil || !usernameRE.MatchString(lastValue(br, "username").(string)) || lastValue(br, "port") != json.Number("51827") || lastValue(br, "name") != "Camera FFmpeg" {
		t.Fatalf("_bridge = %v", br)
	}

	res := call(t, cs, "configure_child_bridge", map[string]any{"platform": "Camera-ffmpeg", "enabled": true, "port": 51826})
	if !res.IsError || !strings.Contains(text(res), "already used") {
		t.Errorf("port clash: %s", text(res))
	}
	call(t, cs, "configure_child_bridge", map[string]any{"platform": "Camera-ffmpeg", "enabled": true, "bridgeName": "Cams"})
	br2, _ := lastValue(block(t, saved(t, hb)[1], 2), "_bridge").(*hbconfig.Object)
	if lastValue(br2, "username") != lastValue(br, "username") || lastValue(br2, "name") != "Cams" || lastValue(br2, "port") != json.Number("51827") {
		t.Errorf("updated _bridge = %v", br2)
	}
	call(t, cs, "configure_child_bridge", map[string]any{"platform": "Camera-ffmpeg", "enabled": false})
	if _, ok := lastValue(block(t, saved(t, hb)[2], 2), "_bridge").(*hbconfig.Object); ok {
		t.Error("_bridge not removed")
	}
	if res := call(t, cs, "configure_child_bridge", map[string]any{"platform": "Hue", "enabled": false}); !res.IsError || !strings.Contains(text(res), "main bridge") {
		t.Errorf("already main: %s", text(res))
	}
}

func TestValidateConfig(t *testing.T) {
	hb := configHomebridge()
	cs := connectWriter(t, hb, &memoryChanges{}, nil)
	res := call(t, cs, "validate_config", nil)
	var out struct {
		Valid     bool     `json:"valid"`
		Unchecked []string `json:"unchecked"`
	}
	structured(t, res, &out)
	if !out.Valid || len(out.Unchecked) != 1 || out.Unchecked[0] != "homebridge-camera-ffmpeg" {
		t.Errorf("current = %+v (%s)", out, text(res))
	}
	bad := redactedConfig(t)
	bad["platforms"].([]any)[1].(map[string]any)["brightness"] = "x"
	structured(t, call(t, cs, "validate_config", map[string]any{"config": bad}), &out)
	if out.Valid {
		t.Error("bad config valid")
	}
}

func TestUndo(t *testing.T) {
	hb, mem := configHomebridge(), &memoryChanges{}
	cs := connectWriter(t, hb, mem, nil)
	call(t, cs, "patch_config", map[string]any{"platform": "Hue", "patch": map[string]any{"host": "a"}})
	call(t, cs, "patch_config", map[string]any{"platform": "Hue", "patch": map[string]any{"host": "b"}})
	first, second := mem.all()[0], mem.all()[1]

	// The first change has a later one standing on it.
	res := call(t, cs, "undo_change", map[string]any{"id": first.ID})
	if !res.IsError || !strings.Contains(text(res), second.ID) {
		t.Fatalf("dependent: %s", text(res))
	}
	// Undo the last, then the first: back to the original file.
	res = call(t, cs, "undo_last_change", nil)
	var out configWriteResult
	structured(t, res, &out)
	if host := lastValue(block(t, saved(t, hb)[2], 1), "host"); host != "a" {
		t.Errorf("after undo host = %v", host)
	}
	if e, _ := mem.Get(second.ID); e.UndoneBy != out.ChangeID {
		t.Errorf("second undoneBy = %q, want %q", e.UndoneBy, out.ChangeID)
	}
	call(t, cs, "undo_change", map[string]any{"id": first.ID})
	final := saved(t, hb)[3]
	orig, _ := hbconfig.ParseObject([]byte(testConfig))
	if !hbconfig.Equal(final, orig) {
		t.Errorf("final config differs from the original")
	}
	if res := call(t, cs, "undo_change", map[string]any{"id": first.ID}); !res.IsError || !strings.Contains(text(res), "already undone") {
		t.Errorf("twice: %s", text(res))
	}

	// A change made outside homebridge-mcp blocks undo unless forced.
	hb.mu.Lock()
	hb.config = json.RawMessage(strings.Replace(testConfig, "10.0.0.2", "10.9.9.9", 1))
	hb.mu.Unlock()
	last := mem.all()[len(mem.all())-1]
	if res := call(t, cs, "undo_change", map[string]any{"id": last.ID}); !res.IsError || !strings.Contains(text(res), "outside homebridge-mcp") {
		t.Errorf("outside: %s", text(res))
	}
	if res := call(t, cs, "undo_change", map[string]any{"id": last.ID, "force": true}); res.IsError {
		t.Errorf("forced: %s", text(res))
	}
}

func TestUndoRefusesNonConfigChanges(t *testing.T) {
	hb, mem := configHomebridge(), &memoryChanges{}
	e, _ := mem.Record(changes.Entry{Tool: "restart_homebridge", Kind: changes.KindRestart, Summary: "Restarted"}, nil)
	cs := connectWriter(t, hb, mem, nil)
	if res := call(t, cs, "undo_change", map[string]any{"id": e.ID}); !res.IsError || !strings.Contains(text(res), "cannot be undone") {
		t.Errorf("restart: %s", text(res))
	}
	if res := call(t, cs, "undo_last_change", nil); !res.IsError || !strings.Contains(text(res), "no change left") {
		t.Errorf("nothing: %s", text(res))
	}
}

func TestListAndGetChanges(t *testing.T) {
	hb, mem := configHomebridge(), &memoryChanges{}
	cs := connectWriter(t, hb, mem, nil)
	call(t, cs, "patch_config", map[string]any{"platform": "Hue", "patch": map[string]any{"host": "a"}})
	_, _ = mem.Record(changes.Entry{Tool: "restart_homebridge", Kind: changes.KindRestart, Summary: "Restarted"}, nil)
	var list changeList
	structured(t, call(t, cs, "list_changes", map[string]any{"limit": 1}), &list)
	if list.Total != 2 || len(list.Changes) != 1 || list.Changes[0].Tool != "restart_homebridge" {
		t.Errorf("list = %+v", list)
	}
	structured(t, call(t, cs, "list_changes", map[string]any{"tool": "patch_config"}), &list)
	if list.Total != 1 || !list.Changes[0].Undoable {
		t.Errorf("filtered = %+v", list)
	}
	res := call(t, cs, "get_change", map[string]any{"id": list.Changes[0].ID})
	if res.IsError || !strings.Contains(text(res), `"diff"`) || strings.Contains(text(res), "hunter2") {
		t.Errorf("get = %s", text(res))
	}
	if res := call(t, cs, "get_change", map[string]any{"id": "nope"}); !res.IsError {
		t.Error("unknown id accepted")
	}

	noHistory := connectPolicy(t, New("test", hb, Options{Principal: auth.Principal{Name: "x", Scope: auth.ScopeAdmin}}), nil)
	if res := call(t, noHistory, "list_changes", nil); !res.IsError || !strings.Contains(text(res), "not available") {
		t.Errorf("no history: %s", text(res))
	}
}
