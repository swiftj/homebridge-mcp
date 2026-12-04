package hbui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Read routes added in roadmap phase 3. Most answers are passed through
// undecoded or as generic maps: the Homebridge UI adds and drops fields
// between versions, and the tools keep whatever it sends.

// pluginNameRE is npm's package naming rule, which the Homebridge UI also
// applies. Checking it here keeps arbitrary text out of request paths.
var pluginNameRE = regexp.MustCompile(`^(@[a-z0-9-~][a-z0-9-._~]*/)?[a-z0-9-~][a-z0-9-._~]*$`)

// ValidPluginName reports whether name follows npm's package naming rules.
func ValidPluginName(name string) bool {
	return len(name) <= 214 && pluginNameRE.MatchString(name)
}

func pluginPath(prefix, name, suffix string) (string, error) {
	if !ValidPluginName(name) {
		return "", fmt.Errorf("%q is not a valid plugin name", name)
	}
	return prefix + url.PathEscape(name) + suffix, nil
}

// ConfigBackup is one entry of GET /api/config-editor/backups.
type ConfigBackup struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	File      string `json:"file"`
}

// ChildBridges is GET /api/status/homebridge/child-bridges. The Homebridge
// UI answers [] when it cannot reach Homebridge.
func (c *Client) ChildBridges(ctx context.Context) ([]map[string]any, error) {
	var out []map[string]any
	return out, c.getJSON(ctx, "/api/status/homebridge/child-bridges", &out)
}

// Pairing is GET /api/server/pairing (admin): displayName, pincode,
// setupCode, isPaired. The Homebridge UI answers 503 before the main bridge
// has written its pairing file.
func (c *Client) Pairing(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	return out, c.getJSON(ctx, "/api/server/pairing", &out)
}

// CachedAccessories is GET /api/server/cached-accessories (admin): every
// cached accessory of every bridge, each with "$cacheFile".
func (c *Client) CachedAccessories(ctx context.Context) ([]map[string]any, error) {
	var out []map[string]any
	return out, c.getJSON(ctx, "/api/server/cached-accessories", &out)
}

// Config is GET /api/config-editor (admin): config.json exactly as stored,
// secrets included. It is returned undecoded so key order survives.
func (c *Client) Config(ctx context.Context) (json.RawMessage, error) {
	var out json.RawMessage
	if err := c.getJSON(ctx, "/api/config-editor", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ConfigBackups is GET /api/config-editor/backups (admin), newest first.
func (c *Client) ConfigBackups(ctx context.Context) ([]ConfigBackup, error) {
	var out []ConfigBackup
	return out, c.getJSON(ctx, "/api/config-editor/backups", &out)
}

// InstanceBackups is GET /api/backup/scheduled-backups (admin): the full
// instance backups the Homebridge UI keeps.
func (c *Client) InstanceBackups(ctx context.Context) ([]map[string]any, error) {
	var out []map[string]any
	return out, c.getJSON(ctx, "/api/backup/scheduled-backups", &out)
}

// Plugins is GET /api/plugins: the installed plugins.
func (c *Client) Plugins(ctx context.Context) ([]map[string]any, error) {
	var out []map[string]any
	return out, c.getJSON(ctx, "/api/plugins", &out)
}

// SearchPlugins is GET /api/plugins/search/:query (admin), which searches
// the npm registry for Homebridge plugins.
func (c *Client) SearchPlugins(ctx context.Context, query string) ([]map[string]any, error) {
	if strings.Trim(query, ".") == "" {
		// "", "." and ".." would name a different path once a proxy
		// normalises it.
		return nil, errors.New("hbui: search query must contain more than dots")
	}
	var out []map[string]any
	return out, c.getJSON(ctx, "/api/plugins/search/"+url.PathEscape(query), &out)
}

// LookupPlugin is GET /api/plugins/lookup/:pluginName (admin): npm details
// of one plugin.
func (c *Client) LookupPlugin(ctx context.Context, name string) (map[string]any, error) {
	path, err := pluginPath("/api/plugins/lookup/", name, "")
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, c.getJSON(ctx, path, &out)
}

// PluginVersions is GET /api/plugins/lookup/:pluginName/versions (admin):
// {tags: {tag: version}, versions: {version: details}}. Recent Homebridge
// UI versions give only {version, engines} per version and leave out
// deprecated ones; older ones send each whole package.json.
func (c *Client) PluginVersions(ctx context.Context, name string) (map[string]any, error) {
	path, err := pluginPath("/api/plugins/lookup/", name, "/versions")
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, c.getJSON(ctx, path, &out)
}

// PluginConfigSchema is GET /api/plugins/config-schema/:pluginName (admin):
// the plugin's config.schema.json, with the Homebridge UI's child bridge
// options added. Returned undecoded.
func (c *Client) PluginConfigSchema(ctx context.Context, name string) (json.RawMessage, error) {
	path, err := pluginPath("/api/plugins/config-schema/", name, "")
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	if err := c.getJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// PluginChangelog is GET /api/plugins/changelog/:pluginName (admin): the
// installed package's CHANGELOG.md. The Homebridge UI answers 404 both for
// a plugin that is not installed and for one without a changelog.
func (c *Client) PluginChangelog(ctx context.Context, name string) (string, error) {
	path, err := pluginPath("/api/plugins/changelog/", name, "")
	if err != nil {
		return "", err
	}
	var out struct {
		Changelog string `json:"changelog"`
	}
	return out.Changelog, c.getJSON(ctx, path, &out)
}

// SetCharacteristic is PUT /api/accessories/:uniqueId: write one
// characteristic, then return the service as the Homebridge UI reads it
// back. Any Homebridge UI user may call it. The Homebridge UI does its own
// light checks; callers validate first.
func (c *Client) SetCharacteristic(ctx context.Context, uniqueID, characteristicType string, value any) (Accessory, error) {
	if uniqueID == "" || characteristicType == "" {
		return Accessory{}, errors.New("hbui: uniqueId and characteristicType are required")
	}
	body, err := json.Marshal(map[string]any{"characteristicType": characteristicType, "value": value})
	if err != nil {
		return Accessory{}, fmt.Errorf("hbui: encoding characteristic value: %w", err)
	}
	path := "/api/accessories/" + url.PathEscape(uniqueID)
	resp, err := c.do(ctx, http.MethodPut, path, body)
	if err != nil {
		return Accessory{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out Accessory
	return out, c.decode(ctx, resp, http.MethodPut, path, &out)
}
