package main

import "io"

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

// updateNode runs update-node <version> (exactly one argument: an exact
// semver version, at least 22.12.0, which hb-service refuses below):
// hb-service update-node <version> as root. hb-service is found at
// /usr/bin/hb-service or /usr/local/bin/hb-service on Linux and
// /usr/local/bin/hb-service on macOS; it (and the file a symbolic link
// points to) must be owned by root and not writable by group or others.
// Refused on the apt package layout (/opt/homebridge with the homebridge
// package installed): there Node.js comes with the package.
func updateNode(args []string, stdout io.Writer) error {
	panic("not implemented")
}

// rebuild runs rebuild [<name>] (at most one argument, a plugin name as
// npm-install accepts). On the apt layout: /opt/homebridge/bin/npm rebuild
// [<name>] as the homebridge user in /var/lib/homebridge, as npm-install
// runs npm. Elsewhere, with hb-service found as for update-node:
// hb-service rebuild --all as root; a name is refused there.
func rebuild(args []string, stdout io.Writer) error {
	panic("not implemented")
}

// serviceRestart runs service-restart (no arguments): on Linux
// /usr/bin/systemctl restart homebridge.service (refused when
// /etc/systemd/system/homebridge.service and
// /lib/systemd/system/homebridge.service are both missing); on macOS
// /bin/launchctl kickstart -k system/com.homebridge.server.
func serviceRestart(args []string, stdout io.Writer) error {
	panic("not implemented")
}
