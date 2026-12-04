package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/npm"
	"github.com/swiftj/homebridge-mcp/internal/semver"
)

// Upgrade preflight and plugin trust signals (docs/services.md, Upgrade
// preflight and rollback; Plugin trust signals).

// NPMSource is what the preflight and trust signals read from npm and
// GitHub. *npm.Client implements it; tests use a fake.
type NPMSource interface {
	Packument(ctx context.Context, name string) (*npm.Packument, error)
	WeeklyDownloads(ctx context.Context, name string) (int64, error)
	Advisories(ctx context.Context, name, version string) ([]npm.Advisory, error)
	OpenIssues(ctx context.Context, repoURL string) (int, bool, error)
	Changelog(ctx context.Context, repoURL string) (string, bool, error)
}

var _ NPMSource = (*npm.Client)(nil)

// PluginFallback installs and removes plugins on the host when the
// Homebridge UI is unreachable. *hostnpm.Fallback implements it.
type PluginFallback interface {
	Install(ctx context.Context, name, version string, out io.Writer) error
	Uninstall(ctx context.Context, name string, out io.Writer) error
}

// Plugin actions.
const (
	actionInstall   = "install"
	actionUpdate    = "update"
	actionUninstall = "uninstall"
)

// Verdicts and check statuses.
const (
	verdictOK    = "ok"
	verdictWarn  = "warn"
	verdictBlock = "block"
	checkSkipped = "skipped"
)

// Free space limits on the storage path.
const (
	pluginDiskBlock = 200 << 20
	pluginDiskWarn  = 1 << 30
)

// reservedPackages are not plugins: the Homebridge UI manages them, and
// changing them through the plugin tools could cut the operation off.
var reservedPackages = []string{"homebridge", "homebridge-config-ui-x"}

