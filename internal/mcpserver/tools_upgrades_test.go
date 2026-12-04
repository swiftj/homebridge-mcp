package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/aptpkg"
	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/nodedist"
	"github.com/swiftj/homebridge-mcp/internal/npm"
)

// fakeNode is the Node.js release data, with dates around now.
type fakeNode struct{}

func (fakeNode) Releases(context.Context) ([]nodedist.Release, error) {
	return []nodedist.Release{
		{Version: "v25.1.0"},
		{Version: "v24.11.0", LTS: "Krypton"},
		{Version: "v22.20.0", LTS: "Jod"},
		{Version: "v22.12.0", LTS: "Jod"},
		{Version: "v22.11.0", LTS: "Jod"},
		{Version: "v20.19.0", LTS: "Iron"},
	}, nil
}

func (fakeNode) Schedule(context.Context) (map[int]nodedist.Line, error) {
	now := time.Now()
	y := func(years float64) time.Time { return now.Add(time.Duration(years * 365 * 24 * float64(time.Hour))) }
	return map[int]nodedist.Line{
		20: {Major: 20, Codename: "Iron", Start: y(-3), LTS: y(-2.5), Maintenance: y(-1.5), End: y(-0.1)},
		22: {Major: 22, Codename: "Jod", Start: y(-2), LTS: y(-1.5), Maintenance: y(-0.5), End: y(0.5)},
		24: {Major: 24, Codename: "Krypton", Start: y(-1), LTS: y(-0.5), Maintenance: y(0.5), End: y(1.5)},
		25: {Major: 25, Start: y(-0.2), End: y(0.3)},
	}, nil
}

// fakeApt is the apt package releases.
type fakeApt struct{ rels []aptpkg.Release }

func (a fakeApt) Releases(context.Context) ([]aptpkg.Release, error) { return a.rels, nil }

func aptReleases() []aptpkg.Release {
	return []aptpkg.Release{
		{Version: "1.4.0", Node: "24.11.0", Homebridge: "1.9.0", UI: "5.30.2"},
		{Version: "1.3.0", Node: "22.11.0", Homebridge: "1.8.4", UI: "5.30.0"},
	}
}

// fakeHost implements HostOps on a fake Homebridge.
type fakeHost struct {
	mu        sync.Mutex
	calls     []string
	hb        *fakeHomebridge
	installed string
	errs      map[string]error
	// down makes Homebridge report down after a change to this package.
	down string
}

func (h *fakeHost) call(s string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, s)
	return h.errs[strings.Fields(s)[0]]
}

func (h *fakeHost) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

// runs makes Homebridge run these versions.
func (h *fakeHost) runs(node, homebridge string, up bool) {
	f := h.hb
	f.mu.Lock()
	defer f.mu.Unlock()
	info := map[string]any{}
	for k, v := range f.serverInfo {
		info[k] = v
	}
	info["nodeVersion"] = "v" + node
	f.serverInfo = info
	f.metrics[hbui.MetricHomebridgeVersion] = `{"installedVersion":"` + homebridge + `"}`
	status := "up"
	if !up {
		status = "down"
	}
	f.status = map[string]any{"status": status}
}

func (h *fakeHost) AptInstall(_ context.Context, version string, out io.Writer) error {
	if err := h.call("AptInstall " + version); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "apt-get install homebridge=%s\n", version)
	for _, rel := range aptReleases() {
		if rel.Version == version {
			h.runs(rel.Node, rel.Homebridge, version != h.down)
		}
	}
	h.mu.Lock()
	h.installed = version
	h.mu.Unlock()
	return nil
}

func (h *fakeHost) AptSnapshot(_ context.Context, _ io.Writer) (string, error) {
	return "opt-homebridge-1.3.0-1900000000", h.call("AptSnapshot")
}

func (h *fakeHost) AptRestore(_ context.Context, id string, _ io.Writer) error {
	if err := h.call("AptRestore " + id); err != nil {
		return err
	}
	h.runs("22.11.0", "1.8.4", true)
	return nil
}

func (h *fakeHost) UpdateNode(_ context.Context, version string, _ io.Writer) error {
	if err := h.call("UpdateNode " + version); err != nil {
		return err
	}
	h.runs(version, "1.8.4", version != h.down)
	return nil
}

func (h *fakeHost) Rebuild(_ context.Context, name string, _ io.Writer) error {
	return h.call(strings.TrimSpace("Rebuild " + name))
}

