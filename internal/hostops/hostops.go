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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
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

// unsupportedMarker is in every layout refusal of the helper.
const unsupportedMarker = "not supported on this host"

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
	if !validAptVersion(version) {
		return fmt.Errorf("hostops: %q is not a stable homebridge apt version", version)
	}
	_, err := o.run(ctx, out, OpAptInstall, version)
	return err
}

// AptSnapshot archives /opt/homebridge and returns the snapshot id, the
// last non-empty line of the helper's output.
func (o *Ops) AptSnapshot(ctx context.Context, out io.Writer) (string, error) {
	output, err := o.run(ctx, out, OpAptSnapshot)
	if err != nil {
		return "", err
	}
	id := lastLine(output)
	if !SnapshotIDValid(id) {
		return "", fmt.Errorf("hostops: %s: the helper's last line is not a snapshot id: %q", OpAptSnapshot, truncate(id, 200))
	}
	return id, nil
}

// AptRestore puts back snapshot id (from AptSnapshot) and holds the
// package.
func (o *Ops) AptRestore(ctx context.Context, id string, out io.Writer) error {
	if !SnapshotIDValid(id) {
		return fmt.Errorf("hostops: %q is not a snapshot id", truncate(id, 200))
	}
	_, err := o.run(ctx, out, OpAptRestore, id)
	return err
}

// UpdateNode runs hb-service update-node version (exact semver, at least
// 22.12.0), which also rebuilds and restarts Homebridge.
func (o *Ops) UpdateNode(ctx context.Context, version string, out io.Writer) error {
	if err := checkNodeVersion(version); err != nil {
		return err
	}
	_, err := o.run(ctx, out, OpUpdateNode, version)
	return err
}

// Rebuild rebuilds native modules: of one plugin when name is set (apt
// layout only), else of every plugin.
func (o *Ops) Rebuild(ctx context.Context, name string, out io.Writer) error {
	if name == "" {
		_, err := o.run(ctx, out, OpRebuild)
		return err
	}
	if err := checkPluginName(name); err != nil {
		return err
	}
	_, err := o.run(ctx, out, OpRebuild, name)
	return err
}

// ServiceRestart restarts the Homebridge service (systemd or launchd).
func (o *Ops) ServiceRestart(ctx context.Context, out io.Writer) error {
	_, err := o.run(ctx, out, OpServiceRestart)
	return err
}

// dpkgQuery is the command AptInstalledVersion runs.
var dpkgQuery = []string{"dpkg-query", "-W", "-f", "${Version}", "homebridge"}

// maxDpkgOutput is the most dpkg-query output read.
const maxDpkgOutput = 4096

// AptInstalledVersion runs dpkg-query -W -f '${Version}' homebridge
// (no privileges, no helper) and returns the installed version, or
// ErrNotInstalled.
func (o *Ops) AptInstalledVersion(ctx context.Context) (string, error) {
	output, err := o.runner().Output(ctx, append([]string(nil), dpkgQuery...), maxDpkgOutput)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotInstalled, err)
	}
	v := strings.TrimSpace(string(output))
	if v == "" {
		return "", fmt.Errorf("%w: dpkg-query reported no version", ErrNotInstalled)
	}
	return v, nil
}

// snapshotIDRE is the form of snapshot ids: a dpkg version (without an
// epoch) and unix seconds.
var snapshotIDRE = regexp.MustCompile(`^opt-homebridge-[0-9A-Za-z.~+-]+-[0-9]+$`)

// maxSnapshotID is the longest snapshot id accepted.
const maxSnapshotID = 128

// SnapshotIDValid reports whether id has the form the helper gives
// snapshot ids: "opt-homebridge-<apt version>-<unix seconds>".
func SnapshotIDValid(id string) bool {
	return len(id) <= maxSnapshotID && snapshotIDRE.MatchString(id)
}

