package mcpserver

import (
	"context"
	"encoding/json"
	"io"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// Homebridge is what the tools need from the Homebridge UI API.
// *hbui.Client implements it; tests use a fake.
type Homebridge interface {
	HomebridgeStatus(ctx context.Context) (map[string]any, error)
	ServerInformation(ctx context.Context) (map[string]any, error)
	SystemMetric(ctx context.Context, metric hbui.SystemMetric) (json.RawMessage, error)
	Accessories(ctx context.Context) ([]hbui.Accessory, error)
	Accessory(ctx context.Context, uniqueID string) (hbui.Accessory, error)
	AccessoryLayout(ctx context.Context) ([]hbui.Room, error)
	LogTail(ctx context.Context, maxBytes int, colour bool) (hbui.LogTail, error)

	ChildBridges(ctx context.Context) ([]map[string]any, error)
	Pairing(ctx context.Context) (map[string]any, error)
	CachedAccessories(ctx context.Context) ([]map[string]any, error)
	Config(ctx context.Context) (json.RawMessage, error)
	ConfigBackups(ctx context.Context) ([]hbui.ConfigBackup, error)
	InstanceBackups(ctx context.Context) ([]map[string]any, error)
	Plugins(ctx context.Context) ([]map[string]any, error)
	SearchPlugins(ctx context.Context, query string) ([]map[string]any, error)
	LookupPlugin(ctx context.Context, name string) (map[string]any, error)
	PluginVersions(ctx context.Context, name string) (map[string]any, error)
	PluginConfigSchema(ctx context.Context, name string) (json.RawMessage, error)
	PluginChangelog(ctx context.Context, name string) (string, error)

	SetCharacteristic(ctx context.Context, uniqueID, characteristicType string, value any) (hbui.Accessory, error)

	SaveConfig(ctx context.Context, config []byte) (json.RawMessage, error)
	ConfigBackup(ctx context.Context, backupID string) (json.RawMessage, error)
	SetPluginEnabled(ctx context.Context, name string, enabled bool) error
	PluginAlias(ctx context.Context, name string) (hbui.PluginAlias, error)
	RestartHomebridge(ctx context.Context) (map[string]any, error)
	ChildBridge(ctx context.Context, action hbui.ChildBridgeAction, deviceID string) error
	RemoveCachedAccessory(ctx context.Context, uuid, cacheFile string) error
	ResetCachedAccessories(ctx context.Context) error
	CreateInstanceBackup(ctx context.Context) error

	PluginOperation(ctx context.Context, op, name, version string, out io.Writer) error
	RestoreBackup(ctx context.Context, backupID string, out io.Writer) error
	RestartAfterRestore(ctx context.Context) error
	HomebridgeUpdate(ctx context.Context, version string, out io.Writer) error
	NodeJS(ctx context.Context) (hbui.NodeJSInfo, error)
	UISettings(ctx context.Context) (map[string]any, error)
}

var _ Homebridge = (*hbui.Client)(nil)
