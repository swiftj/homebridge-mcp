# Security

homebridge-mcp can unlock doors, open garages, rewrite Homebridge's configuration, install software and change the Node.js runtime. Everything in this document is a requirement, not a hardening option: a tool that cannot meet it does not ship.

## Threat model

| Threat | Main defence |
|---|---|
| Someone on the network calls the HTTP endpoint | Bearer tokens, scopes, bad-token throttling, loopback bind by default |
| A web page in the user's browser calls the endpoint | Cross-origin requests refused |
| A model is talked into acting by text it reads (log lines, changelogs, accessory names, plugin READMEs) | Untrusted-data wrapping, confirmation of destructive tools, security characteristics isolated |
| A model makes a well-meant but harmful change | Dry runs, validation before writes, backups before writes, undo, health checks with rollback |
| Secrets leak into the model's context or into logs | Config redaction, log masking, credentials scrubbed from errors, audit arguments redacted |
| A compromised or buggy server process | Runs unprivileged; privileged operations go through a fixed, narrow helper |

## Transports

- **stdio** (default). The client that starts the process is trusted with the configured scope; there is no token.
- **Streamable HTTP** at `/mcp`, default `127.0.0.1:8582`. No SSE transport. The server refuses to start in HTTP mode without at least one token.
- Binding to a non-loopback address is allowed but logs a warning unless TLS is configured (`-tls-cert`, `-tls-key`). Plain HTTP across a network sends tokens in clear text. `run_security_audit` reports it as a high finding.
- **Metrics** (`-metrics`): `GET /metrics` on the same listener, behind the same bad-token throttling and origin check, with a token of any scope. `-metrics-public` drops the token and is refused unless the listener is loopback, since metric labels carry accessory, room and plugin names.

## Authentication

- Every HTTP request carries `Authorization: Bearer <token>`.
- Tokens are compared in constant time over their SHA-256 hashes, so the comparison does not leak length.
- Two ways to configure tokens:
  - `HOMEBRIDGE_MCP_TOKEN`: one token with `admin` scope. Convenient for a single client.
  - A tokens file (`-tokens-file`, default `<data-dir>/tokens.json`): any number of named tokens, each with a scope. The file stores only SHA-256 hashes, never tokens. `homebridge-mcp token add <name> <scope>` prints a new random token once and stores its hash; `token list` and `token revoke <name>` manage the rest. The file must not be group- or world-readable; the server refuses to start if it is.
- The token's name (never the token) identifies the caller in the audit log and the change history.

## Scopes

Each scope includes the ones before it.

| Scope | Grants |
|---|---|
| `read` | Every read-only tool, resource and prompt |
| `control` | Everyday device control: `set_accessory`, `set_accessories`, `run_scene` |
| `admin` | Everything else: config, plugins, restarts, backups, Node.js, `set_security_accessory`, notification and schedule setup |

A tool the session's scope does not allow is not registered for that session, so it never appears in the tool list. The scope of every tool is in [tools.md](tools.md).

`set_security_accessory` is `admin`, not `control`: unlocking a door is not everyday device control.

## Read-only mode

`-read-only` (or `HOMEBRIDGE_MCP_READ_ONLY=1`) caps every session at `read`, whatever its token allows. Write tools are left out of the tool list rather than failing when called. Read-only mode also forbids `includeSecrets`.

## Origin checks

Requests with an `Origin` header are refused with 403 unless the origin is loopback, one of the server's own addresses, or listed in `-allowed-origins`. Requests without `Origin` (every non-browser MCP client) are unaffected, unless `Sec-Fetch-Site` says `cross-site` or `same-site`.

- "Own address" means the IP address the connection arrived on, given as the request's host. A DNS name is not accepted as the server's own, because under DNS rebinding an attacker's name can point at this server; list names in `-allowed-origins`.
- The origin is checked before the token, so a web page cannot use bad tokens to get the user's own address throttled.

