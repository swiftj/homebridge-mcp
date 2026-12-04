package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/notify"
	"github.com/swiftj/homebridge-mcp/internal/watchdog"
)

// fakeSender records messages; err, when set, fails every send.
type fakeSender struct {
	mu   sync.Mutex
	sent []string // "<type>: <title>"
	err  error
}

func (f *fakeSender) Send(_ context.Context, c notify.Channel, msg notify.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, c.Type+": "+msg.Title)
	return f.err
}

func (f *fakeSender) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

// fakeAlerts implements AlertSource.
type fakeAlerts struct{ all []watchdog.Alert }

func (f fakeAlerts) Active() []watchdog.Alert {
	var out []watchdog.Alert
	for _, a := range f.all {
		if a.Cleared == nil {
			out = append(out, a)
		}
	}
	return out
}

func (f fakeAlerts) Alerts(since time.Time) []watchdog.Alert {
	var out []watchdog.Alert
	for _, a := range f.all {
		if a.Cleared == nil || !a.Cleared.Before(since) {
			out = append(out, a)
		}
	}
	return out
}

type notifySession struct {
	cs     *mcp.ClientSession
	store  *notify.Store
	sender *fakeSender
	mem    *memoryChanges
}

func connectNotify(t *testing.T, scope auth.Scope, answer string, set func(*Options)) *notifySession {
	t.Helper()
	store, err := notify.Open(filepath.Join(t.TempDir(), "notifications.json"))
	if err != nil {
		t.Fatal(err)
	}
	ns := &notifySession{store: store, sender: &fakeSender{}, mem: &memoryChanges{}}
	opts := Options{
		Principal: auth.Principal{Name: "laptop", Scope: scope}, Elicitation: true,
		Changes: ns.mem, Notifications: store, Sender: ns.sender,
	}
	if set != nil {
		set(&opts)
	}
	ns.cs = connectPolicy(t, New("test", &fakeHomebridge{}, opts), func(*mcp.ElicitRequest) string { return answer })
	return ns
}

var notificationTools = []string{"list_notification_channels", "set_notification_channel", "remove_notification_channel", "send_test_notification", "list_alert_rules", "set_alert_rule"}

func TestNotificationToolsRegistration(t *testing.T) {
	names := toolNames(t, connect(t, &fakeHomebridge{}))
	for _, n := range append(slices.Clone(notificationTools), "list_alerts") {
		if slices.Contains(names, n) {
			t.Errorf("%s registered without a notification store", n)
		}
	}
	admin := toolNames(t, connectNotify(t, auth.ScopeAdmin, "accept", nil).cs)
	for _, n := range notificationTools {
		if !slices.Contains(admin, n) {
			t.Errorf("%s missing for admin", n)
		}
	}
	read := toolNames(t, connectNotify(t, auth.ScopeRead, "accept", nil).cs)
	for _, n := range notificationTools {
		want := n == "list_notification_channels" || n == "list_alert_rules"
		if slices.Contains(read, n) != want {
			t.Errorf("read scope: %s registered = %v", n, !want)
		}
	}
	ns := connectNotify(t, auth.ScopeAdmin, "accept", nil)
	set := toolByName(t, ns.cs, "set_notification_channel")
	if set.Annotations == nil || set.Annotations.OpenWorldHint == nil || !*set.Annotations.OpenWorldHint || !set.Annotations.IdempotentHint {
		t.Errorf("set_notification_channel annotations = %+v", set.Annotations)
	}
}

