package nodedist

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// indexJSON is a trimmed index.json, deliberately out of order, with
// entries that must be skipped.
const indexJSON = `[
  {"version":"v20.18.0","date":"2024-10-03","files":["linux-x64"],"npm":"10.8.2","v8":"11.3.244.8","uv":"1.46.0","zlib":"1.3.0.1-motley","openssl":"3.0.13+quic","modules":"115","lts":"Iron","security":false},
  {"version":"v23.1.0","date":"2024-10-24","modules":"131","lts":false,"security":false},
  {"version":"v22.11.0","date":"2024-10-29","modules":"127","lts":"Jod","security":false},
  {"version":"v22.10.0","date":"2024-10-16","modules":"127","lts":false,"security":false},
  {"version":"v22.9.0","date":"2024-09-17","modules":"127","lts":false,"security":true},
  {"version":"v20.9.0","date":"2023-10-24","modules":115,"lts":"Iron","security":false},
  {"version":"v18.20.4","date":"2024-07-08","modules":"108","lts":"Hydrogen","security":true},
  {"version":"v0.10.48","date":"2016-10-18","lts":false,"security":false},
  {"version":"v24.0.0-rc.1","date":"2025-04-01","modules":"137","lts":false},
  {"version":"not-a-version","date":"2024-01-01","modules":"1","lts":false},
  {"version":"22.12.0","date":"2024-12-03","modules":"127","lts":"Jod"},
  {"version":"v21.0.0","date":"2023-10-17","modules":{"bad":true},"lts":false},
  "garbage",
  {"version":"v19.0.0","date":"2022-10-18","modules":"111","lts":true,"security":false}
]`

const scheduleJSON = `{
  "v0.10": {"start":"2013-03-11","end":"2016-10-31"},
  "v0.12": {"start":"2015-02-06","end":"2016-12-31"},
  "v4": {"start":"2015-09-08","lts":"2015-10-12","maintenance":"2017-04-01","end":"2018-04-30","codename":"Argon"},
  "v21": {"start":"2023-10-17","maintenance":"2024-04-01","end":"2024-06-01"},
  "v22": {"start":"2024-04-24","lts":"2024-10-29","maintenance":"2025-10-21","end":"2027-04-30","codename":"Jod"},
  "v23": {"start":"2024-10-16","maintenance":"2025-04-01","end":"2025-06-01"},
  "v99": {"start":"someday","end":"2099-01-01"},
  "v007": {"start":"2020-01-01","end":"2021-01-01"},
  "x22": {"start":"2024-04-24","end":"2027-04-30"},
  "v25": "garbage"
}`

type fixture struct {
	srv       *httptest.Server
	indexHits atomic.Int32
	schedHits atomic.Int32
	mu        sync.Mutex
	index     string
	sched     string
	status    int
	headers   []http.Header
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{index: indexJSON, sched: scheduleJSON, status: http.StatusOK}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.headers = append(f.headers, r.Header.Clone())
		index, sched, status := f.index, f.sched, f.status
		f.mu.Unlock()
		if r.Method != http.MethodGet {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/dist/index.json":
			f.indexHits.Add(1)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(index))
		case "/schedule.json":
			f.schedHits.Add(1)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(sched))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) client(now *time.Time) *Client {
	c := &Client{
		Dist:        f.srv.URL + "/dist/",
		ScheduleURL: f.srv.URL + "/schedule.json",
		HTTP:        f.srv.Client(),
	}
	if now != nil {
		c.Now = func() time.Time { return *now }
	}
	return c
}

func versions(rels []Release) []string {
	out := make([]string, len(rels))
	for i, r := range rels {
		out[i] = r.Version
	}
	return out
}

func TestReleases(t *testing.T) {
	f := newFixture(t)
	rels, err := f.client(nil).Releases(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"v23.1.0", "v22.11.0", "v22.10.0", "v22.9.0", "v20.18.0", "v20.9.0", "v19.0.0", "v18.20.4", "v0.10.48"}
	if got := versions(rels); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("versions = %v, want %v", got, want)
	}
	byVer := map[string]Release{}
	for _, r := range rels {
		byVer[r.Version] = r
	}
	if r := byVer["v22.11.0"]; r != (Release{Version: "v22.11.0", Date: "2024-10-29", LTS: "Jod", Modules: "127"}) {
		t.Errorf("v22.11.0 = %+v", r)
	}
	if r := byVer["v23.1.0"]; r.LTS != "" {
		t.Errorf("v23.1.0 LTS = %q, want empty for false", r.LTS)
	}
	if r := byVer["v19.0.0"]; r.LTS != "" {
		t.Errorf("v19.0.0 LTS = %q, want empty for a non-string", r.LTS)
	}
	if r := byVer["v20.9.0"]; r.Modules != "115" {
		t.Errorf("numeric modules = %q, want 115", r.Modules)
	}
	if r := byVer["v0.10.48"]; r.Modules != "" {
		t.Errorf("missing modules = %q, want empty", r.Modules)
	}
	if !byVer["v22.9.0"].Security || !byVer["v18.20.4"].Security {
		t.Error("security flag lost")
	}
	h := f.headers[0]
	if h.Get("Authorization") != "" || h.Get("Cookie") != "" {
		t.Error("request carried credentials")
	}
}

