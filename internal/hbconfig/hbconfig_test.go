package hbconfig

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// A config as the Homebridge UI writes it: 4-space indentation, keys in the
// user's order (not sorted), numbers in several notations.
const sampleConfig = `{
    "bridge": {
        "name": "Homebridge 1A2B",
        "username": "0E:12:34:56:78:9A",
        "port": 51826,
        "pin": "031-45-154",
        "setupID": "1A2B",
        "advertiser": "avahi"
    },
    "description": "Line one\nquote \" backslash \\ tab \t bell \u0007 é ✓  ",
    "accessories": [
        {
            "accessory": "HttpSwitch",
            "name": "Fan",
            "onUrl": "http://admin:hunter2@192.168.1.20/on",
            "offUrl": "http://192.168.1.20/off",
            "credentials": {
                "user": "admin",
                "realm": "home"
            }
        }
    ],
    "platforms": [
        {
            "platform": "config",
            "name": "Config",
            "port": 8581,
            "auth": "form",
            "sessionTimeout": 28800,
            "log": {
                "method": "native"
            }
        },
        {
            "platform": "Hue",
            "name": "Hue",
            "users": {
                "001788FFFE123456": "abcdefABCDEF0123456789"
            },
            "bridges": [
                {
                    "host": "192.168.1.30",
                    "apiKey": "0123456789abcdef",
                    "password": "",
                    "token": null,
                    "useToken": true,
                    "secrets": [],
                    "nested": {
                        "client_secret": "s3cr3t",
                        "clientId": "abc"
                    }
                }
            ],
            "_bridge": {
                "username": "0E:AA:BB:CC:DD:EE",
                "port": 51900,
                "pin": "123-45-678"
            },
            "pollInterval": 1e3,
            "big": 123456789012345678901234567890,
            "ratio": -0.25E-2,
            "empty": {},
            "list": []
        }
    ],
    "disabledPlugins": []
}`

func TestParseMarshalRoundTrip(t *testing.T) {
	v, err := Parse([]byte(sampleConfig))
	if err != nil {
		t.Fatal(err)
	}
	got, err := MarshalIndent(v, "    ")
	if err != nil {
		t.Fatal(err)
	}
	// The escapes \u0007 and   in the source are written the way
	// JSON.stringify writes them: \u0007 stays escaped, U+2028 is literal.
	want := strings.Replace(sampleConfig, ` `, " ", 1)
	if string(got) != want {
		t.Errorf("round trip differs:\n%s\nwant\n%s", got, want)
	}
}

