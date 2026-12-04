# Verification on real hosts

The test suite runs against fakes. The checks here run against real hosts and real services. They cover what the fakes can't prove: the host operations of roadmap phase 9, and the notification senders and Homebridge UI settings of phase 10. Work through the sections in order. Each one starts with the safest checks and ends with the ones that change the host.

For every check, write down the result in the **Record** line: what you saw, the time taken, and any output that differs from what is expected. When a check fails, stop and fix the code or the docs before going on. The steps after a failed one usually depend on it. When a section is complete, update the open checks in [roadmap.md](roadmap.md) and correct any doc that turned out to be wrong.

On the Ubuntu host, [scripts/verify-host.sh](../scripts/verify-host.sh) runs sections 0 to 6 and 9 to 11 for you. It walks through each check, asks before anything that changes the host, and writes the results to `verification-results-<host>-<date>.md`:

```sh
git clone https://github.com/swiftj/homebridge-mcp.git && cd homebridge-mcp
sudo ./scripts/verify-host.sh --binary ./homebridge-mcp-linux-arm64   # first run: also installs the server
sudo ./scripts/verify-host.sh                                         # later runs
```

The script calls tools itself, as an MCP client that doesn't support confirmation prompts, so the server doesn't ask before write tools. The script asks you to type `yes` instead. Sections 7 and 8 need other machines and are done by hand.

Tool calls are written as `tool {inputs}` and are made from an MCP client connected with an admin token, for example:

```sh
claude mcp add --transport http homebridge https://homebridge.local:8582/mcp --header "Authorization: Bearer <token>"
```

## 0. Before you start

- [ ] Take a full backup in the Homebridge UI (Settings, Backup) and copy it off the host.
- [ ] On a virtual machine, take a snapshot as well. The apt steps change `/opt/homebridge`.
- [ ] Build the release binaries: `make release`. Copy `dist/homebridge-mcp-linux-<arch>` to the host.
- [ ] Note the host's starting state:

  ```sh
  lsb_release -ds; uname -m
  dpkg-query -W -f='${Version} ${Status}\n' homebridge
  apt-mark showhold
  /opt/homebridge/bin/node -v
  ls -l /opt/homebridge /var/lib/homebridge/.uix-secrets
  df -h / /var/backups
  ```

  Record: Ubuntu release, architecture, package version and status, held packages, Node.js version, owners and modes, free space.
- [ ] Open `http://<host>:8581/swagger` and confirm that the routes the server uses exist in this Homebridge UI version: `/api/auth/settings`, `/api/status/nodejs`, `/api/status/homebridge/child-bridges`, `/api/server/restart`, `/api/backup`, `/api/config-editor` and `/api/plugins`. Record the Homebridge UI version.

## 1. Linux apt host: deploy

