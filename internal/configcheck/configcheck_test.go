package configcheck

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/swiftj/homebridge-mcp/internal/hbconfig"
)

func parse(t *testing.T, s string) any {
	t.Helper()
	v, err := hbconfig.Parse([]byte(s))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return v
}

const mainBridge = `"bridge": {"name": "Homebridge", "username": "0E:12:34:56:78:9A", "port": 51826, "pin": "031-45-154"}`

const hueSchema = `{
  "pluginAlias": "Hue",
  "pluginType": "platform",
  "singular": true,
  "schema": {
    "type": "object",
    "properties": {
      "name": {"type": "string"},
      "host": {"type": "string", "format": "ipv4"},
      "users": {"type": "object"},
      "lights": {"type": "boolean"}
    },
    "required": ["host"]
  }
}`

const ringSchema = `{
  "pluginAlias": "Ring",
  "pluginType": "platform",
  "schema": {
    "type": "object",
    "properties": {
      "refreshToken": {"type": "string", "minLength": 10},
      "cameraStatusPollingSeconds": {"type": "integer", "minimum": 5, "maximum": 3600}
    }
  }
}`

const dummySchema = `{
  "pluginAlias": "DummySwitch",
  "pluginType": "accessory",
  "schema": {
    "type": "object",
    "properties": {
      "name": {"title": "Name", "type": "string", "required": true},
      "stateful": {"type": "boolean"}
    }
  }
}`

func realisticEnv() Env {
	return Env{
		Plugins: []Plugin{
			{Name: "homebridge-config-ui-x", Alias: "config", Type: "platform"},
			{Name: "homebridge-hue", Schema: json.RawMessage(hueSchema)},
			{Name: "homebridge-ring", Alias: "Ring", Type: "platform", Schema: json.RawMessage(ringSchema)},
			{Name: "homebridge-dummy", Schema: json.RawMessage(dummySchema)},
		},
		ReservedPorts: []int{8581, 8582},
	}
}

const realisticConfig = `{
  ` + mainBridge + `,
  "platforms": [
    {"name": "Config", "port": 8581, "platform": "config"},
    {"platform": "Hue", "name": "Hue", "host": "192.168.1.20", "users": {"001788FFFE": "abc"}},
    {"platform": "Ring", "refreshToken": "0123456789abcdef", "cameraStatusPollingSeconds": 20,
     "_bridge": {"username": "0E:AA:BB:CC:DD:01", "port": 51830, "name": "Ring Bridge"}}
  ],
  "accessories": [
    {"accessory": "DummySwitch", "name": "Night mode", "stateful": true}
  ]
}`

func TestValidRealisticConfig(t *testing.T) {
	res := Validate(parse(t, realisticConfig), realisticEnv())
	if !res.Valid || len(res.Errors) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("want valid, got %+v", res)
	}
	if res.Errors == nil || res.Warnings == nil || res.Unchecked == nil {
		t.Fatal("lists must not be nil")
	}
	b, _ := json.Marshal(res)
	if !strings.Contains(string(b), `"errors":[]`) || !strings.Contains(string(b), `"unchecked":[]`) {
		t.Fatalf("encoding: %s", b)
	}
}

// find reports whether problems hold one with path and rule.
func find(ps []Problem, path, rule string) *Problem {
	for i := range ps {
		if ps[i].Path == path && ps[i].Rule == rule {
			return &ps[i]
		}
	}
	return nil
}

func wantError(t *testing.T, res Result, path, rule string) *Problem {
	t.Helper()
	p := find(res.Errors, path, rule)
	if p == nil {
		t.Fatalf("want error %s at %q, got errors %+v", rule, path, res.Errors)
	}
	if res.Valid {
		t.Fatal("Valid with errors")
	}
	if p.Severity != SeverityError {
		t.Fatalf("severity %q", p.Severity)
	}
	return p
}