func TestNotificationChannels(t *testing.T) {
	ns := connectNotify(t, auth.ScopeAdmin, "accept", nil)
	var list channelsOutput
	structured(t, call(t, ns.cs, "list_notification_channels", nil), &list)
	if len(list.Channels) != 0 || len(list.Unconfigured) != len(notify.Types) {
		t.Fatalf("empty list = %+v", list)
	}

	res := call(t, ns.cs, "set_notification_channel", map[string]any{
		"channel": "pushover", "settings": map[string]any{"appToken": "azGDORePK8gMaC0QOYAMyEEuzJnyUi", "userKey": "uQiRzpo4DXghDmr9QzzfQu27cmVRsG"},
		"sendTest": true,
	})
	var out setChannelOutput
	structured(t, res, &out)
	if out.Channel.Settings["appToken"] != notify.Redacted || out.Channel.Settings["userKey"] != notify.Redacted || !out.Channel.Enabled {
		t.Errorf("channel = %+v", out.Channel)
	}
	if strings.Contains(text(res), "azGDORe") {
		t.Errorf("secret in output: %s", text(res))
	}
	if len(out.Test) != 1 || !out.Test[0].OK || out.Change == "" {
		t.Errorf("out = %+v", out)
	}
	if got := ns.sender.list(); len(got) != 1 || got[0] != "pushover: homebridge-mcp test notification" {
		t.Errorf("sent = %v", got)
	}
	entries := ns.mem.all()
	if len(entries) != 1 || entries[0].Kind != changes.KindNotify || entries[0].Tool != "set_notification_channel" || !strings.Contains(entries[0].Summary, "Added the pushover") {
		t.Errorf("changes = %+v", entries)
	}
	if b, _ := json.Marshal(entries[0]); strings.Contains(string(b), "azGDORe") {
		t.Errorf("secret in change history: %s", b)
	}

	// Sending the redacted channel back keeps the secrets; a second test
	// within a minute is refused.
	structured(t, call(t, ns.cs, "set_notification_channel", map[string]any{
		"channel": "pushover", "settings": out.Channel.Settings, "sendTest": true,
	}), &out)
	if c, _ := ns.store.Channel("pushover"); c.Settings["appToken"] != "azGDORePK8gMaC0QOYAMyEEuzJnyUi" {
		t.Errorf("stored = %+v", c.Settings)
	}
	if len(out.Test) != 1 || out.Test[0].OK || !strings.Contains(out.Test[0].Error, "less than a minute ago") {
		t.Errorf("rate limit: %+v", out.Test)
	}

	res = call(t, ns.cs, "set_notification_channel", map[string]any{"channel": "telegram", "settings": map[string]any{"botToken": "nope"}})
	if !res.IsError {
		t.Errorf("invalid channel accepted: %s", text(res))
	}

	structured(t, call(t, ns.cs, "list_notification_channels", nil), &list)
	if len(list.Channels) != 1 || list.Channels[0].Type != "pushover" || slices.Contains(list.Unconfigured, "pushover") {
		t.Errorf("list = %+v", list)
	}
}