func (h *fakeHost) ServiceRestart(context.Context, io.Writer) error { return h.call("ServiceRestart") }

func (h *fakeHost) AptInstalledVersion(context.Context) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.installed == "" {
		return "", errors.New("not installed")
	}
	return h.installed, nil
}

// upgradeHomebridge is a Homebridge on Node.js 22.11.0 and Homebridge
// 1.8.4, installed as kind.
func upgradeHomebridge(t *testing.T, kind string) *fakeHomebridge {
	hb := jobsHomebridge(t)
	switch kind {
	case installApt:
		hb.serverInfo["homebridgeRunningInPackageMode"] = true
		hb.nodeJS = hbui.NodeJSInfo{CurrentVersion: "v22.11.0", InstallPath: "/opt/homebridge/bin", NpmVersion: "10.9.0", Architecture: "arm64"}
	case installDocker:
		hb.serverInfo["homebridgeRunningInDocker"] = true
		hb.nodeJS = hbui.NodeJSInfo{CurrentVersion: "v22.11.0", InstallPath: "/usr/local/bin"}
	case installHBService:
		hb.nodeJS = hbui.NodeJSInfo{CurrentVersion: "v22.11.0", InstallPath: hbServiceNodeDirs(runtime.GOOS)[0]}
	default:
		hb.nodeJS = hbui.NodeJSInfo{CurrentVersion: "v22.11.0", InstallPath: "/home/pi/.nvm/versions/node/v22.11.0/bin"}
	}
	return hb
}

type upgradeSession struct {
	*jobsSession
	host *fakeHost
}

func connectUpgrades(t *testing.T, hb *fakeHomebridge, answer string, withHost bool) *upgradeSession {
	t.Helper()
	host := &fakeHost{hb: hb, installed: "1.3.0"}
	js := connectJobsWith(t, hb, answer, func(o *Options) {
		o.Node = fakeNode{}
		o.Apt = fakeApt{rels: aptReleases()}
		if withHost {
			o.Host = host
		}
	})
	hbPack := &npm.Packument{Name: "homebridge", DistTags: map[string]string{"latest": "1.9.0"}, Versions: map[string]npm.VersionInfo{}, Time: map[string]time.Time{}}
	for _, v := range []string{"1.8.4", "1.9.0"} {
		hbPack.Versions[v] = npm.VersionInfo{Version: v, Engines: map[string]string{"node": "^20.18.0 || ^22.10.0 || ^24.0.0"}}
	}
	js.npm.packuments["homebridge"] = hbPack
	return &upgradeSession{jobsSession: js, host: host}
}

func TestGetNodeStatus(t *testing.T) {
	t.Run("apt", func(t *testing.T) {
		hb := upgradeHomebridge(t, installApt)
		us := connectUpgrades(t, hb, "accept", true)
		var out nodeStatusOutput
		structured(t, call(t, us.cs, "get_node_status", nil), &out)
		if out.Install.Kind != installApt || out.Install.NodeMethod != methodApt || out.Install.HomebridgeMethod != methodApt || out.Install.AptVersion != "1.3.0" {
			t.Errorf("install = %+v", out.Install)
		}
		if out.Current != "22.11.0" || out.LatestInMajor != "22.20.0" || !out.UpdateInMajor || out.LatestLTS != "24.11.0" {
			t.Errorf("out = %+v", out)
		}
		if out.Line == nil || out.Line.Status != "maintenance-lts" || out.Line.Codename != "Jod" || out.LatestLTSLine == nil || out.LatestLTSLine.Status != "active-lts" {
			t.Errorf("lines = %+v %+v", out.Line, out.LatestLTSLine)
		}
		if out.Apt == nil || out.Apt.Newest != "1.4.0" || out.Apt.NewestNode != "24.11.0" || !out.Apt.UpdateAvailable {
			t.Errorf("apt = %+v", out.Apt)
		}
		if out.NpmVersion != "10.9.0" || !strings.Contains(out.RecommendedLabel, "22.20.0") {
			t.Errorf("out = %+v", out)
		}
	})
	t.Run("docker", func(t *testing.T) {
		hb := upgradeHomebridge(t, installDocker)
		us := connectUpgrades(t, hb, "accept", true)
		var out nodeStatusOutput
		structured(t, call(t, us.cs, "get_node_status", nil), &out)
		if out.Install.Kind != installDocker || out.Install.NodeMethod != "" || out.Install.HomebridgeMethod != methodUI || !strings.Contains(out.RecommendedLabel, "image") {
			t.Errorf("out = %+v", out)
		}
	})
	t.Run("no host ops", func(t *testing.T) {
		hb := upgradeHomebridge(t, installHBService)
		us := connectUpgrades(t, hb, "accept", false)
		var out nodeStatusOutput
		structured(t, call(t, us.cs, "get_node_status", nil), &out)
		if out.Install.Kind != installHBService || out.Install.NodeMethod != "" || out.Install.NodeReason != noHostOps {
			t.Errorf("install = %+v", out.Install)
		}
	})
}

