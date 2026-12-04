// Package nodedist reads Node.js releases from the official distribution
// site (https://nodejs.org/dist/index.json) and the release schedule
// (https://raw.githubusercontent.com/nodejs/Release/main/schedule.json),
// for get_node_status and the Node.js preflight. Standard library only.
package nodedist

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/semver"
)

// Defaults of Client.
const (
	DefaultDist     = "https://nodejs.org/dist"
	DefaultSchedule = "https://raw.githubusercontent.com/nodejs/Release/main/schedule.json"
	// CacheTTL is how long Releases and Schedule answers are reused.
	CacheTTL = 15 * time.Minute
	// maxBody bounds each response.
	maxBody = 8 << 20
)

// ErrNotFound is returned by Find when no release matches.
var ErrNotFound = errors.New("no such Node.js release")

// Client reads the Node.js release data. The zero value is ready to use;
// it is safe for concurrent use and caches answers for CacheTTL.
type Client struct {
	// Dist is the distribution base URL (index.json is read under it).
	Dist string
	// ScheduleURL is the schedule document's URL.
	ScheduleURL string
	// HTTP sends the requests; nil means a client with a 30 second timeout.
	HTTP *http.Client
	// Now is the clock for the cache; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	rels    []Release
	relsAt  time.Time
	sched   map[int]Line
	schedAt time.Time
}

// Release is one Node.js release from index.json.
type Release struct {
	// Version with its "v": "v22.11.0".
	Version string `json:"version"`
	// Date is the release date, "2024-10-29".
	Date string `json:"date"`
	// LTS is the LTS codename ("Jod"), "" when not an LTS release
	// (index.json has false there).
	LTS string `json:"lts"`
	// Modules is the native module ABI ("127"); a change means native
	// modules must be rebuilt.
	Modules string `json:"modules"`
	// Security marks a security release.
	Security bool `json:"security"`
}

// Line is one major release line from the schedule.
type Line struct {
	Major int
	// Codename is the LTS codename, "" for lines that are never LTS.
	Codename string
	// Start, LTS, Maintenance and End are the phase dates; LTS and
	// Maintenance are zero for lines that are never LTS.
	Start, LTS, Maintenance, End time.Time
}

// Releases returns every release, newest first (index.json's order,
// re-sorted by version so it does not depend on it). Entries that do not
// parse are skipped.
//
// An entry is skipped when it is not an object, when its version is not
// a release version ("v" and three numbers, no prerelease), or when a
// field has the wrong type; modules may be a string or a number. The
// returned slice is the caller's own; errors are not cached.
func (c *Client) Releases(ctx context.Context) ([]Release, error) {
	now := c.now()
	c.mu.Lock()
	if c.rels != nil && fresh(c.relsAt, now) {
		rels := slices.Clone(c.rels)
		c.mu.Unlock()
		return rels, nil
	}
	c.mu.Unlock()

	base := strings.TrimRight(cmp.Or(c.Dist, DefaultDist), "/")
	body, err := c.get(ctx, base+"/index.json")
	if err != nil {
		return nil, fmt.Errorf("reading Node.js releases: %w", err)
	}
	rels, err := parseIndex(body)
	if err != nil {
		return nil, fmt.Errorf("reading Node.js releases: %w", err)
	}

	c.mu.Lock()
	c.rels, c.relsAt = rels, now
	c.mu.Unlock()
	return slices.Clone(rels), nil
}

