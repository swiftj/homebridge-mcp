package main

import "io"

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

// aptInstall runs apt-install-homebridge <version> (exactly one argument,
// three numbers without leading zeros, at most 32 characters):
//
//	/usr/bin/apt-mark unhold homebridge
//	/usr/bin/apt-get update
//	/usr/bin/apt-get install -y --allow-downgrades -o Dpkg::Options::=--force-confold homebridge=<version>
//
// It unholds first because apt-restore holds the package.
func aptInstall(args []string, stdout io.Writer) error {
	panic("not implemented")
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
	panic("not implemented")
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
	panic("not implemented")
}
