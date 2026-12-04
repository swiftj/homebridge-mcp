package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Helper operations on the official Homebridge apt package (Linux only).
// The layout is checked first: /opt/homebridge is a root-owned directory
// and dpkg-query reports the homebridge package installed. Anything else is
// refused with a message containing "not supported on this host".
//
// Commands run without a shell, with only PATH=/usr/sbin:/usr/bin:/sbin:/bin
// and DEBIAN_FRONTEND=noninteractive in the environment, stdin empty,
// stdout and stderr both to the helper's stdout, killed after 30 minutes.
const (
	opAptInstall  = "apt-install-homebridge"
	opAptSnapshot = "apt-snapshot"
	opAptRestore  = "apt-restore"
)

// aptSnapshotDir holds the snapshots: root-owned, mode 0700, created if
// missing; a symbolic link or a directory with other owner or mode is
// refused.
const aptSnapshotDir = "/var/backups/homebridge-mcp"

// aptOptDir is the apt package's install directory.
const aptOptDir = "/opt/homebridge"

// aptTimeout is how long one command may run before its process group is
// killed.
const aptTimeout = 30 * time.Minute

// aptSpareSpace is the free space a snapshot needs on top of the size of
// /opt/homebridge.
const aptSpareSpace = 100 << 20

// aptKeep is how many snapshots are kept.
const aptKeep = 2

// aptMaxVersion and aptMaxID bound the arguments.
const (
	aptMaxVersion = 32
	aptMaxID      = 128
)

// Fixed programs and arguments.
const (
	aptMarkPath   = "/usr/bin/apt-mark"
	aptGetPath    = "/usr/bin/apt-get"
	aptDpkgQuery  = "/usr/bin/dpkg-query"
	aptSystemctl  = "/usr/bin/systemctl"
	aptPackage    = "homebridge"
	aptService    = "homebridge.service"
	aptIDPrefix   = "opt-homebridge-"
	aptArchiveExt = ".tar.gz"
)

// aptCommandEnv is the whole environment of every command.
var aptCommandEnv = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "DEBIAN_FRONTEND=noninteractive"}

// aptVersionRE is a version apt-install-homebridge accepts.
var aptVersionRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// aptIDRE is a snapshot id: the installed package version as dpkg reports
// it (digits, letters, "." and "~", starting with a digit) and the unix
// seconds of the snapshot.
var aptIDRE = regexp.MustCompile(`^opt-homebridge-([0-9][0-9A-Za-z.~]*)-([1-9][0-9]{0,18})$`)

// aptDpkgVersionRE is an installed version that can go into a snapshot id.
var aptDpkgVersionRE = regexp.MustCompile(`^[0-9][0-9A-Za-z.~]*$`)

// aptCommand is one command: the program's absolute path and its
// arguments (after the program).
type aptCommand struct {
	path string
	args []string
}

// argv returns the full argument vector.
func (c aptCommand) argv() []string { return append([]string{c.path}, c.args...) }

func (c aptCommand) String() string { return strings.Join(c.argv(), " ") }

// aptEnv holds what the apt operations depend on, so tests can replace it.
type aptEnv struct {
	goos        string
	optDir      string // /opt/homebridge
	snapshotDir string // aptSnapshotDir
	rootUID     uint32 // the owner required of optDir, snapshotDir and snapshots
	now         func() time.Time
	// run runs cmd with aptCommandEnv, empty stdin, and the given
	// outputs, within ctx.
	run func(ctx context.Context, cmd aptCommand, stdout, stderr io.Writer) error
	// freeSpace returns the bytes available to root on dir's filesystem.
	freeSpace func(dir string) (uint64, error)
	// lchown changes the owner of a path without following a symbolic link.
	lchown func(path string, uid, gid int) error
}

func defaultAptEnv() aptEnv {
	return aptEnv{
		goos:        runtime.GOOS,
		optDir:      aptOptDir,
		snapshotDir: aptSnapshotDir,
		rootUID:     0,
		now:         time.Now,
		run:         execApt,
		freeSpace:   aptFreeBytes,
		lchown:      os.Lchown,
	}
}

