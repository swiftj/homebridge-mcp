package notify

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// Test secrets: distinctive so a leak is easy to spot.
var (
	testAppToken = strings.Repeat("A1", 15)
	testUserKey  = strings.Repeat("u7", 15)
	testBotToken = "123456789:" + strings.Repeat("Zq_-", 9)
	testNtfyTok  = "tk_ntfysecretvalue"
	testHookSec  = "hooksecretvalue123"
	testPassword = "smtp-password-xyz"
)

// validChannels returns one valid channel of each type.
func validChannels() map[string]Channel {
	return map[string]Channel{
		TypeNtfy:     {Type: TypeNtfy, Enabled: true, Settings: map[string]string{"url": "https://ntfy.example.com/alerts", "token": testNtfyTok}},
		TypePushover: {Type: TypePushover, Enabled: true, Settings: map[string]string{"appToken": testAppToken, "userKey": testUserKey}},
		TypeTelegram: {Type: TypeTelegram, Enabled: true, Settings: map[string]string{"botToken": testBotToken, "chatId": "-1001234567"}},
		TypeWebhook:  {Type: TypeWebhook, Enabled: true, Settings: map[string]string{"url": "https://hooks.example.com/in", "secretHeader": "X-Token: " + testHookSec}},
		TypeEmail: {Type: TypeEmail, Enabled: true, Settings: map[string]string{
			"host": "smtp.example.com", "port": "587", "username": "alerts", "password": testPassword,
			"from": "Homebridge <hb@example.com>", "to": "a@example.com, \"Doe, Jo\" <jo@example.org>", "tls": "starttls",
		}},
	}
}

func with(c Channel, kv ...string) Channel {
	c = cloneChannel(c)
	for i := 0; i < len(kv); i += 2 {
		if kv[i+1] == "<delete>" {
			delete(c.Settings, kv[i])
		} else {
			c.Settings[kv[i]] = kv[i+1]
		}
	}
	return c
}

func TestValidateChannelValid(t *testing.T) {
	ch := validChannels()
	ok := []Channel{
		ch[TypeNtfy], ch[TypePushover], ch[TypeTelegram], ch[TypeWebhook], ch[TypeEmail],
		with(ch[TypeNtfy], "token", "<delete>"),
		with(ch[TypeTelegram], "chatId", "@my_channel"),
		with(ch[TypeTelegram], "chatId", "42"),
		with(ch[TypeWebhook], "secretHeader", "<delete>"),
		with(ch[TypeWebhook], "url", "http://127.0.0.1:8080/hook"),
		with(ch[TypeWebhook], "url", "http://[::1]/hook"),
		with(ch[TypeWebhook], "url", "http://localhost/hook"),
		with(ch[TypeWebhook], "secretHeader", "Authorization: Bearer abc"),
		with(ch[TypeEmail], "username", "<delete>", "password", "<delete>", "tls", "<delete>"),
		with(ch[TypeEmail], "tls", "tls", "port", "465", "host", "192.0.2.1"),
		with(ch[TypeEmail], "to", "one@example.com"),
		{Type: TypeNtfy, Settings: map[string]string{"url": "https://ntfy.sh/x", "token": ""}}, // empty is absent
	}
	for _, c := range ok {
		if err := ValidateChannel(c); err != nil {
			t.Errorf("%s %v: %v", c.Type, c.Settings, err)
		}
	}
}

