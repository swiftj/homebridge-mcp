package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Helper operations for Node.js and the Homebridge service. Commands run
// without a shell, with a fixed environment (PATH=/usr/local/bin:/usr/bin:
// /bin, HOME of the user they run as), stdin empty, stdout and stderr both
// to the helper's stdout, killed after 30 minutes. A layout an operation
// does not support is refused with a message containing "not supported on
// this host".
const (
	opUpdateNode     = "update-node"
	opRebuild        = "rebuild"
	opServiceRestart = "service-restart"
)

// nodeUnsupported is in every layout refusal of these operations;
// internal/hostops looks for it.
const nodeUnsupported = "not supported on this host"

// nodeTimeout is how long one command may take before its process group is
// killed.
const nodeTimeout = 30 * time.Minute

// nodeMinVersion is the lowest Node.js version update-node accepts: hb-service
// refuses anything older.
var nodeMinVersion = [3]uint64{22, 12, 0}

// nodePath is the PATH of every command run as root.
const nodePath = "PATH=/usr/local/bin:/usr/bin:/bin"

// nodeCommand is one fully resolved command run as root.
type nodeCommand struct {
	path string   // the program
	args []string // argv, args[0] is path
	dir  string
	env  []string
}

// nodeEnv holds what these operations depend on, so tests can replace it.
type nodeEnv struct {
	goos string
	// npm detects the apt layout (its command check) and runs npm rebuild
	// there.
	npm npmEnv
	// hbService lists where hb-service may be, in order.
	hbService []string
	// units lists the systemd unit files of homebridge.service; at least
	// one must exist (Linux).
	units []string
	// rootUID is the owner hb-service must have.
	rootUID uint32
	// rootHome is root's home directory.
	rootHome string
	timeout  time.Duration
	run      func(ctx context.Context, cmd nodeCommand, stdout io.Writer) error
}

func defaultNodeEnv() nodeEnv {
	return newNodeEnv(runtime.GOOS)
}

func newNodeEnv(goos string) nodeEnv {
	env := nodeEnv{
		goos:     goos,
		npm:      defaultNpmEnv(),
		rootUID:  0,
		rootHome: "/root",
		timeout:  nodeTimeout,
		run:      execNode,
	}
	env.npm.goos = goos
	switch goos {
	case "linux":
		env.hbService = []string{"/usr/bin/hb-service", "/usr/local/bin/hb-service"}
		env.units = []string{"/etc/systemd/system/homebridge.service", "/lib/systemd/system/homebridge.service"}
	case "darwin":
		env.hbService = []string{"/usr/local/bin/hb-service"}
		env.rootHome = "/var/root"
	}
	return env
}

// updateNode runs update-node <version> (exactly one argument: an exact
// semver version, at least 22.12.0, which hb-service refuses below):
// hb-service update-node <version> as root. hb-service is found at
// /usr/bin/hb-service or /usr/local/bin/hb-service on Linux and
// /usr/local/bin/hb-service on macOS; it (and the file a symbolic link
// points to) must be owned by root and not writable by group or others.
// Refused on the apt package layout (/opt/homebridge with the homebridge
// package installed): there Node.js comes with the package.
func updateNode(args []string, stdout io.Writer) error {
	return nodeUpdate(defaultNodeEnv(), args, stdout)
}

// rebuild runs rebuild [<name>] (at most one argument, a plugin name as
// npm-install accepts). On the apt layout: /opt/homebridge/bin/npm rebuild
// [<name>] as the homebridge user in /var/lib/homebridge, as npm-install
// runs npm. Elsewhere, with hb-service found as for update-node:
// hb-service rebuild --all as root; a name is refused there.
func rebuild(args []string, stdout io.Writer) error {
	return nodeRebuild(defaultNodeEnv(), args, stdout)
}

