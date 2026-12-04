package hbui

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// routeRecorder answers every request with a canned body per request URI
// and remembers the URIs it saw, escaped as sent.
type routeRecorder struct {
	mu      sync.Mutex
	uris    []string
	answers map[string]string // request URI -> JSON body
	status  int               // non-zero: answer every request with this status
	body    string            // body that goes with status
}

func (rr *routeRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rr.mu.Lock()
	rr.uris = append(rr.uris, r.RequestURI)
	rr.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if rr.status != 0 {
		w.WriteHeader(rr.status)
		_, _ = io.WriteString(w, rr.body)
		return
	}
	body, ok := rr.answers[r.RequestURI]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Cannot GET `+r.URL.Path+`","error":"Not Found","statusCode":404}`)
		return
	}
	_, _ = io.WriteString(w, body)
}

func (rr *routeRecorder) seen() []string {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return append([]string(nil), rr.uris...)
}

func routeClient(t *testing.T, rr *routeRecorder) (*Client, *fakeUI) {
	t.Helper()
	f, srv := newFakeUI(t, rr)
	return loginClient(t, srv), f
}

func TestReadRoutes(t *testing.T) {
	rr := &routeRecorder{answers: map[string]string{
		"/api/status/homebridge/child-bridges":                      `[{"username":"0E:11:22:33:44:55","status":"ok","name":"Hue"}]`,
		"/api/server/pairing":                                       `{"displayName":"Homebridge","pincode":"031-45-154","isPaired":true}`,
		"/api/server/cached-accessories":                            `[{"UUID":"u1","displayName":"Lamp","$cacheFile":"cachedAccessories"}]`,
		"/api/config-editor":                                        `{"bridge":{"name":"HB","pin":"031-45-154"},"accessories":[],"platforms":[]}`,
		"/api/config-editor/backups":                                `[{"id":"1700000000000","timestamp":"2023-11-14T22:13:20.000Z","file":"config.json.1700000000000"}]`,
		"/api/backup/scheduled-backups":                             `[{"id":"abc.1700000000000","fileName":"homebridge-backup-abc.1700000000000.tar.gz","size":"1.20"}]`,
		"/api/plugins":                                              `[{"name":"homebridge-hue","installedVersion":"1.2.0","updateAvailable":true}]`,
		"/api/plugins/search/philips%20hue%2Fbridge%3Fx%23y%25":     `[{"name":"homebridge-hue","verifiedPlugin":true}]`,
		"/api/plugins/lookup/@homebridge-plugins%2Fhomebridge-tado": `{"name":"@homebridge-plugins/homebridge-tado","latestVersion":"8.0.0"}`,
		"/api/plugins/lookup/homebridge-hue/versions":               `{"tags":{"latest":"1.3.0"},"versions":{"1.3.0":{"version":"1.3.0","engines":{"node":">=18"}}}}`,
		"/api/plugins/config-schema/@scope%2Fhomebridge-thing":      `{"pluginAlias":"Thing","schema":{"type":"object"},"zeta":1,"alpha":2}`,
		"/api/plugins/changelog/homebridge-hue":                     `{"changelog":"# Changelog\n\n## 1.3.0\n- fixes\n"}`,
	}}
	c, _ := routeClient(t, rr)
	ctx := context.Background()

	t.Run("ChildBridges", func(t *testing.T) {
		got, err := c.ChildBridges(ctx)
		if err != nil || len(got) != 1 || got[0]["username"] != "0E:11:22:33:44:55" {
			t.Errorf("got %v, %v", got, err)
		}
	})
	t.Run("Pairing", func(t *testing.T) {
		got, err := c.Pairing(ctx)
		if err != nil || got["pincode"] != "031-45-154" || got["isPaired"] != true {
			t.Errorf("got %v, %v", got, err)
		}
	})
	t.Run("CachedAccessories", func(t *testing.T) {
		got, err := c.CachedAccessories(ctx)
		if err != nil || len(got) != 1 || got[0]["$cacheFile"] != "cachedAccessories" {
			t.Errorf("got %v, %v", got, err)
		}
	})
	t.Run("Config", func(t *testing.T) {
		got, err := c.Config(ctx)
		// Undecoded: the bytes, key order included, are as sent.
		if err != nil || string(got) != rr.answers["/api/config-editor"] {
			t.Errorf("got %s, %v", got, err)
		}
	})
	t.Run("ConfigBackups", func(t *testing.T) {
		got, err := c.ConfigBackups(ctx)
		want := []ConfigBackup{{ID: "1700000000000", Timestamp: "2023-11-14T22:13:20.000Z", File: "config.json.1700000000000"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, %v", got, err)
		}
	})
	t.Run("InstanceBackups", func(t *testing.T) {
		got, err := c.InstanceBackups(ctx)
		if err != nil || len(got) != 1 || got[0]["size"] != "1.20" {
			t.Errorf("got %v, %v", got, err)
		}
	})
	t.Run("Plugins", func(t *testing.T) {
		got, err := c.Plugins(ctx)
		if err != nil || len(got) != 1 || got[0]["name"] != "homebridge-hue" || got[0]["updateAvailable"] != true {
			t.Errorf("got %v, %v", got, err)
		}
	})
	t.Run("SearchPlugins escapes the query", func(t *testing.T) {
		got, err := c.SearchPlugins(ctx, "philips hue/bridge?x#y%")
		if err != nil || len(got) != 1 || got[0]["verifiedPlugin"] != true {
			t.Errorf("got %v, %v", got, err)
		}
	})
	t.Run("LookupPlugin escapes the scope slash", func(t *testing.T) {
		got, err := c.LookupPlugin(ctx, "@homebridge-plugins/homebridge-tado")
		if err != nil || got["latestVersion"] != "8.0.0" {
			t.Errorf("got %v, %v", got, err)
		}
	})
	t.Run("PluginVersions", func(t *testing.T) {
		got, err := c.PluginVersions(ctx, "homebridge-hue")
		tags, _ := got["tags"].(map[string]any)
		versions, _ := got["versions"].(map[string]any)
		if err != nil || tags["latest"] != "1.3.0" || versions["1.3.0"] == nil {
			t.Errorf("got %v, %v", got, err)
		}
	})
	t.Run("PluginConfigSchema", func(t *testing.T) {
		got, err := c.PluginConfigSchema(ctx, "@scope/homebridge-thing")
		if err != nil || string(got) != rr.answers["/api/plugins/config-schema/@scope%2Fhomebridge-thing"] {
			t.Errorf("got %s, %v", got, err)
		}
	})
	t.Run("PluginChangelog", func(t *testing.T) {
		got, err := c.PluginChangelog(ctx, "homebridge-hue")
		if err != nil || got != "# Changelog\n\n## 1.3.0\n- fixes\n" {
			t.Errorf("got %q, %v", got, err)
		}
	})

	// Every route was asked for exactly once, at its escaped path.
	seen := rr.seen()
	if len(seen) != len(rr.answers) {
		t.Errorf("requests = %v, want one per route", seen)
	}
	for _, uri := range seen {
		if _, ok := rr.answers[uri]; !ok {
			t.Errorf("unexpected request %s", uri)
		}
	}
}

func TestReadRoutesNullAnswers(t *testing.T) {
	// The Homebridge UI answers [] when it cannot reach Homebridge, and some
	// routes may answer null; neither is an error.
	rr := &routeRecorder{answers: map[string]string{
		"/api/status/homebridge/child-bridges": `[]`,
		"/api/plugins":                         `null`,
		"/api/server/pairing":                  `null`,
		"/api/plugins/changelog/homebridge-x":  `{}`,
	}}
	c, _ := routeClient(t, rr)
	ctx := context.Background()
	if got, err := c.ChildBridges(ctx); err != nil || got == nil || len(got) != 0 {
		t.Errorf("child bridges = %#v, %v", got, err)
	}
	if got, err := c.Plugins(ctx); err != nil || got != nil {
		t.Errorf("plugins = %#v, %v", got, err)
	}
	if got, err := c.Pairing(ctx); err != nil || got != nil {
		t.Errorf("pairing = %#v, %v", got, err)
	}
	if got, err := c.PluginChangelog(ctx, "homebridge-x"); err != nil || got != "" {
		t.Errorf("changelog = %q, %v", got, err)
	}
}

func TestReadRoutesErrors(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(c *Client) error{
		"ChildBridges":       func(c *Client) error { _, err := c.ChildBridges(ctx); return err },
		"Pairing":            func(c *Client) error { _, err := c.Pairing(ctx); return err },
		"CachedAccessories":  func(c *Client) error { _, err := c.CachedAccessories(ctx); return err },
		"Config":             func(c *Client) error { _, err := c.Config(ctx); return err },
		"ConfigBackups":      func(c *Client) error { _, err := c.ConfigBackups(ctx); return err },
		"InstanceBackups":    func(c *Client) error { _, err := c.InstanceBackups(ctx); return err },
		"Plugins":            func(c *Client) error { _, err := c.Plugins(ctx); return err },
		"SearchPlugins":      func(c *Client) error { _, err := c.SearchPlugins(ctx, "hue"); return err },
		"LookupPlugin":       func(c *Client) error { _, err := c.LookupPlugin(ctx, "homebridge-hue"); return err },
		"PluginVersions":     func(c *Client) error { _, err := c.PluginVersions(ctx, "homebridge-hue"); return err },
		"PluginConfigSchema": func(c *Client) error { _, err := c.PluginConfigSchema(ctx, "homebridge-hue"); return err },
		"PluginChangelog":    func(c *Client) error { _, err := c.PluginChangelog(ctx, "homebridge-hue"); return err },
	}

	for _, tc := range []struct {
		name    string
		status  int
		body    string
		missing bool
	}{
		{"not found from an existing route", 404, `{"message":"Not Found","statusCode":404}`, false},
		{"route missing", 404, `{"message":"Cannot GET /api/whatever","error":"Not Found","statusCode":404}`, true},
		{"not an admin", 403, `{"message":"Forbidden resource","error":"Forbidden","statusCode":403}`, false},
		{"pairing not ready", 503, `{"message":"Service Unavailable","statusCode":503}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := &routeRecorder{status: tc.status, body: tc.body}
			c, _ := routeClient(t, rr)
			for name, call := range calls {
				err := call(c)
				apiErr, ok := errors.AsType[*APIError](err)
				if !ok {
					t.Errorf("%s: err = %v, want *APIError", name, err)
					continue
				}
				if apiErr.Status != tc.status || apiErr.Method != http.MethodGet || !strings.HasPrefix(apiErr.Path, "/api/") {
					t.Errorf("%s: APIError = %+v", name, apiErr)
				}
				if apiErr.MissingRoute() != tc.missing {
					t.Errorf("%s: MissingRoute = %v, want %v", name, apiErr.MissingRoute(), tc.missing)
				}
			}
		})
	}
}

func TestReadRoutesBadJSON(t *testing.T) {
	rr := &routeRecorder{answers: map[string]string{
		"/api/plugins":                          `{"not":"a list"}`,
		"/api/plugins/changelog/homebridge-hue": `"just a string"`,
		"/api/config-editor":                    `{"bridge":`,
	}}
	c, _ := routeClient(t, rr)
	ctx := context.Background()
	if _, err := c.Plugins(ctx); err == nil || !strings.Contains(err.Error(), "invalid JSON from Homebridge (GET /api/plugins)") {
		t.Errorf("plugins err = %v", err)
	}
	if _, err := c.PluginChangelog(ctx, "homebridge-hue"); err == nil {
		t.Error("changelog that is not an object accepted")
	}
	if _, err := c.Config(ctx); err == nil {
		t.Error("truncated config accepted")
	}
}

func TestInvalidPluginNamesSendNothing(t *testing.T) {
	rr := &routeRecorder{}
	c, f := routeClient(t, rr)
	ctx := context.Background()
	bad := []string{
		"", "Homebridge-Hue", "homebridge hue", "../../etc/passwd", "homebridge-hue/../x", "a/b",
		"@scope/", "@/name", ".hidden", "_private", "@Scope/homebridge-x", "homebridge-hue?x=1", "homebridge-hue#x",
		"homebridge-hue%2F..", "homebridge-é", strings.Repeat("a", 215),
	}
	for _, name := range bad {
		for route, call := range map[string]func() error{
			"LookupPlugin":       func() error { _, err := c.LookupPlugin(ctx, name); return err },
			"PluginVersions":     func() error { _, err := c.PluginVersions(ctx, name); return err },
			"PluginConfigSchema": func() error { _, err := c.PluginConfigSchema(ctx, name); return err },
			"PluginChangelog":    func() error { _, err := c.PluginChangelog(ctx, name); return err },
		} {
			err := call()
			if err == nil || !strings.Contains(err.Error(), "is not a valid plugin name") {
				t.Errorf("%s(%q): err = %v, want a refusal", route, name, err)
			}
		}
	}
	if _, err := c.SearchPlugins(ctx, ""); err == nil {
		t.Error("empty search query accepted")
	}
	if seen := rr.seen(); len(seen) != 0 {
		t.Errorf("requests sent: %v", seen)
	}
	if n := f.logins.Load(); n != 0 {
		t.Errorf("logged in %d times for refused calls", n)
	}
}

func TestValidPluginName(t *testing.T) {
	good := []string{
		"homebridge-hue", "@homebridge-plugins/homebridge-tado", "homebridge-config-ui-x", "homebridge",
		"homebridge.hue_x~y", "@a/b", "@scope.with.dots/homebridge-x", strings.Repeat("a", 214),
	}
	for _, name := range good {
		if !ValidPluginName(name) {
			t.Errorf("ValidPluginName(%q) = false", name)
		}
	}
	bad := []string{"", "Upper", "has space", "@scope", "@scope/", "scope/name", ".dot", "_under", "@scope/name/extra", "name\n", strings.Repeat("a", 215)}
	for _, name := range bad {
		if ValidPluginName(name) {
			t.Errorf("ValidPluginName(%q) = true", name)
		}
	}
}

func TestReadRoutesRenewTokenOn401(t *testing.T) {
	// The phase 3 routes share the client's token renewal.
	rr := &routeRecorder{answers: map[string]string{"/api/plugins": `[]`}}
	c, f := routeClient(t, rr)
	ctx := context.Background()
	if _, err := c.Plugins(ctx); err != nil {
		t.Fatal(err)
	}
	f.expire()
	before := f.unauthorized.Load()
	if _, err := c.Plugins(ctx); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
	if got := f.unauthorized.Load(); got != before+1 {
		t.Errorf("unauthorized answers = %d, want %d", got, before+1)
	}
}

func TestSearchPluginsRefusesDotQueries(t *testing.T) {
	c, err := New(Config{URL: "http://127.0.0.1:1", Username: "u", Password: "p"})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"", ".", "..", "..."} {
		if _, err := c.SearchPlugins(context.Background(), q); err == nil {
			t.Errorf("query %q accepted", q)
		}
	}
}

func TestSetCharacteristic(t *testing.T) {
	var gotMethod, gotURI, gotBody string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotMethod, gotURI, gotBody = r.Method, r.RequestURI, string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"uniqueId":"a/b","serviceName":"Lamp","type":"Lightbulb","serviceCharacteristics":[{"type":"On","value":true}]}`)
	})
	_, srv := newFakeUI(t, h)
	c := loginClient(t, srv)
	a, err := c.SetCharacteristic(context.Background(), "a/b", "On", true)
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut || gotURI != "/api/accessories/a%2Fb" || gotBody != `{"characteristicType":"On","value":true}` {
		t.Errorf("request = %s %s %s", gotMethod, gotURI, gotBody)
	}
	if a.ServiceName != "Lamp" || len(a.ServiceCharacteristics) != 1 {
		t.Errorf("accessory = %+v", a)
	}
	if _, err := c.SetCharacteristic(context.Background(), "", "On", true); err == nil {
		t.Error("empty uniqueId accepted")
	}
}
