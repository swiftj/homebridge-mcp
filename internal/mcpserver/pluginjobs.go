package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hbconfig"
	"github.com/swiftj/homebridge-mcp/internal/hblog"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/jobs"
)

// Plugin jobs (docs/services.md, Job runner; Upgrade preflight and
// rollback): the change itself through the Homebridge UI (or npm on the
// host when the UI is unreachable), the restart, the health watch and the
// automatic rollback.

// Defaults of the job timing knobs in Options.
const (
	defaultSettle     = 2 * time.Minute
	defaultHealthPoll = 5 * time.Second
	defaultJobWait    = 120 * time.Second
	// pluginOpTimeout bounds one package operation; the Homebridge UI stops
	// its own after 30 minutes.
	pluginOpTimeout = 35 * time.Minute
	// restoreUpTimeout bounds the wait for Homebridge after a restore.
	restoreUpTimeout = 10 * time.Minute
	// crashLoopRestarts is the number of process changes of a child bridge
	// during the health watch that counts as a crash loop.
	crashLoopRestarts = 3
)

func (r *registry) settle() time.Duration     { return orDefault(r.opts.Settle, defaultSettle) }
func (r *registry) healthPoll() time.Duration { return orDefault(r.opts.HealthPoll, defaultHealthPoll) }
func (r *registry) jobWait() time.Duration    { return orDefault(r.opts.JobWait, defaultJobWait) }
func (r *registry) upTimeout() time.Duration  { return orDefault(r.opts.UpTimeout, restoreUpTimeout) }

func orDefault(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// pluginPlan is a plugin change that passed its preflight.
type pluginPlan struct {
	action       string
	name         string
	from, to     string // to is "" for uninstall
	force        bool
	autoRollback bool
	preflight    preflightResult
}

func (p pluginPlan) kind() jobs.Kind {
	switch p.action {
	case actionInstall:
		return jobs.KindPluginInstall
	case actionUpdate:
		return jobs.KindPluginUpdate
	}
	return jobs.KindPluginUninstall
}

// describe says what the change does, for confirmations and summaries.
func (p pluginPlan) describe() string {
	switch p.action {
	case actionInstall:
		return fmt.Sprintf("Install %s %s", p.name, p.to)
	case actionUpdate:
		return fmt.Sprintf("Update %s from %s to %s", p.name, p.from, p.to)
	}
	return fmt.Sprintf("Uninstall %s %s", p.name, p.from)
}

func (p pluginPlan) past() string {
	switch p.action {
	case actionInstall:
		return fmt.Sprintf("Installed %s %s", p.name, p.to)
	case actionUpdate:
		return fmt.Sprintf("Updated %s from %s to %s", p.name, p.from, p.to)
	}
	return fmt.Sprintf("Uninstalled %s %s", p.name, p.from)
}

// pluginOp runs one package operation: through the Homebridge UI, or, when
// the UI cannot be reached at all, through the host fallback. It reports
// whether the fallback was used.
func pluginOp(ctx context.Context, hb Homebridge, fb PluginFallback, op, name, version string, out io.Writer) (fallback bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, pluginOpTimeout)
	defer cancel()
	uiVersion := version
	if op == hbui.PluginUninstall {
		uiVersion = ""
	}
	err = hb.PluginOperation(ctx, op, name, uiVersion, out)
	if err == nil || fb == nil || !uiUnreachable(err) {
		return false, err
	}
	_, _ = fmt.Fprintf(out, "[homebridge-mcp] The Homebridge UI is unreachable (%v); running npm on the host instead.\n", err)
	if op == hbui.PluginUninstall {
		err = fb.Uninstall(ctx, name, out)
	} else {
		err = fb.Install(ctx, name, version, out)
	}
	return true, err
}