func wantWarning(t *testing.T, res Result, path, rule string) *Problem {
	t.Helper()
	p := find(res.Warnings, path, rule)
	if p == nil {
		t.Fatalf("want warning %s at %q, got warnings %+v (errors %+v)", rule, path, res.Warnings, res.Errors)
	}
	return p
}

func TestStructure(t *testing.T) {
	env := Env{Plugins: []Plugin{}}
	cases := []struct {
		cfg, path string
	}{
		{`[]`, ""},
		{`{}`, "bridge"},
		{`{"bridge": 1}`, "bridge"},
		{`{` + mainBridge + `, "platforms": {}}`, "platforms"},
		{`{` + mainBridge + `, "accessories": [1]}`, "accessories[0]"},
		{`{` + mainBridge + `, "platforms": [{"name": "x"}]}`, "platforms[0].platform"},
		{`{` + mainBridge + `, "platforms": [{"platform": ""}]}`, "platforms[0].platform"},
		{`{` + mainBridge + `, "accessories": [{"accessory": 3}]}`, "accessories[0].accessory"},
		{`{` + mainBridge + `, "disabledPlugins": "x"}`, "disabledPlugins"},
	}
	for _, c := range cases {
		res := Validate(parse(t, c.cfg), env)
		wantError(t, res, c.path, RuleStructure)
	}
	if res := Validate(nil, env); res.Valid {
		t.Fatal("nil config valid")
	}
}

func TestBridgeFields(t *testing.T) {
	env := Env{Plugins: []Plugin{}}
	res := Validate(parse(t, `{"bridge": {"name": 5, "username": "0E-12-34-56-78-9A", "port": "51826", "pin": "03145154"}}`), env)
	for _, p := range []string{"bridge.name", "bridge.username", "bridge.port", "bridge.pin"} {
		wantError(t, res, p, RuleBridge)
	}
	res = Validate(parse(t, `{"bridge": {}}`), env)
	for _, p := range []string{"bridge.name", "bridge.username", "bridge.port", "bridge.pin"} {
		if e := wantError(t, res, p, RuleBridge); e.Message != p+" is required" {
			t.Fatalf("message %q", e.Message)
		}
	}
	res = Validate(parse(t, `{"bridge": {"name": "x", "username": "0e:12:34:56:78:9a", "port": 51826.5, "pin": "031-45-154"}}`), env)
	if e := wantError(t, res, "bridge.port", RuleBridge); e.Message != "bridge.port must be an integer" {
		t.Fatalf("message %q", e.Message)
	}
	if len(res.Errors) != 1 {
		t.Fatalf("lower-case username should pass: %+v", res.Errors)
	}
}

func TestPorts(t *testing.T) {
	env := Env{Plugins: []Plugin{}, ReservedPorts: []int{8581}}
	for _, port := range []string{"80", "1024", "65536", "1e10"} {
		cfg := `{"bridge": {"name": "x", "username": "0E:12:34:56:78:9A", "port": ` + port + `, "pin": "031-45-154"}}`
		wantError(t, Validate(parse(t, cfg), env), "bridge.port", RulePortRange)
	}
	cfg := `{"bridge": {"name": "x", "username": "0E:12:34:56:78:9A", "port": 8581, "pin": "031-45-154"}}`
	wantError(t, Validate(parse(t, cfg), env), "bridge.port", RuleUniquePort)
	cfg = `{"bridge": {"name": "x", "username": "0E:12:34:56:78:9A", "port": 1025, "pin": "031-45-154"}}`
	if res := Validate(parse(t, cfg), env); !res.Valid {
		t.Fatalf("1025 is allowed: %+v", res.Errors)
	}
}

