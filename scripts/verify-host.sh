#!/usr/bin/env bash
# verify-host.sh: walks through docs/verification.md on an Ubuntu host with
# the homebridge apt package, one check at a time.
#
#   sudo ./scripts/verify-host.sh                       # the guided checklist
#   sudo ./scripts/verify-host.sh --binary ./homebridge-mcp-linux-arm64
#                                                       # also install the server first
#   sudo ./scripts/verify-host.sh call get_node_status '{}'
#                                                       # call one tool and print the result
#
# Every check shows what it will run, and asks before anything that changes
# the host. Results go to verification-results-<host>-<date>.md in the
# current directory: send that file back. Secrets (tokens, passwords,
# notification keys) are never written to it.
#
# Sections 7 (hb-service host) and 8 (macOS) are for other machines and
# are not covered here.

set -uo pipefail

# ── Settings ─────────────────────────────────────────────────────────

MCP_URL="${MCP_URL:-http://127.0.0.1:8582/mcp}"
UI_URL="${UI_URL:-http://127.0.0.1:8581}"
BIN=/usr/local/bin/homebridge-mcp
SVC_USER=homebridge-mcp
DATA_DIR=/var/lib/homebridge-mcp
SNAP_DIR=/var/backups/homebridge-mcp
HB_STORAGE=/var/lib/homebridge
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEPLOY_DIR="$SCRIPT_DIR/../deploy/linux"
TOKEN_NAME="verify-$(date +%Y%m%d)"
RESULTS="$PWD/verification-results-$(hostname -s)-$(date +%Y%m%d).md"

TOKEN="${HOMEBRIDGE_MCP_TOKEN:-}" # set to skip creating a temporary token
TOKEN_CREATED=0
SESSION=""
PROTO=""
REQ_ID=1
WORK="$(mktemp -d)"
NEW_BINARY=""

# ── Output ───────────────────────────────────────────────────────────

if [ -t 1 ]; then
	B=$'\e[1m' DIM=$'\e[2m' RED=$'\e[31m' GRN=$'\e[32m' YEL=$'\e[33m' CYN=$'\e[36m' RST=$'\e[0m'
else
	B="" DIM="" RED="" GRN="" YEL="" CYN="" RST=""
fi

say() { printf '%s\n' "$*"; }
title() { printf '\n%s══ %s ══%s\n' "$B$CYN" "$*" "$RST"; }
step() { printf '\n%s▶ %s%s\n' "$B" "$*" "$RST"; }
info() { printf '%s  %s%s\n' "$DIM" "$*" "$RST"; }
warn() { printf '%s  ! %s%s\n' "$YEL" "$*" "$RST"; }
die() {
	printf '%sError: %s%s\n' "$RED" "$*" "$RST" >&2
	exit 1
}

# record appends a line to the results file.
record() { printf '%s\n' "$*" >>"$RESULTS"; }

# record_output appends a file's contents, fenced and capped, to the results.
record_output() {
	local f="$1" n
	n=$(wc -l <"$f")
	record '```text'
	head -n 150 "$f" >>"$RESULTS"
	[ "$n" -gt 150 ] && record "... ($((n - 150)) more lines)"
	record '```'
}

# verdict asks whether the check passed and records it with a note.
#   verdict "<check name>" ["<expected>"]
verdict() {
	local name="$1" expected="${2:-}" ans note mark
	[ -n "$expected" ] && say "  ${B}Expected:${RST} $expected"
	while :; do
		read -r -p "  Did it pass? [y]es / [n]o / [s]kip: " ans
		case "$ans" in
		y | Y) mark="PASS" && break ;;
		n | N) mark="FAIL" && break ;;
		s | S) mark="SKIPPED" && break ;;
		esac
	done
	read -r -p "  Note (Enter for none): " note
	record "- **$mark** $name${note:+ — $note}"
	case "$mark" in
	PASS) say "  ${GRN}recorded: pass${RST}" ;;
	FAIL) say "  ${RED}recorded: FAIL${RST} (stop here and send the results file if later steps depend on it)" ;;
	*) say "  recorded: skipped" ;;
	esac
}

# auto_verdict records a pass or fail decided by the script.
auto_verdict() {
	local name="$1" ok="$2" detail="${3:-}"
	if [ "$ok" = 1 ]; then
		record "- **PASS** $name${detail:+ — $detail}"
		say "  ${GRN}✓ pass${RST}${detail:+ ($detail)}"
	else
		record "- **FAIL** $name${detail:+ — $detail}"
		say "  ${RED}✗ FAIL${RST}${detail:+ ($detail)}"
	fi
}

# ask returns 0 to run a step, 1 to skip it; q quits.
ask() {
	local ans
	read -r -p "  ${B}[Enter]${RST} run, [s]kip, [q]uit: " ans
	case "$ans" in
	q | Q) finish ;;
	s | S)
		record "- SKIPPED $1"
		return 1
		;;
	esac
	return 0
}

# risky asks for "yes" before a step that changes the host.
risky() {
	local ans
	warn "This changes the host: $1"
	read -r -p "  Type yes to go ahead, anything else to skip: " ans
	if [ "$ans" != "yes" ]; then
		record "- SKIPPED $2 (not confirmed)"
		return 1
	fi
	return 0
}

# run shows a command, runs it, shows and records its output and time.
# Its exit status is the command's.
run() {
	local out="$WORK/out" rc start took
	printf '%s  $ %s%s\n' "$DIM" "$*" "$RST"
	start=$(date +%s)
	"$@" >"$out" 2>&1
	rc=$?
	took=$(($(date +%s) - start))
	sed 's/^/    /' "$out" | head -n 60
	[ "$(wc -l <"$out")" -gt 60 ] && info "(output cut here; the results file has more)"
	info "exit $rc, ${took}s"
	record ""
	record "\`$*\` (exit $rc, ${took}s)"
	record_output "$out"
	return $rc
}

# run_quiet runs a command whose output must not be recorded (it holds a
# secret); only its exit status and output size are.
run_quiet() {
	local out="$WORK/quiet" rc
	printf '%s  $ %s   (output hidden: it is a secret)%s\n' "$DIM" "$*" "$RST"
	"$@" >"$out" 2>"$WORK/quiet.err"
	rc=$?
	sed 's/^/    /' "$WORK/quiet.err"
	info "exit $rc, $(wc -c <"$out" | tr -d ' ') bytes of output"
	record "\`$*\` (exit $rc, output hidden, $(wc -c <"$out" | tr -d ' ') bytes)"
	return $rc
}

