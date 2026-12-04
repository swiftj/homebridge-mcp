package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var eventTime = time.Date(2026, 12, 4, 9, 15, 0, 0, time.UTC)

func testMessage() Message {
	return Message{
		Title:    "Low disk space",
		Body:     "Only 4% free on /var/lib/homebridge.\nClean up backups.",
		Severity: SeverityCritical,
		Time:     eventTime,
		Tags:     []string{"homebridge", "rule:low_disk"},
	}
}

// captured is one request a test server saw.
type captured struct {
	method, path string
	header       http.Header
	body         []byte
}

// recorder starts a server that records requests and answers with status
// and body.
func recorder(t *testing.T, tlsServer bool, status int, answer string) (*httptest.Server, chan captured) {
	t.Helper()
	got := make(chan captured, 4)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- captured{r.Method, r.URL.Path, r.Header.Clone(), body}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	})
	var srv *httptest.Server
	if tlsServer {
		srv = httptest.NewTLSServer(h)
	} else {
		srv = httptest.NewServer(h)
	}
	t.Cleanup(srv.Close)
	return srv, got
}

func assertNoSecret(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	for _, s := range []string{testAppToken, testUserKey, testBotToken, testNtfyTok, testHookSec, testPassword,
		url.PathEscape(testBotToken), strings.SplitN(testBotToken, ":", 2)[1]} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error %q contains a secret", err)
		}
	}
}

func TestSendNtfy(t *testing.T) {
	srv, got := recorder(t, true, 200, `{"id":"x"}`)
	s := &Sender{HTTP: srv.Client()}
	c := with(validChannels()[TypeNtfy], "url", srv.URL+"/alerts")
	if err := s.Send(context.Background(), c, testMessage()); err != nil {
		t.Fatal(err)
	}
	r := <-got
	if r.method != http.MethodPost || r.path != "/alerts" {
		t.Errorf("%s %s", r.method, r.path)
	}
	want := map[string]string{
		"Title": "Low disk space", "Priority": "5", "Tags": "homebridge,rule:low_disk",
		"Authorization": "Bearer " + testNtfyTok, "User-Agent": "homebridge-mcp",
		"Content-Type": "text/plain; charset=utf-8",
	}
	for k, v := range want {
		if r.header.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, r.header.Get(k), v)
		}
	}
	if string(r.body) != testMessage().Body {
		t.Errorf("body %q", r.body)
	}

	// Priorities, no token, a non-ASCII title.
	m := testMessage()
	m.Title = "Température élevée"
	m.Tags = nil
	for sev, p := range map[string]string{SeverityWarning: "4", SeverityInfo: "3", SeverityResolved: "3", "bogus": "3"} {
		m.Severity = sev
		if err := s.Send(context.Background(), with(c, "token", "<delete>"), m); err != nil {
			t.Fatal(err)
		}
		r := <-got
		if r.header.Get("Priority") != p || r.header.Get("Authorization") != "" || r.header.Get("Tags") != "" {
			t.Errorf("%s: %v", sev, r.header)
		}
		title, err := new(mime.WordDecoder).DecodeHeader(r.header.Get("Title"))
		if err != nil || title != m.Title || !strings.HasPrefix(r.header.Get("Title"), "=?utf-8?q?") {
			t.Errorf("title %q -> %q %v", r.header.Get("Title"), title, err)
		}
	}
}

func TestSendNtfyError(t *testing.T) {
	srv, _ := recorder(t, true, 403, `{"error":"forbidden"}`)
	s := &Sender{HTTP: srv.Client()}
	err := s.Send(context.Background(), with(validChannels()[TypeNtfy], "url", srv.URL+"/t"), testMessage())
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.HasPrefix(err.Error(), "ntfy:") {
		t.Errorf("err = %v", err)
	}
	assertNoSecret(t, err)
}

