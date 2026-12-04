package hbui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// errNotImplemented marks the contract stubs below; the client agent replaces them.
var errNotImplemented = errors.New("hbui: not implemented")

// Config configures a Client.
type Config struct {
	// URL of the Homebridge UI, e.g. http://127.0.0.1:8581. Required.
	URL string
	// Token is a UI API token. When set, Username and Password are not used
	// and the token is never refreshed.
	Token string
	// Username and Password log in through POST /api/auth/login when Token is empty.
	Username string
	Password string
	// Timeout bounds each request. Zero means 30 seconds.
	Timeout time.Duration
	// HTTPClient sends the requests. Nil means a client with no timeout of
	// its own (Timeout applies per request).
	HTTPClient *http.Client
}

// Client talks to the Homebridge UI REST API. It is safe for concurrent use.
type Client struct{}

// New validates cfg and returns a client. It does not contact Homebridge.
func New(cfg Config) (*Client, error) { return nil, errNotImplemented }

// HomebridgeStatus is GET /api/status/homebridge.
func (c *Client) HomebridgeStatus(ctx context.Context) (map[string]any, error) {
	return nil, errNotImplemented
}

// ServerInformation is GET /api/status/server-information.
func (c *Client) ServerInformation(ctx context.Context) (map[string]any, error) {
	return nil, errNotImplemented
}

// SystemMetric is GET /api/status/<metric>, returned undecoded.
func (c *Client) SystemMetric(ctx context.Context, metric SystemMetric) (json.RawMessage, error) {
	return nil, errNotImplemented
}

// Accessories is GET /api/accessories.
func (c *Client) Accessories(ctx context.Context) ([]Accessory, error) {
	return nil, errNotImplemented
}

// Accessory is GET /api/accessories/{uniqueId}.
func (c *Client) Accessory(ctx context.Context, uniqueID string) (Accessory, error) {
	return Accessory{}, errNotImplemented
}

// AccessoryLayout is GET /api/accessories/layout.
func (c *Client) AccessoryLayout(ctx context.Context) ([]Room, error) {
	return nil, errNotImplemented
}

// LogTail streams GET /api/platform-tools/hb-service/log/download and keeps
// only its last maxBytes. colour asks the UI to keep ANSI colour codes
// (?colour=yes), the only place Homebridge shows a line's level.
func (c *Client) LogTail(ctx context.Context, maxBytes int, colour bool) (LogTail, error) {
	return LogTail{}, errNotImplemented
}