pause() { read -r -p "  Press Enter when done. " _; }

# ── MCP over HTTP ────────────────────────────────────────────────────
#
# A minimal Streamable HTTP client: initialize once, then tools/call. It
# does not declare the confirmation capability, so write tools do not ask
# for confirmation: this script asks first instead.

mcp_post() { # body -> response body in $WORK/resp, headers in $WORK/hdr; prints HTTP status
	local hdrs=(-H "Content-Type: application/json" -H "Accept: application/json, text/event-stream"
		-H "Authorization: Bearer $TOKEN")
	[ -n "$SESSION" ] && hdrs+=(-H "Mcp-Session-Id: $SESSION")
	[ -n "$PROTO" ] && hdrs+=(-H "MCP-Protocol-Version: $PROTO")
	curl -sS --max-time 1800 -o "$WORK/resp" -D "$WORK/hdr" -w '%{http_code}' "${hdrs[@]}" --data-binary "$1" "$MCP_URL"
}

# mcp_message extracts the JSON-RPC response with id $1 from $WORK/resp,
# which is plain JSON or an event stream.
mcp_message() {
	if head -c1 "$WORK/resp" | grep -q '{'; then
		jq -c --argjson id "$1" 'select(.id == $id)' "$WORK/resp"
	else
		sed -n 's/^data: *//p' "$WORK/resp" | jq -c --argjson id "$1" 'select(.id == $id)' 2>/dev/null
	fi
}

mcp_init() {
	local code
	SESSION="" PROTO=""
	[ -n "$TOKEN" ] || die "no token for the MCP server"
	code=$(mcp_post '{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"verify-host","version":"1"}}}') ||
		{ warn "cannot reach $MCP_URL"; return 1; }
	if [ "$code" != 200 ]; then
		warn "initialize: HTTP $code: $(head -c 300 "$WORK/resp")"
		return 1
	fi
	SESSION=$(tr -d '\r' <"$WORK/hdr" | awk -F': ' 'tolower($1)=="mcp-session-id"{print $2}' | tail -n1)
	PROTO=$(mcp_message 0 | jq -r '.result.protocolVersion // empty')
	mcp_post '{"jsonrpc":"2.0","method":"notifications/initialized"}' >/dev/null
	return 0
}

# mcp_call TOOL ARGS_JSON: calls a tool and leaves the JSON-RPC result in
# $WORK/result (the tool result object). Returns 0 for a successful tool
# result, 1 for an error result or a failed call.
mcp_call() {
	local tool="$1" args="${2:-}" id code msg body
	[ -n "$args" ] || args='{}'
	echo '{"isError":true,"content":[{"type":"text","text":"could not reach the MCP server"}]}' >"$WORK/result"
	[ -n "$SESSION" ] || mcp_init || return 1
	REQ_ID=$((REQ_ID + 1))
	id=$REQ_ID
	body=$(jq -cn --arg t "$tool" --argjson a "$args" --argjson id "$id" \
		'{jsonrpc:"2.0",id:$id,method:"tools/call",params:{name:$t,arguments:$a}}') || return 1
	code=$(mcp_post "$body")
	if [ "$code" = 404 ] || [ "$code" = 400 ]; then # the server restarted: new session
		mcp_init || return 1
		code=$(mcp_post "$body")
	fi
	msg=$(mcp_message "$id")
	if [ -z "$msg" ]; then
		echo "{\"isError\":true,\"content\":[{\"type\":\"text\",\"text\":\"HTTP $code, no response: $(head -c 200 "$WORK/resp" | tr -d '\"\\\n')\"}]}" >"$WORK/result"
		return 1
	fi
	if echo "$msg" | jq -e '.error' >/dev/null; then
		echo "$msg" | jq '{isError:true, content:[{type:"text", text:("protocol error: " + .error.message)}]}' >"$WORK/result"
		return 1
	fi
	echo "$msg" | jq '.result' >"$WORK/result"
	jq -e '.isError == true' "$WORK/result" >/dev/null && return 1
	return 0
}

# result_view prints a tool result readably: the structured result when
# there is one, else the text.
result_view() {
	if jq -e '.structuredContent' "$WORK/result" >/dev/null 2>&1; then
		jq '.structuredContent' "$WORK/result"
	else
		jq -r '.content[]? | select(.type=="text") | .text' "$WORK/result"
	fi
}

# tool shows, runs and records one tool call. Its status is mcp_call's.
tool() {
	local rc
	printf '%s  tool %s%s%s\n' "$DIM" "$1" "${2:+ $2}" "$RST"
	mcp_call "$1" "${2:-}"
	rc=$?
	result_view >"$WORK/view"
	sed 's/^/    /' "$WORK/view" | head -n 60
	[ "$(wc -l <"$WORK/view")" -gt 60 ] && info "(output cut here; the results file has more)"
	[ $rc -ne 0 ] && warn "the tool returned an error"
	record ""
	local call="$1${2:+ $2}"
	if [ $rc -ne 0 ]; then record "tool \`$call\` (error result)"; else record "tool \`$call\`"; fi
	record_output "$WORK/view"
	return $rc
}

# structured prints a jq query over the last tool result.
structured() { jq -r ".structuredContent | $1" "$WORK/result" 2>/dev/null; }

# wait_job polls get_job until the job in the last result finishes.
wait_job() {
	local id status start
	id=$(structured '.jobId // empty')
	[ -n "$id" ] || return 0
	status=$(structured '.status // empty')
	start=$(date +%s)
	while [ "$status" = running ]; do
		printf '\r  job %s still running (%ss)...' "$id" "$(($(date +%s) - start))"
		sleep 10
		mcp_call get_job "{\"jobId\":\"$id\"}" >/dev/null
		status=$(structured '.status // empty')
	done
	printf '\n'
	tool get_job "{\"jobId\":\"$id\"}"
	say "  ${B}job status: $status${RST}"
}

# ── Setup and teardown ──────────────────────────────────────────────

finish() {
	trap - EXIT
	if [ "$TOKEN_CREATED" = 1 ]; then
		say ""
		info "removing the temporary token $TOKEN_NAME"
		sudo -u "$SVC_USER" "$BIN" token revoke "$TOKEN_NAME" >/dev/null 2>&1 || warn "could not revoke token $TOKEN_NAME; run: sudo -u $SVC_USER $BIN token revoke $TOKEN_NAME"
	fi
	rm -rf "$WORK"
	[ "$RESULTS" = /dev/null ] && exit 0
	[ -n "${SUDO_USER:-}" ] && [ -f "$RESULTS" ] && chown "$SUDO_USER" "$RESULTS" 2>/dev/null
	say ""
	say "${B}Results:${RST} $RESULTS"
	say "Send that file back. Run the script again to continue; it appends to the same file."
	exit 0
}

