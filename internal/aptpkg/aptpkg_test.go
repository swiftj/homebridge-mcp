package aptpkg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const stableNotes = "Homebridge Apt Package Manifest\r\n" +
	"\r\n" +
	"**Release Version**: 2.0.28\r\n" +
	"**Release Type**: stable\r\n" +
	"\r\n" +
	"| Package | Version |\r\n" +
	"|:-------:|:-------:|\r\n" +
	"| NodeJS | v26.14.0 |\r\n" +
	"| Homebridge UI | 5.30.2 |\r\n" +
	"| Homebridge | 2.5.1 |\r\n" +
	"\r\n" +
	"The 32-bit ARM (armhf) package ships NodeJS v22.23.5.\r\n" +
	"\r\n" +
	"## What's Changed\r\n" +
	"* Bump things by someone\r\n" +
	"| Homebridge | 9.9.9 |\r\n"

const betaNotes = `Homebridge Apt Package Manifest

**Release Version**: 2.0.29~beta.20261203
**Release Type**: beta

| Package | Version |
|:-------:|:-------:|
| NodeJS | v26.15.0 |
| Homebridge UI | 5.31.0-beta.1 |
| Homebridge | 2.6.0-beta.2 |
| Homebridge Updater | 3.1.15 |
`

const oldNotes = `**Release Version**: 1.0.9
**Release Type**: stable

| Package | Version |
|:-------:|:-------:|
| Node.js | v18.17.1 |
| Homebridge Config UI X | 4.50.1 |
| Homebridge | 1.6.1 |
`

