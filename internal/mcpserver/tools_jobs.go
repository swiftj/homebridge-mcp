package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/jobs"
)

// Job tools (docs/tools.md, Plugins; Homebridge and Node.js; Backups):
// get_job, list_jobs, get_plugin_job, get_plugin_trust, check_upgrade,
// install_plugin, update_plugin, uninstall_plugin and restore_backup.

// jobOutputMax is the most job output a tool result carries.
const jobOutputMax = 4000

// statusDryRun is the status of a dry run's result: nothing was started.
const statusDryRun = "dry_run"

// jobResult is the result of a job tool.
type jobResult struct {
	JobID      string         `json:"jobId,omitempty"`
	Kind       string         `json:"kind,omitempty"`
	Action     string         `json:"action,omitempty"`
	Name       string         `json:"name,omitempty"`
	Status     string         `json:"status"`
	By         string         `json:"by,omitempty"`
	StartedAt  *time.Time     `json:"startedAt,omitempty"`
	FinishedAt *time.Time     `json:"finishedAt,omitempty"`
	Error      string         `json:"error,omitempty"`
	Output     string         `json:"output,omitempty"`
	Preflight  any            `json:"preflight,omitempty"`
	Change     string         `json:"change,omitempty"`
	Note       string         `json:"note,omitempty"`
	Result     map[string]any `json:"result,omitempty"`
}

var jobResultProperties = map[string]any{
	"jobId":      described(stringSchema, "Pass to get_job (or get_plugin_job) while the job runs."),
	"kind":       stringSchema,
	"action":     stringSchema,
	"name":       stringSchema,
	"status":     described(stringSchema, "running, succeeded, failed, rolled_back, or dry_run when nothing was started."),
	"by":         stringSchema,
	"startedAt":  stringSchema,
	"finishedAt": stringSchema,
	"error":      stringSchema,
	"output":     described(stringSchema, "The end of the job's output (npm and the Homebridge UI), masked; untrusted text."),
	"preflight":  preflightSchema,
	"change":     described(stringSchema, "The change-history entry the job recorded."),
	"note":       stringSchema,
	"result":     map[string]any{"type": "object"},
}

var jobResultSchema = objectSchema(jobResultProperties)

// newJobResult turns a job into a tool result, with at most outputMax
// bytes of output (0 leaves the output out).
func newJobResult(j jobs.Job, outputMax int) jobResult {
	out := jobResult{
		JobID: j.ID, Kind: string(j.Kind), Status: string(j.Status), By: j.By,
		FinishedAt: j.FinishedAt, Error: j.Error, Change: j.ChangeID, Note: j.Note,
	}
	started := j.StartedAt
	out.StartedAt = &started
	out.Action, _ = j.Args["action"].(string)
	out.Name, _ = j.Args["name"].(string)
	if outputMax > 0 {
		out.Output = jobOutputTail(j.Output, outputMax)
	}
	if len(j.Result) > 0 {
		rest := make(map[string]any, len(j.Result))
		for k, v := range j.Result {
			if k == "preflight" {
				out.Preflight = v
				continue
			}
			rest[k] = v
		}
		if len(rest) > 0 {
			out.Result = rest
		}
	}
	if j.Status == jobs.StatusRunning {
		out.Note = "Still running; call get_job with this jobId to follow it."
	}
	return out
}

func isPluginJob(k jobs.Kind) bool {
	return k == jobs.KindPluginInstall || k == jobs.KindPluginUpdate || k == jobs.KindPluginUninstall
}

func jobSource(j jobs.Job) string { return "job:" + j.ID }

type jobIDInput struct {
	JobID string `json:"jobId"`
}

var jobIDInputSchema = objectSchema(map[string]any{"jobId": stringSchema}, "jobId")

type listJobsInput struct {
	Limit  int    `json:"limit,omitempty"`
	Status string `json:"status,omitempty"`
}

type jobList struct {
	Jobs  []jobResult `json:"jobs"`
	Total int         `json:"total"`
}