// uiUnreachable reports whether err means the Homebridge UI could not be
// reached at all, rather than that it refused or failed the operation or
// lost track of it.
func uiUnreachable(err error) bool {
	if errors.Is(err, hbui.ErrOutcomeUnknown) {
		return false
	}
	if _, ok := errors.AsType[*hbui.OperationError](err); ok {
		return false
	}
	if _, ok := errors.AsType[*hbui.APIError](err); ok {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return true
}

// pluginBlocks counts the config blocks of a plugin and how many of them
// run in a child bridge. The blocks are found by the plugin's alias.
func pluginBlocks(ctx context.Context, hb Homebridge, name string) (blocks, bridged int) {
	alias, err := hb.PluginAlias(ctx, name)
	if err != nil || alias.PluginAlias == "" {
		return 0, 0
	}
	raw, err := hb.Config(ctx)
	if err != nil {
		return 0, 0
	}
	cfg, err := hbconfig.ParseObject(raw)
	if err != nil {
		return 0, 0
	}
	want := strings.ToLower(alias.PluginAlias)
	for _, list := range []struct{ key, field string }{{"platforms", "platform"}, {"accessories", "accessory"}} {
		arr, _ := lastValue(cfg, list.key).([]any)
		for _, v := range arr {
			o, ok := v.(*hbconfig.Object)
			if !ok {
				continue
			}
			kind, _ := lastValue(o, list.field).(string)
			kind = strings.ToLower(kind)
			if kind != want && !strings.HasSuffix(kind, "."+want) {
				continue
			}
			blocks++
			if _, ok := lastValue(o, "_bridge").(*hbconfig.Object); ok {
				bridged++
			}
		}
	}
	return blocks, bridged
}

// restartPlan is what a plugin change restarts.
type restartPlan struct {
	homebridge bool
	bridges    []childBridgeSummary // when only child bridges restart
	watch      []childBridgeSummary // the plugin's child bridges, watched for health
	reason     string               // why nothing restarts
}

func planRestart(ctx context.Context, hb Homebridge, name string) restartPlan {
	blocks, bridged := pluginBlocks(ctx, hb, name)
	running := pluginChildBridges(ctx, hb, name)
	switch {
	case blocks == 0 && len(running) == 0:
		return restartPlan{reason: "the plugin has no config blocks, so nothing needs a restart yet"}
	case blocks > 0 && bridged == blocks && len(running) > 0:
		return restartPlan{bridges: running, watch: running}
	}
	return restartPlan{homebridge: true, watch: running}
}

func (p restartPlan) describe() string {
	switch {
	case p.homebridge:
		return "restart Homebridge"
	case len(p.bridges) == 1:
		return "restart its child bridge " + childBridgeLabel(p.bridges[0])
	case len(p.bridges) > 1:
		return fmt.Sprintf("restart its %d child bridges", len(p.bridges))
	}
	return "restart nothing"
}

// restart carries out p and records each restart in the change history,
// so the recorder does not count them as crashes.
func (r *registry) restart(ctx context.Context, hb Homebridge, run *jobs.Run, p restartPlan, why string) error {
	if p.homebridge {
		run.Logf("Restarting Homebridge")
		answer, err := hb.RestartHomebridge(ctx)
		if err != nil {
			return fmt.Errorf("restarting Homebridge: %w", uiAdminError(err))
		}
		restartingUI, _ := answer["restartingUI"].(bool)
		r.recordChange("restart_homebridge", changes.Entry{Summary: "Restarted Homebridge " + why, Kind: changes.KindRestart,
			JobID: run.ID(), Details: map[string]any{"restartingUI": restartingUI}}, nil)
		return nil
	}
	for _, b := range p.bridges {
		id := deref(b.Username)
		run.Logf("Restarting child bridge %s", childBridgeLabel(b))
		if err := hb.ChildBridge(ctx, hbui.ChildBridgeRestart, id); err != nil {
			return fmt.Errorf("restarting child bridge %s: %w", childBridgeLabel(b), uiAdminError(err))
		}
		norm, _ := normalizeDeviceID(id)
		r.recordChange("restart_child_bridge", changes.Entry{Summary: "Restarted child bridge " + childBridgeLabel(b) + " " + why,
			Kind: changes.KindChildBridge, JobID: run.ID(), Details: map[string]any{"deviceId": norm, "action": "restart"}}, nil)
	}
	return nil
}

// logBaseline is the plugin's error lines in the log as it stands.
type logBaseline struct {
	ok     bool
	errors int
	seen   map[string]bool // every line, to tell new lines apart
}

// pluginLogMatcher reports whether a log entry is from the plugin: its
// prefix is the plugin's alias or the name of one of its blocks, or the
// line names the package.
func pluginLogMatcher(ctx context.Context, hb Homebridge, name string) func(hblog.Entry) bool {
	prefixes := map[string]bool{}
	if alias, err := hb.PluginAlias(ctx, name); err == nil && alias.PluginAlias != "" {
		prefixes[strings.ToLower(alias.PluginAlias)] = true
	}
	for _, b := range pluginChildBridges(ctx, hb, name) {
		if n := deref(b.Name); n != "" {
			prefixes[strings.ToLower(n)] = true
		}
	}
	return func(e hblog.Entry) bool {
		return prefixes[strings.ToLower(e.Prefix)] || strings.Contains(e.Text, name)
	}
}

func readBaseline(ctx context.Context, hb Homebridge, match func(hblog.Entry) bool) logBaseline {
	lines, _, err := readLogLines(ctx, hb, true)
	if err != nil {
		return logBaseline{}
	}
	b := logBaseline{ok: true, seen: make(map[string]bool, len(lines))}
	for _, e := range hblog.ParseLines(lines, nil) {
		b.seen[e.Text] = true
		if e.Level == hblog.LevelError && match(e) {
			b.errors++
		}
	}
	return b
}

// newPluginErrors counts the plugin's error lines that were not in the
// log when base was read.
func newPluginErrors(ctx context.Context, hb Homebridge, base logBaseline, match func(hblog.Entry) bool) (int, bool) {
	if !base.ok {
		return 0, false
	}
	lines, _, err := readLogLines(ctx, hb, true)
	if err != nil {
		return 0, false
	}
	n := 0
	for _, e := range hblog.ParseLines(lines, nil) {
		if !base.seen[e.Text] && e.Level == hblog.LevelError && match(e) {
			n++
		}
	}
	return n, true
}

// watchHealth watches what p restarted for the settling period and returns
// "" when it is healthy, else why not.
func (r *registry) watchHealth(ctx context.Context, hb Homebridge, run *jobs.Run, p restartPlan, base logBaseline, match func(hblog.Entry) bool) string {
	run.Logf("Watching health for %s", r.settle())
	deadline := time.Now().Add(r.settle())
	lastStatus := ""
	pids := map[string]int64{}
	changesSeen := map[string]int{}
	bridgeStatus := map[string]string{}
	watched := map[string]childBridgeSummary{}
	for _, b := range p.watch {
		norm, _ := normalizeDeviceID(deref(b.Username))
		watched[norm] = b
	}
	tick := time.NewTicker(r.healthPoll())
	defer tick.Stop()
	for {
		if st, err := hb.HomebridgeStatus(ctx); err == nil {
			lastStatus, _ = st["status"].(string)
		}
		if raw, err := hb.ChildBridges(ctx); err == nil {
			for _, b := range summarizeChildBridges(raw) {
				norm, _ := normalizeDeviceID(deref(b.Username))
				if _, ok := watched[norm]; !ok {
					continue
				}
				bridgeStatus[norm] = deref(b.Status)
				if b.PID != nil {
					if old, ok := pids[norm]; ok && old != *b.PID {
						changesSeen[norm]++
						if changesSeen[norm] >= crashLoopRestarts {
							return fmt.Sprintf("child bridge %s restarted %d times while being watched (a crash loop)", childBridgeLabel(b), changesSeen[norm])
						}
					}
					pids[norm] = *b.PID
				}
			}
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return "the health watch was cut off: " + ctx.Err().Error()
		case <-tick.C:
		}
	}
	if p.homebridge && lastStatus != "up" {
		if lastStatus == "" {
			lastStatus = "unknown"
		}
		return fmt.Sprintf("Homebridge was not up after %s (status %s)", r.settle(), lastStatus)
	}
	for norm, st := range bridgeStatus {
		if _, ok := watched[norm]; ok && st != "ok" {
			return fmt.Sprintf("child bridge %s was %q after %s", childBridgeLabel(watched[norm]), st, r.settle())
		}
	}
	if n, ok := newPluginErrors(ctx, hb, base, match); ok && n > 0 && n > base.errors {
		return fmt.Sprintf("the plugin logged %d new error line(s) since the restart (%d in the log before the change)", n, base.errors)
	}
	return ""
}

// pluginJob is the body of a plugin job.
func (r *registry) pluginJob(hb Homebridge, plan pluginPlan) jobs.Func {
	return func(ctx context.Context, run *jobs.Run) error {
		run.Set("preflight", plan.preflight)
		run.Set("from", plan.from)
		run.Set("to", plan.to)
		match := pluginLogMatcher(ctx, hb, plan.name)
		base := readBaseline(ctx, hb, match)

		op := map[string]string{actionInstall: hbui.PluginInstall, actionUpdate: hbui.PluginUpdate, actionUninstall: hbui.PluginUninstall}[plan.action]
		run.Logf("%s", plan.describe())
		usedFallback, err := pluginOp(ctx, hb, r.opts.PluginFallback, op, plan.name, plan.to, run)
		if err != nil {
			return fmt.Errorf("%s failed: %w", strings.ToLower(plan.describe()[:1])+plan.describe()[1:], err)
		}
		if usedFallback {
			run.Set("method", "npm on the host (the Homebridge UI was unreachable)")
		} else {
			run.Set("method", "Homebridge UI")
		}
		if !usedFallback {
			if err := verifyInstalled(ctx, hb, plan); err != nil {
				return err
			}
		}
		details := map[string]any{"action": plan.action, "name": plan.name, "from": plan.from, "to": plan.to, "forced": plan.force && plan.preflight.Verdict == verdictBlock}
		id, note := r.recordChange(plan.action+"_plugin", changes.Entry{Summary: plan.past(), Kind: changes.KindPlugin, JobID: run.ID(), Details: details}, nil)
		run.SetChangeID(id)
		if note != "" {
			run.Logf("%s", note)
		}

		if plan.action == actionUninstall {
			run.SetNote(uninstallNote)
			return nil
		}
		rp := planRestart(ctx, hb, plan.name)
		if !rp.homebridge && len(rp.bridges) == 0 {
			run.SetNote("Done; " + rp.reason + ". Configure it (get_plugin_config_schema, then add its block with patch_config), then restart Homebridge.")
			return nil
		}
		if usedFallback {
			run.SetNote("Done through npm on the host. Homebridge was not restarted because the Homebridge UI is unreachable; restart it once the UI is back.")
			return nil
		}
		if err := r.restart(ctx, hb, run, rp, "after: "+plan.past()); err != nil {
			return err
		}
		reason := r.watchHealth(ctx, hb, run, rp, base, match)
		if reason == "" {
			run.SetNote(fmt.Sprintf("Done; healthy %s after the restart.", r.settle()))
			return nil
		}
		run.Logf("Unhealthy: %s", reason)
		if !plan.autoRollback {
			return fmt.Errorf("unhealthy after the change: %s; it was left in place (autoRollback is off). Roll back with %s", reason, rollbackHint(plan))
		}
		return r.rollback(ctx, hb, run, plan, rp, reason)
	}
}

const uninstallNote = "Done. Homebridge was not restarted. The plugin's config blocks and cached accessories are still there: " +
	"remove its blocks (patch_config or update_config) and its cached accessories (find_stale_cached_accessories, then remove_stale_cached_accessories), then restart Homebridge."

func rollbackHint(plan pluginPlan) string {
	if plan.action == actionInstall && plan.from == "" {
		return "uninstall_plugin " + plan.name
	}
	return fmt.Sprintf("update_plugin %s version %s", plan.name, plan.from)
}

// rollback puts back the version before the change and restarts again.
func (r *registry) rollback(ctx context.Context, hb Homebridge, run *jobs.Run, plan pluginPlan, rp restartPlan, reason string) error {
	op, version, what := hbui.PluginUpdate, plan.from, fmt.Sprintf("Rolled back %s to %s", plan.name, plan.from)
	if plan.action == actionInstall && plan.from == "" {
		op, version, what = hbui.PluginUninstall, "", "Rolled back: uninstalled "+plan.name
	} else if plan.action == actionInstall {
		op = hbui.PluginInstall
	}
	run.Logf("Rolling back: %s", what)
	if _, err := pluginOp(ctx, hb, nil, op, plan.name, version, run); err != nil {
		return fmt.Errorf("unhealthy after the change (%s), and the rollback failed: %w; roll back by hand with %s", reason, err, rollbackHint(plan))
	}
	id, _ := r.recordChange(plan.action+"_plugin", changes.Entry{Summary: what + " after a failed health check", Kind: changes.KindPlugin, JobID: run.ID(),
		Details: map[string]any{"action": "rollback", "name": plan.name, "from": plan.to, "to": plan.from, "reason": reason}}, nil)
	run.Set("rollbackChangeId", id)
	if err := r.restart(ctx, hb, run, rp, "after a rollback of "+plan.name); err != nil {
		return fmt.Errorf("unhealthy after the change (%s); rolled back, but the restart failed: %w", reason, err)
	}
	run.RolledBack(reason)
	run.SetNote(what + ". Check get_homebridge_status and the log before trying again.")
	return nil
}

// verifyInstalled checks that the Homebridge UI now lists the plugin as
// the plan expects.
func verifyInstalled(ctx context.Context, hb Homebridge, plan pluginPlan) error {
	p, err := installedPlugin(ctx, hb, plan.name)
	if err != nil {
		return nil // the operation succeeded; the list is only a check
	}
	switch {
	case plan.action == actionUninstall && p != nil:
		return fmt.Errorf("the Homebridge UI reported success, but %s is still installed", plan.name)
	case plan.action != actionUninstall && p == nil:
		return fmt.Errorf("the Homebridge UI reported success, but %s is not installed", plan.name)
	case plan.action != actionUninstall && deref(pluginString(p, "installedVersion")) != plan.to:
		return fmt.Errorf("the Homebridge UI reported success, but %s is at %s, not %s", plan.name, deref(pluginString(p, "installedVersion")), plan.to)
	}
	return nil
}

// restoreJob is the body of restore_backup.
func (r *registry) restoreJob(hb Homebridge, backupID, label string) jobs.Func {
	return func(ctx context.Context, run *jobs.Run) error {
		run.Logf("Taking an instance backup of the current state first")
		before, _ := hb.InstanceBackups(ctx)
		if err := hb.CreateInstanceBackup(ctx); err != nil {
			return fmt.Errorf("the safety backup before the restore failed, so nothing was restored: %w", uiAdminError(err))
		}
		safety := ""
		if after, err := hb.InstanceBackups(ctx); err == nil {
			if b := newBackup(before, after); b != nil {
				safety = b.ID
			}
		}
		run.Set("safetyBackupId", safety)

		run.Logf("Restoring %s", label)
		opCtx, cancel := context.WithTimeout(ctx, pluginOpTimeout)
		err := hb.RestoreBackup(opCtx, backupID, run)
		cancel()
		if err != nil {
			return fmt.Errorf("the restore failed: %w%s", err, safetyHint(safety))
		}
		id, note := r.recordChange("restore_backup", changes.Entry{Summary: "Restored instance backup " + label, Kind: changes.KindRestore, JobID: run.ID(),
			Details: map[string]any{"backupId": backupID, "safetyBackupId": safety}}, nil)
		run.SetChangeID(id)
		if note != "" {
			run.Logf("%s", note)
		}
		run.Logf("Restarting Homebridge and its UI")
		if err := hb.RestartAfterRestore(ctx); err != nil {
			return fmt.Errorf("restored, but the restart failed: %w; restart Homebridge by hand", uiAdminError(err))
		}
		r.recordChange("restore_backup", changes.Entry{Summary: "Restarted Homebridge after restoring " + label, Kind: changes.KindRestart, JobID: run.ID(),
			Details: map[string]any{"restartingUI": true}}, nil)
		if err := waitUp(ctx, hb, r.upTimeout(), r.healthPoll()); err != nil {
			return fmt.Errorf("restored, but %w%s", err, safetyHint(safety))
		}
		run.SetNote("Restored and Homebridge is up." + safetyHint(safety))
		return nil
	}
}

func safetyHint(safety string) string {
	if safety == "" {
		return ""
	}
	return " The state before the restore is in backup " + safety + " (restore_backup " + safety + " goes back)."
}

// newBackup finds the backup in after that is not in before.
func newBackup(before, after []map[string]any) *instanceBackup {
	old := map[string]bool{}
	for _, m := range before {
		old[deref(backupString(m, "id"))] = true
	}
	var fresh []map[string]any
	for _, m := range after {
		if !old[deref(backupString(m, "id"))] {
			fresh = append(fresh, m)
		}
	}
	return newestInstanceBackup(fresh)
}

// waitUp waits until Homebridge reports up, tolerating errors while the
// Homebridge UI restarts.
func waitUp(ctx context.Context, hb Homebridge, timeout, poll time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tick := time.NewTicker(poll)
	defer tick.Stop()
	last := "unknown"
	for {
		if st, err := hb.HomebridgeStatus(ctx); err == nil {
			if s, _ := st["status"].(string); s == "up" {
				return nil
			} else if s != "" {
				last = s
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("Homebridge was not up within %s (last status %s)", timeout, last) //nolint:staticcheck // a name
		case <-tick.C:
		}
	}
}

// jobOutputTail is the end of a job's output, at most n bytes, cut at a
// line start when possible.
func jobOutputTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	if i := strings.IndexByte(s, '\n'); i >= 0 && i < len(s)-1 {
		s = s[i+1:]
	}
	return "…\n" + s
}
