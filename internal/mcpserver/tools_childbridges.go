package mcpserver

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// childBridgeSummary is what this server reports about one child bridge.
// It is built field by field from the Homebridge UI's answer, so pairing
// codes (pin, setupUri and their Matter counterparts) can never slip
// through: only get_pairing_info returns those.
type childBridgeSummary struct {
	Username        *string `json:"username"`
	Name            *string `json:"name"`
	Plugin          *string `json:"plugin"`
	Identifier      *string `json:"identifier"`
	Status          *string `json:"status"`
	Paired          *bool   `json:"paired"`
	PID             *int64  `json:"pid"`
	Port            *int64  `json:"port"`
	ManuallyStopped bool    `json:"manuallyStopped"`
}

// summarizeChildBridge turns one child bridge as the Homebridge UI reports
// it into the safe summary. Fields that are missing or of an unexpected
// type become null rather than failing the output schema.
func summarizeChildBridge(raw map[string]any) childBridgeSummary {
	stopped, _ := raw["manuallyStopped"].(bool)
	return childBridgeSummary{
		Username:        bridgeString(raw, "username"),
		Name:            bridgeString(raw, "name"),
		Plugin:          bridgeString(raw, "plugin"),
		Identifier:      bridgeString(raw, "identifier"),
		Status:          bridgeString(raw, "status"),
		Paired:          bridgeBool(raw, "paired"),
		PID:             bridgeInt(raw, "pid"),
		Port:            bridgeInt(raw, "port"),
		ManuallyStopped: stopped,
	}
}

// summarizeChildBridges summarises every bridge; the result is never nil.
func summarizeChildBridges(raw []map[string]any) []childBridgeSummary {
	out := make([]childBridgeSummary, 0, len(raw))
	for _, b := range raw {
		out = append(out, summarizeChildBridge(b))
	}
	return out
}

// bridgeString is a string field; any other non-null value is printed.
func bridgeString(m map[string]any, key string) *string {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	if s, ok := v.(string); ok {
		return &s
	}
	s := fmt.Sprint(v)
	return &s
}

func bridgeBool(m map[string]any, key string) *bool {
	b, ok := m[key].(bool)
	if !ok {
		return nil
	}
	return &b
}

// bridgeInt is a whole-number field. JSON numbers arrive as float64; anything
// that is not a whole number in range becomes null.
func bridgeInt(m map[string]any, key string) *int64 {
	f, ok := m[key].(float64)
	if !ok || f != math.Trunc(f) || math.Abs(f) > 1<<53 {
		return nil
	}
	n := int64(f)
	return &n
}

// normalizeDeviceID turns a child bridge username, given as
// AA:BB:CC:DD:EE:FF or as the same 12 hex digits without colons, into
// lower-case hex without colons. ok is false for anything else.
func normalizeDeviceID(id string) (string, bool) {
	hex := id
	if strings.Contains(id, ":") {
		parts := strings.Split(id, ":")
		if len(parts) != 6 {
			return "", false
		}
		for _, p := range parts {
			if len(p) != 2 {
				return "", false
			}
		}
		hex = strings.Join(parts, "")
	}
	if len(hex) != 12 {
		return "", false
	}
	for _, c := range hex {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return "", false
		}
	}
	return strings.ToLower(hex), true
}

// sameDeviceID reports whether a child bridge username refers to the
// normalised device id want.
func sameDeviceID(username *string, want string) bool {
	if username == nil {
		return false
	}
	got, ok := normalizeDeviceID(*username)
	return ok && got == want
}

var childBridgeSchema = objectSchema(map[string]any{
	"username":        nullableStringSchema,
	"name":            nullableStringSchema,
	"plugin":          nullableStringSchema,
	"identifier":      nullableStringSchema,
	"status":          nullableStringSchema,
	"paired":          map[string]any{"type": []any{"boolean", "null"}},
	"pid":             map[string]any{"type": []any{"integer", "null"}},
	"port":            map[string]any{"type": []any{"integer", "null"}},
	"manuallyStopped": map[string]any{"type": "boolean"},
})

var childBridgeListSchema = objectSchema(map[string]any{
	"childBridges": map[string]any{"type": "array", "items": childBridgeSchema},
}, "childBridges")

type childBridgeList struct {
	ChildBridges []childBridgeSummary `json:"childBridges"`
}

// registerChildBridgeTools adds list_child_bridges.
func registerChildBridgeTools(r *registry, hb Homebridge) {
	addTool(r, toolSpec{
		Name:  "list_child_bridges",
		Title: "List child bridges",
		Description: "List the plugins that run in their own Homebridge process (child bridges): username, name, plugin, identifier, " +
			"status (ok, pending or down), whether it is paired, its process id and port, and whether it was stopped by hand. " +
			"The username is the deviceId the child bridge tools take. HomeKit and Matter pairing codes are never included; " +
			"only get_pairing_info returns them. An empty list can also mean the Homebridge UI could not reach Homebridge; " +
			"check get_homebridge_status.",
		Hints:  readOnly,
		Output: childBridgeListSchema,
	}, handle("listing child bridges", func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, childBridgeList, error) {
		raw, err := hb.ChildBridges(ctx)
		if err != nil {
			return nil, childBridgeList{}, err
		}
		list := childBridgeList{ChildBridges: summarizeChildBridges(raw)}
		res, err := untrustedJSON("child-bridges", list.ChildBridges)
		return res, list, err
	}))
}
