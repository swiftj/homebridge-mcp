package hbconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func mustParse(t *testing.T, s string) any {
	t.Helper()
	v, err := Parse([]byte(s))
	if err != nil {
		t.Fatalf("Parse(%s): %v", s, err)
	}
	return v
}

func compact(t *testing.T, v any) string {
	t.Helper()
	b, err := MarshalCompact(v)
	if err != nil {
		t.Fatalf("MarshalCompact: %v", err)
	}
	return string(b)
}

// restoreCurrent is a stored config with secrets in the places Redact
// knows about.
const restoreCurrent = `{
  "bridge": {"name": "HB", "username": "0E:12:34:56:78:9A", "pin": "031-45-154"},
  "accessories": [
    {"accessory": "HttpSwitch", "name": "Fan", "onUrl": "http://admin:hunter2@10.0.0.2/on",
     "credentials": {"user": "admin", "realm": "home"}}
  ],
  "platforms": [
    {"platform": "Ring", "name": "Ring", "refreshToken": "rt-1"},
    {"platform": "Hue", "name": "Upstairs", "password": "up-pw"},
    {"platform": "Hue", "name": "Downstairs", "password": "down-pw"},
    {"platform": "Plain", "apiKey": "", "label": "Fan", "note": "__REDACTED__", "password": "__REDACTED__"}
  ],
  "users": [{"login": "a", "password": "pa"}, {"login": "b", "password": "pb"}]
}`

