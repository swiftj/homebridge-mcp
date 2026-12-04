package hbui

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// writeRequest is one request the write recorder received.
type writeRequest struct {
	Method      string
	URI         string // escaped, as sent
	Body        string
	ContentType string
}

// writeAnswer is a canned answer: status (0 means 200) and body.
type writeAnswer struct {
	status int
	body   string
}

// writeRecorder answers requests by "METHOD request-URI" and remembers every
// request with its body. An unknown request gets a 404 that looks like the
// Homebridge UI's own.
type writeRecorder struct {
	mu      sync.Mutex
	reqs    []writeRequest
	answers map[string]writeAnswer
}

func (wr *writeRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	wr.mu.Lock()
	wr.reqs = append(wr.reqs, writeRequest{r.Method, r.RequestURI, string(body), r.Header.Get("Content-Type")})
	a, ok := wr.answers[r.Method+" "+r.RequestURI]
	wr.mu.Unlock()
	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Cannot `+r.Method+` `+r.URL.Path+`","error":"Not Found","statusCode":404}`)
		return
	}
	if a.body != "" {
		w.Header().Set("Content-Type", "application/json")
	}
	status := a.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, a.body)
}

// take returns the requests received so far and forgets them.
func (wr *writeRecorder) take() []writeRequest {
	wr.mu.Lock()
	defer wr.mu.Unlock()
	out := wr.reqs
	wr.reqs = nil
	return out
}

func writeClient(t *testing.T, answers map[string]writeAnswer) (*Client, *writeRecorder) {
	t.Helper()
	wr := &writeRecorder{answers: answers}
	_, srv := newFakeUI(t, wr)
	return loginClient(t, srv), wr
}

// wantOne checks that exactly one request was sent, with this method, URI
// and body ("" for none).
func wantOne(t *testing.T, wr *writeRecorder, method, uri, body string) {
	t.Helper()
	got := wr.take()
	if len(got) != 1 {
		t.Fatalf("requests = %+v, want one %s %s", got, method, uri)
	}
	r := got[0]
	if r.Method != method || r.URI != uri || r.Body != body {
		t.Errorf("request = %s %s %q, want %s %s %q", r.Method, r.URI, r.Body, method, uri, body)
	}
	if body != "" && r.ContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", r.ContentType)
	}
}

func wantNone(t *testing.T, wr *writeRecorder) {
	t.Helper()
	if got := wr.take(); len(got) != 0 {
		t.Errorf("requests = %+v, want none", got)
	}
}

