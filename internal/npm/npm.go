// Package npm reads what the plugin preflight and trust signals need from
// public services (docs/services.md, Plugin trust signals): the npm
// registry (package documents, advisories), npm's download counts, and,
// for packages whose repository is on GitHub, the open issue count and the
// changelog. It never sends anything about the user's install other than
// the package name and version asked about. Standard library only.
//
// Every response body is bounded; errors carry no response bodies longer
// than 200 bytes. Requests send a fixed User-Agent ("homebridge-mcp").
package npm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/semver"
)

// Default endpoints.
const (
	DefaultRegistry  = "https://registry.npmjs.org"
	DefaultDownloads = "https://api.npmjs.org"
	DefaultGitHubAPI = "https://api.github.com"
	DefaultGitHubRaw = "https://raw.githubusercontent.com"
)

// Body limits.
const (
	maxPackument = 32 << 20
	maxSmall     = 1 << 20
	// MaxChangelog is the most of a changelog read.
	MaxChangelog = 512 << 10
)

const (
	userAgent    = "homebridge-mcp"
	maxErrorBody = 200
)

// ErrNotFound is returned when the registry has no such package (404).
var ErrNotFound = errors.New("npm: no such package")

// errTooLarge marks a body over its limit.
var errTooLarge = errors.New("response body too large")

// Client talks to the public services. Zero fields mean the defaults; the
// URL fields exist so tests can point them at httptest servers.
type Client struct {
	Registry  string
	Downloads string
	GitHubAPI string
	GitHubRaw string
	// HTTP sends the requests; nil means a client with a 30 second timeout.
	HTTP *http.Client
}

var defaultHTTP = &http.Client{Timeout: 30 * time.Second}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTP
}

func base(s, def string) string {
	if s == "" {
		s = def
	}
	return strings.TrimRight(s, "/")
}

// The npm naming rule, the same pattern as hbui.ValidPluginName (copied so
// this package does not depend on the Homebridge UI client).
var nameRE = regexp.MustCompile(`^(@[a-z0-9-~][a-z0-9-._~]*/)?[a-z0-9-~][a-z0-9-._~]*$`)

func validName(name string) error {
	if len(name) > 214 || !nameRE.MatchString(name) {
		return fmt.Errorf("npm: %q is not a valid package name", name)
	}
	return nil
}

// response is a fetched body with its status.
type response struct {
	status int
	header http.Header
	body   []byte
}

// do sends a request and reads at most limit bytes of the body. With cut
// set, a longer body is cut to limit; otherwise it is an error. Non-2xx
// statuses are returned, not turned into errors, so callers can handle
// 404 and rate limits; the body of those is at most maxErrorBody bytes.
func (c *Client) do(ctx context.Context, method, rawURL string, body []byte, accept string, limit int64, cut bool) (*response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return nil, fmt.Errorf("npm: %s %s: %w", method, rawURL, err)
	}
	req.Header.Set("User-Agent", userAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, fmt.Errorf("npm: %s %s cancelled: %w", method, rawURL, cerr)
		}
		return nil, fmt.Errorf("npm: %s %s: %w", method, rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	r := &response{status: resp.StatusCode, header: resp.Header}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody+1))
		r.body = data
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return r, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("npm: %s %s: reading the response: %w", method, rawURL, err)
	}
	if int64(len(data)) > limit {
		if !cut {
			return nil, fmt.Errorf("npm: %s %s: %w (over %d bytes)", method, rawURL, errTooLarge, limit)
		}
		data = data[:limit]
	}
	r.body = data
	return r, nil
}

// statusError describes a non-2xx answer with at most maxErrorBody bytes
// of its body.
func statusError(method, rawURL string, r *response) error {
	body := r.body
	suffix := ""
	if len(body) > maxErrorBody {
		body = body[:maxErrorBody]
		suffix = "… (truncated)"
	}
	text := strings.TrimSpace(strings.ToValidUTF8(string(body), ""))
	if text == "" {
		return fmt.Errorf("npm: %s %s: status %d", method, rawURL, r.status)
	}
	return fmt.Errorf("npm: %s %s: status %d: %s%s", method, rawURL, r.status, text, suffix)
}