func TestUniqueness(t *testing.T) {
	cfg := `{` + mainBridge + `,
	  "platforms": [
	    {"platform": "A", "_bridge": {"username": "0e12345678 9a", "port": 51826}},
	    {"platform": "A", "_bridge": {"username": "0e:12:34:56:78:9a", "port": 51900}},
	    {"platform": "A", "_bridge": {"username": "0E:00:00:00:00:01", "port": 51900}},
	    {"platform": "A", "_bridge": {"username": "0E:00:00:00:00:02"}},
	    {"platform": "A", "_bridge": {"username": "0E:00:00:00:00:03"}}
	  ]}`
	res := Validate(parse(t, cfg), Env{Plugins: []Plugin{{Name: "homebridge-a", Alias: "A"}}, ReservedPorts: []int{8581}})
	wantError(t, res, "platforms[0]._bridge.username", RuleChildBridge)
	wantError(t, res, "platforms[0]._bridge.port", RuleUniquePort)
	e := wantError(t, res, "platforms[1]._bridge.username", RuleUniqueUsername)
	if e.Message != "platforms[1]._bridge.username is already used by bridge" {
		t.Fatalf("message %q", e.Message)
	}
	e = wantError(t, res, "platforms[2]._bridge.port", RuleUniquePort)
	if !strings.Contains(e.Message, "platforms[1]._bridge") {
		t.Fatalf("message %q", e.Message)
	}
	if len(res.Errors) != 4 {
		t.Fatalf("absent child ports must not clash: %+v", res.Errors)
	}
}

func TestChildBridge(t *testing.T) {
	env := Env{Plugins: []Plugin{{Name: "homebridge-a", Alias: "A"}}}
	cfg := `{` + mainBridge + `, "platforms": [
	  {"platform": "A", "_bridge": true},
	  {"platform": "A", "_bridge": {"port": 52000}},
	  {"platform": "A", "_bridge": {"username": "0E:00:00:00:00:01", "name": 3, "pin": "1", "port": "x"}},
	  {"platform": "A", "_bridge": {"username": "0E:00:00:00:00:02", "port": 70000}}
	]}`
	res := Validate(parse(t, cfg), env)
	wantError(t, res, "platforms[0]._bridge", RuleChildBridge)
	wantError(t, res, "platforms[1]._bridge.username", RuleChildBridge)
	wantError(t, res, "platforms[2]._bridge.name", RuleChildBridge)
	wantError(t, res, "platforms[2]._bridge.pin", RuleChildBridge)
	wantError(t, res, "platforms[2]._bridge.port", RuleChildBridge)
	wantError(t, res, "platforms[3]._bridge.port", RulePortRange)
	// Without a schema, the block is unchecked.
	if !slices.Equal(res.Unchecked, []string{"homebridge-a"}) {
		t.Fatalf("unchecked %v", res.Unchecked)
	}
}

func TestReferences(t *testing.T) {
	env := Env{Plugins: []Plugin{
		{Name: "homebridge-a", Alias: "Alpha", Type: "platform"},
		{Name: "@scope/homebridge-b", Alias: "Beta", Type: "accessory"},
		{Name: "homebridge-c"}, // alias unknown
	}}
	cfg := `{` + mainBridge + `,
	  "platforms": [
	    {"platform": "alpha"},
	    {"platform": "Beta"},
	    {"platform": "homebridge-a.Alpha"},
	    {"platform": "homebridge-c.Gamma"},
	    {"platform": "Gamma"},
	    {"platform": "CONFIG"}
	  ],
	  "accessories": [
	    {"accessory": "Beta"},
	    {"accessory": "@scope/homebridge-b.Beta"},
	    {"accessory": "Alpha"}
	  ]}`
	res := Validate(parse(t, cfg), env)
	e := wantError(t, res, "platforms[1].platform", RuleUnknownPlugin)
	if e.Message != `platforms[1].platform "Beta" names no installed platform plugin` {
		t.Fatalf("message %q", e.Message)
	}
	wantError(t, res, "platforms[4].platform", RuleUnknownPlugin)
	wantError(t, res, "accessories[2].accessory", RuleUnknownPlugin)
	if len(res.Errors) != 3 {
		t.Fatalf("errors %+v", res.Errors)
	}
	want := []string{"@scope/homebridge-b", "homebridge-a", "homebridge-c"}
	if !slices.Equal(res.Unchecked, want) {
		t.Fatalf("unchecked %v, want %v", res.Unchecked, want)
	}
}

