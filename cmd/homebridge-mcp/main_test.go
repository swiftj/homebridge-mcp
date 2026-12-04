package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/uitoken"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestSettingsDefaults(t *testing.T) {
	s, err := parseSettings(nil, envMap(nil), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if s.http || s.host != "127.0.0.1" || s.port != 8582 || !s.elicitation || s.readOnly || s.allowSecrets {
		t.Errorf("defaults = %+v", s)
	}
	if s.uiURL != defaultUIURL || s.uiAuth != uiAuthPassword || s.uiTimeout != 30*time.Second || s.uiSecretsGiven {
		t.Errorf("UI defaults = %+v", s)
	}
	if s.tokensFile != filepath.Join(s.dataDir, "tokens.json") {
		t.Errorf("tokens file = %q", s.tokensFile)
	}
	if !slices.Equal(s.helper, []string{"sudo", "-n", "/usr/local/bin/homebridge-mcp", "helper"}) {
		t.Errorf("helper = %q", s.helper)
	}
}

func TestSettingsFlagBeatsEnvironment(t *testing.T) {
	env := envMap(map[string]string{
		envPort:           "9000",
		envReadOnly:       "1",
		envElicitation:    "false",
		envAllowedOrigins: "https://a.example, https://b.example ,",
		envDataDir:        "/srv/hbmcp",
		envToken:          "tok",
		envUIUsername:     "svc",
		envUIPassword:     "pw",
		envUISecretsFile:  "/var/lib/homebridge/.uix-secrets",
	})
	s, err := parseSettings([]string{"-port", "9100", "-http"}, env, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if s.port != 9100 || !s.http || !s.readOnly || s.elicitation {
		t.Errorf("settings = %+v", s)
	}
	if !slices.Equal(s.allowedOrigins, []string{"https://a.example", "https://b.example"}) {
		t.Errorf("origins = %q", s.allowedOrigins)
	}
	if s.tokensFile != "/srv/hbmcp/tokens.json" || s.token != "tok" || s.uiUsername != "svc" || s.uiPassword != "pw" {
		t.Errorf("settings = %+v", s)
	}
	if !s.uiSecretsGiven {
		t.Error("secrets file from the environment not marked as given")
	}
}

func TestSettingsErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		env  map[string]string
		want string
	}{
		{nil, map[string]string{envPort: "abc"}, "give a number"},
		{nil, map[string]string{envReadOnly: "maybe"}, "give true or false"},
		{[]string{"-port", "0"}, nil, "1 to 65535"},
		{[]string{"-tls-cert", "c.pem"}, nil, "go together"},
		{[]string{"-ui-auth", "magic"}, nil, "use password, helper or secrets-file"},
		{[]string{"-data-dir", "relative"}, nil, "absolute path"},
		{[]string{"extra"}, nil, "unexpected argument"},
		{[]string{"-ui-auth", "helper", "-helper", " "}, nil, "needs a -helper command"},
		{[]string{"-metrics"}, nil, "-metrics needs -http"},
		{[]string{"-http", "-metrics-public"}, nil, "needs -metrics"},
		{[]string{"-http", "-metrics", "-metrics-public", "-host", "0.0.0.0"}, nil, "needs a loopback -host"},
	} {
		_, err := parseSettings(tc.args, envMap(tc.env), &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v %v: err = %v, want %q", tc.args, tc.env, err, tc.want)
		}
	}
}

func TestMetricsSettings(t *testing.T) {
	s, err := parseSettings([]string{"-http"}, envMap(map[string]string{envMetrics: "true", envMetricsPublic: "1"}), &bytes.Buffer{})
	if err != nil || !s.metrics || !s.metricsPublic {
		t.Fatalf("settings = %+v, err = %v", s, err)
	}
}

func TestPasswordFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "pw")
	if err := os.WriteFile(good, []byte("hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := parseSettings([]string{"-ui-password-file", good}, envMap(nil), &bytes.Buffer{})
	if err != nil || s.uiPassword != "hunter2" {
		t.Fatalf("password = %q, err = %v", s.uiPassword, err)
	}

	loose := filepath.Join(dir, "loose")
	if err := os.WriteFile(loose, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseSettings([]string{"-ui-password-file", loose}, envMap(nil), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("loose file: err = %v", err)
	}
	if _, err := parseSettings([]string{"-ui-password-file", good}, envMap(map[string]string{envUIPassword: "x"}), &bytes.Buffer{}); err == nil {
		t.Error("password in both environment and file accepted")
	}
}

func TestHelperMintArgv(t *testing.T) {
	s, _ := parseSettings(nil, envMap(nil), &bytes.Buffer{})
	if got := helperMintArgv(s); got[len(got)-1] != opMintUIToken {
		t.Errorf("argv = %q", got)
	}
	s, _ = parseSettings([]string{"-ui-secrets-file", "/var/lib/homebridge/.uix-secrets"}, envMap(nil), &bytes.Buffer{})
	got := helperMintArgv(s)
	if !slices.Equal(got[len(got)-2:], []string{opMintUIToken, "/var/lib/homebridge"}) {
		t.Errorf("argv = %q", got)
	}
}

func TestKnownStorage(t *testing.T) {
	for _, tc := range []struct {
		dir, goos string
		want      bool
	}{
		{"/var/lib/homebridge", "linux", true},
		{"/var/lib/homebridge", "darwin", false},
		{"/Users/pat/.homebridge", "darwin", true},
		{"/Users/pat/.homebridge", "linux", false},
		{"/Users/pat/sub/.homebridge", "darwin", false},
		{"/etc", "linux", false},
		{"/root", "linux", false},
	} {
		if got := knownStorage(tc.dir, tc.goos); got != tc.want {
			t.Errorf("knownStorage(%q, %s) = %v", tc.dir, tc.goos, got)
		}
	}
	for _, bad := range []string{"relative", "/var/lib/homebridge/", "/var/lib/../lib/homebridge", "/etc/shadow"} {
		if _, err := uiSecretsPath(bad, "linux"); err == nil {
			t.Errorf("uiSecretsPath(%q) accepted", bad)
		}
	}
}

func TestHelperRefusesUnknownOperations(t *testing.T) {
	for _, args := range [][]string{nil, {"rm"}, {opMintUIToken, "/var/lib/homebridge", "extra"}} {
		if err := helperCommand(args, &bytes.Buffer{}); err == nil {
			t.Errorf("helper %q accepted", args)
		}
	}
}

func TestMintUITokenOutput(t *testing.T) {
	// mintUIToken only accepts known layouts, so check what it prints by
	// minting the same way with a key of our own.
	now := time.Unix(1_800_000_000, 0)
	tok, err := uitoken.Mint("k", uitoken.DefaultService, true, uiTokenTTL, now)
	if err != nil {
		t.Fatal(err)
	}
	if exp, err := uitoken.Expiry(tok); err != nil || !exp.Equal(now.Add(5*time.Minute)) {
		t.Errorf("expiry = %v, %v", exp, err)
	}
}

func TestTokenCommand(t *testing.T) {
	dir := t.TempDir()
	env := envMap(map[string]string{envDataDir: dir})
	run := func(args ...string) (string, error) {
		var out, errOut bytes.Buffer
		err := dispatch(append([]string{"token"}, args...), env, &out, &errOut)
		return out.String(), err
	}

	out, err := run("add", "laptop", "control")
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(out)
	if !strings.HasPrefix(token, auth.TokenPrefix) {
		t.Fatalf("token = %q", token)
	}
	store, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := store.Authenticate(token); !ok || p.Name != "laptop" || p.Scope != auth.ScopeControl {
		t.Fatalf("stored token: %+v %v", p, ok)
	}

	out, err = run("list")
	if err != nil || !strings.Contains(out, "laptop") || !strings.Contains(out, "control") || strings.Contains(out, token) {
		t.Fatalf("list = %q, %v", out, err)
	}
	if _, err := run("add", "laptop", "admin"); err == nil {
		t.Error("duplicate name accepted")
	}
	if _, err := run("add", "x", "root"); err == nil {
		t.Error("bad scope accepted")
	}
	if _, err := run("revoke", "laptop"); err != nil {
		t.Fatal(err)
	}
	if _, err := run("revoke", "laptop"); err == nil {
		t.Error("revoking an unknown token succeeded")
	}
	for _, bad := range [][]string{{}, {"frob"}, {"add", "only-name"}, {"list", "extra"}} {
		if _, err := run(bad...); err == nil {
			t.Errorf("token %q accepted", bad)
		}
	}
}

func TestHTTPNeedsAToken(t *testing.T) {
	dir := t.TempDir()
	s, err := parseSettings([]string{"-http", "-data-dir", dir}, envMap(nil), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := httpAuthenticator(s); err == nil || !strings.Contains(err.Error(), "token add") {
		t.Fatalf("err = %v", err)
	}
	s.token = "abc"
	a, err := httpAuthenticator(s)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := a.Authenticate("abc"); !ok || p.Scope != auth.ScopeAdmin {
		t.Errorf("env token: %+v %v", p, ok)
	}
}

func TestRecorderSettings(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  map[string]string
		want bool
	}{
		{"stdio default", nil, nil, false},
		{"http default", []string{"-http"}, nil, true},
		{"flag off", []string{"-http", "-recorder=false"}, nil, false},
		{"flag on", []string{"-recorder"}, nil, true},
		{"env off", []string{"-http"}, map[string]string{envRecorder: "false"}, false},
		{"env on", nil, map[string]string{envRecorder: "true"}, true},
		{"flag beats env", []string{"-recorder=false"}, map[string]string{envRecorder: "true"}, false},
	}
	for _, tc := range cases {
		s, err := parseSettings(tc.args, envMap(tc.env), &bytes.Buffer{})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if s.recorder != tc.want {
			t.Errorf("%s: recorder = %v, want %v", tc.name, s.recorder, tc.want)
		}
	}
	s, err := parseSettings(nil, envMap(map[string]string{envRecordInterval: "2m", envHistoryDays: "30"}), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if s.recordInterval != 2*time.Minute || s.historyDays != 30 {
		t.Errorf("interval %s, days %d", s.recordInterval, s.historyDays)
	}
	for _, args := range [][]string{{"-record-interval", "5s"}, {"-record-interval", "2h"}, {"-history-days", "0"}, {"-history-days", "366"}} {
		if _, err := parseSettings(args, envMap(nil), &bytes.Buffer{}); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
	if _, err := parseSettings(nil, envMap(map[string]string{envRecorder: "maybe"}), &bytes.Buffer{}); err == nil {
		t.Error("bad HOMEBRIDGE_MCP_RECORDER accepted")
	}
}