need_root() {
	[ "$(id -u)" = 0 ] || die "run it with sudo: sudo $0 $*"
}

need_tools() {
	local missing=()
	for t in curl jq; do command -v "$t" >/dev/null || missing+=("$t"); done
	if [ ${#missing[@]} -gt 0 ]; then
		say "Needs: ${missing[*]}."
		read -r -p "Install with apt-get now? [y/N] " a
		[ "$a" = y ] || die "install ${missing[*]} and run again"
		apt-get install -y "${missing[@]}" || die "could not install ${missing[*]}"
	fi
}

# ensure_token creates a temporary admin token for this run, unless
# HOMEBRIDGE_MCP_TOKEN is set. It is revoked when the script ends.
ensure_token() {
	[ -n "$TOKEN" ] && return 0
	[ -x "$BIN" ] || return 1
	sudo -u "$SVC_USER" "$BIN" token revoke "$TOKEN_NAME" >/dev/null 2>&1
	TOKEN=$(sudo -u "$SVC_USER" "$BIN" token add "$TOKEN_NAME" admin 2>/dev/null | tail -n1)
	[ -n "$TOKEN" ] || { warn "could not create a token"; return 1; }
	TOKEN_CREATED=1
	sleep 2 # the server reloads the tokens file within a second
	return 0
}

mint_ui_token() {
	sudo -u "$SVC_USER" sudo -n "$BIN" helper mint-ui-token 2>/dev/null | tail -n1
}

server_up() { systemctl is-active --quiet homebridge-mcp; }

# ── Sections ─────────────────────────────────────────────────────────

section0() {
	title "0. Before you start"
	record ""
	record "## 0. Before you start"

	step "Back up Homebridge"
	say "  In the Homebridge UI: Settings, Backup. Download it and keep it off this machine."
	say "  On a virtual machine, take a snapshot too: the apt steps change /opt/homebridge."
	manual_done "Full backup taken and copied off the host"

	step "Record the starting state"
	if ask "starting state"; then
		run lsb_release -ds
		run uname -m
		run dpkg-query -W -f='${Version} ${Status}\n' homebridge
		run apt-mark showhold
		run /opt/homebridge/bin/node -v
		run ls -ld /opt/homebridge "$HB_STORAGE"
		run ls -l "$HB_STORAGE/.uix-secrets"
		run df -h / /var/backups
		run du -sh /opt/homebridge
	fi

	step "The Homebridge UI's API"
	say "  Open $UI_URL/swagger in a browser (use this machine's address instead of 127.0.0.1)."
	say "  Check these routes exist: /api/auth/settings, /api/status/nodejs,"
	say "  /api/status/homebridge/child-bridges, /api/server/restart, /api/backup, /api/config-editor, /api/plugins."
	ui_version
	verdict "All routes the server uses exist in /swagger" "every route listed above is there"
}

manual_done() {
	local a
	read -r -p "  Done? [y]es / [s]kip: " a
	if [ "$a" = y ] || [ "$a" = Y ]; then record "- **DONE** $1"; else record "- SKIPPED $1"; fi
}

ui_version() {
	local v ui
	v=$(dpkg-query -W -f='${Version}' homebridge 2>/dev/null)
	ui=$(jq -r .version /opt/homebridge/lib/node_modules/homebridge-config-ui-x/package.json 2>/dev/null)
	record "- homebridge apt package ${v:-unknown}, Homebridge UI ${ui:-unknown}"
	say "  Installed: homebridge package ${v:-unknown}, Homebridge UI ${ui:-unknown}"
}

section1() {
	title "1. Deploy on this host"
	record ""
	record "## 1. Deploy"

	if [ -n "$NEW_BINARY" ]; then
		step "Install the server from $NEW_BINARY"
		say "  Creates the $SVC_USER user, installs the binary, unit, settings file and sudoers rule"
		say "  from deploy/linux (an existing settings file is kept), and starts the service."
		if risky "installs homebridge-mcp as a system service" "Install the server"; then
			install_server
		fi
	elif [ ! -x "$BIN" ]; then
		warn "$BIN is not installed. Run again with --binary <path to homebridge-mcp-linux-$(dpkg --print-architecture)>."
		record "- SKIPPED deploy: no binary given"
		return
	fi

	step "Files, owners and modes"
	if ask "file checks"; then
		run ls -l "$BIN" /etc/systemd/system/homebridge-mcp.service /etc/default/homebridge-mcp /etc/sudoers.d/homebridge-mcp
		run "$BIN" -version
		verdict "Binary root-owned 0755, settings file root 0600, sudoers file 0440" "owners and modes as listed"
		run visudo -cf /etc/sudoers.d/homebridge-mcp
		auto_verdict "visudo accepts the sudoers rule" $([ $? -eq 0 ] && echo 1 || echo 0)
		run systemd-analyze verify /etc/systemd/system/homebridge-mcp.service
		auto_verdict "systemd-analyze accepts the unit" $([ $? -eq 0 ] && echo 1 || echo 0)
	fi

	step "The service is running"
	if ask "service running"; then
		run systemctl is-active homebridge-mcp
		auto_verdict "homebridge-mcp.service is active" $(server_up && echo 1 || echo 0)
		run journalctl -u homebridge-mcp -n 30 --no-pager
		verdict "Startup log is clean" "it logged in to the Homebridge UI through the helper and started the recorder, with no errors"
		run ls -l "$DATA_DIR"
		verdict "Data directory and tokens.json belong to $SVC_USER, tokens.json is 0600"
	fi

	step "The helper works inside the unit's sandbox"
	say "  Runs mint-ui-token in a transient unit with the same protections as homebridge-mcp.service."
	if ask "helper in sandbox"; then
		run_quiet systemd-run --wait --pipe --quiet -p User="$SVC_USER" -p PrivateTmp=yes \
			-p ProtectKernelTunables=yes -p ProtectControlGroups=yes \
			sudo -n "$BIN" helper mint-ui-token
		auto_verdict "sudo and the helper work under the unit's protections" $([ $? -eq 0 ] && [ -s "$WORK/quiet" ] && echo 1 || echo 0)
	fi

	step "The sudoers rule allows nothing else"
	if ask "sudoers scope"; then
		run sudo -u "$SVC_USER" sudo -n /bin/true
		auto_verdict "sudo refuses /bin/true for $SVC_USER" $([ $? -ne 0 ] && echo 1 || echo 0)
		run sudo -u "$SVC_USER" sudo -n "$BIN" helper apt-install-homebridge '1.0;id'
		auto_verdict "the helper refuses a bad version argument" $([ $? -ne 0 ] && ! grep -q 'uid=' "$WORK/out" && echo 1 || echo 0)
	fi

	step "The server offers host operations"
	if ask "host operations offered" && ensure_token; then
		tool get_node_status
		local kind reason
		kind=$(structured '.install.kind')
		reason=$(structured '[.install | to_entries[] | select(.key | endswith("UnsupportedReason")) | .value] | join("; ")')
		auto_verdict "get_node_status: install kind apt, no unsupported reason" \
			$([ "$kind" = apt ] && [ -z "$reason" ] && echo 1 || echo 0) "kind=$kind${reason:+, $reason}"
	fi
}

install_server() {
	[ -f "$NEW_BINARY" ] || die "$NEW_BINARY not found"
	[ -d "$DEPLOY_DIR" ] || die "deploy files not found in $DEPLOY_DIR (run the script from a checkout of the repository)"
	id "$SVC_USER" >/dev/null 2>&1 ||
		run useradd --system --home "$DATA_DIR" --create-home --shell /usr/sbin/nologin "$SVC_USER"
	run install -o root -g root -m 0755 "$NEW_BINARY" "$BIN"
	run install -o root -g root -m 0644 "$DEPLOY_DIR/homebridge-mcp.service" /etc/systemd/system/homebridge-mcp.service
	if [ -f /etc/default/homebridge-mcp ]; then
		info "keeping the existing /etc/default/homebridge-mcp"
	else
		run install -o root -g root -m 0600 "$DEPLOY_DIR/homebridge-mcp.default" /etc/default/homebridge-mcp
	fi
	cp "$DEPLOY_DIR/homebridge-mcp.sudoers" "$WORK/sudoers"
	if visudo -cf "$WORK/sudoers" >/dev/null; then
		run install -o root -g root -m 0440 "$WORK/sudoers" /etc/sudoers.d/homebridge-mcp
	else
		die "the sudoers file in deploy/linux does not pass visudo; nothing installed there"
	fi
	ensure_token || die "could not add a token"
	run systemctl daemon-reload
	run systemctl enable --now homebridge-mcp
	sleep 3
	server_up || warn "the service is not active; see: journalctl -u homebridge-mcp -n 50"
}

section2() {
	title "2. Read-only checks"
	record ""
	record "## 2. Read-only checks"
	ensure_token || { warn "needs the server installed (section 1)"; return; }

	step "get_node_status against dpkg"
	if ask "get_node_status"; then
		local pkg
		pkg=$(dpkg-query -W -f='${Version}' homebridge)
		tool get_node_status
		say "  dpkg says: homebridge $pkg, node $(/opt/homebridge/bin/node -v)"
		auto_verdict "apt.installed matches dpkg exactly" \
			$([ "$(structured '.apt.installed // .install.aptPackageVersion')" = "$pkg" ] && echo 1 || echo 0) \
			"dpkg $pkg, server $(structured '.apt.installed // .install.aptPackageVersion')"
		record "- package version format: \`$pkg\`"
		verdict "nodeVersion and homebridgeVersion match the host"
	fi

	step "check_upgrade for Homebridge and Node.js"
	if ask "check_upgrade"; then
		tool check_upgrade '{"target":"homebridge"}'
		show_apt_releases
		verdict "Homebridge preflight: method apt, package.from is the installed package, aptReleases filled" \
			"spot-check two releases against https://github.com/homebridge/homebridge-apt-pkg/releases"
		tool check_upgrade '{"target":"node"}'
		verdict "Node.js preflight: names the package that brings the target, incompatiblePlugins makes sense"
	fi

	step "No job is running"
	if ask "list_jobs"; then
		tool list_jobs
		auto_verdict "no running job" $([ "$(structured '[.jobs[]? | select(.status=="running")] | length')" = 0 ] && echo 1 || echo 0)
	fi
}

# show_apt_releases prints the table of apt package versions from the last
# check_upgrade result.
show_apt_releases() {
	local rows
	rows=$(structured '.upgrade.aptReleases[]? | "\(.version)\tNode.js \(.node)\tHomebridge \(.homebridge)\tUI \(.ui)"' | head -n 15)
	if [ -n "$rows" ]; then
		say "  ${B}apt package versions (newest first):${RST}"
		printf '%s\n' "$rows" | sed 's/^/    /'
	fi
}

section3() {
	title "3. Snapshot and restore of /opt/homebridge"
	record ""
	record "## 3. Snapshot and restore"

	step "Take a snapshot (timed)"
	info "Needs free space for /opt/homebridge plus 100 MiB. Homebridge keeps running."
	if ask "apt-snapshot"; then
		run du -sh /opt/homebridge
		run sudo -u "$SVC_USER" sudo -n "$BIN" helper apt-snapshot
		auto_verdict "apt-snapshot succeeded" $([ $? -eq 0 ] && echo 1 || echo 0)
		run ls -la "$SNAP_DIR"
		verdict "Snapshot directory root-owned 0700, archive named opt-homebridge-<pkgver>-<unix>.tar.gz" \
			"note the time taken and the archive size in the note"
	fi

	step "Only the newest two snapshots are kept"
	if ask "snapshot pruning"; then
		run sudo -u "$SVC_USER" sudo -n "$BIN" helper apt-snapshot
		run sudo -u "$SVC_USER" sudo -n "$BIN" helper apt-snapshot
		local n
		n=$(find "$SNAP_DIR" -maxdepth 1 -name 'opt-homebridge-*.tar.gz' | wc -l)
		run ls -la "$SNAP_DIR"
		auto_verdict "two snapshots kept after three" $([ "$n" -eq 2 ] && echo 1 || echo 0) "$n archives"
	fi

	step "Restore the newest snapshot"
	say "  Stops Homebridge, swaps /opt/homebridge for the snapshot, holds the package, starts Homebridge."
	if risky "stops Homebridge for a minute or two and replaces /opt/homebridge with the newest snapshot" "apt-restore"; then
		local id before_node before_owner
		id=$(find "$SNAP_DIR" -maxdepth 1 -name 'opt-homebridge-*.tar.gz' -printf '%T@ %f\n' | sort -n | tail -n1 | cut -d' ' -f2 | sed 's/\.tar\.gz$//')
		[ -n "$id" ] || { warn "no snapshot to restore"; return; }
		before_node=$(/opt/homebridge/bin/node -v)
		before_owner=$(stat -c '%U:%G %a' /opt/homebridge)
		run sudo -u "$SVC_USER" sudo -n "$BIN" helper apt-restore "$id"
		auto_verdict "apt-restore succeeded" $([ $? -eq 0 ] && echo 1 || echo 0) "snapshot $id"
		run /opt/homebridge/bin/node -v
		auto_verdict "same Node.js after restore" $([ "$(/opt/homebridge/bin/node -v)" = "$before_node" ] && echo 1 || echo 0)
		auto_verdict "same owner and mode of /opt/homebridge" \
			$([ "$(stat -c '%U:%G %a' /opt/homebridge)" = "$before_owner" ] && echo 1 || echo 0) "$(stat -c '%U:%G %a' /opt/homebridge)"
		run apt-mark showhold
		auto_verdict "homebridge is held" $(apt-mark showhold | grep -qx homebridge && echo 1 || echo 0)
		sleep 10
		run systemctl is-active homebridge
		auto_verdict "Homebridge is running" $(systemctl is-active --quiet homebridge && echo 1 || echo 0)
		verdict "The Homebridge UI loads and accessories work" "open the UI and toggle one accessory"

		step "Remove the hold the restore left"
		if ask "apt-mark unhold"; then run apt-mark unhold homebridge; fi
	fi
}

section4() {
	title "4. update_homebridge (down and back up)"
	record ""
	record "## 4. update_homebridge"
	ensure_token || { warn "needs the server installed (section 1)"; return; }

	local current older
	current=$(dpkg-query -W -f='${Version}' homebridge)
	mcp_call check_upgrade '{"target":"homebridge"}' >/dev/null
	show_apt_releases
	say "  Installed: $current. Pick a version one or two releases older that brings the same Node.js major."
	read -r -p "  Older package version to test with (Enter to skip this section): " older
	[ -n "$older" ] || { record "- SKIPPED section 4: no version chosen"; return; }
	record "- installed $current, testing with $older"

	step "Dry run of the downgrade"
	if ask "dry run"; then
		tool update_homebridge "{\"version\":\"$older\",\"dryRun\":true}"
		verdict "Dry run lists the package change, what it brings and how it rolls back; nothing changed"
	fi

	step "Downgrade to $older"
	if risky "installs homebridge=$older with apt (Homebridge restarts)" "downgrade"; then
		local start=$SECONDS
		tool update_homebridge "{\"version\":\"$older\"}"
		wait_job
		record "- downgrade took $((SECONDS - start))s"
		run dpkg-query -W -f='${Version}\n' homebridge
		auto_verdict "package is now $older" $([ "$(dpkg-query -W -f='${Version}' homebridge)" = "$older" ] && echo 1 || echo 0)
		auto_verdict "homebridge is held" $(apt-mark showhold | grep -qx homebridge && echo 1 || echo 0)
		run ls -l /etc/default/homebridge
		verdict "/etc/default/homebridge and other config files unchanged (--force-confold)"
		tool list_child_bridges
		verdict "Child bridges are back and accessories respond"
	fi

	step "Unattended upgrades leave the held package alone"
	if ask "unattended-upgrade dry run"; then
		if command -v unattended-upgrade >/dev/null; then
			run unattended-upgrade --dry-run -d
			auto_verdict "unattended-upgrade would not touch homebridge" \
				$(grep -Eiq 'Packages that will be upgraded:.*\bhomebridge\b' "$WORK/out" && echo 0 || echo 1)
		else
			record "- SKIPPED unattended-upgrades not installed"
			info "unattended-upgrades is not installed"
		fi
	fi

	step "Upgrade back to the newest package"
	if risky "installs the newest homebridge package with apt (Homebridge restarts)" "upgrade back"; then
		local start=$SECONDS
		tool update_homebridge '{}'
		wait_job
		record "- upgrade took $((SECONDS - start))s"
		run dpkg-query -W -f='${Version}\n' homebridge
		auto_verdict "homebridge still held afterwards" $(apt-mark showhold | grep -qx homebridge && echo 1 || echo 0)
		verdict "Back on the newest package, Homebridge healthy" "dpkg shows the newest version; accessories respond"
	fi

	step "Rollback when the health watch fails"
	say "  Start a downgrade, then stop Homebridge by hand while the job watches health:"
	say "    1. In another terminal, have ready: sudo systemctl stop homebridge"
	say "    2. Here, the script starts update_homebridge to $older."
	say "    3. When the output reaches the health watch (Homebridge restarted), run the stop command."
	if risky "downgrades homebridge, and you stop Homebridge during the health watch to force a rollback" "rollback test"; then
		tool update_homebridge "{\"version\":\"$older\"}"
		wait_job
		auto_verdict "the job rolled back" $([ "$(structured '.status')" = rolled_back ] && echo 1 || echo 0) "status $(structured '.status')"
		run dpkg-query -W -f='${Version}\n' homebridge
		run systemctl is-active homebridge
		verdict "After rollback: the previous package, Homebridge running" "note how long the rollback took"
	fi
}

section5() {
	title "5. upgrade_node and rebuild_plugins"
	record ""
	record "## 5. upgrade_node and rebuild_plugins"
	ensure_token || { warn "needs the server installed (section 1)"; return; }

	local from target
	from=$(/opt/homebridge/bin/node -v)
	mcp_call check_upgrade '{"target":"node"}' >/dev/null
	show_apt_releases
	say "  Node.js now: $from. Pick a Node.js major (for example 24) that a newer package brings."
	read -r -p "  Node.js version to move to (Enter to skip): " target
	if [ -n "$target" ]; then
		record "- Node.js $from, target $target"

		step "Dry run"
		if ask "upgrade_node dry run"; then
			tool upgrade_node "{\"version\":\"$target\",\"dryRun\":true}"
			verdict "Every plugin's compatibility listed, and the package version it would install"
		fi

		step "Move Node.js to $target"
		if risky "changes the homebridge package to one with Node.js $target, rebuilds plugins, restarts Homebridge" "upgrade_node"; then
			local start=$SECONDS
			tool upgrade_node "{\"version\":\"$target\"}"
			wait_job
			record "- upgrade_node took $((SECONDS - start))s"
			run /opt/homebridge/bin/node -v
			verdict "Node.js is now $target" "$(/opt/homebridge/bin/node -v)"
			run bash -c "find $HB_STORAGE/node_modules -not -user homebridge | head -n 20"
			auto_verdict "every file in $HB_STORAGE/node_modules owned by homebridge" $([ ! -s "$WORK/out" ] && echo 1 || echo 0)
			tool search_logs '{"query":"NODE_MODULE_VERSION"}'
			verdict "No NODE_MODULE_VERSION errors in the log"
		fi
	else
		record "- SKIPPED upgrade_node: no version chosen"
	fi

	step "rebuild_plugins (all)"
	if risky "rebuilds every plugin's native modules and restarts Homebridge" "rebuild_plugins"; then
		tool rebuild_plugins '{}'
		wait_job
		verdict "Rebuild finished, Homebridge healthy"
	fi

	step "rebuild_plugins for one plugin"
	local p
	read -r -p "  A plugin with native modules to rebuild alone (Enter to skip): " p
	if [ -n "$p" ] && risky "rebuilds $p and restarts Homebridge" "rebuild_plugins $p"; then
		tool rebuild_plugins "{\"name\":\"$p\"}"
		wait_job
		verdict "Rebuild of $p finished, Homebridge healthy"
	fi

	if [ -n "$target" ]; then
		step "Move Node.js back to $from (optional)"
		if risky "changes Node.js back to ${from#v}" "move Node.js back"; then
			tool upgrade_node "{\"version\":\"${from#v}\"}"
			wait_job
			run /opt/homebridge/bin/node -v
		fi
	fi
}

section6() {
	title "6. Snapshots survive cleanup"
	record ""
	record "## 6. Snapshots survive cleanup"
	step "Nothing prunes $SNAP_DIR"
	if ask "cleanup rules"; then
		run bash -c "grep -rn /var/backups /etc/cron.daily /etc/tmpfiles.d /usr/lib/tmpfiles.d 2>/dev/null || true"
		run bash -c "systemd-tmpfiles --cat-config 2>/dev/null | grep -n backups || true"
		auto_verdict "no cleanup rule mentions homebridge-mcp" $(grep -q homebridge-mcp "$WORK/out" && echo 0 || echo 1)
		run ls -la "$SNAP_DIR"
		say "  Check again after the next daily cron run: the snapshots must still be there."
		record "- checked on $(date -I); re-check after the next daily run"
	fi
}

section9() {
	title "9. Homebridge UI settings and the security audit"
	record ""
	record "## 9. UI settings and audit"
	ensure_token || { warn "needs the server installed (section 1)"; return; }

	step "GET /api/auth/settings as the server's user"
	if ask "auth settings"; then
		local ui
		ui=$(mint_ui_token)
		[ -n "$ui" ] || { warn "could not mint a Homebridge UI token"; return; }
		printf '%s  $ curl -H "Authorization: Bearer <token>" %s/api/auth/settings%s\n' "$DIM" "$UI_URL" "$RST"
		curl -sS -H "Authorization: Bearer $ui" "$UI_URL/api/auth/settings" |
			jq 'walk(if type == "object" then with_entries(if (.key | test("secret|password|token|key"; "i")) then .value = "(hidden)" else . end) else . end)' >"$WORK/settings"
		sed 's/^/    /' "$WORK/settings"
		record "\`GET /api/auth/settings\` (values of secret-named keys hidden):"
		record_output "$WORK/settings"
		verdict "The settings run_security_audit reads are present under the names it uses" "terminal access, auth mode, insecure mode, the UI's host"
	fi

	step "run_security_audit"
	if ask "security audit"; then
		tool run_security_audit
		auto_verdict "no check skipped" $([ "$(structured '.skipped | length')" = 0 ] && echo 1 || echo 0) "$(structured '.skipped | tostring')"
		verdict "Every finding matches the real setup"
	fi

	step "The terminal finding follows the UI setting"
	say "  In the Homebridge UI, turn on the terminal (Settings, Terminal)."
	if ask "terminal finding"; then
		pause
		tool run_security_audit '{"checkVulnerabilities":false}'
		auto_verdict "ui-terminal reported with the terminal on" $([ "$(structured '[.findings[]? | select(.check=="ui-terminal")] | length')" -gt 0 ] && echo 1 || echo 0)
		say "  Turn the terminal off again."
		pause
	fi
}

section10() {
	title "10. Real notification services"
	record ""
	record "## 10. Notification services"
	ensure_token || { warn "needs the server installed (section 1)"; return; }
	say "  For each service you have an account with: the script saves the channel, sends a test,"
	say "  you check what arrived, then it sends with a wrong credential to check the error, and"
	say "  saves the right one again. Secrets you type are not shown or recorded."

	channel_ntfy
	channel_pushover
	channel_telegram
	channel_email
	channel_webhook
}

# secret prompts without echo.
secret() {
	local v
	read -r -s -p "  $1: " v
	printf '\n' >&2
	printf '%s' "$v"
}

# try_channel CHANNEL SETTINGS_JSON BAD_SETTINGS_JSON NAME WHAT_TO_CHECK
try_channel() {
	local ch="$1" good="$2" bad="$3" name="$4" check="$5"
	record ""
	record "### $name"
	say "  Saving the $ch channel and sending a test..."
	mcp_call set_notification_channel "{\"channel\":\"$ch\",\"settings\":$good,\"sendTest\":true}"
	local rc=$?
	structured '{test, note}' | sed 's/^/    /'
	auto_verdict "$name: test sent" $([ $rc -eq 0 ] && echo 1 || echo 0) "$(structured '.test | tostring' | head -c 300)"
	verdict "$name: message arrived and looks right" "$check"

	if [ -n "$bad" ]; then
		say "  Waiting 61 seconds (one test per minute), then sending with a wrong credential..."
		sleep 61
		mcp_call set_notification_channel "{\"channel\":\"$ch\",\"settings\":$bad,\"sendTest\":true}"
		rc=$?
		jq -r '.content[]? | select(.type=="text") | .text' "$WORK/result" | head -c 600 >"$WORK/err"
		sed 's/^/    /' "$WORK/err"
		printf '\n'
		record "error text with a wrong credential:"
		record_output "$WORK/err"
		auto_verdict "$name: wrong credential is an error" $([ $rc -ne 0 ] || structured '.test' | grep -q '"ok": *false' && echo 1 || echo 0)
		verdict "$name: the error explains the problem and contains no secret"
		say "  Saving the right settings again..."
		mcp_call set_notification_channel "{\"channel\":\"$ch\",\"settings\":$good}" >/dev/null ||
			warn "could not restore the channel; fix it with set_notification_channel"
	fi
}

channel_ntfy() {
	step "ntfy"
	local a url tok
	read -r -p "  Test ntfy? [y/N] " a
	[ "$a" = y ] || { record "- SKIPPED ntfy"; return; }
	read -r -p "  Topic URL (https://ntfy.sh/your-topic or self-hosted): " url
	tok=$(secret "Access token (Enter for none)")
	tok=${tok:-}
	try_channel ntfy "$(jq -cn --arg u "$url" --arg t "$tok" '{url:$u} + (if $t != "" then {token:$t} else {} end)')" \
		"$(jq -cn --arg u "$url" '{url:$u, token:"tk_wrongwrongwrongwrongwrongwrong"}')" \
		"ntfy" "title and tags show correctly, including non-ASCII text"
}

channel_pushover() {
	step "Pushover"
	local a app user
	read -r -p "  Test Pushover? [y/N] " a
	[ "$a" = y ] || { record "- SKIPPED Pushover"; return; }
	app=$(secret "Application token")
	user=$(secret "User key")
	try_channel pushover "$(jq -cn --arg a "$app" --arg u "$user" '{appToken:$a, userKey:$u}')" \
		"$(jq -cn --arg a "$app" '{appToken:$a, userKey:"uQiRzpo4DXghDmr9QzzfQu27cmVRsG"}')" \
		"Pushover" "title and message as sent"
}

channel_telegram() {
	step "Telegram"
	local a bot chat
	read -r -p "  Test Telegram? [y/N] " a
	[ "$a" = y ] || { record "- SKIPPED Telegram"; return; }
	bot=$(secret "Bot token")
	read -r -p "  Chat id (a number; negative for a group): " chat
	record "- Telegram chat id is $([ "${chat#-}" != "$chat" ] && echo "negative (group)" || echo "positive (user)")"
	try_channel telegram "$(jq -cn --arg b "$bot" --arg c "$chat" '{botToken:$b, chatId:$c}')" \
		"$(jq -cn --arg b "$bot" '{botToken:$b, chatId:"1"}')" \
		"Telegram" "the message arrives in the chat"
	read -r -p "  Also test a group chat id? Enter it, or Enter to skip: " chat
	[ -n "$chat" ] && sleep 61 && try_channel telegram "$(jq -cn --arg b "$bot" --arg c "$chat" '{botToken:$b, chatId:$c}')" "" \
		"Telegram (group)" "the message arrives in the group"
}

channel_email() {
	step "Email"
	local a host from to user pass port
	read -r -p "  Test email? [y/N] " a
	[ "$a" = y ] || { record "- SKIPPED email"; return; }
	read -r -p "  SMTP host (for example smtp.fastmail.com): " host
	read -r -p "  From address: " from
	read -r -p "  To address: " to
	read -r -p "  Username: " user
	pass=$(secret "Password (an app password where the provider has them)")
	record "- email via $host"
	try_channel email "$(jq -cn --arg h "$host" --arg f "$from" --arg t "$to" --arg u "$user" --arg p "$pass" \
		'{host:$h, port:"587", tls:"starttls", from:$f, to:$t, username:$u, password:$p}')" \
		"$(jq -cn --arg h "$host" --arg f "$from" --arg t "$to" --arg u "$user" \
			'{host:$h, port:"587", tls:"starttls", from:$f, to:$t, username:$u, password:"wrong-password"}')" \
		"Email, port 587 STARTTLS" "subject and non-ASCII text right; long lines not broken by = signs; Message-ID uses the sender's domain"
	read -r -p "  Port for implicit TLS (Enter for 465, s to skip): " port
	if [ "$port" != s ]; then
		sleep 61
		try_channel email "$(jq -cn --arg h "$host" --arg f "$from" --arg t "$to" --arg u "$user" --arg p "$pass" --arg port "${port:-465}" \
			'{host:$h, port:$port, tls:"tls", from:$f, to:$t, username:$u, password:$p}')" "" \
			"Email, implicit TLS" "delivered"
	fi
	say "  Last: a server or port without STARTTLS must be refused."
	read -r -p "  Host:port without STARTTLS to try (Enter to skip, for example a local relay on 25): " a
	if [ -n "$a" ]; then
		sleep 61
		mcp_call set_notification_channel "$(jq -cn --arg h "${a%:*}" --arg port "${a##*:}" --arg f "$from" --arg t "$to" \
			'{channel:"email", settings:{host:$h, port:$port, tls:"starttls", from:$f, to:$t}, sendTest:true}')"
		jq -r '.content[]? | select(.type=="text") | .text' "$WORK/result" | head -c 400 >"$WORK/err"
		sed 's/^/    /' "$WORK/err"
		printf '\n'
		auto_verdict "Email: refuses to send without STARTTLS" $(grep -q STARTTLS "$WORK/err" && echo 1 || echo 0)
		mcp_call set_notification_channel "$(jq -cn --arg h "$host" --arg f "$from" --arg t "$to" --arg u "$user" --arg p "$pass" \
			'{channel:"email", settings:{host:$h, port:"587", tls:"starttls", from:$f, to:$t, username:$u, password:$p}}')" >/dev/null
	fi
}

channel_webhook() {
	step "Webhook"
	local a url
	read -r -p "  Test a webhook? [y/N] " a
	[ "$a" = y ] || { record "- SKIPPED webhook"; return; }
	say "  The URL must be https, or http to this machine. Easiest: in another terminal on this"
	say "  machine run:  nc -l 9000   and use http://127.0.0.1:9000/ here."
	read -r -p "  URL: " url
	try_channel webhook "$(jq -cn --arg u "$url" '{url:$u, secretHeader:"X-Verify: hello"}')" "" \
		"Webhook" "a JSON body arrives with the header X-Verify: hello"
}

section11() {
	title "11. Watchdog and metrics"
	record ""
	record "## 11. Watchdog and metrics"
	ensure_token || { warn "needs the server installed (section 1)"; return; }

	step "homebridge_down alert"
	say "  Stops Homebridge for 3 minutes. Expect one alert on every channel after about 2 minutes."
	if risky "stops Homebridge (and every accessory) for 3 minutes" "homebridge_down"; then
		tool set_alert_rule '{"rule":"homebridge_down","enabled":true}'
		local t0
		t0=$(date +%T)
		run systemctl stop homebridge
		for s in $(seq 180 -10 10); do
			printf '\r  Homebridge stopped; starting it again in %3ss ' "$s"
			sleep 10
		done
		printf '\n'
		tool list_alerts
		auto_verdict "a homebridge_down alert is active" $([ "$(structured '[.active[]? | select(.rule=="homebridge_down")] | length')" -gt 0 ] && echo 1 || echo 0)
		run systemctl start homebridge
		say "  Waiting 2 minutes for recovery..."
		sleep 120
		tool list_alerts
		auto_verdict "the alert cleared after Homebridge came back" $([ "$(structured '[.active[]? | select(.rule=="homebridge_down")] | length')" = 0 ] && echo 1 || echo 0)
		record "- stopped at $t0, started at $(date +%T)"
		verdict "Exactly one alert arrived on each channel, and a recovery if your channels show one"
	fi

	step "low_disk alert"
	local pct
	pct=$(df --output=pcent "$HB_STORAGE" | tail -n1 | tr -dc 0-9)
	pct=$((100 - pct)) # percent free
	say "  $pct% free on $HB_STORAGE. The rule fires below the threshold; setting it to $((pct + 1))."
	if ask "low_disk"; then
		tool set_alert_rule "{\"rule\":\"low_disk\",\"enabled\":true,\"threshold\":$((pct + 1))}"
		say "  Waiting 3 minutes for the next host sample..."
		sleep 180
		tool list_alerts
		auto_verdict "a low_disk alert is active" $([ "$(structured '[.active[]? | select(.rule=="low_disk")] | length')" -gt 0 ] && echo 1 || echo 0)
		verdict "The low_disk notification arrived"

		step "Quiet hours hold notifications back"
		local now end
		now=$(date +%H:%M)
		end=$(date -d '+2 hours' +%H:%M)
		tool set_alert_rule "{\"rule\":\"low_disk\",\"threshold\":10}"
		sleep 90
		tool set_alert_rule "{\"rule\":\"low_disk\",\"threshold\":$((pct + 1)),\"cooldownMinutes\":0,\"quietHours\":{\"start\":\"$now\",\"end\":\"$end\"}}"
		say "  Waiting 3 minutes..."
		sleep 180
		tool list_alerts
		verdict "The alert is listed (held: quiet hours) but no notification arrived"
		say "  Putting low_disk back to its defaults."
		tool set_alert_rule '{"rule":"low_disk","threshold":10,"cooldownMinutes":60,"clearQuietHours":true}'
	fi

	step "Prometheus /metrics"
	local base="${MCP_URL%/mcp}"
	if ! grep -Eq '^HOMEBRIDGE_MCP_METRICS=(1|true|yes)' /etc/default/homebridge-mcp 2>/dev/null; then
		say "  Metrics are off. Turning them on adds HOMEBRIDGE_MCP_METRICS=true and restarts the server."
		if risky "edits /etc/default/homebridge-mcp and restarts homebridge-mcp" "enable metrics"; then
			echo 'HOMEBRIDGE_MCP_METRICS=true' >>/etc/default/homebridge-mcp
			run systemctl restart homebridge-mcp
			sleep 3
			SESSION=""
		else
			return
		fi
	fi
	if ask "metrics"; then
		local code
		code=$(curl -s -o /dev/null -w '%{http_code}' "$base/metrics")
		auto_verdict "/metrics without a token is 401" $([ "$code" = 401 ] && echo 1 || echo 0) "HTTP $code"
		curl -s -H "Authorization: Bearer $TOKEN" "$base/metrics" >"$WORK/metrics"
		grep -E '^homebridge_(up|child_bridge_[a-z_]+|mcp_scrape_ok|mcp_recorder_[a-z_]+)' "$WORK/metrics" | head -n 40 >"$WORK/m2"
		sed 's/^/    /' "$WORK/m2"
		record "metrics (excerpt):"
		record_output "$WORK/m2"
		auto_verdict "/metrics with the token answers" $(grep -q '^homebridge_up ' "$WORK/metrics" && echo 1 || echo 0)
		verdict "Values match get_homebridge_status and list_child_bridges"
		say "  Optional: add a Prometheus scrape job with this bearer token and check the target is up."
	fi
}

# ── Main ────────────────────────────────────────────────────────────

usage() {
	sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'
	exit 0
}

main() {
	case "${1:-}" in
	-h | --help) usage ;;
	call)
		need_root
		need_tools
		trap finish EXIT
		ensure_token || die "no token: install the server first, or set HOMEBRIDGE_MCP_TOKEN"
		RESULTS=/dev/null
		mcp_call "${2:?tool name}" "${3:-}"
		result_view
		finish
		;;
	--binary)
		NEW_BINARY="${2:?path to the homebridge-mcp binary}"
		;;
	"") ;;
	*) die "unknown argument $1 (see --help)" ;;
	esac

	need_root
	need_tools
	[ -x /opt/homebridge/bin/node ] || warn "/opt/homebridge/bin/node not found: this script is for the homebridge apt package"
	trap finish EXIT INT

	if [ ! -f "$RESULTS" ]; then
		{
			echo "# Verification results: $(hostname -s)"
			echo ""
			echo "Started $(date -Iseconds) with $(basename "$0"). See docs/verification.md."
		} >"$RESULTS"
	else
		record ""
		record "---"
		record "Continued $(date -Iseconds)."
	fi

	title "homebridge-mcp host verification"
	say "Results go to: $RESULTS"
	say "Each step shows what it runs. Steps that change the host ask you to type yes."

	while :; do
		say ""
		say "${B}Sections${RST}"
		say "  0  Before you start (backup, starting state)"
		say "  1  Deploy and helper checks"
		say "  2  Read-only checks"
		say "  3  Snapshot and restore              ${YEL}(changes the host)${RST}"
		say "  4  update_homebridge down and up      ${YEL}(changes the host)${RST}"
		say "  5  upgrade_node and rebuild_plugins   ${YEL}(changes the host)${RST}"
		say "  6  Snapshots survive cleanup"
		say "  9  UI settings and security audit"
		say "  10 Real notification services"
		say "  11 Watchdog and metrics              ${YEL}(stops Homebridge for 3 minutes)${RST}"
		say "  a  All of them in order    q  Quit"
		read -r -p "Choose: " c
		case "$c" in
		0 | 1 | 2 | 3 | 4 | 5 | 6 | 9 | 10 | 11) "section$c" ;;
		a | A) for s in 0 1 2 3 4 5 6 9 10 11; do "section$s"; done ;;
		q | Q) finish ;;
		esac
	done
}

# Sourcing the script (for testing its functions) does not run it.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
	main "$@"
fi