Follow [configuration.md](configuration.md#deployment) step by step. The commands below are the checks that go with it.

- [ ] Create the user and install the binary. Then confirm the binary is owned by root and the mode is 0755: `ls -l /usr/local/bin/homebridge-mcp`. Also confirm `homebridge-mcp -version` prints the release version.
- [ ] Install the unit, the settings file (0600, root) and the sudoers rule (0440). Then check them:

  ```sh
  sudo visudo -cf /etc/sudoers.d/homebridge-mcp
  sudo systemd-analyze verify /etc/systemd/system/homebridge-mcp.service
  ```

  Expected: both report no errors.
- [ ] Add a token with `sudo -u homebridge-mcp homebridge-mcp token add laptop admin` and confirm `token list` shows it. Confirm `/var/lib/homebridge-mcp/tokens.json` has mode 0600 and is owned by `homebridge-mcp`.
- [ ] Start the service with `sudo systemctl enable --now homebridge-mcp`, then follow the log with `journalctl -u homebridge-mcp -f`. Expected: the server starts, logs in to the Homebridge UI through the helper and starts the recorder, with no errors.
  Record: the startup lines.

### Helper from inside the unit

The unit runs with `PrivateTmp`, `ProtectKernelTunables` and `ProtectControlGroups`. sudo has to work under those settings. Test the helper in the same sandbox:

- [ ] Run a token mint inside a transient unit with the same settings:

  ```sh
  sudo systemd-run --wait --pipe -p User=homebridge-mcp -p PrivateTmp=yes \
    -p ProtectKernelTunables=yes -p ProtectControlGroups=yes \
    sudo -n /usr/local/bin/homebridge-mcp helper mint-ui-token
  ```

  Expected: one line with a token, and no password prompt. Don't keep the token.
- [ ] Confirm the rule allows nothing else: `sudo -u homebridge-mcp sudo -n /bin/true` must fail.
- [ ] Confirm the helper rejects bad arguments: `sudo -u homebridge-mcp sudo -n /usr/local/bin/homebridge-mcp helper apt-install-homebridge '1.0;id'` must fail before it runs anything.
- [ ] Confirm the server offers host operations: `get_node_status {}` returns `install.kind` `apt`, `nodeMethod` and `homebridgeMethod`, and no `…UnsupportedReason`.
  Record: the `install` block.

## 2. Linux apt host: read-only checks

- [ ] Run `get_node_status {}`. Compare `nodeVersion`, `homebridgeVersion` and `aptPackageVersion` with the output from step 0. Check that `apt.installed` matches `dpkg-query` exactly, epoch and Debian revision included.
  Record: the format of the package version, for example `1.3.9` or `1.3.9-1`.
- [ ] Run `check_upgrade {target: "homebridge"}` and `check_upgrade {target: "node"}`. Expected: `method` is `apt`; `aptReleases[]` lists the package versions with their Node.js, Homebridge and Homebridge UI versions; `package.from` matches the installed package. Spot-check two entries against the release notes on GitHub.
- [ ] Run `check_upgrade {target: "node", version: "<the Node.js of an older package>"}`. Expected: it names the package version that brings it, and `incompatiblePlugins[]` is filled or empty for real reasons.
- [ ] Run `list_jobs {}`. Expected: no job is running before you start the next section.

## 3. Linux apt host: snapshot and restore

These run the helper directly, to time and check them on their own before a job depends on them.

- [ ] Run a snapshot and time it:

  ```sh
  time sudo -u homebridge-mcp sudo -n /usr/local/bin/homebridge-mcp helper apt-snapshot
  sudo ls -l /var/backups/homebridge-mcp
  ```

  Expected: it prints a snapshot id. The directory is mode 0700 and owned by root. The archive is named `opt-homebridge-<pkgver>-<unix>.tar.gz`.
  Record: time, archive size, and the size of `/opt/homebridge` (`du -sh`).
- [ ] Take two more snapshots. Expected: only the newest two are kept.
- [ ] Space check: the helper must refuse when free space is below the tree size plus 100 MiB. Test this on a small loop-mounted filesystem, or skip it and say so in the record.
- [ ] Restore the newest snapshot: `sudo -u homebridge-mcp sudo -n /usr/local/bin/homebridge-mcp helper apt-restore <id>`. Expected: Homebridge stops, the tree is swapped, the package is held, and Homebridge starts.
  Then check all of these:
  - [ ] `/opt/homebridge/bin/node -v` gives the same version as before.
  - [ ] `ls -ln /opt/homebridge` shows the same owners and modes as before.
  - [ ] `apt-mark showhold` lists `homebridge`.
  - [ ] `systemctl status homebridge` is active, and the Homebridge UI loads.

  Record: time, and any difference in owners or modes.
- [ ] Remove the hold left by the restore, `sudo apt-mark unhold homebridge`, unless you want it.

## 4. Linux apt host: `update_homebridge`

Choose a package version one or two releases older than the installed one. Use a version that brings the same Node.js major, so this step doesn't also test a Node.js change.

- [ ] Run `update_homebridge {version: "<older>", dryRun: true}`. Expected: the preflight lists the package change, what it brings, and how it would roll back. Nothing changes on the host.
- [ ] Downgrade: `update_homebridge {version: "<older>"}`. Confirm when asked. Expected: the job takes an instance backup and a snapshot, runs `apt-get install --allow-downgrades`, the package's own postinst restarts Homebridge, and the health watch passes. Then confirm:
  - [ ] `dpkg-query -W homebridge` shows the older version.
  - [ ] `apt-mark showhold` lists `homebridge`, so unattended upgrades don't undo the change.
  - [ ] `/etc/default/homebridge` and other config files are unchanged (`--force-confold`).
  - [ ] Child bridges are back and accessories respond (`list_child_bridges {}`, `list_accessories {}`).

  Record: job duration, the output of `get_job_output`, and how long Homebridge was down.
- [ ] Wait one `apt-get update` / unattended-upgrades cycle, or run `sudo unattended-upgrade --dry-run -d`. Expected: `homebridge` is not upgraded while held.
- [ ] Upgrade back: `update_homebridge {}` (the newest package). Expected: same as above, in the other direction. The hold is still in place afterwards.
- [ ] Rollback test: make the health watch fail (for example, set the package version to one whose Homebridge UI fails to start, if there is one), or stop `homebridge` by hand during the watch. Expected: the job restores the snapshot and the instance backup, and reports `rolled_back`.
  Record: whether rollback ran, its duration, and the state afterwards.

## 5. Linux apt host: `upgrade_node` and `rebuild_plugins`

- [ ] Run `upgrade_node {version: "<major of a newer package>", dryRun: true}`. Expected: it lists every plugin's compatibility and the package version it would install.
- [ ] Run `upgrade_node {version: "<major>"}` with at least one plugin that has native modules installed, if possible. Expected: package change, `npm rebuild` as `homebridge` in `/var/lib/homebridge` with the new Node.js, restart, and the health watch passes. Then confirm:
  - [ ] `/opt/homebridge/bin/node -v` gives the new version.
  - [ ] Files under `/var/lib/homebridge/node_modules` that the rebuild touched are still owned by `homebridge`: `sudo find /var/lib/homebridge/node_modules -not -user homebridge | head` prints nothing.
  - [ ] Plugins with native modules load: no `NODE_MODULE_VERSION` errors in `search_logs {query: "NODE_MODULE_VERSION"}`.

  Record: job duration, the rebuild output, any plugin that failed.
- [ ] Run `rebuild_plugins {}`, then `rebuild_plugins {name: "<plugin with native modules>"}`. Expected: both finish, and Homebridge restarts and is healthy.
- [ ] Move Node.js back with `upgrade_node {version: "<original major>"}`, or leave the newer version if you want to keep it. Record which.

## 6. Linux apt host: backups survive cleanup

- [ ] Confirm nothing on the host prunes `/var/backups/homebridge-mcp`:

  ```sh
  grep -r /var/backups /etc/cron.daily /etc/tmpfiles.d /usr/lib/tmpfiles.d 2>/dev/null
  sudo systemd-tmpfiles --clean --dry-run 2>&1 | grep homebridge-mcp
  ```

  Expected: only Ubuntu's own `dpkg` and `passwd` backups are mentioned, and nothing removes `homebridge-mcp`. After the next daily run, `ls /var/backups/homebridge-mcp` still lists the snapshots.
  Record: the date checked.

## 7. hb-service host (not apt)

Use a host where Homebridge was installed with `npm` and `hb-service install`, for example a Raspberry Pi without the apt package, or a Linux VM.

- [ ] Find hb-service and check its owner: `command -v hb-service; ls -l $(command -v hb-service)`. Expected: `/usr/bin/hb-service` or `/usr/local/bin/hb-service`, owned by root. If it is somewhere else, or not owned by root, the helper refuses it. Record where it is and fix [configuration.md](configuration.md#privileged-operations) if needed.
- [ ] Deploy as in section 1. Then confirm `get_node_status {}` reports `install.kind` `hb-service`.
- [ ] Run hb-service with the helper's environment, so you know it works without your shell's `PATH`:

  ```sh
  sudo env -i PATH=/usr/local/bin:/usr/bin:/bin HOME=/root hb-service status
  ```

  Expected: hb-service finds `node` and `npm`.
- [ ] Run `upgrade_node {version: "<next minor or patch in the same major>", dryRun: true}`, then without `dryRun`. Expected: `hb-service update-node` runs, then a rebuild and a restart, and the health watch passes. Record: duration and output.
- [ ] Run `rebuild_plugins {}`. Expected: `hb-service rebuild --all` runs and Homebridge restarts healthy.
- [ ] Confirm `update_homebridge {dryRun: true}` uses method `ui` (through the Homebridge UI), not apt.

## 8. macOS host

- [ ] Find the Homebridge service label: `sudo launchctl list | grep -i homebridge`. Expected: `com.homebridge.server`. If it differs, fix `service-restart` and [configuration.md](configuration.md#privileged-operations).
- [ ] Deploy as in [configuration.md](configuration.md#deployment) (macOS): user `_homebridge-mcp`, the plist, the sudoers rule (`sudo visudo -cf`), and a token. Set `HOMEBRIDGE_UI_SECRETS_FILE` to the real user's `.homebridge/.uix-secrets`. Then run `sudo launchctl bootstrap system /Library/LaunchDaemons/com.homebridge-mcp.server.plist`.
  Record: the server log (path from the plist) shows a clean start.
- [ ] Mint a token: `sudo -u _homebridge-mcp sudo -n /usr/local/bin/homebridge-mcp helper mint-ui-token`. Expected: a token, with no prompt.
- [ ] Restart Homebridge through the helper: `sudo -u _homebridge-mcp sudo -n /usr/local/bin/homebridge-mcp helper service-restart`. Expected: `launchctl kickstart -k system/com.homebridge.server` restarts Homebridge, and its UI comes back.
- [ ] Confirm `get_node_status {}` reports `hb-service` and its path, and that `rebuild_plugins {}` completes.

## 9. Phase 10: Homebridge UI settings and the audit

- [ ] Call `GET /api/auth/settings` as the server's user to see the real response:

  ```sh
  TOKEN=$(sudo -u homebridge-mcp sudo -n /usr/local/bin/homebridge-mcp helper mint-ui-token)
  curl -s -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8581/api/auth/settings | jq .
  ```

  Expected: the fields `run_security_audit` reads are present with the names it uses (terminal access, auth mode, insecure mode, the UI's listening host). Record: the field names and values, minus any secret.
- [ ] Run `run_security_audit {}`. Expected: `skipped` is empty, and every finding matches the real setup. If the UI listens on all interfaces, expect `ui-exposed`. If the terminal is on, expect `ui-terminal`.
- [ ] Turn the Homebridge UI terminal on, run the audit, and confirm `ui-terminal` appears. Turn it off again.
- [ ] With the server's UI user as a non-admin (password auth only), run the audit. Expected: the settings checks are listed in `skipped` with the reason.

## 10. Phase 10: real notification services

For each channel, run `set_notification_channel {channel, settings, sendTest: true}`, then look at the message where it arrives. Then send a long message, and then a deliberately bad credential, to see the error path. Use `send_test_notification {channel}` for repeats; it allows one test per minute.

- [ ] **ntfy** (ntfy.sh or self-hosted, with an access token):
  - [ ] A topic with a bearer `token`. Expected: delivered. Non-ASCII text in the title and tags (for example `Küche ✓`) shows correctly, which means the RFC 2047 encoding of the `Title` and `Tags` headers works.
  - [ ] Use a wrong token. Expected: the tool result is an error with the HTTP status and ntfy's message, and the token doesn't appear in it.
- [ ] **Pushover**:
  - [ ] Valid `appToken` and `userKey`. Expected: delivered.
  - [ ] If you can trigger an alert with a long body (for example `new_error` on a long log line), check it arrives cut cleanly at 1024 characters. Otherwise record it as covered by unit tests only.
  - [ ] Use a wrong `userKey`. Expected: an error that quotes Pushover's `errors` from its JSON, without the keys.
- [ ] **Telegram**:
  - [ ] A bot token and a numeric `chatId` (a negative one for a group, too). Expected: delivered to both.
  - [ ] A long alert, as for Pushover. The server caps bodies at 4000 bytes, so the 4096 limit is only reached with a long title; record it as covered by unit tests if you can't trigger one.
  - [ ] Use a wrong `chatId`. Expected: an error with Telegram's `description` ("chat not found"), and no bot token in it.
- [ ] **Email**, on a real provider (for example Fastmail, Gmail with an app password, or an ISP relay):
  - [ ] Port 587 with `tls: "starttls"`. Expected: delivered.
  - [ ] Port 465 with `tls: "tls"`. Expected: delivered.
  - [ ] Check the received message. The subject and the non-ASCII text are correct. Long lines are joined and not broken with `=` signs (the quoted-printable body is decoded). The `Message-ID` domain is the sender's domain. The provider accepted the `localhost` greeting and PLAIN login.
  - [ ] Use a wrong password. Expected: an `authenticate:` error, without the password.
  - [ ] Use a server or port without STARTTLS. Expected: the server refuses to send.

  Record for each channel: delivered or not, how the text looks (a screenshot is fine), and the error text from the bad credential.
- [ ] **Webhook** to a real receiver (for example a local `nc -l` or a request bin on your own network). Expected: the JSON body and the `secretHeader` arrive.

## 11. Phase 10: watchdog and metrics on the real host

- [ ] Run `set_alert_rule {rule: "homebridge_down", enabled: true}`, then `sudo systemctl stop homebridge` for three minutes. Expected: one `homebridge_down` alert on every enabled channel after about 2 minutes, and `list_alerts {}` shows it. Start Homebridge again. Expected: the alert resolves, with no repeat inside the cooldown.
  Record: the times of the stop, the alert and the recovery.
- [ ] Set a `low_disk` threshold just above the current free space. Expected: an alert within one sample interval. Put the threshold back.
- [ ] Set quiet hours that cover now, then trigger an alert. Expected: it is recorded in `list_alerts` but not sent.
- [ ] Turn on metrics with `HOMEBRIDGE_MCP_METRICS=true` and restart the server. Then:

  ```sh
  curl -s -o /dev/null -w '%{http_code}\n' https://<host>:8582/metrics
  curl -s -H "Authorization: Bearer <token>" https://<host>:8582/metrics | head
  ```

  Expected: 401 without the token, and the metrics with it. Add a scrape job to Prometheus with the token. Expected: the target is up, and the values match `get_status`. After restarting a child bridge with `restart_child_bridge`, `homebridge_child_bridge_restarts` goes up within a minute and `homebridge_child_bridge_crashes` does not; after killing its process by hand, both go up.

## Recording the results

When a section is done:

1. Fill in each **Record** line, and keep the raw output where it helps.
2. Fix any code or doc that differs from what you found, in the same change, as for any other behaviour change.
3. Tick the matching items in the open checks of [roadmap.md](roadmap.md). Remove the open checks line once every item on it is done.