func TestSendPushover(t *testing.T) {
	srv, got := recorder(t, true, 200, `{"status":1,"request":"abc"}`)
	s := &Sender{HTTP: srv.Client(), PushoverURL: srv.URL + "/"}
	if err := s.Send(context.Background(), validChannels()[TypePushover], testMessage()); err != nil {
		t.Fatal(err)
	}
	r := <-got
	if r.path != "/1/messages.json" || r.header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		t.Errorf("%s %v", r.path, r.header)
	}
	form, err := url.ParseQuery(string(r.body))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"token": testAppToken, "user": testUserKey, "title": "Low disk space", "message": testMessage().Body,
		"priority": "1", "timestamp": "1796375700",
	}
	for k, v := range want {
		if form.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, form.Get(k), v)
		}
	}
	m := testMessage()
	m.Severity = SeverityWarning
	m.Body = strings.Repeat("é", 1500)
	if err := s.Send(context.Background(), validChannels()[TypePushover], m); err != nil {
		t.Fatal(err)
	}
	form, _ = url.ParseQuery(string((<-got).body))
	if form.Get("priority") != "0" || utf8.RuneCountInString(form.Get("message")) != 1024 || !strings.HasSuffix(form.Get("message"), "…") {
		t.Errorf("priority %q, message of %d characters", form.Get("priority"), utf8.RuneCountInString(form.Get("message")))
	}
}

func TestSendPushoverErrors(t *testing.T) {
	srv, _ := recorder(t, true, 400, `{"user":"invalid","errors":["user identifier is not a valid user, group, or subscribed user key `+testUserKey+`"],"status":0}`)
	s := &Sender{HTTP: srv.Client(), PushoverURL: srv.URL}
	err := s.Send(context.Background(), validChannels()[TypePushover], testMessage())
	if err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "user identifier is not a valid") {
		t.Errorf("err = %v", err)
	}
	assertNoSecret(t, err)

	srv2, _ := recorder(t, true, 200, `{"status":0,"errors":["application token is invalid"]}`)
	s.PushoverURL, s.HTTP = srv2.URL, srv2.Client()
	err = s.Send(context.Background(), validChannels()[TypePushover], testMessage())
	if err == nil || !strings.Contains(err.Error(), "application token is invalid") {
		t.Errorf("err = %v", err)
	}

	long := strings.Repeat("x", 1000)
	srv3, _ := recorder(t, true, 500, `{"status":0,"errors":["`+long+`"]}`)
	s.PushoverURL, s.HTTP = srv3.URL, srv3.Client()
	err = s.Send(context.Background(), validChannels()[TypePushover], testMessage())
	if err == nil || strings.Contains(err.Error(), long[:201]) || !strings.Contains(err.Error(), "…") {
		t.Errorf("description not cut: %v", err)
	}
}

func TestSendTelegram(t *testing.T) {
	srv, got := recorder(t, true, 200, `{"ok":true,"result":{}}`)
	s := &Sender{HTTP: srv.Client(), TelegramURL: srv.URL}
	if err := s.Send(context.Background(), validChannels()[TypeTelegram], testMessage()); err != nil {
		t.Fatal(err)
	}
	r := <-got
	if r.path != "/bot"+testBotToken+"/sendMessage" || r.header.Get("Content-Type") != "application/json" {
		t.Errorf("%s %v", r.path, r.header)
	}
	var p map[string]any
	if err := json.Unmarshal(r.body, &p); err != nil {
		t.Fatal(err)
	}
	if p["chat_id"] != float64(-1001234567) || p["text"] != "Low disk space\n\n"+testMessage().Body || len(p) != 2 {
		t.Errorf("payload %v", p)
	}
	if err := s.Send(context.Background(), with(validChannels()[TypeTelegram], "chatId", "@my_channel"), testMessage()); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal((<-got).body, &p); err != nil || p["chat_id"] != "@my_channel" {
		t.Errorf("payload %v %v", p, err)
	}
}

