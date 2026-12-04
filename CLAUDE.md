# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## State of the repository

Early. Six read-only parity tools exist (`get_homebridge_status`, `get_server_status`, `get_system_info`, `list_accessories`, `get_accessory`, `get_recent_logs`) plus `get_mcp_server_info`. No write tools yet. The sections from "Goal" onward describe the agreed target, not existing code.

- `cmd/homebridge-mcp`: flags, environment, process lifecycle. stdio by default; `-http` serves Streamable HTTP and refuses to start without a bearer token in `HOMEBRIDGE_MCP_TOKEN`. Reaches the UI at `HOMEBRIDGE_URL` (default `http://127.0.0.1:8581`) with `HOMEBRIDGE_TOKEN`, or `HOMEBRIDGE_USERNAME` and `HOMEBRIDGE_PASSWORD`.
- `internal/hbui`: Homebridge UI REST client (login, shared token renewal on 401, bounded bodies, bounded log tail, credentials scrubbed from errors). `APIError.MissingRoute` detects Glass UI-only routes; report those with `UnsupportedError`.
- `internal/hblog`: pure helpers for Homebridge log text: ANSI stripping, credential masking, line parsing (time, level, plugin prefix), time bounds for `search_logs`.
- `internal/mcpserver`: `New` registers every tool; tools depend on the `Homebridge` interface (`homebridge.go`), not the concrete client. `helpers.go` holds the conventions every tool follows: `addTool` refuses a tool without declared hints, or with structured output but no explicit schema (the SDK infers strict schemas from Go types, and an output that fails its schema is a protocol error); `handle` turns failures into isError results; `untrusted` wraps Homebridge free text. `NewHTTPHandler` adds bearer auth and cross-origin protection at `/mcp`. Token scopes, bad-token throttling, session limits, read-only mode and the audit log are not implemented yet.

Tests drive the server through the SDK's in-memory transport and `httptest`, with no network or Homebridge needed. Keep new tools testable the same way.

## Goal

An MCP server for administering a Homebridge instance, written in 100% Go, shipped as one static binary. It runs on the same host as Homebridge (the target is an Ubuntu Linux machine; macOS must also work) and is reached remotely by MCP clients.

Two parts:

