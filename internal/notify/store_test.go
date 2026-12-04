package notify

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var fixedNow = time.Date(2026, 12, 4, 10, 30, 0, 0, time.UTC)

func openTest(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return fixedNow }
	return s
}

func TestStoreEmpty(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data", "nested")
	path := filepath.Join(dir, "notifications.json")
	s := openTest(t, path)
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v %v", fi, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file written at Open: %v", err)
	}
	if len(s.Channels()) != 0 {
		t.Error("channels in an empty store")
	}
	if _, ok := s.Channel(TypeNtfy); ok {
		t.Error("ntfy found")
	}
	if !reflect.DeepEqual(s.Rules(), DefaultRules()) {
		t.Errorf("rules = %+v", s.Rules())
	}
	if r, ok := s.Rule(RuleLowDisk); !ok || r.Threshold != 10 {
		t.Errorf("low_disk = %+v %v", r, ok)
	}
	if _, ok := s.Rule("nope"); ok {
		t.Error("unknown rule found")
	}
	if ok, err := s.RemoveChannel(TypeEmail); ok || err != nil {
		t.Errorf("remove = %v %v", ok, err)
	}
}

func TestStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notifications.json")
	s := openTest(t, path)
	var want []Channel
	for _, typ := range []string{TypeEmail, TypeTelegram, TypeWebhook, TypeNtfy, TypePushover} {
		c := validChannels()[typ]
		c.Updated = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) // ignored
		got, err := s.SetChannel(c)
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if !got.Updated.Equal(fixedNow) || !maps.Equal(got.Settings, c.Settings) || !got.Enabled {
			t.Errorf("%s stored %+v", typ, got)
		}
	}
	for _, typ := range Types {
		c, _ := s.Channel(typ)
		want = append(want, c)
	}
	if got := s.Channels(); !reflect.DeepEqual(got, want) {
		t.Errorf("Channels = %+v", got)
	}
	for i, c := range s.Channels() {
		if c.Type != Types[i] {
			t.Errorf("order: %d is %s", i, c.Type)
		}
	}
	hm := Rule{Name: RuleHighMemory, Enabled: false, Threshold: 80, ForMinutes: 5, CooldownMinutes: 30,
		QuietHours: &QuietHours{Start: "22:00", End: "07:00"}}
	if err := s.SetRule(hm); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", fi, err)
	}
	var raw map[string]any
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &raw); err != nil || raw["version"] != float64(1) {
		t.Fatalf("file: %s", data)
	}

	s2 := openTest(t, path)
	if got := s2.Channels(); !reflect.DeepEqual(got, want) {
		t.Errorf("reopened channels = %+v\nwant %+v", got, want)
	}
	if r, _ := s2.Rule(RuleHighMemory); !reflect.DeepEqual(r, hm) {
		t.Errorf("reopened rule = %+v", r)
	}
	if !reflect.DeepEqual(s2.Rules(), s.Rules()) {
		t.Error("rules differ after reopening")
	}

	if ok, err := s2.RemoveChannel(TypeTelegram); !ok || err != nil {
		t.Fatalf("remove = %v %v", ok, err)
	}
	s3 := openTest(t, path)
	if _, ok := s3.Channel(TypeTelegram); ok || len(s3.Channels()) != 4 {
		t.Error("removal not persisted")
	}
}

func TestStoreReturnsCopies(t *testing.T) {
	s := openTest(t, filepath.Join(t.TempDir(), "n.json"))
	stored, err := s.SetChannel(validChannels()[TypeNtfy])
	if err != nil {
		t.Fatal(err)
	}
	stored.Settings["url"] = "changed"
	c, _ := s.Channel(TypeNtfy)
	c.Settings["url"] = "changed"
	s.Channels()[0].Settings["url"] = "changed"
	if c, _ := s.Channel(TypeNtfy); c.Settings["url"] != "https://ntfy.example.com/alerts" {
		t.Error("store state changed through a returned channel")
	}

	in := Rule{Name: RuleHomebridgeDown, Enabled: true, ForMinutes: 3, CooldownMinutes: 10, QuietHours: &QuietHours{Start: "01:00", End: "02:00"}}
	if err := s.SetRule(in); err != nil {
		t.Fatal(err)
	}
	in.QuietHours.Start = "05:00"
	r, _ := s.Rule(RuleHomebridgeDown)
	r.QuietHours.Start = "06:00"
	s.Rules()[0].QuietHours.Start = "07:00"
	if r, _ := s.Rule(RuleHomebridgeDown); r.QuietHours.Start != "01:00" {
		t.Errorf("quiet hours changed: %+v", r.QuietHours)
	}
}

