package mcpserver

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// instanceBackup is one full instance backup as list_backups returns it.
type instanceBackup struct {
	ID        string   `json:"id"`
	Timestamp *string  `json:"timestamp"`
	FileName  *string  `json:"fileName"`
	SizeMB    *float64 `json:"sizeMB"`
}

type instanceBackupList struct {
	Backups []instanceBackup `json:"backups"`
}

var instanceBackupListSchema = objectSchema(map[string]any{
	"backups": map[string]any{
		"type": "array",
		"items": objectSchema(map[string]any{
			"id":        stringSchema,
			"timestamp": nullableStringSchema,
			"fileName":  nullableStringSchema,
			"sizeMB":    map[string]any{"type": []any{"number", "null"}},
		}, "id"),
	},
}, "backups")

// backupString is a field of a backup entry as a string, or nil when it is
// missing or null. Other values are printed, so an odd answer cannot fail
// the output schema.
func backupString(m map[string]any, key string) *string {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		s = fmt.Sprint(v)
	}
	return &s
}

// backupSizeMB is the backup's size in megabytes. The Homebridge UI sends it
// as a string with one decimal ("12.3"); a number is taken as is.
func backupSizeMB(m map[string]any) *float64 {
	switch v := m["size"].(type) {
	case float64:
		return &v
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		return &f
	}
	return nil
}

// instanceBackupTime is when a backup was taken, for sorting: the timestamp,
// else the epoch milliseconds after the last "." of its id
// ("<instanceId>.<ms>"). Zero when neither can be read.
func instanceBackupTime(b instanceBackup) time.Time {
	if b.Timestamp != nil {
		if t, err := time.Parse(time.RFC3339Nano, *b.Timestamp); err == nil {
			return t
		}
	}
	if i := strings.LastIndexByte(b.ID, '.'); i >= 0 {
		if ms, err := strconv.ParseInt(b.ID[i+1:], 10, 64); err == nil {
			return time.UnixMilli(ms)
		}
	}
	return time.Time{}
}

func registerBackupTools(r *registry, hb Homebridge) {
	addTool(r, toolSpec{
		Name:  "list_backups",
		Title: "List instance backups",
		Description: "List the full instance backups the Homebridge UI keeps (config, plugin list, accessory cache and pairing state, as .tar.gz archives), newest first, " +
			"with id, timestamp, fileName and sizeMB. The Homebridge UI makes one every night and deletes them after 7 days. " +
			"Copies of config.json alone are listed by list_config_backups. Needs a Homebridge UI admin account.",
		Hints:  readOnly,
		Output: instanceBackupListSchema,
	}, handle("listing backups", func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, instanceBackupList, error) {
		raw, err := hb.InstanceBackups(ctx)
		if err != nil {
			return nil, instanceBackupList{}, uiAdminError(err)
		}
		out := instanceBackupList{Backups: make([]instanceBackup, 0, len(raw))}
		for _, m := range raw {
			if m == nil {
				continue
			}
			id := ""
			if s := backupString(m, "id"); s != nil {
				id = *s
			}
			out.Backups = append(out.Backups, instanceBackup{
				ID:        id,
				Timestamp: backupString(m, "timestamp"),
				FileName:  backupString(m, "fileName"),
				SizeMB:    backupSizeMB(m),
			})
		}
		// The Homebridge UI sorts by id, which puts backups of different
		// instances sharing a folder out of time order.
		slices.SortStableFunc(out.Backups, func(a, b instanceBackup) int {
			return instanceBackupTime(b).Compare(instanceBackupTime(a))
		})
		res, err := structuredText(out.Backups)
		return res, out, err
	}))
}
