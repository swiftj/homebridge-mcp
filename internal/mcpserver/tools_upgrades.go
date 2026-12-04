package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/aptpkg"
	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/jobs"
	"github.com/swiftj/homebridge-mcp/internal/nodedist"
)

// Homebridge and Node.js tools: get_node_status, update_homebridge,
// upgrade_node and rebuild_plugins, and the homebridge and node targets of
// check_upgrade.

// checkHostUpgrade is check_upgrade for target homebridge or node.
func (r *registry) checkHostUpgrade(ctx context.Context, hb Homebridge, target, version string) (checkUpgradeOutput, error) {
	inst, err := r.detectInstall(ctx, hb)
	if err != nil {
		return checkUpgradeOutput{}, err
	}
	t, shown, err := r.resolveUpgrade(ctx, inst, target, version)
	if err != nil {
		return checkUpgradeOutput{}, withAptReleases(err, shown)
	}
	pf := r.preflightUpgrade(ctx, hb, inst, target, t)
	pf.AptReleases = shown
	adv := any(pf.Advisories)
	if pf.Advisories == nil {
		adv = []any{}
	}
	return checkUpgradeOutput{Verdict: pf.Verdict, Checks: pf.Checks, IncompatiblePlugins: pf.IncompatiblePlugins,
		BreakingChanges: pf.BreakingChanges, Advisories: adv, Upgrade: &pf}, nil
}

// resolveUpgrade resolves the target of a homebridge or node change.
func (r *registry) resolveUpgrade(ctx context.Context, inst installInfo, target, version string) (upgradeTarget, []aptpkg.Release, error) {
	version = strings.TrimSpace(version)
	if target == "node" {
		return r.resolveNodeTarget(ctx, inst, version)
	}
	t, err := r.resolveHomebridgeTarget(ctx, inst, version)
	return t, nil, err
}

// withAptReleases adds what each recent apt package brings to an error
// about choosing one.
func withAptReleases(err error, rels []aptpkg.Release) error {
	if len(rels) == 0 {
		return err
	}
	parts := make([]string, 0, len(rels))
	for _, rel := range rels {
		parts = append(parts, fmt.Sprintf("%s (Node.js %s, Homebridge %s)", rel.Version, rel.Node, rel.Homebridge))
	}
	return fmt.Errorf("%w. Recent homebridge apt packages: %s", err, strings.Join(parts, "; "))
}

// ── get_node_status ─────────────────────────────────────────────────

type nodeLineInfo struct {
	Major       int    `json:"major"`
	Codename    string `json:"codename,omitempty"`
	Status      string `json:"status"`
	LTSStart    string `json:"ltsStart,omitempty"`
	Maintenance string `json:"maintenanceStart,omitempty"`
	EndOfLife   string `json:"endOfLife,omitempty"`
}

type aptStatus struct {
	Installed        string `json:"installed,omitempty"`
	Newest           string `json:"newest,omitempty"`
	NewestNode       string `json:"newestNode,omitempty"`
	NewestHomebridge string `json:"newestHomebridge,omitempty"`
	NewestUI         string `json:"newestUI,omitempty"`
	UpdateAvailable  bool   `json:"updateAvailable"`
	Note             string `json:"note,omitempty"`
}

type nodeStatusOutput struct {
	Install          installInfo   `json:"install"`
	Current          string        `json:"current"`
	Line             *nodeLineInfo `json:"line,omitempty"`
	LatestInMajor    string        `json:"latestInMajor,omitempty"`
	UpdateInMajor    bool          `json:"updateInMajor"`
	LatestLTS        string        `json:"latestLTS,omitempty"`
	LatestLTSLine    *nodeLineInfo `json:"latestLTSLine,omitempty"`
	NpmVersion       string        `json:"npmVersion,omitempty"`
	Architecture     string        `json:"architecture,omitempty"`
	Apt              *aptStatus    `json:"apt,omitempty"`
	Notes            []string      `json:"notes"`
	RecommendedLabel string        `json:"recommendation"`
}