type preflightCheck struct {
	Check  string `json:"check"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// preflightResult is the preflight of one plugin change.
type preflightResult struct {
	Verdict string           `json:"verdict"`
	Action  string           `json:"action"`
	Name    string           `json:"name"`
	From    *string          `json:"from"`
	To      *string          `json:"to"`
	Checks  []preflightCheck `json:"checks"`
	// BreakingChanges is changelog text, wrapped as untrusted data.
	BreakingChanges string         `json:"breakingChanges,omitempty"`
	Advisories      []npm.Advisory `json:"advisories"`
}

var preflightSchema = objectSchema(map[string]any{
	"verdict": map[string]any{"type": "string", "enum": []any{verdictOK, verdictWarn, verdictBlock}},
	"action":  stringSchema,
	"name":    stringSchema,
	"from":    nullableStringSchema,
	"to":      nullableStringSchema,
	"checks": map[string]any{"type": []any{"array", "null"}, "items": objectSchema(map[string]any{
		"check": stringSchema, "status": stringSchema, "detail": stringSchema,
	})},
	"breakingChanges": stringSchema,
	"advisories": map[string]any{"type": []any{"array", "null"}, "items": objectSchema(map[string]any{
		"id": map[string]any{"type": "integer"}, "title": stringSchema, "severity": stringSchema, "url": stringSchema, "vulnerableVersions": stringSchema,
	})},
})

func (p *preflightResult) add(check, status, detail string) {
	p.Checks = append(p.Checks, preflightCheck{Check: check, Status: status, Detail: detail})
}

// settle sets the verdict from the checks: block beats warn beats ok.
func (p *preflightResult) settle() {
	p.Verdict = verdictOK
	for _, c := range p.Checks {
		switch c.Status {
		case verdictBlock:
			p.Verdict = verdictBlock
		case verdictWarn:
			if p.Verdict == verdictOK {
				p.Verdict = verdictWarn
			}
		}
	}
	if p.Advisories == nil {
		p.Advisories = []npm.Advisory{}
	}
}

// reasons lists the checks with the given status, for messages.
func (p *preflightResult) reasons(status string) string {
	var out []string
	for _, c := range p.Checks {
		if c.Status == status {
			out = append(out, c.Check+": "+c.Detail)
		}
	}
	return strings.Join(out, "; ")
}

// checkChangeablePlugin refuses names that are not plugins this server may
// change.
func checkChangeablePlugin(name string) error {
	if err := checkPluginName(name); err != nil {
		return err
	}
	for _, r := range reservedPackages {
		if name == r {
			return fmt.Errorf("%s is not a plugin; it is managed by the Homebridge UI (update_homebridge for Homebridge itself)", name)
		}
	}
	return nil
}

// installedPlugin returns the Homebridge UI's entry for name, nil when not
// installed.
func installedPlugin(ctx context.Context, hb Homebridge, name string) (map[string]any, error) {
	plugins, err := hb.Plugins(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range plugins {
		if pluginNameOf(p) == name {
			return p, nil
		}
	}
	return nil, nil
}

// runningVersions are the Node.js and Homebridge versions running now; ""
// when unknown.
type runningVersions struct {
	node, homebridge string
}

func currentVersions(ctx context.Context, hb Homebridge) runningVersions {
	var rv runningVersions
	if info, err := hb.ServerInformation(ctx); err == nil {
		rv.node, _ = info["nodeVersion"].(string)
	}
	if raw, err := hb.SystemMetric(ctx, metricHomebridgeVersion); err == nil {
		var pkg struct {
			InstalledVersion string `json:"installedVersion"`
		}
		if json.Unmarshal(raw, &pkg) == nil {
			rv.homebridge = pkg.InstalledVersion
		}
	}
	return rv
}

// metricHomebridgeVersion is GET /api/status/homebridge-version.
const metricHomebridgeVersion = hbui.MetricHomebridgeVersion

// preflightPlugin runs the preflight of a plugin change. version is a
// version or dist-tag ("" is latest); it is ignored for uninstall. Errors
// are for changes that cannot be made at all (unknown plugin or version,
// nothing to do); everything else becomes a check.
func preflightPlugin(ctx context.Context, hb Homebridge, src NPMSource, action, name, version string) (preflightResult, error) {
	res := preflightResult{Action: action, Name: name}
	if err := checkChangeablePlugin(name); err != nil {
		return res, err
	}
	installed, err := installedPlugin(ctx, hb, name)
	if err != nil {
		return res, err
	}
	if installed != nil {
		res.From = pluginString(installed, "installedVersion")
	}
	switch {
	case action == actionUpdate && installed == nil:
		return res, fmt.Errorf("%s is not installed; use install_plugin", name)
	case action == actionUninstall && installed == nil:
		return res, fmt.Errorf("%s is not installed", name)
	}

	if action == actionUninstall {
		res.add("config", verdictOK, "the plugin's config blocks and cached accessories stay; remove them afterwards if no longer wanted")
		if bridges := pluginChildBridges(ctx, hb, name); len(bridges) > 0 {
			res.add("childBridges", verdictWarn, fmt.Sprintf("%d child bridge(s) run this plugin; they stop working once it is removed and Homebridge restarts", len(bridges)))
		}
		res.settle()
		return res, nil
	}

	if src == nil {
		return res, errors.New("npm is not available in this server")
	}
	p, err := src.Packument(ctx, name)
	if err != nil {
		if errors.Is(err, npm.ErrNotFound) {
			return res, fmt.Errorf("there is no package %s on npm", name)
		}
		return res, fmt.Errorf("reading %s from npm: %w", name, err)
	}
	if version == "" {
		version = "latest"
	}
	target, err := p.Resolve(version)
	if err != nil {
		return res, err
	}
	to := target.Version
	res.To = &to
	from := deref(res.From)
	if action == actionUpdate && from == to {
		return res, fmt.Errorf("%s is already at %s", name, to)
	}

	if installed != nil && action == actionInstall {
		res.add("installed", verdictWarn, fmt.Sprintf("already installed at %s; this installs %s over it", from, to))
	}
	if fv, err1 := semver.Parse(from); err1 == nil {
		if tv, err2 := semver.Parse(to); err2 == nil {
			switch {
			case semver.Compare(tv, fv) < 0:
				res.add("version", verdictWarn, fmt.Sprintf("a downgrade from %s to %s", from, to))
			case tv.Major != fv.Major:
				res.add("version", verdictWarn, fmt.Sprintf("a major version change from %s to %s, which may include breaking changes", from, to))
			default:
				res.add("version", verdictOK, fmt.Sprintf("%s to %s", from, to))
			}
		}
	} else if from == "" {
		res.add("version", verdictOK, "installs "+to)
	}

	rv := currentVersions(ctx, hb)
	engineCheck(&res, "engines.node", "Node.js", target.Engines["node"], strings.TrimPrefix(rv.node, "v"))
	engineCheck(&res, "engines.homebridge", "Homebridge", target.Engines["homebridge"], rv.homebridge)

	if target.Deprecated != "" {
		res.add("deprecated", verdictWarn, untrusted("npm:"+name, target.Deprecated))
	}
	if target.NativeCode() {
		res.add("nativeCode", verdictOK, "builds native code: npm compiles it on install, and it must be rebuilt after a Node.js major version change")
	}

	if adv, err := src.Advisories(ctx, name, to); err != nil {
		res.add("advisories", verdictWarn, "could not check known vulnerabilities: "+err.Error())
	} else {
		res.Advisories = adv
		worst := ""
		for _, a := range adv {
			if a.Severity == "critical" || a.Severity == "high" {
				worst = verdictBlock
				break
			}
			worst = verdictWarn
		}
		switch worst {
		case "":
			res.add("advisories", verdictOK, "no known vulnerabilities in "+to)
		default:
			res.add("advisories", worst, fmt.Sprintf("%d known vulnerabilit(ies) in %s", len(adv), to))
		}
	}

	if action == actionUpdate && from != "" {
		repo := target.Repository
		if repo == "" {
			repo = p.Repository
		}
		switch text, ok, err := src.Changelog(ctx, repo); {
		case err != nil:
			res.add("breakingChanges", checkSkipped, "could not read the changelog: "+err.Error())
		case !ok:
			res.add("breakingChanges", checkSkipped, "no changelog found on GitHub")
		default:
			if notes := npm.BreakingNotes(text, from, to, 40); notes != "" {
				res.BreakingChanges = untrusted("changelog:"+name, notes)
				res.add("breakingChanges", verdictWarn, "the changelog mentions breaking changes between "+from+" and "+to+" (see breakingChanges)")
			} else {
				res.add("breakingChanges", verdictOK, "the changelog mentions no breaking changes between "+from+" and "+to)
			}
		}
	}

	trustFlags := installed
	if trustFlags == nil {
		trustFlags, _ = hb.LookupPlugin(ctx, name)
	}
	switch {
	case pluginBool(trustFlags, "isUnmaintained"):
		res.add("trust", verdictWarn, "Homebridge lists this plugin as unmaintained")
	case pluginBool(trustFlags, "verifiedPlugin"):
		res.add("trust", verdictOK, "a Homebridge verified plugin")
	default:
		res.add("trust", verdictOK, "not a Homebridge verified plugin; get_plugin_trust has more signals")
	}

	diskCheck(ctx, hb, &res)
	res.settle()
	return res, nil
}

// engineCheck adds a check of an engines range against a running version.
func engineCheck(res *preflightResult, check, what, rng, running string) {
	switch {
	case strings.TrimSpace(rng) == "":
		res.add(check, verdictOK, "no "+what+" requirement declared")
		return
	case running == "":
		res.add(check, checkSkipped, "requires "+what+" "+rng+"; the running version is unknown")
		return
	}
	ok, err := semver.Satisfies(running, rng)
	switch {
	case err != nil:
		res.add(check, verdictWarn, fmt.Sprintf("requires %s %q, which could not be checked: %v", what, rng, err))
	case !ok:
		res.add(check, verdictBlock, fmt.Sprintf("requires %s %s; this host runs %s", what, rng, running))
	default:
		res.add(check, verdictOK, fmt.Sprintf("requires %s %s; this host runs %s", what, rng, running))
	}
}

// diskCheck adds the free space check on the Homebridge storage path.
func diskCheck(ctx context.Context, hb Homebridge, res *preflightResult) {
	info, err := hb.ServerInformation(ctx)
	path, _ := info["homebridgeStoragePath"].(string)
	if err != nil || path == "" {
		res.add("space", checkSkipped, "the storage path is unknown")
		return
	}
	free, err := diskFree(path)
	switch {
	case err != nil:
		res.add("space", checkSkipped, "could not read the free space: "+err.Error())
	case free < pluginDiskBlock:
		res.add("space", verdictBlock, fmt.Sprintf("only %s free on the storage path", byteSize(free)))
	case free < pluginDiskWarn:
		res.add("space", verdictWarn, fmt.Sprintf("only %s free on the storage path", byteSize(free)))
	default:
		res.add("space", verdictOK, byteSize(free)+" free on the storage path")
	}
}

func byteSize(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	default:
		return fmt.Sprintf("%.0f MiB", float64(n)/(1<<20))
	}
}

// pluginChildBridges returns the child bridges running name.
func pluginChildBridges(ctx context.Context, hb Homebridge, name string) []childBridgeSummary {
	bridges, err := hb.ChildBridges(ctx)
	if err != nil {
		return nil
	}
	var out []childBridgeSummary
	for _, b := range summarizeChildBridges(bridges) {
		if deref(b.Plugin) == name {
			out = append(out, b)
		}
	}
	return out
}

// ── Trust signals ───────────────────────────────────────────────────

type trustOutput struct {
	Name             string         `json:"name"`
	Verified         bool           `json:"verified"`
	Unmaintained     bool           `json:"unmaintained"`
	LatestVersion    *string        `json:"latestVersion"`
	Published        *time.Time     `json:"published"`
	ReleasesLastYear int            `json:"releasesLastYear"`
	WeeklyDownloads  *int64         `json:"weeklyDownloads"`
	Deprecated       *string        `json:"deprecated"`
	Repository       *string        `json:"repository"`
	OpenIssues       *int           `json:"openIssues"`
	License          *string        `json:"license"`
	Vulnerabilities  []npm.Advisory `json:"vulnerabilities"`
	NativeCode       bool           `json:"nativeCode"`
	Summary          string         `json:"summary"`
	Notes            []string       `json:"notes,omitempty"`
}

var trustSchema = objectSchema(map[string]any{
	"name": stringSchema, "verified": map[string]any{"type": "boolean"}, "unmaintained": map[string]any{"type": "boolean"},
	"latestVersion": nullableStringSchema, "published": nullableStringSchema,
	"releasesLastYear": map[string]any{"type": "integer"}, "weeklyDownloads": map[string]any{"type": []any{"integer", "null"}},
	"deprecated": nullableStringSchema, "repository": nullableStringSchema, "openIssues": map[string]any{"type": []any{"integer", "null"}},
	"license": nullableStringSchema, "vulnerabilities": preflightSchema["properties"].(map[string]any)["advisories"],
	"nativeCode": map[string]any{"type": "boolean"}, "summary": stringSchema,
	"notes": map[string]any{"type": []any{"array", "null"}, "items": stringSchema},
})

// pluginTrust gathers the trust signals of a plugin. Signals that cannot be
// read are left null with a note; only an unknown package is an error.
func pluginTrust(ctx context.Context, hb Homebridge, src NPMSource, name string, now time.Time) (trustOutput, error) {
	out := trustOutput{Name: name, Vulnerabilities: []npm.Advisory{}}
	if err := checkPluginName(name); err != nil {
		return out, err
	}
	p, err := src.Packument(ctx, name)
	if err != nil {
		if errors.Is(err, npm.ErrNotFound) {
			return out, fmt.Errorf("there is no package %s on npm", name)
		}
		return out, fmt.Errorf("reading %s from npm: %w", name, err)
	}
	flags, _ := installedPlugin(ctx, hb, name)
	if flags == nil {
		flags, _ = hb.LookupPlugin(ctx, name)
	}
	out.Verified = pluginBool(flags, "verifiedPlugin")
	out.Unmaintained = pluginBool(flags, "isUnmaintained")
	out.ReleasesLastYear = p.ReleasesSince(now.AddDate(-1, 0, 0))
	if p.License != "" {
		out.License = &p.License
	}
	if p.Repository != "" {
		out.Repository = &p.Repository
	}
	latest, ok := p.Latest()
	if ok {
		out.LatestVersion = &latest.Version
		if t, ok := p.Time[latest.Version]; ok {
			out.Published = &t
		}
		if latest.Deprecated != "" {
			d := untrusted("npm:"+name, latest.Deprecated)
			out.Deprecated = &d
		}
		out.NativeCode = latest.NativeCode()
		if adv, err := src.Advisories(ctx, name, latest.Version); err != nil {
			out.Notes = append(out.Notes, "vulnerabilities could not be checked: "+err.Error())
		} else {
			out.Vulnerabilities = adv
		}
	}
	if n, err := src.WeeklyDownloads(ctx, name); err != nil {
		out.Notes = append(out.Notes, "downloads could not be read: "+err.Error())
	} else {
		out.WeeklyDownloads = &n
	}
	if out.Repository != nil {
		if n, ok, err := src.OpenIssues(ctx, *out.Repository); err != nil {
			out.Notes = append(out.Notes, "open issues could not be read: "+err.Error())
		} else if ok {
			out.OpenIssues = &n
		}
	}
	out.Summary = trustSummary(out, now)
	return out, nil
}

// trustSummary is one line built from the signals.
func trustSummary(t trustOutput, now time.Time) string {
	var parts []string
	if t.Verified {
		parts = append(parts, "verified")
	} else {
		parts = append(parts, "not verified")
	}
	if t.Unmaintained {
		parts = append(parts, "listed as unmaintained")
	}
	if t.Deprecated != nil {
		parts = append(parts, "deprecated")
	}
	if t.Published != nil {
		days := int(now.Sub(*t.Published).Hours() / 24)
		switch {
		case days > 730:
			parts = append(parts, fmt.Sprintf("last release %d years ago", days/365))
		case days > 365:
			parts = append(parts, "last release over a year ago")
		default:
			parts = append(parts, fmt.Sprintf("last release %d days ago", days))
		}
	}
	parts = append(parts, fmt.Sprintf("%d releases in the last year", t.ReleasesLastYear))
	if t.WeeklyDownloads != nil {
		parts = append(parts, fmt.Sprintf("%d downloads last week", *t.WeeklyDownloads))
	}
	if n := len(t.Vulnerabilities); n > 0 {
		parts = append(parts, fmt.Sprintf("%d known vulnerabilit(ies) in the latest version", n))
	}
	if t.NativeCode {
		parts = append(parts, "builds native code")
	}
	return strings.Join(parts, "; ")
}