func TestValidateChannelInvalid(t *testing.T) {
	ch := validChannels()
	tooMany := strings.TrimSuffix(strings.Repeat("x@example.com,", 11), ",")
	bad := []struct {
		c    Channel
		want string // in the error
	}{
		{Channel{Type: "sms"}, "unknown channel type"},
		{with(ch[TypeNtfy], "priority", "5"), "unknown setting"},
		{with(ch[TypeNtfy], "url", "<delete>"), "url is required"},
		{with(ch[TypeNtfy], "url", "http://ntfy.example.com/t"), "https"},
		{with(ch[TypeNtfy], "url", "https://ntfy.example.com/"), "topic"},
		{with(ch[TypeNtfy], "url", "https://user:pw@ntfy.example.com/t"), "user info"},
		{with(ch[TypeNtfy], "url", "https://ntfy.example.com/t#frag"), "fragment"},
		{with(ch[TypeNtfy], "url", "ftp://ntfy.example.com/t"), "https"},
		{with(ch[TypeNtfy], "url", "https:///t"), "host"},
		{with(ch[TypeNtfy], "token", "has space"), "token"},
		{with(ch[TypeNtfy], "url", "https://ntfy.example.com/"+strings.Repeat("a", 2100)), "longer than"},
		{with(ch[TypeNtfy], "url", "https://ntfy.example.com/t\n"), "control"},
		{with(ch[TypeNtfy], "token", Redacted), Redacted},
		{with(ch[TypePushover], "appToken", "short-secret-value"), "appToken"},
		{with(ch[TypePushover], "userKey", strings.Repeat("u", 29)+"!"), "userKey"},
		{with(ch[TypeTelegram], "botToken", "nodigits:"+strings.Repeat("a", 35)), "botToken"},
		{with(ch[TypeTelegram], "botToken", "123:"+strings.Repeat("a", 34)), "botToken"},
		{with(ch[TypeTelegram], "chatId", "chat"), "chatId"},
		{with(ch[TypeTelegram], "chatId", "@abc"), "chatId"},
		{with(ch[TypeTelegram], "chatId", "99999999999999999999"), "chatId"},
		{with(ch[TypeWebhook], "url", "http://hooks.example.com/in"), "https"},
		{with(ch[TypeWebhook], "url", "http://10.0.0.1/in"), "https"},
		{with(ch[TypeWebhook], "secretHeader", "novalue"), "secretHeader"},
		{with(ch[TypeWebhook], "secretHeader", "X-Token:"), "secretHeader"},
		{with(ch[TypeWebhook], "secretHeader", "Bad Name: v"), "header name"},
		{with(ch[TypeWebhook], "secretHeader", "Host: v"), "Host"},
		{with(ch[TypeWebhook], "secretHeader", "content-type: v"), "content-type"},
		{with(ch[TypeWebhook], "secretHeader", "Connection: v"), "Connection"},
		{with(ch[TypeWebhook], "secretHeader", "Transfer-Encoding: v"), "Transfer-Encoding"},
		{with(ch[TypeWebhook], "secretHeader", "X-Token: "+Redacted), Redacted},
		{with(ch[TypeEmail], "host", "bad host"), "host"},
		{with(ch[TypeEmail], "host", "-bad.example.com"), "host"},
		{with(ch[TypeEmail], "port", "0"), "port"},
		{with(ch[TypeEmail], "port", "65536"), "port"},
		{with(ch[TypeEmail], "port", "+25"), "port"},
		{with(ch[TypeEmail], "password", "<delete>"), "together"},
		{with(ch[TypeEmail], "username", "<delete>"), "together"},
		{with(ch[TypeEmail], "from", "not an address"), "from"},
		{with(ch[TypeEmail], "to", "nobody"), "to"},
		{with(ch[TypeEmail], "to", tooMany), "more than 10"},
		{with(ch[TypeEmail], "tls", "none"), "tls"},
		{with(ch[TypeEmail], "from", "<delete>"), "from is required"},
	}
	secrets := []string{testAppToken, testUserKey, testBotToken, testNtfyTok, testHookSec, testPassword, "short-secret-value"}
	for _, b := range bad {
		err := ValidateChannel(b.c)
		if err == nil {
			t.Errorf("%s %v accepted", b.c.Type, b.c.Settings)
			continue
		}
		if !strings.Contains(err.Error(), b.want) {
			t.Errorf("%s %v: error %q does not mention %q", b.c.Type, b.c.Settings, err, b.want)
		}
		for _, s := range secrets {
			if strings.Contains(err.Error(), s) {
				t.Errorf("error %q echoes a secret", err)
			}
		}
	}
}

func TestSecretKeys(t *testing.T) {
	want := map[string][]string{
		TypeNtfy: {"token"}, TypePushover: {"appToken", "userKey"}, TypeTelegram: {"botToken"},
		TypeWebhook: {"secretHeader"}, TypeEmail: {"password"}, "sms": nil,
	}
	for typ, w := range want {
		if got := SecretKeys(typ); !slices.Equal(got, w) {
			t.Errorf("SecretKeys(%s) = %v", typ, got)
		}
	}
	k := SecretKeys(TypePushover)
	k[0] = "changed"
	if SecretKeys(TypePushover)[0] != "appToken" {
		t.Error("SecretKeys returned shared state")
	}
}

func TestRedactChannel(t *testing.T) {
	for typ, c := range validChannels() {
		orig := cloneChannel(c)
		r := RedactChannel(c)
		if !maps.Equal(c.Settings, orig.Settings) {
			t.Errorf("%s: RedactChannel changed its argument", typ)
		}
		for k, v := range r.Settings {
			secret := slices.Contains(SecretKeys(typ), k)
			switch {
			case typ == TypeWebhook && k == "secretHeader":
				if v != "X-Token: "+Redacted {
					t.Errorf("webhook secretHeader = %q", v)
				}
			case secret && v != Redacted:
				t.Errorf("%s.%s = %q", typ, k, v)
			case !secret && v != c.Settings[k]:
				t.Errorf("%s.%s changed to %q", typ, k, v)
			}
		}
		if r.Type != c.Type || r.Enabled != c.Enabled || len(r.Settings) != len(c.Settings) {
			t.Errorf("%s: %+v", typ, r)
		}
	}
	// An unset secret stays unset.
	r := RedactChannel(Channel{Type: TypeNtfy, Settings: map[string]string{"url": "https://ntfy.sh/t"}})
	if _, ok := r.Settings["token"]; ok {
		t.Error("unset token appeared")
	}
	if r := RedactChannel(Channel{Type: TypeNtfy}); r.Settings == nil {
		t.Error("nil settings")
	}
}