func (env aptEnv) restoreDir() string { return env.optDir + ".mcp-restore" }
func (env aptEnv) oldDir() string     { return env.optDir + ".mcp-old" }

// aptInstall runs apt-install-homebridge <version> (exactly one argument,
// three numbers without leading zeros, at most 32 characters):
//
//	/usr/bin/apt-mark unhold homebridge
//	/usr/bin/apt-get update
//	/usr/bin/apt-get install -y --allow-downgrades -o Dpkg::Options::=--force-confold homebridge=<version>
//
// It unholds first because apt-restore holds the package.
func aptInstall(args []string, stdout io.Writer) error {
	return aptInstallWith(defaultAptEnv(), args, stdout)
}

// aptSnapshot runs apt-snapshot (no arguments): archives /opt/homebridge
// (regular files, directories and symbolic links with their modes, owners
// and times; nothing else) as a gzip tar into aptSnapshotDir, named
// opt-homebridge-<installed apt version>-<unix seconds>.tar.gz, written to
// a temporary name and renamed when complete. It refuses when the free
// space there is less than the size of /opt/homebridge plus 100 MiB. It
// keeps the newest two snapshots, deleting older ones, and prints the new
// snapshot's id (the name without .tar.gz) as its last line.
func aptSnapshot(args []string, stdout io.Writer) error {
	return aptSnapshotWith(defaultAptEnv(), args, stdout)
}

// aptRestore runs apt-restore <id> (an id apt-snapshot printed; the file
// must be a regular file in aptSnapshotDir): stops homebridge.service,
// extracts the snapshot into /opt/homebridge.mcp-restore (removed first if
// left over), refusing entries with absolute paths, ".." or a path through
// a symbolic link, renames /opt/homebridge to /opt/homebridge.mcp-old and
// the restored tree into its place, removes the old tree, runs
// /usr/bin/apt-mark hold homebridge (so apt does not replace the restored
// files; dpkg still lists the newer version, which the output says), and
// starts homebridge.service. If extraction fails nothing is swapped and the
// service is started again.
func aptRestore(args []string, stdout io.Writer) error {
	return aptRestoreWith(defaultAptEnv(), args, stdout)
}

// aptValidVersion reports whether v is a version apt-install-homebridge
// accepts.
func aptValidVersion(v string) bool {
	return len(v) <= aptMaxVersion && aptVersionRE.MatchString(v)
}

// aptParseID checks a snapshot id and returns its unix seconds.
func aptParseID(id string) (int64, bool) {
	if len(id) > aptMaxID {
		return 0, false
	}
	m := aptIDRE.FindStringSubmatch(id)
	if m == nil {
		return 0, false
	}
	secs, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return 0, false
	}
	return secs, true
}

// aptSay prints a progress line. A failed write to the helper's output is
// not a reason to stop half way through an operation.
func aptSay(w io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(w, format, a...)
}

// exec runs one command with the timeout, its output to stdout.
func (env aptEnv) exec(op string, cmd aptCommand, stdout io.Writer) error {
	aptSay(stdout, "%s: running %s\n", op, cmd)
	ctx, cancel := context.WithTimeout(context.Background(), aptTimeout)
	defer cancel()
	if err := env.run(ctx, cmd, stdout, stdout); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("helper %s: %s did not finish within %s: %w", op, cmd.path, aptTimeout, err)
		}
		return fmt.Errorf("helper %s: %s failed: %w", op, cmd, err)
	}
	return nil
}

// unsupported is the error for a host the apt operations do not run on.
func aptUnsupported(op, format string, a ...any) error {
	return fmt.Errorf("helper %s: not supported on this host: %s", op, fmt.Sprintf(format, a...))
}

