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
)

func TestNpmArguments(t *testing.T) {
	good := []struct {
		op   string
		args []string
		want []string
	}{
		{opNpmInstall, []string{"homebridge-hue", "1.2.3"}, []string{"install", "--omit=dev", "--save", "homebridge-hue@1.2.3"}},
		{opNpmInstall, []string{"@scope/homebridge-x", "0.0.1-beta.2+build.7"}, []string{"install", "--omit=dev", "--save", "@scope/homebridge-x@0.0.1-beta.2+build.7"}},
		{opNpmInstall, []string{"homebridge-a.b_c-d", "10.20.30-rc-1"}, []string{"install", "--omit=dev", "--save", "homebridge-a.b_c-d@10.20.30-rc-1"}},
		{opNpmUninstall, []string{"homebridge-hue"}, []string{"uninstall", "--save", "homebridge-hue"}},
		{opNpmUninstall, []string{"@homebridge-plugins/homebridge-tado"}, []string{"uninstall", "--save", "@homebridge-plugins/homebridge-tado"}},
	}
	for _, c := range good {
		got, err := npmArguments(c.op, c.args)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("npmArguments(%s, %q) = %q, %v; want %q", c.op, c.args, got, err, c.want)
		}
	}

	bad := []struct {
		op   string
		args []string
	}{
		{opNpmInstall, nil},
		{opNpmInstall, []string{"homebridge-hue"}},
		{opNpmInstall, []string{"homebridge-hue", "1.2.3", "extra"}},
		{opNpmUninstall, nil},
		{opNpmUninstall, []string{"homebridge-hue", "1.2.3"}},
		{"npm-other", []string{"homebridge-hue"}},
	}
	for _, c := range bad {
		if _, err := npmArguments(c.op, c.args); err == nil {
			t.Errorf("npmArguments(%s, %q) accepted", c.op, c.args)
		}
	}
}

func TestCheckNpmPluginName(t *testing.T) {
	for _, name := range []string{"homebridge-hue", "@scope/homebridge-x", "homebridge-x1", "homebridge-a.b"} {
		if err := checkNpmPluginName(name); err != nil {
			t.Errorf("checkNpmPluginName(%q) = %v", name, err)
		}
	}
	for _, name := range []string{
		"", "homebridge", "homebridge-config-ui-x", "homebridge-", "hue", "lodash",
		"Homebridge-hue", "homebridge-Hue", "-homebridge-x", "homebridge-x;rm -rf /",
		"homebridge-x@1.0.0", "homebridge-x 1", "../homebridge-x", "homebridge-x/../y",
		"@scope/hue", "@/homebridge-x", "@Scope/homebridge-x", "@scope/sub/homebridge-x",
		"--registry=http://x/homebridge-x", "homebridge-~x", "homebridge-.x",
		"homebridge-" + strings.Repeat("a", 210),
		"homebridge-x\n", "homebridge-x\x00",
	} {
		if err := checkNpmPluginName(name); err == nil {
			t.Errorf("checkNpmPluginName(%q) accepted", name)
		}
	}
}

func TestValidExactVersion(t *testing.T) {
	for _, v := range []string{
		"0.0.0", "1.2.3", "10.20.30", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-0.3.7",
		"1.0.0-x.7.z.92", "1.0.0+20130313144700", "1.0.0-beta+exp.sha.5114f85", "1.0.0-rc-1",
		"1.0.0+build-1", "1.0.0-0",
	} {
		if !validExactVersion(v) {
			t.Errorf("validExactVersion(%q) = false", v)
		}
	}
	for _, v := range []string{
		"", "1", "1.2", "v1.2.3", "=1.2.3", "^1.2.3", "~1.2.3", ">=1.2.3", "1.2.x", "latest",
		"01.2.3", "1.02.3", "1.2.03", "1.2.3-", "1.2.3+", "1.2.3-a..b", "1.2.3-a.", "1.2.3+a..b",
		"1.2.3-01", "1.2.3-a_b", "1.2.3 ", " 1.2.3", "1.2.3\n", "1.2.3 || 2.0.0", "1.2.3-a b",
		"1.2.3-" + strings.Repeat("a", 60),
	} {
		if validExactVersion(v) {
			t.Errorf("validExactVersion(%q) = true", v)
		}
	}
}