func TestUpgradeToolsRegistration(t *testing.T) {
	hb := upgradeHomebridge(t, installOther)
	us := connectUpgrades(t, hb, "accept", false)
	names := toolNames(t, us.cs)
	for _, n := range []string{"get_node_status", "update_homebridge"} {
		if !slices.Contains(names, n) {
			t.Errorf("%s missing", n)
		}
	}
	for _, n := range []string{"upgrade_node", "rebuild_plugins"} {
		if slices.Contains(names, n) {
			t.Errorf("%s registered without host operations", n)
		}
	}
}

func TestCheckUpgradeHost(t *testing.T) {
	t.Run("homebridge with an incompatible plugin", func(t *testing.T) {
		hb := upgradeHomebridge(t, installHBService)
		hb.plugins[0]["engines"] = map[string]any{"homebridge": "~1.8.0", "node": ">=18"}
		us := connectUpgrades(t, hb, "accept", true)
		us.npm.packuments["homebridge-hue"].Versions["1.2.0"] = npm.VersionInfo{Version: "1.2.0", Engines: map[string]string{"homebridge": "^1.9.0"}}
		res := call(t, us.cs, "check_upgrade", map[string]any{"target": "homebridge"})
		var out checkUpgradeOutput
		structured(t, res, &out)
		if out.Verdict != verdictBlock || len(out.IncompatiblePlugins) != 1 || out.Upgrade == nil {
			t.Fatalf("out = %+v\n%s", out, text(res))
		}
		ip := out.IncompatiblePlugins[0]
		if ip.Name != "homebridge-hue" || ip.Installed != "1.0.0" || ip.Requires != "homebridge ~1.8.0" || ip.NewestCompatible != "1.2.0" {
			t.Errorf("incompatible = %+v", ip)
		}
		if out.Upgrade.Method != methodUI || out.Upgrade.HomebridgeTo != "1.9.0" || out.Upgrade.NodeTo != "22.11.0" {
			t.Errorf("upgrade = %+v", out.Upgrade)
		}
	})
	t.Run("node on apt", func(t *testing.T) {
		hb := upgradeHomebridge(t, installApt)
		us := connectUpgrades(t, hb, "accept", true)
		var out checkUpgradeOutput
		structured(t, call(t, us.cs, "check_upgrade", map[string]any{"target": "node", "version": "24"}), &out)
		u := out.Upgrade
		if u == nil || u.Method != methodApt || u.Package == nil || u.Package.To != "1.4.0" || u.NodeTo != "24.11.0" || !u.Rebuild || len(u.AptReleases) != 2 {
			t.Fatalf("upgrade = %+v", u)
		}
		if !strings.Contains(u.Package.Rollback, "back to 1.3.0") {
			t.Errorf("rollback = %q", u.Package.Rollback)
		}
	})
	t.Run("node line no package brings", func(t *testing.T) {
		hb := upgradeHomebridge(t, installApt)
		us := connectUpgrades(t, hb, "accept", true)
		res := call(t, us.cs, "check_upgrade", map[string]any{"target": "node", "version": "25"})
		if !res.IsError || !strings.Contains(text(res), "no stable homebridge apt package brings Node.js 25") || !strings.Contains(text(res), "1.4.0 (Node.js 24.11.0") {
			t.Errorf("res = %s", text(res))
		}
	})
	t.Run("node in docker", func(t *testing.T) {
		hb := upgradeHomebridge(t, installDocker)
		us := connectUpgrades(t, hb, "accept", true)
		wantError(t, call(t, us.cs, "check_upgrade", map[string]any{"target": "node"}),
			"Error checking upgrade: Node.js cannot be changed here: in Docker, Node.js comes with the image; pull a newer image instead")
	})
}

