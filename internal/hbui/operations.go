package hbui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/swiftj/homebridge-mcp/internal/hblog"
	"github.com/swiftj/homebridge-mcp/internal/socketio"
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
	switch op {
	case PluginInstall, PluginUpdate:
		if version != "" && !versionRE.MatchString(version) {
			return fmt.Errorf("hbui: %q is not a plain version or dist-tag", version)
		}
	case PluginUninstall:
		if version != "" {
			return errors.New("hbui: uninstall takes no version")
		}
	default:
		return fmt.Errorf("hbui: unknown plugin operation %q", op)
	}
	if !ValidPluginName(name) {
		return fmt.Errorf("hbui: %q is not a valid plugin name", name)
	}
	payload := pluginPayload{Name: name, Version: version, TermCols: termCols, TermRows: termRows}
	return c.socketOperation(ctx, op, "/plugins", op, []any{payload}, out)
}

// RestoreBackup restores the instance backup backupID: it asks the UI to
// prepare it (POST .../scheduled-backups/{id}/restore; backupID must be of
// the form the UI lists, letters, digits, "." and "-" only), then runs
// "do-restore" on "/backup", copying output to out, and waits for the
// acknowledgement, with the same errors as PluginOperation. It does not
// restart; call RestartAfterRestore.
func (c *Client) RestoreBackup(ctx context.Context, backupID string, out io.Writer) error {
	// All dots ("." or "..") would name another path once normalised.
	if !backupIDRE.MatchString(backupID) || strings.Trim(backupID, ".") == "" {
		return fmt.Errorf("hbui: %q is not an instance backup id", backupID)
	}
	path := "/api/backup/scheduled-backups/" + url.PathEscape(backupID) + "/restore"
	if err := c.sendJSON(ctx, http.MethodPost, path, nil, nil); err != nil {
		if ae, ok := errors.AsType[*APIError](err); ok {
			switch {
			case ae.MissingRoute():
				return &UnsupportedError{Feature: "restoring an instance backup", Method: ae.Method, Path: ae.Path}
			case ae.Status == http.StatusConflict:
				return fmt.Errorf("hbui: cannot restore backup %s: another restore is being prepared in the Homebridge UI: %w", backupID, err)
			case ae.Status == http.StatusNotFound:
				return fmt.Errorf("hbui: cannot restore backup %s: no backup with this id: %w", backupID, err)
			}
		}
		return err
	}
	return c.socketOperation(ctx, "restore", "/backup", "do-restore", nil, out)
}

// RestartAfterRestore calls PUT /api/backup/restart, which restarts the
// whole Homebridge service, the Homebridge UI with it.
func (c *Client) RestartAfterRestore(ctx context.Context) error {
	err := c.sendJSON(ctx, http.MethodPut, "/api/backup/restart", nil, nil)
	if ae, ok := errors.AsType[*APIError](err); ok && ae.MissingRoute() {
		return &UnsupportedError{Feature: "restarting after a restore", Method: ae.Method, Path: ae.Path}
	}
	return err
}

// Terminal size sent with plugin operations; npm formats its output to it.
const (
	termCols = 120
	termRows = 40
)

// maxAckMessage bounds the raw acknowledgement quoted when it carries no
// message of its own.
const maxAckMessage = 200

var (
	versionRE  = regexp.MustCompile(`^[A-Za-z0-9.+-]{1,64}$`)
	backupIDRE = regexp.MustCompile(`^[A-Za-z0-9.-]{1,100}$`)
)

// pluginPayload is the argument of the "/plugins" events.
type pluginPayload struct {
	Name     string `json:"name"`
	Version  string `json:"version,omitempty"`
	TermCols int    `json:"termCols"`
	TermRows int    `json:"termRows"`
}

type ackResult struct {
	args []json.RawMessage
	err  error
}

// socketOperation dials namespace, emits event with args and an ack id,
// copies "stdout" events to out while it waits, and turns the
// acknowledgement into nil (true) or an *OperationError for op. The
// socket is closed before it returns.
func (c *Client) socketOperation(ctx context.Context, op, namespace, event string, args []any, out io.Writer) error {
	conn, err := c.DialSocket(ctx, namespace)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	acked := make(chan ackResult, 1)
	go func() {
		res, err := conn.EmitAck(ctx, event, args...)
		acked <- ackResult{res, err}
	}()
	events := conn.Events()
	var res ackResult
wait:
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				events = nil // the connection ended; EmitAck returns soon
				continue
			}
			writeStdout(out, ev)
		case res = <-acked:
			break wait
		}
	}
	// Events sent before the acknowledgement are already buffered: the
	// reader delivers packets in order.