func TestSetChannelCleansAndValidates(t *testing.T) {
	s := openTest(t, filepath.Join(t.TempDir(), "n.json"))
	c := Channel{Type: TypeNtfy, Enabled: true, Settings: map[string]string{"url": "  https://ntfy.sh/t \t", "token": " "}}
	got, err := s.SetChannel(c)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got.Settings, map[string]string{"url": "https://ntfy.sh/t"}) {
		t.Errorf("settings = %v", got.Settings)
	}
	if _, err := s.SetChannel(Channel{Type: TypeNtfy, Settings: map[string]string{"url": "http://ntfy.sh/t"}}); err == nil {
		t.Error("invalid channel stored")
	}
	if c, _ := s.Channel(TypeNtfy); c.Settings["url"] != "https://ntfy.sh/t" {
		t.Error("failed set changed the store")
	}
	if _, err := s.SetChannel(Channel{Type: "sms"}); err == nil {
		t.Error("unknown type stored")
	}
}

func TestSetChannelRestoresRedacted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "n.json")
	s := openTest(t, path)
	for _, c := range validChannels() {
		if _, err := s.SetChannel(c); err != nil {
			t.Fatal(err)
		}
	}
	// Round trip through RedactChannel keeps every secret.
	for _, c := range s.Channels() {
		got, err := s.SetChannel(RedactChannel(c))
		if err != nil {
			t.Fatalf("%s: %v", c.Type, err)
		}
		if !maps.Equal(got.Settings, c.Settings) {
			t.Errorf("%s: %v, want %v", c.Type, got.Settings, c.Settings)
		}
	}
	// A new URL with the kept token.
	got, err := s.SetChannel(Channel{Type: TypeNtfy, Settings: map[string]string{"url": "https://ntfy.sh/new", "token": Redacted}})
	if err != nil || got.Settings["token"] != testNtfyTok || got.Settings["url"] != "https://ntfy.sh/new" {
		t.Errorf("ntfy = %v %v", got.Settings, err)
	}
	// A new header name keeps the stored value.
	got, err = s.SetChannel(Channel{Type: TypeWebhook, Settings: map[string]string{"url": "https://h.example.com/", "secretHeader": "X-Other:" + Redacted}})
	if err != nil || got.Settings["secretHeader"] != "X-Other: "+testHookSec {
		t.Errorf("webhook = %v %v", got.Settings, err)
	}
	// The whole header redacted keeps the stored header.
	got, err = s.SetChannel(Channel{Type: TypeWebhook, Settings: map[string]string{"url": "https://h.example.com/", "secretHeader": Redacted}})
	if err != nil || got.Settings["secretHeader"] != "X-Other: "+testHookSec {
		t.Errorf("webhook = %v %v", got.Settings, err)
	}
	// Reopened, the secrets are still there.
	s2 := openTest(t, path)
	if c, _ := s2.Channel(TypePushover); c.Settings["appToken"] != testAppToken {
		t.Error("secret lost")
	}

	// Errors: nothing stored to keep, or not a secret.
	empty := openTest(t, filepath.Join(t.TempDir(), "n.json"))
	for _, c := range []Channel{
		{Type: TypeNtfy, Settings: map[string]string{"url": "https://ntfy.sh/t", "token": Redacted}},
		{Type: TypeWebhook, Settings: map[string]string{"url": "https://h.example.com/", "secretHeader": "X-A: " + Redacted}},
	} {
		if _, err := empty.SetChannel(c); err == nil || !strings.Contains(err.Error(), "no stored") {
			t.Errorf("%s: %v", c.Type, err)
		}
	}
	if _, err := s.SetChannel(Channel{Type: TypeNtfy, Settings: map[string]string{"url": Redacted}}); err == nil || !strings.Contains(err.Error(), "not a secret") {
		t.Errorf("redacted url: %v", err)
	}
	// The email password is kept only while one is stored.
	if _, err := s.SetChannel(with(validChannels()[TypeEmail], "username", "<delete>", "password", "<delete>")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetChannel(with(validChannels()[TypeEmail], "password", Redacted)); err == nil {
		t.Error("password kept though none is stored")
	} else if strings.Contains(err.Error(), testPassword) {
		t.Error("error echoes the password")
	}
}

func TestSetRule(t *testing.T) {
	s := openTest(t, filepath.Join(t.TempDir(), "n.json"))
	if err := s.SetRule(Rule{Name: RuleLowDisk, Threshold: 150}); err == nil {
		t.Error("invalid rule stored")
	}
	if err := s.SetRule(Rule{Name: "nope"}); err == nil {
		t.Error("unknown rule stored")
	}
	if !reflect.DeepEqual(s.Rules(), DefaultRules()) {
		t.Error("failed SetRule changed the rules")
	}
	r := Rule{Name: RuleNewError, Enabled: true, CooldownMinutes: 120}
	if err := s.SetRule(r); err != nil {
		t.Fatal(err)
	}
	rules := s.Rules()
	if rules[len(rules)-1] != r {
		t.Errorf("new_error = %+v", rules[len(rules)-1])
	}
	for i, d := range DefaultRules()[:len(rules)-1] {
		if !reflect.DeepEqual(rules[i], d) {
			t.Errorf("%s changed", d.Name)
		}
	}
}

func TestStoredRuleMergedOverDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "n.json")
	data := `{"version": 1, "channels": {}, "rules": {
		"high_memory": {"enabled": false},
		"child_bridge_crash_loop": {"name": "child_bridge_crash_loop", "threshold": 5, "futureField": true}
	}}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, path)
	hm, _ := s.Rule(RuleHighMemory)
	if want := (Rule{Name: RuleHighMemory, Enabled: false, Threshold: 90, ForMinutes: 10, CooldownMinutes: 60}); hm != want {
		t.Errorf("high_memory = %+v", hm)
	}
	cl, _ := s.Rule(RuleChildBridgeCrashLoop)
	if want := (Rule{Name: RuleChildBridgeCrashLoop, Enabled: true, Threshold: 5, ForMinutes: 10, CooldownMinutes: 60}); cl != want {
		t.Errorf("crash loop = %+v", cl)
	}
	if hd, _ := s.Rule(RuleHomebridgeDown); hd != DefaultRules()[0] {
		t.Errorf("homebridge_down = %+v", hd)
	}
}

func TestOpenRefusesBadFiles(t *testing.T) {
	ch, _ := json.Marshal(validChannels()[TypePushover])
	badPushover := strings.Replace(string(ch), testAppToken, "leaky-secret-token", 1)
	cases := map[string]string{
		"bad json":          `{"version": 1, `,
		"no version":        `{"channels": {}}`,
		"version 2":         `{"version": 2}`,
		"type mismatch":     `{"version": 1, "channels": {"ntfy": ` + string(ch) + `}}`,
		"invalid channel":   `{"version": 1, "channels": {"pushover": ` + badPushover + `}}`,
		"unknown rule":      `{"version": 1, "rules": {"nope": {}}}`,
		"invalid rule":      `{"version": 1, "rules": {"low_disk": {"threshold": 0}}}`,
		"rule name differs": `{"version": 1, "rules": {"low_disk": {"name": "high_memory"}}}`,
		"rule bad type":     `{"version": 1, "rules": {"low_disk": {"threshold": "x"}}}`,
		"channels not map":  `{"version": 1, "channels": []}`,
	}
	for name, data := range cases {
		path := filepath.Join(t.TempDir(), "n.json")
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Open(path)
		if err == nil {
			t.Errorf("%s: opened", name)
			continue
		}
		if strings.Contains(err.Error(), "leaky-secret-token") {
			t.Errorf("%s: error echoes a secret: %v", name, err)
		}
	}

	dir := t.TempDir()
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, []byte(`{"version": 1, "x": "`+strings.Repeat("a", 1<<20)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(big); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("big file: %v", err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(sub); err == nil {
		t.Error("directory opened")
	}
	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte(`{"version": 1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("symlink: %v", err)
	}
}

func TestOpenNarrowsMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "n.json")
	if err := os.WriteFile(path, []byte(`{"version": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	openTest(t, path)
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
}

func TestStoreWriteFailureLeavesStateUnchanged(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, filepath.Join(dir, "n.json"))
	if _, err := s.SetChannel(validChannels()[TypeNtfy]); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if _, err := s.SetChannel(validChannels()[TypePushover]); err == nil {
		t.Fatal("write to a read-only directory succeeded")
	}
	if err := s.SetRule(Rule{Name: RuleNewError, Enabled: true}); err == nil {
		t.Fatal("write to a read-only directory succeeded")
	}
	if ok, err := s.RemoveChannel(TypeNtfy); ok || err == nil {
		t.Fatal("remove succeeded")
	}
	if len(s.Channels()) != 1 || !reflect.DeepEqual(s.Rules(), DefaultRules()) {
		t.Error("failed writes changed the store")
	}
}

func TestStoreConcurrent(t *testing.T) {
	s := openTest(t, filepath.Join(t.TempDir(), "n.json"))
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 5 {
				_ = s.SetRule(Rule{Name: RuleHomebridgeDown, Enabled: true, ForMinutes: i*10 + j})
				_, _ = s.SetChannel(with(validChannels()[TypeNtfy], "url", fmt.Sprintf("https://ntfy.sh/t%d", j)))
				_ = s.Rules()
				_ = s.Channels()
			}
		}()
	}
	wg.Wait()
	if len(s.Channels()) != 1 {
		t.Error(s.Channels())
	}
}
