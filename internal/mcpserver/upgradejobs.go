package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hblog"
	"github.com/swiftj/homebridge-mcp/internal/jobs"
	"github.com/swiftj/homebridge-mcp/internal/semver"
)

// Homebridge and Node.js jobs (docs/services.md, Upgrade preflight and
// rollback).

// upgradePlan is a Homebridge or Node.js change that passed its preflight.
type upgradePlan struct {
	target       string // "homebridge" or "node"
	inst         installInfo
	t            upgradeTarget
	pf           upgradePreflight
	force        bool
	autoRollback bool
}

func (p upgradePlan) kind() jobs.Kind {
	if p.target == "node" {
		return jobs.KindNodeUpgrade
	}
	return jobs.KindHomebridge
}

func (p upgradePlan) changeKind() changes.Kind {
	if p.target == "node" {
		return changes.KindNode
	}
	return changes.KindHomebridge
}

// describe says what the change does.
func (p upgradePlan) describe() string {
	var s string
	if p.target == "node" {
		s = fmt.Sprintf("Change Node.js from %s to %s", orUnknown(p.inst.NodeVersion), p.t.nodeTo)
	} else {
		s = fmt.Sprintf("Update Homebridge from %s to %s", orUnknown(p.inst.Homebridge), p.t.hbTo)
	}
	if p.t.apt != nil {
		s += fmt.Sprintf(" by installing the homebridge apt package %s (Homebridge %s, Homebridge UI %s, Node.js %s; now %s)",
			p.t.apt.Version, p.t.apt.Homebridge, p.t.apt.UI, p.t.apt.Node, orUnknown(p.inst.AptVersion))
	}
	return s
}

func (p upgradePlan) past() string {
	if p.target == "node" {
		s := fmt.Sprintf("Changed Node.js from %s to %s", orUnknown(p.inst.NodeVersion), p.t.nodeTo)
		if p.t.apt != nil {
			s += " (homebridge apt package " + orUnknown(p.inst.AptVersion) + " to " + p.t.apt.Version + ")"
		}
		return s
	}
	s := fmt.Sprintf("Updated Homebridge from %s to %s", orUnknown(p.inst.Homebridge), p.t.hbTo)
	if p.t.apt != nil {
		s += " (homebridge apt package " + orUnknown(p.inst.AptVersion) + " to " + p.t.apt.Version + ")"
	}
	return s
}

// rollbackByReinstall reports whether an apt change rolls back by
// installing the previous package from the repository.
func (p upgradePlan) rollbackByReinstall() bool {
	return p.pf.Package != nil && strings.HasPrefix(p.pf.Package.Rollback, "the package goes back")
}

func noLogMatch(hblog.Entry) bool { return false }

// upgradeJob is the body of update_homebridge and upgrade_node.
func (r *registry) upgradeJob(hb Homebridge, plan upgradePlan) jobs.Func {
	return func(ctx context.Context, run *jobs.Run) error {
		run.Set("preflight", plan.pf)
		run.Set("method", plan.pf.Method)
		host := r.opts.Host
		bridges := upChildBridges(ctx, hb)

		run.Logf("Taking an instance backup first")
		safety, err := r.safetyBackup(ctx, hb)
		if err != nil {
			return fmt.Errorf("the instance backup before the change failed, so nothing was changed: %w", err)
		}
		run.Set("safetyBackupId", safety)

		snapshot := ""
		switch plan.pf.Method {
		case methodApt:
			run.Logf("Archiving /opt/homebridge")
			if snapshot, err = host.AptSnapshot(ctx, run); err != nil {
				return fmt.Errorf("the snapshot of /opt/homebridge failed, so nothing was changed: %w", err)
			}
			run.Set("snapshotId", snapshot)
			run.Logf("Installing the homebridge apt package %s", plan.t.apt.Version)
			if err := host.AptInstall(ctx, plan.t.apt.Version, run); err != nil {
				reason := "installing the package failed: " + err.Error()
				if plan.autoRollback {
					return r.rollbackUpgrade(ctx, hb, run, plan, snapshot, reason)
				}
				return fmt.Errorf("%s; the snapshot %s holds /opt/homebridge as it was", reason, snapshot)
			}
			if plan.pf.Rebuild {
				run.Logf("Rebuilding native modules for Node.js %s", plan.t.nodeTo)
				if err := host.Rebuild(ctx, "", run); err != nil {
					run.Logf("The rebuild failed (%v); the health check decides", err)
				}
			}
			run.Logf("Restarting the Homebridge service")
			if err := host.ServiceRestart(ctx, run); err != nil {
				run.Logf("The restart failed (%v); the package's own restart may have run", err)
			}
		case methodUI:
			run.Logf("Updating Homebridge to %s through the Homebridge UI", plan.t.hbTo)
			if err := withOpTimeout(ctx, func(ctx context.Context) error { return hb.HomebridgeUpdate(ctx, plan.t.hbTo, run) }); err != nil {
				return fmt.Errorf("the update failed: %w", err)
			}
			if _, err := hb.RestartHomebridge(ctx); err != nil {
				return fmt.Errorf("updated, but restarting Homebridge failed: %w; restart it by hand", uiAdminError(err))
			}
		case methodHBService:
			run.Logf("Running hb-service update-node %s (it rebuilds native modules and restarts Homebridge)", plan.t.nodeTo)
			if err := host.UpdateNode(ctx, plan.t.nodeTo, run); err != nil {
				reason := "hb-service update-node failed: " + err.Error()
				if plan.autoRollback {
					return r.rollbackUpgrade(ctx, hb, run, plan, snapshot, reason)
				}
				return fmt.Errorf("%s; check get_node_status", reason)
			}
		default:
			return fmt.Errorf("no way to make this change here (%q)", plan.pf.Method)
		}

		details := map[string]any{"target": plan.target, "method": plan.pf.Method,
			"homebridgeFrom": plan.inst.Homebridge, "homebridgeTo": plan.t.hbTo, "nodeFrom": plan.inst.NodeVersion, "nodeTo": plan.t.nodeTo,
			"forced": plan.force && plan.pf.Verdict == verdictBlock, "safetyBackupId": safety}
		if plan.t.apt != nil {
			details["packageFrom"], details["packageTo"], details["snapshotId"] = plan.inst.AptVersion, plan.t.apt.Version, snapshot
		}
		id, note := r.recordChange(toolOf(plan), changes.Entry{Summary: plan.past(), Kind: plan.changeKind(), JobID: run.ID(), Details: details}, nil)
		run.SetChangeID(id)
		if note != "" {
			run.Logf("%s", note)
		}
		r.recordChange(toolOf(plan), changes.Entry{Summary: "Restarted Homebridge after: " + plan.past(), Kind: changes.KindRestart, JobID: run.ID(),
			Details: map[string]any{"restartingUI": true}}, nil)

		reason := r.upgradeHealth(ctx, hb, run, plan, bridges)
		if reason == "" {
			run.SetNote(fmt.Sprintf("Done; healthy %s after the restart.", r.settle()) + safetyHint(safety))
			return nil
		}
		run.Logf("Unhealthy: %s", reason)
		if !plan.autoRollback {
			return fmt.Errorf("unhealthy after the change: %s; it was left in place (autoRollback is off).%s", reason, safetyHint(safety))
		}
		return r.rollbackUpgrade(ctx, hb, run, plan, snapshot, reason)
	}
}