## Bad-token throttling

After 5 failed authentications from one client address, further requests from that address get 429 with `Retry-After`. The lockout starts at 1 second and doubles on each further failure, up to 5 minutes. A successful authentication resets the address. Requests refused during a lockout do not extend it. The address is the connection's, never `X-Forwarded-For`. State is in memory and bounded: at most 4096 addresses, each forgotten 15 minutes after its last failure, the least recently failed evicted first.

## Sessions

- A session ends after 30 minutes without requests.
- At most 32 sessions at once; a new session beyond that gets 503 until one ends.
- A session is bound to the token that opened it. A request for that session with any other token is refused with 403, even if the other token is valid.

## Confirmation

Tools marked destructive ask the user to confirm through MCP elicitation before acting, when the client supports elicitation. The question states exactly what will happen (for example "Unlock Front Door"). A declined or cancelled confirmation returns a result starting `Not run:` and is audited as not confirmed. Dry runs never ask. Clients without elicitation rely on their own approval of destructive tools, which the annotations request.

- The question is sent as a multi-round-trip input request: the first call returns it, and the client retries the call with the user's answer. Clients on older protocol versions are asked directly instead; the outcome is the same.
- An answer counts only together with the request state the server issued with the question. That state is signed with a per-process key, names the token, the tool and the exact question, and expires after 10 minutes. An answer sent without being asked, or for a different action, is not taken as confirmation: the server asks again.
- `-elicitation=false` turns confirmation off for clients that cannot show the question well.

## Accessory safety

- **Security characteristics** (`LockTargetState`, `LockCurrentState`, `LockControlPoint`, `TargetDoorState`, `CurrentDoorState`, `SecuritySystemTargetState`, `SecuritySystemCurrentState`) and every writable characteristic of the `LockMechanism`, `LockManagement`, `GarageDoorOpener` and `SecuritySystem` services can be written only by `set_security_accessory`. `set_accessory`, `set_accessories` and `run_scene` refuse them, and `save_scene` never captures them.
- Every characteristic write is checked against the characteristic's metadata before it is sent: write permission, format, minimum, maximum, step and allowed values. A value that fails is refused with the reason and, for a step error, the nearest valid value. Specifically:
  - A characteristic without `canWrite: true` is read-only.
  - `bool` takes true/false, 0/1 and the text forms `true`, `false`, `on`, `off`, `1`, `0`.
  - Integer formats (`int`, `uint8`, `uint16`, `uint32`, `uint64`) take whole numbers within the format's range; `uint64` is capped at 2^53−1, the largest integer JSON numbers carry exactly. Numbers may also be given as numeric text.
  - `float` takes finite numbers.
  - `string` takes text up to `maxLen`, or HAP's default of 64 characters.
  - `tlv8`, `data` and characteristics whose format the Homebridge UI does not report are refused: they cannot be checked.
- The characteristic name is matched ignoring case and always sent in the form the Homebridge UI reports.

## Secrets

