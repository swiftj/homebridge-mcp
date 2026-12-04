package npm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const packumentFixture = `{
  "_id": "homebridge-example",
  "_rev": "41-0a1b2c3d4e5f",
  "name": "homebridge-example",
  "description": "Example accessories for Homebridge",
  "dist-tags": {"latest": "2.0.0", "beta": "2.1.0-beta.1"},
  "versions": {
    "1.4.2": {
      "name": "homebridge-example",
      "version": "1.4.2",
      "license": "MIT",
      "repository": "github:example-owner/homebridge-example",
      "engines": {"node": ">=14.18.1", "homebridge": ">=1.3.5"},
      "dependencies": {"axios": "^0.27.2"},
      "deprecated": "Please upgrade to 1.5.0 or later; 1.4.x leaks sockets",
      "dist": {"tarball": "https://registry.npmjs.org/homebridge-example/-/homebridge-example-1.4.2.tgz"}
    },
    "1.5.0": {
      "name": "homebridge-example",
      "version": "1.5.0",
      "license": {"type": "Apache-2.0", "url": "https://opensource.org/licenses/apache2.0.php"},
      "repository": {"type": "git", "url": "git+ssh://git@github.com/example-owner/homebridge-example.git"},
      "engines": {"node": "^18.15.0 || ^20.7.0 || ^22", "homebridge": "^1.6.0 || ^2.0.0-beta.0"},
      "dependencies": {"node-addon-api": "^7.0.0", "axios": "^1.6.0"},
      "scripts": {"install": "node-gyp rebuild"},
      "gypfile": true
    },
    "2.0.0": {
      "name": "homebridge-example",
      "version": "2.0.0",
      "license": "ISC",
      "repository": {"type": "git", "url": "git+https://github.com/example-owner/homebridge-example.git"},
      "engines": {"node": "^18.15.0 || ^20.7.0 || ^22", "homebridge": "^1.8.0 || ^2.0.0"},
      "dependencies": {"axios": "^1.7.2"},
      "scripts": {"build": "tsc", "prepublishOnly": "npm run build"}
    },
    "2.1.0-beta.1": {
      "name": "homebridge-example",
      "version": "2.1.0-beta.1",
      "license": "ISC",
      "repository": "git+https://github.com/example-owner/homebridge-example.git",
      "engines": ["node >= 0.8"]
    }
  },
  "time": {
    "created": "2023-03-01T10:00:00.000Z",
    "modified": "2026-11-20T08:30:00.000Z",
    "1.4.2": "2024-02-10T12:00:00.000Z",
    "1.5.0": "2025-06-01T12:00:00.000Z",
    "2.0.0": "2026-01-02T09:15:00.000Z",
    "2.1.0-beta.1": "2026-11-20T08:30:00.000Z",
    "1.0.0": "2023-03-01T10:00:00.000Z"
  },
  "license": "BSD-2-Clause",
  "repository": {"type": "git", "url": "https://gitlab.com/old/place.git"},
  "readme": "# homebridge-example"
}`

// fakeServer records the requests it gets and checks the fixed headers.
type fakeServer struct {
	*httptest.Server
	t     *testing.T
	count atomic.Int32
}

