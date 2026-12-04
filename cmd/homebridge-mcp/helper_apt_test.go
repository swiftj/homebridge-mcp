package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// aptFake is a fake host for the apt operations: an /opt/homebridge and a
// snapshot directory under a temporary directory, owned by the current
// user (who stands in for root), and a recording command runner.
type aptFake struct {
	env       aptEnv
	root      string
	calls     []string
	dpkg      string           // what dpkg-query prints
	dpkgErr   error            // dpkg-query's failure
	fail      map[string]error // command line -> failure
	free      uint64
	chowns    map[string][2]int
	freeCalls []string
}

func newAptFake(t *testing.T) *aptFake {
	t.Helper()
	root := t.TempDir()
	f := &aptFake{
		root:   root,
		dpkg:   "1.8.4",
		fail:   map[string]error{},
		free:   1 << 40,
		chowns: map[string][2]int{},
	}
	f.env = aptEnv{
		goos:        "linux",
		optDir:      filepath.Join(root, "opt", "homebridge"),
		snapshotDir: filepath.Join(root, "var", "backups", "homebridge-mcp"),
		rootUID:     uint32(os.Getuid()),
		now:         func() time.Time { return time.Unix(1764800000, 0) },
		run: func(_ context.Context, cmd aptCommand, stdout, stderr io.Writer) error {
			line := cmd.String()
			f.calls = append(f.calls, line)
			if cmd.path == aptDpkgQuery {
				if f.dpkgErr != nil {
					_, _ = io.WriteString(stderr, "dpkg-query: no packages found matching homebridge\n")
					return f.dpkgErr
				}
				_, err := io.WriteString(stdout, f.dpkg)
				return err
			}
			aptSay(stdout, "output of %s\n", line)
			return f.fail[line]
		},
		freeSpace: func(dir string) (uint64, error) {
			f.freeCalls = append(f.freeCalls, dir)
			return f.free, nil
		},
		lchown: func(p string, uid, gid int) error {
			f.chowns[p] = [2]int{uid, gid}
			return nil
		},
	}
	mustMkdir(t, f.env.optDir)
	mustMkdir(t, filepath.Dir(f.env.snapshotDir))
	return f
}

const (
	aptDpkgCall  = "/usr/bin/dpkg-query -W -f ${Version} homebridge"
	aptStopCall  = "/usr/bin/systemctl stop homebridge.service"
	aptStartCall = "/usr/bin/systemctl start homebridge.service"
	aptHoldCall  = "/usr/bin/apt-mark hold homebridge"
)

func TestAptValidVersion(t *testing.T) {
	for _, v := range []string{"0.0.0", "1.11.1", "2.0.28", "10.200.3000"} {
		if !aptValidVersion(v) {
			t.Errorf("aptValidVersion(%q) = false", v)
		}
	}
	for _, v := range []string{
		"", "1", "1.2", "1.2.3.4", "01.2.3", "1.02.3", "1.2.03", "v1.2.3", "1.2.3-beta.1",
		"1.2.3+b", "2.0.29~beta.1", "1.2.3-1", "2.0.28; rm -rf /", "2.0.28 ", " 2.0.28", "2.0.28\n",
		"1.2.3\x00", "-1.2.3", "1.2.x", "=1.2.3", "1.2." + strings.Repeat("9", 30), "--force",
	} {
		if aptValidVersion(v) {
			t.Errorf("aptValidVersion(%q) = true", v)
		}
	}
}

