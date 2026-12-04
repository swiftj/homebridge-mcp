// Package aptpkg reads which Homebridge, Homebridge UI and Node.js versions
// each release of the official Homebridge apt package ships, from the
// release notes of github.com/homebridge/homebridge-apt-pkg, for
// update_homebridge and upgrade_node on the apt install. Standard library
// only.
//
// Each release's notes start with a manifest table:
//
//	**Release Version**: 2.0.28
//	**Release Type**: stable
//
//	| Package | Version |
//	|:-------:|:-------:|
//	| NodeJS | v26.14.0 |
//	| Homebridge UI | 5.30.2 |
//	| Homebridge | 2.5.1 |
//
// Stable releases are tagged "v<version>" ("v2.0.28"); beta, alpha and
// legacy releases have tags with a suffix ("v2.0.29-beta.20261203") and
// apt versions with "~" ("2.0.29~beta.20261203"). The apt repository
// (repo.homebridge.io, suite stable) offers every stable version, so older
// ones stay installable for rollback.
package aptpkg

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Defaults of Client.
const (
	DefaultGitHubAPI = "https://api.github.com"
	// Repo is the repository whose releases are read.
	Repo = "homebridge/homebridge-apt-pkg"
	// CacheTTL is how long a Releases answer is reused (GitHub allows 60
	// unauthenticated requests an hour).
	CacheTTL = 15 * time.Minute
	maxBody  = 8 << 20
)

// perPage is the page size asked of GitHub, and pages how many are read.
const (
	perPage = 100
	pages   = 2
)

// Client reads the releases. The zero value is ready to use; it is safe
// for concurrent use and caches answers for CacheTTL.
type Client struct {
	GitHubAPI string
	// HTTP sends the requests; nil means a client with a 30 second timeout.
	HTTP *http.Client
	// Now is the clock for the cache; nil means time.Now.
	Now func() time.Time

	mu     sync.Mutex
	rels   []Release
	relsAt time.Time
}

// Release is one stable apt package release.
type Release struct {
	// Version is the apt package version, "2.0.28".
	Version string `json:"version"`
	// Published is when the release was published.
	Published time.Time `json:"published"`
	// Node, Homebridge and UI are the versions it ships, without "v"
	// ("26.14.0", "2.5.1", "5.30.2"); "" when the manifest lacks one.
	Node       string `json:"node"`
	Homebridge string `json:"homebridge"`
	UI         string `json:"ui"`
}

// Manifest is what ParseManifest reads from release notes.
type Manifest struct {
	Version, Channel     string
	Node, Homebridge, UI string
}

// Releases returns the stable releases among the newest 200 releases
// (GET /repos/{Repo}/releases?per_page=100, two pages), newest first by
// version. Draft releases, prereleases, tags with a suffix, and releases
// whose notes have no manifest with a Node.js version are skipped.
//
// The second page is read only when the first is full. A release is also
// skipped when its manifest's Release Version is not its tag's version;
// a version seen twice (a release that moved between pages) is kept
// once. A GitHub rate limit refusal is reported with the time it resets.
// The returned slice is the caller's own; errors are not cached.
func (c *Client) Releases(ctx context.Context) ([]Release, error) {
	now := c.now()
	c.mu.Lock()
	if c.rels != nil && fresh(c.relsAt, now) {
		rels := slices.Clone(c.rels)
		c.mu.Unlock()
		return rels, nil
	}
	c.mu.Unlock()

	base := strings.TrimRight(cmp.Or(c.GitHubAPI, DefaultGitHubAPI), "/") + "/repos/" + Repo + "/releases"
	var raws []rawRelease
	for page := 1; page <= pages; page++ {
		url := base + "?per_page=" + strconv.Itoa(perPage) + "&page=" + strconv.Itoa(page)
		body, err := c.get(ctx, url)
		if err != nil {
			return nil, fmt.Errorf("reading Homebridge apt package releases: %w", err)
		}
		var got []rawRelease
		if err := json.Unmarshal(body, &got); err != nil {
			return nil, fmt.Errorf("reading Homebridge apt package releases: decoding page %d: %w", page, err)
		}
		raws = append(raws, got...)
		if len(got) < perPage {
			break
		}
	}
	rels := stableReleases(raws)

	c.mu.Lock()
	c.rels, c.relsAt = rels, now
	c.mu.Unlock()
	return slices.Clone(rels), nil
}