func toolOf(p upgradePlan) string {
	if p.target == "node" {
		return "upgrade_node"
	}
	return "update_homebridge"
}

// withOpTimeout runs a Homebridge UI package operation with the package
// operation time limit.
func withOpTimeout(ctx context.Context, op func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, pluginOpTimeout)
	defer cancel()
	return op(ctx)
}

// safetyBackup takes an instance backup and returns its id ("" when the
// listing does not show which one is new).
func (r *registry) safetyBackup(ctx context.Context, hb Homebridge) (string, error) {
	before, _ := hb.InstanceBackups(ctx)
	if err := hb.CreateInstanceBackup(ctx); err != nil {
		return "", uiAdminError(err)
	}
	if after, err := hb.InstanceBackups(ctx); err == nil {
		if b := newBackup(before, after); b != nil {
			return b.ID, nil
		}
	}
	return "", nil
}

// upgradeHealth waits for Homebridge, checks the versions it now runs and
// watches it for the settling period. It returns "" when healthy, else
// why not.
func (r *registry) upgradeHealth(ctx context.Context, hb Homebridge, run *jobs.Run, plan upgradePlan, bridges []childBridgeSummary) string {
	run.Logf("Waiting for Homebridge to come up")
	if err := waitUp(ctx, hb, r.upTimeout(), r.healthPoll()); err != nil {
		return err.Error()
	}
	if plan.t.hbTo != "" && (plan.target == "homebridge" || plan.t.apt != nil) {
		if now := homebridgeVersionNow(ctx, hb); now != "" && now != plan.t.hbTo {
			return fmt.Sprintf("Homebridge reports version %s, not %s", now, plan.t.hbTo)
		}
	}
	if plan.t.nodeTo != "" {
		if info, err := hb.ServerInformation(ctx); err == nil {
			if v, _ := info["nodeVersion"].(string); v != "" && strings.TrimPrefix(v, "v") != plan.t.nodeTo {
				return fmt.Sprintf("Homebridge runs on Node.js %s, not %s", v, plan.t.nodeTo)
			}
		}
	}
	return r.watchHealth(ctx, hb, run, restartPlan{homebridge: true, watch: bridges}, logBaseline{}, noLogMatch)
}

// upChildBridges returns the child bridges running now: the ones the
// health watch after a change expects back.
func upChildBridges(ctx context.Context, hb Homebridge) []childBridgeSummary {
	raw, err := hb.ChildBridges(ctx)
	if err != nil {
		return nil
	}
	var out []childBridgeSummary
	for _, b := range summarizeChildBridges(raw) {
		if b.Status != nil && *b.Status == "ok" && !b.ManuallyStopped {
			out = append(out, b)
		}
	}
	return out
}