drain:
	for events != nil {
		select {
		case ev, ok := <-events:
			if !ok {
				break drain
			}
			writeStdout(out, ev)
		default:
			break drain
		}
	}

	if res.err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("hbui: %s: stopped waiting (%w); %w", op, cerr, ErrOutcomeUnknown)
		}
		return fmt.Errorf("hbui: %s: %w (%s)", op, ErrOutcomeUnknown, c.scrub(res.err.Error()))
	}
	if len(res.args) > 0 && strings.TrimSpace(string(res.args[0])) == "true" {
		return nil
	}
	return &OperationError{Op: op, Message: c.ackMessage(res.args)}
}

// writeStdout copies the text of a "stdout" event to out.
func writeStdout(out io.Writer, ev socketio.Event) {
	if out == nil || ev.Name != "stdout" {
		return
	}
	for _, a := range ev.Args {
		var s string
		if json.Unmarshal(a, &s) == nil {
			_, _ = io.WriteString(out, s)
		}
	}
}

// ackMessage extracts the reason from a failure acknowledgement, a NestJS
// WsException serialised as {"error": {...}, "message": "..."}: its
// message, else error.message, else the raw JSON cut short.
func (c *Client) ackMessage(args []json.RawMessage) string {
	if len(args) == 0 {
		return "the acknowledgement carried no result"
	}
	var obj struct {
		Message any `json:"message"`
		Error   any `json:"error"`
	}
	msg := ""
	if json.Unmarshal(args[0], &obj) == nil {
		if s, ok := obj.Message.(string); ok {
			msg = s
		}
		if e, ok := obj.Error.(map[string]any); ok && strings.TrimSpace(msg) == "" {
			if s, ok := e["message"].(string); ok {
				msg = s
			}
		}
	}
	if strings.TrimSpace(msg) == "" {
		raw := string(args[0])
		if len(raw) > maxAckMessage {
			raw = strings.ToValidUTF8(raw[:maxAckMessage], "") + "…"
		}
		msg = raw
	}
	return strings.TrimSpace(c.scrub(hblog.StripANSI(msg)))
}

// homebridgeUpdatePayload is the payload of "homebridge-update".
type homebridgeUpdatePayload struct {
	Version  string `json:"version,omitempty"`
	TermCols int    `json:"termCols"`
	TermRows int    `json:"termRows"`
}

// HomebridgeUpdate installs the homebridge package at version ("" is the
// latest) through the "/plugins" namespace, event "homebridge-update",
// the way the UI's own Homebridge update does (npm, in the UI's install
// path), with the same output and errors as PluginOperation. The UI does
// not restart Homebridge afterwards.
func (c *Client) HomebridgeUpdate(ctx context.Context, version string, out io.Writer) error {
	if version != "" && !versionRE.MatchString(version) {
		return fmt.Errorf("hbui: %q is not a plain version or dist-tag", version)
	}
	payload := homebridgeUpdatePayload{Version: version, TermCols: termCols, TermRows: termRows}
	return c.socketOperation(ctx, "homebridge-update", "/plugins", "homebridge-update", []any{payload}, out)
}

// NodeJSInfo is GET /api/status/nodejs: the Node.js the Homebridge UI runs
// on (which is Homebridge's), as the UI sees it.
type NodeJSInfo struct {
	CurrentVersion  string `json:"currentVersion"`
	LatestVersion   string `json:"latestVersion"`
	UpdateAvailable bool   `json:"updateAvailable"`
	// InstallPath is the directory of the node binary ("/opt/homebridge/bin").
	InstallPath  string `json:"installPath"`
	NpmVersion   string `json:"npmVersion"`
	Architecture string `json:"architecture"`
}

// UISettings is GET /api/auth/settings: the Homebridge UI's own settings.
// With a valid token the env object also holds enableTerminalAccess (the
// web terminal), enableAccessories (Homebridge's insecure mode), ssl and
// the packaging flags; formAuth is false when the UI's auth is "none".
func (c *Client) UISettings(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	return out, c.getJSON(ctx, "/api/auth/settings", &out)
}

// NodeJS is GET /api/status/nodejs (admin).
func (c *Client) NodeJS(ctx context.Context) (NodeJSInfo, error) {
	var out NodeJSInfo
	return out, c.getJSON(ctx, "/api/status/nodejs", &out)
}