func newServer(t *testing.T, h http.HandlerFunc) *fakeServer {
	t.Helper()
	f := &fakeServer{t: t}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.count.Add(1)
		if got := r.Header.Get("User-Agent"); got != "homebridge-mcp" {
			t.Errorf("%s %s: User-Agent %q", r.Method, r.URL, got)
		}
		h(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func checkJSONAccept(t *testing.T, r *http.Request) {
	t.Helper()
	if got := r.Header.Get("Accept"); got != "application/json" {
		t.Errorf("%s %s: Accept %q", r.Method, r.URL, got)
	}
}

func TestPackument(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		checkJSONAccept(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/homebridge-example" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, packumentFixture)
	})
	c := &Client{Registry: srv.URL + "/"}
	p, err := c.Packument(context.Background(), "homebridge-example")
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "homebridge-example" || len(p.Versions) != 4 {
		t.Fatalf("name %q, %d versions", p.Name, len(p.Versions))
	}
	if p.DistTags["latest"] != "2.0.0" || p.DistTags["beta"] != "2.1.0-beta.1" {
		t.Errorf("dist-tags %v", p.DistTags)
	}
	// From the latest version, not the document.
	if p.License != "ISC" {
		t.Errorf("License %q, want ISC", p.License)
	}
	if p.Repository != "https://github.com/example-owner/homebridge-example" {
		t.Errorf("Repository %q", p.Repository)
	}
	if got := p.Time["2.0.0"]; !got.Equal(time.Date(2026, 1, 2, 9, 15, 0, 0, time.UTC)) {
		t.Errorf("Time[2.0.0] = %v", got)
	}
	if _, ok := p.Time["created"]; !ok {
		t.Error("Time lacks created")
	}

	old := p.Versions["1.4.2"]
	if old.Deprecated != "Please upgrade to 1.5.0 or later; 1.4.x leaks sockets" {
		t.Errorf("Deprecated %q", old.Deprecated)
	}
	if old.License != "MIT" || old.Repository != "https://github.com/example-owner/homebridge-example" {
		t.Errorf("1.4.2 license %q repository %q", old.License, old.Repository)
	}
	if old.Engines["homebridge"] != ">=1.3.5" || old.Engines["node"] != ">=14.18.1" {
		t.Errorf("1.4.2 engines %v", old.Engines)
	}
	mid := p.Versions["1.5.0"]
	if mid.License != "Apache-2.0" || mid.Repository != "https://github.com/example-owner/homebridge-example" {
		t.Errorf("1.5.0 license %q repository %q", mid.License, mid.Repository)
	}
	if !mid.Gypfile || mid.Scripts["install"] != "node-gyp rebuild" || mid.Deprecated != "" {
		t.Errorf("1.5.0 = %+v", mid)
	}
	beta := p.Versions["2.1.0-beta.1"]
	if beta.Engines != nil {
		t.Errorf("array engines should decode as nil, got %v", beta.Engines)
	}
	if beta.Repository != "https://github.com/example-owner/homebridge-example" {
		t.Errorf("beta repository %q", beta.Repository)
	}

	latest, ok := p.Latest()
	if !ok || latest.Version != "2.0.0" {
		t.Errorf("Latest() = %v, %v", latest.Version, ok)
	}
}

func TestPackumentFallsBackToDocument(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"name":"homebridge-bare","dist-tags":{"latest":"0.1.0"},
			"versions":{"0.1.0":{"version":"0.1.0","deprecated":true}},
			"time":{"unpublished":{"time":"2026-01-01T00:00:00.000Z"}},
			"license":{"type":"MIT"},
			"repository":{"type":"git","url":"git://github.com/o/homebridge-bare.git"}}`)
	})
	p, err := (&Client{Registry: srv.URL}).Packument(context.Background(), "homebridge-bare")
	if err != nil {
		t.Fatal(err)
	}
	if p.License != "MIT" || p.Repository != "https://github.com/o/homebridge-bare" {
		t.Errorf("license %q repository %q", p.License, p.Repository)
	}
	if got := p.Versions["0.1.0"].Deprecated; got != "deprecated" {
		t.Errorf("Deprecated %q, want \"deprecated\"", got)
	}
	if len(p.Time) != 0 {
		t.Errorf("non-time entries kept: %v", p.Time)
	}
}

func TestPackumentScoped(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.EscapedPath(); got != "/@example-scope%2Fhomebridge-thing" {
			t.Errorf("path %q", got)
		}
		_, _ = io.WriteString(w, `{"name":"@example-scope/homebridge-thing","dist-tags":{"latest":"1.0.0"},
			"versions":{"1.0.0":{"version":"1.0.0","repository":"example-scope/homebridge-thing","deprecated":""}}}`)
	})
	p, err := (&Client{Registry: srv.URL}).Packument(context.Background(), "@example-scope/homebridge-thing")
	if err != nil {
		t.Fatal(err)
	}
	if p.Repository != "https://github.com/example-scope/homebridge-thing" {
		t.Errorf("Repository %q", p.Repository)
	}
	if p.Versions["1.0.0"].Deprecated != "" {
		t.Error("an empty deprecation message means not deprecated")
	}
}

func TestPackumentErrors(t *testing.T) {
	long := strings.Repeat("x", 5000)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"Not found"}`)
		case "/broken":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "upstream failed "+long)
		case "/garbage":
			_, _ = io.WriteString(w, "<html>")
		}
	})
	c := &Client{Registry: srv.URL}
	ctx := context.Background()

	if _, err := c.Packument(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v, want ErrNotFound", err)
	}
	_, err := c.Packument(ctx, "broken")
	if err == nil || !strings.Contains(err.Error(), "status 502") || !strings.Contains(err.Error(), "upstream failed") {
		t.Errorf("broken: %v", err)
	} else if len(err.Error()) > 400 {
		t.Errorf("error carries too much body (%d bytes)", len(err.Error()))
	}
	if _, err := c.Packument(ctx, "garbage"); err == nil {
		t.Error("garbage: want a decoding error")
	}

	before := srv.count.Load()
	for _, bad := range []string{"", "Homebridge-Caps", "../etc/passwd", "a b", "@scope/", "name?x=1", strings.Repeat("a", 215), "@Scope/x"} {
		if _, err := c.Packument(ctx, bad); err == nil {
			t.Errorf("Packument(%q) succeeded", bad)
		}
		if _, err := c.WeeklyDownloads(ctx, bad); err == nil {
			t.Errorf("WeeklyDownloads(%q) succeeded", bad)
		}
		if _, err := c.Advisories(ctx, bad, "1.0.0"); err == nil {
			t.Errorf("Advisories(%q) succeeded", bad)
		}
	}
	if n := srv.count.Load() - before; n != 0 {
		t.Errorf("%d requests sent for invalid names", n)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Packument(cancelled, "homebridge-example"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestResolve(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, packumentFixture) })
	got, err := (&Client{Registry: srv.URL}).Packument(context.Background(), "homebridge-example")
	if err != nil {
		t.Fatal(err)
	}
	p := *got
	for in, want := range map[string]string{
		"latest":       "2.0.0",
		"beta":         "2.1.0-beta.1",
		"1.5.0":        "1.5.0",
		"v1.4.2":       "1.4.2",
		" 2.0.0 ":      "2.0.0",
		"2.1.0-beta.1": "2.1.0-beta.1",
	} {
		v, err := p.Resolve(in)
		if err != nil || v.Version != want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", in, v.Version, err, want)
		}
	}
	_, err = p.Resolve("next")
	if err == nil || !strings.Contains(err.Error(), "beta (2.1.0-beta.1), latest (2.0.0)") {
		t.Errorf("Resolve(next) error %v should name the dist-tags", err)
	}
	if _, err := p.Resolve("1.0.0"); err == nil {
		t.Error("Resolve of an unpublished version should fail")
	}
	p.DistTags["gone"] = "9.9.9"
	if _, err := p.Resolve("gone"); err == nil {
		t.Error("a dist-tag naming an unknown version should fail")
	}
}

