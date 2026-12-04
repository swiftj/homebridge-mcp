package hostops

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

func withHelper(args ...string) []string {
	return append(slices.Clone(helper), args...)
}

func TestHelperOperations(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		call func(o *Ops, out *bytes.Buffer) error
		want []string
	}{
		{"apt install", func(o *Ops, out *bytes.Buffer) error { return o.AptInstall(ctx, "1.8.5", out) },
			withHelper("apt-install-homebridge", "1.8.5")},
		{"apt restore", func(o *Ops, out *bytes.Buffer) error {
			return o.AptRestore(ctx, "opt-homebridge-1.8.5-1733300000", out)
		}, withHelper("apt-restore", "opt-homebridge-1.8.5-1733300000")},
		{"update node", func(o *Ops, out *bytes.Buffer) error { return o.UpdateNode(ctx, "22.12.0", out) },
			withHelper("update-node", "22.12.0")},
		{"rebuild all", func(o *Ops, out *bytes.Buffer) error { return o.Rebuild(ctx, "", out) },
			withHelper("rebuild")},
		{"rebuild one", func(o *Ops, out *bytes.Buffer) error { return o.Rebuild(ctx, "@scope/homebridge-x", out) },
			withHelper("rebuild", "@scope/homebridge-x")},
		{"service restart", func(o *Ops, out *bytes.Buffer) error { return o.ServiceRestart(ctx, out) },
			withHelper("service-restart")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &fakeRunner{out: []byte("line 1\nline 2\n")}
			o := &Ops{Runner: r, Helper: helper}
			var out bytes.Buffer
			if err := c.call(o, &out); err != nil {
				t.Fatal(err)
			}
			if len(r.calls) != 1 || !slices.Equal(r.calls[0], c.want) {
				t.Errorf("calls = %q; want %q", r.calls, c.want)
			}
			if r.limit != MaxOutput {
				t.Errorf("limit = %d", r.limit)
			}
			if out.String() != "line 1\nline 2\n" {
				t.Errorf("out = %q", out.String())
			}
			if !slices.Equal(o.Helper, helper) {
				t.Errorf("Helper changed: %q", o.Helper)
			}
		})
	}
}

func TestNilOutput(t *testing.T) {
	r := &fakeRunner{out: []byte("x\n"), err: errors.New("exit status 1")}
	o := &Ops{Runner: r, Helper: helper}
	if err := o.ServiceRestart(context.Background(), nil); err == nil {
		t.Fatal("no error")
	}
}

func TestAptSnapshot(t *testing.T) {
	r := &fakeRunner{out: []byte("archiving /opt/homebridge\nremoved opt-homebridge-1.8.3-1700000000\n  opt-homebridge-1.8.5-1733300000  \n\n\n")}
	o := &Ops{Runner: r, Helper: helper}
	var out bytes.Buffer
	id, err := o.AptSnapshot(context.Background(), &out)
	if err != nil {
		t.Fatal(err)
	}
	if id != "opt-homebridge-1.8.5-1733300000" {
		t.Errorf("id = %q", id)
	}
	if len(r.calls) != 1 || !slices.Equal(r.calls[0], withHelper("apt-snapshot")) {
		t.Errorf("calls = %q", r.calls)
	}
	if out.String() != string(r.out) {
		t.Errorf("out = %q", out.String())
	}

	for _, output := range []string{"", "\n\n", "done\n", "opt-homebridge-1.8.5-1733300000\nsomething else\n", "opt-homebridge-../x-1\n"} {
		r := &fakeRunner{out: []byte(output)}
		o := &Ops{Runner: r, Helper: helper}
		if id, err := o.AptSnapshot(context.Background(), nil); err == nil {
			t.Errorf("output %q: id %q accepted", output, id)
		}
	}

	r = &fakeRunner{err: errors.New("exit status 1: no space")}
	o = &Ops{Runner: r, Helper: helper}
	if _, err := o.AptSnapshot(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no space") {
		t.Errorf("err = %v", err)
	}
}

