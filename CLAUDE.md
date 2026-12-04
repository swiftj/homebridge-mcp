# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

An MCP server for administering a Homebridge instance, written in 100% Go and shipped as one static binary. It runs on the same host as Homebridge, as its own service (the target is an Ubuntu Linux machine running the official apt package; macOS must also work), and is reached by MCP clients over stdio or Streamable HTTP.

The full design is in [docs/](docs/README.md) and is the spec: [tools.md](docs/tools.md) (every tool, resource and prompt), [services.md](docs/services.md) (recorder, scenes, jobs, upgrades and rollback, config validation, change history, alerts, metrics), [security.md](docs/security.md), [configuration.md](docs/configuration.md), [roadmap.md](docs/roadmap.md), [verification.md](docs/verification.md) (the checks on real hosts and services). Read the relevant section before implementing anything, and update the docs in the same change when behaviour differs from them. Everything in security.md is a requirement.

This project is independent. Use its own names and wording throughout; do not reference or copy from other Homebridge MCP projects or alternative Homebridge UIs.

## State of the repository

Roadmap phases 1 to 11 are built (phase 9 still needs its checks on the real Ubuntu host, phase 10 its checks against the real notification services, both listed in [verification.md](docs/verification.md)); see [roadmap.md](docs/roadmap.md) for what is next. 36 read-only tools (41 with the recorder, which adds the four history tools and `list_alerts`), four device control tools (with `run_scene`) and 31 admin tools (config writes and validation, restarts, child bridge actions, cached accessories, backups and restore, scenes, plugin install, update and uninstall, Homebridge updates, Node.js upgrades and plugin rebuilds, the change history and undo, notification channels and alert rules), plus the status, accessories, recent-logs, alerts and changes resources (with accessory, plugin, child-bridge and scene templates and subscriptions) the eight prompts and `/metrics`, exist; [tools.md](docs/tools.md) marks each `built`.