// serviceRestart runs service-restart (no arguments): on Linux
// /usr/bin/systemctl restart homebridge.service (refused when
// /etc/systemd/system/homebridge.service and
// /lib/systemd/system/homebridge.service are both missing); on macOS
// /bin/launchctl kickstart -k system/com.homebridge.server.
func serviceRestart(args []string, stdout io.Writer) error {
	return nodeServiceRestart(defaultNodeEnv(), args, stdout)
}

func nodeUpdate(env nodeEnv, args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New("helper update-node: exactly one argument, the Node.js version")
	}
	if err := nodeCheckVersion(args[0]); err != nil {
		return fmt.Errorf("helper update-node: %w", err)
	}
	apt, err := env.aptLayout()
	if err != nil {
		return fmt.Errorf("helper update-node: %w", err)
	}
	if apt {
		return fmt.Errorf("helper update-node: %s: on the apt package layout Node.js comes with the homebridge package; change the package version instead", nodeUnsupported)
	}
	hb, err := env.findHbService()
	if err != nil {
		return fmt.Errorf("helper update-node: %w", err)
	}
	return env.runRoot(opUpdateNode, stdout, hb, "update-node", args[0])
}

func nodeRebuild(env nodeEnv, args []string, stdout io.Writer) error {
	if len(args) > 1 {
		return errors.New("helper rebuild: at most one argument, a plugin name")
	}
	npmArgs := []string{"rebuild"}
	if len(args) == 1 {
		if err := checkNpmPluginName(args[0]); err != nil {
			return fmt.Errorf("helper rebuild: %w", err)
		}
		npmArgs = append(npmArgs, args[0])
	}
	apt, err := env.aptLayout()
	if err != nil {
		return fmt.Errorf("helper rebuild: %w", err)
	}
	if apt {
		cmd, err := env.npm.command(npmArgs)
		if err != nil {
			return fmt.Errorf("helper rebuild: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), env.timeout)
		defer cancel()
		if err := env.npm.run(ctx, cmd, stdout); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("helper rebuild: npm did not finish within %s: %w", env.timeout, err)
			}
			return fmt.Errorf("helper rebuild: npm failed: %w", err)
		}
		return nil
	}
	if len(args) == 1 {
		return fmt.Errorf("helper rebuild: rebuilding one plugin is %s: only the apt package layout supports it; rebuild every plugin instead", nodeUnsupported)
	}
	hb, err := env.findHbService()
	if err != nil {
		return fmt.Errorf("helper rebuild: %w", err)
	}
	return env.runRoot(opRebuild, stdout, hb, "rebuild", "--all")
}

func nodeServiceRestart(env nodeEnv, args []string, stdout io.Writer) error {
	if len(args) != 0 {
		return errors.New("helper service-restart: no arguments")
	}
	switch env.goos {
	case "linux":
		found := false
		for _, u := range env.units {
			if _, err := os.Lstat(u); err == nil {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("helper service-restart: %s: no homebridge.service unit (%s)", nodeUnsupported, strings.Join(env.units, ", "))
		}
		return env.runRoot(opServiceRestart, stdout, "/usr/bin/systemctl", "restart", "homebridge.service")
	case "darwin":
		return env.runRoot(opServiceRestart, stdout, "/bin/launchctl", "kickstart", "-k", "system/com.homebridge.server")
	}
	return fmt.Errorf("helper service-restart: %s (this is %s)", nodeUnsupported, env.goos)
}

// nodeCheckVersion accepts an exact release version (no prerelease or
// build), at least nodeMinVersion.
func nodeCheckVersion(v string) error {
	if !validExactVersion(v) || strings.ContainsAny(v, "-+") {
		return fmt.Errorf("%q is not an exact Node.js release version", v)
	}
	parts := strings.Split(v, ".")
	var n [3]uint64
	for i, p := range parts {
		x, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return fmt.Errorf("%q is not an exact Node.js release version", v)
		}
		n[i] = x
	}
	for i := range n {
		if n[i] != nodeMinVersion[i] {
			if n[i] < nodeMinVersion[i] {
				return fmt.Errorf("version %s is older than %d.%d.%d, the oldest Node.js hb-service installs", v, nodeMinVersion[0], nodeMinVersion[1], nodeMinVersion[2])
			}
			break
		}
	}
	return nil
}