func (c *Client) getJSON(ctx context.Context, rawURL string, limit int64, v any) (*response, error) {
	r, err := c.do(ctx, http.MethodGet, rawURL, nil, "application/json", limit, false)
	if err != nil {
		return nil, err
	}
	if r.status < 200 || r.status > 299 {
		return r, nil
	}
	if err := json.Unmarshal(r.body, v); err != nil {
		return nil, fmt.Errorf("npm: GET %s: decoding the response: %w", rawURL, err)
	}
	return r, nil
}

// Packument is the part of a registry package document used here.
type Packument struct {
	Name     string                 `json:"name"`
	DistTags map[string]string      `json:"dist-tags"`
	Versions map[string]VersionInfo `json:"versions"`
	// Time maps versions (and "created", "modified") to publish times.
	Time       map[string]time.Time `json:"time"`
	License    string               `json:"-"` // from the latest version, else the document
	Repository string               `json:"-"` // normalised URL, "" when unknown
}

// VersionInfo is one published version.
type VersionInfo struct {
	Version string            `json:"version"`
	Engines map[string]string `json:"engines"`
	// Deprecated is the deprecation message, "" when not deprecated.
	Deprecated   string            `json:"-"`
	License      string            `json:"-"`
	Repository   string            `json:"-"` // normalised URL
	Dependencies map[string]string `json:"dependencies"`
	Scripts      map[string]string `json:"scripts"`
	Gypfile      bool              `json:"gypfile"`
}

// rawPackument and rawVersion decode the registry document leniently: old
// packages carry engines as arrays, licenses as lists, time entries that
// are not times ("unpublished"), and so on.
type rawPackument struct {
	Name       string                     `json:"name"`
	DistTags   map[string]json.RawMessage `json:"dist-tags"`
	Versions   map[string]rawVersion      `json:"versions"`
	Time       map[string]json.RawMessage `json:"time"`
	License    json.RawMessage            `json:"license"`
	Licenses   json.RawMessage            `json:"licenses"`
	Repository json.RawMessage            `json:"repository"`
}

type rawVersion struct {
	Version      string          `json:"version"`
	Engines      json.RawMessage `json:"engines"`
	Deprecated   json.RawMessage `json:"deprecated"`
	License      json.RawMessage `json:"license"`
	Licenses     json.RawMessage `json:"licenses"`
	Repository   json.RawMessage `json:"repository"`
	Dependencies json.RawMessage `json:"dependencies"`
	Scripts      json.RawMessage `json:"scripts"`
	Gypfile      json.RawMessage `json:"gypfile"`
}

// stringMap decodes a JSON object keeping only its string values; anything
// else gives nil.
func stringMap(raw json.RawMessage) map[string]string {
	var m map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil || m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		var s string
		if json.Unmarshal(v, &s) == nil {
			out[k] = s
		}
	}
	return out
}

// licenseOf reads "MIT", {"type": "MIT"}, or the old list forms.
func licenseOf(license, licenses json.RawMessage) string {
	var s string
	if json.Unmarshal(license, &s) == nil && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	var obj struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(license, &obj) == nil && strings.TrimSpace(obj.Type) != "" {
		return strings.TrimSpace(obj.Type)
	}
	for _, raw := range []json.RawMessage{license, licenses} {
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) != nil {
			continue
		}
		var types []string
		for _, item := range list {
			if t := licenseOf(item, nil); t != "" {
				types = append(types, t)
			}
		}
		if len(types) > 0 {
			return strings.Join(types, " OR ")
		}
	}
	return ""
}

// repositoryOf reads "url", "github:o/r", "o/r" or {"type", "url"} and
// normalises it.
func repositoryOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var obj struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(raw, &obj) != nil {
			return ""
		}
		s = obj.URL
	}
	return normaliseRepo(s)
}

var shorthandRE = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)