// checkLayout checks the apt package layout and returns the installed
// version as dpkg reports it.
func (env aptEnv) checkLayout(op string) (string, error) {
	if env.goos != "linux" {
		return "", aptUnsupported(op, "the apt operations need the official Homebridge apt package on Linux (this is %s)", env.goos)
	}
	info, err := os.Lstat(env.optDir)
	switch {
	case err != nil:
		return "", aptUnsupported(op, "%v", err)
	case info.Mode()&os.ModeSymlink != 0:
		return "", aptUnsupported(op, "%s is a symbolic link", env.optDir)
	case !info.IsDir():
		return "", aptUnsupported(op, "%s is not a directory", env.optDir)
	}
	if owner, ok := fileOwner(info); !ok || owner != env.rootUID {
		return "", aptUnsupported(op, "%s is not owned by root", env.optDir)
	}

	var out, errOut bytes.Buffer
	cmd := aptCommand{path: aptDpkgQuery, args: []string{"-W", "-f", "${Version}", aptPackage}}
	ctx, cancel := context.WithTimeout(context.Background(), aptTimeout)
	defer cancel()
	if err := env.run(ctx, cmd, &out, &errOut); err != nil {
		msg := strings.TrimSpace(errOut.String())
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return "", aptUnsupported(op, "the %s apt package is not installed (dpkg-query: %v %s)", aptPackage, err, msg)
	}
	version := strings.TrimSpace(out.String())
	if version == "" || len(version) > 64 || strings.ContainsAny(version, " \t\r\n") {
		return "", aptUnsupported(op, "dpkg-query reports no usable version of the %s apt package (%q)", aptPackage, version)
	}
	return version, nil
}

// aptInstallWith is aptInstall in env.
func aptInstallWith(env aptEnv, args []string, stdout io.Writer) error {
	const op = opAptInstall
	if len(args) != 1 {
		return fmt.Errorf("helper %s: exactly one argument, the version", op)
	}
	version := args[0]
	if !aptValidVersion(version) {
		return fmt.Errorf("helper %s: %q is not a version of the form MAJOR.MINOR.PATCH", op, version)
	}
	installed, err := env.checkLayout(op)
	if err != nil {
		return err
	}
	aptSay(stdout, "%s: installed version %s, installing %s\n", op, installed, version)
	for _, cmd := range []aptCommand{
		{path: aptMarkPath, args: []string{"unhold", aptPackage}},
		{path: aptGetPath, args: []string{"update"}},
		{path: aptGetPath, args: []string{"install", "-y", "--allow-downgrades", "-o", "Dpkg::Options::=--force-confold", aptPackage + "=" + version}},
	} {
		if err := env.exec(op, cmd, stdout); err != nil {
			return err
		}
	}
	aptSay(stdout, "%s: done\n", op)
	return nil
}

// checkSnapshotDir checks the snapshot directory, creating it when create
// is set and it is missing.
func (env aptEnv) checkSnapshotDir(op string, create bool) error {
	dir := env.snapshotDir
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return fmt.Errorf("helper %s: %w", op, err)
		}
		info, err = os.Lstat(dir)
	}
	switch {
	case err != nil:
		return fmt.Errorf("helper %s: snapshot directory: %w", op, err)
	case info.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("helper %s: %s is a symbolic link", op, dir)
	case !info.IsDir():
		return fmt.Errorf("helper %s: %s is not a directory", op, dir)
	case info.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("helper %s: %s is accessible to group or others (mode %v)", op, dir, info.Mode().Perm())
	}
	if owner, ok := fileOwner(info); !ok || owner != env.rootUID {
		return fmt.Errorf("helper %s: %s is not owned by root", op, dir)
	}
	return nil
}

// aptEntry is one file to archive.
type aptEntry struct {
	rel  string // slash-separated, relative to the root; "." for the root
	path string
	info fs.FileInfo
}