// Schedule returns the release lines by major version ("v22" in the
// document becomes 22; entries like "v0.10" are skipped). Dates are
// "YYYY-MM-DD", taken as UTC midnight.
//
// A line whose key is not "v" and a positive whole number, or one with a
// date that is not "YYYY-MM-DD", is skipped; a missing date is zero. The
// returned map is the caller's own; errors are not cached.
func (c *Client) Schedule(ctx context.Context) (map[int]Line, error) {
	now := c.now()
	c.mu.Lock()
	if c.sched != nil && fresh(c.schedAt, now) {
		m := maps.Clone(c.sched)
		c.mu.Unlock()
		return m, nil
	}
	c.mu.Unlock()

	body, err := c.get(ctx, cmp.Or(c.ScheduleURL, DefaultSchedule))
	if err != nil {
		return nil, fmt.Errorf("reading the Node.js release schedule: %w", err)
	}
	lines, err := parseSchedule(body)
	if err != nil {
		return nil, fmt.Errorf("reading the Node.js release schedule: %w", err)
	}

	c.mu.Lock()
	c.sched, c.schedAt = lines, now
	c.mu.Unlock()
	return maps.Clone(lines), nil
}

// Major returns the major version of "v22.11.0" or "22.11.0", or -1.
// Surrounding spaces are ignored and prereleases ("23.0.0-rc.1") count;
// anything that is not a full version ("22", "x") is -1.
func Major(version string) int {
	v, err := semver.Parse(version)
	if err != nil || v.Major > math.MaxInt32 {
		return -1
	}
	return int(v.Major)
}

// LatestLTS returns the newest release that is LTS. rels need not be
// sorted; releases whose version does not parse are ignored.
func LatestLTS(rels []Release) (Release, bool) {
	return newest(rels, func(r Release, _ semver.Version) bool { return r.LTS != "" })
}

// LatestInMajor returns the newest release of a major line. rels need not
// be sorted; releases whose version does not parse are ignored.
func LatestInMajor(rels []Release, major int) (Release, bool) {
	return newest(rels, func(_ Release, v semver.Version) bool { return v.Major == int64(major) })
}

// Find resolves spec against rels: "lts" (newest LTS), "22" (newest
// 22.x), "22.11" (newest 22.11.x), "22.11.0" or "v22.11.0" (exactly that
// release). Anything else is an error; no match wraps ErrNotFound.
//
// spec is trimmed and "lts" is matched case insensitively; numbers must
// not have leading zeros. Releases with a prerelease never match.
func Find(rels []Release, spec string) (Release, error) {
	s := strings.TrimSpace(spec)
	if strings.EqualFold(s, "lts") {
		if r, ok := LatestLTS(rels); ok {
			return r, nil
		}
		return Release{}, fmt.Errorf("%w: no LTS release", ErrNotFound)
	}
	nums, ok := parseSpec(s)
	if !ok {
		return Release{}, fmt.Errorf("invalid Node.js version %q: want lts, a major version (22), major.minor (22.11) or a full version (22.11.0)", s)
	}
	r, found := newest(rels, func(_ Release, v semver.Version) bool {
		got := [3]int64{v.Major, v.Minor, v.Patch}
		for i, n := range nums {
			if got[i] != n {
				return false
			}
		}
		return true
	})
	if !found {
		return Release{}, fmt.Errorf("%w: %s", ErrNotFound, s)
	}
	return r, nil
}

// parseSpec reads "22", "22.11" or "22.11.0", each with an optional "v".
func parseSpec(s string) ([]int64, bool) {
	s = strings.TrimPrefix(s, "v")
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		return nil, false
	}
	nums := make([]int64, 0, len(parts))
	for _, p := range parts {
		if !digits(p) || len(p) > 1 && p[0] == '0' {
			return nil, false
		}
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			return nil, false
		}
		nums = append(nums, n)
	}
	return nums, true
}

// digits reports whether s is one or more ASCII digits.
func digits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// newest returns the release with the highest version among those whose
// version parses without a prerelease and that keep accepts.
func newest(rels []Release, keep func(Release, semver.Version) bool) (Release, bool) {
	var (
		best    Release
		bestVer semver.Version
		found   bool
	)
	for _, r := range rels {
		v, err := semver.Parse(r.Version)
		if err != nil || len(v.Prerelease) > 0 || !keep(r, v) {
			continue
		}
		if !found || semver.Compare(v, bestVer) > 0 {
			best, bestVer, found = r, v, true
		}
	}
	return best, found
}