func TestUpdateHomebridgeUI(t *testing.T) {
	hb := upgradeHomebridge(t, installHBService)
	us := connectUpgrades(t, hb, "accept", true)
	res := call(t, us.cs, "update_homebridge", nil)
	out := jobOf(t, res)
	if res.IsError || out.Status != "succeeded" || out.Kind != "homebridge_update" || out.Change == "" {
		t.Fatalf("out = %+v\n%s", out, text(res))
	}
	want := []string{"CreateInstanceBackup", "HomebridgeUpdate 1.9.0", "RestartHomebridge"}
	if got := opNames(hb); !slices.Equal(got, want) {
		t.Errorf("ops = %q, want %q", got, want)
	}
	if len(us.asked) != 1 || !strings.Contains(us.asked[0], "Update Homebridge from 1.8.4 to 1.9.0, then restart Homebridge") {
		t.Errorf("asked = %q", us.asked)
	}
	if got := kinds(us.history); !slices.Equal(got, []changes.Kind{changes.KindHomebridge, changes.KindRestart}) {
		t.Errorf("history = %v", got)
	}
	if e := us.history.all()[0]; e.Tool != "update_homebridge" || e.Summary != "Updated Homebridge from 1.8.4 to 1.9.0" || e.Undoable {
		t.Errorf("entry = %+v", e)
	}
	if len(us.host.got()) != 0 {
		t.Errorf("host calls = %q", us.host.got())
	}
	wantError(t, call(t, us.cs, "update_homebridge", map[string]any{"version": "1.9.0"}), "Error updating Homebridge: Homebridge is already at 1.9.0")
}

func TestUpgradeNodeApt(t *testing.T) {
	t.Run("dry run", func(t *testing.T) {
		hb := upgradeHomebridge(t, installApt)
		us := connectUpgrades(t, hb, "accept", true)
		out := jobOf(t, call(t, us.cs, "upgrade_node", map[string]any{"dryRun": true}))
		if out.Status != statusDryRun || !strings.Contains(out.Note, "homebridge apt package 1.4.0") || len(us.asked) != 0 || len(us.host.got()) != 0 {
			t.Errorf("out = %+v", out)
		}
	})
	t.Run("succeeds", func(t *testing.T) {
		hb := upgradeHomebridge(t, installApt)
		us := connectUpgrades(t, hb, "accept", true)
		res := call(t, us.cs, "upgrade_node", nil)
		out := jobOf(t, res)
		if res.IsError || out.Status != "succeeded" || out.Kind != "node_upgrade" {
			t.Fatalf("out = %+v\n%s", out, text(res))
		}
		want := []string{"AptSnapshot", "AptInstall 1.4.0", "Rebuild", "ServiceRestart"}
		if got := us.host.got(); !slices.Equal(got, want) {
			t.Errorf("host = %q, want %q", got, want)
		}
		if len(us.asked) != 1 || !strings.Contains(us.asked[0], "Change Node.js from 22.11.0 to 24.11.0 by installing the homebridge apt package 1.4.0") ||
			!strings.Contains(us.asked[0], "The Homebridge UI restarts too") {
			t.Errorf("asked = %q", us.asked)
		}
		e := us.history.all()[0]
		if e.Kind != changes.KindNode || e.Details["packageTo"] != "1.4.0" || e.Details["snapshotId"] != "opt-homebridge-1.3.0-1900000000" {
			t.Errorf("entry = %+v", e)
		}
	})
	t.Run("rolls back by reinstalling", func(t *testing.T) {
		hb := upgradeHomebridge(t, installApt)
		us := connectUpgrades(t, hb, "accept", true)
		us.host.down = "1.4.0"
		out := jobOf(t, call(t, us.cs, "upgrade_node", nil))
		if out.Status != "rolled_back" || !strings.Contains(out.Note, "reinstalled the homebridge apt package 1.3.0") {
			t.Fatalf("out = %+v", out)
		}
		want := []string{"AptSnapshot", "AptInstall 1.4.0", "Rebuild", "ServiceRestart", "AptInstall 1.3.0", "Rebuild", "ServiceRestart"}
		if got := us.host.got(); !slices.Equal(got, want) {
			t.Errorf("host = %q, want %q", got, want)
		}
		if got := kinds(us.history); !slices.Equal(got, []changes.Kind{changes.KindNode, changes.KindRestart, changes.KindNode}) {
			t.Errorf("history = %v", got)
		}
	})
	t.Run("install fails, snapshot restored", func(t *testing.T) {
		hb := upgradeHomebridge(t, installApt)
		us := connectUpgrades(t, hb, "accept", true)
		us.host.errs = map[string]error{"AptInstall": errors.New("dpkg error")}
		out := jobOf(t, call(t, us.cs, "upgrade_node", nil))
		if out.Status != "rolled_back" || !strings.Contains(out.Note, "restored /opt/homebridge from snapshot") {
			t.Fatalf("out = %+v", out)
		}
		want := []string{"AptSnapshot", "AptInstall 1.4.0", "AptInstall 1.3.0", "AptRestore opt-homebridge-1.3.0-1900000000"}
		if got := us.host.got(); !slices.Equal(got, want) {
			t.Errorf("host = %q, want %q", got, want)
		}
	})
	t.Run("snapshot fails, nothing changes", func(t *testing.T) {
		hb := upgradeHomebridge(t, installApt)
		us := connectUpgrades(t, hb, "accept", true)
		us.host.errs = map[string]error{"AptSnapshot": errors.New("no space")}
		res := call(t, us.cs, "upgrade_node", nil)
		out := jobOf(t, res)
		if !res.IsError || out.Status != "failed" || !strings.Contains(out.Error, "nothing was changed") {
			t.Fatalf("out = %+v", out)
		}
		if got := us.host.got(); !slices.Equal(got, []string{"AptSnapshot"}) {
			t.Errorf("host = %q", got)
		}
	})
}