// aptSnapshotWith is aptSnapshot in env.
func aptSnapshotWith(env aptEnv, args []string, stdout io.Writer) error {
	const op = opAptSnapshot
	if len(args) != 0 {
		return fmt.Errorf("helper %s: takes no arguments", op)
	}
	installed, err := env.checkLayout(op)
	if err != nil {
		return err
	}
	if !aptDpkgVersionRE.MatchString(installed) {
		return fmt.Errorf("helper %s: installed version %q cannot go into a snapshot id", op, installed)
	}
	id := fmt.Sprintf("%s%s-%d", aptIDPrefix, installed, env.now().Unix())
	if _, ok := aptParseID(id); !ok {
		return fmt.Errorf("helper %s: snapshot id %q is not valid", op, id)
	}
	if err := env.checkSnapshotDir(op, true); err != nil {
		return err
	}
	final := filepath.Join(env.snapshotDir, id+aptArchiveExt)
	if _, err := os.Lstat(final); err == nil {
		return fmt.Errorf("helper %s: %s already exists", op, final)
	}

	entries, size, err := aptCollect(env.optDir, stdout)
	if err != nil {
		return fmt.Errorf("helper %s: %w", op, err)
	}
	free, err := env.freeSpace(env.snapshotDir)
	if err != nil {
		return fmt.Errorf("helper %s: free space of %s: %w", op, env.snapshotDir, err)
	}
	if need := size + aptSpareSpace; free < need {
		return fmt.Errorf("helper %s: %s has %d MiB free; the snapshot needs %d MiB (%s is %d MiB, plus 100 MiB)",
			op, env.snapshotDir, free>>20, need>>20, env.optDir, size>>20)
	}

	aptSay(stdout, "%s: archiving %s (%d entries, %d MiB) to %s\n", op, env.optDir, len(entries), size>>20, final)
	if err := aptWriteSnapshot(final, entries); err != nil {
		return fmt.Errorf("helper %s: %w", op, err)
	}
	aptPrune(env.snapshotDir, op, stdout)
	aptSay(stdout, "%s: snapshot complete\n", op)
	_, err = fmt.Fprintln(stdout, id)
	return err
}

// aptCollect walks root without following symbolic links and returns what
// to archive and the total size of its regular files. Other file types are
// skipped with a line on out.
func aptCollect(root string, out io.Writer) ([]aptEntry, uint64, error) {
	var entries []aptEntry
	var size uint64
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info() // Lstat
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		mode := info.Mode()
		switch {
		case mode.IsDir(), mode&os.ModeSymlink != 0:
		case mode.IsRegular():
			size += uint64(info.Size())
		default:
			aptSay(out, "skipping %s: not a regular file, directory or symbolic link (%v)\n", p, mode.Type())
			return nil
		}
		entries = append(entries, aptEntry{rel: rel, path: p, info: info})
		return nil
	})
	return entries, size, err
}

// aptWriteSnapshot writes the archive to a temporary name next to final,
// syncs it and renames it into place.
func aptWriteSnapshot(final string, entries []aptEntry) (err error) {
	dir := filepath.Dir(final)
	tmp := filepath.Join(dir, "."+filepath.Base(final)+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|aptNoFollow, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	bw := bufio.NewWriterSize(f, 1<<20)
	zw := gzip.NewWriter(bw)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		if err := aptArchiveEntry(tw, e); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, final); err != nil {
		return err
	}
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// aptArchiveEntry writes one entry. A regular file is opened without
// following a symbolic link and must still be the file that was walked.
func aptArchiveEntry(tw *tar.Writer, e aptEntry) error {
	info := e.info
	var link string
	var f *os.File
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		var err error
		if link, err = os.Readlink(e.path); err != nil {
			return err
		}
	case info.Mode().IsRegular():
		var err error
		f, err = os.OpenFile(e.path, os.O_RDONLY|aptNoFollow, 0)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		cur, err := f.Stat()
		if err != nil {
			return err
		}
		if !cur.Mode().IsRegular() || !os.SameFile(cur, info) {
			return fmt.Errorf("%s changed while archiving", e.path)
		}
		info = cur
	}
	hdr, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return err
	}
	switch {
	case e.rel == ".":
		hdr.Name = "./"
	case info.IsDir():
		hdr.Name = e.rel + "/"
	default:
		hdr.Name = e.rel
	}
	hdr.Uname, hdr.Gname = "", ""
	hdr.AccessTime, hdr.ChangeTime = time.Time{}, time.Time{}
	hdr.Format = tar.FormatPAX
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("%s: %w", e.path, err)
	}
	if f != nil {
		n, err := io.Copy(tw, f)
		if err != nil {
			return fmt.Errorf("%s: %w", e.path, err)
		}
		if n != hdr.Size {
			return fmt.Errorf("%s changed size while archiving", e.path)
		}
	}
	return nil
}