func TestReleasesSince(t *testing.T) {
	p := &Packument{Time: map[string]time.Time{
		"created":      time.Date(2023, 3, 1, 0, 0, 0, 0, time.UTC),
		"modified":     time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		"1.0.0":        time.Date(2023, 3, 1, 0, 0, 0, 0, time.UTC),
		"1.4.2":        time.Date(2024, 2, 10, 0, 0, 0, 0, time.UTC),
		"1.5.0":        time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC),
		"2.0.0":        time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		"2.1.0-beta.1": time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
	}}
	tests := []struct {
		since time.Time
		want  int
	}{
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 5},
		{time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC), 3}, // at counts
		{time.Date(2025, 6, 2, 0, 0, 0, 0, time.UTC), 2},
		{time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), 0},
	}
	for _, tt := range tests {
		if got := p.ReleasesSince(tt.since); got != tt.want {
			t.Errorf("ReleasesSince(%v) = %d, want %d", tt.since, got, tt.want)
		}
	}
}

func TestNativeCode(t *testing.T) {
	tests := []struct {
		name string
		v    VersionInfo
		want bool
	}{
		{"plain", VersionInfo{Dependencies: map[string]string{"axios": "^1"}}, false},
		{"empty", VersionInfo{}, false},
		{"gypfile", VersionInfo{Gypfile: true}, true},
		{"nan", VersionInfo{Dependencies: map[string]string{"nan": "^2.17.0"}}, true},
		{"node-addon-api", VersionInfo{Dependencies: map[string]string{"node-addon-api": "^7"}}, true},
		{"node-gyp-build", VersionInfo{Dependencies: map[string]string{"node-gyp-build": "^4"}}, true},
		{"prebuild-install", VersionInfo{Dependencies: map[string]string{"prebuild-install": "^7"}}, true},
		{"mapbox", VersionInfo{Dependencies: map[string]string{"@mapbox/node-pre-gyp": "^1"}}, true},
		{"bindings", VersionInfo{Dependencies: map[string]string{"bindings": "^1.5"}}, true},
		{"install script", VersionInfo{Scripts: map[string]string{"install": "node-gyp rebuild"}}, true},
		{"preinstall prebuild", VersionInfo{Scripts: map[string]string{"preinstall": "prebuild-install || true"}}, true},
		{"postinstall pre-gyp", VersionInfo{Scripts: map[string]string{"postinstall": "Node-Pre-Gyp install --fallback-to-build"}}, true},
		{"build script only", VersionInfo{Scripts: map[string]string{"build": "node-gyp rebuild"}}, false},
		{"postinstall other", VersionInfo{Scripts: map[string]string{"postinstall": "node scripts/welcome.js"}}, false},
		{"devDependency-like name", VersionInfo{Dependencies: map[string]string{"nanoid": "^3"}}, false},
	}
	for _, tt := range tests {
		if got := tt.v.NativeCode(); got != tt.want {
			t.Errorf("%s: NativeCode() = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestWeeklyDownloads(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		checkJSONAccept(t, r)
		switch r.URL.Path {
		case "/downloads/point/last-week/homebridge-example":
			_, _ = io.WriteString(w, `{"downloads":12873,"start":"2026-11-26","end":"2026-12-02","package":"homebridge-example"}`)
		case "/downloads/point/last-week/@example-scope/homebridge-thing":
			_, _ = io.WriteString(w, `{"downloads":0,"start":"2026-11-26","end":"2026-12-02","package":"@example-scope/homebridge-thing"}`)
		case "/downloads/point/last-week/huge":
			_, _ = io.WriteString(w, `{"downloads":1,"pad":"`+strings.Repeat("p", maxSmall)+`"}`)
		case "/downloads/point/last-week/nothing":
			_, _ = io.WriteString(w, `{"start":"2026-11-26"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"package missing not found"}`)
		}
	})
	c := &Client{Downloads: srv.URL}
	ctx := context.Background()
	if n, err := c.WeeklyDownloads(ctx, "homebridge-example"); err != nil || n != 12873 {
		t.Errorf("WeeklyDownloads = %d, %v", n, err)
	}
	if n, err := c.WeeklyDownloads(ctx, "@example-scope/homebridge-thing"); err != nil || n != 0 {
		t.Errorf("scoped WeeklyDownloads = %d, %v", n, err)
	}
	if _, err := c.WeeklyDownloads(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	if _, err := c.WeeklyDownloads(ctx, "huge"); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("huge: %v, want a too large error", err)
	}
	if _, err := c.WeeklyDownloads(ctx, "nothing"); err == nil {
		t.Error("a response without downloads should fail")
	}
}

// The bulk advisory endpoint's answer, as the registry sends it.
const advisoriesFixture = `{
  "homebridge-example": [
    {
      "id": 1098631,
      "url": "https://github.com/advisories/GHSA-aaaa-bbbb-cccc",
      "title": "Prototype pollution in config merge",
      "severity": "moderate",
      "vulnerable_versions": "<1.5.1",
      "cwe": ["CWE-1321"],
      "cvss": {"score": 5.6, "vectorString": "CVSS:3.1/AV:N/AC:H/PR:N/UI:N/S:U/C:L/I:L/A:L"}
    },
    {
      "id": 1097001,
      "url": "https://github.com/advisories/GHSA-dddd-eeee-ffff",
      "title": "Command injection through device name",
      "severity": "critical",
      "vulnerable_versions": ">=1.0.0 <1.6.0",
      "cwe": ["CWE-78"],
      "cvss": {"score": 9.8, "vectorString": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}
    },
    {
      "id": 1090000,
      "url": "https://github.com/advisories/GHSA-gggg-hhhh-iiii",
      "title": "Fixed long ago",
      "severity": "high",
      "vulnerable_versions": "<1.0.0",
      "cwe": [],
      "cvss": {"score": 7.5, "vectorString": null}
    },
    {
      "id": 1095555,
      "url": "https://github.com/advisories/GHSA-jjjj-kkkk-llll",
      "title": "Denial of service on malformed packet",
      "severity": "moderate",
      "vulnerable_versions": "some unparseable range",
      "cwe": ["CWE-400"],
      "cvss": {"score": 5.3, "vectorString": null}
    },
    {
      "id": 1099999,
      "url": "https://github.com/advisories/GHSA-mmmm-nnnn-oooo",
      "title": "Information exposure in logs",
      "severity": "low",
      "vulnerable_versions": "<=1.5.0",
      "cwe": ["CWE-532"],
      "cvss": {"score": 3.1, "vectorString": null}
    }
  ]
}`

func TestAdvisories(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		checkJSONAccept(t, r)
		if r.Method != http.MethodPost || r.URL.Path != "/-/npm/v1/security/advisories/bulk" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type %q", ct)
		}
		var body map[string][]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body) != 1 || len(body["homebridge-example"]) != 1 || body["homebridge-example"][0] != "1.5.0" {
			t.Errorf("request body %v", body)
		}
		_, _ = io.WriteString(w, advisoriesFixture)
	})
	got, err := (&Client{Registry: srv.URL}).Advisories(context.Background(), "homebridge-example", "v1.5.0")
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, a := range got {
		ids = append(ids, a.ID)
	}
	// critical, then the two moderates by id, then low; the <1.0.0 one is
	// filtered out, the unparseable one kept.
	want := []int64{1097001, 1095555, 1098631, 1099999}
	if len(ids) != len(want) {
		t.Fatalf("ids %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids %v, want %v", ids, want)
		}
	}
	first := got[0]
	if first.Title != "Command injection through device name" || first.Severity != "critical" ||
		first.URL != "https://github.com/advisories/GHSA-dddd-eeee-ffff" || first.VulnerableVersions != ">=1.0.0 <1.6.0" {
		t.Errorf("first advisory %+v", first)
	}
}