func TestSnapshotIDValid(t *testing.T) {
	for _, id := range []string{
		"opt-homebridge-1.8.5-1733300000",
		"opt-homebridge-1.0.0-0",
		"opt-homebridge-1.8.5~rc1+deb12u1-1733300000",
		"opt-homebridge-1.8.5-2-1733300000",
		"opt-homebridge-" + strings.Repeat("1", 128-len("opt-homebridge--1")) + "-1",
	} {
		if !SnapshotIDValid(id) {
			t.Errorf("SnapshotIDValid(%q) = false", id)
		}
	}
	for _, id := range []string{
		"", "opt-homebridge-", "opt-homebridge-1.8.5", "opt-homebridge-1.8.5-", "opt-homebridge--1733300000",
		"opt-homebridge-1.8.5-1733300000.tar.gz", "opt-homebridge-1.8.5-17333x", "opt-homebridge-1:1.8.5-1733300000",
		"opt-homebridge-1.8.5/../x-1", "../opt-homebridge-1.8.5-1733300000", "/var/backups/opt-homebridge-1.8.5-1",
		"opt-homebridge-1.8.5 -1", "opt-homebridge-1.8.5-1\n", "Opt-homebridge-1.8.5-1", "x-opt-homebridge-1.8.5-1",
		"opt-homebridge-1.8.5-1;id", "opt-homebridge-$(id)-1",
		"opt-homebridge-" + strings.Repeat("1", 128-len("opt-homebridge--1")+1) + "-1",
	} {
		if SnapshotIDValid(id) {
			t.Errorf("SnapshotIDValid(%q) = true", id)
		}
	}
}

func TestValidationRunsNothing(t *testing.T) {
	r := &fakeRunner{}
	o := &Ops{Runner: r, Helper: helper}
	ctx := context.Background()
	for _, v := range []string{
		"", "1.8", "1.8.5.1", "v1.8.5", "01.8.5", "1.08.5", "1.8.05", "1.8.5-1", "1.8.5~rc1", "1:1.8.5",
		"1.8.5 ", "1.8.5;id", "--help", "1.8.x", strings.Repeat("1", 31) + ".0.0",
	} {
		if err := o.AptInstall(ctx, v, nil); err == nil {
			t.Errorf("AptInstall(%q) accepted", v)
		}
	}
	for _, v := range []string{
		"", "22", "22.12", "22.11.0", "22.11.99", "21.99.99", "20.18.1", "v22.12.0", "=22.12.0", "^22.12.0",
		"22.12.0-rc.1", "22.12.0+b", "022.12.0", "22.12.0;id", "$(id)", "--help", "lts",
		"99999999999999999999.0.0", "22.12.0\n",
	} {
		if err := o.UpdateNode(ctx, v, nil); err == nil {
			t.Errorf("UpdateNode(%q) accepted", v)
		}
	}
	for _, name := range []string{
		"homebridge", "homebridge-config-ui-x", "homebridge-", "lodash", "Homebridge-hue", "homebridge-x;id",
		"--all", "../homebridge-x", "@scope/hue", "homebridge-x 1", "homebridge-x\n",
	} {
		if err := o.Rebuild(ctx, name, nil); err == nil {
			t.Errorf("Rebuild(%q) accepted", name)
		}
	}
	for _, id := range []string{"", "x", "../../etc/passwd", "opt-homebridge-1.8.5-1/../../x"} {
		if err := o.AptRestore(ctx, id, nil); err == nil {
			t.Errorf("AptRestore(%q) accepted", id)
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("ran %d commands: %q", len(r.calls), r.calls)
	}

	// Values at the edges are accepted.
	for _, v := range []string{"0.0.0", "2.0.28", "10.200.3000", strings.Repeat("1", 28) + ".0.0"} {
		if !validAptVersion(v) {
			t.Errorf("validAptVersion(%q) = false", v)
		}
	}
	for _, v := range []string{"22.12.0", "22.12.1", "22.13.0", "23.0.0", "100.0.0"} {
		if err := checkNodeVersion(v); err != nil {
			t.Errorf("checkNodeVersion(%q) = %v", v, err)
		}
	}
}

func TestNoHelper(t *testing.T) {
	r := &fakeRunner{}
	ctx := context.Background()
	for _, h := range [][]string{nil, {}, {""}} {
		o := &Ops{Runner: r, Helper: h}
		if err := o.ServiceRestart(ctx, nil); err == nil {
			t.Errorf("Helper %q accepted", h)
		}
		if _, err := o.AptSnapshot(ctx, nil); err == nil {
			t.Errorf("Helper %q accepted", h)
		}
		if err := o.UpdateNode(ctx, "22.12.0", nil); err == nil {
			t.Errorf("Helper %q accepted", h)
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("ran %d commands", len(r.calls))
	}
}

func TestUnsupported(t *testing.T) {
	r := &fakeRunner{err: errors.New("sudo failed: exit status 1: homebridge-mcp: helper update-node: not supported on this host: on the apt package layout Node.js comes with the homebridge package")}
	o := &Ops{Runner: r, Helper: helper}
	var out bytes.Buffer
	err := o.UpdateNode(context.Background(), "22.12.0", &out)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v; want ErrUnsupported", err)
	}
	if !strings.Contains(err.Error(), "comes with the homebridge package") {
		t.Errorf("err lost the reason: %v", err)
	}
	if !strings.Contains(out.String(), "comes with the homebridge package") {
		t.Errorf("out = %q", out.String())
	}
}

func TestFailure(t *testing.T) {
	r := &fakeRunner{err: errors.New("sudo failed: exit status 100: E: Version '9.9.9' for 'homebridge' was not found")}
	o := &Ops{Runner: r, Helper: helper}
	var out bytes.Buffer
	err := o.AptInstall(context.Background(), "9.9.9", &out)
	if err == nil || errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "was not found") || !strings.Contains(err.Error(), OpAptInstall) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out.String(), "was not found") {
		t.Errorf("out = %q", out.String())
	}

	// A runner that returns output with its error: the output is kept as is.
	r = &fakeRunner{out: []byte("partial\n"), err: errors.New("exit status 1")}
	o.Runner = r
	out.Reset()
	if err := o.Rebuild(context.Background(), "", &out); err == nil {
		t.Fatal("no error")
	}
	if out.String() != "partial\n" {
		t.Errorf("out = %q", out.String())
	}
}