func TestRestore(t *testing.T) {
	tests := []struct {
		name     string
		current  string
		proposed string
		want     string
		bad      []string
	}{
		{
			name:     "round trip of Redact",
			current:  restoreCurrent,
			proposed: "", // Redact(current)
			want:     restoreCurrent,
		},
		{
			name:     "nothing redacted",
			current:  `{"a": 1, "password": "x"}`,
			proposed: `{"a": 2, "password": "y"}`,
			want:     `{"a": 2, "password": "y"}`,
		},
		{
			name:     "reordered platforms",
			current:  `{"platforms": [{"platform": "A", "password": "pa"}, {"platform": "B", "token": "tb"}]}`,
			proposed: `{"platforms": [{"platform": "B", "token": "__REDACTED__"}, {"platform": "A", "password": "__REDACTED__"}]}`,
			want:     `{"platforms": [{"platform": "B", "token": "tb"}, {"platform": "A", "password": "pa"}]}`,
		},
		{
			name:     "inserted platform",
			current:  `{"platforms": [{"platform": "A", "password": "pa"}, {"platform": "B", "token": "tb"}]}`,
			proposed: `{"platforms": [{"platform": "New", "name": "n"}, {"platform": "A", "password": "__REDACTED__"}, {"platform": "B", "token": "__REDACTED__"}]}`,
			want:     `{"platforms": [{"platform": "New", "name": "n"}, {"platform": "A", "password": "pa"}, {"platform": "B", "token": "tb"}]}`,
		},
		{
			name:     "same platform type told apart by name",
			current:  `{"platforms": [{"platform": "Hue", "name": "Up", "password": "u"}, {"platform": "Hue", "name": "Down", "password": "d"}]}`,
			proposed: `{"platforms": [{"platform": "Hue", "name": "Down", "password": "__REDACTED__"}, {"platform": "Hue", "name": "Up", "password": "__REDACTED__"}]}`,
			want:     `{"platforms": [{"platform": "Hue", "name": "Down", "password": "d"}, {"platform": "Hue", "name": "Up", "password": "u"}]}`,
		},
		{
			name:     "identity added on one side still matches",
			current:  `{"platforms": [{"platform": "Hue", "password": "u"}]}`,
			proposed: `{"platforms": [{"platform": "Hue", "name": "Now named", "password": "__REDACTED__"}]}`,
			want:     `{"platforms": [{"platform": "Hue", "name": "Now named", "password": "u"}]}`,
		},
		{
			name:     "same identity twice prefers the same index",
			current:  `{"platforms": [{"platform": "X", "token": "t0"}, {"platform": "X", "token": "t1"}]}`,
			proposed: `{"platforms": [{"platform": "X", "token": "__REDACTED__"}, {"platform": "X", "token": "__REDACTED__"}]}`,
			want:     `{"platforms": [{"platform": "X", "token": "t0"}, {"platform": "X", "token": "t1"}]}`,
		},
		{
			name:     "same identity: the same index first, then the first unused",
			current:  `{"platforms": [{"platform": "Y"}, {"platform": "X", "token": "t1"}, {"platform": "X", "token": "t2"}]}`,
			proposed: `{"platforms": [{"platform": "X", "token": "__REDACTED__"}, {"platform": "X", "token": "__REDACTED__"}]}`,
			want:     `{"platforms": [{"platform": "X", "token": "t2"}, {"platform": "X", "token": "t1"}]}`,
		},
		{
			name:     "duplicated entry has no second counterpart",
			current:  `{"platforms": [{"platform": "X", "token": "t1"}]}`,
			proposed: `{"platforms": [{"platform": "X", "token": "__REDACTED__"}, {"platform": "X", "token": "__REDACTED__"}]}`,
			bad:      []string{"platforms[1].token"},
		},
		{
			name:     "renamed entry is not matched",
			current:  `{"platforms": [{"platform": "Hue", "name": "Up", "password": "u"}]}`,
			proposed: `{"platforms": [{"platform": "Hue", "name": "Attic", "password": "__REDACTED__"}]}`,
			bad:      []string{"platforms[0].password"},
		},
		{
			name:     "elements without identity match by index",
			current:  `{"users": [{"login": "a", "password": "pa"}, {"login": "b", "password": "pb"}]}`,
			proposed: `{"users": [{"login": "a2", "password": "__REDACTED__"}, {"login": "b", "password": "__REDACTED__"}, {"login": "c", "password": "__REDACTED__"}]}`,
			bad:      []string{"users[2].password"},
		},
		{
			name:     "no positional match against an identified element",
			current:  `{"list": [{"platform": "A", "password": "pa"}]}`,
			proposed: `{"list": [{"password": "__REDACTED__"}]}`,
			bad:      []string{"list[0].password"},
		},
		{
			name:     "inline secret in a string array",
			current:  `{"urls": ["http://x", "mqtt://u:p@host"]}`,
			proposed: `{"urls": ["http://x", "__REDACTED__"]}`,
			want:     `{"urls": ["http://x", "mqtt://u:p@host"]}`,
		},
		{
			name:     "secret object restored whole",
			current:  `{"credentials": {"user": "admin", "realm": "home"}}`,
			proposed: `{"credentials": "__REDACTED__"}`,
			want:     `{"credentials": {"user": "admin", "realm": "home"}}`,
		},
		{
			name:     "marker inside an expanded secret object",
			current:  `{"credentials": {"user": "admin", "realm": "home"}}`,
			proposed: `{"credentials": {"user": "__REDACTED__", "realm": "home"}}`,
			bad:      []string{"credentials.user"},
		},
		{
			name:     "marker inside a secret object even under a secret key",
			current:  `{"credentials": {"password": "p", "list": ["mqtt://u:p@h"]}}`,
			proposed: `{"credentials": {"password": "__REDACTED__", "list": ["__REDACTED__"]}}`,
			bad:      []string{"credentials.password", "credentials.list[0]"},
		},
		{
			name:     "literal marker inside a secret object is kept",
			current:  `{"credentials": {"user": "__REDACTED__"}}`,
			proposed: `{"credentials": {"user": "__REDACTED__", "realm": "x"}}`,
			want:     `{"credentials": {"user": "__REDACTED__", "realm": "x"}}`,
		},
		{
			name:     "marker with no counterpart",
			current:  `{"platforms": [{"platform": "A"}]}`,
			proposed: `{"platforms": [{"platform": "A", "password": "__REDACTED__"}, {"platform": "B", "token": "__REDACTED__"}], "x": "__REDACTED__"}`,
			bad:      []string{"platforms[0].password", "platforms[1].token", "x"},
		},
		{
			name:     "marker where the current value is not secret",
			current:  `{"name": "Fan", "port": 1, "password": "", "token": null, "pin": false, "url": "http://h/x"}`,
			proposed: `{"name": "__REDACTED__", "port": "__REDACTED__", "password": "__REDACTED__", "token": "__REDACTED__", "pin": "__REDACTED__", "url": "__REDACTED__"}`,
			bad:      []string{"name", "port", "password", "token", "pin", "url"},
		},
		{
			name:     "marker where current has an object, not secret-named",
			current:  `{"options": {"a": 1}}`,
			proposed: `{"options": "__REDACTED__"}`,
			bad:      []string{"options"},
		},
		{
			name:     "literal marker stored",
			current:  `{"password": "__REDACTED__", "note": "__REDACTED__"}`,
			proposed: `{"password": "__REDACTED__", "note": "__REDACTED__"}`,
			want:     `{"password": "__REDACTED__", "note": "__REDACTED__"}`,
		},
		{
			name:     "quoted key in error path",
			current:  `{"my key": {}}`,
			proposed: `{"my key": {"password": "__REDACTED__"}}`,
			bad:      []string{`["my key"].password`},
		},
		{
			name:     "root marker",
			current:  `"mqtt://u:p@host"`,
			proposed: `"__REDACTED__"`,
			want:     `"mqtt://u:p@host"`,
		},
		{
			name:     "root marker with no secret",
			current:  `{"a": 1}`,
			proposed: `"__REDACTED__"`,
			bad:      []string{""},
		},
		{
			name:     "key order and duplicates of proposed kept",
			current:  `{"b": 1, "token": "t"}`,
			proposed: `{"token": "__REDACTED__", "a": 2, "a": 3}`,
			want:     `{"token": "t", "a": 2, "a": 3}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			current := mustParse(t, tt.current)
			var proposed any
			if tt.proposed == "" {
				proposed = Redact(current)
			} else {
				proposed = mustParse(t, tt.proposed)
			}
			curBefore, propBefore := compact(t, current), compact(t, proposed)
			got, err := Restore(proposed, current)
			if compact(t, current) != curBefore || compact(t, proposed) != propBefore {
				t.Fatal("Restore modified its arguments")
			}
			if tt.bad != nil {
				var re *RestoreError
				if !errors.As(err, &re) {
					t.Fatalf("err = %v, want a RestoreError", err)
				}
				if !reflect.DeepEqual(re.Paths, tt.bad) {
					t.Fatalf("paths = %q, want %q", re.Paths, tt.bad)
				}
				if got != nil {
					t.Fatalf("got a value with an error: %s", compact(t, got))
				}
				return
			}
			if err != nil {
				t.Fatalf("Restore: %v", err)
			}
			if g, w := compact(t, got), compact(t, mustParse(t, tt.want)); g != w {
				t.Fatalf("got  %s\nwant %s", g, w)
			}
		})
	}
}

func TestRestoreSharesNothing(t *testing.T) {
	current := mustParse(t, `{"credentials": {"user": "admin"}, "list": [1, 2]}`)
	proposed := mustParse(t, `{"credentials": "__REDACTED__", "list": [1, 2]}`)
	got, err := Restore(proposed, current)
	if err != nil {
		t.Fatal(err)
	}
	creds, _ := got.(*Object).Get("credentials")
	creds.(*Object).Set("user", "changed")
	list, _ := got.(*Object).Get("list")
	list.([]any)[0] = "changed"
	if compact(t, current) != `{"credentials":{"user":"admin"},"list":[1,2]}` {
		t.Fatalf("current changed: %s", compact(t, current))
	}
	if compact(t, proposed) != `{"credentials":"__REDACTED__","list":[1,2]}` {
		t.Fatalf("proposed changed: %s", compact(t, proposed))
	}
}

func TestRestoreErrorText(t *testing.T) {
	_, err := Restore(mustParse(t, `{"a": "__REDACTED__"}`), mustParse(t, `{}`))
	if err == nil || err.Error() != "secret placeholder __REDACTED__ has no stored value at a; send the real value or remove the member" {
		t.Fatalf("err = %v", err)
	}
	var paths []string
	for i := range 12 {
		paths = append(paths, "p"+strconv.Itoa(i))
	}
	text := (&RestoreError{Paths: paths}).Error()
	if !strings.HasPrefix(text, "secret placeholders") || !strings.Contains(text, "p9 and others") || strings.Contains(text, "p10") {
		t.Fatalf("text = %q", text)
	}
	if text := (&RestoreError{Paths: []string{""}}).Error(); !strings.Contains(text, "(root)") {
		t.Fatalf("text = %q", text)
	}
}

func TestMergePatch(t *testing.T) {
	tests := []struct{ target, patch, want string }{
		// RFC 7396, Appendix A.
		{`{"a":"b"}`, `{"a":"c"}`, `{"a":"c"}`},
		{`{"a":"b"}`, `{"b":"c"}`, `{"a":"b","b":"c"}`},
		{`{"a":"b"}`, `{"a":null}`, `{}`},
		{`{"a":"b","b":"c"}`, `{"a":null}`, `{"b":"c"}`},
		{`{"a":["b"]}`, `{"a":"c"}`, `{"a":"c"}`},
		{`{"a":"c"}`, `{"a":["b"]}`, `{"a":["b"]}`},
		{`{"a":{"b":"c"}}`, `{"a":{"b":"d","c":null}}`, `{"a":{"b":"d"}}`},
		{`{"a":[{"b":"c"}]}`, `{"a":[1]}`, `{"a":[1]}`},
		{`["a","b"]`, `["c","d"]`, `["c","d"]`},
		{`{"a":"b"}`, `["c"]`, `["c"]`},
		{`{"a":"foo"}`, `null`, `null`},
		{`{"a":"foo"}`, `"bar"`, `"bar"`},
		{`{"e":null}`, `{"a":1}`, `{"e":null,"a":1}`},
		{`[1,2]`, `{"a":"b","c":null}`, `{"a":"b"}`},
		{`{}`, `{"a":{"bb":{"ccc":null}}}`, `{"a":{"bb":{}}}`},
		// Key order: existing keys stay, new ones are appended in patch order.
		{`{"z":1,"a":2,"m":3}`, `{"m":30,"b":4,"z":10,"c":5}`, `{"z":10,"a":2,"m":30,"b":4,"c":5}`},
		{`{"z":1,"a":{"y":1,"x":2}}`, `{"a":{"w":0,"y":null}}`, `{"z":1,"a":{"x":2,"w":0}}`},
		// Nulls inside arrays are values, not deletions.
		{`{}`, `{"a":[null,{"b":null}]}`, `{"a":[null,{"b":null}]}`},
		// Duplicate keys in target: null removes every occurrence.
		{`{"a":1,"b":2,"a":3}`, `{"a":null}`, `{"b":2}`},
		// Numbers keep their text.
		{`{"n":1.50}`, `{"m":1e3}`, `{"n":1.50,"m":1e3}`},
		{`null`, `{"a":1}`, `{"a":1}`},
	}
	for _, tt := range tests {
		t.Run(tt.target+"+"+tt.patch, func(t *testing.T) {
			target, patch := mustParse(t, tt.target), mustParse(t, tt.patch)
			tb, pb := compact(t, target), compact(t, patch)
			got := MergePatch(target, patch)
			if g := compact(t, got); g != tt.want {
				t.Fatalf("got %s, want %s", g, tt.want)
			}
			if compact(t, target) != tb || compact(t, patch) != pb {
				t.Fatal("MergePatch modified its arguments")
			}
		})
	}
}

func TestMergePatchSharesNothing(t *testing.T) {
	target := mustParse(t, `{"a":{"b":[1]},"c":2}`)
	patch := mustParse(t, `{"d":{"e":[3]}}`)
	got := MergePatch(target, patch).(*Object)
	a, _ := got.Get("a")
	a.(*Object).Set("b", "x")
	d, _ := got.Get("d")
	d.(*Object).Get("e")
	d.(*Object).Set("e", "y")
	if compact(t, target) != `{"a":{"b":[1]},"c":2}` || compact(t, patch) != `{"d":{"e":[3]}}` {
		t.Fatal("result shares values with the arguments")
	}
}

func TestEqual(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{`1`, `1`, true},
		{`1`, `1.0`, true},
		{`1`, `1e0`, true},
		{`1`, `10e-1`, true},
		{`1`, `0.1e1`, true},
		{`100`, `1e2`, true},
		{`100`, `1E+2`, true},
		{`0.001`, `1e-3`, true},
		{`0`, `-0`, true},
		{`0`, `0.000e5`, true},
		{`-1`, `1`, false},
		{`1`, `1.0000000000000000000001`, false},
		{`9007199254740993`, `9007199254740992`, false},
		{`9007199254740993`, `9007199254740993.0`, true},
		{`123456789012345678901234567890`, `1.2345678901234567890123456789e29`, true},
		{`123456789012345678901234567890`, `123456789012345678901234567891`, false},
		{`1e400`, `10e399`, true},
		{`1e400`, `1e401`, false},
		{`1e-400`, `0.1e-399`, true},
		{`1e999999999999999999999`, `10e999999999999999999998`, true},
		{`"1"`, `1`, false},
		{`null`, `false`, false},
		{`null`, `null`, true},
		{`true`, `true`, true},
		{`""`, `null`, false},
		{`[1,2]`, `[1,2]`, true},
		{`[1,2]`, `[2,1]`, false},
		{`[1]`, `[1,1]`, false},
		{`{"a":1,"b":[1.0]}`, `{"b":[1],"a":1e0}`, true},
		{`{"a":1}`, `{"a":1,"b":null}`, false},
		{`{"a":1,"a":2}`, `{"a":2}`, true},
		{`{"a":1,"a":2}`, `{"a":1}`, false},
		{`{}`, `[]`, false},
		{`{"a":{"b":{"c":"x"}}}`, `{"a":{"b":{"c":"y"}}}`, false},
	}
	for _, tt := range tests {
		a, b := mustParse(t, tt.a), mustParse(t, tt.b)
		if got := Equal(a, b); got != tt.want {
			t.Errorf("Equal(%s, %s) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
		if got := Equal(b, a); got != tt.want {
			t.Errorf("Equal(%s, %s) = %v, want %v", tt.b, tt.a, got, tt.want)
		}
	}
	if !Equal(map[string]any{"b": json.Number("2"), "a": "x"}, mustParse(t, `{"a":"x","b":2.0}`)) {
		t.Error("map and Object with the same members differ")
	}
	if !Equal((*Object)(nil), nil) {
		t.Error("nil *Object is not null")
	}
}

func TestDiff(t *testing.T) {
	type c = Change
	tests := []struct {
		name          string
		before, after string
		want          []c
	}{
		{"equal", `{"a":1,"b":[1,{"c":2}]}`, `{"b":[1.0,{"c":2}],"a":1}`, nil},
		{"root change", `1`, `"x"`, []c{{Path: "", Op: OpChange, Before: json.Number("1"), After: "x"}}},
		{
			"members", `{"bridge":{"name":"A","port":1},"old":true}`, `{"bridge":{"port":2,"name":"A","new":null}}`,
			[]c{
				{Path: "bridge.port", Op: OpChange, Before: json.Number("1"), After: json.Number("2")},
				{Path: "bridge.new", Op: OpAdd},
				{Path: "old", Op: OpRemove, Before: true},
			},
		},
		{
			"removed where it stood", `{"a":1,"b":2,"c":3}`, `{"a":1,"c":4,"d":5}`,
			[]c{
				{Path: "b", Op: OpRemove, Before: json.Number("2")},
				{Path: "c", Op: OpChange, Before: json.Number("3"), After: json.Number("4")},
				{Path: "d", Op: OpAdd, After: json.Number("5")},
			},
		},
		{
			"quoted keys", `{"my key":1,"$ok_1":1,"1st":1,"":1,"q\"":1}`, `{"my key":2,"$ok_1":2,"1st":2,"":2,"q\"":2}`,
			[]c{
				{Path: `["my key"]`, Op: OpChange, Before: json.Number("1"), After: json.Number("2")},
				{Path: `$ok_1`, Op: OpChange, Before: json.Number("1"), After: json.Number("2")},
				{Path: `["1st"]`, Op: OpChange, Before: json.Number("1"), After: json.Number("2")},
				{Path: `[""]`, Op: OpChange, Before: json.Number("1"), After: json.Number("2")},
				{Path: `["q\""]`, Op: OpChange, Before: json.Number("1"), After: json.Number("2")},
			},
		},
		{
			"nested quoted key", `{"platforms":[{"platform":"A","my key":1}]}`, `{"platforms":[{"platform":"A","my key":2}]}`,
			[]c{{Path: `platforms[0]["my key"]`, Op: OpChange, Before: json.Number("1"), After: json.Number("2")}},
		},
		{
			"scalar array by index", `{"a":[1,2,3]}`, `{"a":[1,5]}`,
			[]c{
				{Path: "a[1]", Op: OpChange, Before: json.Number("2"), After: json.Number("5")},
				{Path: "a[2]", Op: OpRemove, Before: json.Number("3")},
			},
		},
		{
			"scalar array grows", `[1]`, `[1,2]`,
			[]c{{Path: "[1]", Op: OpAdd, After: json.Number("2")}},
		},
		{
			"platform inserted", `{"platforms":[{"platform":"A"},{"platform":"B","x":1}]}`,
			`{"platforms":[{"platform":"New"},{"platform":"A"},{"platform":"B","x":2}]}`,
			[]c{
				{Path: "platforms[0]", Op: OpAdd},
				{Path: "platforms[2].x", Op: OpChange, Before: json.Number("1"), After: json.Number("2")},
			},
		},
		{
			"platform inserted in the middle", `{"platforms":[{"platform":"A"},{"platform":"B"},{"platform":"C"}]}`,
			`{"platforms":[{"platform":"A"},{"platform":"N"},{"platform":"B"},{"platform":"C"}]}`,
			[]c{{Path: "platforms[1]", Op: OpAdd}},
		},
		{
			"platform removed", `{"platforms":[{"platform":"A"},{"platform":"B"},{"platform":"C","y":1}]}`,
			`{"platforms":[{"platform":"A"},{"platform":"C","y":2}]}`,
			[]c{
				{Path: "platforms[1]", Op: OpRemove},
				{Path: "platforms[1].y", Op: OpChange, Before: json.Number("1"), After: json.Number("2")},
			},
		},
		{
			"renamed platform is a change", `{"platforms":[{"platform":"Hue","name":"Up"},{"platform":"Ring"}]}`,
			`{"platforms":[{"platform":"Hue","name":"Attic"},{"platform":"Ring"}]}`,
			[]c{{Path: "platforms[0].name", Op: OpChange, Before: "Up", After: "Attic"}},
		},
		{
			"replaced platform of another type", `{"platforms":[{"platform":"A"},{"platform":"B"}]}`,
			`{"platforms":[{"platform":"A"},{"platform":"C"}]}`,
			[]c{
				{Path: "platforms[1]", Op: OpAdd},
				{Path: "platforms[1]", Op: OpRemove},
			},
		},
		{
			"same type told apart by name", `{"p":[{"platform":"Hue","name":"Up","v":1},{"platform":"Hue","name":"Down","v":1}]}`,
			`{"p":[{"platform":"Hue","name":"New","v":0},{"platform":"Hue","name":"Up","v":1},{"platform":"Hue","name":"Down","v":2}]}`,
			[]c{
				{Path: "p[0]", Op: OpAdd},
				{Path: "p[2].v", Op: OpChange, Before: json.Number("1"), After: json.Number("2")},
			},
		},
		{
			"mixed array aligns plain values by equality", `{"a":[{"id":1},"x",{"id":2}]}`, `{"a":["y",{"id":1},"x",{"id":2}]}`,
			[]c{{Path: "a[0]", Op: OpAdd, After: "y"}},
		},
		{
			"object becomes array", `{"a":{}}`, `{"a":[]}`,
			[]c{{Path: "a", Op: OpChange}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before, after := mustParse(t, tt.before), mustParse(t, tt.after)
			bb, ab := compact(t, before), compact(t, after)
			got := Diff(before, after)
			if compact(t, before) != bb || compact(t, after) != ab {
				t.Fatal("Diff modified its arguments")
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %d changes, want %d:\n%s", len(got), len(tt.want), describe(t, got))
			}
			for i, w := range tt.want {
				g := got[i]
				if g.Path != w.Path || g.Op != w.Op {
					t.Fatalf("change %d = %s %q, want %s %q\n%s", i, g.Op, g.Path, w.Op, w.Path, describe(t, got))
				}
				if w.Before != nil && !Equal(g.Before, w.Before) {
					t.Errorf("change %d before = %v, want %v", i, g.Before, w.Before)
				}
				if w.After != nil && !Equal(g.After, w.After) {
					t.Errorf("change %d after = %v, want %v", i, g.After, w.After)
				}
				if g.Op == OpAdd && g.Before != nil || g.Op == OpRemove && g.After != nil {
					t.Errorf("change %d carries a value it should not: %+v", i, g)
				}
			}
		})
	}
}

func describe(t *testing.T, changes []Change) string {
	var b strings.Builder
	for _, c := range changes {
		fmt.Fprintf(&b, "  %s %q before=%s after=%s\n", c.Op, c.Path, compact(t, c.Before), compact(t, c.After))
	}
	return b.String()
}

func TestDiffValuesAreCopies(t *testing.T) {
	before := mustParse(t, `{"a":{"x":[1]}}`)
	after := mustParse(t, `{"a":{"y":[2]}}`)
	for _, c := range Diff(before, after) {
		if o, ok := c.Before.([]any); ok {
			o[0] = "changed"
		}
		if o, ok := c.After.([]any); ok {
			o[0] = "changed"
		}
	}
	if compact(t, before) != `{"a":{"x":[1]}}` || compact(t, after) != `{"a":{"y":[2]}}` {
		t.Fatal("Diff values share memory with the arguments")
	}
}

func TestDiffAdded(t *testing.T) {
	// The value of an added platform is the whole entry.
	got := Diff(mustParse(t, `{"platforms":[]}`), mustParse(t, `{"platforms":[{"platform":"A","n":1}]}`))
	if len(got) != 1 || got[0].Path != "platforms[0]" || compact(t, got[0].After) != `{"platform":"A","n":1}` {
		t.Fatalf("got %s", describe(t, got))
	}
}

func TestUnifiedDiff(t *testing.T) {
	tests := []struct {
		name, before, after, want string
	}{
		{"equal", `{"a":1}`, `{"a":1.0}`, ""},
		{
			"one line", `{"a":1,"b":2}`, `{"a":1,"b":3}`,
			`--- before
+++ after
@@ -1,4 +1,4 @@
 {
   "a": 1,
-  "b": 2
+  "b": 3
 }
`,
		},
		{
			"empty object grows", `{}`, `{"a":1}`,
			`--- before
+++ after
@@ -1 +1,3 @@
-{}
+{
+  "a": 1
+}
`,
		},
		{
			"pure insertion", `[1,2,3]`, `[1,9,2,3]`,
			`--- before
+++ after
@@ -1,5 +1,6 @@
 [
   1,
+  9,
   2,
   3
 ]
`,
		},
		{
			"two hunks",
			`{"k01":1,"k02":2,"k03":3,"k04":4,"k05":5,"k06":6,"k07":7,"k08":8,"k09":9,"k10":10,"k11":11,"k12":12}`,
			`{"k01":1,"k02":0,"k03":3,"k04":4,"k05":5,"k06":6,"k07":7,"k08":8,"k09":9,"k10":10,"k11":0,"k12":12}`,
			`--- before
+++ after
@@ -1,6 +1,6 @@
 {
   "k01": 1,
-  "k02": 2,
+  "k02": 0,
   "k03": 3,
   "k04": 4,
   "k05": 5,
@@ -9,6 +9,6 @@
   "k08": 8,
   "k09": 9,
   "k10": 10,
-  "k11": 11,
+  "k11": 0,
   "k12": 12
 }
`,
		},
		{
			"separate hunks one line apart",
			`{"k01":1,"k02":2,"k03":3,"k04":4,"k05":5,"k06":6,"k07":7,"k08":8,"k09":9,"k10":10,"k11":11,"k12":12}`,
			`{"k01":1,"k02":0,"k03":3,"k04":4,"k05":5,"k06":6,"k07":7,"k08":8,"k09":9,"k10":0,"k11":11,"k12":12}`,
			`--- before
+++ after
@@ -1,6 +1,6 @@
 {
   "k01": 1,
-  "k02": 2,
+  "k02": 0,
   "k03": 3,
   "k04": 4,
   "k05": 5,
@@ -8,7 +8,7 @@
   "k07": 7,
   "k08": 8,
   "k09": 9,
-  "k10": 10,
+  "k10": 0,
   "k11": 11,
   "k12": 12
 }
`,
		},
		{
			"merged hunk when contexts touch",
			`{"k01":1,"k02":2,"k03":3,"k04":4,"k05":5,"k06":6,"k07":7,"k08":8,"k09":9,"k10":10,"k11":11,"k12":12}`,
			`{"k01":1,"k02":0,"k03":3,"k04":4,"k05":5,"k06":6,"k07":7,"k08":8,"k09":0,"k10":10,"k11":11,"k12":12}`,
			`--- before
+++ after
@@ -1,13 +1,13 @@
 {
   "k01": 1,
-  "k02": 2,
+  "k02": 0,
   "k03": 3,
   "k04": 4,
   "k05": 5,
   "k06": 6,
   "k07": 7,
   "k08": 8,
-  "k09": 9,
+  "k09": 0,
   "k10": 10,
   "k11": 11,
   "k12": 12
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := UnifiedDiff(mustParse(t, tt.before), mustParse(t, tt.after))
			if got != tt.want {
				t.Fatalf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestHunkRange(t *testing.T) {
	for _, tt := range []struct {
		start, n int
		want     string
	}{
		{0, 0, "0,0"},
		{4, 0, "4,0"},
		{0, 1, "1"},
		{4, 1, "5"},
		{4, 3, "5,3"},
	} {
		if got := hunkRange(tt.start, tt.n); got != tt.want {
			t.Errorf("hunkRange(%d, %d) = %q, want %q", tt.start, tt.n, got, tt.want)
		}
	}
}

func TestUnifiedLinesEdges(t *testing.T) {
	a := []string{"1", "2", "3", "4", "5", "6", "7", "8"}
	b := []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}
	want := "--- before\n+++ after\n@@ -6,3 +6,4 @@\n 6\n 7\n 8\n+9\n"
	if got := unifiedLines(a, b); got != want {
		t.Fatalf("got\n%s", got)
	}
	if got := unifiedLines([]string{"a"}, []string{"a"}); got != "" {
		t.Fatalf("same lines gave %q", got)
	}
	if got := unifiedLines(nil, []string{"a"}); got != "--- before\n+++ after\n@@ -0,0 +1 @@\n+a\n" {
		t.Fatalf("got %q", got)
	}
	if got := unifiedLines([]string{"a", "b"}, nil); got != "--- before\n+++ after\n@@ -1,2 +0,0 @@\n-a\n-b\n" {
		t.Fatalf("got %q", got)
	}
}

// applyUnified applies a diff made by unifiedLines to a, checking that the
// context and removed lines match.
func applyUnified(t *testing.T, a []string, diff string) []string {
	t.Helper()
	if diff == "" {
		return a
	}
	lines := strings.Split(strings.TrimSuffix(diff, "\n"), "\n")
	if lines[0] != "--- before" || lines[1] != "+++ after" {
		t.Fatalf("bad headers: %q", lines[:2])
	}
	var out []string
	pos := 0
	parseRange := func(s string) (int, int) {
		start, n := s, "1"
		if i := strings.IndexByte(s, ','); i >= 0 {
			start, n = s[:i], s[i+1:]
		}
		st, err1 := strconv.Atoi(start)
		c, err2 := strconv.Atoi(n)
		if err1 != nil || err2 != nil {
			t.Fatalf("bad range %q", s)
		}
		return st, c
	}
	for i := 2; i < len(lines); {
		h := lines[i]
		var ar, br string
		if _, err := fmt.Sscanf(h, "@@ -%s +%s @@", &ar, &br); err != nil {
			t.Fatalf("bad hunk header %q", h)
		}
		as, an := parseRange(ar)
		_, bn := parseRange(br)
		start := as - 1
		if an == 0 {
			start = as
		}
		if start < pos {
			t.Fatalf("hunks overlap or go backwards at %q", h)
		}
		out = append(out, a[pos:start]...)
		pos = start
		i++
		gotA, gotB := 0, 0
		for ; i < len(lines) && !strings.HasPrefix(lines[i], "@@"); i++ {
			l := lines[i]
			switch l[0] {
			case ' ':
				if a[pos] != l[1:] {
					t.Fatalf("context %q does not match %q", l[1:], a[pos])
				}
				out = append(out, l[1:])
				pos++
				gotA++
				gotB++
			case '-':
				if a[pos] != l[1:] {
					t.Fatalf("removed %q does not match %q", l[1:], a[pos])
				}
				pos++
				gotA++
			case '+':
				out = append(out, l[1:])
				gotB++
			default:
				t.Fatalf("bad line %q", l)
			}
		}
		if gotA != an || gotB != bn {
			t.Fatalf("hunk %q has %d/%d lines", h, gotA, gotB)
		}
	}
	return append(out, a[pos:]...)
}

func lcsLength(a, b []string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := range a {
		for j := range b {
			if a[i] == b[j] {
				cur[j+1] = prev[j] + 1
			} else {
				cur[j+1] = max(prev[j+1], cur[j])
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func TestUnifiedLinesRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	gen := func(n, alphabet int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = strconv.Itoa(rng.Intn(alphabet))
		}
		return out
	}
	for iter := range 2000 {
		alphabet := 2 + iter%6
		a := gen(rng.Intn(150), alphabet)
		var b []string
		if iter%3 == 0 {
			b = gen(rng.Intn(150), alphabet)
		} else {
			// An edited copy of a.
			for _, l := range a {
				switch rng.Intn(8) {
				case 0:
				case 1:
					b = append(b, l, strconv.Itoa(rng.Intn(alphabet)))
				case 2:
					b = append(b, "new")
				default:
					b = append(b, l)
				}
			}
		}
		diff := unifiedLines(a, b)
		got := applyUnified(t, a, diff)
		if strings.Join(got, "\n") != strings.Join(b, "\n") || len(got) != len(b) {
			t.Fatalf("iteration %d: patch does not give after\na=%q\nb=%q\ndiff:\n%s", iter, a, b, diff)
		}
		// Minimal: as many removed and added lines as the LCS allows.
		edits := strings.Count(diff, "\n-") + strings.Count(diff, "\n+")
		// The headers add one "\n+" ("\n+++ after").
		edits--
		if want := len(a) + len(b) - 2*lcsLength(a, b); edits != want && diff != "" {
			t.Fatalf("iteration %d: %d edits, minimum is %d", iter, edits, want)
		}
	}
}

func largeConfig(platforms int, tweak func(i int, o *Object)) *Object {
	list := make([]any, platforms)
	for i := range list {
		o := &Object{}
		o.Set("platform", "Plugin"+strconv.Itoa(i%17))
		o.Set("name", "Platform "+strconv.Itoa(i))
		o.Set("port", json.Number(strconv.Itoa(50000+i)))
		o.Set("options", &Object{Members: []Member{{Key: "refresh", Value: json.Number("30")}, {Key: "debug", Value: false}}})
		if tweak != nil {
			tweak(i, o)
		}
		list[i] = o
	}
	root := &Object{}
	root.Set("bridge", &Object{Members: []Member{{Key: "name", Value: "HB"}, {Key: "port", Value: json.Number("51826")}}})
	root.Set("platforms", list)
	return root
}

func TestLargeConfigTiming(t *testing.T) {
	before := largeConfig(600, nil)
	lines := len(marshalLines(before))
	if lines < 5000 {
		t.Fatalf("config has only %d lines", lines)
	}
	edited := largeConfig(600, func(i int, o *Object) {
		if i%50 == 7 {
			o.Set("port", json.Number("1"))
		}
	})
	// Insert one platform and remove another.
	list, _ := edited.Get("platforms")
	pl := list.([]any)
	pl = append(pl[:100], pl[101:]...)
	pl = append(pl[:300], append([]any{&Object{Members: []Member{{Key: "platform", Value: "New"}}}}, pl[300:]...)...)
	edited.Set("platforms", pl)

	// A config with every line different.
	rewritten := largeConfig(600, func(i int, o *Object) {
		o.Set("name", "Other "+strconv.Itoa(i))
		o.Set("port", json.Number(strconv.Itoa(i)))
		o.Set("options", "none")
	})

	for _, tc := range []struct {
		name  string
		after *Object
	}{{"edited", edited}, {"rewritten", rewritten}} {
		start := time.Now()
		diff := UnifiedDiff(before, tc.after)
		changes := Diff(before, tc.after)
		elapsed := time.Since(start)
		if elapsed > time.Second {
			t.Errorf("%s: diffs of a %d-line config took %v", tc.name, lines, elapsed)
		}
		got := applyUnified(t, marshalLines(before), diff)
		if strings.Join(got, "\n") != strings.Join(marshalLines(tc.after), "\n") {
			t.Fatalf("%s: unified diff does not reproduce after", tc.name)
		}
		if tc.name == "edited" {
			var adds, removes, other int
			for _, c := range changes {
				switch c.Op {
				case OpAdd:
					adds++
				case OpRemove:
					removes++
				default:
					other++
				}
			}
			if adds != 1 || removes != 1 || other != 12 {
				t.Errorf("edited: %d adds, %d removes, %d changes", adds, removes, other)
			}
		}
	}
}