- `cmd/homebridge-mcp`: settings (`settings.go`: every flag with its environment variable), serving (`serve.go`; `recorder.go` starts the recorder), the `token add|list|revoke` subcommand and the `helper` subcommand (`helper.go`, root via sudo; `mint-ui-token`; `npm-install`/`npm-uninstall` in `helper_npm.go` for the apt layout only; `apt-install-homebridge`, `apt-snapshot`, `apt-restore` in `helper_apt.go`; `update-node`, `rebuild`, `service-restart` in `helper_node.go`; re-validates every argument). Host operations are offered only with `-helper` set and the Homebridge UI on loopback (`uiIsLocal`). `-http` refuses to start without a token (`HOMEBRIDGE_MCP_TOKEN` or the tokens file).
- `internal/auth`: scopes, principals, the static token, the hashed tokens file (`Store`, reloaded on change) and `Multi`. `internal/fsutil`: atomic writes.
- `internal/hbconfig`: config.json as an order-preserving JSON value (numbers kept exactly), its redaction, and the editing helpers config writes use: `Restore` (puts secrets back for `__REDACTED__` placeholders), `MergePatch`, `Equal`, `Diff`, `UnifiedDiff`.
- `internal/configcheck`: config validation (structure, bridges, plugin schemas, uniqueness, references), pure, fed an `Env` of installed plugins.
- `internal/changes`: the change history store under `<data-dir>/changes`, with the before and after config of each config change for undo.
- `internal/audit`: the JSONL audit log with rotation and a reader; `internal/redact`: secret-key redaction of arguments.
- `internal/uitoken`: Homebridge UI service tokens (HS256 with the key in `.uix-secrets`), from the key file or from the helper.
- `deploy/`: the systemd unit, settings example and sudoers rule for Linux, and the launchd plist and sudoers rule for macOS. `.github/workflows/`: `ci.yml` (lint, tests, race tests, static release builds) and `release.yml` (a `v*` tag publishes the binaries with `SHA256SUMS`). `scripts/verify-host.sh`: the guided run of docs/verification.md on the Ubuntu host (a small MCP-over-HTTP client in bash with curl and jq).
- `internal/hbui`: client for the Homebridge UI's REST API: authentication through a `TokenSource` (password login built in, or `uitoken`), shared token renewal on 401, a 5-minute pause after a refused login, bounded bodies, bounded log tail, credentials scrubbed from errors. `operations.go` runs plugin install, update and uninstall and backup restore over socket.io (`ErrOutcomeUnknown` when the connection drops before the acknowledgement). `APIError.MissingRoute` tells a route the running UI lacks apart from a real 404; report those with `UnsupportedError`. `routes.go` holds the phase 3 read routes; plugin names are checked with `ValidPluginName` before any request.
- `internal/socketio`: the socket.io v5 client over Engine.IO v4 long-polling (one namespace per connection, acks, ping watchdog); `hbui.DialSocket` authenticates it.
- `internal/jobs`: the job runner (`<data-dir>/jobs`): one exclusive software change at a time, masked capped output, records that survive restarts. `internal/semver`: versions and node-semver ranges. `internal/npm`: registry, download counts, advisories, GitHub issues and CHANGELOG, `BreakingNotes`. `internal/hostnpm`: the npm fallback through the helper. `internal/hostops`: the Homebridge and Node.js host operations through the helper, and the installed apt package version. `internal/nodedist`: Node.js releases and the release schedule. `internal/aptpkg`: which homebridge apt package brings which Node.js, Homebridge and Homebridge UI, from the apt package's GitHub release notes.
- `internal/notify`: notification channels and alert rules (`<data-dir>/notifications.json`; secrets redacted in output, restored from `__REDACTED__`) and `Sender` for webhook, ntfy, Pushover, Telegram and email. `internal/watchdog`: rule evaluation over the recorder's history and the job runner, alerts and cooldowns in `<data-dir>/alerts.json`, quiet hours; it runs only with the recorder. `internal/loginsights`: log line signatures and period comparison. `internal/promtext`: the Prometheus text format and labelled counters.
- `internal/scenes`: the scene store (`<data-dir>/scenes.json`): ids from names, validation, `Encode`/`Decode` for the undo data of scene changes. Capturing and running scenes is in `mcpserver/tools_scenes.go`, which also holds the scene branch of undo.
- `internal/recorder`: the recorder (docs/services.md, Recorder): `Store` (day files under `<data-dir>/history`), the pure queries (`History`, `Coverage`, `ChildBridgeHealth`, `Unresponsive`, `LastSeen`) and `Run`, the live loop (socket feeds with polling fallback, host samples, hourly snapshots, pruning).
- `internal/hblog`: pure helpers for Homebridge log text: colour stripping, credential masking, line parsing (time, level, plugin prefix), time bounds for `search_logs`.
- `internal/mcpserver`: `New` registers every tool; tools depend on the `Homebridge` interface (`homebridge.go`), not the concrete client. `helpers.go` holds the conventions every tool follows: `addTool` refuses a tool without declared hints, or with structured output but no explicit schema (the SDK infers strict schemas from Go types, and an output that fails its schema is a protocol error); `handle` turns failures into isError results; `untrusted` wraps Homebridge free text, and `untrustedJSON` is the text block of any structured output that carries names or other text from Homebridge, plugins or npm. `policy.go` holds the per-session `registry`: tools outside the session's scope are not registered (`toolSpec.Scope` is required for write tools), `confirm` asks for confirmation through multi-round-trip input requests with a signed request state, and every non-read-only call is audited. `characteristics.go` holds the security-characteristic rules and the value checks every characteristic write goes through; `tools_control.go` the control tools. `configwrite.go` is the pipeline every config write goes through (read, restore secrets, validate, diff, dry run, confirm, write, record); `changelog.go` records changes for every write tool. `tools_history.go` holds the history tools, registered only when `Options.History` is set; `tools_stale.go` the stale-cache tools; `live.go` the `LiveHub` that turns recorder changes into resource notifications. `preflight.go` holds the preflight and trust signals; `pluginjobs.go` the plugin job body (operation, fallback, restart decision, health watch, rollback) and the restore job; `tools_jobs.go` the job, plugin change, `check_upgrade` and `restore_backup` tools. `upgrades.go` holds install detection (`detectInstall`: apt, hb-service, Docker, Synology, other), target resolution and the Homebridge and Node.js preflight; `upgradejobs.go` the upgrade and rebuild job bodies with their rollback; `tools_upgrades.go` `get_node_status`, `update_homebridge`, `upgrade_node` and `rebuild_plugins`. `tools_alerts.go` holds the notification channel, rule and alert tools, the alerts resource, `AlertNotifier` (the watchdog's Notify) and `RequestedRestarts`; `tools_insights.go` `get_log_insights`; `tools_audit.go` `run_security_audit`; `prompts.go` the prompts (offered when the session has the tools they need; `registry.tools` records what `addTool` registered); `metrics.go` the `/metrics` collector (`MetricsHandler`), which `NewHTTPHandler` serves behind the same checks when `HTTPConfig.Metrics` is set. `NewHTTPHandler` adds throttling, the origin policy, bearer auth, the session cap and session-to-token binding at `/mcp`.