1. **Parity** with the MCP server in [mp-consulting/homebridge-ai-kit](https://github.com/mp-consulting/homebridge-ai-kit) (TypeScript, runs as a Homebridge plugin or Node CLI). Only its MCP server is in scope, not its "Assistant" library or its Homebridge plugin and UI.
2. **Beyond parity**: install, upgrade, uninstall, and configure Homebridge plugins and child bridges, and upgrade the Node.js version Homebridge runs on.

## Hard constraints

- Go only. No Node helper processes shipped with the server, no cgo.
- Every build and the default test run use `CGO_ENABLED=0`; the release binary must be static. The race detector needs cgo, so it is a test-only exception.
- Release targets: `linux/amd64`, `linux/arm64`, `darwin/arm64`.
- MCP library: the official Go SDK, `github.com/modelcontextprotocol/go-sdk` (v1.9.0 at the time of writing). Do not hand-roll the protocol, and do not mix in a second MCP library.

## Reference server: what parity means

Taken from the homebridge-ai-kit README (package version 3.1.3). The README does not give per-tool input schemas; read `src/mcp` in that repository before implementing a tool, and keep its tool names and parameter names so clients can switch servers without changes.

**Transports.** stdio, and Streamable HTTP at `/mcp` (default `127.0.0.1:8582`). No SSE transport.

**HTTP security.**
- `Authorization: Bearer <token>`, compared in constant time.
- Token scopes, each including the previous: `read` (read-only tools), `control` (adds `set_accessory`, `set_security_accessory`, `set_accessories`, `run_scene`), `admin` (everything else).
- Requests with an `Origin` header are refused with 403 unless the origin is loopback, the server's own IP, or allow-listed.
- After 5 wrong tokens from one address: 429 with `Retry-After`, doubling up to 5 minutes.
- Sessions: 30 idle minutes, at most 32, each bound to the token that opened it.

**Tools (43).**
- Accessories: `list_accessories`, `get_accessory`, `set_accessory`, `set_security_accessory`, `set_accessories`, `get_accessory_layout`, `get_accessory_history`
- Server: `get_homebridge_status`, `get_server_status`, `restart_homebridge`, `get_pairing_info`, `get_cached_accessories`, `remove_cached_accessory`, `reset_cached_accessories`
- Child bridges: `list_child_bridges`, `get_child_bridge_health`, `restart_child_bridge`, `stop_child_bridge`, `start_child_bridge`
- Scenes: `list_scenes`, `run_scene`, `save_scene`
- Notifications: `send_test_notification`
- Config: `get_config`, `update_config`, `patch_config`, `list_config_backups`, `restore_config`
- Backups: `create_backup`, `list_backups`
- Plugins: `list_plugins`, `search_plugins`, `lookup_plugin`, `get_plugin_versions`, `get_plugin_config_schema`, `get_plugin_changelog`, `install_plugin`, `update_plugin`, `uninstall_plugin`, `get_plugin_job`
- System: `get_system_info`
- Logs: `get_recent_logs`, `search_logs`

**Resources** (subscribable): `homebridge://accessories`, `homebridge://logs/recent`, `homebridge://status`. Templates: `homebridge://accessory/{uniqueId}`, `homebridge://plugin/{name}`, `homebridge://child-bridge/{id}`.

**Prompts:** `diagnose-logs`, `plan-upgrade`, `audit-config`, `troubleshoot-device`, `nightly-health-check`, `scene-builder`.

**Safety behaviour that is part of parity, not optional polish.**
- Locks, garage doors, and alarms (`LockTargetState`, `TargetDoorState`, `SecuritySystemTargetState`) are writable only through `set_security_accessory`. `set_accessory`, `set_accessories`, `run_scene`, and `save_scene` refuse them.
- `set_accessory` validates the value against the characteristic (format, min/max, step, valid values, write permission) before writing.
- Config secrets are returned as `__REDACTED__`; on `patch_config` that sentinel means "keep the current value". `includeSecrets` works only when explicitly enabled and not read-only.
- Every config write supports `dryRun` (redacted diff), takes a backup first, and names the backup that undoes it.
- Read-only mode removes the write tools from the tool list rather than failing them at call time.
- Destructive tools ask for confirmation through MCP elicitation when the client supports it; dry runs skip it.
- Each tool declares `readOnlyHint` / `destructiveHint`; list and get tools return `structuredContent` with an `outputSchema`.
- Logs, changelogs, and other free text from Homebridge are wrapped in `<untrusted-data source="…">`; credential-shaped text in logs is masked.
- Write calls go to a JSONL audit log (args redacted, rotated at 5 MB, 3 old files kept).

**Caveat.** The reference talks to the Homebridge UI's REST API only, and several of its tools exist only on Homebridge Glass UI: `get_accessory_history`, `get_child_bridge_health`, the scene tools, `send_test_notification`, and the plugin install/update/uninstall job endpoints (`POST /api/plugins/install|update|uninstall`, `GET /api/plugins/jobs/:id`). Which UI the target host runs (stock `homebridge-config-ui-x` or Glass UI) has not been confirmed. Ask before designing those tools, and make each one report an unsupported UI clearly instead of failing obscurely.

## Design consequences of running on the Homebridge host

The reference is a remote REST client. This server is co-located with Homebridge, which is what makes the extra scope possible and where most of the design risk sits.

- **Two backends.** The UI REST API (default `http://127.0.0.1:8581`, authenticated by API token or username and password) covers the parity tools. Local host operations cover what the API cannot do: managing Node.js, and plugin or service work when the UI is down. Keep them behind separate interfaces so parity tools can be tested against a fake HTTP server and host operations against a fake command runner.
- **Prefer the UI API where it exists.** Plugin and config changes made through it stay consistent with what the UI shows and reuse its validation and backups. Go around it only for things it does not offer.
- **Installation layout is not fixed.** Discover it; do not hard-code it. The official apt package on Ubuntu puts a bundled Node.js under `/opt/homebridge` and storage under `/var/lib/homebridge`, managed by `hb-service` under systemd. macOS and manual npm installs differ. Verify paths, the `hb-service` subcommands, and the REST endpoints against the real host (the UI serves its API description at `/swagger`) before relying on them.
- **Node.js upgrades are the most dangerous operation here.** A bad Node version takes down Homebridge and every native-module plugin. A Node upgrade tool needs to check each installed plugin's `engines` range against the target version, record the current version, restart, check health afterwards, and offer a way back. Treat it as `admin` scope and destructive.
- **Privilege.** Changing Node or restarting the service needs more rights than the server should hold by default. Do not run the whole server as root. Use a narrow, explicit mechanism (for example a sudoers rule for specific commands) and never pass client-supplied text to a shell: run fixed argv, and validate plugin names and versions against npm naming rules first.
- **Long operations.** Plugin installs and Node upgrades outlast a tool call. Follow the reference pattern: start a job, wait a bounded time, return a job id that a status tool can follow.
- **The server can cut its own connection.** Restarting Homebridge does not restart this server, which is one reason it is a separate binary and not a plugin. Keep it that way: its own systemd unit, independent of Homebridge's.

## Commands

```sh
make build       # static binary for this machine in dist/
make release     # static binaries for linux/amd64, linux/arm64, darwin/arm64
make test        # CGO_ENABLED=0 go test -count=1 ./...
make test-race   # race detector (the only place cgo is allowed)
make lint        # gofmt check, go vet, golangci-lint v2
make             # lint, test, build

CGO_ENABLED=0 go test ./internal/mcpserver -run TestHTTPAuth   # single test
HOMEBRIDGE_MCP_TOKEN=... dist/homebridge-mcp -http -port 8582  # run over HTTP
```
