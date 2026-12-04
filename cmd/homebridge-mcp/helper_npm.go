package main

import (
	"io"
)

// Helper operations for the npm fallback (internal/hostnpm describes the
// commands they run and the one layout they accept).
const (
	opNpmInstall   = "npm-install"
	opNpmUninstall = "npm-uninstall"
)

// npmInstall runs npm-install <name> <version> (exactly two arguments): the
// name must pass hbui.ValidPluginName and start with "homebridge-" (after
// an optional scope), the version must be an exact semver version. It
// checks the layout (aptLayout), then runs npm as the service user,
// writing its combined output to stdout.
func npmInstall(args []string, stdout io.Writer) error {
	panic("not implemented")
}

// npmUninstall runs npm-uninstall <name> (exactly one argument), checked as
// for npmInstall.
func npmUninstall(args []string, stdout io.Writer) error {
	panic("not implemented")
}
