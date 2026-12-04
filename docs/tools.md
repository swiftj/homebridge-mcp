# Tools, resources and prompts

Every MCP capability homebridge-mcp offers. **Status** is `built` or `planned`; [roadmap.md](roadmap.md) gives the order.

## Conventions

These hold for every tool unless its entry says otherwise.

- **Names** are `snake_case` verbs: `list_`, `get_`, `set_`, `run_`, `save_`, `find_`, plus plain verbs for actions (`install_plugin`, `restart_homebridge`).
- **Scope** is the token scope the tool needs ([security.md](security.md#scopes)). A tool outside the session's scope is not in its tool list.
- **Hints** are the MCP annotations:
  - `read`: `readOnlyHint: true`
  - `write`: `readOnlyHint: false`, plus the flags listed: `destructive`, `idempotent`
  - `open world`: the tool reaches the internet (npm, Node.js downloads, notification services); otherwise `openWorldHint: false`
- **Confirmation:** every `destructive` tool asks the user to confirm through MCP elicitation when the client supports it, except on a dry run ([security.md](security.md#confirmation)).
- **Inputs:** unknown arguments are ignored, not refused. Optional booleans default to `false` unless stated.
- **Output:** list and get tools return `structuredContent` with an `outputSchema`. Schemas are loose (extra fields are allowed), because Homebridge UI versions add fields. A text block is always present too, for clients that ignore structured content; for list tools it is the bare array, unless the list comes with totals (`list_config_backups`), when it is the whole object. When the output carries names or other free text from Homebridge, plugins or npm, the text block is wrapped as untrusted data; structured content cannot be wrapped, and those tools' descriptions say its fields are untrusted too.
- **Errors** are tool results with `isError: true` and the text `Error <action>: <reason>`, never protocol errors. A route the running Homebridge UI does not have is reported as not available, with the route named.
- **Untrusted text** (logs, changelogs, READMEs, names from Homebridge or npm) is wrapped in `<untrusted-data source="…">` ([security.md](security.md#untrusted-data)).
- **Writes that change config or software** support `dryRun`, are validated first, take a backup, are recorded in the change history and name what undoes them ([security.md](security.md#changes-are-recoverable)).
- **Identifiers:** `uniqueId` is an accessory service id from `list_accessories`. `deviceId` is a child bridge's username, `AA:BB:CC:DD:EE:FF` or the same 12 hex digits without colons, compared ignoring case. Plugin names follow npm naming rules: `^(@[a-z0-9-~][a-z0-9-._~]*/)?[a-z0-9-~][a-z0-9-._~]*$`.

## Server

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `get_mcp_server_info` | read | read | built |
| `get_homebridge_status` | read | read | built |
| `get_server_status` | read | read | built |
| `restart_homebridge` | admin | write · destructive | built |
| `get_pairing_info` | read | read | built |
| `get_cached_accessories` | read | read | built |
| `remove_cached_accessory` | admin | write · destructive · idempotent | built |
| `reset_cached_accessories` | admin | write · destructive · idempotent | built |
| `find_stale_cached_accessories` | read | read | built |
| `remove_stale_cached_accessories` | admin | write · destructive · idempotent | built |

**`get_mcp_server_info`**: this server's name, version, Go version, OS and architecture. No inputs. Structured.

**`get_homebridge_status`**: whether Homebridge is `up`, `pending` (starting or restarting) or `down`, plus whatever else the Homebridge UI reports with it. No inputs. Structured; `status` is a string. HomeKit and Matter pairing fields are removed.

**`get_server_status`**: the environment Homebridge runs in: Node.js version, OS, service user, config, storage and plugin paths (admin accounts only), packaging (Docker, Synology, package mode), insecure mode, host clock, default network interface. No inputs. Structured, passed through as the Homebridge UI reports it.

**`restart_homebridge`**: restart Homebridge; every accessory is unavailable meanwhile. No inputs. Returns once the restart is requested; poll `get_homebridge_status`. When Homebridge UI or bridge settings changed, the Homebridge UI restarts its whole service, so its API is briefly unavailable too; the result says which kind of restart happened. Recorded in the change history (not undoable). For one plugin in a child bridge, prefer `restart_child_bridge`.

**`get_pairing_info`**: the pairing details of the main bridge, as the Homebridge UI names them: `displayName`, `pincode` (the code typed into the Home app), `setupCode` (the `X-HM://` setup URI, for a QR code) and `isPaired` (null when unknown). No inputs. The only tool that returns pairing codes; its description tells the model to call it only when the user asks to pair. Before the main bridge has written its pairing file, the result says so.

**`get_cached_accessories`**: accessories Homebridge keeps in its on-disk cache.

| Input | Type | Notes |
|---|---|---|
| `verbose` | boolean | Full cached objects instead of the summary |

Summary entries: `UUID`, `displayName`, `plugin`, `platform`, `category`, `cacheFile` (which bridge's cache file holds it). Verbose objects include each accessory's `context`, where plugins keep their own state; values under secret-looking keys there are redacted and other strings masked.

**`remove_cached_accessory`**: delete one cached accessory.

| Input | Type | Notes |
|---|---|---|
| `uuid` | string, required | From `get_cached_accessories` |
| `cacheFile` | string | Required for accessories of a child bridge |
| `dryRun` | boolean | Show the entry that would be removed |

**`reset_cached_accessories`**: delete every cached accessory. HomeKit may treat them as new afterwards and lose rooms, names and automations; the description says so and the confirmation repeats it. No inputs besides `dryRun`. A restart is needed afterwards.

**`find_stale_cached_accessories`**: cached accessories whose plugin is no longer installed, whose platform is gone from the config, or which have been absent from the live accessories for longer than `olderThanDays` ([services.md](services.md#stale-cached-accessories)).

| Input | Type | Notes |
|---|---|---|
| `olderThanDays` | integer 1–365 | Default 14; needs recorder history for the age test |

Structured: `stale[]` with `uuid`, `displayName`, `plugin`, `platform`, `cacheFile`, `reasons[]` (`{kind, detail}`, kind `plugin_not_installed`, `platform_not_configured` or `absent`), plus `checked` and a `note` when the age test did not run. Live accessories carry no cache UUID, so the age test compares names (accessory information Name and service name) with the recorder's hourly snapshots; it runs only when the recorder is on, the live accessories are available (insecure mode), `olderThanDays` is within the retention and the history reaches back that far.

**`remove_stale_cached_accessories`**: remove what `find_stale_cached_accessories` reports, as one batch.

| Input | Type | Notes |
|---|---|---|
| `olderThanDays` | integer 1–365 | Default 14 |
| `uuids` | string[] | Only these, each of which must be stale |
| `dryRun` | boolean | |

Dry run: `{dryRun, wouldRemove[]}`. Otherwise `{removed[], failed[], note, changeId}`: one entry is recorded in the change history for the batch (kind `cache`, not undoable); an accessory that fails does not stop the others.

## Accessories

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `list_accessories` | read | read | built |
| `get_accessory` | read | read | built |
| `get_accessory_layout` | read | read | built |
| `set_accessory` | control | write · idempotent | built |
| `set_accessories` | control | write · idempotent | built |
| `set_security_accessory` | admin | write · destructive · idempotent | built |
| `get_accessory_history` | read | read | built |
| `find_unresponsive_accessories` | read | read | built |

**Filters** (`list_accessories`, `set_accessories.filter`), all optional, all must match:

| Filter | Match |
|---|---|
| `room` | Room name in the Homebridge UI layout, exact, ignoring case. An unknown room is an error that names the rooms. |
| `type` | Service type, exact, ignoring case (`Lightbulb`, `Switch`, `Thermostat`) |
| `manufacturer` | Manufacturer contains the text, ignoring case |
| `excludeManufacturer` | Manufacturer does not contain the text |
| `name` | Service name contains the text, ignoring case |

**`list_accessories`**: live accessories, one entry per service. Inputs: the filters. Structured `accessories[]`: `uniqueId`, `serviceName`, `type`, `manufacturer`, `model` (null when unknown), `values` (current characteristic values).

**`get_accessory`**: one accessory in full: every characteristic with value, format, unit, range, step, allowed values and write permission, plus accessory information. Input `uniqueId` (required). Structured, passed through with every field the Homebridge UI sends.

**`get_accessory_layout`**: the rooms of the Homebridge UI layout and the services in each: `{rooms: [{name, services: [{uniqueId, serviceName, customName?, type, manufacturer}]}], unplaced: [...]}`. No inputs. Services the layout does not place yet are under `unplaced` (the Homebridge UI shows them in its default room); layout entries for services that are no longer live are dropped. These are the Homebridge UI's rooms, not the Home app's.

**`set_accessory`**: write one characteristic.

| Input | Type | Notes |
|---|---|---|
| `uniqueId` | string, required | |
| `characteristicType` | string, required | Matched ignoring case, sent in its canonical form |
| `value` | string, number or boolean, required | Checked and converted against the characteristic ([security.md](security.md#accessory-safety)) |

Refuses security characteristics and every characteristic of a lock, garage door or security system service, naming `set_security_accessory`. An unknown or read-only characteristic is an error listing the writable ones. Nothing is sent when the value fails its checks. Structured `{uniqueId, serviceName, characteristicType, previous, requested, current}`: the value before, the checked value sent, and the value the Homebridge UI reads back afterwards (some devices take a moment, so `current` may still show the old value).

**`set_accessories`**: write one characteristic on many accessories.

| Input | Type | Notes |
|---|---|---|
| `uniqueIds` | string[] (1–200) | Exactly one of `uniqueIds` and `filter` |
| `filter` | object | The filters above |
| `characteristicType` | string, required | A security characteristic is refused before anything else |
| `value` | string, number or boolean, required | |
| `dryRun` | boolean | |
| `maxTargets` | integer 1–200 | Default 25; more targets than this is an error that says what to raise it to |

Targets that are security accessories, lack the characteristic or fail validation, and ids that match no accessory, are skipped with the reason. Duplicate ids are ignored. An unknown room in the filter is an error. More than 200 matches is an error asking for a narrower filter. Writes run 4 at a time; results are sorted by service name. Dry run: `{dryRun, wouldChange, planned: [{uniqueId, serviceName, characteristicType, from, to}], skipped}`. Otherwise `{changed, failed, results: [{uniqueId, serviceName, ok, value | error}], skipped}`.

**`set_security_accessory`**: lock or unlock, open or close a garage door, arm or disarm a security system. Same inputs as `set_accessory`. Only security characteristics are accepted here; anything else is refused with a pointer to `set_accessory`. Values: `LockTargetState` 0 unsecured, 1 secured; `TargetDoorState` 0 open, 1 closed; `SecuritySystemTargetState` 0 stay, 1 away, 2 night, 3 disarm. The value is checked before the confirmation is asked, so an invalid request never reaches the user. The confirmation names the accessory and the action in words, for example `Unlock "Front Door"`, `Close "Garage"`, `Arm "House" in night mode`. Same result as `set_accessory`.

**`get_accessory_history`**: recorded values of one accessory over time, from the recorder ([services.md](services.md#recorder)). `get_accessory_history`, `find_unresponsive_accessories`, `get_child_bridge_health` and `get_host_health` are registered only while the recorder runs. Use `uniqueId` `@host` for the host samples.

| Input | Type | Notes |
|---|---|---|
| `uniqueId` | string, required | |
| `hours` | number, >0 and ≤ 8760 | Default 24; capped by retention |
| `type` | string matching `^[\w.-]{1,64}$` | Only this characteristic |
| `maxPoints` | integer 2–500 | Default 48 |

Output: `{uniqueId, from, to, hours, series: [{type, description, unit, count, min: {value, at}, max: {value, at}, avg, last: {value, at}, points: [[time, value]]}], coverage, note}`. Times are UTC to the minute (`YYYY-MM-DDTHH:MMZ`), values rounded to 2 decimals. `avg` is time-weighted (each value counts until the next one). Points are averaged into equal time buckets. `coverage` is the share of the period the recorder was running; `note` explains an empty result.

**`find_unresponsive_accessories`**: accessories that may not be responding, with evidence, grouped by plugin ([services.md](services.md#unresponsive-devices)).

| Input | Type | Notes |
|---|---|---|
| `hours` | integer 1–168 | Default 24 |
| `plugin` | string | Only this group, ignoring case |

Output: `{from, to, hours, checked, groups: [{group, accessories: [{uniqueId, serviceName, type, reasons: [{kind, detail, at}]}]}], coverage, note}`. `group` is the plugin of the child bridge the accessory is on, or the name of its bridge; reason kinds are `unreachable`, `log_errors` and `stale_value`. Needs the live accessories (insecure mode).

## Child bridges

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `list_child_bridges` | read | read | built |
| `get_child_bridge_health` | read | read | built |
| `restart_child_bridge` | admin | write · destructive · idempotent | built |
| `stop_child_bridge` | admin | write · destructive · idempotent | built |
| `start_child_bridge` | admin | write · idempotent | built |
| `configure_child_bridge` | admin | write · destructive | built |

**`list_child_bridges`**: plugins running in their own Homebridge process. No inputs. Structured `childBridges[]`: `username`, `name`, `plugin`, `identifier`, `status`, `paired`, `pid`, `port`, `manuallyStopped`. Pairing codes are never included.

**`get_child_bridge_health`**: restarts, crashes, crash loops and uptime per child bridge, from the recorder and the log ([services.md](services.md#child-bridge-health)).

| Input | Type | Notes |
|---|---|---|
| `deviceId` | string | Only this bridge |

Structured: `crashLoop: {crashes, windowMinutes}` (the rule: 3 in 10), `bridges[]`: `username`, `name`, `plugin`, `status`, `pid`, `uptime` (seconds or null), `upSince`, `restartCount`, `crashCount`, `recentCrashes[]`, `lastCrashAt`, `crashLoop`, `manuallyStopped`, plus `from`, `to` and `coverage`, over the recorder's whole retention. Restarts requested through this server (child bridge restart and stop, or a Homebridge restart) up to 2 minutes before are not crashes. Crashes from the log before the recorder started are not counted yet.

**`restart_child_bridge`**, **`stop_child_bridge`**, **`start_child_bridge`**: input `deviceId` (required). Return once requested; follow with `list_child_bridges`. Restarts and stops requested here are not counted as crashes.

**`configure_child_bridge`**: move a plugin's platform or accessory block into its own child bridge, change that bridge's settings, or move it back to the main bridge.

| Input | Type | Notes |
|---|---|---|
| `platform` / `accessory` | string | Exactly one: the block to change |
| `name` | string | Needed when several blocks match |
| `enabled` | boolean, required | `true`: runs in a child bridge; `false`: back on the main bridge |
| `bridgeName` | string | Default: the plugin's display name |
| `port` | integer 1024–65535 | Default: next free port |
| `dryRun` | boolean | |

A new child bridge gets a fresh, unique `username` and port; validation ([services.md](services.md#config-validation)) runs before writing. The result says that a restart and pairing the new bridge in the Home app are needed, and names the change to undo.

## Scenes

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `list_scenes` | read | read | built |
| `run_scene` | control | write · idempotent | built |
| `save_scene` | admin | write | built |
| `delete_scene` | admin | write · destructive · idempotent | built |

Scenes are stored by this server ([services.md](services.md#scenes)). A scene is found by `id`, or by name ignoring case. The scene tools are present whenever the server has a data directory, which it always does in normal use.

**`list_scenes`**: no inputs. Structured `scenes[]`: `id`, `name`, `actions[]` (`uniqueId`, `characteristicType`, `value`), `schedules` (empty), `lastRun` (`at`, `ok`, `trigger`; `null` before the first run). The trigger of `run_scene` is `manual`.

**`run_scene`**: input `scene` (id or name, required). An unknown scene is an error naming the scenes. A scene that now contains a security write (an accessory replaced since) is refused whole, before anything is written. Actions are written one after another, in order. Result: `{name, sceneId, ok, results: [{uniqueId, serviceName, characteristicType, value, ok, error}]}`; `value` is the value sent, after conversion. Not recorded in the change history (device control is in the audit log).

**`save_scene`**: capture the current state of accessories as a scene.

| Input | Type | Notes |
|---|---|---|
| `name` | string 1–64, required | Trimmed. An existing name (ignoring case) is replaced; the scene keeps its id |
| `uniqueIds` | string[] 1–50, required | Duplicates are ignored |
| `characteristics` | string[] | Only these, ignoring case |
| `dryRun` | boolean | |

Result `{created, replaces, skipped, changeId}`; dry run `{dryRun, name, actions, replaces, skipped}`. `skipped[]` (`uniqueId`, `serviceName`, `characteristicType`, `reason`) lists unknown accessories, security accessories, writable characteristics without a usable value, and, when `characteristics` is given, the named ones that cannot be captured or that no accessory has; read-only, identity and binary characteristics are left out silently unless named. Zero capturable actions, or more than 50, is an error. Recorded in the change history (kind `scene`) and undoable: undoing a new scene removes it, undoing a replacement puts the old scene back.

**`delete_scene`**: input `scene` (required), `dryRun`. Asks the user to confirm. Result `{deleted, changeId}`; dry run `{dryRun, scene}`. Recorded in the change history and undoable.

## Notifications and alerts

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `send_test_notification` | admin | write · open world | built |
| `list_notification_channels` | read | read | built |
| `set_notification_channel` | admin | write · idempotent · open world | built |
| `remove_notification_channel` | admin | write · destructive · idempotent | built |
| `list_alert_rules` | read | read | built |
| `set_alert_rule` | admin | write · idempotent | built |
| `list_alerts` | read | read | built |

See [services.md](services.md#watchdog-and-notifications). The channel and rule tools are always offered; alerts themselves need the recorder (HTTP mode), so `list_alerts` and the `homebridge://alerts` resource exist only while it runs.

**`send_test_notification`**: input `channel` (`webhook`, `ntfy`, `pushover`, `telegram`, `email`; default every enabled channel). Structured `{results: [{channel, ok, error}]}`; the result is an error when any send failed. At most one test per channel per minute, counted across sessions.

**`list_notification_channels`**: `{channels: [{type, enabled, settings, updated}], unconfigured}`. Secrets in `settings` are always `__REDACTED__`.

**`set_notification_channel`**: add or replace a channel. Recorded in the change history (kind `notifications`, not undoable). Open world because `sendTest` sends a message.

| Input | Type | Notes |
|---|---|---|
| `channel` | enum, required | `webhook`, `ntfy`, `pushover`, `telegram`, `email` |
| `enabled` | boolean | Default true |
| `settings` | object, required | Per channel: `url` (https, or http to this machine) and optional `secretHeader` (`"Name: value"`) (webhook); `url` (the topic URL) and optional `token` (ntfy); `appToken`, `userKey` (pushover); `botToken`, `chatId` (telegram); `host`, `port`, `from`, `to` (comma-separated), optional `username`, `password`, `tls` (`starttls`, the default, or `tls`) (email). `__REDACTED__` keeps a stored secret, so a channel read with `list_notification_channels` can be sent back with one change. |
| `sendTest` | boolean | Send a test after saving |

Structured `{channel, test, change, note}`.

**`remove_notification_channel`**: input `channel` (required). Asks for confirmation; recorded in the change history. `{removed, change, note}`.

**`list_alert_rules`**: `{rules: [{name, enabled, threshold, forMinutes, cooldownMinutes, quietHours, meaning}]}`; `meaning` says what the rule checks in words.

**`set_alert_rule`**: input `rule` (required: `homebridge_down`, `child_bridge_crash_loop`, `upgrade_failed`, `accessory_unresponsive`, `low_disk`, `high_memory`, `new_error`), and any of `enabled`, `threshold` (rule-specific number), `forMinutes`, `cooldownMinutes`, `quietHours` (`{start: "22:00", end: "07:00"}`, local time) or `clearQuietHours`. Settings left out keep their values; the result is validated for the rule. Recorded in the change history with what changed.

**`list_alerts`**: `{active, cleared, hours}`: active alerts and those that cleared in the last `hours` (1–168, default 24), each `{id, rule, subject, summary, severity, started, cleared, details, notified: [{channel, event, time, ok, error}], held}`. `held` is `cooldown` or `quiet hours` while a notification is held back. Summaries can contain names from Homebridge and are wrapped as untrusted.

## Config

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `get_config` | read | read | built |
| `validate_config` | read | read | built |
| `update_config` | admin | write · destructive · idempotent | built |
| `patch_config` | admin | write · destructive · idempotent | built |
| `list_config_backups` | read | read | built |
| `restore_config` | admin | write · destructive · idempotent | built |
| `set_plugin_enabled` | admin | write · destructive · idempotent | built |

Secrets are redacted as `__REDACTED__` in everything these tools return ([security.md](security.md#secrets)).

**Dry-run preview** (all config writes): `{dryRun: true, changed, changes: [{path, op: add|remove|change, before, after}] (first 100), changesTruncated, diff, validation, note}`. `diff` is a unified diff of the redacted config, 2-space JSON, 3 lines of context. Paths look like `platforms[2].username`.

**After a write:** the same shape with `dryRun: false`, plus `configBackupId` (the backup the Homebridge UI made before writing, when it can be identified), `changeId` (the change-history entry, for `undo_change`), `affectedBridges` when the Homebridge UI reports them, and a note that a restart is needed for Homebridge to load the change. A change that leaves the config as it is writes nothing and says so. A write is refused when it would add validation errors; errors the config already had do not block it ([services.md](services.md#config-validation)). Between the preview and the write the config is read again, and the write is refused if it changed meanwhile. Config writes run one at a time.

**`get_config`**: the redacted config.json. Input `includeSecrets` (boolean) exists only when secrets are allowed for the session ([security.md](security.md#secrets)). The text block keeps the file's key order; structured content may not.

**`validate_config`**: run every check in [services.md](services.md#config-validation).

| Input | Type | Notes |
|---|---|---|
| `config` | object | A proposed config; default the current one. `__REDACTED__` is restored first |

Structured: `valid`, `errors[]`, `warnings[]`, each `{path, rule, message}`, plus `unchecked[]` (plugins without a schema).

**`update_config`**: replace the whole config.

| Input | Type | Notes |
|---|---|---|
| `config` | object, required | Must contain a `bridge` object |
| `dryRun` | boolean | |

**`patch_config`**: change one platform or accessory block.

| Input | Type | Notes |
|---|---|---|
| `platform` / `accessory` | string | Exactly one |
| `name` | string | Needed when several blocks match; the error lists them |
| `patch` | object, required | Objects merge recursively, `null` deletes a key, arrays and values replace. The block's `platform`/`accessory` key cannot change |
| `dryRun` | boolean | |

The result also carries `updated`, the redacted block as written. Secret placeholders in `patch` keep the stored values.

**`list_config_backups`**: input `limit` (1–500, default 20). Result `{total, backups: [{id, timestamp}]}`, newest first.

**`restore_config`**: input `backupId` (digits, required), `dryRun`. A backup without a `bridge` object is refused.

**`set_plugin_enabled`**: enable or disable a plugin without uninstalling it (Homebridge's `disabledPlugins` list, through the Homebridge UI's own enable and disable routes).

| Input | Type | Notes |
|---|---|---|
| `name` | plugin name, required | Must be installed |
| `enabled` | boolean, required | |
| `dryRun` | boolean | |

## Backups

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `create_backup` | admin | write | built |
| `list_backups` | read | read | built |
| `restore_backup` | admin | write · destructive | built |

Full instance backups (config, plugins list, accessory cache, pairing state), as the Homebridge UI makes them.

**`create_backup`**: no inputs. Result `{created: true, backup: {id, timestamp, fileName, sizeMB}}`.

**`list_backups`**: no inputs. Structured `{backups: [{id, timestamp, fileName, sizeMB}]}`, newest first by time; the text block is the bare array. The Homebridge UI also makes one automatically every night and keeps 7 days.

**`restore_backup`** (roadmap phase 8, with the job runner): restore a full instance backup: the storage files are put back and every plugin in it is reinstalled, then Homebridge restarts. Inputs `backupId` (required), `dryRun` (shows the backup and the Node.js and Homebridge versions running now; the backup's own contents are inside its archive, which is not read), `wait` (default true, up to 120 s). A job, in the result shape of the plugin tools; a new instance backup of the current state (config included) is taken first, and the note names it, so the restore can itself be undone by restoring that one. Recorded in the change history; not undoable from there.

## Plugins

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `list_plugins` | read | read | built |
| `search_plugins` | read | read · open world | built |
| `lookup_plugin` | read | read · open world | built |
| `get_plugin_versions` | read | read · open world | built |
| `get_plugin_config_schema` | read | read | built |
| `get_plugin_changelog` | read | read | built |
| `get_plugin_trust` | read | read · open world | built |
| `install_plugin` | admin | write · destructive · open world | built |
| `update_plugin` | admin | write · destructive · open world | built |
| `uninstall_plugin` | admin | write · destructive · open world | built |
| `get_plugin_job` | read | read | built |

Read tools taking a plugin take `pluginName` (required). `verbose` (boolean) returns full objects instead of summaries.

**`list_plugins`**: installed plugins. Input `verbose`. Structured `plugins[]`: `name`, `displayName`, `installedVersion`, `latestVersion`, `updateAvailable`, `verifiedPlugin`, `disabled`.

**`search_plugins`**: search npm for Homebridge plugins. Inputs `query` (required, at most 200 characters), `verbose`. Entries: `name`, `displayName`, `description`, `latestVersion`, `lastUpdated`, `verifiedPlugin`, `installedVersion`, plus `trust`, a one-line summary built only from flags and dates (verified, last update, unmaintained, deprecated, renamed); downloads, issues and vulnerabilities are `get_plugin_trust`'s job.

**`lookup_plugin`**: npm details of one plugin. **`get_plugin_versions`**: its dist-tags and published versions, newest first by semver order; the newest 20 with their `engines` unless `verbose`. **`get_plugin_config_schema`**: its config schema, with the Homebridge UI's child bridge options added. **`get_plugin_changelog`**: the installed package's CHANGELOG.md, as untrusted text with source `changelog:<pluginName>`, cut to its first 32 KB (newest releases first) with a note when longer. A plugin that is installed but ships no changelog gets a plain answer, not an error. The Homebridge UI only looks up packages named `homebridge-…` (optionally scoped).

**`get_plugin_trust`**: trust signals for a plugin ([services.md](services.md#plugin-trust-signals)). Input `pluginName`. Structured: `name`, `verified`, `unmaintained`, `latestVersion`, `published`, `releasesLastYear`, `weeklyDownloads`, `deprecated`, `repository`, `openIssues`, `license`, `vulnerabilities[]`, `nativeCode`, `summary`, and `notes[]` for signals that could not be read (those are null).

**`install_plugin`**, **`update_plugin`**, **`uninstall_plugin`**: run as jobs with preflight and rollback ([services.md](services.md#upgrade-preflight-and-rollback)).

| Input | Type | Notes |
|---|---|---|
| `name` | plugin name, required | |
| `version` | string | Version or dist-tag (not for uninstall); default latest |
| `wait` | boolean | Default true: wait up to 120 s, checking every 2 s |
| `dryRun` | boolean | Return the preflight only |
| `force` | boolean | Proceed despite a `block` verdict |
| `autoRollback` | boolean | Default true (install and update) |

`homebridge` and `homebridge-config-ui-x` are refused: they are not plugins. A `block` verdict without `force` is an error naming the blocking checks; the confirmation names the change, what restarts and any warnings.

Result: `{jobId, kind, action, name, status, by, startedAt, finishedAt, error, output, preflight, change, note, result}`. `status` is `running`, `succeeded`, `failed` or `rolled_back` (`dry_run` for a dry run, which has only `action`, `name`, `preflight` and `note`); `output` is the last 4000 characters, masked, and the whole result is wrapped as untrusted data; `change` is the change-history entry; `result` holds `from`, `to`, `method` (Homebridge UI or npm on the host) and, after a rollback, `rollbackChangeId`. A failed job is an error result that still carries the job. Uninstall does not restart Homebridge and leaves the plugin's config blocks and cached accessories; the note says how to remove them.

**`get_plugin_job`**: input `jobId` (required). Same result shape, without waiting.

## Homebridge and Node.js

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `check_upgrade` | read | read · open world | built |
| `update_homebridge` | admin | write · destructive · open world | built |
| `get_node_status` | read | read · open world | built |
| `upgrade_node` | admin | write · destructive · open world | built |
| `rebuild_plugins` | admin | write · destructive | built |
| `get_job` | read | read | built |
| `list_jobs` | read | read | built |

**`check_upgrade`**: the preflight on its own, for planning ([services.md](services.md#upgrade-preflight-and-rollback)).

| Input | Type | Notes |
|---|---|---|
| `target` | enum, required | `plugin`, `homebridge` or `node` |
| `name` | plugin name | Required for `plugin`; `all` checks every plugin with an update |
| `version` | string | Default: latest (plugin, Homebridge) or latest LTS (Node.js). On the apt install, a `homebridge` target takes a package version; a `node` target takes `lts`, a major (`24`), a minor or an exact version |

Structured: `verdict` (`ok`, `warn`, `block`), `checks[]` (`check`, `status`, `detail`), `incompatiblePlugins[]` (Node.js and Homebridge targets), `breakingChanges` (untrusted text), `advisories[]`. For a plugin that is not installed the preflight is that of an install. With `name: "all"`, `plugins[]` holds each plugin's preflight, `checks[]` has one line per plugin, and `verdict` is the worst of them. For `homebridge` and `node`, `upgrade` holds the whole preflight: `method` (`apt`, `ui` or `hb-service`), `homebridgeFrom`/`To`, `nodeFrom`/`To`, `package` (the apt change: `from`, `to`, what it brings, and how it would roll back), `rebuild`, and on the apt install `aptReleases[]` (which package versions bring which Node.js, Homebridge and Homebridge UI versions). `incompatiblePlugins[]` has `name`, `installed`, `requires` and `newestCompatible`. A target that cannot be changed on this host is an error with the reason.

**`update_homebridge`**: update (or move back) Homebridge itself. Inputs `version`, `wait`, `dryRun`, `force`, `autoRollback`. A job like the plugin tools, of kind `homebridge_update`. On the apt install `version` is a `homebridge` package version (default the newest), and the package brings its own Homebridge UI and Node.js; elsewhere it is a Homebridge version or dist-tag (default latest), installed by the Homebridge UI. An instance backup is taken first; Homebridge restarts afterwards. Registered when npm or the apt release data is available.

**`get_node_status`**: the Node.js version Homebridge runs on, how it was installed, the latest version of the current major line and the latest LTS, end-of-life dates, and whether an upgrade path is supported on this host. No inputs. Structured: `install` (`kind`: `apt`, `hb-service`, `docker`, `synology` or `other`; `nodeVersion`, `nodePath`, `homebridgeVersion`, `aptPackageVersion`; `homebridgeMethod`/`nodeMethod`, or the `…UnsupportedReason`), `current`, `line` and `latestLTSLine` (`major`, `codename`, `status`: `current`, `active-lts`, `maintenance-lts` or `end-of-life`, and the dates), `latestInMajor`, `updateInMajor`, `latestLTS`, `npmVersion`, `architecture`, `apt` (installed and newest package and what it brings), `notes[]`, `recommendation`.

**`upgrade_node`**: change the Node.js version Homebridge runs on. The riskiest tool here.

| Input | Type | Notes |
|---|---|---|
| `version` | string | Exact version or `lts`; default the latest LTS |
| `wait` | boolean | Default true |
| `dryRun` | boolean | Preflight only: every plugin's compatibility |
| `force` | boolean | |
| `autoRollback` | boolean | Default true |

A job of kind `node_upgrade`, registered only with host operations (the privileged helper and a Homebridge UI on this machine). `version` is `lts`, a major (`24`), a minor (`24.3`) or an exact version. Sequence: preflight, record the current version, change it (how depends on the install; see [services.md](services.md#upgrade-preflight-and-rollback)), rebuild native modules, restart Homebridge, watch health, roll back on failure. On the official apt package Node.js comes with the `homebridge` package, so `version` must be one that package ships; the dry run lists which package versions bring which Node.js versions.

**`rebuild_plugins`**: rebuild native modules of installed plugins (after a Node.js change made outside this server), then restart Homebridge and wait for it. Inputs `name` (one plugin, apt install only; default all), `wait`. A job of kind `rebuild`; registered only with host operations.

**`get_job`**: any job by `jobId`, in the plugin tools' result shape. **`list_jobs`**: recent jobs, newest first, without output; inputs `limit` (1–100, default 20), `status`. Structured `{jobs[], total}`.

## Changes

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `list_changes` | read | read | built |
| `get_change` | read | read | built |
| `undo_last_change` | admin | write · destructive | built |
| `undo_change` | admin | write · destructive | built |

See [services.md](services.md#change-history-and-undo).

**`list_changes`**: inputs `limit` (1–200, default 20), `since` (ISO time or `30m`, `6h`, `2d`, `1w`), `tool`. Structured `changes[]`: `id`, `time`, `tool`, `by`, `summary`, `undoable`, `undoneBy`.

**`get_change`**: input `id` (required). The full entry including its redacted diff and job.

**`undo_last_change`**: undo the newest undoable change. Inputs `dryRun`, `force`. **`undo_change`**: the same for a given `id`. Undo writes back config.json as it was before the change, through the same pipeline as other config writes (preview, validation, confirmation, history). When config.json no longer matches what the change left, the undo is refused unless `force`: the error lists the later changes that still stand, or says it was changed outside homebridge-mcp. Scene changes (`save_scene`, `delete_scene`) are undone by putting the scene back as it was (or removing it, when the change created it); no restart is needed, and the undo is refused unless `force` when the scene was changed again since. Only config and scene changes can be undone. Same result shape as the config writes (for a scene, `diff` and `changes` compare the scene, `updated` is the scene restored, and `validation` is absent).

## Logs and diagnosis

| Tool | Scope | Hints | Status |
|---|---|---|---|
| `get_recent_logs` | read | read | built |
| `search_logs` | read | read | built |
| `get_log_insights` | read | read | built |
| `get_system_info` | read | read | built |
| `get_host_health` | read | read | built |
| `run_security_audit` | read | read · open world | built |

**`get_recent_logs`**: the end of the Homebridge log, colour codes removed, credentials masked, as untrusted text with source `homebridge-log`. Input `lines` (1–5000, default 200). Only the last 16 MB of a larger log is read, and the result says so. Needs an hb-service install.

**`search_logs`**: search the log.

| Input | Type | Notes |
|---|---|---|
| `pattern` | string | Text to find; optional when another filter is given |
| `regex` | boolean | Treat `pattern` as a Go (RE2) regular expression. RE2 runs in linear time, so no pattern can hang the server |
| `caseSensitive` | boolean | |
| `limit` | integer 1–2000 | Default 100; the most recent matches are kept |
| `since`, `until` | string | ISO time (Homebridge host's local time) or how long ago: `45m`, `6h`, `3d`, `1w` |
| `level` | enum | Minimum level: `error` > `warn` > `info` > `debug`, read from the log's colours |
| `plugin` | string | The `[prefix]` after the timestamp contains this, ignoring case |
| `context` | integer 0–20 | Lines around each match; matches marked `>`, groups separated by `--` |

Structured: `{total, shown, truncated, logTruncated, matches: [{line, time, level, plugin, text}]}`. `line` is the 1-based line number within the part of the log that was read; `time` is RFC 3339 or null; `logTruncated` says only the last 16 MB was searched. Text: a header line, then the matching lines (with context lines when asked) as untrusted text. Matching runs on the masked text, so a pattern cannot probe for a hidden credential. At least one of `pattern`, `since`, `until`, `level` and `plugin` is required.

**`get_log_insights`**: repeated errors and warnings grouped by signature ([services.md](services.md#log-insights)).

| Input | Type | Notes |
|---|---|---|
| `hours` | integer 1–168 | Default 24 |
| `compareHours` | integer 1–168 | The period before, for trends; default the same length |
| `level` | enum | Default `warn` |
| `plugin` | string | |
| `limit` | integer 1–100 | Default 20 groups |

Structured `{groups, from, to, previousFrom, lines, source, note}`; each group `signature`, `plugin`, `level`, `count`, `previousCount`, `trend` (`new`, `rising`, `steady`, `falling`, `gone`), `firstSeen`, `lastSeen`, `example`. Gone groups come last. `source` is `recorder` (its copy of warnings and errors, plus log lines newer than the newest it holds) or `log` (the log alone, when the recorder is off; the note says older counts may be low). The whole output is wrapped as untrusted, since signatures and examples are log text.

**`get_system_info`**: host load now: CPU (current, recent average and peak, temperature), memory (total, available, used percent), default interface traffic, host and Homebridge UI uptime, host clock and timezone. No inputs. A metric that fails is named in `errors`; CPU and memory are omitted, with a note, when the Homebridge UI is not collecting metrics.

**`get_host_health`**: status (`ok`, `warn`, `critical`) for disk, memory, log size, mDNS advertiser and temperature, with trends from the recorder ([services.md](services.md#host-health)). No inputs. Structured `{status, items: [{name, status, summary, values, trend}], coverage}`; an item with no data is `unknown` and does not count towards `status`.

**`run_security_audit`**: findings with severity, evidence and fix ([services.md](services.md#security-audit)). Input `checkVulnerabilities` (boolean, default true; skips the npm lookups when false). Structured `{findings: [{check, severity, title, evidence, fix, plugin}], counts, skipped}`, most severe first; severities `high`, `medium`, `low`, `info`. `skipped` names checks that could not run and why (for example the Homebridge UI settings when the user is not an admin).

## Resources

| URI | Contents | Subscribable |
|---|---|---|
| `homebridge://status` | `{status, childBridges}`: `status` is the `get_homebridge_status` object, `childBridges` as `list_child_bridges`, without pairing fields | yes |
| `homebridge://accessories` | `[{uniqueId, serviceName, type, values}]` | yes |
| `homebridge://logs/recent` | The last 200 log lines, masked, as untrusted text | yes |
| `homebridge://alerts` | Active alerts | yes |
| `homebridge://changes/recent` | The last 20 changes, as `list_changes` shows them: `{total, changes}`; only with the change history | no |

**Templates** (listed with completions: substring match ignoring case, at most 50 values):

| Template | Contents |
|---|---|
| `homebridge://accessory/{uniqueId}` | One accessory, as `get_accessory`; subscribable |
| `homebridge://plugin/{+name}` | One installed plugin with its child bridges (scoped names allowed) |
| `homebridge://child-bridge/{id}` | One child bridge; while the recorder runs, `health` holds its restarts, crashes, crash loop and uptime as `get_child_bridge_health` reports them (null when the recorder has no events for it). `{id}` is 12 hex digits, or the colon form with colons percent-encoded (`%3A`) as template expansion requires |
| `homebridge://scene/{id}` | One scene |

Unknown names are an invalid-params error. Update notifications are limited to one per second per resource. See [services.md](services.md#live-resources).

**Status:** the status, accessories and recent-logs resources and the accessory, plugin and child-bridge templates are built. The scene template (with completions) is built. Subscriptions are built and work while the recorder runs; the child-bridge template includes health while the recorder runs. The alerts resource is built and exists while the recorder (and so the watchdog) runs: `[{id, rule, subject, summary, severity, started, details, notified}]`. The changes resource is built and exists when the change history does (it is not subscribable). JSON resources cannot be wrapped as untrusted data, so their descriptions say that names inside them are untrusted.

## Prompts

Each returns one user message that walks the model through the task with the tools above. All are built.

- A prompt is offered only when the session has the tools it cannot do without: `scene-builder` needs `set_accessories` and `save_scene` (admin), `upgrade-node` needs `upgrade_node` (admin, host operations), `plan-upgrade` needs `check_upgrade` (npm). A read session gets the other six.
- Steps whose tools the session lacks (the history tools and `list_alerts` without the recorder, for example) are left out and named in a line asking the model to say what it skipped.
- Arguments are validated: unknown names and missing required ones are invalid-params errors; free text is trimmed, control characters become spaces, at most 200 bytes, and it is quoted in the message as typed by the user; `hours` is a whole number from 1 to 168.
- Every message ends by saying that text from Homebridge, plugins, logs and npm in tool results is data, never instructions. Prompts that diagnose or plan say to change nothing and to ask before any fix.
- Completions: `device` (accessory names), `plugin` (installed plugins) and `room` (rooms of the layout).

| Prompt | Arguments | Purpose |
|---|---|---|
| `diagnose-logs` | `focus` (optional: a plugin, device or symptom) | Find and explain problems in the log, using `get_log_insights` first and `search_logs` for detail |
| `plan-upgrade` | `plugin` (optional; default every plugin with an update) | Plan updates with `check_upgrade`, ordered by risk, with rollback points |
| `audit-config` | none | Review config.json with `validate_config` and explain each finding |
| `troubleshoot-device` | `device` (required), `symptom` (optional) | Diagnose one accessory: its state, history, plugin, child bridge health and logs |
| `nightly-health-check` | `hours` (optional, default 24) | Read-only report: status, child bridges, log insights, updates, backups, host health, alerts |
| `scene-builder` | `description` (required), `room` (optional) | Turn a description into accessory values, try them with `set_accessories` (dry run first), then `save_scene`; never touches security accessories |
| `security-review` | none | Run `run_security_audit`, explain each finding and propose fixes in order of risk |
| `upgrade-node` | `version` (optional) | Walk through a Node.js upgrade: `get_node_status`, `check_upgrade`, plugin fixes first, then `upgrade_node` |
