# Roadmap

Build order. Each phase ends with `make` passing (lint, tests, static builds for every release target) and is usable on its own. The order puts the safety machinery ahead of every tool that changes something.

## 1. Foundation (done)

- stdio and Streamable HTTP transports, single bearer token, origin check.
- Homebridge UI client: login, shared token renewal, bounded responses and log tail, credentials kept out of errors.
- Log helpers: colour stripping, credential masking, line parsing.
- Tool conventions: declared hints, explicit loose output schemas, error results, untrusted-data wrapping.
- Tools: `get_mcp_server_info`, `get_homebridge_status`, `get_server_status`, `get_system_info`, `list_accessories`, `get_accessory`, `get_recent_logs`.

## 2. Security core (done)

Everything [security.md](security.md) requires before any write tool exists.

- Tokens file with scopes, `token add | list | revoke` subcommands; scope-filtered tool registration per session.
- Bad-token throttling, session cap and session-to-token binding.
- Read-only mode.
- Confirmation through elicitation for destructive tools.
- Data directory with atomic writes; audit log with rotation.
- TLS options for the HTTP listener.
- Homebridge UI authentication as documented in [configuration.md](configuration.md#homebridge-ui-access): service tokens signed with the UI's key, or username and password. Service tokens come from the privileged helper's `mint-ui-token` (the only helper operation so far) or, for a server running as the Homebridge user, straight from the key file. The static `HOMEBRIDGE_TOKEN` option is gone, since the Homebridge UI issues no long-lived tokens.

## 3. Remaining read tools (done)

`search_logs`, `get_accessory_layout`, `get_pairing_info`, `get_cached_accessories`, `list_child_bridges`, `get_config`, `list_config_backups`, `list_backups`, `list_plugins`, `search_plugins`, `lookup_plugin`, `get_plugin_versions`, `get_plugin_config_schema`, `get_plugin_changelog`; the resources and resource templates without subscriptions.

## 4. Device control (done)

`set_accessory`, `set_accessories`, `set_security_accessory` with characteristic validation and the security-characteristic rules.

## 5. Config changes (done)

- Change history (records, timeline, undo machinery).
- Config redaction and secret restore; dry-run previews with diffs.
- Config validation, including plugin config schemas; `validate_config`.
- `update_config`, `patch_config`, `restore_config`, `set_plugin_enabled`, `configure_child_bridge`, `restart_homebridge`, child bridge restart, stop and start, cached accessory removal and reset, `create_backup`. (`restore_backup` moved to phase 8: it is a job.)
- `list_changes`, `get_change`, `undo_last_change`, `undo_change`.

## 6. Recorder (done)

- Minimal socket.io client (Engine.IO v4 over long-polling, standard library only), tested against a fake server; the job runner in phase 8 reuses it.
- The recorder and its day files, its own copy of log warnings and errors; live resource subscriptions.
- `get_accessory_history`, `get_child_bridge_health`, `find_unresponsive_accessories`, `get_host_health`, `find_stale_cached_accessories`, `remove_stale_cached_accessories`.

## 7. Scenes (done)

`list_scenes`, `run_scene`, `save_scene`, `delete_scene`, the scene resource.

## 8. Plugins (done)

- Job runner, job records, `get_job`, `list_jobs`, `get_plugin_job`.
- Plugin trust signals and `get_plugin_trust`.
- Preflight, health watch and automatic rollback; `check_upgrade` for plugins.
- `install_plugin`, `update_plugin`, `uninstall_plugin` through the Homebridge UI, with the host fallback.
- `restore_backup`, as a job: stage the backup, run the restore, follow it to the restart.

## 9. Homebridge and Node.js (built; real-host verification open)

- Privileged helper operations (`apt-install-homebridge`, `apt-snapshot`, `apt-restore`, `update-node`, `rebuild`, `service-restart`) and the sudoers rule; deployment files in `deploy/` (systemd unit, settings example, sudoers, launchd plist).
- `update_homebridge`, `get_node_status`, `upgrade_node`, `rebuild_plugins`; `check_upgrade` for Homebridge and Node.js.
- Still to do before release ([verification.md](verification.md) sections 1 to 8), on the target Ubuntu host with the apt package: confirm `dpkg-query` output and package version format, `apt-get install homebridge=<version>` up and down (with `--allow-downgrades`, and the package's own restart in postinst), a full snapshot and restore of `/opt/homebridge` (size, time, ownership, Node.js running afterwards), that a held package stays held, `npm rebuild` in `/var/lib/homebridge` with the new Node.js, the sudoers rule from inside the systemd unit (sudo works with the unit's protections), and that `/var/backups/homebridge-mcp` survives Ubuntu's cleanup. On an hb-service host: where `hb-service` lives and who owns it, `update-node` with the helper's `PATH` and `HOME`, and `rebuild --all`. On macOS: the launchd label and `launchctl kickstart`.

## 10. Watchdog and insight (built; checks against the real services open)

- Notification channels and alert rules; the watchdog; `send_test_notification` and the channel, rule and alert tools; the alerts resource.
- `get_log_insights`, `run_security_audit`.
- Prometheus `/metrics`.
- Still to do ([verification.md](verification.md) sections 9 to 11): send through each real service once (ntfy with its `Title` and `Tags` headers in RFC 2047 and a bearer token; Pushover's 1024-character limit and its error JSON; Telegram's 4096 limit, error `description` and a numeric `chat_id`; SMTP with STARTTLS and with implicit TLS on a real provider, PLAIN login and the "localhost" greeting, and how mail clients show the quoted-printable body), and read `GET /api/auth/settings` on the real Homebridge UI with the server's user. Planned metrics: child bridge uptime, restart and crash counters, recorder poll duration and errors.

## 11. Prompts (done)

All prompts in [tools.md](tools.md#prompts), each tested by checking that every tool it names exists and that its arguments are validated.