func TestSendTestNotification(t *testing.T) {
	ns := connectNotify(t, auth.ScopeAdmin, "accept", nil)
	res := call(t, ns.cs, "send_test_notification", nil)
	if !res.IsError || !strings.Contains(text(res), "no notification channel is enabled") {
		t.Errorf("no channels: %s", text(res))
	}
	if _, err := ns.store.SetChannel(notify.Channel{Type: notify.TypeWebhook, Enabled: true, Settings: map[string]string{"url": "https://hooks.example.com/hb"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ns.store.SetChannel(notify.Channel{Type: notify.TypeNtfy, Enabled: false, Settings: map[string]string{"url": "https://ntfy.sh/homebridge-x"}}); err != nil {
		t.Fatal(err)
	}
	res = call(t, ns.cs, "send_test_notification", map[string]any{"channel": "ntfy"})
	if !res.IsError || !strings.Contains(text(res), "disabled") {
		t.Errorf("disabled: %s", text(res))
	}
	ns.sender.err = errors.New("HTTP 500")
	res = call(t, ns.cs, "send_test_notification", nil)
	if !res.IsError || !strings.Contains(text(res), "webhook: failed: HTTP 500") {
		t.Errorf("failure: %s", text(res))
	}
	if got := ns.sender.list(); len(got) != 1 || !strings.HasPrefix(got[0], "webhook:") {
		t.Errorf("sent = %v", got)
	}
}

func TestRemoveNotificationChannel(t *testing.T) {
	ns := connectNotify(t, auth.ScopeAdmin, "decline", nil)
	if _, err := ns.store.SetChannel(notify.Channel{Type: notify.TypeWebhook, Enabled: true, Settings: map[string]string{"url": "https://hooks.example.com/hb"}}); err != nil {
		t.Fatal(err)
	}
	if res := call(t, ns.cs, "remove_notification_channel", map[string]any{"channel": "webhook"}); !strings.Contains(text(res), "declined") {
		t.Errorf("declined removal went ahead: %s", text(res))
	}
	if _, ok := ns.store.Channel("webhook"); !ok {
		t.Fatal("removed without confirmation")
	}

	ns2 := connectNotify(t, auth.ScopeAdmin, "accept", func(o *Options) { o.Notifications = ns.store })
	var out map[string]any
	structured(t, call(t, ns2.cs, "remove_notification_channel", map[string]any{"channel": "webhook"}), &out)
	if out["removed"] != true || out["change"] == nil {
		t.Errorf("out = %v", out)
	}
	if _, ok := ns.store.Channel("webhook"); ok {
		t.Error("not removed")
	}
	structured(t, call(t, ns2.cs, "remove_notification_channel", map[string]any{"channel": "webhook"}), &out)
	if out["removed"] != false {
		t.Errorf("second removal = %v", out)
	}
}

func TestAlertRules(t *testing.T) {
	ns := connectNotify(t, auth.ScopeAdmin, "accept", nil)
	var list struct {
		Rules []ruleOut `json:"rules"`
	}
	structured(t, call(t, ns.cs, "list_alert_rules", nil), &list)
	if len(list.Rules) != len(notify.RuleNames) {
		t.Fatalf("rules = %+v", list.Rules)
	}
	for _, r := range list.Rules {
		if r.Meaning == "" {
			t.Errorf("%s has no meaning", r.Name)
		}
	}

	var out struct {
		Rule   ruleOut `json:"rule"`
		Change string  `json:"change"`
	}
	structured(t, call(t, ns.cs, "set_alert_rule", map[string]any{
		"rule": "low_disk", "threshold": 15, "quietHours": map[string]any{"start": "22:00", "end": "07:00"},
	}), &out)
	if out.Rule.Threshold != 15 || !out.Rule.Enabled || out.Rule.QuietHours == nil || out.Rule.QuietHours.Start != "22:00" || out.Change == "" {
		t.Errorf("out = %+v", out)
	}
	if !strings.Contains(out.Rule.Meaning, "15%") {
		t.Errorf("meaning = %q", out.Rule.Meaning)
	}
	if r, _ := ns.store.Rule("low_disk"); r.Threshold != 15 || r.CooldownMinutes != 60 {
		t.Errorf("stored = %+v", r)
	}
	entries := ns.mem.all()
	if len(entries) != 1 || !strings.Contains(entries[0].Summary, "threshold 10 to 15") || !strings.Contains(entries[0].Summary, "quiet hours 22:00-07:00") {
		t.Errorf("changes = %+v", entries)
	}

	out.Rule = ruleOut{}
	structured(t, call(t, ns.cs, "set_alert_rule", map[string]any{"rule": "low_disk", "clearQuietHours": true, "enabled": false}), &out)
	if out.Rule.QuietHours != nil || out.Rule.Enabled || out.Rule.Threshold != 15 {
		t.Errorf("cleared = %+v", out.Rule)
	}
	if res := call(t, ns.cs, "set_alert_rule", map[string]any{"rule": "low_disk", "threshold": 150}); !res.IsError {
		t.Errorf("threshold 150 accepted: %s", text(res))
	}
	if res := call(t, ns.cs, "set_alert_rule", map[string]any{"rule": "homebridge_down", "quietHours": map[string]any{"start": "25:00", "end": "07:00"}}); !res.IsError {
		t.Errorf("bad quiet hours accepted: %s", text(res))
	}
	if res := call(t, ns.cs, "set_alert_rule", map[string]any{"rule": "nope"}); !res.IsError {
		t.Errorf("unknown rule accepted")
	}
}

func TestListAlertsAndResource(t *testing.T) {
	now := time.Now().UTC()
	cleared := now.Add(-2 * time.Hour)
	old := now.Add(-50 * time.Hour)
	src := fakeAlerts{all: []watchdog.Alert{
		{ID: "homebridge_down:homebridge:1", Rule: "homebridge_down", Subject: "homebridge", Summary: "Homebridge has been down for 2 minutes", Severity: "critical", Started: now.Add(-time.Minute)},
		{ID: "low_disk:disk:1", Rule: "low_disk", Subject: "disk", Summary: "Disk space is low", Severity: "critical", Started: now.Add(-3 * time.Hour), Cleared: &cleared},
		{ID: "low_disk:disk:0", Rule: "low_disk", Subject: "disk", Summary: "old", Severity: "critical", Started: old.Add(-time.Hour), Cleared: &old},
	}}
	ns := connectNotify(t, auth.ScopeRead, "accept", func(o *Options) { o.Alerts = src })
	var out alertsOutput
	res := call(t, ns.cs, "list_alerts", nil)
	structured(t, res, &out)
	if len(out.Active) != 1 || len(out.Cleared) != 1 || out.Hours != 24 || out.Cleared[0].ID != "low_disk:disk:1" {
		t.Errorf("out = %+v", out)
	}
	if !strings.Contains(text(res), "untrusted") {
		t.Errorf("text not wrapped: %s", text(res))
	}
	structured(t, call(t, ns.cs, "list_alerts", map[string]any{"hours": 72}), &out)
	if len(out.Cleared) != 2 {
		t.Errorf("72 hours = %+v", out)
	}
	if res := call(t, ns.cs, "list_alerts", map[string]any{"hours": 500}); !res.IsError {
		t.Error("hours 500 accepted")
	}

	rc := readResource(t, ns.cs, alertsURI)
	var active []watchdog.Alert
	if err := json.Unmarshal([]byte(rc.Text), &active); err != nil {
		t.Fatalf("%s: %v", rc.Text, err)
	}
	if len(active) != 1 || active[0].Rule != "homebridge_down" {
		t.Errorf("resource = %s", rc.Text)
	}
}

func TestAlertNotifier(t *testing.T) {
	store, err := notify.Open(filepath.Join(t.TempDir(), "n.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []notify.Channel{
		{Type: notify.TypeWebhook, Enabled: true, Settings: map[string]string{"url": "https://hooks.example.com/hb"}},
		{Type: notify.TypeNtfy, Enabled: false, Settings: map[string]string{"url": "https://ntfy.sh/homebridge-x"}},
	} {
		if _, err := store.SetChannel(c); err != nil {
			t.Fatal(err)
		}
	}
	sender := &fakeSender{}
	n := AlertNotifier(store, sender)
	a := watchdog.Alert{ID: "x", Rule: "low_disk", Subject: "disk", Summary: "Disk space is low", Severity: notify.SeverityCritical, Started: time.Now()}
	d := n(context.Background(), a, watchdog.EventStarted)
	if len(d) != 1 || d[0].Channel != "webhook" || !d[0].OK || d[0].Event != watchdog.EventStarted {
		t.Errorf("deliveries = %+v", d)
	}
	if got := sender.list(); len(got) != 1 || !strings.Contains(got[0], "Disk space is low") {
		t.Errorf("sent = %v", got)
	}
	sender.err = errors.New("boom")
	d = n(context.Background(), a, watchdog.EventCleared)
	if len(d) != 1 || d[0].OK || d[0].Error != "boom" {
		t.Errorf("failed deliveries = %+v", d)
	}
}

func TestRequestedRestarts(t *testing.T) {
	if RequestedRestarts(nil) != nil {
		t.Error("nil log gives a function")
	}
	mem := &memoryChanges{}
	at := time.Now().Add(-time.Hour)
	if _, err := mem.Record(changes.Entry{Kind: changes.KindChildBridge, Time: at, Details: map[string]any{"deviceId": "0E:AA:BB:CC:DD:EE"}}, nil); err != nil {
		t.Fatal(err)
	}
	f := RequestedRestarts(mem)
	if !f("0EAABBCCDDEE", at.Add(30*time.Second)) && !f("0E:AA:BB:CC:DD:EE", at.Add(30*time.Second)) {
		t.Error("requested restart not seen")
	}
	if f("0E:AA:BB:CC:DD:EE", at.Add(10*time.Minute)) {
		t.Error("crash long after the request counted as requested")
	}
	if f("0E:11:22:33:44:55", at.Add(30*time.Second)) {
		t.Error("other bridge counted as requested")
	}
}