func TestParseManifest(t *testing.T) {
	tests := []struct {
		name  string
		notes string
		want  Manifest
		ok    bool
	}{
		{"stable crlf", stableNotes, Manifest{Version: "2.0.28", Channel: "stable", Node: "26.14.0", Homebridge: "2.5.1", UI: "5.30.2"}, true},
		{"beta", betaNotes, Manifest{Version: "2.0.29~beta.20261203", Channel: "beta", Node: "26.15.0", Homebridge: "2.6.0-beta.2", UI: "5.31.0-beta.1"}, true},
		{"old names", oldNotes, Manifest{Version: "1.0.9", Channel: "stable", Node: "18.17.1", Homebridge: "1.6.1", UI: "4.50.1"}, true},
		{"no version", "| NodeJS | v20.0.0 |\n**Release Type**: stable", Manifest{Channel: "stable", Node: "20.0.0"}, false},
		{"empty", "", Manifest{}, false},
		{"plain keys, v version, case", "release version: v3.0.0\n| NODEJS | `v24.1.0` |\n| homebridge ui | **5.0.0** |", Manifest{Version: "3.0.0", Node: "24.1.0", UI: "5.0.0"}, true},
		{"missing rows", "**Release Version**: 2.0.1\n**Release Type**: stable\n", Manifest{Version: "2.0.1", Channel: "stable"}, true},
		{"heading before manifest", "# Manifest\n**Release Version**: 2.0.2\n| NodeJS | v22.0.0 |\n# Changes\n| Homebridge | 9.9.9 |", Manifest{Version: "2.0.2", Node: "22.0.0"}, true},
		{"first value wins", "**Release Version**: 2.0.3\n**Release Version**: 2.0.4\n| NodeJS | v22.0.0 |\n| NodeJS | v23.0.0 |", Manifest{Version: "2.0.3", Node: "22.0.0"}, true},
		{"short rows ignored", "**Release Version**: 2.0.5\n|\n| NodeJS |", Manifest{Version: "2.0.5"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseManifest(tt.notes)
			if got != tt.want || ok != tt.ok {
				t.Errorf("got %+v, %v; want %+v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestValidVersion(t *testing.T) {
	for v, want := range map[string]bool{
		"2.0.28":                             true,
		"0.0.0":                              true,
		"10.20.30":                           true,
		"2.0.29~beta.20261203":               false,
		"v2.0.28":                            false,
		"2.0":                                false,
		"2.0.28.1":                           false,
		"02.0.28":                            false,
		"2.00.28":                            false,
		"2..28":                              false,
		"":                                   false,
		" 2.0.28":                            false,
		"2.0.28-1":                           false,
		"2.0.+1":                             false,
		"1234567890.1234567890.123456789012": false, // 34 characters
		"1234567890.1234567890.1234567890":   true,  // 32 characters
	} {
		if got := ValidVersion(v); got != want {
			t.Errorf("ValidVersion(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestFind(t *testing.T) {
	rels := []Release{{Version: "2.0.28", Node: "26.14.0"}, {Version: "2.0.9"}}
	if r, ok := Find(rels, "2.0.28"); !ok || r.Node != "26.14.0" {
		t.Errorf("Find = %+v, %v", r, ok)
	}
	for _, v := range []string{"2.0.2", "v2.0.28", "", "2.0.29~beta.1"} {
		if _, ok := Find(rels, v); ok {
			t.Errorf("Find(%q) found a release", v)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want int
	}{
		{"2.0.28", "2.0.9", 1},
		{"2.0.9", "2.0.28", -1},
		{"2.0.28", "2.0.28", 0},
		{"10.0.0", "9.99.99", 1},
		{"1.10.0", "1.9.0", 1},
	} {
		if got := compareVersions(tt.a, tt.b); got != tt.want {
			t.Errorf("compareVersions(%s, %s) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

type ghRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"published_at"`
	Body        string `json:"body"`
	HTMLURL     string `json:"html_url"`
}

func stable(v, node string) ghRelease {
	return ghRelease{
		TagName:     "v" + v,
		PublishedAt: "2026-11-0" + strconv.Itoa(len(v)%9+1) + "T12:00:00Z",
		Body:        fmt.Sprintf("**Release Version**: %s\n**Release Type**: stable\n\n| Package | Version |\n|:-:|:-:|\n| NodeJS | v%s |\n| Homebridge UI | 5.30.2 |\n| Homebridge | 2.5.1 |\n", v, node),
	}
}

type ghFixture struct {
	srv   *httptest.Server
	hits  atomic.Int32
	mu    sync.Mutex
	pages map[int][]ghRelease
	// respond, when set, replaces the handler's answer.
	respond func(w http.ResponseWriter, r *http.Request) bool
	reqs    []seenRequest
}

// seenRequest is what the fixture keeps of a request.
type seenRequest struct {
	Header http.Header
	URL    url.URL
}

func newGH(t *testing.T, pages map[int][]ghRelease) *ghFixture {
	t.Helper()
	f := &ghFixture{pages: pages}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.mu.Lock()
		f.reqs = append(f.reqs, seenRequest{Header: r.Header.Clone(), URL: *r.URL})
		respond := f.respond
		f.mu.Unlock()
		if respond != nil && respond(w, r) {
			return
		}
		if r.URL.Path != "/repos/homebridge/homebridge-apt-pkg/releases" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("per_page") != "100" {
			http.Error(w, "per_page", http.StatusBadRequest)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		list := f.pages[page]
		if list == nil {
			list = []ghRelease{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *ghFixture) client(now *time.Time) *Client {
	c := &Client{GitHubAPI: f.srv.URL + "/", HTTP: f.srv.Client()}
	if now != nil {
		c.Now = func() time.Time { return *now }
	}
	return c
}

func relVersions(rels []Release) string {
	vs := make([]string, len(rels))
	for i, r := range rels {
		vs[i] = r.Version
	}
	return strings.Join(vs, " ")
}

func TestReleasesFiltersAndSorts(t *testing.T) {
	current := ghRelease{TagName: "v2.0.28", PublishedAt: "2026-11-20T10:30:00Z", Body: stableNotes}
	beta := ghRelease{TagName: "v2.0.29-beta.20261203", Prerelease: true, PublishedAt: "2026-12-03T10:00:00Z", Body: betaNotes}
	betaNotMarked := ghRelease{TagName: "v2.0.29-beta.20261202", PublishedAt: "2026-12-02T10:00:00Z", Body: betaNotes}
	draft := stable("2.0.30", "26.16.0")
	draft.Draft = true
	pre := stable("2.0.31", "26.16.0")
	pre.Prerelease = true
	mismatch := stable("2.0.27", "26.13.0")
	mismatch.TagName = "v2.0.26"
	noNode := ghRelease{TagName: "v2.0.25", Body: "**Release Version**: 2.0.25\n| Homebridge | 2.5.0 |"}
	noManifest := ghRelease{TagName: "v2.0.24", Body: "Just some notes."}
	noV := stable("2.0.23", "26.12.0")
	noV.TagName = "2.0.23"
	badTime := stable("2.0.9", "24.0.0")
	badTime.PublishedAt = ""
	old := ghRelease{TagName: "v1.0.9", PublishedAt: "2023-08-01T00:00:00Z", Body: oldNotes}

	f := newGH(t, map[int][]ghRelease{1: {beta, betaNotMarked, current, draft, pre, mismatch, noNode, noManifest, noV, badTime, old}})
	rels, err := f.client(nil).Releases(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := relVersions(rels), "2.0.28 2.0.9 1.0.9"; got != want {
		t.Fatalf("versions = %q, want %q", got, want)
	}
	want := Release{Version: "2.0.28", Published: time.Date(2026, 11, 20, 10, 30, 0, 0, time.UTC), Node: "26.14.0", Homebridge: "2.5.1", UI: "5.30.2"}
	if !rels[0].Published.Equal(want.Published) || rels[0].Node != want.Node || rels[0].UI != want.UI || rels[0].Homebridge != want.Homebridge {
		t.Errorf("2.0.28 = %+v, want %+v", rels[0], want)
	}
	if !rels[1].Published.IsZero() {
		t.Errorf("bad published_at gave %v", rels[1].Published)
	}
	if rels[2].UI != "4.50.1" || rels[2].Node != "18.17.1" {
		t.Errorf("old release = %+v", rels[2])
	}
	if n := f.hits.Load(); n != 1 {
		t.Errorf("%d requests for a short first page, want 1", n)
	}

	r := f.reqs[0]
	if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
		t.Errorf("Accept = %q", got)
	}
	if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
		t.Errorf("X-GitHub-Api-Version = %q", got)
	}
	if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
		t.Error("request carried credentials")
	}
	if got := r.URL.Query().Get("page"); got != "1" {
		t.Errorf("page = %q", got)
	}
}

func TestReleasesTwoPages(t *testing.T) {
	page1 := make([]ghRelease, 0, 100)
	for i := 100; i > 0; i-- {
		page1 = append(page1, stable("3.0."+strconv.Itoa(i), "26.0.0"))
	}
	// The second page repeats one release (it moved between pages) and
	// holds an older one; a third page must never be read.
	page2 := []ghRelease{stable("3.0.1", "26.0.0"), stable("2.9.0", "24.0.0")}
	f := newGH(t, map[int][]ghRelease{1: page1, 2: page2, 3: {stable("1.0.0", "20.0.0")}})
	rels, err := f.client(nil).Releases(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 101 {
		t.Fatalf("got %d releases, want 101", len(rels))
	}
	if rels[0].Version != "3.0.100" || rels[99].Version != "3.0.1" || rels[100].Version != "2.9.0" {
		t.Errorf("order: first %s, 100th %s, last %s", rels[0].Version, rels[99].Version, rels[100].Version)
	}
	if n := f.hits.Load(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
	if _, ok := Find(rels, "1.0.0"); ok {
		t.Error("third page was read")
	}
}

func TestReleasesFullSecondPageStops(t *testing.T) {
	full := func(minor int) []ghRelease {
		out := make([]ghRelease, 100)
		for i := range out {
			out[i] = stable(fmt.Sprintf("4.%d.%d", minor, i), "26.0.0")
		}
		return out
	}
	f := newGH(t, map[int][]ghRelease{1: full(1), 2: full(0), 3: full(9)})
	rels, err := f.client(nil).Releases(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 200 || f.hits.Load() != 2 {
		t.Errorf("got %d releases from %d requests, want 200 from 2", len(rels), f.hits.Load())
	}
}

func TestReleasesCache(t *testing.T) {
	f := newGH(t, map[int][]ghRelease{1: {stable("2.0.28", "26.14.0")}})
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	c := f.client(&now)
	ctx := context.Background()
	first, err := c.Releases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first[0].Version = "mutated"
	now = now.Add(CacheTTL - time.Second)
	again, err := c.Releases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if f.hits.Load() != 1 || again[0].Version != "2.0.28" {
		t.Fatalf("hits %d, version %q", f.hits.Load(), again[0].Version)
	}
	now = now.Add(time.Second)
	if _, err := c.Releases(ctx); err != nil {
		t.Fatal(err)
	}
	if f.hits.Load() != 2 {
		t.Fatalf("hits %d after the TTL, want 2", f.hits.Load())
	}
}

func TestReleasesEmptyIsCached(t *testing.T) {
	f := newGH(t, map[int][]ghRelease{})
	c := f.client(nil)
	for range 2 {
		rels, err := c.Releases(context.Background())
		if err != nil || len(rels) != 0 {
			t.Fatalf("rels %v, err %v", rels, err)
		}
	}
	if f.hits.Load() != 1 {
		t.Errorf("hits = %d, want 1", f.hits.Load())
	}
}

func TestRateLimit(t *testing.T) {
	reset := time.Date(2026, 12, 4, 11, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name    string
		status  int
		headers map[string]string
		want    string
		limited bool
	}{
		{"primary 403", 403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(reset.Unix(), 10)}, "resets at 2026-12-04T11:00:00Z", true},
		{"primary 429", 429, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(reset.Unix(), 10)}, "resets at 2026-12-04T11:00:00Z", true},
		{"secondary retry-after", 403, map[string]string{"Retry-After": "120"}, "resets at 2026-12-04T10:02:00Z", true},
		{"no reset", 429, map[string]string{"X-RateLimit-Remaining": "0"}, "try again later", true},
		{"plain forbidden", 403, map[string]string{"X-RateLimit-Remaining": "42"}, "403 Forbidden", false},
		{"server error", 500, map[string]string{"X-RateLimit-Remaining": "0"}, "500 Internal Server Error", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newGH(t, nil)
			f.respond = func(w http.ResponseWriter, _ *http.Request) bool {
				for k, v := range tt.headers {
					w.Header().Set(k, v)
				}
				http.Error(w, `{"message":"API rate limit exceeded"}`, tt.status)
				return true
			}
			n := now
			_, err := f.client(&n).Releases(context.Background())
			if err == nil {
				t.Fatal("no error")
			}
			msg := err.Error()
			if !strings.HasPrefix(msg, "reading Homebridge apt package releases: ") || !strings.Contains(msg, tt.want) {
				t.Errorf("err = %q, want it to contain %q", msg, tt.want)
			}
			if got := errors.Is(err, errRateLimited); got != tt.limited {
				t.Errorf("rate limited = %v, want %v (%q)", got, tt.limited, msg)
			}
			if tt.limited && !strings.Contains(msg, "GitHub rate limit") {
				t.Errorf("err = %q does not name the GitHub rate limit", msg)
			}
		})
	}
}

func TestErrorsAreNotCached(t *testing.T) {
	f := newGH(t, map[int][]ghRelease{1: {stable("2.0.28", "26.14.0")}})
	var fail atomic.Bool
	fail.Store(true)
	f.respond = func(w http.ResponseWriter, _ *http.Request) bool {
		if fail.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return true
		}
		return false
	}
	c := f.client(nil)
	if _, err := c.Releases(context.Background()); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("err = %v", err)
	}
	fail.Store(false)
	rels, err := c.Releases(context.Background())
	if err != nil || len(rels) != 1 {
		t.Fatalf("after recovery: %v %v", rels, err)
	}
}

func TestBadJSON(t *testing.T) {
	f := newGH(t, nil)
	f.respond = func(w http.ResponseWriter, _ *http.Request) bool {
		_, _ = w.Write([]byte(`{"message":"not a list"}`))
		return true
	}
	_, err := f.client(nil).Releases(context.Background())
	if err == nil || !strings.Contains(err.Error(), "decoding page 1") {
		t.Fatalf("err = %v", err)
	}
}

func TestSecondPageError(t *testing.T) {
	page1 := make([]ghRelease, 100)
	for i := range page1 {
		page1[i] = stable("5.0."+strconv.Itoa(i), "26.0.0")
	}
	f := newGH(t, map[int][]ghRelease{1: page1})
	f.respond = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("page") == "2" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return true
		}
		return false
	}
	if _, err := f.client(nil).Releases(context.Background()); err == nil {
		t.Fatal("second page failure was ignored")
	}
}

func TestBodyLimit(t *testing.T) {
	f := newGH(t, nil)
	f.respond = func(w http.ResponseWriter, _ *http.Request) bool {
		_, _ = w.Write([]byte("[" + strings.Repeat(" ", maxBody) + "]"))
		return true
	}
	_, err := f.client(nil).Releases(context.Background())
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want a size error", err)
	}
}

func TestContextCancel(t *testing.T) {
	f := newGH(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.client(nil).Releases(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestConcurrent(t *testing.T) {
	f := newGH(t, map[int][]ghRelease{1: {stable("2.0.28", "26.14.0")}})
	c := f.client(nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := c.Releases(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestDefaults(t *testing.T) {
	var c Client
	if got := c.httpClient().Timeout; got != 30*time.Second {
		t.Errorf("default timeout = %v", got)
	}
	if c.now().IsZero() {
		t.Error("default clock is zero")
	}
}