Tests drive the server through the SDK's in-memory transport and `httptest`, with no network, Homebridge or root needed. Keep every new tool testable the same way: Homebridge UI calls behind an interface with a fake, host operations behind a fake command runner.

## Hard constraints

- Go only. No Node.js helper processes shipped with the server, no cgo.
- Every build and the default test run use `CGO_ENABLED=0`; the release binary must be static. The race detector needs cgo, so it is a test-only exception.
- Release targets: `linux/amd64`, `linux/arm64`, `darwin/arm64`.
- MCP library: the official Go SDK, `github.com/modelcontextprotocol/go-sdk` (v1.9.0 at the time of writing). Do not hand-roll MCP, and do not add a second MCP library.
- Prefer the standard library. Storage is plain files written atomically (no database). The socket.io client the Homebridge UI needs is implemented in-house over HTTP long-polling.

## Facts about the target that shape the design

Verified against homebridge-config-ui-x 5.30.2 source (2026-12-03). The Homebridge UI on the target host is the standard `homebridge-config-ui-x`.

- **Prefer the Homebridge UI where it can do the job**, so it stays accurate and its own checks and backups are reused. Go to the host only for what it cannot do.
- **Plugin install, update and uninstall exist only over socket.io** (`/plugins` namespace), with no job ids; the outcome is lost if the connection drops. The server's job runner holds the connection and is the job tracker.
- **Live changes are pushed over socket.io** (accessories, Homebridge status, child-bridge status); host metrics are not.
- **No API keys.** Authenticate with a dedicated Homebridge UI user, or with service tokens signed with the key in `<storage>/.uix-secrets`.
- **hb-service trims `homebridge.log` at about 1 MB**, so the recorder keeps its own copy of warnings and errors.
- **On the apt install, Node.js is bundled in `/opt/homebridge`** and replaced by every apt upgrade; changing Node.js there means changing the `homebridge` package version.
- **Node.js changes are the most dangerous operation.** `hb-service update-node` checks no plugin compatibility and has no rollback; the server supplies both ([services.md](docs/services.md#upgrade-preflight-and-rollback)).
- **Privilege:** the server never runs as root; privileged work goes through its own `helper` subcommand via one sudoers rule, with fixed commands and re-validated arguments. Never pass client text to a shell.
- **A full Homebridge restart can stop the Homebridge UI too**, so the server is a separate service with its own unit, independent of Homebridge's.

Confirm paths, commands and endpoints on the real host before shipping host operations; the Homebridge UI serves its API description at `/swagger`.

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