// normaliseRepo turns the repository forms npm accepts into an http(s)
// URL without ".git", credentials, query or fragment; "" when it cannot.
func normaliseRepo(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	hosts := map[string]string{
		"github:":    "https://github.com/",
		"gitlab:":    "https://gitlab.com/",
		"bitbucket:": "https://bitbucket.org/",
		"gist:":      "https://gist.github.com/",
	}
	for prefix, host := range hosts {
		if strings.HasPrefix(s, prefix) {
			s = host + strings.TrimPrefix(s, prefix)
			break
		}
	}
	if shorthandRE.MatchString(s) {
		s = "https://github.com/" + s
	}
	// scp-like: git@github.com:o/r.git
	if !strings.Contains(s, "://") {
		if at := strings.Index(s, "@"); at >= 0 {
			if colon := strings.Index(s[at:], ":"); colon > 0 {
				s = "https://" + s[at+1:at+colon] + "/" + s[at+colon+1:]
			}
		}
	}
	s = strings.TrimPrefix(s, "git+")
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	switch u.Scheme {
	case "git", "ssh", "https":
		u.Scheme = "https"
	case "http":
	default:
		return ""
	}
	u.Host = strings.ToLower(u.Hostname())
	if u.Host == "" {
		return ""
	}
	if u.Host == "www.github.com" {
		u.Host = "github.com"
	}
	if u.Host == "github.com" {
		u.Scheme = "https"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	u.RawFragment = ""
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), ".git")
	u.RawPath = ""
	return u.String()
}

// deprecationOf reads a string message; other true-ish values count as
// "deprecated".
func deprecationOf(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	switch d := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(d)
	case bool:
		if d {
			return "deprecated"
		}
		return ""
	case float64:
		if d != 0 {
			return "deprecated"
		}
		return ""
	default:
		return "deprecated"
	}
}

func (rv rawVersion) info(key string) VersionInfo {
	v := VersionInfo{
		Version:      rv.Version,
		Engines:      stringMap(rv.Engines),
		Deprecated:   deprecationOf(rv.Deprecated),
		License:      licenseOf(rv.License, rv.Licenses),
		Repository:   repositoryOf(rv.Repository),
		Dependencies: stringMap(rv.Dependencies),
		Scripts:      stringMap(rv.Scripts),
	}
	if v.Version == "" {
		v.Version = key
	}
	var b bool
	if json.Unmarshal(rv.Gypfile, &b) == nil {
		v.Gypfile = b
	}
	return v
}

// Packument fetches GET <Registry>/<name> (a scoped name's "/" escaped as
// %2F). The name must pass hbui.ValidPluginName-style npm naming rules
// (checked here with the same pattern: optionally scoped, lower case);
// anything else is an error without a request. License and Repository
// accept both the string and the object forms ({type, url}); repository
// URLs are normalised ("git+https://github.com/o/r.git" and
// "github:o/r" become "https://github.com/o/r"). Deprecated accepts a
// string (true-ish non-strings count as "deprecated").
func (c *Client) Packument(ctx context.Context, name string) (*Packument, error) {
	if err := validName(name); err != nil {
		return nil, err
	}
	u := base(c.Registry, DefaultRegistry) + "/" + strings.Replace(name, "/", "%2F", 1)
	var raw rawPackument
	r, err := c.getJSON(ctx, u, maxPackument, &raw)
	if err != nil {
		return nil, err
	}
	if r.status == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if r.status < 200 || r.status > 299 {
		return nil, statusError(http.MethodGet, u, r)
	}
	p := &Packument{
		Name:     raw.Name,
		DistTags: map[string]string{},
		Versions: make(map[string]VersionInfo, len(raw.Versions)),
		Time:     map[string]time.Time{},
	}
	if p.Name == "" {
		p.Name = name
	}
	for tag, v := range raw.DistTags {
		var s string
		if json.Unmarshal(v, &s) == nil {
			p.DistTags[tag] = s
		}
	}
	for key, rv := range raw.Versions {
		p.Versions[key] = rv.info(key)
	}
	for key, v := range raw.Time {
		var t time.Time
		if json.Unmarshal(v, &t) == nil {
			p.Time[key] = t
		}
	}
	p.License = licenseOf(raw.License, raw.Licenses)
	p.Repository = repositoryOf(raw.Repository)
	if latest, ok := p.Latest(); ok {
		if latest.License != "" {
			p.License = latest.License
		}
		if latest.Repository != "" {
			p.Repository = latest.Repository
		}
	}
	return p, nil
}

// Latest returns the version the "latest" dist-tag names, and its info.
func (p *Packument) Latest() (VersionInfo, bool) {
	tag, ok := p.DistTags["latest"]
	if !ok {
		return VersionInfo{}, false
	}
	v, ok := p.Versions[tag]
	return v, ok
}