func TestAdvisoriesNoneAndErrors(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string][]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["homebridge-broken"]; ok {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"internal"}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	})
	c := &Client{Registry: srv.URL}
	got, err := c.Advisories(context.Background(), "homebridge-clean", "1.0.0")
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("clean: %v, %v; want an empty list", got, err)
	}
	if _, err := c.Advisories(context.Background(), "homebridge-broken", "1.0.0"); err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Errorf("broken: %v", err)
	}
	before := srv.count.Load()
	if _, err := c.Advisories(context.Background(), "homebridge-clean", "latest"); err == nil {
		t.Error("a non-semver version should fail")
	}
	if srv.count.Load() != before {
		t.Error("a request was sent for an invalid version")
	}
}

func TestNormaliseRepo(t *testing.T) {
	for in, want := range map[string]string{
		"git+https://github.com/o/r.git":         "https://github.com/o/r",
		"github:o/r":                             "https://github.com/o/r",
		"o/r":                                    "https://github.com/o/r",
		"https://github.com/o/r":                 "https://github.com/o/r",
		"https://github.com/o/r/":                "https://github.com/o/r",
		"http://github.com/o/r":                  "https://github.com/o/r",
		"https://www.github.com/o/r.git":         "https://github.com/o/r",
		"git://github.com/o/r.git":               "https://github.com/o/r",
		"git+ssh://git@github.com/o/r.git":       "https://github.com/o/r",
		"ssh://git@github.com/o/r.git":           "https://github.com/o/r",
		"git@github.com:o/r.git":                 "https://github.com/o/r",
		"https://user:secret@github.com/o/r.git": "https://github.com/o/r",
		"https://github.com/o/r.git#main":        "https://github.com/o/r",
		"https://GitHub.com/O/R":                 "https://github.com/O/R",
		"gitlab:group/project":                   "https://gitlab.com/group/project",
		"bitbucket:team/repo":                    "https://bitbucket.org/team/repo",
		"https://gitlab.com/old/place.git":       "https://gitlab.com/old/place",
		"":                                       "",
		"not a url":                              "",
		"file:///home/me/repo":                   "",
		"javascript:alert(1)":                    "",
	} {
		if got := normaliseRepo(in); got != want {
			t.Errorf("normaliseRepo(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGitHubRepo(t *testing.T) {
	tests := []struct {
		in          string
		owner, repo string
		ok          bool
	}{
		{"https://github.com/o/r", "o", "r", true},
		{"https://github.com/homebridge/homebridge-config-ui-x", "homebridge", "homebridge-config-ui-x", true},
		{"https://github.com/o.x/r_y-z/tree/main/packages/a", "o.x", "r_y-z", true},
		{"https://github.com/o/r.git", "o", "r", true},
		{"https://github.com/o", "", "", false},
		{"https://github.com/", "", "", false},
		{"http://github.com/o/r", "", "", false},
		{"https://gitlab.com/o/r", "", "", false},
		{"https://github.com.evil.example/o/r", "", "", false},
		{"https://github.com/o%20x/r", "", "", false},
		{"https://github.com/../r", "", "", false},
		{"https://github.com/o/r%2F..", "", "", false},
		{"https://user@github.com/o/r", "", "", false},
		{"", "", "", false},
	}
	for _, tt := range tests {
		owner, repo, ok := GitHubRepo(tt.in)
		if owner != tt.owner || repo != tt.repo || ok != tt.ok {
			t.Errorf("GitHubRepo(%q) = %q, %q, %v; want %q, %q, %v", tt.in, owner, repo, ok, tt.owner, tt.repo, tt.ok)
		}
	}
}

func TestOpenIssues(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		checkJSONAccept(t, r)
		switch r.URL.Path {
		case "/repos/example-owner/homebridge-example":
			_, _ = io.WriteString(w, `{"id":123456789,"name":"homebridge-example","full_name":"example-owner/homebridge-example",
				"private":false,"archived":false,"stargazers_count":311,"forks_count":40,
				"open_issues_count":27,"open_issues":27,"pushed_at":"2026-11-20T08:00:00Z"}`)
		case "/repos/limited/repo":
			w.Header().Set("X-RateLimit-Limit", "60")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "1796000000")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for 203.0.113.7. (But here's the good news: Authenticated requests get a higher rate limit.)","documentation_url":"https://docs.github.com/rest/overview/resources-in-the-rest-api#rate-limiting"}`)
		case "/repos/secondary/repo":
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/repos/server/error":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	})
	c := &Client{GitHubAPI: srv.URL}
	ctx := context.Background()

	n, ok, err := c.OpenIssues(ctx, "https://github.com/example-owner/homebridge-example")
	if err != nil || !ok || n != 27 {
		t.Errorf("OpenIssues = %d, %v, %v", n, ok, err)
	}
	_, ok, err = c.OpenIssues(ctx, "https://github.com/limited/repo")
	if err == nil || ok || !strings.Contains(err.Error(), "rate limit") || !strings.Contains(err.Error(), "403") {
		t.Errorf("rate limited: %v, %v", ok, err)
	}
	_, _, err = c.OpenIssues(ctx, "https://github.com/secondary/repo")
	if err == nil || !strings.Contains(err.Error(), "rate limit") || !strings.Contains(err.Error(), "429") {
		t.Errorf("429: %v", err)
	}
	if _, _, err := c.OpenIssues(ctx, "https://github.com/server/error"); err == nil || !strings.Contains(err.Error(), "status 503") {
		t.Errorf("503: %v", err)
	}
	if _, ok, err := c.OpenIssues(ctx, "https://github.com/gone/repo"); ok || err != nil {
		t.Errorf("missing repository: %v, %v", ok, err)
	}
	before := srv.count.Load()
	if _, ok, err := c.OpenIssues(ctx, "https://gitlab.com/o/r"); ok || err != nil {
		t.Errorf("not GitHub: %v, %v", ok, err)
	}
	if srv.count.Load() != before {
		t.Error("a request was sent for a repository not on GitHub")
	}
}

func TestChangelog(t *testing.T) {
	big := strings.Repeat("- line\n", MaxChangelog/7+100)
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/o/lower/HEAD/changelog.md":
			_, _ = io.WriteString(w, "# Changelog\n\n## 1.0.0\n- first\n")
		case "/o/big/HEAD/CHANGELOG.md":
			_, _ = io.WriteString(w, big)
		case "/o/limited/HEAD/CHANGELOG.md":
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "404: Not Found")
		}
	})
	c := &Client{GitHubRaw: srv.URL}
	ctx := context.Background()

	text, ok, err := c.Changelog(ctx, "https://github.com/o/lower")
	if err != nil || !ok || !strings.Contains(text, "## 1.0.0") {
		t.Errorf("lower-case changelog: %q, %v, %v", text, ok, err)
	}
	text, ok, err = c.Changelog(ctx, "https://github.com/o/big")
	if err != nil || !ok || len(text) != MaxChangelog {
		t.Errorf("big changelog: %d bytes, %v, %v; want %d", len(text), ok, err, MaxChangelog)
	}
	if _, ok, err := c.Changelog(ctx, "https://github.com/o/none"); ok || err != nil {
		t.Errorf("no changelog: %v, %v", ok, err)
	}
	if _, _, err := c.Changelog(ctx, "https://github.com/o/limited"); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Errorf("limited: %v", err)
	}
	before := srv.count.Load()
	if _, ok, err := c.Changelog(ctx, "https://bitbucket.org/o/r"); ok || err != nil {
		t.Errorf("not GitHub: %v, %v", ok, err)
	}
	if srv.count.Load() != before {
		t.Error("a request was sent for a repository not on GitHub")
	}
}