var nodeLineSchema = objectSchema(map[string]any{
	"major":            map[string]any{"type": "integer"},
	"codename":         stringSchema,
	"status":           described(stringSchema, "current, active-lts, maintenance-lts, end-of-life, or unknown."),
	"ltsStart":         stringSchema,
	"maintenanceStart": stringSchema,
	"endOfLife":        stringSchema,
})

var nodeStatusSchema = objectSchema(map[string]any{
	"install":       installInfoSchema,
	"current":       stringSchema,
	"line":          nodeLineSchema,
	"latestInMajor": stringSchema,
	"updateInMajor": map[string]any{"type": "boolean"},
	"latestLTS":     stringSchema,
	"latestLTSLine": nodeLineSchema,
	"npmVersion":    stringSchema,
	"architecture":  stringSchema,
	"apt": objectSchema(map[string]any{
		"installed": stringSchema, "newest": stringSchema, "newestNode": stringSchema, "newestHomebridge": stringSchema,
		"newestUI": stringSchema, "updateAvailable": map[string]any{"type": "boolean"}, "note": stringSchema,
	}),
	"notes":          map[string]any{"type": []any{"array", "null"}, "items": stringSchema},
	"recommendation": stringSchema,
})

func lineInfo(l nodedist.Line, now time.Time) *nodeLineInfo {
	date := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Format(time.DateOnly)
	}
	out := &nodeLineInfo{Major: l.Major, Codename: l.Codename, LTSStart: date(l.LTS), Maintenance: date(l.Maintenance), EndOfLife: date(l.End)}
	switch {
	case !l.End.IsZero() && !now.Before(l.End):
		out.Status = "end-of-life"
	case !l.Maintenance.IsZero() && !now.Before(l.Maintenance):
		out.Status = "maintenance-lts"
	case !l.LTS.IsZero() && !now.Before(l.LTS):
		out.Status = "active-lts"
	case !l.Start.IsZero() && !now.Before(l.Start):
		out.Status = "current"
	default:
		out.Status = "unknown"
	}
	return out
}

func (r *registry) nodeStatus(ctx context.Context, hb Homebridge) (nodeStatusOutput, error) {
	inst, err := r.detectInstall(ctx, hb)
	if err != nil {
		return nodeStatusOutput{}, err
	}
	out := nodeStatusOutput{Install: inst, Current: inst.NodeVersion, Notes: []string{}}
	if nj, err := hb.NodeJS(ctx); err == nil {
		out.NpmVersion, out.Architecture = nj.NpmVersion, nj.Architecture
	}
	now := r.now()
	major := nodedist.Major(inst.NodeVersion)
	if rels, err := r.opts.Node.Releases(ctx); err != nil {
		out.Notes = append(out.Notes, "Node.js releases could not be read: "+err.Error())
	} else {
		if rel, ok := nodedist.LatestInMajor(rels, major); ok {
			out.LatestInMajor = strings.TrimPrefix(rel.Version, "v")
			out.UpdateInMajor = aptOlder(inst.NodeVersion, out.LatestInMajor)
		}
		if rel, ok := nodedist.LatestLTS(rels); ok {
			out.LatestLTS = strings.TrimPrefix(rel.Version, "v")
		}
	}
	if lines, err := r.opts.Node.Schedule(ctx); err != nil {
		out.Notes = append(out.Notes, "the Node.js release schedule could not be read: "+err.Error())
	} else {
		if l, ok := lines[major]; ok {
			out.Line = lineInfo(l, now)
		}
		if l, ok := lines[nodedist.Major(out.LatestLTS)]; ok && out.LatestLTS != "" {
			out.LatestLTSLine = lineInfo(l, now)
		}
	}
	if inst.Kind == installApt {
		a := &aptStatus{Installed: inst.AptVersion}
		if r.opts.Apt == nil {
			a.Note = "the apt release data is not available"
		} else if rels, err := r.opts.Apt.Releases(ctx); err != nil {
			a.Note = "the apt package releases could not be read: " + err.Error()
		} else if len(rels) > 0 {
			a.Newest, a.NewestNode, a.NewestHomebridge, a.NewestUI = rels[0].Version, rels[0].Node, rels[0].Homebridge, rels[0].UI
			a.UpdateAvailable = inst.AptVersion != "" && aptOlder(inst.AptVersion, a.Newest)
		}
		if a.Installed == "" {
			a.Note = strings.TrimPrefix(a.Note+"; the installed package version could not be read", "; ")
		}
		out.Apt = a
		out.Notes = append(out.Notes, "On the apt install Node.js comes with the homebridge package: upgrade_node picks the package that brings the wanted Node.js.")
	}
	out.RecommendedLabel = nodeRecommendation(out)
	return out, nil
}