var jobListSchema = objectSchema(map[string]any{
	"jobs":  map[string]any{"type": []any{"array", "null"}, "items": objectSchema(jobResultProperties)},
	"total": map[string]any{"type": "integer"},
})

func registerJobTools(r *registry, hb Homebridge) {
	if r.opts.Jobs == nil {
		return
	}
	runner := r.opts.Jobs
	getJob := func(id string, plugin bool) (*mcp.CallToolResult, jobResult, error) {
		j, err := runner.Get(strings.TrimSpace(id))
		if errors.Is(err, jobs.ErrNotFound) {
			return nil, jobResult{}, fmt.Errorf("no job %q (finished jobs are kept for %d days)", id, jobs.DefaultKeepDays)
		}
		if err != nil {
			return nil, jobResult{}, err
		}
		if plugin && !isPluginJob(j.Kind) {
			return nil, jobResult{}, fmt.Errorf("job %s is a %s job, not a plugin job; use get_job", j.ID, j.Kind)
		}
		out := newJobResult(j, jobOutputMax)
		res, err := untrustedJSON(jobSource(j), out)
		return res, out, err
	}
	addTool(r, toolSpec{
		Name:  "get_job",
		Title: "Get job",
		Description: "Get a job by id: plugin installs, updates and uninstalls, and backup restores run as jobs. " +
			"Returns its status (running, succeeded, failed or rolled_back), times, the change-history entry it recorded, a note on what to do next, " +
			"and the last 4000 characters of its output (npm and Homebridge UI output, untrusted). Finished jobs are kept for 7 days.",
		Hints:  readOnly,
		Input:  jobIDInputSchema,
		Output: jobResultSchema,
	}, handle("reading job", func(_ context.Context, _ *mcp.CallToolRequest, in jobIDInput) (*mcp.CallToolResult, jobResult, error) {
		return getJob(in.JobID, false)
	}))
	addTool(r, toolSpec{
		Name:        "get_plugin_job",
		Title:       "Get plugin job",
		Description: "Get a plugin install, update or uninstall job by id, in the same shape install_plugin returns, without waiting. get_job reads any job.",
		Hints:       readOnly,
		Input:       jobIDInputSchema,
		Output:      jobResultSchema,
	}, handle("reading plugin job", func(_ context.Context, _ *mcp.CallToolRequest, in jobIDInput) (*mcp.CallToolResult, jobResult, error) {
		return getJob(in.JobID, true)
	}))
	addTool(r, toolSpec{
		Name:  "list_jobs",
		Title: "List jobs",
		Description: "List recent jobs, newest first, without their output (get_job has it). " +
			"Inputs limit (1-100, default 20) and status (running, succeeded, failed or rolled_back). total counts every job that matches.",
		Hints: readOnly,
		Input: objectSchema(map[string]any{
			"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
			"status": map[string]any{"type": "string", "enum": []any{string(jobs.StatusRunning), string(jobs.StatusSucceeded), string(jobs.StatusFailed), string(jobs.StatusRolledBack)}},
		}),
		Output: jobListSchema,
	}, handle("listing jobs", func(_ context.Context, _ *mcp.CallToolRequest, in listJobsInput) (*mcp.CallToolResult, jobList, error) {
		limit := in.Limit
		if limit == 0 {
			limit = 20
		}
		if limit < 1 || limit > 100 {
			return nil, jobList{}, errors.New("limit must be from 1 to 100")
		}
		list, total, err := runner.List(limit, jobs.Status(in.Status))
		if err != nil {
			return nil, jobList{}, err
		}
		out := jobList{Jobs: make([]jobResult, 0, len(list)), Total: total}
		for _, j := range list {
			jr := newJobResult(j, 0)
			jr.Preflight, jr.Result = nil, nil
			out.Jobs = append(out.Jobs, jr)
		}
		res, err := untrustedJSON("jobs", out)
		return res, out, err
	}))
	registerPluginChangeTools(r, hb)
	registerRestoreTool(r, hb)
}

