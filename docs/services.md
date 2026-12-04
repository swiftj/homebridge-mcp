# Built-in services

homebridge-mcp is not only a set of tools that call the Homebridge UI. It runs all the time on the Homebridge host, as its own service, so it can keep state the Homebridge UI does not: scenes, history, health records, jobs, a change history, alerts. This document describes those services. The tools that expose them are listed in [tools.md](tools.md).

Services that run in the background (the recorder, the watchdog, the job runner) only run while the server runs. In the recommended deployment that is always ([configuration.md](configuration.md#deployment)). In stdio mode the server runs only while a client has it open, so history has gaps; tools that depend on history say how much of the requested period was covered.

## Data directory

All state lives in one directory owned by the server's user: `-data-dir`, default `/var/lib/homebridge-mcp` on Linux and `~/Library/Application Support/homebridge-mcp` on macOS.

| Path | Contents | Kept |
|---|---|---|
| `tokens.json` | Hashed HTTP tokens and their scopes | Until revoked |
| `scenes.json` | Saved scenes | Until deleted |
| `notifications.json` | Notification channels and alert rules (mode 0600) | Until changed |
| `alerts.json` | The watchdog's alerts, cooldowns and the jobs already alerted (mode 0600) | Cleared alerts 7 days |
| `history/YYYY-MM-DD.jsonl` | Recorder samples and events, one file per day | 7 days (`-history-days`) |
| `jobs/<id>.json` | Job records with their masked output | 7 days |
| `changes/` | Change history: one record per change, plus the files needed to undo it | 30 days or 200 changes, whichever is more |
| `audit.jsonl` (+ `.1`–`.3`) | Audit log ([security.md](security.md#audit-log)) | Rotated at 5 MB |

Every file is written atomically (write to a temporary file, sync, rename), so a crash or power cut never leaves a half-written file. Storage is plain files in the standard library: no database, no cgo.

## Recorder

The recorder is the basis for accessory history, child-bridge health, unresponsive-device detection, host trends, live resources and alerts.

- **Pushed changes.** The recorder keeps socket.io connections open to the Homebridge UI and receives changes as they happen: characteristic changes (`/accessories`, event `accessories-data`, which needs Homebridge's insecure mode, the hb-service default), Homebridge up and down (`status`, `homebridge-status`) and child-bridge status (`/child-bridges`, `child-bridge-status-update`).
- **Polling.** Host metrics are not pushed, so they are read every 60 seconds (`-record-interval`). If a socket cannot be kept open, the recorder polls the same data at that interval instead and records the switch as an event, reconnecting with backoff (1 second doubling to 1 minute). If `/accessories` sends nothing within 30 seconds of connecting (Homebridge not in insecure mode), the recorder polls and tries the socket again after a minute.
- **The log.** hb-service trims `homebridge.log` once it passes about 1 MB, so the log on disk often covers only hours. The recorder therefore follows the log (socket `log`, event `tail-log`) and keeps every warning and error line, masked, in its own history for the full retention period. After a reconnect, the log tail the Homebridge UI sends first is compared with the newest stored line, so lines are not stored twice.
- **Characteristic values** (numbers and booleans) are stored when they change, plus once an hour for every accessory, so a query never has to look back further than an hour for a starting value.
- **Events** are stored as they are noticed: Homebridge up, down or restarting; a child bridge changing status or process id; an accessory control failure (`accessory-control-failure`); an accessory going unreachable or coming back; the recorder itself starting and stopping (so gaps are explicit).
- **Host samples:** CPU load, memory available, free disk space on the Homebridge storage path, size of the Homebridge log file.
- Writes are append-only, one file per day. Files older than the retention period are deleted at the first sample after midnight.
- Memory use is bounded: the recorder keeps only the latest value per characteristic in memory, and queries stream the day files.

Queries average a series into equal time buckets so that a response never has more than `maxPoints` points (default 48, range 2–500 in `get_accessory_history`).

## Child-bridge health

From the recorder's events for each child bridge:

- **Restarts:** a new process id, or a status change through stopped/down back to ok.
- **Crashes:** a restart that the server did not request and that was not preceded by a manual stop. Restarts requested through this server, or through the Homebridge UI's stop and start, are not crashes.
- **Crash loop:** 3 or more crashes within 10 minutes. A crash loop raises an alert and is the trigger for automatic rollback after an upgrade.
- **Uptime:** time since the last restart.

The Homebridge UI reports no uptime, restart or crash information for child bridges (only `status`, `pid` and `manuallyStopped`), so all of this is the recorder's own. The Homebridge log is also to be read for child-bridge exit messages, so that crashes before the recorder started are counted too, labelled as from the log; this part is not built yet.

## Scenes

A scene is a named list of characteristic writes, kept in `scenes.json` and managed only through this server (it does not appear in the Homebridge UI or the Home app).

- Scene: `id` (derived from the name, unique), `name`, `actions` (each `uniqueId`, `characteristicType`, `value`), `schedules` (always empty: scheduling is left to HomeKit automations), `lastRun` (`at`, `ok`, `trigger`).
- **Saving** captures the current values of the given accessories: every writable characteristic (or only the ones named) except identity characteristics (`Identify`, `Name`, `ConfiguredName`), binary formats (`tlv8`, `data`), strings over 256 characters, and security characteristics, which are never captured. At most 50 actions per scene. `dryRun` shows what would be captured. Saving under an existing name replaces that scene and is recorded in the change history.
- **Ids:** the name in lower case with every run of other characters than a–z and 0–9 turned into one `-` (at most 48 characters; `scene` when nothing is left), with `-2`, `-3` and so on added when another scene has that id. A trailing number in the name joins the word before it, so it cannot be mistaken for that suffix: "Party 2024" becomes `party2024`. Replacing a scene keeps its id. At most 200 scenes.
- **Running** re-validates each action against the accessory's current metadata, then applies them in order. One failed action does not stop the others; the result reports each action's outcome. Running is not atomic: HomeKit has no transactions. `lastRun` records the outcome.
- **Undo:** saving and deleting are recorded with the scene before and after the change, so undo puts the scene back exactly (a new scene is removed). Undo is refused when the scene changed again since, unless forced.
- `scenes.json` is `{"version": 1, "scenes": [...]}`, mode 0600, rewritten atomically after every change. A damaged file stops the server at startup rather than being overwritten.

## Job runner

Operations that outlast a tool call run as jobs: plugin install, update and uninstall; Homebridge update; Node.js upgrade and rollback; native module rebuilds.

- Starting one waits for it up to 120 seconds (`wait`, default true). If the job finishes in that time the result is final; otherwise the result carries a job id for `get_plugin_job` (plugin jobs) or `get_job` (any job). The job goes on either way: it belongs to the server, not to the call.
- One software-changing job runs at a time. A second request while one runs is refused with the running job's id, not queued: two concurrent npm operations on the same install are unsafe.
- A job records its kind, arguments, status (`running`, `succeeded`, `failed`, `rolled_back`), start and end times, the change-history entry it produced, and its output. Output is masked for credentials and capped at the last 256 KiB.
- **Plugin and Homebridge jobs go through the Homebridge UI**, the same way its plugin page does, so the UI stays accurate and its own npm handling (install path, flags, bundles) is reused. The UI does this over socket.io, not REST: namespace `/plugins`, events `install`, `update`, `uninstall` and `homebridge-update`, with output streamed as `stdout` events and the outcome in the acknowledgement. The UI gives no job id and loses the outcome if the connection drops, so the job runner keeps the connection open for the whole operation and is the job tracker. The UI runs one package operation at a time and stops one after 30 minutes.
- The Homebridge UI also has a REST update route, but it restarts Homebridge on its own as soon as the update finishes. The job runner does not use it, because restarting and checking health are part of its own sequence.
- **Fallback.** When the Homebridge UI cannot be reached at all, plugin jobs run npm on the host through the privileged helper ([configuration.md](configuration.md#privileged-operations)), the way the UI would: as the Homebridge service user, in the Homebridge storage directory. Only the official apt package layout is supported. It is not used when the UI refused or failed the operation, or when the connection dropped mid-operation (the UI may still be running it). Nothing is restarted after a fallback change, since restarts go through the UI; the note says so.
- **Restarts.** After an install or update, a plugin with no config block restarts nothing (it does nothing until configured). A plugin whose blocks all run in child bridges restarts just those child bridges; otherwise Homebridge restarts. Uninstall restarts nothing. Each restart is recorded in the change history with the job id, so the recorder does not count it as a crash.
- **Health watch.** For the settling period the job polls Homebridge's status and the plugin's child bridges (every 5 seconds). It fails when Homebridge is not `up` at the end, when a child bridge of the plugin changes process 3 or more times (a crash loop) or is not `ok` at the end, or when the plugin logged more new error lines since the change than were in the log before it. Plugin lines are those whose prefix is the plugin's alias or one of its child bridges' names, or that name the package.
- **socket.io client.** The Homebridge UI speaks socket.io 4 (Engine.IO v4) and allows HTTP long-polling. The server implements the small part of that protocol it needs (connect to a namespace, authenticate in the handshake, emit with acknowledgement, receive events) over long-polling, using only the Go standard library.
- Job records survive a restart of this server. A job that was running when the server stopped is marked failed with the reason.

## Upgrade preflight and rollback

Every software change (plugin install or update, Homebridge update, Node.js upgrade) runs a preflight first. `dryRun` returns the preflight and stops.

**Preflight checks:**

- **Engines.** The target version's `engines.node` and `engines.homebridge` ranges (from the Homebridge UI's plugin list, or the npm registry for versions not yet installed) against the running versions, or, for a Node.js or Homebridge change, the target versions. For a Node.js upgrade, every installed plugin is checked, and each incompatible one is listed with the newest version of it that is compatible.
- **Native modules.** Whether the plugin or any of its dependencies builds native code, which must be rebuilt after a Node.js major version change.
- **Breaking changes.** The changelog between the installed and target versions, searched for breaking-change markers, quoted as untrusted data.
- **Advisories.** Known vulnerabilities in the target version (see plugin trust).
- **Space.** Free disk space on the storage path, and for an apt change in `/var/backups` for the snapshot of `/opt/homebridge` (block under 600 MiB, warn under 2 GiB).
- **Homebridge and Node.js changes** also check: the version changes (a major change or a move back warns), the target Homebridge's own `engines.node` against the target Node.js, Homebridge's changelog and advisories, the support dates of the target Node.js line (end of life or a non-LTS line warns), and for `hb-service` the 22.12.0 floor it installs above (a lower target blocks; a running version below it warns that there is no automatic rollback). An incompatible plugin blocks, with the newest version of it that supports the targets.

The preflight returns a verdict: `ok`, `warn` (proceed, with the reasons) or `block` (refused unless `force: true`, which is itself recorded).

**How each kind of change is made:**

| Change | Install type | Method |
|---|---|---|
| Plugin install, update, uninstall | any | Homebridge UI job (socket.io), npm fallback |
| Homebridge update | apt package | Upgrade the `homebridge` apt package through the privileged helper; it bundles Homebridge, the Homebridge UI and Node.js together |
| Homebridge update | other | Homebridge UI job (`homebridge-update`) |
| Node.js | apt package | Node.js is bundled in `/opt/homebridge` and replaced by every apt upgrade, so it cannot be changed on its own. `upgrade_node` reports which `homebridge` package version brings which Node.js version and upgrades the package. |
| Node.js | hb-service with Node in `/usr`, `/usr/local` or `/opt/homebridge` (Linux), `/usr/local` (macOS) | `hb-service update-node <version>` through the privileged helper (22.12.0 or later; it rebuilds native modules and restarts Homebridge itself) |
| Node.js | Docker, Synology | Not supported: Node.js comes with the image or Synology's package; reported with the reason |
| Node.js | anything else | Not supported; reported with the reason |

The install type comes from the Homebridge UI: its server information says when Homebridge runs from the apt package, in Docker or in the Synology package, and `GET /api/status/nodejs` gives the Node.js directory. The apt changes, `update-node` and rebuilds need the privileged helper and a Homebridge UI on this machine; without them those methods are reported unsupported. Which apt package brings which Homebridge, Homebridge UI and Node.js versions is read from the release notes of the apt package's GitHub releases; Node.js releases and support dates from nodejs.org and the Node.js release schedule (cached 15 minutes).

On the apt install a change runs: instance backup, snapshot of `/opt/homebridge`, `apt-install-homebridge <version>`, a native module rebuild when the Node.js major version changes, `service-restart` (the Homebridge UI restarts too, so the job keeps polling until it answers again), then the health watch.

`hb-service update-node` checks no plugin compatibility and keeps no way back; the preflight and rollback here supply both.

**Rollback points:**

- **Plugins and Homebridge (non-apt):** the previous version is reinstalled.
- **Node.js (non-apt):** the previous Node.js version is reinstalled with `hb-service update-node <previous>`, which rebuilds native modules itself. When the previous version is below 22.12.0 there is no automatic rollback; the preflight warns.
- **apt package:** before upgrading, the server archives `/opt/homebridge` (`apt-snapshot`, keeping the newest two) and records the package version. Rollback reinstalls the previous version from the apt repository when it is still offered there (falling back to the snapshot if that fails); otherwise it restores the snapshot and puts the package on hold, and says so: the next `update_homebridge` unholds it. A failed package install rolls back the same way. This is the path to verify most carefully on the target host.

Homebridge and Node.js health also requires Homebridge to report the target versions after the change; only the child bridges that were running before the change are watched.

**Execution and rollback:**

1. Record the current versions and take a backup (an instance backup for Homebridge and Node.js changes).
2. Perform the change as a job.
3. Restart what is needed (the child bridge for a plugin that runs in one, otherwise Homebridge).
4. Watch health for a settling period (2 minutes by default): Homebridge must reach `up`, affected child bridges must not crash-loop, and the plugin must not log errors at startup above its previous rate.
5. If health fails and rollback was requested (`autoRollback`, default true), restore the previous version (a new install is uninstalled), restart, and mark the job `rolled_back` with the reason. Plugin changes do not change the config, so there is none to put back. Without `autoRollback` the job fails and its error says how to roll back. An alert is sent either way (from phase 10).

For plugins, step 1 records the versions in the job; the config is not touched, so no config backup is taken. `restore_backup` takes a new instance backup first instead.

## Config validation

Every config write (`update_config`, `patch_config`, `restore_config`, child-bridge and plugin setup tools) is validated before it is written, and `validate_config` runs the same checks on demand.

- **Structure:** valid JSON object; `bridge` present with `name`, `username`, `port`, `pin`; `platforms` and `accessories` are arrays of objects with `platform` or `accessory` set.
- **Plugin schemas:** each platform and accessory block is checked against its plugin's own config schema (`config.schema.json`), including required fields, types, enums, ranges and patterns.
- **Uniqueness:** no two bridges (main or child) share a `username` (MAC-style id) or a `port`; usernames have the right format; ports are in range and not used by the Homebridge UI or this server.
- **References:** each block names a plugin that is installed; child-bridge settings (`_bridge`) are complete.

Problems are `error` (the write is refused) or `warning` (the write proceeds and the warnings are returned). A write is refused only for errors it adds: errors of a rule the current config already has as often are reported but do not block it, so a config with an old problem can still be edited. Plugins without a schema are checked for structure only, and the result says so. Schemas are checked with the subset of JSON Schema Homebridge plugins use (type, properties, required in both the array and the per-property `required: true` form, enum, oneOf and anyOf, ranges, lengths, pattern, a few formats, items, additionalProperties).

## Change history and undo

Every change made through this server is recorded, newest first: config writes, scene changes, plugin installs, updates and uninstalls, Homebridge and Node.js changes, cached-accessory removals, restarts, backups restored, notification setup changes.

- Each entry: id, time, tool, token name, a one-line summary, the redacted diff (config) or the before and after versions (software), the job id if any, and whether it can be undone.
- `undo_last_change` (or `undo_change` with an id) reverses a change by applying its recorded inverse: the previous config, the previous plugin version, the previous Node.js version. Undo is itself a change, so it can be undone.
- Undo refuses when config.json no longer matches what the change left: it lists the later changes that still stand (undos of later changes do not count, since what they undid is marked undone), or says the file was changed outside homebridge-mcp. The user can undo those first or pass `force: true`.
- The before and after config.json of each config change are kept beside its record (mode 0600: they hold secrets) and never leave the server. The history index is kept per process, so run one server per data directory.
- Restarts are recorded for the timeline but cannot be undone. Device control (`set_accessory`, `run_scene`) is in the audit log, not the change history. Scene saves and deletions are recorded and can be undone.
- Changes made outside this server (in the Homebridge UI, by hand) are not in the history, but the recorder notices config file changes and adds an entry "changed outside homebridge-mcp" with the diff, so the timeline stays complete.

## Log insights

Computed on demand from the Homebridge log and, for comparisons, from daily summaries the recorder keeps.

- Lines come from the recorder's own copy of warnings and errors (the log on disk is trimmed at about 1 MB) and, for the newest lines, from the log itself.
- Error and warning lines are reduced to a **signature**: plugin prefix plus message with numbers, ids, addresses and quoted values replaced by placeholders, so repeats of the same problem group together.
- Each group reports: signature, plugin, level, count, first and last seen, and one example line (masked, untrusted).
- Comparison with earlier periods marks groups as `new`, `rising`, `steady` or `gone`.

## Unresponsive devices

An accessory is reported as possibly unresponsive when one or more of these hold, with the evidence for each:

- Homebridge reports it as not responding (a characteristic read returns an error or no value).
- Its plugin logged errors naming it in the period.
- A characteristic that normally changes (a sensor reading, according to its own history) has not changed for much longer than usual.

Results are grouped by plugin, since a broken plugin usually takes all its accessories with it.

## Stale cached accessories

A cached accessory is stale when its plugin is no longer installed, its platform is no longer in the config, or it has been absent from the live accessories for longer than a given age. Removal goes through the same cached-accessory removal as `remove_cached_accessory`, as one batch with `dryRun` and confirmation, recorded in the change history.

## Host health

On demand, from the Homebridge UI and the recorder's samples:

- Free disk space on the Homebridge storage path, with the trend over the history period.
- Memory available and its trend; Homebridge and child-bridge process memory where the Homebridge UI reports it.
- Homebridge log file size and growth.
- mDNS advertiser in use (`bonjour-hap`, `ciao`, `avahi`, `resolved`), and known problems with it on this platform.
- CPU temperature where available.

Each item has a status (`ok`, `warn`, `critical`, or `unknown` without data). The thresholds are fixed for now:

| Item | warn | critical |
|---|---|---|
| Free disk | below 15% or 2 GiB, or full within 14 days at the current rate | below 10% or 1 GiB |
| Memory available | below 15% | below 5% |
| `homebridge.log` | over 10 MiB | over 100 MiB |
| mDNS advertiser | `bonjour-hap`, or an unknown name | `avahi` or `resolved` on a host that is not Linux |
| CPU temperature | 70 °C | 80 °C |

## Security audit

On demand. Each finding has a severity, the evidence and the fix:

- Homebridge UI reachable on all interfaces without TLS (it binds to all interfaces unless `host` is set in its settings).
- The Homebridge UI's web terminal enabled. It opens a shell on the host as the Homebridge user, and is on by default for apt and hb-service installs.
- Homebridge UI authentication turned off (`auth: "none"`).
- Insecure mode, reported as information: hb-service enables it by default and accessory control depends on it, but it lets anything on the network that knows the bridge pin control accessories.
- This server bound to a non-loopback address without TLS.
- Installed plugins with known vulnerabilities (npm advisories), with the fixed version.
- Plugins not published for more than 2 years, deprecated on npm, or marked unmaintained by Homebridge.
- Plugins not on the Homebridge verified list.
- Config secrets stored in plain text where the plugin supports an alternative (reported as information).
- Tokens file or data directory readable by other users.

## Plugin trust signals

For a plugin name, from the npm registry and Homebridge's verified-plugin list (which the Homebridge UI reports as `verifiedPlugin`, `verifiedPlusPlugin` and `isUnmaintained`): verified or not, unmaintained or not, latest version and its publish date, release frequency, weekly downloads, deprecation notice, repository and its open issue count when the repository is on GitHub, licence, known vulnerabilities, and whether it builds native code. `search_plugins` and the install preflight include a summary.

## Watchdog and notifications

The watchdog evaluates alert rules against the recorder's events and samples. Notifications go to channels the admin configures.

The watchdog runs with the recorder (HTTP mode, or `-recorder`), reading the recorder's history every 30 seconds (the job runner for failed upgrades), so it sees exactly what the history tools see.

**Channels:** `ntfy` (topic URL, optional token), `pushover` (app token, user key), `telegram` (bot token, chat id), `webhook` (https URL, or http to this machine; JSON body; optional secret header), `email` (SMTP server, STARTTLS or TLS required, certificate verified). Channel secrets are stored in `notifications.json` (readable by the server user only), are always redacted in tool output, and are removed from send errors. Redirects are not followed. Webhook and ntfy URLs are not treated as secrets: use the token or secret header for authentication rather than a secret in the URL.

**Rules (each can be enabled, disabled and tuned):**

| Rule | Default |
|---|---|
| Homebridge down | down for 2 minutes |
| Child bridge crash loop | 3 crashes in 10 minutes |
| Upgrade failed or rolled back | always |
| Accessory unresponsive | 30 minutes |
| Low disk space on the storage path | below 10% or 1 GB |
| High memory use | above 90% for 10 minutes |
| New error signature | off by default |

Each alert is sent once when it starts and once when it clears, with a cooldown per rule and subject (default 1 hour) and optional quiet hours. Details:

- A start counts as sent when at least one channel accepted it; a clear is sent only for a start that was. Every attempt is kept on the alert (`notified`).
- A start within the cooldown of the last one sent for the same rule and subject is not sent (`held: "cooldown"`).
- During quiet hours starts and clears are held (`held: "quiet hours"`) and sent when they end; a start whose alert cleared meanwhile is dropped, except one-offs (failed upgrades, new errors), which are always sent.
- Failed upgrades and new error signatures are one-offs: they start and clear at once. At most 10 new-error alerts per evaluation; the rest are counted on the last.
- Disabling a rule clears its alerts without notifying. Events from before the watchdog first ran (old jobs, error lines) never alert.

`send_test_notification` sends a test message to one channel or all.

## Live resources

MCP clients that subscribe to resources are notified when they change, instead of polling:

- `homebridge://status`: when Homebridge or a child bridge changes status.
- `homebridge://accessories` and `homebridge://accessory/{uniqueId}`: when a characteristic value changes.
- `homebridge://logs/recent`: when new log lines arrive, at most every 5 seconds.
- `homebridge://alerts`: when an alert starts or clears.

Updates come from the recorder, so they work only while it runs.

## Prometheus metrics

Optional (`-metrics`): `GET /metrics` on the HTTP listener, in Prometheus text format (0.0.4), for Grafana dashboards. Each scrape asks the Homebridge UI (10-second limit) and reads the recorder; nothing is cached.

| Metric | Type | Labels |
|---|---|---|
| `homebridge_up` | gauge | |
| `homebridge_child_bridge_up` | gauge | `username`, `name`, `plugin` |
| `homebridge_characteristic` | gauge | `unique_id`, `accessory`, `service`, `characteristic`, `room`; every numeric or boolean value (booleans 0 or 1) |
| `homebridge_host_cpu_load_percent`, `homebridge_host_memory_available_bytes`, `homebridge_host_memory_total_bytes`, `homebridge_host_disk_free_bytes`, `homebridge_host_disk_total_bytes`, `homebridge_log_size_bytes`, `homebridge_host_cpu_temperature_celsius` | gauge | the recorder's newest sample in the last 15 minutes; absent without the recorder |
| `homebridge_mcp_tool_calls_total` | counter | `tool`, `outcome` (`ok`, `error`, `failed`) |
| `homebridge_mcp_jobs` | gauge | `kind`, `status`: jobs the runner keeps |
| `homebridge_mcp_alerts_active` | gauge | `rule` |
| `homebridge_mcp_scrape_ok` | gauge | 0 when a Homebridge UI call of the scrape failed |
| `homebridge_child_bridge_restarts`, `homebridge_child_bridge_crashes` | gauge | `username`, `name`, `plugin`: restarts and crashes ([Child-bridge health](#child-bridge-health)) within the recorder's history, so they fall as old events age out; absent without the recorder |
| `homebridge_child_bridge_crash_loop` | gauge | `username`, `name`, `plugin`: 1 while in a crash loop |
| `homebridge_child_bridge_uptime_seconds` | gauge | `username`, `name`, `plugin`: since the last restart, or since the recorder first saw it up; absent when not up |
| `homebridge_mcp_recorder_polls_total` | counter | `feed` (`accessories`, `status`, `child-bridges`, `log`), `outcome` (`ok`, `error`): REST polls while a live feed is down |
| `homebridge_mcp_recorder_poll_seconds_total` | counter | `feed`: time spent in those polls |

The child bridge metrics are read from the recorder's history at most once a minute, however often Prometheus scrapes.

`/metrics` needs a token of any scope, behind the same bad-token throttling and origin check as `/mcp`, or none when `-metrics-public` is set, which needs a loopback `-host`. Metric labels carry accessory, room and plugin names.