func TestAptParseID(t *testing.T) {
	good := map[string]int64{
		"opt-homebridge-1.8.4-1764800000":                    1764800000,
		"opt-homebridge-2.0.29~beta.20261203-1764800000":     1764800000,
		"opt-homebridge-1.3.8.1-1":                           1,
		"opt-homebridge-1.8.4-999999999999999999":            999999999999999999,
		"opt-homebridge-2.0.0~rc1-1764800000":                1764800000,
		"opt-homebridge-" + strings.Repeat("1", 100) + "-17": 17,
	}
	for id, want := range good {
		if got, ok := aptParseID(id); !ok || got != want {
			t.Errorf("aptParseID(%q) = %d, %v; want %d", id, got, ok, want)
		}
	}
	for _, id := range []string{
		"", "../x", "x", "opt-homebridge-", "opt-homebridge-1.8.4", "opt-homebridge-1.8.4-",
		"opt-homebridge-1.8.4-0", "opt-homebridge-1.8.4-01", "opt-homebridge--1764800000",
		"opt-homebridge-1.8.4-1764800000.tar.gz", "opt-homebridge-1.8.4-1-1",
		"opt-homebridge-1.8.4/../../etc-1764800000", "opt-homebridge-../x-1764800000",
		"opt-homebridge-1.8.4-1764800000; rm -rf /", "opt-homebridge-1.8.4-1764800000\n",
		"opt-homebridge-1:1.8.4-1764800000", "opt-homebridge-1.8.4+b1-1764800000",
		"opt-homebridge-v1.8.4-1764800000", "opt-homebridge-1.8.4 -1764800000",
		"opt-homebridge-1.8.4-99999999999999999999", "/var/backups/opt-homebridge-1.8.4-1",
		"opt-homebridge-" + strings.Repeat("1", 120) + "-17",
	} {
		if _, ok := aptParseID(id); ok {
			t.Errorf("aptParseID(%q) accepted", id)
		}
	}
}

func TestAptBadArgumentsRunNothing(t *testing.T) {
	f := newAptFake(t)
	cases := []struct {
		name string
		run  func([]string) error
		args []string
	}{
		{"install none", f.install, nil},
		{"install two", f.install, []string{"1.2.3", "1.2.4"}},
		{"install injection", f.install, []string{"2.0.28; rm"}},
		{"install option", f.install, []string{"--reinstall"}},
		{"install bad version", f.install, []string{"1.2"}},
		{"install path", f.install, []string{"../x"}},
		{"snapshot args", f.snapshot, []string{"x"}},
		{"restore none", f.restore, nil},
		{"restore two", f.restore, []string{"opt-homebridge-1.8.4-1", "opt-homebridge-1.8.4-2"}},
		{"restore path", f.restore, []string{"../x"}},
		{"restore traversal", f.restore, []string{"opt-homebridge-1.8.4/../../../etc/shadow-1"}},
		{"restore injection", f.restore, []string{"opt-homebridge-1.8.4-1; rm"}},
	}
	for _, c := range cases {
		if err := c.run(c.args); err == nil {
			t.Errorf("%s: accepted %q", c.name, c.args)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("ran %q", f.calls)
	}
}

func (f *aptFake) install(args []string) error {
	return aptInstallWith(f.env, args, io.Discard)
}

func (f *aptFake) snapshot(args []string) error {
	return aptSnapshotWith(f.env, args, io.Discard)
}

func (f *aptFake) restore(args []string) error {
	return aptRestoreWith(f.env, args, io.Discard)
}

func TestAptLayoutRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f *aptFake)
	}{
		{"not linux", func(_ *testing.T, f *aptFake) { f.env.goos = "darwin" }},
		{"missing", func(t *testing.T, f *aptFake) {
			if err := os.Remove(f.env.optDir); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, f *aptFake) {
			real := filepath.Join(f.root, "real")
			mustMkdir(t, real)
			if err := os.Remove(f.env.optDir); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, f.env.optDir); err != nil {
				t.Fatal(err)
			}
		}},
		{"file", func(t *testing.T, f *aptFake) {
			if err := os.Remove(f.env.optDir); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, f.env.optDir, "")
		}},
		{"not root", func(_ *testing.T, f *aptFake) { f.env.rootUID = uint32(os.Getuid()) + 1 }},
		{"dpkg fails", func(_ *testing.T, f *aptFake) { f.dpkgErr = errors.New("exit status 1") }},
		{"dpkg empty", func(_ *testing.T, f *aptFake) { f.dpkg = "" }},
		{"dpkg odd", func(_ *testing.T, f *aptFake) { f.dpkg = "1.8.4 extra" }},
	}
	for _, c := range cases {
		for _, op := range []string{opAptInstall, opAptSnapshot, opAptRestore} {
			f := newAptFake(t)
			c.setup(t, f)
			var err error
			switch op {
			case opAptInstall:
				err = f.install([]string{"1.8.4"})
			case opAptSnapshot:
				err = f.snapshot(nil)
			case opAptRestore:
				err = f.restore([]string{"opt-homebridge-1.8.4-1764800000"})
			}
			if err == nil || !strings.Contains(err.Error(), "not supported on this host") {
				t.Errorf("%s %s: err = %v", c.name, op, err)
			}
			for _, call := range f.calls {
				if call != aptDpkgCall {
					t.Errorf("%s %s: ran %q", c.name, op, call)
				}
			}
		}
	}
}

