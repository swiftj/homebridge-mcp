# Configuration and deployment

Settings come from flags; each flag also has an environment variable, and the flag wins when both are set. Secrets (passwords, tokens) are read from the environment or from files, never from flags, because flags are visible to every user in the process list.

**Status:** `built` settings work today; the rest arrive with the roadmap phase that needs them.

## Settings

### Server

| Flag | Environment | Default | Status | Meaning |
|---|---|---|---|---|
| `-http` | | off | built | Serve Streamable HTTP instead of stdio |
| `-host` | `HOMEBRIDGE_MCP_HOST` | `127.0.0.1` | built | Listen address with `-http` |
| `-port` | `HOMEBRIDGE_MCP_PORT` | `8582` | built | Listen port with `-http` |
| `-tls-cert`, `-tls-key` | `HOMEBRIDGE_MCP_TLS_CERT`, `HOMEBRIDGE_MCP_TLS_KEY` | none | built | Serve HTTPS |
| | `HOMEBRIDGE_MCP_TOKEN` | none | built | One HTTP token with `admin` scope, named `default` in the audit log |
| `-tokens-file` | `HOMEBRIDGE_MCP_TOKENS_FILE` | `<data-dir>/tokens.json` | built | Named, scoped tokens ([security.md](security.md#authentication)) |
| `-allowed-origins` | `HOMEBRIDGE_MCP_ALLOWED_ORIGINS` | none | built | Extra browser origins allowed, comma-separated |
| `-read-only` | `HOMEBRIDGE_MCP_READ_ONLY` | off | built | Cap every session at `read` |
| `-allow-secrets` | `HOMEBRIDGE_MCP_ALLOW_SECRETS` | off | built | Allow `includeSecrets` for admin sessions |
| `-elicitation` | `HOMEBRIDGE_MCP_ELICITATION` | on | built | Ask for confirmation of destructive tools |
| `-data-dir` | `HOMEBRIDGE_MCP_DATA_DIR` | `/var/lib/homebridge-mcp` (Linux), `~/Library/Application Support/homebridge-mcp` (macOS) | built | State ([services.md](services.md#data-directory)) |
| `-version` | | | built | Print the version and exit |

### Homebridge UI access

| Flag | Environment | Default | Status | Meaning |
|---|---|---|---|---|
| `-ui-url` | `HOMEBRIDGE_URL` | `http://127.0.0.1:8581` | built | The Homebridge UI |
| | `HOMEBRIDGE_USERNAME`, `HOMEBRIDGE_PASSWORD` | none | built | Log in as this Homebridge UI user |
| `-ui-password-file` | `HOMEBRIDGE_PASSWORD_FILE` | none | built | Read the password from a file instead |
| `-ui-auth` | `HOMEBRIDGE_UI_AUTH` | `password` | built | `password`, `helper` (service tokens through the privileged helper) or `secrets-file` |
| `-ui-secrets-file` | `HOMEBRIDGE_UI_SECRETS_FILE` | `/var/lib/homebridge/.uix-secrets` | built | The Homebridge UI's key, for `secrets-file`; when set, its directory is passed to the helper |
| `-ui-timeout` | `HOMEBRIDGE_UI_TIMEOUT` | `30s` | built | Per-request timeout |

There is no setting for a fixed Homebridge UI token: the Homebridge UI issues no long-lived tokens, so a fixed one would stop working within hours.

### Services

| Flag | Environment | Default | Status | Meaning |
|---|---|---|---|---|
| `-recorder` | `HOMEBRIDGE_MCP_RECORDER` | on with `-http`, off with stdio | built | Run the recorder; its history is in `<data-dir>/history` |
| `-record-interval` | `HOMEBRIDGE_MCP_RECORD_INTERVAL` | `60s` | built | Host samples, and polling while a live feed is down; 10s to 1h |
| `-history-days` | `HOMEBRIDGE_MCP_HISTORY_DAYS` | `7` | built | Recorder retention in days, 1 to 365 |
| `-metrics` | `HOMEBRIDGE_MCP_METRICS` | off | planned | Serve `/metrics` |
| `-metrics-public` | `HOMEBRIDGE_MCP_METRICS_PUBLIC` | off | planned | `/metrics` without a token (loopback listener only) |
| `-helper` | `HOMEBRIDGE_MCP_HELPER` | `sudo -n /usr/local/bin/homebridge-mcp helper` | built | How privileged operations are run (below) |

Notification channels and alert rules are set with tools ([tools.md](tools.md#notifications-and-alerts)) and stored in the data directory, not in flags.

## Homebridge UI access

The Homebridge UI has no API keys. There are two ways for this server to authenticate, and the choice decides what the server can do.

**Service tokens (recommended on the Homebridge host).** The Homebridge UI accepts short-lived tokens (at most 5 minutes) that a local program signs itself with the key in `<storage>/.uix-secrets`. No password is stored anywhere.

- The Homebridge UI keeps that file readable by its owner only and resets its permissions when it starts, so this server cannot be given read access to it. Instead the privileged helper reads the key as root, signs one token, and returns only the token (`mint-ui-token`, below). The key never enters the server's process.
- The server asks the helper for a new token shortly before the current one expires, and again if the Homebridge UI refuses one.
- Tokens are signed with `admin` set, since most tools need it. Whoever can run the helper can act as a Homebridge UI admin, which is why the helper is reachable only through the sudoers rule.
- When the server itself runs as the Homebridge service user (not recommended), it can read the key directly: `-ui-secrets-file <storage>/.uix-secrets`.

**Username and password.** Create a dedicated Homebridge UI user for the server; do not reuse a person's account. Tokens last 8 hours (`sessionTimeout` in the Homebridge UI settings); the server refreshes them and logs in again when a refresh chain reaches its 30-day limit.

- An **admin** user is needed for config, server, plugin, backup and log-download routes, which covers most tools.
- A **non-admin** user is enough for a deployment limited to `read` and `control` without logs: accessories, status, child bridges and metrics are open to any Homebridge UI user. Tools that need admin then report that the Homebridge UI refused them.
- The Homebridge UI locks out a username and address after 10 failed logins in 5 minutes; after a refused login the server makes no further login attempt for 5 minutes instead of adding to the count.
- The password comes from `HOMEBRIDGE_PASSWORD` or from `-ui-password-file`, which must not be readable by other users.

**Homebridge's insecure mode** must be on for accessory listing, control and live updates (hb-service turns it on by default). Without it those tools report the reason.

## Install layout

The server discovers the layout instead of assuming it: the Homebridge UI's server information gives the storage path, config path, plugin path, service user, Node.js version and packaging. Host operations check that what they will touch matches one of these known layouts, and refuse otherwise.

| | Official apt package (Ubuntu, Debian) | hb-service on Linux | hb-service on macOS |
|---|---|---|---|
| Service | systemd `homebridge.service`, user `homebridge` | systemd `homebridge.service`, user chosen at install | launchd `com.homebridge.server` |
| Storage | `/var/lib/homebridge` | `/var/lib/homebridge` | `~<user>/.homebridge` |
| Plugins | `/var/lib/homebridge/node_modules` | global npm prefix | global npm prefix |
| Node.js | bundled in `/opt/homebridge/bin`, replaced by apt upgrades | `/usr` or `/usr/local` | `/usr/local` or `/Library/Application Support/Homebridge/node-*` |
| `hb-service` | `/usr/local/bin/hb-service` (a wrapper; needs root) | from the global npm install | from the global npm install |
| Log | `/var/lib/homebridge/homebridge.log` | `<storage>/homebridge.log` | `<storage>/homebridge.log` |

Paths for the target host are confirmed against the host itself before the host operations ship ([roadmap.md](roadmap.md)).

## Deployment

The server runs as its own service, independent of Homebridge, so that restarting or upgrading Homebridge never stops it.

### Linux (systemd)

1. Create a system user: `useradd --system --home /var/lib/homebridge-mcp --create-home --shell /usr/sbin/nologin homebridge-mcp`.
2. Install the binary as root-owned and not writable by anyone else: `install -o root -g root -m 0755 homebridge-mcp /usr/local/bin/`.
3. Install the unit `/etc/systemd/system/homebridge-mcp.service`:

```ini
[Unit]
Description=homebridge-mcp
After=network-online.target
Wants=network-online.target

[Service]
User=homebridge-mcp
EnvironmentFile=/etc/default/homebridge-mcp
ExecStart=/usr/local/bin/homebridge-mcp -http
Restart=always
RestartSec=3
PrivateTmp=yes
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes

[Install]
WantedBy=multi-user.target
```

4. Put settings in `/etc/default/homebridge-mcp`, mode `0600`, owned by root (systemd reads it before dropping privileges).
5. Add a token, then start the service (HTTP mode refuses to start without one): `sudo -u homebridge-mcp homebridge-mcp token add laptop admin`, then `systemctl enable --now homebridge-mcp`. `token list` and `token revoke <name>` manage tokens; a running server picks up changes to the tokens file within a second.

The unit deliberately does not depend on `homebridge.service`, so it stays up while Homebridge restarts. It cannot use `NoNewPrivileges` or `ProtectSystem=strict`: both would also bind the privileged helper, which must write to the Homebridge install.

### macOS (launchd)

A LaunchDaemon `/Library/LaunchDaemons/com.homebridge-mcp.server.plist` running `/usr/local/bin/homebridge-mcp -http` as a dedicated user, `KeepAlive` true, with the same settings file and sudoers rule as on Linux.

### Clients

```bash
claude mcp add --transport http homebridge https://homebridge.local:8582/mcp --header "Authorization: Bearer <token>"
```

For stdio, a client starts `homebridge-mcp` itself with the Homebridge UI settings in its environment; the recorder and alerts are off in that mode.

## Privileged operations

The server never runs as root. Operations that need more go through one entry point, the helper subcommand of the server's own binary, which is the only thing its sudoers rule allows:

```text
# /etc/sudoers.d/homebridge-mcp (mode 0440)
homebridge-mcp ALL=(root) NOPASSWD: /usr/local/bin/homebridge-mcp helper *
```

The helper re-validates every argument (npm naming rules for plugin names, semver for versions, the discovered layout for paths) and runs a fixed command for each operation. It never invokes a shell and never passes text through unchecked.

| Helper operation | Runs | Used by |
|---|---|---|
| `mint-ui-token [<storage>]` | Reads the Homebridge UI's key and prints one admin service token valid for 5 minutes. `<storage>` defaults to `/var/lib/homebridge`; it must be a known layout (`/var/lib/homebridge` on Linux, `/Users/<user>/.homebridge` on macOS), and neither it nor the key file may be a symbolic link | Homebridge UI access (`-ui-auth helper`) (built) |
| `npm-install <name> <version>`, `npm-uninstall <name>` | npm as the Homebridge service user, in the Homebridge storage directory. Only the official apt layout on Linux (`/var/lib/homebridge`, `/opt/homebridge/bin/npm`, service user `homebridge`); names must start with `homebridge-` (optionally scoped), versions must be exact | Plugin jobs when the Homebridge UI is unreachable (built) |
| `apt-upgrade-homebridge <version>` | `apt-get install --only-upgrade homebridge=<version>` after an apt update | `update_homebridge`, `upgrade_node` (apt) |
| `apt-snapshot`, `apt-restore <snapshot>` | Archive and restore `/opt/homebridge`, hold or unhold the package | apt rollback |
| `update-node <version>` | `hb-service update-node <version>` | `upgrade_node` (non-apt) |
| `rebuild [<name>]` | `hb-service rebuild` (as the service user) | `rebuild_plugins`, Node.js changes |
| `service-restart` | `systemctl restart homebridge.service` (or the launchd equivalent) | Recovery when the Homebridge UI is down |

Because the binary path in the sudoers rule is root-owned and not writable by the server's user, a compromised server process cannot change what the helper does. Each helper run is written to the audit log with its exit status.
