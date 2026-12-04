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
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/uitoken"
)

// MaxOutput is the most helper output read.
const MaxOutput = 1 << 20

// ErrUnsupported is returned (wrapped, with the helper's reason) when the
// helper refuses the layout.
var ErrUnsupported = errors.New("the npm fallback supports only the official apt package layout on Linux")

// unsupportedMarker is the part of the helper's layout refusals that
// identifies them.
const unsupportedMarker = "only the official apt package layout"

// Helper operations, as cmd/homebridge-mcp names them.
const (
	opInstall   = "npm-install"
	opUninstall = "npm-uninstall"
)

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
	if err := checkName(name); err != nil {
		return err
	}
	if !validVersion(version) {
		return fmt.Errorf("hostnpm: %q is not an exact semver version", version)
	}
	return f.run(ctx, out, opInstall, name, version)
}

// Uninstall removes name, copying the helper's output to out.
func (f *Fallback) Uninstall(ctx context.Context, name string, out io.Writer) error {
	if err := checkName(name); err != nil {
		return err
	}
	return f.run(ctx, out, opUninstall, name)
}

func (f *Fallback) run(ctx context.Context, out io.Writer, op string, args ...string) error {
	if len(f.Helper) == 0 || f.Helper[0] == "" {
		return errors.New("hostnpm: no helper command is configured")
	}
	runner := f.Runner
	if runner == nil {
		runner = uitoken.ExecRunner{}
	}
	argv := make([]string, 0, len(f.Helper)+1+len(args))
	argv = append(argv, f.Helper...)
	argv = append(argv, op)
	argv = append(argv, args...)

	output, err := runner.Output(ctx, argv, MaxOutput)
	if len(output) > MaxOutput {
		output = output[:MaxOutput]
	}
	if out != nil && len(output) > 0 {
		if _, werr := out.Write(output); werr != nil && err == nil {
			err = fmt.Errorf("hostnpm: writing the output: %w", werr)
		}
	}
	if err == nil {
		return nil
	}
	// ExecRunner returns no output on failure, only an error carrying the
	// start of the helper's stderr: keep that in the job's output too.
	if out != nil && len(output) == 0 {
		_, _ = fmt.Fprintln(out, err.Error())
	}
	if strings.Contains(err.Error(), unsupportedMarker) {
		return fmt.Errorf("%w: %w", ErrUnsupported, err)
	}
	return fmt.Errorf("hostnpm: %s: %w", op, err)
}

// pluginNameRE is the plugin names the fallback accepts, on top of
// hbui.ValidPluginName; the helper has the same rule.
var pluginNameRE = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?homebridge-[a-z0-9][a-z0-9._-]*$`)

func checkName(name string) error {
	if !hbui.ValidPluginName(name) || !pluginNameRE.MatchString(name) {
		return fmt.Errorf("hostnpm: %q is not a Homebridge plugin name", name)
	}
	if name == "homebridge" || name == "homebridge-config-ui-x" {
		return fmt.Errorf("hostnpm: %s is not a plugin; the Homebridge UI manages it", name)
	}
	return nil
}

var semverRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

// validVersion reports whether v is an exact semver version of at most 64
// bytes: MAJOR.MINOR.PATCH, optional prerelease and build, no leading "v".
func validVersion(v string) bool {
	if len(v) > 64 || !semverRE.MatchString(v) {
		return false
	}
	rest := v
	if i := strings.IndexByte(rest, '+'); i >= 0 {
		for _, id := range strings.Split(rest[i+1:], ".") {
			if id == "" {
				return false
			}
		}
		rest = rest[:i]
	}
	if i := strings.IndexByte(rest, '-'); i >= 0 {
		for _, id := range strings.Split(rest[i+1:], ".") {
			if id == "" {
				return false
			}
			if len(id) > 1 && id[0] == '0' && strings.Trim(id, "0123456789") == "" {
				return false
			}
		}
	}
	return true
}