// rollbackUpgrade puts the previous versions back.
func (r *registry) rollbackUpgrade(ctx context.Context, hb Homebridge, run *jobs.Run, plan upgradePlan, snapshot, reason string) error {
	host := r.opts.Host
	what := ""
	var err error
	switch plan.pf.Method {
	case methodApt:
		if plan.rollbackByReinstall() {
			what = "Rolled back: reinstalled the homebridge apt package " + plan.inst.AptVersion
			run.Logf("Rolling back: installing the homebridge apt package %s", plan.inst.AptVersion)
			if err = host.AptInstall(ctx, plan.inst.AptVersion, run); err == nil {
				if plan.pf.Rebuild {
					if rerr := host.Rebuild(ctx, "", run); rerr != nil {
						run.Logf("The rebuild failed: %v", rerr)
					}
				}
				err = host.ServiceRestart(ctx, run)
			}
			if err != nil && snapshot != "" {
				run.Logf("Reinstalling failed (%v); restoring the snapshot instead", err)
				what = "Rolled back: restored /opt/homebridge from snapshot " + snapshot + " and held the homebridge package"
				err = host.AptRestore(ctx, snapshot, run)
			}
		} else {
			what = "Rolled back: restored /opt/homebridge from snapshot " + snapshot + " and held the homebridge package (apt still lists the newer version; update_homebridge unholds it)"
			run.Logf("Rolling back: restoring snapshot %s", snapshot)
			err = host.AptRestore(ctx, snapshot, run)
		}
	case methodUI:
		what = "Rolled back Homebridge to " + plan.inst.Homebridge
		if plan.inst.Homebridge == "" {
			return fmt.Errorf("unhealthy after the change (%s), and the previous Homebridge version is unknown, so it cannot be rolled back", reason)
		}
		run.Logf("Rolling back: Homebridge %s", plan.inst.Homebridge)
		if err = withOpTimeout(ctx, func(ctx context.Context) error { return hb.HomebridgeUpdate(ctx, plan.inst.Homebridge, run) }); err == nil {
			_, err = hb.RestartHomebridge(ctx)
		}
	case methodHBService:
		what = "Rolled back Node.js to " + plan.inst.NodeVersion
		fv, perr := semver.Parse(plan.inst.NodeVersion)
		floor, _ := semver.Parse(nodeFloor)
		if perr != nil || semver.Compare(fv, floor) < 0 {
			return fmt.Errorf("unhealthy after the change (%s); Node.js %s cannot be put back by hb-service (it installs %s or later only)", reason, orUnknown(plan.inst.NodeVersion), nodeFloor)
		}
		run.Logf("Rolling back: hb-service update-node %s", plan.inst.NodeVersion)
		err = host.UpdateNode(ctx, plan.inst.NodeVersion, run)
	}
	if err != nil {
		return fmt.Errorf("unhealthy after the change (%s), and the rollback failed: %w", reason, err)
	}
	id, _ := r.recordChange(toolOf(plan), changes.Entry{Summary: what + " after a failed health check", Kind: plan.changeKind(), JobID: run.ID(),
		Details: map[string]any{"action": "rollback", "reason": reason, "snapshotId": snapshot}}, nil)
	run.Set("rollbackChangeId", id)
	if err := waitUp(ctx, hb, r.upTimeout(), r.healthPoll()); err != nil {
		return fmt.Errorf("unhealthy after the change (%s); rolled back, but %w", reason, err)
	}
	run.RolledBack(reason)
	run.SetNote(what + ". Check get_homebridge_status and the log before trying again.")
	return nil
}

// rebuildJob is the body of rebuild_plugins.
func (r *registry) rebuildJob(hb Homebridge, name string) jobs.Func {
	return func(ctx context.Context, run *jobs.Run) error {
		what := "every plugin"
		if name != "" {
			what = name
		}
		run.Logf("Rebuilding native modules of %s", what)
		if err := r.opts.Host.Rebuild(ctx, name, run); err != nil {
			return fmt.Errorf("the rebuild failed: %w", err)
		}
		id, note := r.recordChange("rebuild_plugins", changes.Entry{Summary: "Rebuilt native modules of " + what, Kind: changes.KindRebuild, JobID: run.ID(),
			Details: map[string]any{"name": name}}, nil)
		run.SetChangeID(id)
		if note != "" {
			run.Logf("%s", note)
		}
		run.Logf("Restarting Homebridge")
		if _, err := hb.RestartHomebridge(ctx); err != nil {
			run.Logf("Restarting through the Homebridge UI failed (%v); restarting the service", err)
			if err := r.opts.Host.ServiceRestart(ctx, run); err != nil {
				return fmt.Errorf("rebuilt, but the restart failed: %w; restart Homebridge by hand", err)
			}
		}
		r.recordChange("rebuild_plugins", changes.Entry{Summary: "Restarted Homebridge after rebuilding " + what, Kind: changes.KindRestart, JobID: run.ID(),
			Details: map[string]any{"restartingUI": false}}, nil)
		if err := waitUp(ctx, hb, r.upTimeout(), r.healthPoll()); err != nil {
			return fmt.Errorf("rebuilt, but %w", err)
		}
		run.SetNote("Rebuilt and Homebridge is up.")
		return nil
	}
}