const changelogFixture = "# Changelog\n" +
	"\n" +
	"All notable changes to this project will be documented in this file.\n" +
	"\n" +
	"## [Unreleased]\n" +
	"\n" +
	"- BREAKING CHANGE: not released yet, must not show\n" +
	"\n" +
	"## [2.1.0] - 2026-11-20\n" +
	"\n" +
	"- BREAKING CHANGE: above the target, must not show\n" +
	"\n" +
	"## [2.0.0] - 2026-01-02\n" +
	"\n" +
	"### Changed\n" +
	"\n" +
	"- BREAKING CHANGE: Node.js 18.15 or later is required\n" +
	"- Faster discovery of devices\n" +
	"- Breaking: the `pollInterval` option is now in seconds\n" +
	"\n" +
	"### ⚠ BREAKING CHANGES\n" +
	"\n" +
	"* drop support for Homebridge 1.6\n" +
	"\n" +
	"### Fixed\n" +
	"\n" +
	"- Reconnect after the hub reboots\n" +
	"\n" +
	"## v1.5.0\n" +
	"\n" +
	"- ⚠️ breaking: accessories are renamed from the device's own name\n" +
	"- Added support for fans\n" +
	"\n" +
	"### 1.4.2\n" +
	"\n" +
	"- BREAKING CHANGE: the old version, must not show\n" +
	"- Fixed a crash\n" +
	"\n" +
	"## 01.2.3\n" +
	"\n" +
	"- breaking under an unparseable version, must not show\n"

