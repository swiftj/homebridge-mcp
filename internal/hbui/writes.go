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
)

// Write routes added in roadmap phase 5. Every one is admin-only in the
// Homebridge UI. Callers validate, preview and confirm first; these only
// send the request.

// sendJSON sends an authenticated request with an optional JSON body and
// decodes a JSON answer into out when out is not nil. An empty answer
// leaves out untouched.
func (c *Client) sendJSON(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if raw, ok := in.([]byte); ok {
			body = raw
		} else if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("hbui: encoding request for %s %s: %w", method, path, err)
		}
	}
	resp, err := c.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxJSONBody))
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody+1))
	if err != nil {
		return c.transportError(ctx, method, path, err)
	}
	if len(data) > maxJSONBody {
		return fmt.Errorf("response from Homebridge to %s %s is larger than %d MiB", method, path, maxJSONBody>>20)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("invalid JSON from Homebridge (%s %s): %w", method, path, err)
	}
	return nil
}

// SaveConfig is POST /api/config-editor?include=restart-info: replace
// config.json with config, exactly as given. The Homebridge UI copies the
// current file to a config backup first and normalises a few fields (bridge
// port, username, pin and name; array shapes); it does not validate plugin
// blocks. The answer's affectedBridges (which bridges need a restart) is
// returned undecoded, or nil when the running UI does not report it.
func (c *Client) SaveConfig(ctx context.Context, config []byte) (json.RawMessage, error) {
	if !json.Valid(config) || !strings.HasPrefix(strings.TrimSpace(string(config)), "{") {
		return nil, errors.New("hbui: config must be a JSON object")
	}
	var out struct {
		AffectedBridges json.RawMessage `json:"affectedBridges"`
	}
	if err := c.sendJSON(ctx, http.MethodPost, "/api/config-editor?include=restart-info", config, &out); err != nil {
		return nil, err
	}
	return out.AffectedBridges, nil
}

var digitsRE = regexp.MustCompile(`^[0-9]{1,20}$`)

// ConfigBackup is GET /api/config-editor/backups/:backupId: the content of
// one config backup, undecoded. backupId is the backup's epoch-millisecond
// id from ConfigBackups.
func (c *Client) ConfigBackup(ctx context.Context, backupID string) (json.RawMessage, error) {
	if !digitsRE.MatchString(backupID) {
		return nil, fmt.Errorf("hbui: config backup id %q is not a number", backupID)
	}
	var out json.RawMessage
	if err := c.getJSON(ctx, "/api/config-editor/backups/"+backupID, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SetPluginEnabled is PUT /api/config-editor/plugin/:pluginName/enable or
// /disable, which edits Homebridge's disabledPlugins list.
func (c *Client) SetPluginEnabled(ctx context.Context, name string, enabled bool) error {
	action := "/disable"
	if enabled {
		action = "/enable"
	}
	path, err := pluginPath("/api/config-editor/plugin/", name, action)
	if err != nil {
		return err
	}
	return c.sendJSON(ctx, http.MethodPut, path, nil, nil)
}

// PluginAlias is GET /api/plugins/alias/:pluginName: the platform or
// accessory name the plugin registers, and whether it is a platform or an
// accessory plugin. Both are empty when the plugin does not say.
type PluginAlias struct {
	PluginAlias string `json:"pluginAlias"`
	PluginType  string `json:"pluginType"` // "platform" or "accessory"
}

// PluginAlias is GET /api/plugins/alias/:pluginName (admin).
func (c *Client) PluginAlias(ctx context.Context, name string) (PluginAlias, error) {
	path, err := pluginPath("/api/plugins/alias/", name, "")
	if err != nil {
		return PluginAlias{}, err
	}
	var out PluginAlias
	return out, c.getJSON(ctx, path, &out)
}

// RestartHomebridge is PUT /api/server/restart. When only plugin config
// changed the Homebridge UI restarts the Homebridge process alone and
// answers restartingUI false; when its own or bridge settings or the
// Node.js version changed it restarts its whole service, answers
// restartingUI true, and its API is briefly unavailable.
func (c *Client) RestartHomebridge(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	return out, c.sendJSON(ctx, http.MethodPut, "/api/server/restart", nil, &out)
}

// ChildBridgeAction names what ChildBridge does.
type ChildBridgeAction string

// Child bridge actions.
const (
	ChildBridgeRestart ChildBridgeAction = "restart"
	ChildBridgeStop    ChildBridgeAction = "stop"
	ChildBridgeStart   ChildBridgeAction = "start"
)

var deviceIDRE = regexp.MustCompile(`^([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}$|^[0-9A-Fa-f]{12}$`)

// ChildBridge is PUT /api/server/{restart|stop|start}/:deviceId. deviceID
// is the bridge's username, with or without colons; it is sent as 12
// upper-case hex digits, which the Homebridge UI accepts.
func (c *Client) ChildBridge(ctx context.Context, action ChildBridgeAction, deviceID string) error {
	switch action {
	case ChildBridgeRestart, ChildBridgeStop, ChildBridgeStart:
	default:
		return fmt.Errorf("hbui: unknown child bridge action %q", action)
	}
	if !deviceIDRE.MatchString(deviceID) {
		return fmt.Errorf("hbui: %q is not a child bridge id", deviceID)
	}
	id := strings.ToUpper(strings.ReplaceAll(deviceID, ":", ""))
	return c.sendJSON(ctx, http.MethodPut, "/api/server/"+string(action)+"/"+id, nil, nil)
}

// RemoveCachedAccessory is DELETE /api/server/cached-accessories/:uuid,
// with ?cacheFile= for an accessory of a child bridge (the "$cacheFile" of
// CachedAccessories). Homebridge must be restarted for it to take effect.
func (c *Client) RemoveCachedAccessory(ctx context.Context, uuid, cacheFile string) error {
	if strings.Trim(uuid, ".") == "" {
		// "", "." and ".." would name a different path once a proxy
		// normalises it.
		return errors.New("hbui: uuid is required and must contain more than dots")
	}
	path := "/api/server/cached-accessories/" + url.PathEscape(uuid)
	if cacheFile != "" {
		path += "?cacheFile=" + url.QueryEscape(cacheFile)
	}
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}

// ResetCachedAccessories is PUT /api/server/reset-cached-accessories: the
// Homebridge UI stops Homebridge, deletes every accessory cache of every
// bridge, and Homebridge starts again.
func (c *Client) ResetCachedAccessories(ctx context.Context) error {
	return c.sendJSON(ctx, http.MethodPut, "/api/server/reset-cached-accessories", nil, nil)
}

// CreateInstanceBackup is POST /api/backup: write a full instance backup
// into the Homebridge UI's backup directory. It returns once the archive
// is written; InstanceBackups then lists it.
func (c *Client) CreateInstanceBackup(ctx context.Context) error {
	return c.sendJSON(ctx, http.MethodPost, "/api/backup", nil, nil)
}