func TestReleasesCache(t *testing.T) {
	f := newFixture(t)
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
	if n := f.indexHits.Load(); n != 1 {
		t.Fatalf("index fetched %d times within the TTL, want 1", n)
	}
	if again[0].Version != "v23.1.0" {
		t.Fatalf("cache was changed through a returned slice: %q", again[0].Version)
	}
	// Schedule has its own cache.
	if _, err := c.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.schedHits.Load(); n != 1 {
		t.Fatalf("schedule fetched %d times, want 1", n)
	}

	now = now.Add(time.Second)
	if _, err := c.Releases(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.indexHits.Load(); n != 2 {
		t.Fatalf("index fetched %d times after the TTL, want 2", n)
	}

	// A clock that went backwards refetches.
	now = now.Add(-time.Hour)
	if _, err := c.Releases(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.indexHits.Load(); n != 3 {
		t.Fatalf("index fetched %d times after the clock went back, want 3", n)
	}
}

func TestErrorsAreNotCached(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	c := f.client(&now)
	f.status = http.StatusBadGateway
	_, err := c.Releases(context.Background())
	if err == nil || !strings.Contains(err.Error(), "reading Node.js releases") || !strings.Contains(err.Error(), "502") {
		t.Fatalf("err = %v, want a status error", err)
	}
	f.mu.Lock()
	f.status = http.StatusOK
	f.mu.Unlock()
	if _, err := c.Releases(context.Background()); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
}

func TestSchedule(t *testing.T) {
	f := newFixture(t)
	lines, err := f.client(nil).Schedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4 (4, 21, 22, 23): %v", len(lines), lines)
	}
	date := func(s string) time.Time {
		d, err := time.Parse(time.DateOnly, s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	want22 := Line{Major: 22, Codename: "Jod", Start: date("2024-04-24"), LTS: date("2024-10-29"), Maintenance: date("2025-10-21"), End: date("2027-04-30")}
	if got := lines[22]; got != want22 {
		t.Errorf("v22 = %+v, want %+v", got, want22)
	}
	if got := lines[22].End.Location(); got != time.UTC {
		t.Errorf("dates in %v, want UTC", got)
	}
	l23 := lines[23]
	if l23.Codename != "" || !l23.LTS.IsZero() || l23.Maintenance != date("2025-04-01") {
		t.Errorf("v23 = %+v", l23)
	}
	if _, ok := lines[0]; ok {
		t.Error("v0.x lines were kept")
	}
	if _, ok := lines[99]; ok {
		t.Error("line with a bad date was kept")
	}
	if _, ok := lines[7]; ok {
		t.Error("key with a leading zero was kept")
	}
}

func TestScheduleDefaultsAndErrors(t *testing.T) {
	f := newFixture(t)
	f.sched = `[1, 2]`
	_, err := f.client(nil).Schedule(context.Background())
	if err == nil || !strings.Contains(err.Error(), "reading the Node.js release schedule") {
		t.Fatalf("err = %v", err)
	}

	f.index = `{"not":"an array"}`
	if _, err := f.client(nil).Releases(context.Background()); err == nil {
		t.Fatal("decoded an object as index.json")
	}

	c := &Client{Dist: f.srv.URL + "/missing", ScheduleURL: f.srv.URL + "/missing.json", HTTP: f.srv.Client()}
	_, err = c.Releases(context.Background())
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("missing index: %v", err)
	}
	_, err = c.Schedule(context.Background())
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("missing schedule: %v", err)
	}
}

func TestBodyLimit(t *testing.T) {
	big := "[" + strings.Repeat(" ", maxBody) + "]"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(big))
	}))
	defer srv.Close()
	c := &Client{Dist: srv.URL, HTTP: srv.Client()}
	_, err := c.Releases(context.Background())
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want a size error", err)
	}

	exact := "[" + strings.Repeat(" ", maxBody-2) + "]"
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(exact))
	}))
	defer srv2.Close()
	c2 := &Client{Dist: srv2.URL, HTTP: srv2.Client()}
	if _, err := c2.Releases(context.Background()); err != nil {
		t.Fatalf("body of exactly maxBody: %v", err)
	}
}