func wantAPIError(t *testing.T, err error, status int) {
	t.Helper()
	ae, ok := errors.AsType[*APIError](err)
	if !ok {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if ae.Status != status {
		t.Errorf("status = %d, want %d", ae.Status, status)
	}
}

func TestSaveConfig(t *testing.T) {
	const route = "POST /api/config-editor?include=restart-info"
	ctx := context.Background()

	t.Run("affected bridges", func(t *testing.T) {
		c, wr := writeClient(t, map[string]writeAnswer{route: {status: 201, body: `{"affectedBridges":[{"username":"0E1122334455"}]}`}})
		cfg := `{"bridge":{"name":"HB"},"platforms":[{"platform":"X","n":1.50}]}`
		got, err := c.SaveConfig(ctx, []byte(cfg))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != `[{"username":"0E1122334455"}]` {
			t.Errorf("affectedBridges = %s", got)
		}
		// The config is sent byte for byte, not re-encoded.
		wantOne(t, wr, http.MethodPost, "/api/config-editor?include=restart-info", cfg)
	})

	t.Run("old UI without restart info", func(t *testing.T) {
		c, wr := writeClient(t, map[string]writeAnswer{route: {body: `{"bridge":{"name":"HB"}}`}})
		got, err := c.SaveConfig(ctx, []byte(`{}`))
		if err != nil || got != nil {
			t.Errorf("got %s, %v; want nil, nil", got, err)
		}
		wantOne(t, wr, http.MethodPost, "/api/config-editor?include=restart-info", `{}`)
	})

	t.Run("empty answer", func(t *testing.T) {
		c, _ := writeClient(t, map[string]writeAnswer{route: {status: 204}})
		if got, err := c.SaveConfig(ctx, []byte(`{}`)); err != nil || got != nil {
			t.Errorf("got %s, %v", got, err)
		}
	})

	t.Run("not an object", func(t *testing.T) {
		c, wr := writeClient(t, nil)
		for _, bad := range []string{``, `[]`, `"x"`, `{`, `null`, `1`} {
			if _, err := c.SaveConfig(ctx, []byte(bad)); err == nil {
				t.Errorf("SaveConfig(%q) accepted", bad)
			}
		}
		wantNone(t, wr)
	})

	t.Run("refused", func(t *testing.T) {
		c, _ := writeClient(t, map[string]writeAnswer{route: {status: 400, body: `{"message":"bad config"}`}})
		_, err := c.SaveConfig(ctx, []byte(`{}`))
		wantAPIError(t, err, 400)
	})
}

func TestConfigBackup(t *testing.T) {
	ctx := context.Background()
	c, wr := writeClient(t, map[string]writeAnswer{
		"GET /api/config-editor/backups/1700000000000": {body: `{"bridge":{"name":"Old"}}`},
	})
	got, err := c.ConfigBackup(ctx, "1700000000000")
	if err != nil || string(got) != `{"bridge":{"name":"Old"}}` {
		t.Errorf("got %s, %v", got, err)
	}
	wantOne(t, wr, http.MethodGet, "/api/config-editor/backups/1700000000000", "")

	for _, bad := range []string{"", "abc", "../x", "1/2", "12345678901234567890123"} {
		if _, err := c.ConfigBackup(ctx, bad); err == nil {
			t.Errorf("ConfigBackup(%q) accepted", bad)
		}
	}
	wantNone(t, wr)

	_, err = c.ConfigBackup(ctx, "42")
	wantAPIError(t, err, 404)
}

func TestSetPluginEnabled(t *testing.T) {
	ctx := context.Background()
	c, wr := writeClient(t, map[string]writeAnswer{
		"PUT /api/config-editor/plugin/homebridge-hue/enable":         {},
		"PUT /api/config-editor/plugin/@scope%2Fhomebridge-x/disable": {status: 204},
	})
	if err := c.SetPluginEnabled(ctx, "homebridge-hue", true); err != nil {
		t.Fatal(err)
	}
	wantOne(t, wr, http.MethodPut, "/api/config-editor/plugin/homebridge-hue/enable", "")
	if err := c.SetPluginEnabled(ctx, "@scope/homebridge-x", false); err != nil {
		t.Fatal(err)
	}
	wantOne(t, wr, http.MethodPut, "/api/config-editor/plugin/@scope%2Fhomebridge-x/disable", "")

	for _, bad := range []string{"", "Homebridge-Hue", "../etc", "a b", "homebridge-hue/../x"} {
		if err := c.SetPluginEnabled(ctx, bad, true); err == nil {
			t.Errorf("SetPluginEnabled(%q) accepted", bad)
		}
	}
	wantNone(t, wr)

	wantAPIError(t, c.SetPluginEnabled(ctx, "homebridge-missing", true), 404)
}

func TestPluginAlias(t *testing.T) {
	ctx := context.Background()
	c, wr := writeClient(t, map[string]writeAnswer{
		"GET /api/plugins/alias/@scope%2Fhomebridge-x": {body: `{"pluginAlias":"Thing","pluginType":"platform"}`},
		"GET /api/plugins/alias/homebridge-empty":      {body: `{}`},
	})
	got, err := c.PluginAlias(ctx, "@scope/homebridge-x")
	if err != nil || got != (PluginAlias{PluginAlias: "Thing", PluginType: "platform"}) {
		t.Errorf("got %+v, %v", got, err)
	}
	wantOne(t, wr, http.MethodGet, "/api/plugins/alias/@scope%2Fhomebridge-x", "")

	if got, err := c.PluginAlias(ctx, "homebridge-empty"); err != nil || got != (PluginAlias{}) {
		t.Errorf("empty: got %+v, %v", got, err)
	}
	wr.take()

	if _, err := c.PluginAlias(ctx, "not valid"); err == nil {
		t.Error("invalid plugin name accepted")
	}
	wantNone(t, wr)

	_, err = c.PluginAlias(ctx, "homebridge-gone")
	wantAPIError(t, err, 404)
}

func TestRestartHomebridge(t *testing.T) {
	ctx := context.Background()
	c, wr := writeClient(t, map[string]writeAnswer{
		"PUT /api/server/restart": {body: `{"ok":true,"command":"SIGTERM","restartingUI":true}`},
	})
	got, err := c.RestartHomebridge(ctx)
	if err != nil || got["restartingUI"] != true || got["command"] != "SIGTERM" {
		t.Errorf("got %v, %v", got, err)
	}
	wantOne(t, wr, http.MethodPut, "/api/server/restart", "")

	t.Run("empty answer", func(t *testing.T) {
		c, _ := writeClient(t, map[string]writeAnswer{"PUT /api/server/restart": {status: 204}})
		got, err := c.RestartHomebridge(ctx)
		if err != nil || got != nil {
			t.Errorf("got %v, %v; want nil, nil", got, err)
		}
	})

	t.Run("refused", func(t *testing.T) {
		c, _ := writeClient(t, map[string]writeAnswer{"PUT /api/server/restart": {status: 403, body: `{"message":"Forbidden"}`}})
		_, err := c.RestartHomebridge(ctx)
		wantAPIError(t, err, 403)
	})

	t.Run("invalid JSON", func(t *testing.T) {
		c, _ := writeClient(t, map[string]writeAnswer{"PUT /api/server/restart": {body: `{"ok":`}})
		if _, err := c.RestartHomebridge(ctx); err == nil || !strings.Contains(err.Error(), "invalid JSON") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestChildBridge(t *testing.T) {
	ctx := context.Background()
	c, wr := writeClient(t, map[string]writeAnswer{
		"PUT /api/server/restart/0E1122AABBCC": {},
		"PUT /api/server/stop/0E1122AABBCC":    {status: 204},
		"PUT /api/server/start/0E1122AABBCC":   {body: `{"ok":true}`},
	})
	for _, tc := range []struct {
		action ChildBridgeAction
		id     string
	}{
		{ChildBridgeRestart, "0e:11:22:aa:bb:cc"},
		{ChildBridgeStop, "0E:11:22:AA:BB:CC"},
		{ChildBridgeStart, "0e1122aabbcc"},
	} {
		if err := c.ChildBridge(ctx, tc.action, tc.id); err != nil {
			t.Fatalf("%s %s: %v", tc.action, tc.id, err)
		}
		wantOne(t, wr, http.MethodPut, "/api/server/"+string(tc.action)+"/0E1122AABBCC", "")
	}

	for _, bad := range []string{"", "0E:11:22:33:44", "0E1122334455FF", "0E-11-22-33-44-55", "zz1122334455", "0E:11:22:33:44:55/../x", "../restart"} {
		if err := c.ChildBridge(ctx, ChildBridgeRestart, bad); err == nil {
			t.Errorf("ChildBridge(restart, %q) accepted", bad)
		}
	}
	for _, bad := range []ChildBridgeAction{"", "kill", "restart/../stop"} {
		if err := c.ChildBridge(ctx, bad, "0E1122AABBCC"); err == nil {
			t.Errorf("ChildBridge(%q) accepted", bad)
		}
	}
	wantNone(t, wr)

	wantAPIError(t, c.ChildBridge(ctx, ChildBridgeRestart, "0E1122334455"), 404)
}

func TestRemoveCachedAccessory(t *testing.T) {
	ctx := context.Background()
	c, wr := writeClient(t, map[string]writeAnswer{
		"DELETE /api/server/cached-accessories/0b1c2d3e-aaaa-bbbb-cccc-0123456789ab":                                      {status: 204},
		"DELETE /api/server/cached-accessories/0b1c2d3e-aaaa-bbbb-cccc-0123456789ab?cacheFile=cachedAccessories.0E1122AA": {},
		"DELETE /api/server/cached-accessories/a%2Fb%20c?cacheFile=x%26y%3Dz+w":                                           {},
	})
	if err := c.RemoveCachedAccessory(ctx, "0b1c2d3e-aaaa-bbbb-cccc-0123456789ab", ""); err != nil {
		t.Fatal(err)
	}
	wantOne(t, wr, http.MethodDelete, "/api/server/cached-accessories/0b1c2d3e-aaaa-bbbb-cccc-0123456789ab", "")

	if err := c.RemoveCachedAccessory(ctx, "0b1c2d3e-aaaa-bbbb-cccc-0123456789ab", "cachedAccessories.0E1122AA"); err != nil {
		t.Fatal(err)
	}
	wantOne(t, wr, http.MethodDelete, "/api/server/cached-accessories/0b1c2d3e-aaaa-bbbb-cccc-0123456789ab?cacheFile=cachedAccessories.0E1122AA", "")

	// Odd characters stay inside their path segment and query value.
	if err := c.RemoveCachedAccessory(ctx, "a/b c", "x&y=z w"); err != nil {
		t.Fatal(err)
	}
	wantOne(t, wr, http.MethodDelete, "/api/server/cached-accessories/a%2Fb%20c?cacheFile=x%26y%3Dz+w", "")

	if err := c.RemoveCachedAccessory(ctx, "", "cachedAccessories"); err == nil {
		t.Error("empty uuid accepted")
	}
	wantNone(t, wr)

	wantAPIError(t, c.RemoveCachedAccessory(ctx, "missing", ""), 404)
}

func TestResetCachedAccessories(t *testing.T) {
	ctx := context.Background()
	c, wr := writeClient(t, map[string]writeAnswer{"PUT /api/server/reset-cached-accessories": {body: `{"ok":true}`}})
	if err := c.ResetCachedAccessories(ctx); err != nil {
		t.Fatal(err)
	}
	wantOne(t, wr, http.MethodPut, "/api/server/reset-cached-accessories", "")

	c, _ = writeClient(t, map[string]writeAnswer{"PUT /api/server/reset-cached-accessories": {status: 500, body: `{"message":"boom"}`}})
	wantAPIError(t, c.ResetCachedAccessories(ctx), 500)
}

func TestCreateInstanceBackup(t *testing.T) {
	ctx := context.Background()
	c, wr := writeClient(t, map[string]writeAnswer{"POST /api/backup": {status: 201}})
	if err := c.CreateInstanceBackup(ctx); err != nil {
		t.Fatal(err)
	}
	wantOne(t, wr, http.MethodPost, "/api/backup", "")

	c, _ = writeClient(t, map[string]writeAnswer{"POST /api/backup": {status: 403, body: `{"message":"Forbidden"}`}})
	wantAPIError(t, c.CreateInstanceBackup(ctx), 403)
}
