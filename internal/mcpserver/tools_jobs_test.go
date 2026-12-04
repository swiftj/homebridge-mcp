package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/jobs"
	"github.com/swiftj/homebridge-mcp/internal/npm"
)

// jobsSession is an admin session with jobs, a fake npm and quick timing.
type jobsSession struct {
	*opsSession
	hb      *fakeHomebridge
	npm     *fakeNPM
	runner  *jobs.Runner
	history *memoryChanges
	fb      *fakeFallback
}

func jobsHomebridge(t *testing.T) *fakeHomebridge {
	hb := opsHomebridge()
	hb.childBridges[0]["pid"] = float64(100)
	hb.status = map[string]any{"status": "up"}
	hb.serverInfo = map[string]any{"nodeVersion": "v22.11.0", "homebridgeStoragePath": t.TempDir()}
	hb.metrics = map[hbui.SystemMetric]string{metricHomebridgeVersion: `{"installedVersion":"1.8.4"}`}
	hb.plugins = []map[string]any{
		{"name": "homebridge-hue", "installedVersion": "1.0.0", "latestVersion": "1.1.0", "updateAvailable": true, "verifiedPlugin": true},
	}
	hb.aliases = map[string]hbui.PluginAlias{
		"homebridge-hue":  {PluginAlias: "Hue", PluginType: "platform"},
		"homebridge-ring": {PluginAlias: "Ring", PluginType: "platform"},
	}
	hb.config = json.RawMessage(`{"bridge":{"name":"Homebridge","username":"0E:00:00:00:00:01","port":51826,"pin":"031-45-154"},` +
		`"platforms":[{"platform":"Hue","name":"Hue","_bridge":{"username":"0E:11:22:33:44:55","port":51900}}]}`)
	return hb
}

func jobsNPM() *fakeNPM {
	when := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	pack := func(name string, versions ...string) *npm.Packument {
		p := &npm.Packument{Name: name, DistTags: map[string]string{"latest": versions[len(versions)-1]},
			Versions: map[string]npm.VersionInfo{}, Time: map[string]time.Time{}, Repository: "https://github.com/example/" + name}
		for _, v := range versions {
			p.Versions[v] = npm.VersionInfo{Version: v, Engines: map[string]string{"node": "^20 || ^22", "homebridge": "^1.8.0 || ^2.0.0-beta.0"}}
			p.Time[v] = when
		}
		return p
	}
	return &fakeNPM{packuments: map[string]*npm.Packument{
		"homebridge-hue":  pack("homebridge-hue", "1.0.0", "1.1.0"),
		"homebridge-ring": pack("homebridge-ring", "2.0.0"),
	}, downloads: 1234}
}

func connectJobs(t *testing.T, hb *fakeHomebridge, answer string) *jobsSession {
	t.Helper()
	return connectJobsWith(t, hb, answer, nil)
}

// connectJobsWith is connectJobs with options changed by set.
func connectJobsWith(t *testing.T, hb *fakeHomebridge, answer string, set func(*Options)) *jobsSession {
	t.Helper()
	runner, err := jobs.Open(t.TempDir(), jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { runner.Close(5 * time.Second) })
	js := &jobsSession{opsSession: &opsSession{}, hb: hb, npm: jobsNPM(), runner: runner, history: &memoryChanges{}, fb: &fakeFallback{}}
	var elicit func(*mcp.ElicitRequest) string
	if answer != "" {
		elicit = func(req *mcp.ElicitRequest) string {
			js.asked = append(js.asked, req.Params.Message)
			return answer
		}
	}
	opts := Options{
		Principal:      auth.Principal{Name: "admin-token", Scope: auth.ScopeAdmin},
		Elicitation:    true,
		Changes:        js.history,
		Jobs:           runner,
		NPM:            js.npm,
		PluginFallback: js.fb,
		Settle:         60 * time.Millisecond,
		HealthPoll:     10 * time.Millisecond,
		JobWait:        5 * time.Second,
		UpTimeout:      300 * time.Millisecond,
	}
	if set != nil {
		set(&opts)
	}
	js.cs = connectPolicy(t, New("test", hb, opts), elicit)
	return js
}

func kinds(h *memoryChanges) []changes.Kind {
	var out []changes.Kind
	for _, e := range h.all() {
		out = append(out, e.Kind)
	}
	return out
}

