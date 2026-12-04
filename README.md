# homebridge-mcp

An [MCP](https://modelcontextprotocol.io) server for administering a [Homebridge](https://homebridge.io) instance, written in Go and shipped as a single static binary.

> **Status: early.** The server speaks MCP over stdio and Streamable HTTP and has its first read-only tools (status, server and host information, accessories, recent logs). Most of what is described below is designed but not built yet; see the [roadmap](docs/roadmap.md).

## What it does

homebridge-mcp runs on the same host as Homebridge, as its own service, and lets an MCP client such as Claude inspect and manage it:

- **Devices:** list, inspect and control accessories, with every value checked against the device's limits. Locks, garage doors and alarms need a separate tool and the user's confirmation.
- **Scenes and history:** save and replay scenes; recorded accessory values, child-bridge crashes and host load over time.
- **Homebridge:** status, restarts, child bridges, cached accessories, pairing, full backups and restores.
- **Configuration:** read with secrets hidden, validate against each plugin's own schema, change with a dry run and a diff first, and undo any change.
- **Plugins, Homebridge and Node.js upgrades:** install, update and uninstall with trust signals, a compatibility preflight, a health check afterwards and automatic rollback.
- **Diagnosis:** log search, grouped and trended errors, unresponsive-device detection, host health and a security audit.
- **Alerts and integration:** notifications through ntfy, Pushover, Telegram, a webhook or email; live MCP resources; optional Prometheus metrics.

It works with the standard Homebridge UI (`homebridge-config-ui-x`) and needs nothing else installed.

## Documentation

- [Design overview](docs/README.md)
- [Tools, resources and prompts](docs/tools.md)
- [Built-in services](docs/services.md)
- [Security](docs/security.md)
- [Configuration and deployment](docs/configuration.md)
- [Roadmap](docs/roadmap.md)

## Building

Requires Go 1.27 or later.

```sh
make build                                   # dist/homebridge-mcp
dist/homebridge-mcp                          # MCP over stdio
HOMEBRIDGE_MCP_TOKEN=change-me dist/homebridge-mcp -http   # http://127.0.0.1:8582/mcp
```

Pushing a `v*` tag builds the static binaries for `linux/amd64`, `linux/arm64` and `darwin/arm64` and publishes them with `SHA256SUMS` as a GitHub release (`.github/workflows/release.yml`); every push and pull request runs the lint, tests and release builds (`ci.yml`).

The server reaches the Homebridge UI at `HOMEBRIDGE_URL` (default `http://127.0.0.1:8581`) as the user in `HOMEBRIDGE_USERNAME` and `HOMEBRIDGE_PASSWORD`. HTTP mode requires `HOMEBRIDGE_MCP_TOKEN`; clients send it as `Authorization: Bearer <token>`. See [configuration](docs/configuration.md) for everything else.

## License

[MIT](LICENSE)
