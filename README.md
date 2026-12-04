# homebridge-mcp

An [MCP](https://modelcontextprotocol.io) server for administering a [Homebridge](https://homebridge.io) instance, written in Go and shipped as a single static binary.

> **Status: early scaffold.** The server starts and speaks MCP over stdio and Streamable HTTP, but none of the Homebridge tools exist yet. This README describes what the project is being built to do.

## What it will do

homebridge-mcp runs on the same host as Homebridge and lets an MCP client such as Claude inspect and manage it:

- **Accessories:** list, read, and control them, with locks, garage doors, and alarms kept behind a separate, explicitly destructive tool.
- **Server and child bridges:** status, pairing information, restarts, cached accessories.
- **Configuration:** read with secrets redacted, patch or replace with a dry-run diff, and restore from the backup taken before each write.
- **Plugins:** search, install, update, uninstall, and configure.
- **Logs and system information:** recent logs, log search, CPU, memory, and uptime.
- **Node.js:** upgrade the Node.js version Homebridge runs on, checking installed plugins against the target version first.

The first goal is tool-for-tool parity with the MCP server in [mp-consulting/homebridge-ai-kit](https://github.com/mp-consulting/homebridge-ai-kit), using the same tool names so clients can switch between them. Because this server runs on the Homebridge host instead of only calling the Homebridge UI's REST API, it can then go further: managing plugins and child bridges when the UI cannot, and upgrading Node.js.

## Design

- 100% Go, built with `CGO_ENABLED=0` for a static binary. No Node.js helper processes.
- Built on the official [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk).
- Transports: stdio, and Streamable HTTP with bearer-token authentication and `read` / `control` / `admin` token scopes.
- Targets: `linux/amd64`, `linux/arm64`, `darwin/arm64`. The primary deployment is Ubuntu Linux alongside Homebridge, as its own service.

## Building

Requires Go 1.27 or later.

```sh
make build                                   # dist/homebridge-mcp
dist/homebridge-mcp                          # MCP over stdio
HOMEBRIDGE_MCP_TOKEN=change-me dist/homebridge-mcp -http   # http://127.0.0.1:8582/mcp
```

HTTP mode requires `HOMEBRIDGE_MCP_TOKEN`; clients send it as `Authorization: Bearer <token>`.

## License

[MIT](LICENSE)