// rawRelease is an index.json entry as sent: lts is false or a codename,
// modules a string (or, leniently, a number).
type rawRelease struct {
	Version  string          `json:"version"`
	Date     string          `json:"date"`
	LTS      json.RawMessage `json:"lts"`
	Modules  json.RawMessage `json:"modules"`
	Security bool            `json:"security"`
}

func parseIndex(body []byte) ([]Release, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, fmt.Errorf("decoding index.json: %w", err)
	}
	type parsed struct {
		rel Release
		ver semver.Version
	}
	out := make([]parsed, 0, len(entries))
	for _, e := range entries {
		var raw rawRelease
		if err := json.Unmarshal(e, &raw); err != nil {
			continue
		}
		if !strings.HasPrefix(raw.Version, "v") {
			continue
		}
		v, err := semver.Parse(raw.Version)
		if err != nil || len(v.Prerelease) > 0 || len(v.Build) > 0 {
			continue
		}
		modules, ok := stringOrNumber(raw.Modules)
		if !ok {
			continue
		}
		var lts string
		if len(raw.LTS) > 0 && raw.LTS[0] == '"' {
			if err := json.Unmarshal(raw.LTS, &lts); err != nil {
				continue
			}
		}
		out = append(out, parsed{
			rel: Release{Version: raw.Version, Date: raw.Date, LTS: lts, Modules: modules, Security: raw.Security},
			ver: v,
		})
	}
	slices.SortStableFunc(out, func(a, b parsed) int { return semver.Compare(b.ver, a.ver) })
	rels := make([]Release, len(out))
	for i, p := range out {
		rels[i] = p.rel
	}
	return rels, nil
}

// stringOrNumber reads a JSON string or number as a string; a missing
// value or null is "".
func stringOrNumber(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String(), true
	}
	return "", false
}

// rawLine is a schedule.json entry as sent.
type rawLine struct {
	Start       string `json:"start"`
	LTS         string `json:"lts"`
	Maintenance string `json:"maintenance"`
	End         string `json:"end"`
	Codename    string `json:"codename"`
}

func parseSchedule(body []byte) (map[int]Line, error) {
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, fmt.Errorf("decoding schedule.json: %w", err)
	}
	lines := make(map[int]Line, len(entries))
	for key, e := range entries {
		major, ok := scheduleMajor(key)
		if !ok {
			continue
		}
		var raw rawLine
		if err := json.Unmarshal(e, &raw); err != nil {
			continue
		}
		l := Line{Major: major, Codename: raw.Codename}
		valid := true
		for _, d := range []struct {
			s   string
			dst *time.Time
		}{{raw.Start, &l.Start}, {raw.LTS, &l.LTS}, {raw.Maintenance, &l.Maintenance}, {raw.End, &l.End}} {
			if d.s == "" {
				continue
			}
			t, err := time.ParseInLocation(time.DateOnly, d.s, time.UTC)
			if err != nil {
				valid = false
				break
			}
			*d.dst = t
		}
		if valid {
			lines[major] = l
		}
	}
	return lines, nil
}

// scheduleMajor reads a schedule key such as "v22"; "v0.10", "v0.12" and
// keys that are not "v" and a positive whole number are rejected.
func scheduleMajor(key string) (int, bool) {
	s, ok := strings.CutPrefix(key, "v")
	if !ok || !digits(s) || s[0] == '0' {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// fresh reports whether an answer fetched at "at" may be reused at now. A
// clock that went backwards counts as stale.
func fresh(at, now time.Time) bool {
	d := now.Sub(at)
	return d >= 0 && d < CacheTTL
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

var defaultHTTP = &http.Client{Timeout: 30 * time.Second}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTP
}

// get fetches url and returns its body, at most maxBody bytes.
func (c *Client) get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "homebridge-mcp")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, fmt.Errorf("unexpected status %s from %s", resp.Status, req.URL.Redacted())
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("response from %s is larger than %d MiB", req.URL.Redacted(), maxBody>>20)
	}
	return body, nil
}
