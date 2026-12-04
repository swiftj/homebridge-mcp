package configcheck

import (
	"encoding/json"
	"slices"
	"testing"
)

// check validates one platform block against a schema and returns the
// schema errors as "path: message".
func check(t *testing.T, schema, block string) []string {
	t.Helper()
	doc := `{"pluginAlias": "T", "pluginType": "platform", "schema": ` + schema + `}`
	env := Env{Plugins: []Plugin{{Name: "homebridge-t", Schema: json.RawMessage(doc)}}}
	res := Validate(parse(t, `{`+mainBridge+`, "platforms": [`+block+`]}`), env)
	if len(res.Warnings) != 0 {
		t.Fatalf("warnings %+v", res.Warnings)
	}
	out := []string{}
	for _, p := range res.Errors {
		if p.Rule != RuleSchema {
			t.Fatalf("unexpected %+v", p)
		}
		out = append(out, p.Message)
	}
	return out
}

func wantMessages(t *testing.T, got []string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestSchemaTypes(t *testing.T) {
	s := `{"type": "object", "properties": {
	  "host": {"type": "string"},
	  "port": {"type": "integer"},
	  "ratio": {"type": "number"},
	  "on": {"type": "boolean"},
	  "list": {"type": "array"},
	  "opts": {"type": "object"},
	  "either": {"type": ["string", "null"]},
	  "odd": {"type": "unknown-type"}
	}}`
	wantMessages(t, check(t, s, `{"platform": "T", "host": "h", "port": 1.0, "ratio": 0.5, "on": false,
	  "list": [], "opts": {}, "either": null, "odd": 1}`))
	wantMessages(t, check(t, s, `{"platform": "T", "host": 1, "port": 1.5, "ratio": "1", "on": "true",
	  "list": {}, "opts": [], "either": 2}`),
		"platforms[0].host must be a string",
		"platforms[0].port must be an integer",
		"platforms[0].ratio must be a number",
		"platforms[0].on must be a boolean",
		"platforms[0].list must be an array",
		"platforms[0].opts must be an object",
		"platforms[0].either must be a string or null",
	)
}

func TestSchemaRequiredBothStyles(t *testing.T) {
	arr := `{"type": "object", "properties": {"host": {"type": "string"}, "token": {"type": "string"}}, "required": ["host", "token"]}`
	wantMessages(t, check(t, arr, `{"platform": "T", "host": "h"}`), "platforms[0].token is required")
	old := `{"type": "object", "properties": {"host": {"type": "string", "required": true}, "opt": {"type": "string", "required": false}}}`
	wantMessages(t, check(t, old, `{"platform": "T"}`), "platforms[0].host is required")
	wantMessages(t, check(t, old, `{"platform": "T", "host": "h"}`))
}

func TestSchemaEnumRangesPatterns(t *testing.T) {
	s := `{"type": "object", "properties": {
	  "mode": {"type": "string", "enum": ["auto", "manual"]},
	  "level": {"type": "integer", "minimum": 1, "maximum": 10},
	  "temp": {"type": "number", "exclusiveMinimum": 0, "exclusiveMaximum": 100.5},
	  "old": {"type": "number", "minimum": 0, "exclusiveMinimum": true},
	  "id": {"type": "string", "pattern": "^[a-f0-9]{4}$", "minLength": 4, "maxLength": 4},
	  "look": {"type": "string", "pattern": "^(?!x).*$"},
	  "mail": {"type": "string", "format": "email"},
	  "url": {"type": "string", "format": "uri"},
	  "hostname": {"type": "string", "format": "hostname"},
	  "ip": {"type": "string", "format": "ipv4"}
	}}`
	wantMessages(t, check(t, s, `{"platform": "T", "mode": "auto", "level": 10, "temp": 100, "old": 0.1,
	  "id": "beef", "look": "xyz", "mail": "a@b.c", "url": "http://x", "hostname": "hub.local", "ip": "10.0.0.1"}`))
	wantMessages(t, check(t, s, `{"platform": "T", "mode": "Auto", "level": 0, "temp": 0, "old": 0,
	  "id": "beefy", "mail": "nope", "url": "/rel", "hostname": "bad_host", "ip": "::1"}`),
		`platforms[0].mode must be one of "auto", "manual"`,
		"platforms[0].level must be at least 1",
		"platforms[0].temp must be greater than 0",
		"platforms[0].old must be greater than 0",
		"platforms[0].id must be at most 4 characters long",
		"platforms[0].id does not match the pattern ^[a-f0-9]{4}$",
		"platforms[0].mail must be a valid email",
		"platforms[0].url must be a valid uri",
		"platforms[0].hostname must be a valid hostname",
		"platforms[0].ip must be a valid ipv4",
	)
	wantMessages(t, check(t, s, `{"platform": "T", "level": 11, "temp": 100.5}`),
		"platforms[0].level must be at most 10",
		"platforms[0].temp must be less than 100.5",
	)
}

func TestSchemaOneOfAnyOf(t *testing.T) {
	s := `{"type": "object", "properties": {
	  "kind": {"type": "string", "oneOf": [{"title": "A", "enum": ["a"]}, {"title": "B", "enum": ["b"]}]},
	  "val": {"anyOf": [{"type": "integer"}, {"type": "string", "pattern": "^[0-9]+$"}]}
	}}`
	wantMessages(t, check(t, s, `{"platform": "T", "kind": "b", "val": "12"}`))
	wantMessages(t, check(t, s, `{"platform": "T", "kind": "c", "val": "x"}`),
		"platforms[0].kind does not match any of the allowed forms",
		"platforms[0].val does not match any of the allowed forms",
	)
}

func TestSchemaNestedArraysOfObjects(t *testing.T) {
	s := `{"type": "object", "properties": {
	  "devices": {"type": "array", "minItems": 1, "maxItems": 3, "uniqueItems": true, "items": {
	    "type": "object",
	    "properties": {
	      "name": {"type": "string", "required": true},
	      "ip": {"type": "string", "format": "ipv4"},
	      "buttons": {"type": "array", "items": {"type": "object", "properties": {"id": {"type": "integer"}}, "required": ["id"]}}
	    }
	  }}
	}}`
	wantMessages(t, check(t, s, `{"platform": "T", "devices": [{"name": "a", "buttons": [{"id": 1}]}]}`))
	wantMessages(t, check(t, s, `{"platform": "T", "devices": [
	    {"name": "a", "buttons": [{"id": 1}, {}]},
	    {"ip": "x"},
	    {"name": "a", "buttons": [{"id": 1}, {}]},
	    {"name": "d"}
	  ]}`),
		"platforms[0].devices must have at most 3 items",
		"platforms[0].devices[2] repeats platforms[0].devices[0]",
		"platforms[0].devices[0].buttons[1].id is required",
		"platforms[0].devices[1].name is required",
		"platforms[0].devices[1].ip must be a valid ipv4",
		"platforms[0].devices[2].buttons[1].id is required",
	)
	wantMessages(t, check(t, s, `{"platform": "T", "devices": []}`), "platforms[0].devices must have at least 1 items")
}

func TestSchemaAdditionalPropertiesFalse(t *testing.T) {
	s := `{"type": "object", "additionalProperties": false, "properties": {
	  "host": {"type": "string"},
	  "opts": {"type": "object", "additionalProperties": false, "properties": {"a": {"type": "boolean"}}}
	}}`
	// platform, name and _bridge are always allowed at the block root.
	wantMessages(t, check(t, s, `{"platform": "T", "name": "n", "host": "h", "_bridge": {"username": "0E:00:00:00:00:01"}}`))
	wantMessages(t, check(t, s, `{"platform": "T", "extra": 1, "opts": {"a": true, "name": "x", "my key": 1}}`),
		"platforms[0].extra is not allowed",
		"platforms[0].opts.name is not allowed",
		`platforms[0].opts["my key"] is not allowed`,
	)
	// additionalProperties as a schema.
	s = `{"type": "object", "properties": {"map": {"type": "object", "additionalProperties": {"type": "integer"}}}}`
	wantMessages(t, check(t, s, `{"platform": "T", "map": {"a": 1, "b": "2"}}`), "platforms[0].map.b must be an integer")
}

func TestSchemaUnknownKeywordsIgnored(t *testing.T) {
	s := `{"type": "object", "properties": {"x": {"type": "string", "x-display": "hidden", "default": 3, "condition": {"functionBody": "return true"}, "items": [{"type": "string"}]}}}`
	wantMessages(t, check(t, s, `{"platform": "T", "x": "y"}`))
}