// ── Trust and upgrade checks ────────────────────────────────────────

type checkUpgradeInput struct {
	Target  string `json:"target"`
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
}

type checkUpgradeOutput struct {
	Verdict             string               `json:"verdict"`
	Checks              []preflightCheck     `json:"checks"`
	IncompatiblePlugins []incompatiblePlugin `json:"incompatiblePlugins"`
	BreakingChanges     string               `json:"breakingChanges,omitempty"`
	Advisories          any                  `json:"advisories"`
	Plugins             []preflightResult    `json:"plugins,omitempty"`
	// Upgrade is the whole preflight of a Homebridge or Node.js change.
	Upgrade *upgradePreflight `json:"upgrade,omitempty"`
}

var checkUpgradeSchema = objectSchema(map[string]any{
	"verdict":             preflightSchema["properties"].(map[string]any)["verdict"],
	"checks":              preflightSchema["properties"].(map[string]any)["checks"],
	"incompatiblePlugins": incompatiblePluginsSchema,
	"upgrade":             upgradePreflightSchema,
	"breakingChanges":     stringSchema,
	"advisories":          preflightSchema["properties"].(map[string]any)["advisories"],
	"plugins":             map[string]any{"type": []any{"array", "null"}, "items": preflightSchema},
})

// worse returns the more severe of two verdicts.
func worse(a, b string) string {
	rank := map[string]int{verdictOK: 0, verdictWarn: 1, verdictBlock: 2}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func registerUpgradeCheckTools(r *registry, hb Homebridge) {
	if r.opts.NPM == nil {
		return
	}
	src := r.opts.NPM
	addTool(r, toolSpec{
		Name:  "get_plugin_trust",
		Title: "Get plugin trust signals",
		Description: "Trust signals for a plugin before installing it: whether Homebridge verified it, the latest version and when it was published, " +
			"releases in the last year, weekly downloads, deprecation, repository and open issues, license, known vulnerabilities in the latest version, " +
			"whether it builds native code, and a one-line summary. Reads npm, the npm download counts, the GitHub advisory database and GitHub. " +
			"Signals that cannot be read are null with a note. Input pluginName." + pluginUntrustedNote,
		Hints:  readRegistry,
		Input:  objectSchema(map[string]any{"pluginName": stringSchema}, "pluginName"),
		Output: trustSchema,
	}, handle("reading plugin trust", func(ctx context.Context, _ *mcp.CallToolRequest, in pluginNameInput) (*mcp.CallToolResult, trustOutput, error) {
		out, err := pluginTrust(ctx, hb, src, in.PluginName, r.now())
		if err != nil {
			return nil, trustOutput{}, err
		}
		res, err := untrustedJSON("npm:"+in.PluginName, out)
		return res, out, err
	}))
	addTool(r, toolSpec{
		Name:  "check_upgrade",
		Title: "Check an upgrade",
		Description: "Run the preflight of a software change on its own, for planning; nothing changes. " +
			"target plugin with name, a plugin name or \"all\" for every installed plugin with an update, and version (default latest); " +
			"target homebridge with version (on the apt install a homebridge package version, else a Homebridge version; default the newest); " +
			"target node with version (lts, a major such as 24, or an exact version; default lts). " +
			"For homebridge and node, every installed plugin's engines are checked against the target versions (incompatiblePlugins, with the newest compatible version), " +
			"and upgrade holds the whole preflight: the method, versions, the apt package change and how it would roll back, and on the apt install which packages bring which Node.js. " +
			"Checks the target version's engines against the running Node.js and Homebridge, native code, breaking changes in the changelog, known vulnerabilities, " +
			"trust and free disk space, and returns a verdict: ok, warn (go ahead, with the reasons) or block (install_plugin and update_plugin refuse it without force). " +
			"For \"all\", plugins holds each plugin's preflight and checks one line per plugin.",
		Hints: readRegistry,
		Input: objectSchema(map[string]any{
			"target":  map[string]any{"type": "string", "enum": []any{"plugin", "homebridge", "node"}},
			"name":    stringSchema,
			"version": stringSchema,
		}, "target"),
		Output: checkUpgradeSchema,
	}, handle("checking upgrade", func(ctx context.Context, _ *mcp.CallToolRequest, in checkUpgradeInput) (*mcp.CallToolResult, checkUpgradeOutput, error) {
		switch in.Target {
		case "plugin":
		case "homebridge", "node":
			out, err := r.checkHostUpgrade(ctx, hb, in.Target, in.Version)
			if err != nil {
				return nil, checkUpgradeOutput{}, err
			}
			res, err := untrustedJSON("npm", out)
			return res, out, err
		default:
			return nil, checkUpgradeOutput{}, errors.New(`target must be "plugin", "homebridge" or "node"`)
		}
		if in.Name == "" {
			return nil, checkUpgradeOutput{}, errors.New(`name is required: a plugin name, or "all"`)
		}
		if in.Name == "all" {
			if in.Version != "" {
				return nil, checkUpgradeOutput{}, errors.New(`version cannot be given with name "all"`)
			}
			out, err := checkAllPlugins(ctx, hb, src)
			if err != nil {
				return nil, checkUpgradeOutput{}, err
			}
			res, err := untrustedJSON("npm", out)
			return res, out, err
		}
		installed, err := installedPlugin(ctx, hb, in.Name)
		if err != nil {
			return nil, checkUpgradeOutput{}, err
		}
		action := actionInstall
		if installed != nil {
			action = actionUpdate
		}
		p, err := preflightPlugin(ctx, hb, src, action, in.Name, in.Version)
		if err != nil {
			return nil, checkUpgradeOutput{}, err
		}
		out := checkUpgradeOutput{Verdict: p.Verdict, Checks: p.Checks, BreakingChanges: p.BreakingChanges, Advisories: p.Advisories, IncompatiblePlugins: []incompatiblePlugin{}}
		res, err := untrustedJSON("npm:"+in.Name, out)
		return res, out, err
	}))
}

// checkAllPlugins runs the update preflight of every plugin with an update.
func checkAllPlugins(ctx context.Context, hb Homebridge, src NPMSource) (checkUpgradeOutput, error) {
	plugins, err := hb.Plugins(ctx)
	if err != nil {
		return checkUpgradeOutput{}, err
	}
	out := checkUpgradeOutput{Verdict: verdictOK, Checks: []preflightCheck{}, IncompatiblePlugins: []incompatiblePlugin{}, Advisories: []any{}, Plugins: []preflightResult{}}
	for _, m := range plugins {
		name := pluginNameOf(m)
		if name == "" || !pluginBool(m, "updateAvailable") || slices.Contains(reservedPackages, name) {
			continue
		}
		p, err := preflightPlugin(ctx, hb, src, actionUpdate, name, "")
		if err != nil {
			out.Checks = append(out.Checks, preflightCheck{Check: name, Status: checkSkipped, Detail: err.Error()})
			continue
		}
		out.Plugins = append(out.Plugins, p)
		out.Verdict = worse(out.Verdict, p.Verdict)
		detail := fmt.Sprintf("%s to %s", deref(p.From), deref(p.To))
		if why := p.reasons(p.Verdict); p.Verdict != verdictOK && why != "" {
			detail += ": " + why
		}
		out.Checks = append(out.Checks, preflightCheck{Check: name, Status: p.Verdict, Detail: detail})
		for _, c := range p.Checks {
			if strings.HasPrefix(c.Check, "engines.") && c.Status == verdictBlock {
				out.IncompatiblePlugins = append(out.IncompatiblePlugins, incompatiblePlugin{Name: name, Installed: deref(p.From), Requires: c.Detail})
				break
			}
		}
	}
	if len(out.Plugins) == 0 && len(out.Checks) == 0 {
		out.Checks = append(out.Checks, preflightCheck{Check: "updates", Status: verdictOK, Detail: "no installed plugin has an update"})
	}
	return out, nil
}

// ── Plugin changes ──────────────────────────────────────────────────

type pluginChangeInput struct {
	Name         string `json:"name"`
	Version      string `json:"version,omitempty"`
	Wait         *bool  `json:"wait,omitempty"`
	DryRun       bool   `json:"dryRun,omitempty"`
	Force        bool   `json:"force,omitempty"`
	AutoRollback *bool  `json:"autoRollback,omitempty"`
}

func pluginChangeInputSchema(action string) map[string]any {
	props := map[string]any{
		"name":   described(stringSchema, "The plugin's npm package name."),
		"wait":   described(map[string]any{"type": "boolean"}, "Wait for the job, up to 120 seconds (default true). The job goes on either way."),
		"dryRun": described(map[string]any{"type": "boolean"}, "Return the preflight only; nothing changes."),
		"force":  described(map[string]any{"type": "boolean"}, "Go ahead despite a block verdict; recorded in the change history."),
	}
	if action != actionUninstall {
		props["version"] = described(stringSchema, "A version or dist-tag; default latest.")
		props["autoRollback"] = described(map[string]any{"type": "boolean"}, "Put the previous state back when the health check after the restart fails (default true).")
	}
	return objectSchema(props, "name")
}

func registerPluginChangeTools(r *registry, hb Homebridge) {
	if r.opts.NPM == nil {
		return
	}
	const common = " Runs as a job: the change goes through the Homebridge UI as its plugin page does (npm on the host when the UI is unreachable). " +
		"A preflight runs first (engines, breaking changes, known vulnerabilities, trust, disk space); dryRun returns it alone, and a block verdict is refused unless force. " +
		"The user is asked to confirm. With wait (default true) the call waits up to 120 s; otherwise, or when the job takes longer, follow it with get_plugin_job. " +
		"Only one software change runs at a time. Recorded in the change history; it cannot be undone from there."
	const restartNote = " Afterwards, if the plugin is configured, its child bridges restart (when all of its blocks run in child bridges) or else Homebridge restarts, " +
		"and health is watched for 2 minutes: Homebridge up, no child-bridge crash loop, no new plugin errors in the log. " +
		"When that fails and autoRollback is on (default), the previous version is put back (a new install is removed) and the job ends rolled_back."
	tools := []struct {
		action, name, title, desc string
	}{
		{actionInstall, "install_plugin", "Install a plugin", "Install a Homebridge plugin from npm, at version (a version or dist-tag; default latest). " +
			"Check get_plugin_trust first for an unfamiliar plugin. A plugin with no config block needs one before it does anything: no restart happens then." + common + restartNote},
		{actionUpdate, "update_plugin", "Update a plugin", "Update an installed plugin to version (default latest); a lower version downgrades it. " +
			"check_upgrade shows the preflight; get_plugin_changelog the changes." + common + restartNote},
		{actionUninstall, "uninstall_plugin", "Uninstall a plugin", "Uninstall a plugin. Homebridge is not restarted, and the plugin's config blocks and cached accessories stay: " +
			"the result's note says how to remove them (then restart Homebridge)." + common},
	}
	for _, t := range tools {
		addTool(r, toolSpec{
			Name:        t.name,
			Title:       t.title,
			Description: t.desc,
			Hints:       writes(writeEffect{Destructive: true, OpenWorld: true}),
			Scope:       auth.ScopeAdmin,
			Input:       pluginChangeInputSchema(t.action),
			Output:      jobResultSchema,
		}, handle(map[string]string{actionInstall: "installing plugin", actionUpdate: "updating plugin", actionUninstall: "uninstalling plugin"}[t.action],
			func(ctx context.Context, req *mcp.CallToolRequest, in pluginChangeInput) (*mcp.CallToolResult, jobResult, error) {
				return r.changePlugin(ctx, req, hb, t.name, t.action, in)
			}))
	}
}

// changePlugin is the body of the plugin change tools.
func (r *registry) changePlugin(ctx context.Context, req *mcp.CallToolRequest, hb Homebridge, tool, action string, in pluginChangeInput) (*mcp.CallToolResult, jobResult, error) {
	if action == actionUninstall && in.Version != "" {
		return nil, jobResult{}, errors.New("version is not taken by uninstall_plugin")
	}
	if err := checkChangeablePlugin(in.Name); err != nil {
		return nil, jobResult{}, err
	}
	if j, ok := r.opts.Jobs.Running(); ok && !in.DryRun {
		return nil, jobResult{}, &jobs.BusyError{Running: j}
	}
	pf, err := preflightPlugin(ctx, hb, r.opts.NPM, action, in.Name, in.Version)
	if err != nil {
		return nil, jobResult{}, err
	}
	plan := pluginPlan{action: action, name: in.Name, from: deref(pf.From), to: deref(pf.To), force: in.Force,
		autoRollback: in.AutoRollback == nil || *in.AutoRollback, preflight: pf}
	if in.DryRun {
		out := jobResult{Action: action, Name: in.Name, Status: statusDryRun, Preflight: pf,
			Note: "Dry run: nothing changed. " + dryRunVerdictNote(pf)}
		res, err := untrustedJSON("npm:"+in.Name, out)
		return res, out, err
	}
	if pf.Verdict == verdictBlock && !in.Force {
		return nil, jobResult{}, fmt.Errorf("the preflight blocks this change (%s); pass force to go ahead anyway, or dryRun to see the whole preflight", pf.reasons(verdictBlock))
	}

	msg := plan.describe()
	if action != actionUninstall {
		rp := planRestart(ctx, hb, in.Name)
		if rp.homebridge || len(rp.bridges) > 0 {
			msg += ", then " + rp.describe() + " and watch its health for " + r.settle().String()
			if plan.autoRollback {
				msg += " (rolled back if unhealthy)"
			}
		}
	}
	msg += "?"
	if pf.Verdict == verdictWarn {
		msg += " Preflight warnings: " + pf.reasons(verdictWarn) + "."
	}
	if pf.Verdict == verdictBlock {
		msg += " FORCED past a block: " + pf.reasons(verdictBlock) + "."
	}
	if err := r.confirm(ctx, req, msg); err != nil {
		return nil, jobResult{}, err
	}

	j, err := r.opts.Jobs.Start(jobs.Spec{ //nolint:contextcheck // the job belongs to the server and outlives the call
		Kind:      plan.kind(),
		Args:      map[string]any{"action": action, "name": in.Name, "from": plan.from, "to": plan.to, "force": in.Force, "autoRollback": plan.autoRollback},
		By:        r.opts.Principal.Name,
		Exclusive: true,
	}, r.pluginJob(hb, plan))
	if err != nil {
		return nil, jobResult{}, err
	}
	return r.awaitJob(ctx, j, in.Wait == nil || *in.Wait)
}

func dryRunVerdictNote(pf preflightResult) string {
	switch pf.Verdict {
	case verdictBlock:
		return "The verdict is block: the change is refused unless force."
	case verdictWarn:
		return "The verdict is warn: the change can go ahead; read the warnings first."
	}
	return "The verdict is ok."
}

// awaitJob waits for j when wait is set, then returns its result.
func (r *registry) awaitJob(ctx context.Context, j jobs.Job, wait bool) (*mcp.CallToolResult, jobResult, error) {
	if wait {
		if done, err := r.opts.Jobs.Wait(ctx, j.ID, r.jobWait()); err == nil {
			j = done
		}
	} else if cur, err := r.opts.Jobs.Get(j.ID); err == nil {
		j = cur
	}
	out := newJobResult(j, jobOutputMax)
	res, err := untrustedJSON(jobSource(j), out)
	if err == nil && j.Status == jobs.StatusFailed {
		// A failed job is an error result that still carries the job.
		res.IsError = true
		res.StructuredContent = out
	}
	return res, out, err
}

// ── Restore ─────────────────────────────────────────────────────────

type restoreInput struct {
	BackupID string `json:"backupId"`
	DryRun   bool   `json:"dryRun,omitempty"`
	Wait     *bool  `json:"wait,omitempty"`
}

func registerRestoreTool(r *registry, hb Homebridge) {
	addTool(r, toolSpec{
		Name:  "restore_backup",
		Title: "Restore an instance backup",
		Description: "Restore a full instance backup (list_backups): the Homebridge UI puts its storage files back (config, accessory cache, pairing state) " +
			"and reinstalls every plugin it lists, then the whole Homebridge service restarts, the Homebridge UI with it. " +
			"A new instance backup of the current state is taken first, so the restore can itself be undone by restoring that one. " +
			"Inputs backupId (required), dryRun (shows the backup and what is running now; nothing changes), wait (default true, up to 120 s). " +
			"Runs as a job (get_job); the user is asked to confirm. Recorded in the change history; it cannot be undone from there.",
		Hints: writes(writeEffect{Destructive: true}),
		Scope: auth.ScopeAdmin,
		Input: objectSchema(map[string]any{
			"backupId": stringSchema,
			"dryRun":   map[string]any{"type": "boolean"},
			"wait":     map[string]any{"type": "boolean"},
		}, "backupId"),
		Output: jobResultSchema,
	}, handle("restoring backup", func(ctx context.Context, req *mcp.CallToolRequest, in restoreInput) (*mcp.CallToolResult, jobResult, error) {
		id := strings.TrimSpace(in.BackupID)
		raw, err := hb.InstanceBackups(ctx)
		if err != nil {
			return nil, jobResult{}, uiAdminError(err)
		}
		var backup *instanceBackup
		for _, m := range raw {
			if deref(backupString(m, "id")) == id && id != "" {
				backup = &instanceBackup{ID: id, Timestamp: backupString(m, "timestamp"), FileName: backupString(m, "fileName"), SizeMB: backupSizeMB(m)}
				break
			}
		}
		if backup == nil {
			return nil, jobResult{}, fmt.Errorf("no instance backup %q; list_backups lists them", in.BackupID)
		}
		label := id
		if backup.Timestamp != nil {
			label += " (" + *backup.Timestamp + ")"
		}
		if in.DryRun {
			rv := currentVersions(ctx, hb)
			out := jobResult{Kind: string(jobs.KindBackupRestore), Name: id, Status: statusDryRun,
				Result: map[string]any{"backup": backup, "running": map[string]any{"node": rv.node, "homebridge": rv.homebridge}},
				Note: "Dry run: nothing changed. Restoring puts back the backup's files and reinstalls its plugins at the versions it lists, " +
					"on the Node.js version running now; plugins installed since then are removed."}
			res, err := untrustedJSON("backups", out)
			return res, out, err
		}
		if j, ok := r.opts.Jobs.Running(); ok {
			return nil, jobResult{}, &jobs.BusyError{Running: j}
		}
		if err := r.confirm(ctx, req, "Restore instance backup "+label+"? The current state is backed up first; "+
			"then the backup's files are put back, its plugins reinstalled, and the whole Homebridge service restarts."); err != nil {
			return nil, jobResult{}, err
		}
		j, err := r.opts.Jobs.Start(jobs.Spec{ //nolint:contextcheck // the job belongs to the server and outlives the call
			Kind: jobs.KindBackupRestore, Args: map[string]any{"backupId": id, "name": id},
			By: r.opts.Principal.Name, Exclusive: true,
		}, r.restoreJob(hb, id, label))
		if err != nil {
			return nil, jobResult{}, err
		}
		return r.awaitJob(ctx, j, in.Wait == nil || *in.Wait)
	}))
}