func nodeRecommendation(s nodeStatusOutput) string {
	switch {
	case s.Install.NodeMethod == "" && s.Install.NodeReason != "":
		return "Node.js cannot be changed by this server here: " + s.Install.NodeReason
	case s.Line != nil && s.Line.Status == "end-of-life":
		if s.LatestLTS != "" {
			return fmt.Sprintf("Node.js %d is past end of life; move to %s (upgrade_node with version lts, after check_upgrade).", s.Line.Major, s.LatestLTS)
		}
		return fmt.Sprintf("Node.js %d is past end of life; move to the current LTS line.", s.Line.Major)
	case s.UpdateInMajor:
		return fmt.Sprintf("Node.js %s is available in the running line (upgrade_node with version %d).", s.LatestInMajor, nodedist.Major(s.LatestInMajor))
	case s.Line != nil && s.Line.Status == "current":
		return "The running Node.js line is not LTS; prefer an LTS line for Homebridge."
	}
	return "Node.js is up to date in its line."
}

// ── update_homebridge, upgrade_node ─────────────────────────────────

type hostChangeInput struct {
	Version      string `json:"version,omitempty"`
	Wait         *bool  `json:"wait,omitempty"`
	DryRun       bool   `json:"dryRun,omitempty"`
	Force        bool   `json:"force,omitempty"`
	AutoRollback *bool  `json:"autoRollback,omitempty"`
}

func hostChangeInputSchema(versionDesc string) map[string]any {
	return objectSchema(map[string]any{
		"version":      described(stringSchema, versionDesc),
		"wait":         described(map[string]any{"type": "boolean"}, "Wait for the job, up to 120 seconds (default true). The job goes on either way."),
		"dryRun":       described(map[string]any{"type": "boolean"}, "Return the preflight only; nothing changes."),
		"force":        described(map[string]any{"type": "boolean"}, "Go ahead despite a block verdict; recorded in the change history."),
		"autoRollback": described(map[string]any{"type": "boolean"}, "Put the previous versions back when the health check after the change fails (default true)."),
	})
}