// Resolve turns a version or dist-tag ("latest", "beta", "1.2.3") into a
// published version. An unknown one is an error naming the dist-tags.
func (p *Packument) Resolve(versionOrTag string) (VersionInfo, error) {
	s := strings.TrimSpace(versionOrTag)
	if v, ok := p.Versions[s]; ok {
		return v, nil
	}
	if sv, err := semver.Parse(s); err == nil {
		if v, ok := p.Versions[sv.String()]; ok {
			return v, nil
		}
	}
	if tag, ok := p.DistTags[s]; ok {
		if v, ok := p.Versions[tag]; ok {
			return v, nil
		}
		return VersionInfo{}, fmt.Errorf("npm: %s: dist-tag %q names %s, which is not published", p.Name, s, tag)
	}
	tags := make([]string, 0, len(p.DistTags))
	for t, v := range p.DistTags {
		tags = append(tags, t+" ("+v+")")
	}
	sort.Strings(tags)
	list := "none"
	if len(tags) > 0 {
		list = strings.Join(tags, ", ")
	}
	return VersionInfo{}, fmt.Errorf("npm: %s has no version or dist-tag %q (dist-tags: %s)", p.Name, s, list)
}

// ReleasesSince counts published versions (prereleases included) with a
// publish time at or after t.
func (p *Packument) ReleasesSince(t time.Time) int {
	n := 0
	for key, at := range p.Time {
		if key == "created" || key == "modified" {
			continue
		}
		if _, err := semver.Parse(key); err != nil {
			continue
		}
		if !at.Before(t) {
			n++
		}
	}
	return n
}

var nativeDeps = []string{
	"node-gyp", "nan", "node-addon-api", "node-gyp-build", "prebuild-install",
	"@mapbox/node-pre-gyp", "node-pre-gyp", "bindings",
}

// NativeCode reports whether a version builds native code: gypfile set; a
// dependency on node-gyp, nan, node-addon-api, node-gyp-build,
// prebuild-install, @mapbox/node-pre-gyp, node-pre-gyp or bindings; or an
// install, preinstall or postinstall script mentioning node-gyp, prebuild
// or node-pre-gyp. It looks at the package itself only, not its
// dependencies' dependencies.
func (v VersionInfo) NativeCode() bool {
	if v.Gypfile {
		return true
	}
	for _, d := range nativeDeps {
		if _, ok := v.Dependencies[d]; ok {
			return true
		}
	}
	for _, s := range []string{"install", "preinstall", "postinstall"} {
		script := strings.ToLower(v.Scripts[s])
		for _, word := range []string{"node-gyp", "prebuild", "node-pre-gyp"} {
			if strings.Contains(script, word) {
				return true
			}
		}
	}
	return false
}