func TestOutputLimit(t *testing.T) {
	r := &fakeRunner{out: bytes.Repeat([]byte("a"), MaxOutput+10)}
	o := &Ops{Runner: r, Helper: helper}
	var out bytes.Buffer
	if err := o.ServiceRestart(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != MaxOutput {
		t.Errorf("out has %d bytes", out.Len())
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestOutputWriteError(t *testing.T) {
	r := &fakeRunner{out: []byte("ok\n")}
	o := &Ops{Runner: r, Helper: helper}
	if err := o.ServiceRestart(context.Background(), failWriter{}); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("err = %v", err)
	}
}

func TestAptInstalledVersion(t *testing.T) {
	r := &fakeRunner{out: []byte("1.8.5\n")}
	o := &Ops{Runner: r, Helper: helper}
	v, err := o.AptInstalledVersion(context.Background())
	if err != nil || v != "1.8.5" {
		t.Fatalf("AptInstalledVersion = %q, %v", v, err)
	}
	want := []string{"dpkg-query", "-W", "-f", "${Version}", "homebridge"}
	if len(r.calls) != 1 || !slices.Equal(r.calls[0], want) {
		t.Errorf("calls = %q; want %q", r.calls, want)
	}
	if r.limit <= 0 {
		t.Errorf("limit = %d", r.limit)
	}

	// Without a helper too: it never uses one.
	o = &Ops{Runner: r}
	if _, err := o.AptInstalledVersion(context.Background()); err != nil {
		t.Errorf("without a helper: %v", err)
	}

	for _, c := range []struct {
		out    string
		err    error
		reason string
	}{
		{"", errors.New(`dpkg-query failed: exit status 1: dpkg-query: no packages found matching homebridge`), "no packages found"},
		{"", errors.New(`exec: "dpkg-query": executable file not found in $PATH`), "executable file not found"},
		{"", nil, "no version"},
		{"  \n", nil, "no version"},
	} {
		r := &fakeRunner{out: []byte(c.out), err: c.err}
		o := &Ops{Runner: r}
		v, err := o.AptInstalledVersion(context.Background())
		if !errors.Is(err, ErrNotInstalled) || !strings.Contains(err.Error(), c.reason) {
			t.Errorf("AptInstalledVersion(%q, %v) = %q, %v", c.out, c.err, v, err)
		}
	}
}