func TestSchemaAliasFromSchema(t *testing.T) {
	// Alias and Type empty: taken from the schema's pluginAlias/pluginType.
	env := Env{Plugins: []Plugin{{Name: "homebridge-dummy", Schema: json.RawMessage(dummySchema)}}}
	res := Validate(parse(t, `{`+mainBridge+`, "accessories": [{"accessory": "dummyswitch"}], "platforms": [{"platform": "DummySwitch"}]}`), env)
	wantError(t, res, "accessories[0].name", RuleSchema)
	wantError(t, res, "platforms[0].platform", RuleUnknownPlugin)
}

func TestNameAliasFormUsesSchema(t *testing.T) {
	env := Env{Plugins: []Plugin{{Name: "homebridge-hue", Schema: json.RawMessage(hueSchema)}}}
	res := Validate(parse(t, `{`+mainBridge+`, "platforms": [{"platform": "homebridge-hue.Hue"}, {"platform": "homebridge-hue.Other"}]}`), env)
	wantError(t, res, "platforms[0].host", RuleSchema)
	if len(res.Errors) != 1 {
		t.Fatalf("other alias must not be schema-checked: %+v", res.Errors)
	}
	if !slices.Equal(res.Unchecked, []string{"homebridge-hue"}) {
		t.Fatalf("unchecked %v", res.Unchecked)
	}
}

func TestDisabledPlugins(t *testing.T) {
	env := realisticEnv()
	cfg := strings.Replace(realisticConfig, `"accessories"`, `"disabledPlugins": ["homebridge-ring", "homebridge-dummy"], "accessories"`, 1)
	res := Validate(parse(t, cfg), env)
	if !res.Valid {
		t.Fatalf("warnings only: %+v", res.Errors)
	}
	w := wantWarning(t, res, "platforms[2]", RuleDisabledPlugin)
	if w.Severity != SeverityWarning || w.Message != "platforms[2] belongs to homebridge-ring, which is disabled" {
		t.Fatalf("warning %+v", w)
	}
	wantWarning(t, res, "accessories[0]", RuleDisabledPlugin)
	if len(res.Warnings) != 2 {
		t.Fatalf("warnings %+v", res.Warnings)
	}
}

func TestPluginsUnknown(t *testing.T) {
	cfg := `{` + mainBridge + `, "disabledPlugins": ["homebridge-x"],
	  "platforms": [{"platform": "Whatever", "port": "not checked"}, {"platform": "homebridge-x.X"},
	    {"platform": "Y", "_bridge": {"username": "bad"}}]}`
	res := Validate(parse(t, cfg), Env{})
	if !slices.Equal(res.Unchecked, []string{"*"}) {
		t.Fatalf("unchecked %v", res.Unchecked)
	}
	wantError(t, res, "platforms[2]._bridge.username", RuleChildBridge)
	wantWarning(t, res, "platforms[1]", RuleDisabledPlugin)
	if len(res.Errors) != 1 {
		t.Fatalf("errors %+v", res.Errors)
	}
}

func TestMalformedSchema(t *testing.T) {
	for _, schema := range []string{
		`{"pluginAlias": "M", "schema": {"type": "object", "properties": []}}`,
		`{"pluginAlias": "M", "schema": {"properties": {"a": {"minimum": "1"}}}}`,
		`{"pluginAlias": "M", "schema": {"properties": {"a": {"required": "yes"}}}}`,
		`{"pluginAlias": "M", "schema": 5}`,
		`[1]`,
		`{not json`,
	} {
		env := Env{Plugins: []Plugin{{Name: "homebridge-m", Alias: "M", Schema: json.RawMessage(schema)}}}
		res := Validate(parse(t, `{`+mainBridge+`, "platforms": [{"platform": "M", "a": 1}]}`), env)
		if !res.Valid {
			t.Fatalf("%s: errors %+v", schema, res.Errors)
		}
		wantWarning(t, res, "platforms[0]", RuleSchema)
		if !slices.Equal(res.Unchecked, []string{"homebridge-m"}) {
			t.Fatalf("%s: unchecked %v", schema, res.Unchecked)
		}
	}
	// A schema document without "schema" is structure-only, no warning.
	env := Env{Plugins: []Plugin{{Name: "homebridge-m", Alias: "M", Schema: json.RawMessage(`{"pluginAlias": "M", "customUi": true}`)}}}
	res := Validate(parse(t, `{`+mainBridge+`, "platforms": [{"platform": "M"}]}`), env)
	if len(res.Warnings) != 0 || !slices.Equal(res.Unchecked, []string{"homebridge-m"}) {
		t.Fatalf("%+v", res)
	}
}