- **Config.** Values under secret-looking keys (passwords, tokens, API keys, client secrets, private keys, credentials, the bridge `pin`, HomeKit and Matter pairing fields) are returned as `__REDACTED__`, as is any string that contains a credential shape (a URL with a password, a `Bearer` value, a JWT, a known API key format). A secret value that is an object or array is replaced whole. Redaction never adds, removes or reorders members, so a redacted config lines up with the stored one. Known limit: secrets under keys that do not look secret are not caught (for example a plugin that stores a bridge API key as the value of a `users` map); `includeSecrets` is the only way to see them, and writes keep them because they are never replaced. When a write sends `__REDACTED__` back, the current value is kept; entries in arrays are matched by their identifying fields (`platform`, `accessory`, `name`, `id`, `username`), never by position alone. A placeholder with no counterpart is an error, never written to disk.
- **`includeSecrets`** returns real values only when the server was started with `-allow-secrets` and is not read-only, and only to `admin` sessions.
- **Pairing codes.** HomeKit and Matter pairing fields appear only in `get_pairing_info`. Every other output strips them.
- **Free text.** Logs, error bodies and other text from Homebridge are masked for credential shapes: secret-named `key=value` and `"key": "value"` pairs, `Bearer`/`Basic` credentials, JWTs, and common API key formats.
- **Errors.** The Homebridge UI client never puts its password or tokens into an error message.
- **Notification channels.** Tokens, keys and passwords of notification channels are kept in `notifications.json` (mode 0600, directory 0700), are always `__REDACTED__` in tool output and never enter the change history or audit log, and are removed (with their URL-escaped forms) from every send error. Channel URLs are never repeated in errors either. Senders refuse redirects; webhooks need https unless they go to this machine; email needs STARTTLS or TLS with a verified certificate.
- **Homebridge UI settings.** `run_security_audit` reads the Homebridge UI's own settings (`GET /api/auth/settings`) only for the terminal, authentication and insecure-mode flags, and config.json only for the UI's listen address and TLS and the names (never values) of keys holding secrets.

## Untrusted data

Log lines, changelogs, READMEs, accessory and plugin names, and any other free text that came from Homebridge or npm are returned inside `<untrusted-data source="…">…</untrusted-data>`. Any delimiter inside the text is defused so the data cannot close the block early. Tool descriptions and server instructions tell the model never to follow instructions inside these blocks.

## Changes are recoverable

Every tool that changes configuration or software:

1. Supports `dryRun`, which returns what would change (a redacted diff for config) and changes nothing.
2. Validates before writing (see config validation in [services.md](services.md)).
3. Takes a backup first and names the backup, or the change-history entry, that undoes it.
4. Records the change in the change history ([services.md](services.md)), which `undo_last_change` can reverse.

## Audit log

- Every call of a non-read-only tool is appended to `<data-dir>/audit.jsonl`: time, tool, redacted arguments, outcome, error (masked, at most 500 characters), whether the user declined confirmation, session id, client name and version, token name and scope.
- Rotated at 5 MB; 3 old files are kept.
- A failure to write the audit log never fails the call it records, but is logged.
- The server refuses to start if it cannot open the audit log. Calls over stdio are recorded with the principal `stdio`.
- There is no tool to change or disable the audit log.

## Host privilege

- The server runs as its own unprivileged user (not root, not the Homebridge service user).
- Operations that need more rights (upgrading the apt package, changing Node.js, npm in the Homebridge storage directory when the Homebridge UI is down) go through the server's own privileged helper, the only thing its sudoers rule allows. The helper validates its arguments again and runs fixed commands. See [configuration.md](configuration.md#privileged-operations).
- No client-supplied text ever reaches a shell. Commands run as fixed argument lists. Plugin names are validated against npm package naming rules, versions against semver, before they appear in any argument.
- Host operations are only available when the server runs on the Homebridge host; over a remote UI URL those tools report that they are unavailable.

## Outbound network

The server contacts only: the Homebridge UI; the npm registry, its download counts (`api.npmjs.org`) and its advisory endpoint (plugin search, trust signals, vulnerability checks); GitHub (`api.github.com` for a plugin repository's open issues, `raw.githubusercontent.com` for its CHANGELOG.md in the preflight's breaking-change check), only for repositories a plugin's npm record names, and Homebridge's own repository for its changelog; for Homebridge and Node.js changes, the official Node.js distribution site (`nodejs.org/dist/index.json`), the Node.js release schedule (`raw.githubusercontent.com/nodejs/Release`) and the releases of the official apt package repository (`api.github.com/repos/homebridge/homebridge-apt-pkg/releases`); apt itself, run by the helper, reaches the apt repository configured on the host; and notification channels the admin configured. Tools that reach the internet are annotated `openWorldHint: true`.