// aptPrune keeps the newest aptKeep snapshots in dir, by the unix seconds
// in their ids, and deletes the rest. Failures are reported, not returned:
// the new snapshot is complete either way.
func aptPrune(dir, op string, out io.Writer) {
	des, err := os.ReadDir(dir)
	if err != nil {
		aptSay(out, "%s: warning: cannot list %s to remove old snapshots: %v\n", op, dir, err)
		return
	}
	type snap struct {
		name string
		secs int64
	}
	var snaps []snap
	for _, de := range des {
		id, ok := strings.CutSuffix(de.Name(), aptArchiveExt)
		if !ok {
			continue
		}
		secs, ok := aptParseID(id)
		if !ok {
			continue
		}
		snaps = append(snaps, snap{de.Name(), secs})
	}
	sort.Slice(snaps, func(i, j int) bool {
		if snaps[i].secs != snaps[j].secs {
			return snaps[i].secs > snaps[j].secs
		}
		return snaps[i].name > snaps[j].name
	})
	for i := aptKeep; i < len(snaps); i++ {
		p := filepath.Join(dir, snaps[i].name)
		if err := os.Remove(p); err != nil {
			aptSay(out, "%s: warning: cannot remove old snapshot %s: %v\n", op, p, err)
			continue
		}
		aptSay(out, "%s: removed old snapshot %s\n", op, p)
	}
}

