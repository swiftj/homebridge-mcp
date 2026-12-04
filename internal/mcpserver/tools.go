package mcpserver

import "github.com/modelcontextprotocol/go-sdk/mcp"

// registerHomebridgeTools adds the tools backed by the Homebridge UI API.
func registerHomebridgeTools(s *mcp.Server, hb Homebridge) {
	registerServerTools(s, hb)
	registerSystemTools(s, hb)
	registerAccessoryTools(s, hb)
	registerLogTools(s, hb)
}
