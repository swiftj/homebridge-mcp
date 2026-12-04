// Package mcpserver builds the homebridge-mcp MCP server and its HTTP front end.
package mcpserver

import (
	"context"
	"runtime"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Name is the MCP implementation name reported to clients.
const Name = "homebridge-mcp"

// Info describes this server process. It is the output of get_mcp_server_info.
type Info struct {
	Name      string `json:"name" jsonschema:"MCP server name"`
	Version   string `json:"version" jsonschema:"homebridge-mcp version"`
	GoVersion string `json:"goVersion" jsonschema:"Go toolchain the binary was built with"`
	OS        string `json:"os" jsonschema:"operating system the server runs on"`
	Arch      string `json:"arch" jsonschema:"CPU architecture the server runs on"`
}

// New returns an MCP server with every tool registered. With a nil hb only
// the tools that do not need Homebridge are registered.
func New(version string, hb Homebridge) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: Name, Version: version}, nil)

	closedWorld := false
	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_mcp_server_info",
		Description: "Report the version and platform of the homebridge-mcp server itself (not of Homebridge).",
		Annotations: &mcp.ToolAnnotations{
			Title:         "Get MCP server info",
			ReadOnlyHint:  true,
			OpenWorldHint: &closedWorld,
		},
	}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, Info, error) {
		return nil, Info{
			Name:      Name,
			Version:   version,
			GoVersion: runtime.Version(),
			OS:        runtime.GOOS,
			Arch:      runtime.GOARCH,
		}, nil
	})

	if hb != nil {
		registerHomebridgeTools(s, hb)
	}
	return s
}
