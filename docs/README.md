# homebridge-mcp design

homebridge-mcp is an MCP server for administering a Homebridge instance. It is written entirely in Go, ships as one static binary, and runs on the same host as Homebridge as its own service. MCP clients reach it locally over stdio or remotely over Streamable HTTP.

| Document | Contents |
|---|---|
| [tools.md](tools.md) | Every tool, resource and prompt: inputs, outputs, scopes, behaviour |
| [services.md](services.md) | What the server does beyond calling Homebridge: recorder, scenes, jobs, upgrades and rollback, config validation, change history, insights, alerts, metrics |
| [security.md](security.md) | Threat model, authentication, scopes, confirmation, secrets, untrusted data, audit log, host privilege |
| [configuration.md](configuration.md) | Flags, environment, data directory, deployment, privileged operations |
| [roadmap.md](roadmap.md) | Build order and what exists today |
| [verification.md](verification.md) | Checklist for the checks that need real hosts and services |

## Capabilities

- **Devices:** list, inspect and control accessories, one or many at a time, with every value checked against the device's own limits. Locks, garage doors and alarms need a separate tool and the user's confirmation.
- **Scenes:** capture the current state of accessories as a scene and replay it.
- **History:** recorded values of every accessory, child-bridge restarts and crashes, host load over time.
- **Homebridge:** status, restarts, child bridges (control and setup), cached accessories, pairing, backups.
- **Configuration:** read with secrets hidden, validate against each plugin's own schema, change with a dry run and a diff first, and undo any change.
- **Plugins:** search with trust signals, install, update and uninstall as jobs, with a compatibility preflight, a health check afterwards and automatic rollback.
- **Homebridge and Node.js upgrades:** the same preflight and rollback, including a compatibility check of every plugin against the target Node.js version.
- **Diagnosis:** log search, grouped and trended errors, unresponsive-device detection, host health, a security audit.
- **Alerts:** notifications through ntfy, Pushover, Telegram, a webhook or email when Homebridge goes down, a child bridge crash-loops, an upgrade fails, disk runs low and more.
- **Integration:** live MCP resources clients can subscribe to, and an optional Prometheus metrics endpoint.

## Architecture

```text
 MCP clients ──stdio or HTTPS──▶ homebridge-mcp ──REST + socket.io──▶ Homebridge UI ──▶ Homebridge
                                   │    │                              (homebridge-config-ui-x)
                                   │    └──fixed commands via sudo──▶ hb-service, Node.js, npm
                                   │
                                   ├── data directory: scenes, history, jobs, changes, alerts, audit log
                                   └── outbound: npm registry, nodejs.org, notification services
```

- **Homebridge UI backend** (`internal/hbui`). The Homebridge UI (`homebridge-config-ui-x`, the web interface installed with Homebridge) already offers most of what is needed through its REST API and socket.io connection. Going through it keeps it accurate and reuses its own checks and config backups. Everything it can do is done through it.
- **Host backend.** What the Homebridge UI cannot do, or cannot do while it is down: switching the Node.js version, rebuilding native modules, plugin operations when the UI is unreachable, reading files the UI does not expose. Done with fixed commands, never a shell, with only the privileges [security.md](security.md#host-privilege) allows.
- **Built-in services** ([services.md](services.md)). State the Homebridge UI does not keep: the recorder, scenes, jobs, the change history, alert rules.
- **MCP layer** (`internal/mcpserver`). Tools, resources and prompts. Tools depend on interfaces, not on the backends directly, so every tool is tested against fakes with no network, Homebridge or root.

Two backends behind separate interfaces let the tools be tested without either: a fake HTTP server for the Homebridge UI, a fake command runner for the host.

## Why a separate service

The server restarts Homebridge, upgrades its runtime and rolls those changes back. If it ran inside Homebridge (as a plugin) it would cut its own connection on every restart and could not recover a failed upgrade. As its own service it keeps running through both, keeps its history continuous, and can alert when Homebridge does not come back.

## Terms

| Term | Meaning |
|---|---|
| Homebridge UI | `homebridge-config-ui-x`, the web interface installed with Homebridge (default port 8581). This server talks to its API; it has no UI of its own. |
| Child bridge | A plugin running in its own Homebridge process, paired separately in the Home app. |
| Service / accessory | An accessory exposes one or more services (Lightbulb, Switch). Tools address services by `uniqueId`. |
| Characteristic | A value of a service (On, Brightness, LockTargetState). |
| Security characteristic | A characteristic that locks, opens or disarms something; see [security.md](security.md#accessory-safety). |
| Job | An operation that outlasts a tool call, followed by id. |
| Change | A recorded, usually undoable, modification made through this server. |
