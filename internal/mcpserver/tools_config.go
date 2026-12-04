package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/hbconfig"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// uiAdminError explains a 403 from the Homebridge UI: the routes behind the
// config and backup tools are for Homebridge UI administrators only. Other
// errors are returned unchanged.
func uiAdminError(err error) error {
	if ae, ok := errors.AsType[*hbui.APIError](err); ok && ae.Status == 403 {
		return fmt.Errorf("the Homebridge UI refused the request because the account homebridge-mcp signs in with is not a Homebridge UI administrator; give that user admin rights in the Homebridge UI (%w)", err)
	}
	return err
}

// configInput is the get_config input. IncludeSecrets is only in the schema
// of sessions allowed secrets, and the handler checks again, since a client
// can send arguments the schema does not list.
type configInput struct {
	IncludeSecrets bool `json:"includeSecrets,omitempty"`
}

// configBackupsInput is the list_config_backups input.
type configBackupsInput struct {
	Limit int `json:"limit,omitempty"`
}

const (
	configBackupsDefaultLimit = 20
	configBackupsMaxLimit     = 500
)

// configBackupEntry is one config backup as list_config_backups returns it.
type configBackupEntry struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
}

type configBackupList struct {
	Total   int                 `json:"total"`
	Backups []configBackupEntry `json:"backups"`
}

var configBackupListSchema = objectSchema(map[string]any{
	"total": map[string]any{"type": "integer"},
	"backups": map[string]any{
		"type": "array",
		"items": objectSchema(map[string]any{
			"id":        stringSchema,
			"timestamp": stringSchema,
		}, "id"),
	},
}, "total", "backups")

// configBackupTime is when a config backup was taken, for sorting: its id is
// the epoch in milliseconds; the timestamp is the fallback. Zero when
// neither can be read.
func configBackupTime(b hbui.ConfigBackup) time.Time {
	if ms, err := strconv.ParseInt(b.ID, 10, 64); err == nil {
		return time.UnixMilli(ms)
	}
	if t, err := time.Parse(time.RFC3339Nano, b.Timestamp); err == nil {
		return t
	}
	return time.Time{}
}

func registerConfigTools(r *registry, hb Homebridge) {
	secrets := r.secretsAllowed()
	configProps := map[string]any{}
	description := "Return Homebridge's config.json: the bridge settings and every platform and accessory block, with keys in the file's order. " +
		"Values under secret-looking keys (passwords, tokens, API keys, client secrets, private keys, credentials, the bridge pin) " +
		"and HomeKit or Matter pairing fields are replaced by \"" + hbconfig.Marker + "\", as are strings with a credential inside them, such as a URL with a password. " +
		"Send \"" + hbconfig.Marker + "\" back unchanged in config writes to keep the stored value. " +
		"Needs a Homebridge UI admin account. For one plugin's options use get_plugin_config_schema; for earlier versions list_config_backups."
	if secrets {
		configProps["includeSecrets"] = described(map[string]any{"type": "boolean", "default": false},
			"Return the config exactly as stored, real secrets and pairing codes included. Only when the user asks for a secret value.")
		description += " includeSecrets returns the real values; use it only when the user asks for them."
	}

	addTool(r, toolSpec{
		Name:        "get_config",
		Title:       "Get config",
		Description: description,
		Hints:       readOnly,
		Input:       objectSchema(configProps),
		Output:      anyObjectSchema,
	}, handle("getting config", func(ctx context.Context, _ *mcp.CallToolRequest, in configInput) (*mcp.CallToolResult, json.RawMessage, error) {
		raw, err := hb.Config(ctx)
		if err != nil {
			return nil, nil, uiAdminError(err)
		}
		cfg, err := hbconfig.ParseObject(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("config.json from the Homebridge UI: %w", err)
		}
		var out any = cfg
		if !in.IncludeSecrets || !secrets {
			out = hbconfig.Redact(cfg)
		}
		body, err := hbconfig.MarshalCompact(out)
		if err != nil {
			return nil, nil, err
		}
		// The text block keeps the file's key order; structured content is
		// the same object, though clients may not keep its order.
		return textResult(string(body)), json.RawMessage(body), nil
	}))

	addTool(r, toolSpec{
		Name:  "list_config_backups",
		Title: "List config backups",
		Description: "List the copies of config.json the Homebridge UI saved before each change to it, newest first, with total counting all of them. " +
			"Each id is the time of the backup in milliseconds since 1970; restore_config takes it. " +
			"The Homebridge UI deletes config backups after 60 days. Full instance backups are listed by list_backups. Needs a Homebridge UI admin account.",
		Hints: readOnly,
		Input: objectSchema(map[string]any{
			"limit": map[string]any{
				"type": "integer", "minimum": 1, "maximum": configBackupsMaxLimit, "default": configBackupsDefaultLimit,
				"description": "How many backups to return, newest first.",
			},
		}),
		Output: configBackupListSchema,
	}, handle("listing config backups", func(ctx context.Context, _ *mcp.CallToolRequest, in configBackupsInput) (*mcp.CallToolResult, configBackupList, error) {
		limit := in.Limit
		if limit <= 0 {
			limit = configBackupsDefaultLimit
		}
		limit = min(limit, configBackupsMaxLimit)
		backups, err := hb.ConfigBackups(ctx)
		if err != nil {
			return nil, configBackupList{}, uiAdminError(err)
		}
		sorted := slices.Clone(backups)
		slices.SortStableFunc(sorted, func(a, b hbui.ConfigBackup) int {
			return configBackupTime(b).Compare(configBackupTime(a))
		})
		out := configBackupList{Total: len(sorted), Backups: make([]configBackupEntry, 0, min(limit, len(sorted)))}
		for _, b := range sorted[:min(limit, len(sorted))] {
			out.Backups = append(out.Backups, configBackupEntry{ID: b.ID, Timestamp: b.Timestamp})
		}
		res, err := structuredText(out)
		return res, out, err
	}))
}