func registerUpgradeTools(r *registry, hb Homebridge) {
	if r.opts.Node != nil {
		addTool(r, toolSpec{
			Name:  "get_node_status",
			Title: "Get Node.js status",
			Description: "The Node.js Homebridge runs on and its support status: how Homebridge is installed (apt package, hb-service, Docker, Synology or other) and " +
				"how Homebridge and Node.js can be changed here, the running version and its release line (LTS, maintenance and end-of-life dates), " +
				"the newest release in that line, the newest LTS, and on the apt install the installed and newest homebridge package and what it brings. " +
				"Reads nodejs.org and, on the apt install, the homebridge apt package releases on GitHub.",
			Hints:  readRegistry,
			Output: nodeStatusSchema,
		}, handle("reading Node.js status", func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, nodeStatusOutput, error) {
			out, err := r.nodeStatus(ctx, hb)
			if err != nil {
				return nil, nodeStatusOutput{}, err
			}
			res, err := untrustedJSON("nodejs", out)
			return res, out, err
		}))
	}
	if r.opts.Jobs == nil {
		return
	}
	const common = " Runs as a job. An instance backup is taken first (and on the apt install a snapshot of /opt/homebridge). " +
		"A preflight runs first (versions, every installed plugin's engines against the target versions, Homebridge's engines, breaking changes, known vulnerabilities, " +
		"Node.js support dates, native modules, disk space); dryRun returns it alone, and a block verdict is refused unless force. check_upgrade shows the same preflight. " +
		"The user is asked to confirm. Homebridge restarts (the Homebridge UI too, on the apt install), then health is watched: Homebridge up and running the target versions, " +
		"no child-bridge crash loop. When that fails and autoRollback is on (default), the previous versions are put back and the job ends rolled_back. " +
		"With wait (default true) the call waits up to 120 s; follow a longer job with get_job. Only one software change runs at a time. " +
		"Recorded in the change history; it cannot be undone from there."
	if r.opts.NPM != nil || r.opts.Apt != nil {
		addTool(r, toolSpec{
			Name:  "update_homebridge",
			Title: "Update Homebridge",
			Description: "Update (or move back) Homebridge. On the apt install this installs a homebridge apt package version, which brings its own Homebridge, " +
				"Homebridge UI and Node.js (version is the package version; default the newest); elsewhere the Homebridge UI updates Homebridge from npm " +
				"(version is a Homebridge version or dist-tag; default latest)." + common,
			Hints:  writes(writeEffect{Destructive: true, OpenWorld: true}),
			Scope:  auth.ScopeAdmin,
			Input:  hostChangeInputSchema("On the apt install a homebridge package version (default the newest); else a Homebridge version or dist-tag (default latest)."),
			Output: jobResultSchema,
		}, handle("updating Homebridge", func(ctx context.Context, req *mcp.CallToolRequest, in hostChangeInput) (*mcp.CallToolResult, jobResult, error) {
			return r.changeHost(ctx, req, hb, "homebridge", in)
		}))
	}
	if r.opts.Node != nil && r.opts.Host != nil {
		addTool(r, toolSpec{
			Name:  "upgrade_node",
			Title: "Upgrade Node.js",
			Description: "Change the Node.js Homebridge runs on. version is lts (default), a major line such as 24, a minor such as 24.3, or an exact version. " +
				"On the apt install Node.js comes with the homebridge package, so this installs the newest package that brings the wanted Node.js " +
				"(Homebridge and the Homebridge UI change with it; the preflight shows what each package brings). " +
				"Elsewhere hb-service update-node installs it (22.12.0 or later only) and rebuilds native modules; Docker and Synology cannot be changed here. " +
				"Plugins with native code are rebuilt when the major version changes. Node.js changes are the riskiest change: read get_node_status and check_upgrade first." + common,
			Hints:  writes(writeEffect{Destructive: true, OpenWorld: true}),
			Scope:  auth.ScopeAdmin,
			Input:  hostChangeInputSchema("lts (default), a major such as 24, a minor such as 24.3, or an exact version."),
			Output: jobResultSchema,
		}, handle("upgrading Node.js", func(ctx context.Context, req *mcp.CallToolRequest, in hostChangeInput) (*mcp.CallToolResult, jobResult, error) {
			return r.changeHost(ctx, req, hb, "node", in)
		}))
	}
	if r.opts.Host != nil {
		addTool(r, toolSpec{
			Name:  "rebuild_plugins",
			Title: "Rebuild plugins",
			Description: "Rebuild the native modules of plugins for the running Node.js (npm rebuild), then restart Homebridge and wait for it to come up. " +
				"Use it when a plugin fails with a NODE_MODULE_VERSION error after a Node.js change. Input name (one plugin, apt install only; default every plugin), wait (default true). " +
				"Runs as a job (get_job); the user is asked to confirm. Recorded in the change history.",
			Hints: writes(writeEffect{Destructive: true}),
			Scope: auth.ScopeAdmin,
			Input: objectSchema(map[string]any{
				"name": described(stringSchema, "One plugin's npm package name; default every plugin."),
				"wait": map[string]any{"type": "boolean"},
			}),
			Output: jobResultSchema,
		}, handle("rebuilding plugins", func(ctx context.Context, req *mcp.CallToolRequest, in struct {
			Name string `json:"name,omitempty"`
			Wait *bool  `json:"wait,omitempty"`
		}) (*mcp.CallToolResult, jobResult, error) {
			name := strings.TrimSpace(in.Name)
			if name != "" && !hbui.ValidPluginName(name) {
				return nil, jobResult{}, fmt.Errorf("%q is not a valid plugin name", in.Name)
			}
			if j, ok := r.opts.Jobs.Running(); ok {
				return nil, jobResult{}, &jobs.BusyError{Running: j}
			}
			what := "every plugin"
			if name != "" {
				what = name
			}
			if err := r.confirm(ctx, req, "Rebuild the native modules of "+what+" and restart Homebridge?"); err != nil {
				return nil, jobResult{}, err
			}
			j, err := r.opts.Jobs.Start(jobs.Spec{ //nolint:contextcheck // the job belongs to the server and outlives the call
				Kind: jobs.KindRebuild, Args: map[string]any{"name": name}, By: r.opts.Principal.Name, Exclusive: true,
			}, r.rebuildJob(hb, name))
			if err != nil {
				return nil, jobResult{}, err
			}
			return r.awaitJob(ctx, j, in.Wait == nil || *in.Wait)
		}))
	}
}

