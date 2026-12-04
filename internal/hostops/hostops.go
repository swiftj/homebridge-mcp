// Package hostops runs the privileged host operations of Homebridge and
// Node.js changes through the helper (homebridge-mcp helper <op>, via the
// one sudoers rule; docs/configuration.md#privileged-operations), and reads
// the installed apt package version without privileges.
//
// The helper side is cmd/homebridge-mcp/helper_apt.go and helper_node.go;
// their doc comments say exactly what each operation runs. Every argument
// is checked here before anything runs, and again by the helper.
package hostops

import (
	"context"
	"errors"
	"io"

	"github.com/swiftj/homebridge-mcp/internal/uitoken"
)

// Helper operations.
const (
	OpAptInstall     = "apt-install-homebridge"
	OpAptSnapshot    = "apt-snapshot"
	OpAptRestore     = "apt-restore"
	OpUpdateNode     = "update-node"
	OpRebuild        = "rebuild"
	OpServiceRestart = "service-restart"
)

// MaxOutput is the most helper output read.
const MaxOutput = 1 << 20

// ErrUnsupported is returned (wrapped, with the helper's reason) when the
// helper refuses an operation on this host's layout. The helper's
// refusals of a layout contain "not supported on this host".
var ErrUnsupported = errors.New("this operation is not supported on this host")

// ErrNotInstalled is returned by AptInstalledVersion when the homebridge
// apt package is not installed (or dpkg-query is missing).
var ErrNotInstalled = errors.New("the homebridge apt package is not installed")

// Ops runs host operations.
type Ops struct {
	// Runner runs commands; nil means uitoken.ExecRunner.
	Runner uitoken.Runner
	// Helper is the helper command (the -helper setting, split on
	// spaces); the operation and its arguments are appended. Empty makes
	// every helper operation fail with an error saying so.
	Helper []string
}

// AptInstall installs the homebridge apt package at version (an exact
// stable apt version, aptpkg.ValidVersion), upgrading or downgrading.
func (o *Ops) AptInstall(ctx context.Context, version string, out io.Writer) error {
	panic("not implemented")
}

// AptSnapshot archives /opt/homebridge and returns the snapshot id, the
// last non-empty line of the helper's output.
func (o *Ops) AptSnapshot(ctx context.Context, out io.Writer) (string, error) {
	panic("not implemented")
}

// AptRestore puts back snapshot id (from AptSnapshot) and holds the
// package.
func (o *Ops) AptRestore(ctx context.Context, id string, out io.Writer) error {
	panic("not implemented")
}

// UpdateNode runs hb-service update-node version (exact semver, at least
// 22.12.0), which also rebuilds and restarts Homebridge.
func (o *Ops) UpdateNode(ctx context.Context, version string, out io.Writer) error {
	panic("not implemented")
}

// Rebuild rebuilds native modules: of one plugin when name is set (apt
// layout only), else of every plugin.
func (o *Ops) Rebuild(ctx context.Context, name string, out io.Writer) error {
	panic("not implemented")
}

// ServiceRestart restarts the Homebridge service (systemd or launchd).
func (o *Ops) ServiceRestart(ctx context.Context, out io.Writer) error {
	panic("not implemented")
}

// AptInstalledVersion runs dpkg-query -W -f '${Version}' homebridge
// (no privileges, no helper) and returns the installed version, or
// ErrNotInstalled.
func (o *Ops) AptInstalledVersion(ctx context.Context) (string, error) {
	panic("not implemented")
}

// SnapshotIDValid reports whether id has the form the helper gives
// snapshot ids: "opt-homebridge-<apt version>-<unix seconds>".
func SnapshotIDValid(id string) bool {
	panic("not implemented")
}