func TestMarshalVariants(t *testing.T) {
	v, err := Parse([]byte(`{"b":1,"a":[1,{"z":null,"y":true}],"e":{},"f":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	compact, err := MarshalCompact(v)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"b":1,"a":[1,{"z":null,"y":true}],"e":{},"f":[]}`; string(compact) != want {
		t.Errorf("compact = %s, want %s", compact, want)
	}
	indented, err := Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"b\": 1,\n  \"a\": [\n    1,\n    {\n      \"z\": null,\n      \"y\": true\n    }\n  ],\n  \"e\": {},\n  \"f\": []\n}"
	if string(indented) != want {
		t.Errorf("indented =\n%s\nwant\n%s", indented, want)
	}
	// encoding/json embeds an Object with its order kept.
	b, err := json.Marshal(map[string]any{"cfg": v})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"cfg":{"b":1,"a":[1,{"z":null,"y":true}],"e":{},"f":[]}}`; string(b) != want {
		t.Errorf("json.Marshal = %s, want %s", b, want)
	}
}

func TestNumbersKeptExactly(t *testing.T) {
	for _, n := range []string{"1e3", "1E+3", "-0", "0.10", "123456789012345678901234567890", "9007199254740993", "-1.5e-10"} {
		v, err := Parse([]byte(`[` + n + `]`))
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		if got := v.([]any)[0]; got != json.Number(n) {
			t.Errorf("%s parsed as %#v", n, got)
		}
		out, err := MarshalCompact(v)
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != "["+n+"]" {
			t.Errorf("%s written as %s", n, out)
		}
	}
	if _, err := MarshalCompact(json.Number("12abc")); err == nil {
		t.Error("an invalid json.Number was written")
	}
}

func TestStringEscapes(t *testing.T) {
	in := "a\"b\\c\b\f\n\r\t\x01\x1f<>&  é\xff"
	out, err := MarshalCompact(in)
	if err != nil {
		t.Fatal(err)
	}
	want := `"a\"b\\c\b\f\n\r\t\u0001\u001f<>&` + "  é�" + `"`
	if string(out) != want {
		t.Errorf("got %s, want %s", out, want)
	}
	// What we write, encoding/json reads back (invalid UTF-8 aside).
	var back string
	if err := json.Unmarshal(out, &back); err != nil || back != strings.Replace(in, "\xff", "�", 1) {
		t.Errorf("read back %q (%v)", back, err)
	}
}

func TestParseErrors(t *testing.T) {
	for _, in := range []string{``, `{`, `{"a":1,}`, `{"a" 1}`, `[1 2]`, `{} {}`, `{}x`, `nul`, `{"a":01}`} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("Parse(%q) succeeded", in)
		}
	}
	if _, err := ParseObject([]byte(`[1]`)); err == nil || !strings.Contains(err.Error(), "an array") {
		t.Errorf("ParseObject([1]) error = %v", err)
	}
	deep := strings.Repeat("[", maxDepth+1) + strings.Repeat("]", maxDepth+1)
	if _, err := Parse([]byte(deep)); err == nil {
		t.Error("deep nesting accepted")
	}
	if _, err := Parse([]byte(" {} \n")); err != nil {
		t.Errorf("surrounding white space refused: %v", err)
	}
}

func TestObject(t *testing.T) {
	obj, err := ParseObject([]byte(`{"a":1,"b":2,"a":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := obj.Keys(); !reflect.DeepEqual(got, []string{"a", "b", "a"}) {
		t.Errorf("keys = %v (duplicates must be kept)", got)
	}
	if v, ok := obj.Get("a"); !ok || v != json.Number("3") {
		t.Errorf("Get(a) = %v, %v; want the last one", v, ok)
	}
	if _, ok := obj.Get("zz"); ok {
		t.Error("Get of a missing key reported ok")
	}
	obj.Set("b", "two")
	obj.Set("c", nil)
	out, _ := MarshalCompact(obj)
	if want := `{"a":1,"b":"two","a":3,"c":null}`; string(out) != want {
		t.Errorf("after Set: %s, want %s", out, want)
	}
	var o2 Object
	if err := json.Unmarshal([]byte(`{"y":1,"x":2}`), &o2); err != nil || !reflect.DeepEqual(o2.Keys(), []string{"y", "x"}) {
		t.Errorf("UnmarshalJSON: %v %v", o2.Keys(), err)
	}
	var nilObj *Object
	if nilObj.Len() != 0 || nilObj.Keys() != nil {
		t.Error("nil Object is not empty")
	}
	if _, ok := nilObj.Get("a"); ok {
		t.Error("nil Object Get reported ok")
	}
}

func TestCloneIsDeep(t *testing.T) {
	v, _ := Parse([]byte(`{"a":{"b":[1,{"c":"d"}]}}`))
	c := Clone(v)
	inner, _ := c.(*Object).Get("a")
	arr, _ := inner.(*Object).Get("b")
	arr.([]any)[1].(*Object).Set("c", "changed")
	orig, _ := MarshalCompact(v)
	if string(orig) != `{"a":{"b":[1,{"c":"d"}]}}` {
		t.Errorf("clone shares state with the original: %s", orig)
	}
}

func TestIsSecretKey(t *testing.T) {
	secret := []string{
		"password", "pin", "token", "apiKey", "api_key", "client_secret", "clientSecret", "privateKey",
		"private_key", "credentials", "accessToken", "refresh_token", "setupID", "setupId", "setupURI",
		"setupCode", "qrCode", "manualPairingCode", "pincode", "matterPin", "passcode", "discriminator", "auth",
	}
	for _, k := range secret {
		if !IsSecretKey(k) {
			t.Errorf("IsSecretKey(%q) = false", k)
		}
	}
	plain := []string{
		"name", "username", "port", "platform", "accessory", "host", "sessionTimeout",
		"sessionTimeoutInactivityBased", "keyboard", "pinned", "spinner", "maxTokens", "author", "clientId",
	}
	for _, k := range plain {
		if IsSecretKey(k) {
			t.Errorf("IsSecretKey(%q) = true", k)
		}
	}
}

func TestRedact(t *testing.T) {
	v, err := Parse([]byte(sampleConfig))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := MarshalIndent(v, "    ")
	red := Redact(v)
	got, err := MarshalIndent(red, "    ")
	if err != nil {
		t.Fatal(err)
	}
	after, _ := MarshalIndent(v, "    ")
	if !bytes.Equal(before, after) {
		t.Error("Redact changed its input")
	}

	replace := func(s string, pairs ...string) string {
		for i := 0; i < len(pairs); i += 2 {
			if !strings.Contains(s, pairs[i]) {
				t.Fatalf("sample has no %q", pairs[i])
			}
			s = strings.Replace(s, pairs[i], pairs[i+1], 1)
		}
		return s
	}
	m := `"` + Marker + `"`
	want := replace(strings.Replace(sampleConfig, ` `, " ", 1),
		`"pin": "031-45-154"`, `"pin": `+m,
		`"setupID": "1A2B"`, `"setupID": `+m,
		// A URL with a password is replaced whole; one without stays.
		`"onUrl": "http://admin:hunter2@192.168.1.20/on"`, `"onUrl": `+m,
		// A secret key holding an object is replaced as a unit.
		"\"credentials\": {\n                \"user\": \"admin\",\n                \"realm\": \"home\"\n            }", `"credentials": `+m,
		// auth is secret by name, even when it holds a UI setting.
		`"auth": "form"`, `"auth": `+m,
		`"apiKey": "0123456789abcdef"`, `"apiKey": `+m,
		`"client_secret": "s3cr3t"`, `"client_secret": `+m,
		`"pin": "123-45-678"`, `"pin": `+m,
	)
	if string(got) != want {
		t.Errorf("redacted:\n%s\nwant\n%s", got, want)
	}
	// Nothing to hide: the empty password, the null token, the empty
	// secrets list and the boolean useToken stay as they are.
	for _, s := range []string{`"password": ""`, `"token": null`, `"secrets": []`, `"useToken": true`, `"sessionTimeout": 28800`, `"pollInterval": 1e3`} {
		if !strings.Contains(string(got), s) {
			t.Errorf("redacted config lost %s", s)
		}
	}
	if strings.Contains(string(got), "hunter2") || strings.Contains(string(got), "s3cr3t") {
		t.Error("a secret survived")
	}
}

func TestRedactValues(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"number under secret key", `{"pincode":12345678}`, `{"pincode":"__REDACTED__"}`},
		{"array under secret key", `{"tokens":["a","b"]}`, `{"tokens":"__REDACTED__"}`},
		{"empty object under secret key", `{"credentials":{}}`, `{"credentials":{}}`},
		{"boolean under secret key", `{"password":false}`, `{"password":false}`},
		{"marker stays", `{"password":"__REDACTED__"}`, `{"password":"__REDACTED__"}`},
		{"top-level array of blocks", `[{"name":"a","token":"t"},{"name":"b"}]`, `[{"name":"a","token":"__REDACTED__"},{"name":"b"}]`},
		{"bearer in a plain field", `{"headers":["Authorization: Bearer abcdefghijkl"]}`, `{"headers":["__REDACTED__"]}`},
		{"jwt in a plain field", `{"note":"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.c2lnbmF0dXJlMTIz"}`, `{"note":"__REDACTED__"}`},
		{"secret key=value inside text", `{"cmd":"run --password=hunter2"}`, `{"cmd":"__REDACTED__"}`},
		{"plain url", `{"url":"mqtt://broker.local:1883"}`, `{"url":"mqtt://broker.local:1883"}`},
		{"user without password", `{"url":"mqtt://user@broker.local"}`, `{"url":"mqtt://user@broker.local"}`},
		{"url with password", `{"url":"mqtts://u:p@broker.local:8883"}`, `{"url":"__REDACTED__"}`},
		{"top-level string", `"x"`, `"x"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v, err := Parse([]byte(tc.in))
			if err != nil {
				t.Fatal(err)
			}
			out, err := MarshalCompact(Redact(v))
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != tc.want {
				t.Errorf("got %s, want %s", out, tc.want)
			}
		})
	}
}

func TestRedactMap(t *testing.T) {
	in := map[string]any{"name": "x", "password": "p", "empty": "", "inner": map[string]any{"apiKey": "k"}}
	got := Redact(in).(map[string]any)
	want := map[string]any{"name": "x", "password": Marker, "empty": "", "inner": map[string]any{"apiKey": Marker}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if in["password"] != "p" || in["inner"].(map[string]any)["apiKey"] != "k" {
		t.Error("Redact changed its input map")
	}
	out, err := MarshalCompact(got)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"empty":"","inner":{"apiKey":"__REDACTED__"},"name":"x","password":"__REDACTED__"}`; string(out) != want {
		t.Errorf("map written as %s, want sorted keys %s", out, want)
	}
}