// changeHost is the body of update_homebridge and upgrade_node.
func (r *registry) changeHost(ctx context.Context, req *mcp.CallToolRequest, hb Homebridge, target string, in hostChangeInput) (*mcp.CallToolResult, jobResult, error) {
	if j, ok := r.opts.Jobs.Running(); ok && !in.DryRun {
		return nil, jobResult{}, &jobs.BusyError{Running: j}
	}
	inst, err := r.detectInstall(ctx, hb)
	if err != nil {
		return nil, jobResult{}, err
	}
	t, shown, err := r.resolveUpgrade(ctx, inst, target, in.Version)
	if err != nil {
		return nil, jobResult{}, withAptReleases(err, shown)
	}
	pf := r.preflightUpgrade(ctx, hb, inst, target, t)
	pf.AptReleases = shown
	plan := upgradePlan{target: target, inst: inst, t: t, pf: pf, force: in.Force, autoRollback: in.AutoRollback == nil || *in.AutoRollback}
	kind := string(plan.kind())
	if in.DryRun {
		out := jobResult{Kind: kind, Action: actionUpdate, Name: target, Status: statusDryRun, Preflight: pf,
			Note: "Dry run: nothing changed. " + plan.describe() + ". " + dryRunVerdictNote(pf.preflightResult)}
		res, err := untrustedJSON("npm", out)
		return res, out, err
	}
	if pf.Verdict == verdictBlock && !in.Force {
		return nil, jobResult{}, fmt.Errorf("the preflight blocks this change (%s); pass force to go ahead anyway, or dryRun to see the whole preflight", pf.reasons(verdictBlock))
	}
	if pf.Method == methodApt || pf.Method == methodHBService {
		if r.opts.Host == nil {
			return nil, jobResult{}, errors.New(noHostOps)
		}
	}

	msg := plan.describe() + ", then restart Homebridge and watch its health for " + r.settle().String()
	if plan.autoRollback {
		msg += " (rolled back if unhealthy)"
	}
	msg += "? An instance backup is taken first."
	if pf.Method == methodApt {
		msg += " The Homebridge UI restarts too, so this connection to it drops for a while."
	}
	if pf.Verdict == verdictWarn {
		msg += " Preflight warnings: " + pf.reasons(verdictWarn) + "."
	}
	if pf.Verdict == verdictBlock {
		msg += " FORCED past a block: " + pf.reasons(verdictBlock) + "."
	}
	if err := r.confirm(ctx, req, msg); err != nil {
		return nil, jobResult{}, err
	}
	args := map[string]any{"action": actionUpdate, "name": target, "method": pf.Method,
		"homebridgeFrom": inst.Homebridge, "homebridgeTo": t.hbTo, "nodeFrom": inst.NodeVersion, "nodeTo": t.nodeTo,
		"force": in.Force, "autoRollback": plan.autoRollback}
	if t.apt != nil {
		args["packageFrom"], args["packageTo"] = inst.AptVersion, t.apt.Version
	}
	j, err := r.opts.Jobs.Start(jobs.Spec{ //nolint:contextcheck // the job belongs to the server and outlives the call
		Kind: plan.kind(), Args: args, By: r.opts.Principal.Name, Exclusive: true,
	}, r.upgradeJob(hb, plan))
	if err != nil {
		return nil, jobResult{}, err
	}
	return r.awaitJob(ctx, j, in.Wait == nil || *in.Wait)
}