func TestUpgradeNodeHBService(t *testing.T) {
	t.Run("succeeds", func(t *testing.T) {
		hb := upgradeHomebridge(t, installHBService)
		us := connectUpgrades(t, hb, "accept", true)
		out := jobOf(t, call(t, us.cs, "upgrade_node", map[string]any{"version": "22"}))
		if out.Status != "succeeded" {
			t.Fatalf("out = %+v", out)
		}
		if got := us.host.got(); !slices.Equal(got, []string{"UpdateNode 22.20.0"}) {
			t.Errorf("host = %q", got)
		}
	})
	t.Run("below the floor is blocked", func(t *testing.T) {
		hb := upgradeHomebridge(t, installHBService)
		hb.serverInfo["nodeVersion"] = "v22.12.0"
		us := connectUpgrades(t, hb, "accept", true)
		res := call(t, us.cs, "upgrade_node", map[string]any{"version": "22.11.0"})
		if !res.IsError || !strings.Contains(text(res), "the preflight blocks this change") || !strings.Contains(text(res), "22.12.0 or later") {
			t.Errorf("res = %s", text(res))
		}
	})
	t.Run("no rollback below the floor", func(t *testing.T) {
		hb := upgradeHomebridge(t, installHBService)
		us := connectUpgrades(t, hb, "accept", true)
		us.host.down = "22.20.0"
		res := call(t, us.cs, "upgrade_node", map[string]any{"version": "22"})
		out := jobOf(t, res)
		if out.Status != "failed" || !strings.Contains(out.Error, "cannot be put back by hb-service") {
			t.Fatalf("out = %+v", out)
		}
	})
}

func TestRebuildPlugins(t *testing.T) {
	hb := upgradeHomebridge(t, installApt)
	us := connectUpgrades(t, hb, "accept", true)
	out := jobOf(t, call(t, us.cs, "rebuild_plugins", map[string]any{"name": "homebridge-hue"}))
	if out.Status != "succeeded" || out.Kind != "rebuild" {
		t.Fatalf("out = %+v", out)
	}
	if got := us.host.got(); !slices.Equal(got, []string{"Rebuild homebridge-hue"}) {
		t.Errorf("host = %q", got)
	}
	if got := opNames(hb); !slices.Equal(got, []string{"RestartHomebridge"}) {
		t.Errorf("ops = %q", got)
	}
	if got := kinds(us.history); !slices.Equal(got, []changes.Kind{changes.KindRebuild, changes.KindRestart}) {
		t.Errorf("history = %v", got)
	}
	wantError(t, call(t, us.cs, "rebuild_plugins", map[string]any{"name": "../x"}), `Error rebuilding plugins: "../x" is not a valid plugin name`)
}
