package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// statusSchema is GET /api/status/homebridge: a free-form object with a
// string status when present.
var statusSchema = objectSchema(map[string]any{"status": nullableStringSchema})

// serverInfoSchema is the server information object, passed through.
var serverInfoSchema = anyObjectSchema

// pairingKeys are the HomeKit and Matter pairing fields removed from
// get_homebridge_status; only get_pairing_info returns them.
var pairingKeys = []string{"pin", "setupUri", "setupCode", "setupId", "matterPin", "matterSetupUri", "qrCode", "manualPairingCode"}

// withoutPairing returns a copy of status without its pairing codes, also
// inside a nested "matter" object. The input is left intact.
func withoutPairing(status map[string]any) map[string]any {
	if status == nil {
		return nil
	}
	out := make(map[string]any, len(status))
	for k, v := range status {
		out[k] = v
	}
	for _, k := range pairingKeys {
		delete(out, k)
	}
	if matter, ok := out["matter"].(map[string]any); ok {
		out["matter"] = withoutPairing(matter)
	}
	return out
}

func registerServerTools(s *mcp.Server, hb Homebridge) {
	addTool(s, toolSpec{
		Name:  "get_homebridge_status",
		Title: "Homebridge status",
		Description: "Check whether the Homebridge process is running: returns status up, pending (starting or restarting) or down. " +
			"Use it after restart_homebridge to see when Homebridge is back. " +
			"For versions, paths and OS use get_server_status; for plugins running in their own process use list_child_bridges. " +
			"Pairing codes are left out; use get_pairing_info for those.",
		Hints:  readOnly,
		Output: statusSchema,
	}, handle("getting Homebridge status", func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string]any, error) {
		status, err := hb.HomebridgeStatus(ctx)
		if err != nil {
			return nil, nil, err
		}
		out := asObject(withoutPairing(status))
		res, err := structuredText(out)
		return res, out, err
	}))

	addTool(s, toolSpec{
		Name:  "get_server_status",
		Title: "Server information",
		Description: "Get details of the server Homebridge runs on: Node.js version, OS, service user, config.json, storage and plugin paths, " +
			"whether it runs in Docker, a Synology package or package mode, insecure mode, server time and the default network interface " +
			"(paths need an admin Homebridge token). Use it to check the environment, e.g. before installing a plugin; " +
			"whether Homebridge is running is get_homebridge_status.",
		Hints:  readOnly,
		Output: serverInfoSchema,
	}, handle("getting server info", func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string]any, error) {
		info, err := hb.ServerInformation(ctx)
		if err != nil {
			return nil, nil, err
		}
		out := asObject(info)
		res, err := structuredText(out)
		return res, out, err
	}))
}
