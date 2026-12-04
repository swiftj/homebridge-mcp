// Package hostnpm is the host fallback for plugin jobs (docs/services.md,
// Job runner): when the Homebridge UI is unreachable, plugins are installed
// and removed by running npm on the host through the privileged helper
// (homebridge-mcp helper npm-install|npm-uninstall), as the UI would.
//
// The helper side (cmd/homebridge-mcp, helper_npm.go) supports only the
// official apt package layout on Linux: storage /var/lib/homebridge with
// its package.json, npm and node in /opt/homebridge/bin, service user
// "homebridge". It runs, as that user, in /var/lib/homebridge:
//
//	/opt/homebridge/bin/npm install --omit=dev --save <name>@<version>
//	/opt/homebridge/bin/npm uninstall --save <name>
//
// with PATH=/opt/homebridge/bin:/usr/bin:/bin, HOME=/var/lib/homebridge and
// no other environment, stdout and stderr together, killed after 30
// minutes. Anything else is refused with the reason.
package hostnpm

import (
	"context"
	"errors"
	"io"

	"github.com/swiftj/homebridge-mcp/internal/uitoken"
)

// MaxOutput is the most helper output read.
const MaxOutput = 1 << 20

// ErrUnsupported is returned (wrapped, with the helper's reason) when the
// helper refuses the layout.
var ErrUnsupported = errors.New("the npm fallback supports only the official apt package layout on Linux")

// Fallback runs npm through the helper.
type Fallback struct {
	// Runner runs the helper; nil means uitoken.ExecRunner.
	Runner uitoken.Runner
	// Helper is the helper command, such as
	// ["sudo", "-n", "/usr/local/bin/homebridge-mcp", "helper"]
	// (the -helper setting, split on spaces); the operation and its
	// arguments are appended.
	Helper []string
}

// Install installs name at version, an exact semver version (dist-tags are
// resolved before), copying the helper's output to out. name must pass
// hbui.ValidPluginName and version semver.Parse, checked before anything
// runs (the helper checks again).
func (f *Fallback) Install(ctx context.Context, name, version string, out io.Writer) error {
	panic("not implemented")
}

// Uninstall removes name, copying the helper's output to out.
func (f *Fallback) Uninstall(ctx context.Context, name string, out io.Writer) error {
	panic("not implemented")
}
