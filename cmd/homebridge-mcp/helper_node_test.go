package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeNodeEnv builds an nodeEnv under temporary directories: an apt-like
// layout (from fakeLayout), two hb-service candidates (none created) and
// two unit file paths (none created). Files the test creates are owned by
// the current user, which stands in for root.
func fakeNodeEnv(t *testing.T, goos string) (nodeEnv, *[]nodeCommand, *[]npmCommand) {
	t.Helper()
	npm, npmRan := fakeLayout(t)
	root := t.TempDir()
	var ran []nodeCommand
	env := nodeEnv{
		goos: goos,
		npm:  npm,
		hbService: []string{
			filepath.Join(root, "usr", "bin", "hb-service"),
			filepath.Join(root, "usr", "local", "bin", "hb-service"),
		},
		units: []string{
			filepath.Join(root, "etc", "systemd", "system", "homebridge.service"),
			filepath.Join(root, "lib", "systemd", "system", "homebridge.service"),
		},
		rootUID:  uint32(os.Getuid()),
		rootHome: "/root",
		timeout:  time.Minute,
		run: func(_ context.Context, cmd nodeCommand, stdout io.Writer) error {
			ran = append(ran, cmd)
			_, err := io.WriteString(stdout, "done\n")
			return err
		},
	}
	env.npm.goos = goos
	return env, &ran, npmRan
}

// noApt removes the apt layout's prefix, so the host is not an apt host.
func noApt(t *testing.T, env *nodeEnv) {
	t.Helper()
	must(t, os.RemoveAll(env.npm.layout.prefix))
}

// writeExec creates an executable file with mode perm (umask aside).
func writeExec(t *testing.T, p string, perm os.FileMode) {
	t.Helper()
	mustMkdir(t, filepath.Dir(p))
	mustWrite(t, p, "#!/usr/bin/env node\n")
	must(t, os.Chmod(p, perm))
}

func wantUnsupported(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("accepted")
	}
	if !strings.Contains(err.Error(), "not supported on this host") {
		t.Errorf("err = %v; want a layout refusal", err)
	}
}

func TestNodeCheckVersion(t *testing.T) {
	for _, v := range []string{"22.12.0", "22.12.1", "22.13.0", "23.0.0", "24.11.1", "100.0.0"} {
		if err := nodeCheckVersion(v); err != nil {
			t.Errorf("nodeCheckVersion(%q) = %v", v, err)
		}
	}
	for _, v := range []string{
		"", "22", "22.12", "22.11.0", "22.11.99", "21.99.99", "20.18.1", "0.0.0", "9.99.99",
		"v22.12.0", "=22.12.0", "^22.12.0", "22.x", "lts", "latest", "022.12.0", "22.012.0",
		"22.12.0-rc.1", "23.0.0-nightly", "22.12.0+build", "22.12.0 ", " 22.12.0", "22.12.0\n",
		"22.12.0;id", "22.12.0 && reboot", "$(id)", "`id`", "--help", "-v", "../22.12.0",
		"99999999999999999999.0.0", "22.12.0\x00",
	} {
		if err := nodeCheckVersion(v); err == nil {
			t.Errorf("nodeCheckVersion(%q) accepted", v)
		}
	}
}

func TestNodeUpdateArguments(t *testing.T) {
	env, ran, _ := fakeNodeEnv(t, "linux")
	noApt(t, &env)
	writeExec(t, env.hbService[0], 0o755)
	for _, args := range [][]string{nil, {}, {"22.12.0", "22.13.0"}, {"22.11.0"}, {"v22.12.0"}, {"22.12.0; rm -rf /"}, {"--all"}} {
		if err := nodeUpdate(env, args, io.Discard); err == nil {
			t.Errorf("nodeUpdate(%q) accepted", args)
		}
	}
	if len(*ran) != 0 {
		t.Errorf("ran %d commands", len(*ran))
	}
}

