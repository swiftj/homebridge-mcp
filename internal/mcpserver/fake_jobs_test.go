package mcpserver

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/npm"
)

// Phase 8 methods of fakeHomebridge.

func (f *fakeHomebridge) PluginOperation(_ context.Context, op, name, version string, out io.Writer) error {
	if err := f.op("PluginOperation", op, name, version); err != nil {
		return err
	}
	if f.pluginOp != nil {
		if err := f.pluginOp(op, name, version, out); err != nil {
			return err
		}
	} else {
		_, _ = fmt.Fprintf(out, "npm %s %s@%s\n", op, name, version)
	}
	f.applyPluginOp(op, name, version)
	return nil
}

// applyPluginOp updates the plugin list as the operation would.
func (f *fakeHomebridge) applyPluginOp(op, name, version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	plugins := slices.DeleteFunc(slices.Clone(f.plugins), func(m map[string]any) bool { return m["name"] == name })
	if op != "uninstall" {
		plugins = append(plugins, map[string]any{"name": name, "installedVersion": version, "latestVersion": version})
	}
	f.plugins = plugins
}

func (f *fakeHomebridge) RestoreBackup(_ context.Context, backupID string, out io.Writer) error {
	if err := f.op("RestoreBackup", backupID); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "restoring %s\n", backupID)
	return nil
}

func (f *fakeHomebridge) RestartAfterRestore(context.Context) error {
	return f.op("RestartAfterRestore")
}

// fakeNPM implements NPMSource from canned packuments.
type fakeNPM struct {
	mu         sync.Mutex
	packuments map[string]*npm.Packument
	advisories map[string][]npm.Advisory // by name@version
	changelog  string
	downloads  int64
}

func (n *fakeNPM) Packument(_ context.Context, name string) (*npm.Packument, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p, ok := n.packuments[name]
	if !ok {
		return nil, npm.ErrNotFound
	}
	return p, nil
}

func (n *fakeNPM) WeeklyDownloads(context.Context, string) (int64, error) { return n.downloads, nil }

func (n *fakeNPM) Advisories(_ context.Context, name, version string) ([]npm.Advisory, error) {
	return n.advisories[name+"@"+version], nil
}

func (n *fakeNPM) OpenIssues(context.Context, string) (int, bool, error) { return 3, true, nil }

func (n *fakeNPM) Changelog(context.Context, string) (string, bool, error) {
	return n.changelog, n.changelog != "", nil
}

// fakeFallback implements PluginFallback.
type fakeFallback struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeFallback) Install(_ context.Context, name, version string, out io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "install "+name+"@"+version)
	_, _ = fmt.Fprintln(out, "host npm install")
	return nil
}

func (f *fakeFallback) Uninstall(_ context.Context, name string, out io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "uninstall "+name)
	return nil
}

func (f *fakeHomebridge) HomebridgeUpdate(_ context.Context, version string, out io.Writer) error {
	if err := f.op("HomebridgeUpdate", version); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "npm install homebridge@%s\n", version)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.metrics == nil {
		f.metrics = map[hbui.SystemMetric]string{}
	}
	f.metrics[hbui.MetricHomebridgeVersion] = `{"installedVersion":"` + version + `"}`
	return nil
}

func (f *fakeHomebridge) NodeJS(context.Context) (hbui.NodeJSInfo, error) {
	f.record("NodeJS")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nodeJS, nil
}

func (f *fakeHomebridge) UISettings(context.Context) (map[string]any, error) {
	f.record("UISettings")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.uiSettings, f.uiSettingsErr
}