// WeeklyDownloads fetches <Downloads>/downloads/point/last-week/<name>.
func (c *Client) WeeklyDownloads(ctx context.Context, name string) (int64, error) {
	if err := validName(name); err != nil {
		return 0, err
	}
	u := base(c.Downloads, DefaultDownloads) + "/downloads/point/last-week/" + name
	var out struct {
		Downloads *int64 `json:"downloads"`
	}
	r, err := c.getJSON(ctx, u, maxSmall, &out)
	if err != nil {
		return 0, err
	}
	if r.status == http.StatusNotFound {
		return 0, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if r.status < 200 || r.status > 299 {
		return 0, statusError(http.MethodGet, u, r)
	}
	if out.Downloads == nil {
		return 0, fmt.Errorf("npm: GET %s: no download count in the response", u)
	}
	return *out.Downloads, nil
}

// Advisory is one known vulnerability affecting a version.
type Advisory struct {
	ID                 int64  `json:"id"`
	Title              string `json:"title"`
	Severity           string `json:"severity"` // low, moderate, high, critical
	URL                string `json:"url"`
	VulnerableVersions string `json:"vulnerableVersions"`
}

func severityRank(s string) int {
	switch strings.ToLower(s) {
	case "critical":
		return 0
	case "high":
		return 1
	case "moderate":
		return 2
	case "low":
		return 3
	}
	return 4
}

// Advisories posts {"<name>": ["<version>"]} to
// <Registry>/-/npm/v1/security/advisories/bulk and returns the advisories
// for that package (the endpoint answers {"<name>": [{id, title,
// severity, url, vulnerable_versions, ...}]}), ordered by severity
// (critical first), then id. Only advisories whose vulnerable_versions
// range contains version are returned (the endpoint already filters; this
// is checked again with package semver when the range parses).
func (c *Client) Advisories(ctx context.Context, name, version string) ([]Advisory, error) {
	if err := validName(name); err != nil {
		return nil, err
	}
	v, err := semver.Parse(version)
	if err != nil {
		return nil, fmt.Errorf("npm: %w", err)
	}
	reqBody, err := json.Marshal(map[string][]string{name: {v.String()}})
	if err != nil {
		return nil, err
	}
	u := base(c.Registry, DefaultRegistry) + "/-/npm/v1/security/advisories/bulk"
	r, err := c.do(ctx, http.MethodPost, u, reqBody, "application/json", maxSmall, false)
	if err != nil {
		return nil, err
	}
	if r.status < 200 || r.status > 299 {
		return nil, statusError(http.MethodPost, u, r)
	}
	var raw map[string][]struct {
		ID                 int64  `json:"id"`
		Title              string `json:"title"`
		Severity           string `json:"severity"`
		URL                string `json:"url"`
		VulnerableVersions string `json:"vulnerable_versions"`
	}
	if err := json.Unmarshal(r.body, &raw); err != nil {
		return nil, fmt.Errorf("npm: POST %s: decoding the response: %w", u, err)
	}
	out := []Advisory{}
	for _, a := range raw[name] {
		if rng, err := semver.ParseRange(a.VulnerableVersions); err == nil && !rng.Contains(v) {
			continue
		}
		out = append(out, Advisory{
			ID:                 a.ID,
			Title:              a.Title,
			Severity:           a.Severity,
			URL:                a.URL,
			VulnerableVersions: a.VulnerableVersions,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := severityRank(out[i].Severity), severityRank(out[j].Severity)
		if ri != rj {
			return ri < rj
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

var repoPartRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// GitHubRepo extracts owner and repo from a normalised repository URL of
// the form https://github.com/<owner>/<repo>[/...]; ok is false otherwise
// or when owner or repo contain anything but [A-Za-z0-9._-].
func GitHubRepo(repoURL string) (owner, repo string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(repoURL))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil {
		return "", "", false
	}
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	if len(parts) < 2 {
		return "", "", false
	}
	owner, repo = parts[0], strings.TrimSuffix(parts[1], ".git")
	for _, p := range []string{owner, repo} {
		if !repoPartRE.MatchString(p) || p == "." || p == ".." {
			return "", "", false
		}
	}
	return owner, repo, true
}

// OpenIssues fetches <GitHubAPI>/repos/<owner>/<repo> and returns
// open_issues_count (which counts pull requests too, as GitHub does).
// ok is false when the repository is not on GitHub. Rate limiting (403 or
// 429) is an error saying so.
func (c *Client) OpenIssues(ctx context.Context, repoURL string) (n int, ok bool, err error) {
	owner, repo, ok := GitHubRepo(repoURL)
	if !ok {
		return 0, false, nil
	}
	u := base(c.GitHubAPI, DefaultGitHubAPI) + "/repos/" + owner + "/" + repo
	var out struct {
		OpenIssues *int `json:"open_issues_count"`
	}
	r, err := c.getJSON(ctx, u, maxSmall, &out)
	if err != nil {
		return 0, false, err
	}
	switch {
	case r.status == http.StatusForbidden || r.status == http.StatusTooManyRequests:
		return 0, false, rateLimited(u, r)
	case r.status == http.StatusNotFound:
		// The repository the package names does not exist (any more).
		return 0, false, nil
	case r.status < 200 || r.status > 299:
		return 0, false, statusError(http.MethodGet, u, r)
	}
	if out.OpenIssues == nil {
		return 0, false, fmt.Errorf("npm: GET %s: no open_issues_count in the response", u)
	}
	return *out.OpenIssues, true, nil
}

func rateLimited(rawURL string, r *response) error {
	msg := fmt.Sprintf("npm: GET %s: GitHub rate limit reached (status %d)", rawURL, r.status)
	if reset := r.header.Get("X-RateLimit-Reset"); reset != "" {
		var secs int64
		if _, err := fmt.Sscan(reset, &secs); err == nil && secs > 0 {
			msg += "; resets at " + time.Unix(secs, 0).UTC().Format(time.RFC3339)
		}
	} else if after := r.header.Get("Retry-After"); after != "" {
		msg += "; retry after " + after + " seconds"
	}
	return errors.New(msg)
}

var changelogFiles = []string{"CHANGELOG.md", "changelog.md", "CHANGES.md"}

// Changelog fetches the repository's changelog from
// <GitHubRaw>/<owner>/<repo>/HEAD/<file>, trying CHANGELOG.md, then
// changelog.md, then CHANGES.md, and returns the first found, cut to
// MaxChangelog bytes. ok is false when the repository is not on GitHub or
// has none of those files.
func (c *Client) Changelog(ctx context.Context, repoURL string) (text string, ok bool, err error) {
	owner, repo, ok := GitHubRepo(repoURL)
	if !ok {
		return "", false, nil
	}
	for _, file := range changelogFiles {
		u := base(c.GitHubRaw, DefaultGitHubRaw) + "/" + owner + "/" + repo + "/HEAD/" + file
		r, err := c.do(ctx, http.MethodGet, u, nil, "text/plain, text/markdown, */*", MaxChangelog, true)
		if err != nil {
			return "", false, err
		}
		switch {
		case r.status == http.StatusNotFound:
			continue
		case r.status == http.StatusForbidden || r.status == http.StatusTooManyRequests:
			return "", false, rateLimited(u, r)
		case r.status < 200 || r.status > 299:
			return "", false, statusError(http.MethodGet, u, r)
		}
		return strings.ToValidUTF8(string(r.body), ""), true, nil
	}
	return "", false, nil
}

// headingVersionRE finds a version in a changelog heading.
var headingVersionRE = regexp.MustCompile(`(?:^|[^0-9A-Za-z.])v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?)`)

func isBreaking(line string) bool {
	return strings.Contains(strings.ToLower(line), "breaking") || strings.Contains(line, "⚠")
}

// heading returns the level of a Markdown ATX heading, 0 when line is not
// one.
func heading(line string) int {
	t := strings.TrimLeft(line, " ")
	if len(line)-len(t) > 3 {
		return 0
	}
	n := 0
	for n < len(t) && t[n] == '#' {
		n++
	}
	if n == 0 || n > 6 || (n < len(t) && t[n] != ' ' && t[n] != '\t') {
		return 0
	}
	return n
}

// BreakingNotes returns the changelog sections for versions above from and
// at most to (sections start at Markdown headings that contain a version,
// such as "## 2.0.0", "## [2.0.0] - 2026-01-02", "### v2.0.0"), keeping
// only the lines that mention a breaking change ("breaking", "BREAKING
// CHANGE", "⚠") with the heading of their section, at most maxLines
// lines. Versions in headings that do not parse are skipped. Empty when
// there is nothing.
//
// Lines under a sub-heading that itself mentions a breaking change (such
// as "### ⚠ BREAKING CHANGES") count as mentioning one, so the list such a
// heading introduces is kept. maxLines <= 0 means no limit.
func BreakingNotes(changelog, from, to string, maxLines int) string {
	lo, err := semver.Parse(from)
	if err != nil {
		return ""
	}
	hi, err := semver.Parse(to)
	if err != nil {
		return ""
	}
	var out []string
	full := func() bool { return maxLines > 0 && len(out) >= maxLines }
	inRange := false       // the current section is wanted
	sectionHeading := ""   // its heading, until a line from it is kept
	sectionLevel := 0      // its heading level
	breakingBlock := false // under a breaking sub-heading
	for _, line := range strings.Split(strings.ReplaceAll(changelog, "\r\n", "\n"), "\n") {
		if level := heading(line); level > 0 {
			if m := headingVersionRE.FindStringSubmatch(line); m != nil {
				v, err := semver.Parse(m[1])
				inRange = err == nil && semver.Compare(v, lo) > 0 && semver.Compare(v, hi) <= 0
				sectionHeading = strings.TrimSpace(line)
				sectionLevel = level
				breakingBlock = false
				continue
			}
			if level <= sectionLevel {
				// A heading without a version at the level of a version
				// heading ("## Unreleased") ends the section.
				inRange = false
				sectionLevel = level
				breakingBlock = false
				continue
			}
			breakingBlock = isBreaking(line)
		}
		if !inRange || strings.TrimSpace(line) == "" {
			continue
		}
		if !breakingBlock && !isBreaking(line) {
			continue
		}
		if sectionHeading != "" {
			if maxLines > 0 && len(out)+2 > maxLines {
				break
			}
			out = append(out, sectionHeading)
			sectionHeading = ""
		}
		if full() {
			break
		}
		out = append(out, strings.TrimRight(line, " \t"))
	}
	return strings.Join(out, "\n")
}