func (o *Ops) runner() uitoken.Runner {
	if o.Runner == nil {
		return uitoken.ExecRunner{}
	}
	return o.Runner
}

// run runs the helper operation op with args, copies its output to out and
// returns it.
func (o *Ops) run(ctx context.Context, out io.Writer, op string, args ...string) ([]byte, error) {
	if len(o.Helper) == 0 || o.Helper[0] == "" {
		return nil, errors.New("hostops: no helper command is configured")
	}
	argv := make([]string, 0, len(o.Helper)+1+len(args))
	argv = append(argv, o.Helper...)
	argv = append(argv, op)
	argv = append(argv, args...)

	output, err := o.runner().Output(ctx, argv, MaxOutput)
	if len(output) > MaxOutput {
		output = output[:MaxOutput]
	}
	if out != nil && len(output) > 0 {
		if _, werr := out.Write(output); werr != nil && err == nil {
			err = fmt.Errorf("hostops: writing the output: %w", werr)
		}
	}
	if err == nil {
		return output, nil
	}
	// ExecRunner returns no output on failure, only an error carrying the
	// start of the helper's stderr: keep that in the output too.
	if out != nil && len(output) == 0 {
		_, _ = fmt.Fprintln(out, err.Error())
	}
	if strings.Contains(err.Error(), unsupportedMarker) {
		return output, fmt.Errorf("%w: %w", ErrUnsupported, err)
	}
	return output, fmt.Errorf("hostops: %s: %w", op, err)
}

// lastLine returns the last non-empty line of b, trimmed.
func lastLine(b []byte) string {
	lines := bytes.Split(b, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(string(lines[i])); l != "" {
			return l
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// aptVersionRE is a stable apt version this server installs: three numbers
// without leading zeros (the rule of aptpkg.ValidVersion and the helper).
var aptVersionRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// maxAptVersion is the longest apt version accepted.
const maxAptVersion = 32

func validAptVersion(v string) bool {
	return len(v) <= maxAptVersion && aptVersionRE.MatchString(v)
}

// nodeMinVersion is the lowest Node.js version UpdateNode accepts:
// hb-service refuses anything older.
var nodeMinVersion = [3]uint64{22, 12, 0}

// nodeVersionRE is an exact Node.js release version: Node.js releases have
// no prerelease or build part, and the helper refuses them.
var nodeVersionRE = aptVersionRE

// maxNodeVersion is the longest Node.js version accepted.
const maxNodeVersion = 64

func checkNodeVersion(v string) error {
	if len(v) > maxNodeVersion || !nodeVersionRE.MatchString(v) {
		return fmt.Errorf("hostops: %q is not an exact Node.js release version", truncate(v, 80))
	}
	var n [3]uint64
	for i, p := range strings.Split(v, ".") {
		x, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return fmt.Errorf("hostops: %q is not an exact Node.js release version", v)
		}
		n[i] = x
	}
	for i := range n {
		if n[i] != nodeMinVersion[i] {
			if n[i] < nodeMinVersion[i] {
				return fmt.Errorf("hostops: Node.js %s is older than %d.%d.%d, the oldest hb-service installs", v, nodeMinVersion[0], nodeMinVersion[1], nodeMinVersion[2])
			}
			break
		}
	}
	return nil
}

// pluginNameRE is the plugin names the helper accepts, on top of
// hbui.ValidPluginName (the rule internal/hostnpm applies).
var pluginNameRE = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?homebridge-[a-z0-9][a-z0-9._-]*$`)

func checkPluginName(name string) error {
	if !hbui.ValidPluginName(name) || !pluginNameRE.MatchString(name) {
		return fmt.Errorf("hostops: %q is not a Homebridge plugin name", truncate(name, 240))
	}
	if name == "homebridge" || name == "homebridge-config-ui-x" {
		return fmt.Errorf("hostops: %s is not a plugin; the Homebridge UI manages it", name)
	}
	return nil
}