func TestNodeUpdate(t *testing.T) {
	env, ran, npmRan := fakeNodeEnv(t, "linux")
	noApt(t, &env)
	writeExec(t, env.hbService[0], 0o755)
	writeExec(t, env.hbService[1], 0o755)
	var out bytes.Buffer
	if err := nodeUpdate(env, []string{"22.12.0"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "done\n" {
		t.Errorf("out = %q", out.String())
	}
	if len(*ran) != 1 || len(*npmRan) != 0 {
		t.Fatalf("ran %d root and %d npm commands", len(*ran), len(*npmRan))
	}
	cmd := (*ran)[0]
	hb := env.hbService[0]
	if cmd.path != hb || !slices.Equal(cmd.args, []string{hb, "update-node", "22.12.0"}) {
		t.Errorf("command = %s %q", cmd.path, cmd.args)
	}
	if !slices.Equal(cmd.env, []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/root"}) {
		t.Errorf("env = %q", cmd.env)
	}
	if cmd.dir != "/" {
		t.Errorf("dir = %q", cmd.dir)
	}
}

func TestNodeUpdateRefusedOnApt(t *testing.T) {
	env, ran, npmRan := fakeNodeEnv(t, "linux")
	writeExec(t, env.hbService[1], 0o755)
	wantUnsupported(t, nodeUpdate(env, []string{"22.12.0"}, io.Discard))

	// A partial apt layout is neither layout.
	must(t, os.Remove(filepath.Join(env.npm.layout.storage, "package.json")))
	wantUnsupported(t, nodeUpdate(env, []string{"22.12.0"}, io.Discard))
	wantUnsupported(t, nodeRebuild(env, nil, io.Discard))

	if len(*ran) != 0 || len(*npmRan) != 0 {
		t.Errorf("ran %d root and %d npm commands", len(*ran), len(*npmRan))
	}
}

func TestNodeFindHbService(t *testing.T) {
	t.Run("second candidate", func(t *testing.T) {
		env, _, _ := fakeNodeEnv(t, "linux")
		writeExec(t, env.hbService[1], 0o755)
		got, err := env.findHbService()
		if err != nil || got != env.hbService[1] {
			t.Errorf("findHbService = %q, %v", got, err)
		}
	})
	t.Run("symlink resolved", func(t *testing.T) {
		env, _, _ := fakeNodeEnv(t, "linux")
		target := filepath.Join(filepath.Dir(env.hbService[0]), "..", "lib", "node_modules", "homebridge-config-ui-x", "dist", "bin", "hb-service.js")
		writeExec(t, target, 0o755)
		mustMkdir(t, filepath.Dir(env.hbService[0]))
		must(t, os.Symlink("../lib/node_modules/homebridge-config-ui-x/dist/bin/hb-service.js", env.hbService[0]))
		got, err := env.findHbService()
		if err != nil {
			t.Fatal(err)
		}
		want, err := filepath.EvalSymlinks(target)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("findHbService = %q; want %q", got, want)
		}
	})

	refusals := []struct {
		name  string
		setup func(t *testing.T, env *nodeEnv)
	}{
		{"none", func(*testing.T, *nodeEnv) {}},
		{"no candidates", func(_ *testing.T, env *nodeEnv) { env.hbService = nil }},
		{"group writable", func(t *testing.T, env *nodeEnv) { writeExec(t, env.hbService[0], 0o775) }},
		{"other writable", func(t *testing.T, env *nodeEnv) { writeExec(t, env.hbService[0], 0o757) }},
		{"not root", func(t *testing.T, env *nodeEnv) {
			writeExec(t, env.hbService[0], 0o755)
			env.rootUID++
		}},
		{"first bad, second good", func(t *testing.T, env *nodeEnv) {
			writeExec(t, env.hbService[0], 0o777)
			writeExec(t, env.hbService[1], 0o755)
		}},
		{"directory", func(t *testing.T, env *nodeEnv) { mustMkdir(t, env.hbService[0]) }},
		{"symlink to writable", func(t *testing.T, env *nodeEnv) {
			target := filepath.Join(t.TempDir(), "hb-service.js")
			writeExec(t, target, 0o766)
			mustMkdir(t, filepath.Dir(env.hbService[0]))
			must(t, os.Symlink(target, env.hbService[0]))
		}},
		{"symlink dangling", func(t *testing.T, env *nodeEnv) {
			mustMkdir(t, filepath.Dir(env.hbService[0]))
			must(t, os.Symlink("missing", env.hbService[0]))
		}},
		{"symlink to directory", func(t *testing.T, env *nodeEnv) {
			mustMkdir(t, filepath.Dir(env.hbService[0]))
			must(t, os.Symlink(t.TempDir(), env.hbService[0]))
		}},
	}
	for _, c := range refusals {
		t.Run(c.name, func(t *testing.T) {
			env, ran, _ := fakeNodeEnv(t, "linux")
			noApt(t, &env)
			c.setup(t, &env)
			if got, err := env.findHbService(); err == nil {
				t.Fatalf("findHbService = %q", got)
			}
			wantUnsupported(t, nodeUpdate(env, []string{"22.12.0"}, io.Discard))
			wantUnsupported(t, nodeRebuild(env, nil, io.Discard))
			if len(*ran) != 0 {
				t.Errorf("ran %d commands", len(*ran))
			}
		})
	}
}

func TestNodeRebuildApt(t *testing.T) {
	env, ran, npmRan := fakeNodeEnv(t, "linux")
	writeExec(t, env.hbService[0], 0o755)
	l := env.npm.layout
	npm := filepath.Join(l.prefix, "bin", "npm")
	wantEnv := []string{"PATH=" + filepath.Join(l.prefix, "bin") + ":/usr/bin:/bin", "HOME=" + l.storage}

	var out bytes.Buffer
	if err := nodeRebuild(env, nil, &out); err != nil {
		t.Fatal(err)
	}
	if err := nodeRebuild(env, []string{"@scope/homebridge-x"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "added 1 package\nadded 1 package\n" {
		t.Errorf("out = %q", out.String())
	}
	if len(*ran) != 0 {
		t.Errorf("ran %d root commands", len(*ran))
	}
	want := [][]string{{npm, "rebuild"}, {npm, "rebuild", "@scope/homebridge-x"}}
	if len(*npmRan) != len(want) {
		t.Fatalf("ran %d npm commands", len(*npmRan))
	}
	for i, cmd := range *npmRan {
		if cmd.path != npm || !slices.Equal(cmd.args, want[i]) {
			t.Errorf("command %d = %s %q; want %q", i, cmd.path, cmd.args, want[i])
		}
		if cmd.dir != l.storage || !slices.Equal(cmd.env, wantEnv) {
			t.Errorf("command %d dir = %s, env = %q", i, cmd.dir, cmd.env)
		}
		if cmd.as.uid != uint32(os.Getuid()) || cmd.as.gid != 1234 || !slices.Equal(cmd.as.groups, []uint32{1234, 20}) {
			t.Errorf("command %d identity = %+v", i, cmd.as)
		}
	}
}

func TestNodeRebuildHbService(t *testing.T) {
	env, ran, npmRan := fakeNodeEnv(t, "linux")
	noApt(t, &env)
	writeExec(t, env.hbService[1], 0o755)

	wantUnsupported(t, nodeRebuild(env, []string{"homebridge-hue"}, io.Discard))
	if len(*ran) != 0 {
		t.Fatalf("a name ran %d commands", len(*ran))
	}

	if err := nodeRebuild(env, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := nodeRebuild(env, []string{}, io.Discard); err != nil {
		t.Fatal(err)
	}
	hb := env.hbService[1]
	for i, cmd := range *ran {
		if cmd.path != hb || !slices.Equal(cmd.args, []string{hb, "rebuild", "--all"}) {
			t.Errorf("command %d = %s %q", i, cmd.path, cmd.args)
		}
		if !slices.Equal(cmd.env, []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/root"}) {
			t.Errorf("command %d env = %q", i, cmd.env)
		}
	}
	if len(*ran) != 2 || len(*npmRan) != 0 {
		t.Errorf("ran %d root and %d npm commands", len(*ran), len(*npmRan))
	}
}

func TestNodeRebuildDarwin(t *testing.T) {
	env, ran, _ := fakeNodeEnv(t, "darwin")
	env.hbService = env.hbService[1:]
	env.rootHome = "/var/root"
	writeExec(t, env.hbService[0], 0o755)
	// The apt layout is not looked for on macOS.
	if err := nodeRebuild(env, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := nodeUpdate(env, []string{"24.11.1"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	hb := env.hbService[0]
	want := [][]string{{hb, "rebuild", "--all"}, {hb, "update-node", "24.11.1"}}
	if len(*ran) != len(want) {
		t.Fatalf("ran %d commands", len(*ran))
	}
	for i, cmd := range *ran {
		if !slices.Equal(cmd.args, want[i]) || !slices.Equal(cmd.env, []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/var/root"}) {
			t.Errorf("command %d = %q, env %q", i, cmd.args, cmd.env)
		}
	}
}

func TestNodeRebuildArguments(t *testing.T) {
	env, ran, npmRan := fakeNodeEnv(t, "linux")
	for _, args := range [][]string{
		{"homebridge-a", "homebridge-b"}, {"--all"}, {"homebridge"}, {"homebridge-config-ui-x"},
		{"lodash"}, {"homebridge-x;id"}, {"homebridge-x && reboot"}, {"$(id)"}, {"../homebridge-x"},
		{""}, {"homebridge-x\n"},
	} {
		if err := nodeRebuild(env, args, io.Discard); err == nil {
			t.Errorf("nodeRebuild(%q) accepted", args)
		}
	}
	if len(*ran) != 0 || len(*npmRan) != 0 {
		t.Errorf("ran %d root and %d npm commands", len(*ran), len(*npmRan))
	}
}

func TestNodeServiceRestart(t *testing.T) {
	t.Run("linux", func(t *testing.T) {
		env, ran, _ := fakeNodeEnv(t, "linux")
		mustMkdir(t, filepath.Dir(env.units[1]))
		mustWrite(t, env.units[1], "[Unit]\n")
		var out bytes.Buffer
		if err := nodeServiceRestart(env, nil, &out); err != nil {
			t.Fatal(err)
		}
		if len(*ran) != 1 {
			t.Fatalf("ran %d commands", len(*ran))
		}
		cmd := (*ran)[0]
		if cmd.path != "/usr/bin/systemctl" || !slices.Equal(cmd.args, []string{"/usr/bin/systemctl", "restart", "homebridge.service"}) {
			t.Errorf("command = %s %q", cmd.path, cmd.args)
		}
		if !slices.Equal(cmd.env, []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/root"}) {
			t.Errorf("env = %q", cmd.env)
		}
		if out.String() != "done\n" {
			t.Errorf("out = %q", out.String())
		}
	})
	t.Run("linux no unit", func(t *testing.T) {
		env, ran, _ := fakeNodeEnv(t, "linux")
		wantUnsupported(t, nodeServiceRestart(env, nil, io.Discard))
		if len(*ran) != 0 {
			t.Errorf("ran %d commands", len(*ran))
		}
	})
	t.Run("darwin", func(t *testing.T) {
		env, ran, _ := fakeNodeEnv(t, "darwin")
		env.rootHome = "/var/root"
		if err := nodeServiceRestart(env, nil, io.Discard); err != nil {
			t.Fatal(err)
		}
		if len(*ran) != 1 {
			t.Fatalf("ran %d commands", len(*ran))
		}
		cmd := (*ran)[0]
		if cmd.path != "/bin/launchctl" || !slices.Equal(cmd.args, []string{"/bin/launchctl", "kickstart", "-k", "system/com.homebridge.server"}) {
			t.Errorf("command = %s %q", cmd.path, cmd.args)
		}
		if !slices.Equal(cmd.env, []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/var/root"}) {
			t.Errorf("env = %q", cmd.env)
		}
	})
	t.Run("other os", func(t *testing.T) {
		env, ran, _ := fakeNodeEnv(t, "freebsd")
		wantUnsupported(t, nodeServiceRestart(env, nil, io.Discard))
		if len(*ran) != 0 {
			t.Errorf("ran %d commands", len(*ran))
		}
	})
	t.Run("arguments", func(t *testing.T) {
		env, ran, _ := fakeNodeEnv(t, "darwin")
		for _, args := range [][]string{{"homebridge"}, {""}, {"-k", "x"}} {
			if err := nodeServiceRestart(env, args, io.Discard); err == nil {
				t.Errorf("nodeServiceRestart(%q) accepted", args)
			}
		}
		if len(*ran) != 0 {
			t.Errorf("ran %d commands", len(*ran))
		}
	})
}

func TestNodeRunFailure(t *testing.T) {
	env, _, _ := fakeNodeEnv(t, "darwin")
	env.run = func(context.Context, nodeCommand, io.Writer) error { return errors.New("exit status 3") }
	err := nodeServiceRestart(env, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "service-restart") {
		t.Errorf("err = %v", err)
	}

	env.timeout = time.Nanosecond
	env.run = func(ctx context.Context, _ nodeCommand, _ io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	}
	err = nodeServiceRestart(env, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Errorf("timeout err = %v", err)
	}
}

func TestNewNodeEnv(t *testing.T) {
	l := newNodeEnv("linux")
	if !slices.Equal(l.hbService, []string{"/usr/bin/hb-service", "/usr/local/bin/hb-service"}) ||
		!slices.Equal(l.units, []string{"/etc/systemd/system/homebridge.service", "/lib/systemd/system/homebridge.service"}) ||
		l.rootHome != "/root" || l.rootUID != 0 || l.timeout != 30*time.Minute || l.npm.layout != aptLayout || l.npm.goos != "linux" {
		t.Errorf("linux env = %+v", l)
	}
	d := newNodeEnv("darwin")
	if !slices.Equal(d.hbService, []string{"/usr/local/bin/hb-service"}) || len(d.units) != 0 || d.rootHome != "/var/root" || d.npm.goos != "darwin" {
		t.Errorf("darwin env = %+v", d)
	}
	if o := newNodeEnv("windows"); len(o.hbService) != 0 {
		t.Errorf("windows hb-service = %q", o.hbService)
	}
}

func TestExecNode(t *testing.T) {
	var out bytes.Buffer
	err := execNode(context.Background(), nodeCommand{
		path: "/bin/ls",
		args: []string{"/bin/ls", "-d", "/", "/nonexistent-homebridge-mcp-test"},
		dir:  "/",
		env:  []string{nodePath, "HOME=/"},
	}, &out)
	if err == nil {
		t.Error("ls of a missing path succeeded")
	}
	// stdout and stderr both arrive.
	if !strings.Contains(out.String(), "/\n") || !strings.Contains(out.String(), "nonexistent-homebridge-mcp-test") {
		t.Errorf("out = %q", out.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = execNode(ctx, nodeCommand{path: "/bin/sleep", args: []string{"/bin/sleep", "30"}, dir: "/", env: []string{nodePath}}, io.Discard)
	if err == nil {
		t.Error("sleep was not killed")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestHelperCommandNodeDispatch(t *testing.T) {
	// Bad arguments are refused before anything about the host is looked at.
	for _, args := range [][]string{
		{opUpdateNode}, {opUpdateNode, "22.11.0"}, {opUpdateNode, "v22.12.0"},
		{opRebuild, "homebridge-a", "homebridge-b"}, {opRebuild, "lodash"},
		{opServiceRestart, "now"},
	} {
		if err := helperCommand(args, io.Discard); err == nil || !strings.Contains(err.Error(), args[0]) {
			t.Errorf("helperCommand(%q) err = %v", args, err)
		}
	}
}