func TestContextCancel(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.client(nil).Releases(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestConcurrent(t *testing.T) {
	f := newFixture(t)
	c := f.client(nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := c.Releases(context.Background()); err != nil {
				t.Error(err)
			}
			if _, err := c.Schedule(context.Background()); err != nil {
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

func TestMajor(t *testing.T) {
	for in, want := range map[string]int{
		"v22.11.0":    22,
		"22.11.0":     22,
		" v18.0.0 ":   18,
		"v0.10.48":    0,
		"23.0.0-rc.1": 23,
		"v22":         -1,
		"22":          -1,
		"":            -1,
		"abc":         -1,
		"v022.1.0":    -1,
	} {
		if got := Major(in); got != want {
			t.Errorf("Major(%q) = %d, want %d", in, got, want)
		}
	}
}

func fixtureReleases(t *testing.T) []Release {
	t.Helper()
	rels, err := parseIndex([]byte(indexJSON))
	if err != nil {
		t.Fatal(err)
	}
	return rels
}

func TestLatest(t *testing.T) {
	rels := fixtureReleases(t)
	// Reverse to show order does not matter.
	rev := make([]Release, len(rels))
	for i, r := range rels {
		rev[len(rels)-1-i] = r
	}
	for _, in := range [][]Release{rels, rev} {
		if r, ok := LatestLTS(in); !ok || r.Version != "v22.11.0" {
			t.Errorf("LatestLTS = %v %v", r.Version, ok)
		}
		if r, ok := LatestInMajor(in, 20); !ok || r.Version != "v20.18.0" {
			t.Errorf("LatestInMajor(20) = %v %v", r.Version, ok)
		}
		if _, ok := LatestInMajor(in, 17); ok {
			t.Error("LatestInMajor(17) found a release")
		}
	}
	if _, ok := LatestLTS(nil); ok {
		t.Error("LatestLTS(nil) found a release")
	}
	withPre := append([]Release{{Version: "v24.0.0-rc.1", LTS: "Krypton"}, {Version: "junk", LTS: "X"}}, rels...)
	if r, _ := LatestLTS(withPre); r.Version != "v22.11.0" {
		t.Errorf("LatestLTS picked %q", r.Version)
	}
	if r, ok := LatestInMajor(withPre, 24); ok {
		t.Errorf("LatestInMajor(24) picked prerelease %q", r.Version)
	}
}

func TestFind(t *testing.T) {
	rels := fixtureReleases(t)
	for spec, want := range map[string]string{
		"lts":       "v22.11.0",
		" LTS ":     "v22.11.0",
		"Lts":       "v22.11.0",
		"22":        "v22.11.0",
		"v22":       "v22.11.0",
		"22.10":     "v22.10.0",
		"v22.9":     "v22.9.0",
		"20":        "v20.18.0",
		"20.9.0":    "v20.9.0",
		"v18.20.4":  "v18.20.4",
		" 23.1.0\n": "v23.1.0",
		"0":         "v0.10.48",
	} {
		r, err := Find(rels, spec)
		if err != nil || r.Version != want {
			t.Errorf("Find(%q) = %q, %v; want %q", spec, r.Version, err, want)
		}
	}
	for _, spec := range []string{"17", "22.12", "22.11.1", "24", "v24.0.0"} {
		if _, err := Find(rels, spec); !errors.Is(err, ErrNotFound) {
			t.Errorf("Find(%q) err = %v, want ErrNotFound", spec, err)
		}
	}
	for _, spec := range []string{"", "latest", "22.x", "22.11.0.1", "022", "22.011", "v", "^22", "22.", ".22", "-1", "24.0.0-rc.1", "vv22", "22 11"} {
		_, err := Find(rels, spec)
		if err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("Find(%q) err = %v, want an invalid spec error", spec, err)
		}
	}
	if _, err := Find(nil, "lts"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Find(nil, lts) err = %v", err)
	}
	pre := []Release{{Version: "v24.0.0-rc.1"}}
	if _, err := Find(pre, "24"); !errors.Is(err, ErrNotFound) {
		t.Errorf("prerelease matched: %v", err)
	}
}