// aptLayout reports whether this host has the apt package layout, by the
// check npm-install makes. A host with the apt prefix (/opt/homebridge) that
// fails that check is refused: it is neither layout.
func (env nodeEnv) aptLayout() (bool, error) {
	if env.goos != "linux" {
		return false, nil
	}
	_, err := env.npm.command(nil)
	if err == nil {
		return true, nil
	}
	if _, serr := os.Lstat(env.npm.layout.prefix); serr == nil || !errors.Is(serr, fs.ErrNotExist) {
		return false, fmt.Errorf("%s: %s exists but the apt package layout is incomplete: %w", nodeUnsupported, env.npm.layout.prefix, err)
	}
	return false, nil
}

// findHbService returns the program to run for hb-service: the first
// candidate that exists, after checking it (and, for a symbolic link, the
// file it resolves to, which is returned) is owned by root and not
// writable by group or others.
func (env nodeEnv) findHbService() (string, error) {
	for _, p := range env.hbService {
		info, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", nodeUnsupported, err)
		}
		if err := env.checkRootFile(p, info); err != nil {
			return "", err
		}
		if info.Mode().IsRegular() {
			return p, nil
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return "", fmt.Errorf("%s: %s is not a regular file", nodeUnsupported, p)
		}
		target, err := filepath.EvalSymlinks(p)
		if err != nil {
			return "", fmt.Errorf("%s: %s: %w", nodeUnsupported, p, err)
		}
		tinfo, err := os.Lstat(target)
		if err != nil {
			return "", fmt.Errorf("%s: %s: %w", nodeUnsupported, p, err)
		}
		if !tinfo.Mode().IsRegular() {
			return "", fmt.Errorf("%s: %s does not link to a regular file", nodeUnsupported, p)
		}
		if err := env.checkRootFile(target, tinfo); err != nil {
			return "", err
		}
		return target, nil
	}
	if len(env.hbService) == 0 {
		return "", fmt.Errorf("hb-service is %s (this is %s)", nodeUnsupported, env.goos)
	}
	return "", fmt.Errorf("%s: hb-service not found (%s)", nodeUnsupported, strings.Join(env.hbService, ", "))
}

// checkRootFile checks that p is owned by root and, unless it is a symbolic
// link (whose own mode means nothing), not writable by group or others.
func (env nodeEnv) checkRootFile(p string, info os.FileInfo) error {
	owner, ok := fileOwner(info)
	if !ok {
		return fmt.Errorf("%s: cannot read the owner of %s", nodeUnsupported, p)
	}
	if owner != env.rootUID {
		return fmt.Errorf("%s: %s is not owned by root", nodeUnsupported, p)
	}
	if info.Mode()&os.ModeSymlink == 0 && info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s: %s is writable by group or others", nodeUnsupported, p)
	}
	return nil
}

// runRoot runs program with args as root, with the fixed environment.
func (env nodeEnv) runRoot(op string, stdout io.Writer, program string, args ...string) error {
	cmd := nodeCommand{
		path: program,
		args: append([]string{program}, args...),
		dir:  "/",
		env:  []string{nodePath, "HOME=" + env.rootHome},
	}
	ctx, cancel := context.WithTimeout(context.Background(), env.timeout)
	defer cancel()
	if err := env.run(ctx, cmd, stdout); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("helper %s: %s did not finish within %s: %w", op, filepath.Base(program), env.timeout, err)
		}
		return fmt.Errorf("helper %s: %s failed: %w", op, filepath.Base(program), err)
	}
	return nil
}