// aptRestoreWith is aptRestore in env.
func aptRestoreWith(env aptEnv, args []string, stdout io.Writer) error {
	const op = opAptRestore
	if len(args) != 1 {
		return fmt.Errorf("helper %s: exactly one argument, the snapshot id", op)
	}
	id := args[0]
	if _, ok := aptParseID(id); !ok {
		return fmt.Errorf("helper %s: %q is not a snapshot id", op, id)
	}
	snapVersion := aptIDRE.FindStringSubmatch(id)[1]
	installed, err := env.checkLayout(op)
	if err != nil {
		return err
	}
	if err := env.checkSnapshotDir(op, false); err != nil {
		return err
	}
	archive := filepath.Join(env.snapshotDir, id+aptArchiveExt)
	info, err := os.Lstat(archive)
	switch {
	case err != nil:
		return fmt.Errorf("helper %s: %w", op, err)
	case !info.Mode().IsRegular():
		return fmt.Errorf("helper %s: %s is not a regular file", op, archive)
	}
	if owner, ok := fileOwner(info); !ok || owner != env.rootUID {
		return fmt.Errorf("helper %s: %s is not owned by root", op, archive)
	}
	f, err := os.OpenFile(archive, os.O_RDONLY|aptNoFollow, 0)
	if err != nil {
		return fmt.Errorf("helper %s: %w", op, err)
	}
	defer func() { _ = f.Close() }()
	if cur, err := f.Stat(); err != nil || !os.SameFile(cur, info) {
		return fmt.Errorf("helper %s: %s changed while opening it", op, archive)
	}

	start := aptCommand{path: aptSystemctl, args: []string{"start", aptService}}
	startAgain := func(cause error) error {
		if err := env.exec(op, start, stdout); err != nil {
			return errors.Join(cause, err)
		}
		return cause
	}

	aptSay(stdout, "%s: restoring %s (homebridge %s; dpkg lists %s)\n", op, archive, snapVersion, installed)
	if err := env.exec(op, aptCommand{path: aptSystemctl, args: []string{"stop", aptService}}, stdout); err != nil {
		return err
	}

	restore, old := env.restoreDir(), env.oldDir()
	for _, p := range []string{restore, old} {
		if _, err := os.Lstat(p); err == nil {
			aptSay(stdout, "%s: removing leftover %s\n", op, p)
			if err := os.RemoveAll(p); err != nil {
				return startAgain(fmt.Errorf("helper %s: %w", op, err))
			}
		}
	}

	aptSay(stdout, "%s: extracting into %s\n", op, restore)
	if err := aptExtract(env, f, restore); err != nil {
		aptSay(stdout, "%s: extraction failed, nothing was changed: %v\n", op, err)
		if rerr := os.RemoveAll(restore); rerr != nil {
			aptSay(stdout, "%s: warning: cannot remove %s: %v\n", op, restore, rerr)
		}
		return startAgain(fmt.Errorf("helper %s: extracting %s: %w", op, archive, err))
	}

	aptSay(stdout, "%s: moving %s to %s and %s into its place\n", op, env.optDir, old, restore)
	if err := os.Rename(env.optDir, old); err != nil {
		_ = os.RemoveAll(restore)
		return startAgain(fmt.Errorf("helper %s: %w", op, err))
	}
	if err := os.Rename(restore, env.optDir); err != nil {
		if berr := os.Rename(old, env.optDir); berr != nil {
			err = errors.Join(err, fmt.Errorf("putting %s back: %w", env.optDir, berr))
		}
		_ = os.RemoveAll(restore)
		return startAgain(fmt.Errorf("helper %s: %w", op, err))
	}
	aptSay(stdout, "%s: removing %s\n", op, old)
	if err := os.RemoveAll(old); err != nil {
		aptSay(stdout, "%s: warning: cannot remove %s: %v\n", op, old, err)
	}

	holdErr := env.exec(op, aptCommand{path: aptMarkPath, args: []string{"hold", aptPackage}}, stdout)
	if holdErr == nil {
		aptSay(stdout, "%s: the %s package is on hold; dpkg still lists version %s, the files in %s are from %s\n",
			op, aptPackage, installed, env.optDir, snapVersion)
	} else {
		aptSay(stdout, "%s: warning: could not hold the %s package; apt may replace the restored files (dpkg lists %s, the files are from %s)\n",
			op, aptPackage, installed, snapVersion)
	}
	if err := env.exec(op, start, stdout); err != nil {
		return errors.Join(holdErr, err)
	}
	if holdErr != nil {
		return holdErr
	}
	aptSay(stdout, "%s: done\n", op)
	return nil
}

// aptDirMeta is a directory's metadata, applied after its contents are
// extracted.
type aptDirMeta struct {
	path string
	hdr  *tar.Header
}

// aptEntryName checks an archive entry name and returns it cleaned
// (slash-separated, relative, "." for the root).
func aptEntryName(hdr *tar.Header) (string, error) {
	name := hdr.Name
	if hdr.Typeflag == tar.TypeDir {
		name = strings.TrimSuffix(name, "/")
	}
	switch {
	case name == "" || strings.ContainsRune(name, 0) || strings.Contains(name, "\\"):
		return "", fmt.Errorf("entry %q: bad name", hdr.Name)
	case strings.HasPrefix(name, "/"):
		return "", fmt.Errorf("entry %q: absolute path", hdr.Name)
	case name == "./" || name == ".":
		if hdr.Typeflag != tar.TypeDir {
			return "", fmt.Errorf("entry %q: the root must be a directory", hdr.Name)
		}
		return ".", nil
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", fmt.Errorf("entry %q: has a .. component", hdr.Name)
		}
	}
	if path.Clean(name) != name {
		return "", fmt.Errorf("entry %q: not a clean path", hdr.Name)
	}
	return name, nil
}

