package hbui

import (
	"context"
	"errors"
	"io"
)

// Package operations of the Homebridge UI. They run over socket.io, not
// REST (verified against homebridge-config-ui-x 5.30.2):
//
//   - Namespace "/plugins", events "install", "update" and "uninstall",
//     payload {"name", "version", "termCols", "termRows"} (version omitted
//     for uninstall; the UI turns a missing version into the latest).
//     Output arrives as "stdout" events whose one argument is terminal
//     text. The acknowledgement is true on success; on failure it is a
//     serialised exception object (whose "message" says why), after a
//     red "stdout" line with the error. The UI runs one package operation
//     at a time and does not restart Homebridge afterwards.
//   - Backup restore: POST /api/backup/scheduled-backups/{id}/restore
//     extracts the backup into the UI's restore slot (409 when another
//     restore holds it); namespace "/backup", event "do-restore" (no
//     payload) restores it, reinstalling the backup's plugins, with output
//     as "stdout" events and the same acknowledgement convention; then
//     PUT /api/backup/restart restarts the whole Homebridge service (the
//     UI included).

// Plugin operations.
const (
	PluginInstall   = "install"
	PluginUpdate    = "update"
	PluginUninstall = "uninstall"
)

// ErrOutcomeUnknown is returned (wrapped) when the socket ends before the
// acknowledgement: the operation may still be running or may have
// finished in the Homebridge UI, which keeps no record of it.
var ErrOutcomeUnknown = errors.New("the connection to the Homebridge UI ended before the operation finished; its outcome is unknown")

// OperationError is a failure the Homebridge UI acknowledged, with its
// message (credentials scrubbed).
type OperationError struct {
	Op      string
	Message string
}

func (e *OperationError) Error() string {
	return "the Homebridge UI reports that " + e.Op + " failed: " + e.Message
}

// PluginOperation runs one plugin operation (PluginInstall, PluginUpdate
// or PluginUninstall) through the "/plugins" namespace and waits for its
// acknowledgement, copying the "stdout" events' text to out as they
// arrive (out may be nil). name must pass ValidPluginName; version (not
// for uninstall, where it must be "") must be a plain version or dist-tag
// (letters, digits, ".", "-", "+", at most 64 characters), "" meaning the
// latest. ctx bounds the whole operation: callers give it more than the
// UI's own 30 minute limit. A failure the UI acknowledges is an
// *OperationError; a connection lost before the acknowledgement wraps
// ErrOutcomeUnknown. The socket is closed before returning.
func (c *Client) PluginOperation(ctx context.Context, op, name, version string, out io.Writer) error {
	panic("not implemented")
}

// RestoreBackup restores the instance backup backupID: it asks the UI to
// prepare it (POST .../scheduled-backups/{id}/restore; backupID must be of
// the form the UI lists, letters, digits, "." and "-" only), then runs
// "do-restore" on "/backup", copying output to out, and waits for the
// acknowledgement, with the same errors as PluginOperation. It does not
// restart; call RestartAfterRestore.
func (c *Client) RestoreBackup(ctx context.Context, backupID string, out io.Writer) error {
	panic("not implemented")
}

// RestartAfterRestore calls PUT /api/backup/restart, which restarts the
// whole Homebridge service, the Homebridge UI with it.
func (c *Client) RestartAfterRestore(ctx context.Context) error {
	panic("not implemented")
}