func TestBreakingNotes(t *testing.T) {
	got := BreakingNotes(changelogFixture, "1.4.2", "2.0.0", 50)
	want := strings.Join([]string{
		"## [2.0.0] - 2026-01-02",
		"- BREAKING CHANGE: Node.js 18.15 or later is required",
		"- Breaking: the `pollInterval` option is now in seconds",
		"### ⚠ BREAKING CHANGES",
		"* drop support for Homebridge 1.6",
		"## v1.5.0",
		"- ⚠️ breaking: accessories are renamed from the device's own name",
	}, "\n")
	if got != want {
		t.Errorf("BreakingNotes =\n%s\n\nwant\n%s", got, want)
	}

	if got := BreakingNotes(changelogFixture, "1.4.2", "2.0.0", 3); got != strings.Join(strings.Split(want, "\n")[:3], "\n") {
		t.Errorf("maxLines 3 =\n%s", got)
	}
	// A heading is not left without a line under it.
	if got := BreakingNotes(changelogFixture, "1.4.2", "2.0.0", 6); strings.HasSuffix(got, "## v1.5.0") {
		t.Errorf("maxLines 6 ends with a bare heading:\n%s", got)
	}
	if got := BreakingNotes(changelogFixture, "1.5.0", "1.5.0", 50); got != "" {
		t.Errorf("empty range = %q", got)
	}
	if got := BreakingNotes(changelogFixture, "2.0.0", "2.0.1", 50); got != "" {
		t.Errorf("no sections = %q", got)
	}
	if got := BreakingNotes(changelogFixture, "1.4.1", "1.4.2", 50); got != "### 1.4.2\n- BREAKING CHANGE: the old version, must not show" {
		t.Errorf("1.4.1..1.4.2 = %q", got)
	}
	if got := BreakingNotes(changelogFixture, "bad", "2.0.0", 50); got != "" {
		t.Errorf("bad from = %q", got)
	}
	if got := BreakingNotes("", "1.0.0", "2.0.0", 50); got != "" {
		t.Errorf("empty changelog = %q", got)
	}
	crlf := strings.ReplaceAll(changelogFixture, "\n", "\r\n")
	if got := BreakingNotes(crlf, "1.4.2", "2.0.0", 0); got != want {
		t.Errorf("CRLF changelog =\n%s", got)
	}
}
