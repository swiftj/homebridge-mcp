package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// Helper operations for the npm fallback (internal/hostnpm describes the
// commands they run and the one layout they accept).
const (
	opNpmInstall   = "npm-install"
	opNpmUninstall = "npm-uninstall"
)

// npmTimeout is how long one npm run may take before its process group is
// killed.
const npmTimeout = 30 * time.Minute

// npmUnsupported starts every layout refusal; internal/hostnpm looks for it.
const npmUnsupported = "the npm fallback supports only the official apt package layout on Linux"

// npmPluginNameRE is what the npm fallback accepts as a plugin name, on top
// of hbui.ValidPluginName: homebridge-<something>, with an optional scope.
var npmPluginNameRE = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?homebridge-[a-z0-9][a-z0-9._-]*$`)

// npmSemverRE is an exact semver version: no leading "v", no ranges.
var npmSemverRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

// npmMaxVersion is the longest version accepted.
const npmMaxVersion = 64

// npmLayout is the install layout the npm fallback runs in. aptLayout is
// the only one used outside tests.
type npmLayout struct {
	storage string // Homebridge storage directory, with package.json
	prefix  string // Node.js install, with bin/npm and bin/node
	user    string // service user, owner of storage
}

// aptLayout is the official apt package layout.
var aptLayout = npmLayout{
	storage: "/var/lib/homebridge",
	prefix:  "/opt/homebridge",
	user:    "homebridge",
}

// npmIdentity is the user npm runs as.
type npmIdentity struct {
	uid, gid uint32
	groups   []uint32
}

// npmCommand is one fully resolved npm run.
type npmCommand struct {
	path string   // the npm binary
	args []string // argv, args[0] is path
	dir  string
	env  []string
	as   npmIdentity
}

// npmEnv holds what npmRun depends on, so tests can replace it.
type npmEnv struct {
	layout npmLayout
	goos   string
	lookup func(name string) (npmIdentity, error)
	run    func(ctx context.Context, cmd npmCommand, stdout io.Writer) error
}

func defaultNpmEnv() npmEnv {
	return npmEnv{layout: aptLayout, goos: runtime.GOOS, lookup: lookupNpmUser, run: execNpm}
}

// npmInstall runs npm-install <name> <version> (exactly two arguments): the
// name must pass hbui.ValidPluginName and start with "homebridge-" (after
// an optional scope), the version must be an exact semver version. It
// checks the layout (aptLayout), then runs npm as the service user,
// writing its combined output to stdout.
func npmInstall(args []string, stdout io.Writer) error {
	return npmRun(defaultNpmEnv(), opNpmInstall, args, stdout)
}

// npmUninstall runs npm-uninstall <name> (exactly one argument), checked as
// for npmInstall.
func npmUninstall(args []string, stdout io.Writer) error {
	return npmRun(defaultNpmEnv(), opNpmUninstall, args, stdout)
}

// npmRun checks the arguments of op and the layout, then runs npm.
func npmRun(env npmEnv, op string, args []string, stdout io.Writer) error {
	npmArgs, err := npmArguments(op, args)
	if err != nil {
		return err
	}
	cmd, err := env.command(npmArgs)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), npmTimeout)
	defer cancel()
	if err := env.run(ctx, cmd, stdout); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("helper %s: npm did not finish within %s: %w", op, npmTimeout, err)
		}
		return fmt.Errorf("helper %s: npm failed: %w", op, err)
	}
	return nil
}

// npmArguments checks the arguments of op and returns npm's arguments
// (after the program).
func npmArguments(op string, args []string) ([]string, error) {
	switch op {
	case opNpmInstall:
		if len(args) != 2 {
			return nil, errors.New("helper npm-install: exactly two arguments, the plugin name and its version")
		}
		if err := checkNpmPluginName(args[0]); err != nil {
			return nil, fmt.Errorf("helper npm-install: %w", err)
		}
		if !validExactVersion(args[1]) {
			return nil, fmt.Errorf("helper npm-install: %q is not an exact semver version", args[1])
		}
		return []string{"install", "--omit=dev", "--save", args[0] + "@" + args[1]}, nil
	case opNpmUninstall:
		if len(args) != 1 {
			return nil, errors.New("helper npm-uninstall: exactly one argument, the plugin name")
		}
		if err := checkNpmPluginName(args[0]); err != nil {
			return nil, fmt.Errorf("helper npm-uninstall: %w", err)
		}
		return []string{"uninstall", "--save", args[0]}, nil
	}
	return nil, fmt.Errorf("helper: unknown npm operation %q", op)
}

// checkNpmPluginName refuses anything but a Homebridge plugin name.
func checkNpmPluginName(name string) error {
	if !hbui.ValidPluginName(name) || !npmPluginNameRE.MatchString(name) {
		return fmt.Errorf("%q is not a Homebridge plugin name", name)
	}
	if name == "homebridge" || name == "homebridge-config-ui-x" {
		return fmt.Errorf("%s is not a plugin; the Homebridge UI manages it", name)
	}
	return nil
}

// validExactVersion reports whether v is MAJOR.MINOR.PATCH with an optional
// prerelease and build, at most npmMaxVersion bytes.
func validExactVersion(v string) bool {
	if len(v) > npmMaxVersion || !npmSemverRE.MatchString(v) {
		return false
	}
	// No empty prerelease or build identifiers, and no leading zeros in
	// numeric prerelease identifiers.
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

// command checks the layout and builds the npm run.
func (env npmEnv) command(npmArgs []string) (npmCommand, error) {
	l := env.layout
	if env.goos != "linux" {
		return npmCommand{}, fmt.Errorf("helper: %s (this is %s)", npmUnsupported, env.goos)
	}
	refuse := func(format string, a ...any) (npmCommand, error) {
		return npmCommand{}, fmt.Errorf("helper: %s: "+format, append([]any{npmUnsupported}, a...)...)
	}

	info, err := os.Lstat(l.storage)
	switch {
	case err != nil:
		return refuse("%v", err)
	case info.Mode()&os.ModeSymlink != 0:
		return refuse("%s is a symbolic link", l.storage)
	case !info.IsDir():
		return refuse("%s is not a directory", l.storage)
	}
	pkg := filepath.Join(l.storage, "package.json")
	if pinfo, err := os.Lstat(pkg); err != nil {
		return refuse("%v", err)
	} else if !pinfo.Mode().IsRegular() {
		return refuse("%s is not a regular file", pkg)
	}

	bin := filepath.Join(l.prefix, "bin")
	npm := filepath.Join(bin, "npm")
	for _, p := range []string{npm, filepath.Join(bin, "node")} {
		if err := checkPrefixFile(p, l.prefix); err != nil {
			return refuse("%v", err)
		}
	}

	id, err := env.lookup(l.user)
	if err != nil {
		return refuse("service user %q: %v", l.user, err)
	}
	owner, ok := fileOwner(info)
	if !ok {
		return refuse("cannot read the owner of %s", l.storage)
	}
	if owner != id.uid {
		return refuse("%s is not owned by %s", l.storage, l.user)
	}

	return npmCommand{
		path: npm,
		args: append([]string{npm}, npmArgs...),
		dir:  l.storage,
		env:  []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + l.storage},
		as:   id,
	}, nil
}

// checkPrefixFile checks that p exists and is a regular file, or a symbolic
// link that resolves to a regular file inside prefix.
func checkPrefixFile(p, prefix string) error {
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() {
		return nil
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("%s is not a regular file", p)
	}
	target, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(prefix)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%s links outside %s", p, prefix)
	}
	tinfo, err := os.Stat(target)
	if err != nil {
		return err
	}
	if !tinfo.Mode().IsRegular() {
		return fmt.Errorf("%s does not link to a regular file", p)
	}
	return nil
}

// lookupNpmUser resolves name with os/user (which reads /etc/passwd and
// /etc/group without cgo).
func lookupNpmUser(name string) (npmIdentity, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return npmIdentity{}, err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return npmIdentity{}, fmt.Errorf("uid %q: %w", u.Uid, err)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return npmIdentity{}, fmt.Errorf("gid %q: %w", u.Gid, err)
	}
	if uid == 0 {
		return npmIdentity{}, errors.New("is root")
	}
	gids, err := u.GroupIds()
	if err != nil {
		return npmIdentity{}, fmt.Errorf("groups: %w", err)
	}
	id := npmIdentity{uid: uint32(uid), gid: uint32(gid)}
	for _, g := range gids {
		n, err := strconv.ParseUint(g, 10, 32)
		if err != nil {
			return npmIdentity{}, fmt.Errorf("group id %q: %w", g, err)
		}
		id.groups = append(id.groups, uint32(n))
	}
	return id, nil
}
