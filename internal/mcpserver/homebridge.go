package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// Homebridge is what the parity tools need from the Homebridge UI API.
// *hbui.Client implements it; tests use a fake.
type Homebridge interface {
	HomebridgeStatus(ctx context.Context) (map[string]any, error)
	ServerInformation(ctx context.Context) (map[string]any, error)
	SystemMetric(ctx context.Context, metric hbui.SystemMetric) (json.RawMessage, error)
	Accessories(ctx context.Context) ([]hbui.Accessory, error)
	Accessory(ctx context.Context, uniqueID string) (hbui.Accessory, error)
	AccessoryLayout(ctx context.Context) ([]hbui.Room, error)
	LogTail(ctx context.Context, maxBytes int, colour bool) (hbui.LogTail, error)
}

var _ Homebridge = (*hbui.Client)(nil)