func TestAptInstallCommands(t *testing.T) {
	f := newAptFake(t)
	var out bytes.Buffer
	if err := aptInstallWith(f.env, []string{"1.8.5"}, &out); err != nil {
		t.Fatal(err)
	}
	want := []string{
		aptDpkgCall,
		"/usr/bin/apt-mark unhold homebridge",
		"/usr/bin/apt-get update",
		"/usr/bin/apt-get install -y --allow-downgrades -o Dpkg::Options::=--force-confold homebridge=1.8.5",
	}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q\nwant %q", f.calls, want)
	}
	if !strings.Contains(out.String(), "output of /usr/bin/apt-get update") {
		t.Errorf("command output not passed on: %s", out.String())
	}

	// A failing step stops the sequence.
	f = newAptFake(t)
	f.fail["/usr/bin/apt-get update"] = errors.New("exit status 100")
	err := aptInstallWith(f.env, []string{"1.8.5"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "apt-get update") {
		t.Errorf("err = %v", err)
	}
	if len(f.calls) != 3 {
		t.Errorf("calls = %q", f.calls)
	}
}

func TestAptCommandEnv(t *testing.T) {
	want := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "DEBIAN_FRONTEND=noninteractive"}
	if !slices.Equal(aptCommandEnv, want) {
		t.Errorf("aptCommandEnv = %q", aptCommandEnv)
	}
}

func TestExecApt(t *testing.T) {
	if _, err := os.Stat("/usr/bin/env"); err != nil {
		t.Skip("no /usr/bin/env")
	}
	var out bytes.Buffer
	if err := execApt(context.Background(), aptCommand{path: "/usr/bin/env"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(out.String()), "\n")
	slices.Sort(got)
	want := slices.Clone(aptCommandEnv)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("environment = %q, want %q", got, want)
	}

	// Killed when the context ends.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := execApt(ctx, aptCommand{path: "/bin/sleep", args: []string{"30"}}, io.Discard, io.Discard)
	if err == nil || time.Since(start) > 10*time.Second {
		t.Errorf("err = %v after %s", err, time.Since(start))
	}
}

// aptManifestEntry describes one file of a tree, for comparisons.
type aptManifestEntry struct {
	mode  fs.FileMode
	data  string
	link  string
	mtime int64
}