func TestSendTelegramErrors(t *testing.T) {
	srv, _ := recorder(t, true, 400, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`)
	s := &Sender{HTTP: srv.Client(), TelegramURL: srv.URL}
	err := s.Send(context.Background(), validChannels()[TypeTelegram], testMessage())
	if err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "chat not found") {
		t.Errorf("err = %v", err)
	}
	assertNoSecret(t, err)

	// Transport errors carry the URL, which holds the token.
	closed := httptest.NewTLSServer(http.NotFoundHandler())
	s = &Sender{HTTP: closed.Client(), TelegramURL: closed.URL}
	closed.Close()
	err = s.Send(context.Background(), validChannels()[TypeTelegram], testMessage())
	if err == nil {
		t.Fatal("sent to a closed server")
	}
	assertNoSecret(t, err)
	if !strings.Contains(err.Error(), strings.TrimPrefix(closed.URL, "https://")) {
		t.Errorf("err %q does not name the host", err)
	}

	// A client error that would quote the URL: a bad base.
	s = &Sender{TelegramURL: "https://exa mple.com"}
	err = s.Send(context.Background(), validChannels()[TypeTelegram], testMessage())
	if err == nil {
		t.Fatal("sent")
	}
	assertNoSecret(t, err)

	// A long text is cut to Telegram's limit.
	srv2, got := recorder(t, true, 200, `{"ok":true}`)
	s = &Sender{HTTP: srv2.Client(), TelegramURL: srv2.URL}
	m := testMessage()
	m.Title = strings.Repeat("t", 300)
	m.Body = strings.Repeat("b", 5000)
	if err := s.Send(context.Background(), validChannels()[TypeTelegram], m); err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	_ = json.Unmarshal((<-got).body, &p)
	if txt, _ := p["text"].(string); len(txt) > 4096 {
		t.Errorf("text of %d bytes", len(txt))
	}
}

func TestSendWebhook(t *testing.T) {
	// http to loopback is allowed for webhooks.
	srv, got := recorder(t, false, 204, "")
	s := &Sender{}
	c := with(validChannels()[TypeWebhook], "url", srv.URL+"/hook")
	if err := s.Send(context.Background(), c, testMessage()); err != nil {
		t.Fatal(err)
	}
	r := <-got
	if r.path != "/hook" || r.header.Get("X-Token") != testHookSec || r.header.Get("Content-Type") != "application/json" {
		t.Errorf("%s %v", r.path, r.header)
	}
	var p map[string]any
	if err := json.Unmarshal(r.body, &p); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"title": "Low disk space", "body": testMessage().Body, "severity": "critical",
		"time": "2026-12-04T09:15:00Z", "tags": []any{"homebridge", "rule:low_disk"}, "source": "homebridge-mcp",
	}
	if len(p) != len(want) {
		t.Errorf("payload %v", p)
	}
	for k, v := range want {
		if b1, _ := json.Marshal(p[k]); string(b1) != mustJSON(v) {
			t.Errorf("%s = %v, want %v", k, p[k], v)
		}
	}
	// No tags encode as [], a zero time as now.
	m := testMessage()
	m.Tags, m.Time = nil, time.Time{}
	if err := s.Send(context.Background(), with(c, "secretHeader", "<delete>"), m); err != nil {
		t.Fatal(err)
	}
	r = <-got
	_ = json.Unmarshal(r.body, &p)
	if !strings.Contains(string(r.body), `"tags":[]`) || r.header.Get("X-Token") != "" {
		t.Errorf("body %s", r.body)
	}
	if tm, err := time.Parse(time.RFC3339, p["time"].(string)); err != nil || time.Since(tm) > time.Minute {
		t.Errorf("time %v", p["time"])
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestSendWebhookErrors(t *testing.T) {
	srv, _ := recorder(t, false, 500, "boom "+testHookSec)
	s := &Sender{}
	err := s.Send(context.Background(), with(validChannels()[TypeWebhook], "url", srv.URL), testMessage())
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("err = %v", err)
	}
	assertNoSecret(t, err)

	// Redirects are refused by the default client.
	hit := make(chan bool, 1)
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit <- true }))
	defer target.Close()
	redir := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusFound))
	defer redir.Close()
	err = s.Send(context.Background(), with(validChannels()[TypeWebhook], "url", redir.URL), testMessage())
	if err == nil || !strings.Contains(err.Error(), "302") {
		t.Errorf("err = %v", err)
	}
	select {
	case <-hit:
		t.Error("redirect followed")
	default:
	}

	// A secret in the URL path is not reported on transport errors.
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	err = s.Send(context.Background(), with(validChannels()[TypeWebhook], "url", closed.URL+"/path-secret-123"), testMessage())
	if err == nil || strings.Contains(err.Error(), "path-secret-123") {
		t.Errorf("err = %v", err)
	}
}

func TestSendDisabledAndInvalid(t *testing.T) {
	s := &Sender{}
	c := validChannels()[TypeNtfy]
	c.Enabled = false
	if err := s.Send(context.Background(), c, testMessage()); !errors.Is(err, ErrDisabled) {
		t.Errorf("disabled: %v", err)
	}
	c = with(validChannels()[TypeNtfy], "url", "http://ntfy.example.com/t")
	if err := s.Send(context.Background(), c, testMessage()); err == nil || errors.Is(err, ErrDisabled) {
		t.Errorf("invalid: %v", err)
	}
}

func TestSendContextCanceled(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := (&Sender{}).Send(ctx, with(validChannels()[TypeWebhook], "url", srv.URL), testMessage())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("send ignored the context")
	}
	assertNoSecret(t, err)
}

func TestResponseBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 1<<20)))
	}))
	defer srv.Close()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, nil)
	r, err := (&Sender{}).do(req)
	if err != nil || len(r.body) != maxResponse || !r.ok() {
		t.Errorf("%d bytes, %v", len(r.body), err)
	}
}

func TestCleanMessage(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	m := cleanMessage(Message{
		Title:    "  Line one\nline\ttwo \x00 three ",
		Body:     "a\r\nb\rc\x07d\te\n\n",
		Severity: "loud",
		Tags:     []string{" a,b ", "", "\x01", strings.Repeat("t", 100)},
	}, now)
	if m.Title != "Line one line two three" {
		t.Errorf("title %q", m.Title)
	}
	if m.Body != "a\nb\ncd\te" {
		t.Errorf("body %q", m.Body)
	}
	if m.Severity != SeverityInfo || !m.Time.Equal(now) {
		t.Errorf("%s %v", m.Severity, m.Time)
	}
	if len(m.Tags) != 2 || m.Tags[0] != "ab" || len(m.Tags[1]) != maxTagLen {
		t.Errorf("tags %q", m.Tags)
	}

	long := cleanMessage(Message{Title: strings.Repeat("é", 150), Body: strings.Repeat("日本", 1000) + "\xff"}, now)
	for _, s := range []struct {
		v   string
		max int
	}{{long.Title, maxTitle}, {long.Body, maxBody}} {
		if len(s.v) > s.max || !utf8.ValidString(s.v) || !strings.HasSuffix(s.v, "…") {
			t.Errorf("%d bytes, valid %v: %q", len(s.v), utf8.ValidString(s.v), s.v[len(s.v)-10:])
		}
	}
	if short := cleanMessage(Message{Title: "ok", Body: "fine"}, now); short.Title != "ok" || short.Body != "fine" || short.Tags == nil {
		t.Errorf("%+v", short)
	}
}

func TestTruncate(t *testing.T) {
	cases := []struct {
		s    string
		n    int
		want string
	}{
		{"hello", 5, "hello"},
		{"hello!", 5, "he…"},
		{"ééé", 5, "é…"}, // 6 bytes; cut at 2 is a rune boundary
		{"aééé", 6, "aé…"},
		{"aéé", 4, "a…"},
		{"ééé", 4, "…"},
		{"éé", 4, "éé"},
		{"abcdef", 2, "…"},
	}
	for _, c := range cases {
		if got := truncate(c.s, c.n); got != c.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", c.s, c.n, got, c.want)
		}
	}
	if got := truncateRunes("ééé", 2); got != "é…" {
		t.Errorf("truncateRunes = %q", got)
	}
}