func TestSingular(t *testing.T) {
	cfg := `{` + mainBridge + `, "platforms": [
	  {"platform": "Hue", "host": "10.0.0.1"},
	  {"platform": "Hue", "host": "10.0.0.2"},
	  {"platform": "Ring"}, {"platform": "Ring"}
	]}`
	res := Validate(parse(t, cfg), realisticEnv())
	e := wantError(t, res, "platforms[1]", RuleSchema)
	if e.Message != "platforms[1] is another block of homebridge-hue, which allows only one" {
		t.Fatalf("message %q", e.Message)
	}
	if len(res.Errors) != 1 {
		t.Fatalf("errors %+v", res.Errors)
	}
}

func TestDocumentOrder(t *testing.T) {
	cfg := `{
	  "platforms": [{"platform": "Nope"}],
	  "bridge": {"name": "x", "username": "bad", "port": 51826, "pin": "031-45-154"},
	  "accessories": [{"accessory": "Nope"}]
	}`
	res := Validate(parse(t, cfg), Env{Plugins: []Plugin{}})
	var paths []string
	for _, p := range res.Errors {
		paths = append(paths, p.Path)
	}
	want := []string{"platforms[0].platform", "bridge.username", "accessories[0].accessory"}
	if !slices.Equal(paths, want) {
		t.Fatalf("order %v, want %v", paths, want)
	}
}

func TestDuplicateKeysLastWins(t *testing.T) {
	cfg := `{"bridge": {"name": "x"}, ` + mainBridge + `, "platforms": 5, "platforms": []}`
	if res := Validate(parse(t, cfg), Env{Plugins: []Plugin{}}); !res.Valid {
		t.Fatalf("errors %+v", res.Errors)
	}
}

func TestCap(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{` + mainBridge + `, "disabledPlugins": ["homebridge-a"], "platforms": [`)
	for i := range 300 {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"platform": "Missing%d"}, {"platform": "A"}`, i)
	}
	b.WriteString(`]}`)
	res := Validate(parse(t, b.String()), Env{Plugins: []Plugin{{Name: "homebridge-a", Alias: "A"}}})
	if len(res.Errors) != 200 || len(res.Warnings) != 200 {
		t.Fatalf("errors %d warnings %d", len(res.Errors), len(res.Warnings))
	}
	if res.Errors[0].Path != "platforms[0].platform" || res.Errors[199].Path != "platforms[398].platform" {
		t.Fatalf("first %q last %q", res.Errors[0].Path, res.Errors[199].Path)
	}
}

func TestKeyPath(t *testing.T) {
	cases := map[[2]string]string{
		{"", "bridge"}:                   "bridge",
		{"platforms[0]", "my key"}:       `platforms[0]["my key"]`,
		{"platforms[0]", "$ok_1"}:        "platforms[0].$ok_1",
		{"platforms[0]", "1st"}:          `platforms[0]["1st"]`,
		{"", "a<b"}:                      `["a<b"]`,
		{"platforms[0]", `quote"inside`}: `platforms[0]["quote\"inside"]`,
	}
	for in, want := range cases {
		if got := keyPath(in[0], in[1]); got != want {
			t.Errorf("keyPath(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}