// aptFileMode is the permission bits (with setuid, setgid and sticky) of
// hdr.
func aptFileMode(hdr *tar.Header) os.FileMode {
	return hdr.FileInfo().Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)
}

// aptExtract extracts the gzip tar r into dest, which must not exist. It
// accepts only directories, regular files and symbolic links, never writes
// through a symbolic link (every parent must be a directory this
// extraction created, files are created exclusively without following
// links), and applies modes, owners and modification times.
func aptExtract(env aptEnv, r io.Reader, dest string) error {
	zr, err := gzip.NewReader(bufio.NewReaderSize(r, 1<<20))
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	created := map[string]bool{".": true}
	var dirs []aptDirMeta
	var rootHdr *tar.Header
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name, err := aptEntryName(hdr)
		if err != nil {
			return err
		}
		if name == "." {
			if rootHdr != nil {
				return errors.New("entry \".\": duplicate root")
			}
			rootHdr = hdr
			continue
		}
		parent := path.Dir(name)
		if !created[parent] {
			return fmt.Errorf("entry %q: parent %q is not a directory extracted before it", hdr.Name, parent)
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if err := aptCheckParents(dest, parent); err != nil {
			return fmt.Errorf("entry %q: %w", hdr.Name, err)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.Mkdir(target, 0o700); err != nil {
				return err
			}
			created[name] = true
			dirs = append(dirs, aptDirMeta{path: target, hdr: hdr})
		case tar.TypeReg:
			if err := aptExtractFile(env, tr, target, hdr); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if hdr.Linkname == "" || strings.ContainsRune(hdr.Linkname, 0) {
				return fmt.Errorf("entry %q: bad link target", hdr.Name)
			}
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
			if err := env.lchown(target, hdr.Uid, hdr.Gid); err != nil {
				return err
			}
		default:
			return fmt.Errorf("entry %q: type %q is not a directory, regular file or symbolic link", hdr.Name, hdr.Typeflag)
		}
	}
	// Directories last, deepest first, so their modes do not get in the
	// way of extraction and their times stay as recorded.
	if rootHdr != nil {
		dirs = append([]aptDirMeta{{path: dest, hdr: rootHdr}}, dirs...)
	} else if err := os.Chmod(dest, 0o755); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := env.lchown(d.path, d.hdr.Uid, d.hdr.Gid); err != nil {
			return err
		}
		if err := os.Chmod(d.path, aptFileMode(d.hdr)); err != nil {
			return err
		}
		if err := os.Chtimes(d.path, d.hdr.ModTime, d.hdr.ModTime); err != nil {
			return err
		}
	}
	return nil
}

// aptCheckParents checks that every directory from dest down to rel (a
// cleaned relative directory) is a real directory, not a symbolic link.
func aptCheckParents(dest, rel string) error {
	p := dest
	if rel == "." {
		return nil
	}
	for _, part := range strings.Split(rel, "/") {
		p = filepath.Join(p, part)
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is not a directory", p)
		}
	}
	return nil
}

// aptExtractFile creates target exclusively, without following a symbolic
// link, and writes the entry's contents, owner, mode and time.
func aptExtractFile(env aptEnv, r io.Reader, target string, hdr *tar.Header) error {
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|aptNoFollow, 0o600)
	if err != nil {
		return err
	}
	err = aptFillFile(env, f, r, target, hdr)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Chtimes(target, hdr.ModTime, hdr.ModTime)
}

// aptFillFile writes the contents, owner and mode of a new file.
func aptFillFile(env aptEnv, f *os.File, r io.Reader, target string, hdr *tar.Header) error {
	n, err := io.Copy(f, r)
	if err != nil {
		return err
	}
	if n != hdr.Size {
		return fmt.Errorf("entry %q: short contents", hdr.Name)
	}
	if err := env.lchown(target, hdr.Uid, hdr.Gid); err != nil {
		return err
	}
	return f.Chmod(aptFileMode(hdr))
}