func aptManifest(t *testing.T, root string) map[string]aptManifestEntry {
	t.Helper()
	m := map[string]aptManifestEntry{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		e := aptManifestEntry{mode: info.Mode()}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			e.link, err = os.Readlink(p)
			if err != nil {
				return err
			}
		case info.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.data = string(b)
			e.mtime = info.ModTime().UnixNano()
		case info.IsDir():
			e.mtime = info.ModTime().UnixNano()
		default:
			return nil
		}
		m[rel] = e
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// aptBuildTree fills opt with files, directories and symbolic links.
func aptBuildTree(t *testing.T, opt string) {
	t.Helper()
	mustMkdir(t, filepath.Join(opt, "bin"))
	mustMkdir(t, filepath.Join(opt, "lib", "node_modules", "npm", "bin"))
	mustMkdir(t, filepath.Join(opt, "empty"))
	mustMkdir(t, filepath.Join(opt, "readonly"))
	mustWrite(t, filepath.Join(opt, "bin", "node"), "#!node binary\n")
	mustWrite(t, filepath.Join(opt, "lib", "node_modules", "npm", "bin", "npm-cli.js"), "console.log('npm')\n")
	mustWrite(t, filepath.Join(opt, "lib", "big.bin"), strings.Repeat("0123456789abcdef", 100000))
	mustWrite(t, filepath.Join(opt, "secret"), "s")
	mustWrite(t, filepath.Join(opt, "lib", "empty-file"), "")
	for p, mode := range map[string]fs.FileMode{
		"bin/node": 0o755, "secret": 0o600, "lib/big.bin": 0o444, "lib": 0o750, "readonly": 0o555,
	} {
		if err := os.Chmod(filepath.Join(opt, p), mode); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"bin/npm":      "../lib/node_modules/npm/bin/npm-cli.js",
		"bin/absolute": "/etc/hosts",
		"dangling":     "does/not/exist",
		"bin/dirlink":  "../lib",
	} {
		if err := os.Symlink(target, filepath.Join(opt, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(opt, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Distinct times, children before parents.
	when := time.Unix(1700000000, 123456789)
	for _, p := range []string{
		"bin/node", "lib/node_modules/npm/bin/npm-cli.js", "lib/big.bin", "secret", "lib/empty-file",
		"lib/node_modules/npm/bin", "lib/node_modules/npm", "lib/node_modules", "lib", "bin", "empty", "readonly", ".",
	} {
		when = when.Add(time.Hour)
		if err := os.Chtimes(filepath.Join(opt, p), when, when); err != nil {
			t.Fatal(err)
		}
	}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return lines[len(lines)-1]
}

func TestAptSnapshotRestoreRoundTrip(t *testing.T) {
	f := newAptFake(t)
	opt := f.env.optDir
	aptBuildTree(t, opt)
	want := aptManifest(t, opt)
	delete(want, "fifo")

	var out bytes.Buffer
	if err := aptSnapshotWith(f.env, nil, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	id := lastLine(out.String())
	if id != "opt-homebridge-1.8.4-1764800000" {
		t.Fatalf("last line %q\n%s", id, out.String())
	}
	if !strings.Contains(out.String(), "skipping "+filepath.Join(opt, "fifo")) {
		t.Errorf("fifo not reported:\n%s", out.String())
	}
	if !slices.Equal(f.calls, []string{aptDpkgCall}) {
		t.Errorf("snapshot calls = %q", f.calls)
	}
	if !slices.Equal(f.freeCalls, []string{f.env.snapshotDir}) {
		t.Errorf("free space asked of %q", f.freeCalls)
	}
	dirInfo, err := os.Lstat(f.env.snapshotDir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("snapshot dir %v %v", dirInfo, err)
	}
	archive := filepath.Join(f.env.snapshotDir, id+".tar.gz")
	if info, err := os.Lstat(archive); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("archive %v %v", info, err)
	}
	if des, _ := os.ReadDir(f.env.snapshotDir); len(des) != 1 {
		t.Errorf("snapshot dir holds %d files", len(des))
	}

	// Change the tree, then restore.
	mustWrite(t, filepath.Join(opt, "added"), "new")
	if err := os.Chmod(filepath.Join(opt, "secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(opt, "bin", "npm")); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	out.Reset()
	if err := aptRestoreWith(f.env, []string{id}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if want := []string{aptDpkgCall, aptStopCall, aptHoldCall, aptStartCall}; !slices.Equal(f.calls, want) {
		t.Errorf("restore calls = %q\nwant %q", f.calls, want)
	}
	if !strings.Contains(out.String(), "dpkg still lists version 1.8.4") {
		t.Errorf("output does not mention the dpkg version:\n%s", out.String())
	}
	got := aptManifest(t, opt)
	for rel, w := range want {
		g, ok := got[rel]
		if !ok {
			t.Errorf("%s missing after restore", rel)
			continue
		}
		if g.mode != w.mode && (w.mode&os.ModeSymlink == 0 || g.mode&os.ModeSymlink == 0) {
			t.Errorf("%s: mode %v, want %v", rel, g.mode, w.mode)
		}
		if g.data != w.data || g.link != w.link {
			t.Errorf("%s: contents or link differ", rel)
		}
		if g.mtime != w.mtime {
			t.Errorf("%s: mtime %d, want %d", rel, g.mtime, w.mtime)
		}
	}
	for rel := range got {
		if _, ok := want[rel]; !ok {
			t.Errorf("%s present after restore", rel)
		}
	}
	for _, p := range []string{opt + ".mcp-restore", opt + ".mcp-old"} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s left behind: %v", p, err)
		}
	}
	// Every restored path was given its recorded owner.
	uid, gid := os.Getuid(), aptGid(t, filepath.Join(opt, "secret"))
	for rel := range want {
		p := filepath.Join(opt, rel)
		if rel == "." {
			p = opt
		}
		if c, ok := f.chowns[strings.Replace(p, opt, opt+".mcp-restore", 1)]; !ok || c[0] != uid || c[1] != gid {
			t.Errorf("%s: chown %v, %v; want %d:%d", rel, c, ok, uid, gid)
		}
	}
}

func aptGid(t *testing.T, p string) int {
	t.Helper()
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return int(info.Sys().(*syscall.Stat_t).Gid)
}

func TestAptSnapshotPrunes(t *testing.T) {
	f := newAptFake(t)
	aptBuildTree(t, f.env.optDir)
	if err := os.Mkdir(f.env.snapshotDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"opt-homebridge-1.8.1-100.tar.gz",
		"opt-homebridge-1.8.3-300.tar.gz",
		"opt-homebridge-1.8.2-200.tar.gz",
		"notes.txt",
		"opt-homebridge-1.8.0-050.tar.gz", // not a valid id, left alone
	} {
		mustWrite(t, filepath.Join(f.env.snapshotDir, name), "x")
	}
	var out bytes.Buffer
	if err := aptSnapshotWith(f.env, nil, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	des, err := os.ReadDir(f.env.snapshotDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, de := range des {
		names = append(names, de.Name())
	}
	want := []string{"notes.txt", "opt-homebridge-1.8.0-050.tar.gz", "opt-homebridge-1.8.3-300.tar.gz", "opt-homebridge-1.8.4-1764800000.tar.gz"}
	if !slices.Equal(names, want) {
		t.Errorf("snapshot dir = %q\nwant %q", names, want)
	}
	if lastLine(out.String()) != "opt-homebridge-1.8.4-1764800000" {
		t.Errorf("last line %q", lastLine(out.String()))
	}
}

func TestAptSnapshotFreeSpace(t *testing.T) {
	f := newAptFake(t)
	aptBuildTree(t, f.env.optDir)
	_, size, err := aptCollect(f.env.optDir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	f.free = size + aptSpareSpace - 1
	err = f.snapshot(nil)
	if err == nil || !strings.Contains(err.Error(), "MiB free") {
		t.Fatalf("err = %v", err)
	}
	if des, _ := os.ReadDir(f.env.snapshotDir); len(des) != 0 {
		t.Errorf("snapshot dir holds %d files", len(des))
	}
	f.free = size + aptSpareSpace
	if err := f.snapshot(nil); err != nil {
		t.Errorf("exactly enough space: %v", err)
	}
}

func TestAptSnapshotDirRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{"symlink", func(t *testing.T, dir string) {
			real := dir + ".real"
			if err := os.Mkdir(real, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, dir); err != nil {
				t.Fatal(err)
			}
		}},
		{"group readable", func(t *testing.T, dir string) {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o750); err != nil {
				t.Fatal(err)
			}
		}},
		{"file", func(t *testing.T, dir string) { mustWrite(t, dir, "") }},
	}
	for _, c := range cases {
		f := newAptFake(t)
		aptBuildTree(t, f.env.optDir)
		c.setup(t, f.env.snapshotDir)
		if err := f.snapshot(nil); err == nil {
			t.Errorf("%s: snapshot accepted", c.name)
		}
		if c.name != "file" {
			if _, err := os.Lstat(filepath.Join(f.env.snapshotDir, "opt-homebridge-1.8.4-1764800000.tar.gz")); err == nil {
				t.Errorf("%s: snapshot written", c.name)
			}
		}
	}
}

func TestAptRestoreRefusals(t *testing.T) {
	const id = "opt-homebridge-1.8.4-1764800000"
	cases := []struct {
		name  string
		setup func(t *testing.T, f *aptFake)
	}{
		{"no snapshot dir", func(*testing.T, *aptFake) {}},
		{"no snapshot", func(t *testing.T, f *aptFake) {
			if err := os.Mkdir(f.env.snapshotDir, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink snapshot", func(t *testing.T, f *aptFake) {
			if err := os.Mkdir(f.env.snapshotDir, 0o700); err != nil {
				t.Fatal(err)
			}
			other := filepath.Join(f.root, "other.tar.gz")
			aptWriteTestArchive(t, other, nil)
			if err := os.Symlink(other, filepath.Join(f.env.snapshotDir, id+".tar.gz")); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory snapshot", func(t *testing.T, f *aptFake) {
			mustMkdir(t, filepath.Join(f.env.snapshotDir, id+".tar.gz"))
			if err := os.Chmod(f.env.snapshotDir, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		f := newAptFake(t)
		c.setup(t, f)
		if err := f.restore([]string{id}); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
		if !slices.Equal(f.calls, []string{aptDpkgCall}) {
			t.Errorf("%s: calls %q", c.name, f.calls)
		}
	}
}

// aptTestEntry is one entry of a hand-made archive.
type aptTestEntry struct {
	hdr  tar.Header
	body string
}

func aptWriteTestArchive(t *testing.T, p string, entries []aptTestEntry) {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		hdr := e.hdr
		if hdr.Typeflag == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if hdr.Mode == 0 {
			hdr.Mode = 0o644
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}
		if e.body != "" {
			if _, err := io.WriteString(tw, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAptRestoreRefusesMaliciousArchives(t *testing.T) {
	const id = "opt-homebridge-1.8.4-1764800000"
	dir := func(name string) aptTestEntry {
		return aptTestEntry{hdr: tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755}}
	}
	file := func(name, body string) aptTestEntry {
		return aptTestEntry{hdr: tar.Header{Typeflag: tar.TypeReg, Name: name}, body: body}
	}
	link := func(name, target string) aptTestEntry {
		return aptTestEntry{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target}}
	}
	outside := t.TempDir()
	cases := map[string][]aptTestEntry{
		"absolute":         {dir("./"), file("/tmp/pwned", "x")},
		"absolute outside": {dir("./"), file(filepath.Join(outside, "pwned"), "x")},
		"dotdot":           {dir("./"), file("../pwned", "x")},
		"dotdot inside":    {dir("./"), dir("a/"), file("a/../../pwned", "x")},
		"not clean":        {dir("./"), dir("a/"), file("a//b", "x")},
		"dot prefix":       {dir("./"), file("./b", "x")},
		"through symlink":  {dir("./"), link("l", outside), file("l/pwned", "x")},
		"symlink dir":      {dir("./"), link("l", outside), dir("l/sub/")},
		"over symlink":     {dir("./"), link("l", filepath.Join(outside, "pwned")), file("l", "x")},
		"duplicate file":   {dir("./"), file("a", "x"), file("a", "y")},
		"duplicate root":   {dir("./"), dir("./")},
		"root as file":     {file(".", "x")},
		"missing parent":   {dir("./"), file("missing/x", "x")},
		"hard link":        {dir("./"), file("a", "x"), {hdr: tar.Header{Typeflag: tar.TypeLink, Name: "b", Linkname: "a"}}},
		"char device":      {dir("./"), {hdr: tar.Header{Typeflag: tar.TypeChar, Name: "null", Devmajor: 1, Devminor: 3}}},
		"block device":     {dir("./"), {hdr: tar.Header{Typeflag: tar.TypeBlock, Name: "sda", Devmajor: 8}}},
		"fifo":             {dir("./"), {hdr: tar.Header{Typeflag: tar.TypeFifo, Name: "fifo"}}},
		"empty name":       {dir("./"), file("", "x")},
		"backslash":        {dir("./"), file(`..\pwned`, "x")},
		"empty link":       {dir("./"), link("l", "")},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			f := newAptFake(t)
			marker := filepath.Join(f.env.optDir, "marker")
			mustWrite(t, marker, "original")
			if err := os.Mkdir(f.env.snapshotDir, 0o700); err != nil {
				t.Fatal(err)
			}
			aptWriteTestArchive(t, filepath.Join(f.env.snapshotDir, id+".tar.gz"), entries)
			var out bytes.Buffer
			err := aptRestoreWith(f.env, []string{id}, &out)
			if err == nil {
				t.Fatalf("accepted\n%s", out.String())
			}
			if !strings.Contains(err.Error(), "extracting") {
				t.Errorf("err = %v", err)
			}
			if b, err := os.ReadFile(marker); err != nil || string(b) != "original" {
				t.Errorf("/opt/homebridge changed: %q %v", b, err)
			}
			for _, p := range []string{f.env.optDir + ".mcp-restore", f.env.optDir + ".mcp-old"} {
				if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s left behind: %v", p, err)
				}
			}
			for _, p := range []string{filepath.Join(outside, "pwned"), filepath.Join(outside, "sub"), filepath.Join(filepath.Dir(f.env.optDir), "pwned")} {
				if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("wrote %s", p)
				}
			}
			if want := []string{aptDpkgCall, aptStopCall, aptStartCall}; !slices.Equal(f.calls, want) {
				t.Errorf("calls = %q, want %q", f.calls, want)
			}
			if !strings.Contains(out.String(), "nothing was changed") {
				t.Errorf("output:\n%s", out.String())
			}
		})
	}
}

func TestAptRestoreCorruptArchiveRestartsService(t *testing.T) {
	const id = "opt-homebridge-1.8.4-1764800000"
	f := newAptFake(t)
	if err := os.Mkdir(f.env.snapshotDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(f.env.snapshotDir, id+".tar.gz"), "not gzip")
	if err := os.Chmod(filepath.Join(f.env.snapshotDir, id+".tar.gz"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A leftover restore directory is removed first.
	mustWrite(t, f.env.optDir+".mcp-restore", "leftover")
	if err := f.restore([]string{id}); err == nil {
		t.Fatal("accepted")
	}
	if want := []string{aptDpkgCall, aptStopCall, aptStartCall}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q", f.calls)
	}
	if _, err := os.Lstat(f.env.optDir + ".mcp-restore"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("restore dir left: %v", err)
	}
}

func TestAptRestoreStopFailure(t *testing.T) {
	f := newAptFake(t)
	aptBuildTree(t, f.env.optDir)
	var out bytes.Buffer
	if err := aptSnapshotWith(f.env, nil, &out); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	f.fail[aptStopCall] = errors.New("exit status 1")
	if err := f.restore([]string{lastLine(out.String())}); err == nil {
		t.Fatal("accepted")
	}
	if want := []string{aptDpkgCall, aptStopCall}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q", f.calls)
	}
}

func TestAptRestoreHoldFailureStillStarts(t *testing.T) {
	f := newAptFake(t)
	aptBuildTree(t, f.env.optDir)
	var out bytes.Buffer
	if err := aptSnapshotWith(f.env, nil, &out); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	f.fail[aptHoldCall] = errors.New("exit status 1")
	if err := f.restore([]string{lastLine(out.String())}); err == nil {
		t.Fatal("hold failure not reported")
	}
	if want := []string{aptDpkgCall, aptStopCall, aptHoldCall, aptStartCall}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q", f.calls)
	}
}

func TestAptSnapshotRefusesUnusableVersion(t *testing.T) {
	f := newAptFake(t)
	f.dpkg = "1:1.8.4-1"
	if err := f.snapshot(nil); err == nil {
		t.Error("accepted")
	}
}
