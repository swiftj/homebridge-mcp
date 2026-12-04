package redact

import (
	"reflect"
	"strings"
	"testing"
)

func TestIsSecretKey(t *testing.T) {
	secret := []string{
		"password", "Password", "PASSWORD", "user_password", "new-password", "passwd",
		"passphrase", "clientSecret", "client_secret", "CLIENT-SECRET",
		"token", "accessToken", "refresh_token", "X-Auth-Token",
		"apiKey", "api_key", "API-KEY", "APIKey", "X-Api-Key",
		"key", "Key", "accessKey", "access_key", "accesskey", "privateKey", "private_key",
		"secretkey", "signingKey", "auth", "Authorization", "authHeader", "basicAuth",
		"oauthClient", "credential", "credentials", "cookie", "Set-Cookie",
		"pin", "PIN", "bridge_pin", "bridgePin", "pinCode", "setupCode",
		"session", "sessionId", "signature", "private",
	}
	for _, k := range secret {
		if !IsSecretKey(k) {
			t.Errorf("IsSecretKey(%q) = false, want true", k)
		}
	}
	plain := []string{
		"name", "uniqueId", "keyboard", "monkey", "turkey", "keyName", "keyId",
		"author", "authors", "spinner", "mapping", "pinned", "ping", "maxTokens",
		"max_output_tokens", "outputTokens", "value", "characteristic", "dryRun", "",
	}
	for _, k := range plain {
		if IsSecretKey(k) {
			t.Errorf("IsSecretKey(%q) = true, want false", k)
		}
	}
}

func TestArgsNested(t *testing.T) {
	in := map[string]any{
		"name":     "Living Room",
		"password": "hunter2",
		"pin":      float64(12345678),
		"enabled":  true,
		"auth":     map[string]any{"user": "admin", "pass": "x"},
		"platforms": []any{
			map[string]any{"platform": "Hue", "apiKey": "abc", "options": map[string]any{"client_secret": "s3"}},
			"plain",
			"token=abcdef123",
		},
		"note":          "Bearer abcdefghijklmnop",
		"typed":         map[string]string{"Token": "t", "room": "kitchen"},
		"requireAuth":   true,
		"session_token": nil,
	}
	got := Args(in)
	want := map[string]any{
		"name":     "Living Room",
		"password": Marker,
		"pin":      Marker,
		"enabled":  true,
		"auth":     Marker,
		"platforms": []any{
			map[string]any{"platform": "Hue", "apiKey": Marker, "options": map[string]any{"client_secret": Marker}},
			"plain",
			"token=" + Marker,
		},
		"note":          "Bearer " + Marker,
		"typed":         map[string]any{"Token": Marker, "room": "kitchen"},
		"requireAuth":   true,
		"session_token": nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Args:\n got %#v\nwant %#v", got, want)
	}
}

func TestArgsDoesNotMutate(t *testing.T) {
	inner := map[string]any{"token": "t1", "list": []any{"a", map[string]any{"secret": "s"}}}
	in := map[string]any{"inner": inner, "password": "p"}
	out := Args(in)
	if in["password"] != "p" || inner["token"] != "t1" {
		t.Fatal("input map changed")
	}
	if inner["list"].([]any)[1].(map[string]any)["secret"] != "s" {
		t.Fatal("nested input changed")
	}
	// The copy is independent of the input.
	out["inner"].(map[string]any)["list"].([]any)[0] = "changed"
	if inner["list"].([]any)[0] != "a" {
		t.Fatal("output shares a slice with the input")
	}
}

func TestArgsNil(t *testing.T) {
	if Args(nil) != nil {
		t.Fatal("Args(nil) should be nil")
	}
}

func TestValueStructAndUnencodable(t *testing.T) {
	type cfg struct {
		Host     string `json:"host"`
		Password string `json:"password"`
	}
	got := Value([]cfg{{Host: "h", Password: "p"}})
	want := []any{map[string]any{"host": "h", "password": Marker}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	if Value(make(chan int)) != Marker {
		t.Fatal("unencodable value should become Marker")
	}
	if s := Value(`{"apiKey": "zzz"}`).(string); strings.Contains(s, "zzz") {
		t.Fatalf("inline secret not masked: %s", s)
	}
}