// ParseManifest reads the manifest at the start of release notes. ok is
// false when the notes have no "Release Version" line. Versions lose a
// leading "v"; table rows are matched by their first cell, case
// insensitively ("NodeJS" or "Node.js"; "Homebridge UI" or "Homebridge
// Config UI X"; "Homebridge"); unknown rows are ignored.
//
// "**" emphasis around keys and values is ignored, as are "\r" line
// ends and backticks around values. The first value of each field wins,
// and reading stops at the first Markdown heading after the Release
// Version line (the changelog that follows the manifest).
func ParseManifest(notes string) (m Manifest, ok bool) {
	notes = strings.ReplaceAll(notes, "\r\n", "\n")
	for line := range strings.SplitSeq(notes, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if m.Version != "" {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "|") {
			cells := strings.Split(line, "|")
			if len(cells) < 3 {
				continue
			}
			name := strings.ToLower(cleanCell(cells[1]))
			value := trimV(cleanCell(cells[2]))
			var dst *string
			switch name {
			case "nodejs", "node.js", "node":
				dst = &m.Node
			case "homebridge ui", "homebridge config ui x", "homebridge-config-ui-x":
				dst = &m.UI
			case "homebridge":
				dst = &m.Homebridge
			}
			if dst != nil && *dst == "" {
				*dst = value
			}
			continue
		}
		key, value, found := strings.Cut(strings.ReplaceAll(line, "**", ""), ":")
		if !found {
			continue
		}
		value = cleanCell(value)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "release version":
			if m.Version == "" {
				m.Version = trimV(value)
			}
		case "release type":
			if m.Channel == "" {
				m.Channel = value
			}
		}
	}
	return m, m.Version != ""
}

// Find returns the release with apt version v.
func Find(rels []Release, v string) (Release, bool) {
	for _, r := range rels {
		if r.Version == v {
			return r, true
		}
	}
	return Release{}, false
}

// ValidVersion reports whether v is a stable apt version this server
// installs: three dot-separated numbers without leading zeros, at most 32
// characters ("2.0.28"). The helper applies the same rule.
func ValidVersion(v string) bool {
	if len(v) > 32 {
		return false
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" || len(p) > 1 && p[0] == '0' {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
	}
	return true
}

// compareVersions orders two versions that pass ValidVersion numerically.
func compareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range as {
		// Without leading zeros, a longer number is a bigger one.
		if c := cmp.Compare(len(as[i]), len(bs[i])); c != 0 {
			return c
		}
		if c := strings.Compare(as[i], bs[i]); c != 0 {
			return c
		}
	}
	return 0
}

// rawRelease is the part of a GitHub release this package reads.
type rawRelease struct {
	TagName     string `json:"tag_name"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"published_at"`
	Body        string `json:"body"`
}

// stableReleases keeps the stable releases with a matching manifest,
// newest first by version.
func stableReleases(raws []rawRelease) []Release {
	rels := make([]Release, 0, len(raws))
	seen := make(map[string]bool)
	for _, r := range raws {
		if r.Draft || r.Prerelease {
			continue
		}
		v, ok := strings.CutPrefix(r.TagName, "v")
		if !ok || !ValidVersion(v) || seen[v] {
			continue
		}
		m, ok := ParseManifest(r.Body)
		if !ok || m.Version != v || m.Node == "" {
			continue
		}
		seen[v] = true
		var published time.Time
		if t, err := time.Parse(time.RFC3339, r.PublishedAt); err == nil {
			published = t
		}
		rels = append(rels, Release{
			Version:    v,
			Published:  published,
			Node:       m.Node,
			Homebridge: m.Homebridge,
			UI:         m.UI,
		})
	}
	slices.SortStableFunc(rels, func(a, b Release) int { return compareVersions(b.Version, a.Version) })
	return rels
}

// cleanCell trims spaces, "**" emphasis and backticks from a value.
func cleanCell(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSpace(strings.Trim(s, "*"))
	return strings.TrimSpace(strings.Trim(s, "`"))
}

// trimV drops a leading "v" or "V".
func trimV(s string) string {
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		return s[1:]
	}
	return s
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

// errRateLimited is wrapped by the error for a GitHub rate limit refusal.
var errRateLimited = errors.New("GitHub rate limit reached")

// get fetches url from the GitHub API and returns its body, at most
// maxBody bytes. No credentials are sent.
func (c *Client) get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "homebridge-mcp")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		if err := c.rateLimitError(resp); err != nil {
			return nil, err
		}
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

// rateLimitError returns the error for a 403 or 429 that GitHub sent
// because of its rate limit (X-RateLimit-Remaining 0, or a Retry-After),
// or nil for any other refusal. The reset time is X-RateLimit-Reset (Unix
// seconds), else now plus Retry-After seconds.
func (c *Client) rateLimitError(resp *http.Response) error {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return nil
	}
	remaining := resp.Header.Get("X-RateLimit-Remaining")
	retryAfter := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if remaining != "0" && retryAfter == "" {
		return nil
	}
	if reset, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")), 10, 64); err == nil && reset > 0 {
		return fmt.Errorf("%w (status %d); it resets at %s", errRateLimited, resp.StatusCode, time.Unix(reset, 0).UTC().Format(time.RFC3339))
	}
	if secs, err := strconv.ParseInt(retryAfter, 10, 64); err == nil && secs >= 0 {
		at := c.now().Add(time.Duration(secs) * time.Second)
		return fmt.Errorf("%w (status %d); it resets at %s", errRateLimited, resp.StatusCode, at.UTC().Format(time.RFC3339))
	}
	return fmt.Errorf("%w (status %d); try again later", errRateLimited, resp.StatusCode)
}
