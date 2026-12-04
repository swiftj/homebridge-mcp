package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/uitoken"
)

// The helper is the only part of the program that runs as root, through one
// sudoers rule (docs/configuration.md#privileged-operations). Its arguments
// come from the unprivileged server, which may be compromised, so every one
// is checked again here and nothing is passed to a shell.

// Helper operations.
const opMintUIToken = "mint-ui-token"

// defaultUIStorage is the Homebridge storage directory of the apt package
// and of hb-service on Linux.
const defaultUIStorage = "/var/lib/homebridge"

// uiTokenTTL is how long a minted Homebridge UI token is valid: the most the
// Homebridge UI accepts.
const uiTokenTTL = uitoken.MaxTTL

func helperCommand(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("helper: no operation (this subcommand is run by the server through sudo)")
	}
	switch args[0] {
	case opMintUIToken:
		return mintUIToken(args[1:], stdout, time.Now())
	case opNpmInstall:
		return npmInstall(args[1:], stdout)
	case opNpmUninstall:
		return npmUninstall(args[1:], stdout)
	case opAptInstall:
		return aptInstall(args[1:], stdout)
	case opAptSnapshot:
		return aptSnapshot(args[1:], stdout)
	case opAptRestore:
		return aptRestore(args[1:], stdout)
	case opUpdateNode:
		return updateNode(args[1:], stdout)
	case opRebuild:
		return rebuild(args[1:], stdout)
	case opServiceRestart:
		return serviceRestart(args[1:], stdout)
	}
	return fmt.Errorf("helper: unknown operation %q", args[0])
}

// mintUIToken prints one Homebridge UI service token, signed with the key in
// <storage>/.uix-secrets. Only the token leaves this process, never the key.
func mintUIToken(args []string, stdout io.Writer, now time.Time) error {
	if len(args) > 1 {
		return errors.New("helper mint-ui-token: at most one argument, the Homebridge storage directory")
	}
	storage := defaultUIStorage
	if len(args) == 1 {
		storage = args[0]
	}
	path, err := uiSecretsPath(storage, runtime.GOOS)
	if err != nil {
		return err
	}
	key, err := uitoken.ReadSecret(path)
	if err != nil {
		return err
	}
	token, err := uitoken.Mint(key, uitoken.DefaultService, true, uiTokenTTL, now)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, token)
	return err
}

// uiSecretsPath checks storage against the known Homebridge layouts and
// returns its key file. It refuses anything else, and refuses symbolic
// links, so the helper cannot be pointed at another file.
func uiSecretsPath(storage, goos string) (string, error) {
	if !filepath.IsAbs(storage) || filepath.Clean(storage) != storage {
		return "", fmt.Errorf("helper: storage directory %q must be a clean absolute path", storage)
	}
	if !knownStorage(storage, goos) {
		return "", fmt.Errorf("helper: %q is not a known Homebridge storage directory", storage)
	}
	path := filepath.Join(storage, ".uix-secrets")
	for _, p := range []string{storage, path} {
		info, err := os.Lstat(p)
		if err != nil {
			return "", fmt.Errorf("helper: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("helper: %s is a symbolic link", p)
		}
	}
	return path, nil
}

// knownStorage reports whether dir is a storage directory of a layout in
// docs/configuration.md#install-layout: /var/lib/homebridge on Linux, and
// ~<user>/.homebridge on macOS.
func knownStorage(dir, goos string) bool {
	if dir == defaultUIStorage {
		return goos == "linux"
	}
	if goos == "darwin" {
		ok, _ := filepath.Match("/Users/*/.homebridge", dir)
		return ok
	}
	return false
}
