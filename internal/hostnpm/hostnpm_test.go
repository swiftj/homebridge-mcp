package hostnpm

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls [][]string
	limit int
	out   []byte
	err   error
}

func (r *fakeRunner) Output(_ context.Context, argv []string, limit int) ([]byte, error) {
	r.calls = append(r.calls, slices.Clone(argv))
	r.limit = limit
	return r.out, r.err
}

var helper = []string{"sudo", "-n", "/usr/local/bin/homebridge-mcp", "helper"}

func TestInstall(t *testing.T) {
	r := &fakeRunner{out: []byte("added 3 packages\n")}
	f := &Fallback{Runner: r, Helper: helper}
	var out bytes.Buffer
	if err := f.Install(context.Background(), "@scope/homebridge-x", "1.2.3-beta.1+b7", &out); err != nil {
		t.Fatal(err)
	}
	want := []string{"sudo", "-n", "/usr/local/bin/homebridge-mcp", "helper", "npm-install", "@scope/homebridge-x", "1.2.3-beta.1+b7"}
	if len(r.calls) != 1 || !slices.Equal(r.calls[0], want) {
		t.Errorf("calls = %q; want %q", r.calls, want)
	}
	if r.limit != MaxOutput {
		t.Errorf("limit = %d", r.limit)
	}
	if out.String() != "added 3 packages\n" {
		t.Errorf("out = %q", out.String())
	}
	if !slices.Equal(f.Helper, helper) {
		t.Errorf("Helper changed: %q", f.Helper)
	}
}

func TestUninstall(t *testing.T) {
	r := &fakeRunner{out: []byte("removed 1 package\n")}
	f := &Fallback{Runner: r, Helper: helper}
	var out bytes.Buffer
	if err := f.Uninstall(context.Background(), "homebridge-hue", &out); err != nil {
		t.Fatal(err)
	}
	want := append(slices.Clone(helper), "npm-uninstall", "homebridge-hue")
	if len(r.calls) != 1 || !slices.Equal(r.calls[0], want) {
		t.Errorf("calls = %q; want %q", r.calls, want)
	}
	if out.String() != "removed 1 package\n" {
		t.Errorf("out = %q", out.String())
	}
}

func TestValidationRunsNothing(t *testing.T) {
	r := &fakeRunner{}
	f := &Fallback{Runner: r, Helper: helper}
	ctx := context.Background()
	for _, c := range []struct{ name, version string }{
		{"homebridge-hue", "latest"},
		{"homebridge-hue", "v1.2.3"},
		{"homebridge-hue", "^1.2.3"},
		{"homebridge-hue", "1.2"},
		{"homebridge-hue", "01.2.3"},
		{"homebridge-hue", "1.2.3-01"},
		{"homebridge-hue", "1.2.3-a..b"},
		{"homebridge-hue", "1.2.3+"},
		{"homebridge-hue", "1.2.3-" + strings.Repeat("a", 60)},
		{"homebridge", "1.8.0"},
		{"homebridge-config-ui-x", "5.30.2"},
		{"lodash", "1.0.0"},
		{"Homebridge-hue", "1.0.0"},
		{"homebridge-hue;id", "1.0.0"},
		{"--registry=x", "1.0.0"},
		{"@scope/hue", "1.0.0"},
		{"", "1.0.0"},
	} {
		if err := f.Install(ctx, c.name, c.version, nil); err == nil {
			t.Errorf("Install(%q, %q) accepted", c.name, c.version)
		}
	}
	for _, name := range []string{"homebridge", "homebridge-config-ui-x", "homebridge-", "x", "homebridge-x 1"} {
		if err := f.Uninstall(ctx, name, nil); err == nil {
			t.Errorf("Uninstall(%q) accepted", name)
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("ran %d commands", len(r.calls))
	}
}

func TestValidVersion(t *testing.T) {
	for _, v := range []string{"0.0.0", "1.2.3", "1.0.0-alpha.1", "1.0.0-0", "1.0.0-rc-1", "1.0.0+build-1.2", "1.0.0-x.7.z.92+exp.sha.5114f85"} {
		if !validVersion(v) {
			t.Errorf("validVersion(%q) = false", v)
		}
	}
}

func TestNoHelper(t *testing.T) {
	r := &fakeRunner{}
	for _, h := range [][]string{nil, {""}} {
		f := &Fallback{Runner: r, Helper: h}
		if err := f.Uninstall(context.Background(), "homebridge-hue", nil); err == nil {
			t.Errorf("Helper %q accepted", h)
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("ran %d commands", len(r.calls))
	}
}

func TestUnsupported(t *testing.T) {
	r := &fakeRunner{err: errors.New("sudo failed: exit status 1: homebridge-mcp: helper: the npm fallback supports only the official apt package layout on Linux (this is darwin)")}
	f := &Fallback{Runner: r, Helper: helper}
	var out bytes.Buffer
	err := f.Install(context.Background(), "homebridge-hue", "1.0.0", &out)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v; want ErrUnsupported", err)
	}
	if !strings.Contains(err.Error(), "this is darwin") {
		t.Errorf("err lost the reason: %v", err)
	}
	if !strings.Contains(out.String(), "this is darwin") {
		t.Errorf("out = %q", out.String())
	}
}

func TestFailure(t *testing.T) {
	r := &fakeRunner{err: errors.New("sudo failed: exit status 1: npm ERR! 404 Not Found")}
	f := &Fallback{Runner: r, Helper: helper}
	var out bytes.Buffer
	err := f.Uninstall(context.Background(), "homebridge-hue", &out)
	if err == nil || errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "404 Not Found") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out.String(), "npm ERR! 404 Not Found") {
		t.Errorf("out = %q", out.String())
	}

	// A runner that returns output with its error: the output is kept as is.
	r = &fakeRunner{out: []byte("partial\n"), err: errors.New("exit status 1")}
	f.Runner = r
	out.Reset()
	if err := f.Uninstall(context.Background(), "homebridge-hue", &out); err == nil {
		t.Fatal("no error")
	}
	if out.String() != "partial\n" {
		t.Errorf("out = %q", out.String())
	}
}