func opNames(hb *fakeHomebridge) []string {
	var out []string
	for _, op := range hb.writeOps() {
		s := op.Method
		for _, a := range op.Args {
			s += " " + a.(string)
		}
		out = append(out, s)
	}
	return out
}

func jobOf(t *testing.T, res *mcp.CallToolResult) jobResult {
	t.Helper()
	var out jobResult
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil || res.StructuredContent == nil {
		t.Fatalf("no structured content: %s", text(res))
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUpdatePluginRestartsChildBridge(t *testing.T) {
	hb := jobsHomebridge(t)
	js := connectJobs(t, hb, "accept")
	res := call(t, js.cs, "update_plugin", map[string]any{"name": "homebridge-hue"})
	out := jobOf(t, res)
	if res.IsError || out.Status != "succeeded" || out.Action != "update" || out.Name != "homebridge-hue" || out.Change == "" || out.JobID == "" {
		t.Fatalf("out = %+v\n%s", out, text(res))
	}
	if !strings.Contains(out.Note, "healthy") || !strings.Contains(out.Output, "npm update homebridge-hue@1.1.0") {
		t.Errorf("note %q output %q", out.Note, out.Output)
	}
	if !strings.Contains(text(res), "untrusted") {
		t.Errorf("text is not wrapped: %s", text(res))
	}
	if len(js.asked) != 1 || !strings.Contains(js.asked[0], "Update homebridge-hue from 1.0.0 to 1.1.0, then restart its child bridge") {
		t.Errorf("asked = %q", js.asked)
	}
	want := []string{"PluginOperation update homebridge-hue 1.1.0", "ChildBridge restart 0E:11:22:33:44:55"}
	if got := opNames(hb); !slices.Equal(got, want) {
		t.Errorf("ops = %q, want %q", got, want)
	}
	if got := kinds(js.history); !slices.Equal(got, []changes.Kind{changes.KindPlugin, changes.KindChildBridge}) {
		t.Errorf("history = %v", got)
	}
	e := js.history.all()[0]
	if e.ID != out.Change || e.JobID != out.JobID || e.Tool != "update_plugin" || e.Undoable || e.Summary != "Updated homebridge-hue from 1.0.0 to 1.1.0" {
		t.Errorf("entry = %+v", e)
	}

	// The job tools read it back.
	got := jobOf(t, call(t, js.cs, "get_plugin_job", map[string]any{"jobId": out.JobID}))
	if got.Status != "succeeded" || got.By != "admin-token" || got.Preflight == nil {
		t.Errorf("get_plugin_job = %+v", got)
	}
	var list jobList
	structured(t, call(t, js.cs, "list_jobs", map[string]any{"status": "succeeded"}), &list)
	if list.Total != 1 || len(list.Jobs) != 1 || list.Jobs[0].JobID != out.JobID || list.Jobs[0].Output != "" {
		t.Errorf("list = %+v", list)
	}
	wantError(t, call(t, js.cs, "get_job", map[string]any{"jobId": "nope"}), `Error reading job: no job "nope" (finished jobs are kept for 7 days)`)
}

func TestUpdatePluginDryRun(t *testing.T) {
	hb := jobsHomebridge(t)
	js := connectJobs(t, hb, "accept")
	out := jobOf(t, call(t, js.cs, "update_plugin", map[string]any{"name": "homebridge-hue", "dryRun": true}))
	if out.Status != statusDryRun || out.JobID != "" || !strings.Contains(out.Note, "verdict is ok") {
		t.Errorf("out = %+v", out)
	}
	pf, _ := out.Preflight.(map[string]any)
	if pf["verdict"] != verdictOK || pf["to"] != "1.1.0" || pf["from"] != "1.0.0" {
		t.Errorf("preflight = %v", pf)
	}
	if ops := hb.writeOps(); len(ops) != 0 || len(js.asked) != 0 {
		t.Errorf("dry run changed something: %v %q", ops, js.asked)
	}
}

func TestInstallPlugin(t *testing.T) {
	t.Run("unconfigured: no restart", func(t *testing.T) {
		hb := jobsHomebridge(t)
		js := connectJobs(t, hb, "accept")
		out := jobOf(t, call(t, js.cs, "install_plugin", map[string]any{"name": "homebridge-ring"}))
		if out.Status != "succeeded" || !strings.Contains(out.Note, "no config blocks") {
			t.Fatalf("out = %+v", out)
		}
		if got := opNames(hb); !slices.Equal(got, []string{"PluginOperation install homebridge-ring 2.0.0"}) {
			t.Errorf("ops = %q", got)
		}
		if got := kinds(js.history); !slices.Equal(got, []changes.Kind{changes.KindPlugin}) {
			t.Errorf("history = %v", got)
		}
	})
	t.Run("blocked by an advisory", func(t *testing.T) {
		hb := jobsHomebridge(t)
		js := connectJobs(t, hb, "accept")
		js.npm.advisories = map[string][]npm.Advisory{"homebridge-ring@2.0.0": {{ID: 1, Title: "RCE", Severity: "critical"}}}
		res := call(t, js.cs, "install_plugin", map[string]any{"name": "homebridge-ring"})
		if !res.IsError || !strings.Contains(text(res), "the preflight blocks this change") || len(hb.writeOps()) != 0 {
			t.Fatalf("res = %s", text(res))
		}
		out := jobOf(t, call(t, js.cs, "install_plugin", map[string]any{"name": "homebridge-ring", "force": true}))
		if out.Status != "succeeded" || len(js.asked) != 1 || !strings.Contains(js.asked[0], "FORCED past a block") {
			t.Errorf("forced: out = %+v asked %q", out, js.asked)
		}
		if d := js.history.all()[0].Details; d["forced"] != true {
			t.Errorf("details = %v", d)
		}
	})
	t.Run("reserved and unknown", func(t *testing.T) {
		js := connectJobs(t, jobsHomebridge(t), "accept")
		for _, name := range []string{"homebridge-config-ui-x", "homebridge"} {
			if res := call(t, js.cs, "install_plugin", map[string]any{"name": name}); !res.IsError {
				t.Errorf("%s: %s", name, text(res))
			}
		}
		wantError(t, call(t, js.cs, "install_plugin", map[string]any{"name": "homebridge-nothing"}),
			"Error installing plugin: there is no package homebridge-nothing on npm")
	})
	t.Run("declined", func(t *testing.T) {
		hb := jobsHomebridge(t)
		js := connectJobs(t, hb, "decline")
		res := call(t, js.cs, "install_plugin", map[string]any{"name": "homebridge-ring"})
		if !strings.HasPrefix(text(res), "Not run") || len(hb.writeOps()) != 0 {
			t.Errorf("res = %s ops %v", text(res), hb.writeOps())
		}
	})
}

func TestUpdatePluginRollsBack(t *testing.T) {
	setup := func(t *testing.T) *fakeHomebridge {
		hb := jobsHomebridge(t)
		// Not in a child bridge: Homebridge restarts, and never comes up.
		hb.config = json.RawMessage(`{"bridge":{},"platforms":[{"platform":"Hue","name":"Hue"}]}`)
		hb.statusFunc = func() map[string]any { return map[string]any{"status": "down"} }
		return hb
	}
	t.Run("auto", func(t *testing.T) {
		hb := setup(t)
		js := connectJobs(t, hb, "accept")
		res := call(t, js.cs, "update_plugin", map[string]any{"name": "homebridge-hue"})
		out := jobOf(t, res)
		if out.Status != "rolled_back" || !strings.Contains(out.Error, "Homebridge was not up") || !strings.Contains(out.Note, "Rolled back homebridge-hue to 1.0.0") {
			t.Fatalf("out = %+v", out)
		}
		want := []string{"PluginOperation update homebridge-hue 1.1.0", "RestartHomebridge", "PluginOperation update homebridge-hue 1.0.0", "RestartHomebridge"}
		if got := opNames(hb); !slices.Equal(got, want) {
			t.Errorf("ops = %q", got)
		}
		if got := kinds(js.history); !slices.Equal(got, []changes.Kind{changes.KindPlugin, changes.KindRestart, changes.KindPlugin, changes.KindRestart}) {
			t.Errorf("history = %v", got)
		}
	})
	t.Run("off", func(t *testing.T) {
		hb := setup(t)
		js := connectJobs(t, hb, "accept")
		res := call(t, js.cs, "update_plugin", map[string]any{"name": "homebridge-hue", "autoRollback": false})
		out := jobOf(t, res)
		if !res.IsError || out.Status != "failed" || !strings.Contains(out.Error, "update_plugin homebridge-hue version 1.0.0") {
			t.Fatalf("out = %+v", out)
		}
	})
	t.Run("child bridge crash loop", func(t *testing.T) {
		hb := jobsHomebridge(t)
		pid := 100.0
		var calls int
		js := connectJobs(t, hb, "accept")
		// Every poll sees a new process.
		hb.statusFunc = func() map[string]any {
			hb.mu.Lock()
			calls++
			hb.childBridges = []map[string]any{{"username": "0E:11:22:33:44:55", "name": "Hue", "plugin": "homebridge-hue", "status": "ok", "pid": pid + float64(calls)}}
			hb.mu.Unlock()
			return map[string]any{"status": "up"}
		}
		out := jobOf(t, call(t, js.cs, "update_plugin", map[string]any{"name": "homebridge-hue"}))
		if out.Status != "rolled_back" || !strings.Contains(out.Error, "crash loop") {
			t.Fatalf("out = %+v", out)
		}
	})
}

func TestUninstallPlugin(t *testing.T) {
	hb := jobsHomebridge(t)
	js := connectJobs(t, hb, "accept")
	out := jobOf(t, call(t, js.cs, "uninstall_plugin", map[string]any{"name": "homebridge-hue"}))
	if out.Status != "succeeded" || !strings.Contains(out.Note, "patch_config") || !strings.Contains(out.Note, "not restarted") {
		t.Fatalf("out = %+v", out)
	}
	if got := opNames(hb); !slices.Equal(got, []string{"PluginOperation uninstall homebridge-hue "}) {
		t.Errorf("ops = %q", got)
	}
	if res := call(t, js.cs, "uninstall_plugin", map[string]any{"name": "homebridge-hue", "version": "1.0.0"}); !res.IsError {
		t.Errorf("version accepted: %s", text(res))
	}
	wantError(t, call(t, js.cs, "uninstall_plugin", map[string]any{"name": "homebridge-hue"}), "Error uninstalling plugin: homebridge-hue is not installed")
}

func TestPluginJobFallback(t *testing.T) {
	hb := jobsHomebridge(t)
	hb.opErr = map[string]error{"PluginOperation": errors.New("dial tcp 127.0.0.1:8581: connection refused")}
	js := connectJobs(t, hb, "accept")
	out := jobOf(t, call(t, js.cs, "update_plugin", map[string]any{"name": "homebridge-hue"}))
	if out.Status != "succeeded" || !strings.Contains(out.Note, "npm on the host") || !strings.Contains(out.Output, "host npm install") {
		t.Fatalf("out = %+v", out)
	}
	if !slices.Equal(js.fb.calls, []string{"install homebridge-hue@1.1.0"}) {
		t.Errorf("fallback calls = %q", js.fb.calls)
	}

	t.Run("not on a UI failure", func(t *testing.T) {
		hb := jobsHomebridge(t)
		hb.opErr = map[string]error{"PluginOperation": &hbui.OperationError{Op: "update", Message: "npm ERR! 404"}}
		js := connectJobs(t, hb, "accept")
		res := call(t, js.cs, "update_plugin", map[string]any{"name": "homebridge-hue"})
		out := jobOf(t, res)
		if !res.IsError || out.Status != "failed" || !strings.Contains(out.Error, "npm ERR! 404") || len(js.fb.calls) != 0 {
			t.Errorf("out = %+v, fallback %q", out, js.fb.calls)
		}
	})
}

func TestPluginJobBusyAndNoWait(t *testing.T) {
	hb := jobsHomebridge(t)
	release := make(chan struct{})
	hb.pluginOp = func(_, _, _ string, out io.Writer) error {
		<-release
		return nil
	}
	js := connectJobs(t, hb, "accept")
	first := jobOf(t, call(t, js.cs, "install_plugin", map[string]any{"name": "homebridge-ring", "wait": false}))
	if first.Status != "running" || first.JobID == "" || !strings.Contains(first.Note, "get_job") {
		t.Fatalf("first = %+v", first)
	}
	res := call(t, js.cs, "update_plugin", map[string]any{"name": "homebridge-hue"})
	if !res.IsError || !strings.Contains(text(res), first.JobID) {
		t.Errorf("second = %s", text(res))
	}
	close(release)
	j, err := js.runner.Wait(context.Background(), first.JobID, 5*time.Second)
	if err != nil || j.Status != jobs.StatusSucceeded {
		t.Errorf("job = %+v, %v", j, err)
	}
}

func TestCheckUpgrade(t *testing.T) {
	hb := jobsHomebridge(t)
	js := connectJobs(t, hb, "")
	js.npm.changelog = "# Changelog\n\n## 1.1.0\n\n- BREAKING: drops the old API\n\n## 1.0.0\n\n- first\n"
	var out checkUpgradeOutput
	structured(t, call(t, js.cs, "check_upgrade", map[string]any{"target": "plugin", "name": "homebridge-hue"}), &out)
	if out.Verdict != verdictWarn || !strings.Contains(out.BreakingChanges, "drops the old API") {
		t.Errorf("out = %+v", out)
	}
	structured(t, call(t, js.cs, "check_upgrade", map[string]any{"target": "plugin", "name": "all"}), &out)
	if len(out.Plugins) != 1 || out.Plugins[0].Name != "homebridge-hue" || len(out.Checks) != 1 || out.Checks[0].Check != "homebridge-hue" {
		t.Errorf("all = %+v", out)
	}
	if res := call(t, js.cs, "check_upgrade", map[string]any{"target": "node"}); !res.IsError || !strings.Contains(text(res), "Node.js cannot be changed here") {
		t.Errorf("node = %s", text(res))
	}
	if ops := hb.writeOps(); len(ops) != 0 {
		t.Errorf("ops = %v", ops)
	}
}

func TestGetPluginTrust(t *testing.T) {
	js := connectJobs(t, jobsHomebridge(t), "")
	var out trustOutput
	res := call(t, js.cs, "get_plugin_trust", map[string]any{"pluginName": "homebridge-ring"})
	structured(t, res, &out)
	if out.Name != "homebridge-ring" || deref(out.LatestVersion) != "2.0.0" || out.WeeklyDownloads == nil || *out.WeeklyDownloads != 1234 || out.Summary == "" {
		t.Errorf("out = %+v", out)
	}
	if !strings.Contains(text(res), "untrusted") {
		t.Errorf("text = %s", text(res))
	}
}

func TestRestoreBackup(t *testing.T) {
	hb := jobsHomebridge(t)
	js := connectJobs(t, hb, "accept")
	dry := jobOf(t, call(t, js.cs, "restore_backup", map[string]any{"backupId": "inst.1700000000000", "dryRun": true}))
	if dry.Status != statusDryRun || len(hb.writeOps()) != 0 {
		t.Fatalf("dry = %+v", dry)
	}
	wantError(t, call(t, js.cs, "restore_backup", map[string]any{"backupId": "inst.1"}),
		`Error restoring backup: no instance backup "inst.1"; list_backups lists them`)

	out := jobOf(t, call(t, js.cs, "restore_backup", map[string]any{"backupId": "inst.1700000000000"}))
	if out.Status != "succeeded" || out.Change == "" || !strings.Contains(out.Note, "restore_backup inst.1900000000001") {
		t.Fatalf("out = %+v", out)
	}
	want := []string{"CreateInstanceBackup", "RestoreBackup inst.1700000000000", "RestartAfterRestore"}
	if got := opNames(hb); !slices.Equal(got, want) {
		t.Errorf("ops = %q", got)
	}
	if got := kinds(js.history); !slices.Equal(got, []changes.Kind{changes.KindRestore, changes.KindRestart}) {
		t.Errorf("history = %v", got)
	}
	if len(js.asked) != 1 || !strings.Contains(js.asked[0], "Restore instance backup inst.1700000000000") {
		t.Errorf("asked = %q", js.asked)
	}
}

func TestJobToolsNeedJobs(t *testing.T) {
	cs := connect(t, &fakeHomebridge{})
	names := toolNames(t, cs)
	for _, n := range []string{"get_job", "list_jobs", "install_plugin", "restore_backup", "check_upgrade", "get_plugin_trust"} {
		if slices.Contains(names, n) {
			t.Errorf("%s registered without jobs or npm", n)
		}
	}
}