// fakeLayout builds an apt-like layout under a temporary directory, owned
// by the current user, and returns an npmEnv using it with a recording
// runner.
func fakeLayout(t *testing.T) (npmEnv, *[]npmCommand) {
	t.Helper()
	root := t.TempDir()
	l := npmLayout{
		storage: filepath.Join(root, "var", "lib", "homebridge"),
		prefix:  filepath.Join(root, "opt", "homebridge"),
		user:    "homebridge",
	}
	mustMkdir(t, l.storage)
	mustWrite(t, filepath.Join(l.storage, "package.json"), "{}")
	mustMkdir(t, filepath.Join(l.prefix, "bin"))
	mustMkdir(t, filepath.Join(l.prefix, "lib", "node_modules", "npm", "bin"))
	mustWrite(t, filepath.Join(l.prefix, "lib", "node_modules", "npm", "bin", "npm-cli.js"), "")
	if err := os.Symlink("../lib/node_modules/npm/bin/npm-cli.js", filepath.Join(l.prefix, "bin", "npm")); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(l.prefix, "bin", "node"), "")

	var ran []npmCommand
	env := npmEnv{
		layout: l,
		goos:   "linux",
		lookup: func(name string) (npmIdentity, error) {
			if name != "homebridge" {
				return npmIdentity{}, errors.New("unknown user")
			}
			return npmIdentity{uid: uint32(os.Getuid()), gid: 1234, groups: []uint32{1234, 20}}, nil
		},
		run: func(_ context.Context, cmd npmCommand, stdout io.Writer) error {
			ran = append(ran, cmd)
			_, err := io.WriteString(stdout, "added 1 package\n")
			return err
		},
	}
	return env, &ran
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNpmRunCommands(t *testing.T) {
	env, ran := fakeLayout(t)
	l := env.layout
	npm := filepath.Join(l.prefix, "bin", "npm")
	wantEnv := []string{"PATH=" + filepath.Join(l.prefix, "bin") + ":/usr/bin:/bin", "HOME=" + l.storage}

	var out bytes.Buffer
	if err := npmRun(env, opNpmInstall, []string{"@scope/homebridge-x", "1.2.3-beta.1"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := npmRun(env, opNpmUninstall, []string{"homebridge-hue"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "added 1 package\nadded 1 package\n" {
		t.Errorf("output = %q", out.String())
	}
	want := [][]string{
		{npm, "install", "--omit=dev", "--save", "@scope/homebridge-x@1.2.3-beta.1"},
		{npm, "uninstall", "--save", "homebridge-hue"},
	}
	if len(*ran) != len(want) {
		t.Fatalf("ran %d commands", len(*ran))
	}
	for i, cmd := range *ran {
		if cmd.path != npm || !slices.Equal(cmd.args, want[i]) {
			t.Errorf("command %d = %s %q; want %q", i, cmd.path, cmd.args, want[i])
		}
		if cmd.dir != l.storage {
			t.Errorf("command %d dir = %s", i, cmd.dir)
		}
		if !slices.Equal(cmd.env, wantEnv) {
			t.Errorf("command %d env = %q; want %q", i, cmd.env, wantEnv)
		}
		if cmd.as.uid != uint32(os.Getuid()) || cmd.as.gid != 1234 || !slices.Equal(cmd.as.groups, []uint32{1234, 20}) {
			t.Errorf("command %d identity = %+v", i, cmd.as)
		}
	}
}

func TestNpmRunBadArgumentsRunNothing(t *testing.T) {
	env, ran := fakeLayout(t)
	for _, args := range [][]string{{"homebridge-config-ui-x", "1.0.0"}, {"homebridge-x", "latest"}, {"homebridge"}} {
		op := opNpmInstall
		if len(args) == 1 {
			op = opNpmUninstall
		}
		if err := npmRun(env, op, args, io.Discard); err == nil {
			t.Errorf("npmRun(%s, %q) accepted", op, args)
		}
	}
	if len(*ran) != 0 {
		t.Errorf("ran %d commands", len(*ran))
	}
}

func TestNpmRunFailure(t *testing.T) {
	env, _ := fakeLayout(t)
	env.run = func(context.Context, npmCommand, io.Writer) error { return errors.New("exit status 1") }
	err := npmRun(env, opNpmUninstall, []string{"homebridge-hue"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("err = %v", err)
	}
}

func TestNpmLayoutRefusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, env *npmEnv)
	}{
		{"not linux", func(_ *testing.T, env *npmEnv) { env.goos = "darwin" }},
		{"no storage", func(t *testing.T, env *npmEnv) { must(t, os.RemoveAll(env.layout.storage)) }},
		{"storage symlink", func(t *testing.T, env *npmEnv) {
			target := env.layout.storage + "-real"
			must(t, os.Rename(env.layout.storage, target))
			must(t, os.Symlink(target, env.layout.storage))
		}},
		{"storage file", func(t *testing.T, env *npmEnv) {
			must(t, os.RemoveAll(env.layout.storage))
			mustWrite(t, env.layout.storage, "")
		}},
		{"no package.json", func(t *testing.T, env *npmEnv) {
			must(t, os.Remove(filepath.Join(env.layout.storage, "package.json")))
		}},
		{"package.json dir", func(t *testing.T, env *npmEnv) {
			p := filepath.Join(env.layout.storage, "package.json")
			must(t, os.Remove(p))
			mustMkdir(t, p)
		}},
		{"package.json symlink", func(t *testing.T, env *npmEnv) {
			p := filepath.Join(env.layout.storage, "package.json")
			must(t, os.Remove(p))
			must(t, os.Symlink(filepath.Join(env.layout.prefix, "bin", "node"), p))
		}},
		{"no npm", func(t *testing.T, env *npmEnv) { must(t, os.Remove(filepath.Join(env.layout.prefix, "bin", "npm"))) }},
		{"no node", func(t *testing.T, env *npmEnv) { must(t, os.Remove(filepath.Join(env.layout.prefix, "bin", "node"))) }},
		{"npm links outside", func(t *testing.T, env *npmEnv) {
			outside := filepath.Join(t.TempDir(), "npm")
			mustWrite(t, outside, "")
			p := filepath.Join(env.layout.prefix, "bin", "npm")
			must(t, os.Remove(p))
			must(t, os.Symlink(outside, p))
		}},
		{"npm links up and out", func(t *testing.T, env *npmEnv) {
			mustWrite(t, filepath.Join(filepath.Dir(env.layout.prefix), "npm"), "")
			p := filepath.Join(env.layout.prefix, "bin", "npm")
			must(t, os.Remove(p))
			must(t, os.Symlink("../../npm", p))
		}},
		{"npm dangling", func(t *testing.T, env *npmEnv) {
			p := filepath.Join(env.layout.prefix, "bin", "npm")
			must(t, os.Remove(p))
			must(t, os.Symlink("../lib/missing", p))
		}},
		{"npm links to dir", func(t *testing.T, env *npmEnv) {
			p := filepath.Join(env.layout.prefix, "bin", "npm")
			must(t, os.Remove(p))
			must(t, os.Symlink("../lib", p))
		}},
		{"node dir", func(t *testing.T, env *npmEnv) {
			p := filepath.Join(env.layout.prefix, "bin", "node")
			must(t, os.Remove(p))
			mustMkdir(t, p)
		}},
		{"no user", func(_ *testing.T, env *npmEnv) { env.layout.user = "nobody-here" }},
		{"other owner", func(_ *testing.T, env *npmEnv) {
			lookup := env.lookup
			env.lookup = func(name string) (npmIdentity, error) {
				id, err := lookup(name)
				id.uid++
				return id, err
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, ran := fakeLayout(t)
			c.mutate(t, &env)
			err := npmRun(env, opNpmUninstall, []string{"homebridge-hue"}, io.Discard)
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), "only the official apt package layout") {
				t.Errorf("err = %v", err)
			}
			if len(*ran) != 0 {
				t.Errorf("ran %d commands", len(*ran))
			}
		})
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestHelperCommandNpmDispatch(t *testing.T) {
	// Bad arguments are refused before anything about the host is looked at.
	if err := helperCommand([]string{opNpmInstall, "lodash", "1.0.0"}, io.Discard); err == nil || !strings.Contains(err.Error(), "npm-install") {
		t.Errorf("npm-install err = %v", err)
	}
	if err := helperCommand([]string{opNpmUninstall}, io.Discard); err == nil || !strings.Contains(err.Error(), "npm-uninstall") {
		t.Errorf("npm-uninstall err = %v", err)
	}
}
