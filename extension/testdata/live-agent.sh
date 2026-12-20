#!/usr/bin/env bash
# Opt-in live check: real daemon, real Helium with the unpacked fazai extension, and a real
# logged-in agent turn on a harmless loopback fixture.
#
# ONLY the orchestrator runs this, inside an isolated nested niri, never on the real desktop:
#   wlnest up -n fazai-browser-test
#   eval "$(wlnest env -n fazai-browser-test)"
#   FAZAI_LIVE_BROWSER=1 extension/testdata/live-agent.sh /abs/fazai /abs/helium
#
# Required environment:
#   FAZAI_LIVE_BROWSER=1
#   WAYLAND_DISPLAY, NIRI_SOCKET  from the nested niri (non-empty)
# Arguments (both absolute executable paths):
#   $1  integrated fazai binary
#   $2  Helium executable
#
# The script keeps HOME so the selected agent CLI uses its own login, but puts fazai's config,
# state, socket, Helium profile and all logs under a fresh directory in /tmp/p2-web. It never
# auto-approves consequential steps: a pending approval is printed for the orchestrator and the
# script keeps waiting, bounded, for it to be answered elsewhere.

set -euo pipefail

usage() {
  cat <<'EOF'
usage: FAZAI_LIVE_BROWSER=1 live-agent.sh <absolute-fazai-binary> <absolute-helium-executable>

Runs inside a nested niri with WAYLAND_DISPLAY and NIRI_SOCKET set. Refuses otherwise.
EOF
}

if [ "${FAZAI_LIVE_BROWSER:-}" != "1" ]; then
  echo "refusing to run: set FAZAI_LIVE_BROWSER=1 (orchestrator-only live check, never the real desktop)" >&2
  exit 2
fi
if [ "$#" -ne 2 ]; then
  usage >&2
  exit 2
fi

FAZAI_BIN="$1"
HELIUM_BIN="$2"

if [ -z "${WAYLAND_DISPLAY:-}" ] || [ -z "${NIRI_SOCKET:-}" ]; then
  echo "refusing to run: WAYLAND_DISPLAY and NIRI_SOCKET must come from the nested niri" >&2
  exit 2
fi

case "$FAZAI_BIN" in
  /*) ;;
  *) echo "fazai binary must be an absolute path: $FAZAI_BIN" >&2; exit 2 ;;
esac
case "$HELIUM_BIN" in
  /*) ;;
  *) echo "Helium executable must be an absolute path: $HELIUM_BIN" >&2; exit 2 ;;
esac
if [ ! -f "$FAZAI_BIN" ] || [ ! -x "$FAZAI_BIN" ]; then
  echo "fazai binary is missing or not executable: $FAZAI_BIN" >&2
  exit 2
fi
if [ ! -f "$HELIUM_BIN" ] || [ ! -x "$HELIUM_BIN" ]; then
  echo "Helium executable is missing or not executable: $HELIUM_BIN" >&2
  exit 2
fi

for tool in agent-browser mktemp python3 setsid timeout; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "missing required tool: $tool" >&2
    exit 2
  fi
done

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
EXT_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd -P)"
FIXTURE="$SCRIPT_DIR/fixture.html"
if [ ! -r "$FIXTURE" ]; then
  echo "missing fixture: $FIXTURE" >&2
  exit 2
fi
if [ ! -f "$EXT_DIR/manifest.json" ]; then
  echo "missing extension manifest: $EXT_DIR/manifest.json" >&2
  exit 2
fi

umask 077
mkdir -p /tmp/p2-web
RUN_DIR="$(mktemp -d /tmp/p2-web/live-agent.XXXXXX)"

CONFIG_HOME="$RUN_DIR/config"
STATE_HOME="$RUN_DIR/state"
CACHE_HOME="$RUN_DIR/cache"
DATA_HOME="$RUN_DIR/data"
PROFILE_DIR="$CONFIG_HOME/net.imput.helium"
SESSION="p2-web"
DAEMON_LOG="$RUN_DIR/daemon.log"
HTTP_LOG="$RUN_DIR/http.log"
HTTP_PORT_FILE="$RUN_DIR/http.port"
AGENT_BROWSER_LOG="$RUN_DIR/agent-browser.log"
AGENT_BROWSER_CLOSE_LOG="$RUN_DIR/agent-browser-close.log"
CTL_LOG="$RUN_DIR/ctl.log"
PENDING_LOG="$RUN_DIR/pending.log"
BROWSER_TOOLS_LOG="$RUN_DIR/browser-tools.txt"
INSTALL_LOG="$RUN_DIR/install.log"
RESULT_SHOT="$RUN_DIR/screenshot.png"
PROMPT_VALUE="fazai phase 2"
EXPECTED_RESULT="Hello, $PROMPT_VALUE"
CONNECT_TIMEOUT="${FAZAI_LIVE_CONNECT_TIMEOUT:-45}"
TURN_TIMEOUT="${FAZAI_LIVE_TURN_TIMEOUT:-300}"

if ! [[ "$CONNECT_TIMEOUT" =~ ^[1-9][0-9]*$ ]]; then
  echo "FAZAI_LIVE_CONNECT_TIMEOUT must be a positive whole number of seconds" >&2
  exit 2
fi
if ! [[ "$TURN_TIMEOUT" =~ ^[1-9][0-9]*$ ]]; then
  echo "FAZAI_LIVE_TURN_TIMEOUT must be a positive whole number of seconds" >&2
  exit 2
fi

DAEMON_PID=""
DAEMON_PGID=""
DAEMON_START=""
HTTP_PID=""
HTTP_PGID=""
HTTP_START=""
OWN_AGENT_BROWSER=0
CLEANED=0

now_ms() {
  date +%s%3N
}

# proc_stat_fields prints "state pgrp sid starttime" for pid. starttime identifies this exact
# process incarnation, so a recycled PID is never mistaken for one we started.
proc_stat_fields() {
  local pid="$1"
  local raw
  raw="$(cat "/proc/$pid/stat" 2>/dev/null)" || return 1
  raw="${raw##*) }"
  # shellcheck disable=SC2086
  set -- $raw
  [ "$#" -ge 20 ] || return 1
  printf '%s %s %s %s\n' "$1" "$3" "$4" "${20}"
}

capture_process_identity() {
  local pid="$1"
  local info state pgrp sid start
  info="$(proc_stat_fields "$pid")" || return 1
  read -r state pgrp sid start <<<"$info"
  [ "$state" != "Z" ] || return 1
  [ "$pgrp" = "$pid" ] || return 1
  [ "$sid" = "$pid" ] || return 1
  printf '%s %s\n' "$pgrp" "$start"
}

wait_process_identity() {
  local pid="$1"
  local deadline=$(( $(now_ms) + 3000 ))
  local ident=""
  [ -n "$pid" ] || return 1
  while [ "$(now_ms)" -lt "$deadline" ]; do
    if ident="$(capture_process_identity "$pid")"; then
      printf '%s\n' "$ident"
      return 0
    fi
    if [ ! -e "/proc/$pid/stat" ]; then
      return 1
    fi
    sleep 0.05
  done
  return 1
}

verified_group_alive() {
  local pid="$1"
  local want_pgid="$2"
  local want_start="$3"
  local info state pgrp sid start
  [ -n "$pid" ] && [ -n "$want_pgid" ] && [ -n "$want_start" ] || return 1
  [ "$want_pgid" = "$pid" ] || return 1
  info="$(proc_stat_fields "$pid")" || return 1
  read -r state pgrp sid start <<<"$info"
  [ "$state" != "Z" ] &&
    [ "$pgrp" = "$want_pgid" ] &&
    [ "$sid" = "$want_pgid" ] &&
    [ "$start" = "$want_start" ]
}

stop_group() {
  local pid="$1"
  local pgid="$2"
  local start="$3"
  local i=0
  [ -n "$pid" ] && [ -n "$pgid" ] && [ -n "$start" ] || return 0
  if verified_group_alive "$pid" "$pgid" "$start"; then
    kill -TERM -- "-$pgid" 2>/dev/null || true
    while [ "$i" -lt 50 ] && verified_group_alive "$pid" "$pgid" "$start"; do
      sleep 0.1
      i=$((i + 1))
    done
    if verified_group_alive "$pid" "$pgid" "$start"; then
      kill -KILL -- "-$pgid" 2>/dev/null || true
    fi
  fi
  wait "$pid" 2>/dev/null || true
}

# session_state returns 0 when session p2-web is active, 1 when inactive, 2 when unknown.
session_state() {
  local info
  info="$(timeout --kill-after=2 10 agent-browser --session "$SESSION" session info --json 2>/dev/null)" || return 2
  [ -n "$info" ] || return 2
  printf '%s' "$info" | python3 -c '
import json, sys
try:
    d = json.load(sys.stdin).get("data") or {}
    sys.exit(0 if d.get("active") else 1)
except Exception:
    sys.exit(2)
' 2>/dev/null
}

cleanup() {
  local rc=$?
  local close_state=0
  local msg
  local i=0
  if [ "$CLEANED" = 1 ]; then
    return
  fi
  CLEANED=1
  trap - EXIT INT TERM HUP
  set +e

  # Close only the browser session started by this script. Never signal a raw pid read from
  # session info: that pid could be gone and reused. If close does not converge, report it.
  if [ "$OWN_AGENT_BROWSER" = 1 ]; then
    timeout --kill-after=3 20 agent-browser --session "$SESSION" close >>"$AGENT_BROWSER_CLOSE_LOG" 2>&1 || true
    while [ "$i" -lt 20 ]; do
      close_state=0
      session_state || close_state=$?
      [ "$close_state" = 1 ] && break
      sleep 0.1
      i=$((i + 1))
    done
    if [ "$close_state" != 1 ]; then
      if [ "$close_state" = 0 ]; then
        msg="agent-browser session $SESSION is still active after close; not killing a pid blindly"
      else
        msg="could not confirm agent-browser session $SESSION closed after close"
      fi
      printf 'cleanup: %s\n' "$msg" >>"$AGENT_BROWSER_CLOSE_LOG"
      printf 'cleanup: %s\n' "$msg" >&2
      if [ "$rc" = 0 ]; then
        rc=1
      fi
    fi
  fi

  stop_group "$DAEMON_PID" "$DAEMON_PGID" "$DAEMON_START"
  stop_group "$HTTP_PID" "$HTTP_PGID" "$HTTP_START"
  exit "$rc"
}

fail() {
  printf 'fazai live agent harness: FAIL: %s\n' "$*" >&2
  printf 'logs under: %s\n' "$RUN_DIR" >&2
  if [ -f "$DAEMON_LOG" ]; then
    printf '%s\n' '--- daemon.log tail ---' >&2
    tail -n 40 "$DAEMON_LOG" >&2 || true
  fi
  exit 1
}

# Trap cleanup is installed before the first background process is spawned.
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

export XDG_CONFIG_HOME="$CONFIG_HOME"
export XDG_STATE_HOME="$STATE_HOME"
export XDG_CACHE_HOME="$CACHE_HOME"
export XDG_DATA_HOME="$DATA_HOME"
export FAZAI_SOCKET="$RUN_DIR/fazai.sock"
export WAYLAND_DISPLAY
export NIRI_SOCKET
# Drop every inherited agent-browser override by variable name only (never log values):
# flags/config alone do not override env, and restore/state/extension/provider/autoconnect
# variables must not pull in a real browser profile. Then set fresh isolated values.
while IFS= read -r var; do
  case "$var" in
    AGENT_BROWSER_*) unset "$var" ;;
  esac
done < <(compgen -e)
AGENT_BROWSER_SOCKET_DIR="$RUN_DIR/ab"
mkdir -p "$AGENT_BROWSER_SOCKET_DIR"
chmod 700 "$AGENT_BROWSER_SOCKET_DIR"
export AGENT_BROWSER_SOCKET_DIR
NS_SUFFIX="${RUN_DIR##*/}"
NS_SUFFIX="${NS_SUFFIX//./-}"
export AGENT_BROWSER_NAMESPACE="p2-web-$NS_SUFFIX"
export AGENT_BROWSER_CONFIG="$RUN_DIR/agent-browser.json"
export AGENT_BROWSER_NO_XVFB=1
printf '{}\n' >"$RUN_DIR/agent-browser.json"

mkdir -p "$CONFIG_HOME/fazai" "$PROFILE_DIR" "$STATE_HOME" "$CACHE_HOME" "$DATA_HOME"
cat >"$CONFIG_HOME/fazai/settings.json" <<'JSON'
{
  "agent": "claude",
  "approvals": "consequential",
  "need_takeover": false
}
JSON
chmod 600 "$CONFIG_HOME/fazai/settings.json"

T0="$(now_ms)"
printf 'run_dir=%s\n' "$RUN_DIR"
printf 'fazai_socket=%s\n' "$FAZAI_SOCKET"
printf 'fazai=%s helium=%s\n' "$FAZAI_BIN" "$HELIUM_BIN"

# Loopback fixture server, bound on an ephemeral port and restricted to fixture.html.
setsid --wait timeout --foreground --signal=TERM --kill-after=5 900 python3 -u -c '
import http.server, sys
fixture = sys.argv[1]
class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path.split("?", 1)[0] != "/fixture.html":
            self.send_error(404)
            return
        with open(fixture, "rb") as f:
            body = f.read()
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, fmt, *args):
        sys.stderr.write("fixture: " + (fmt % args) + "\n")
server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
print(server.server_address[1], flush=True)
server.serve_forever()
' "$FIXTURE" >"$HTTP_PORT_FILE" 2>"$HTTP_LOG" &
HTTP_PID=$!
HTTP_IDENT="$(wait_process_identity "$HTTP_PID" || true)"
if [ -z "$HTTP_IDENT" ]; then
  fail "fixture HTTP server did not become its own process group"
fi
read -r HTTP_PGID HTTP_START <<<"$HTTP_IDENT"

PORT=""
HTTP_DEADLINE=$(( $(now_ms) + 10000 ))
while [ "$(now_ms)" -lt "$HTTP_DEADLINE" ]; do
  if ! kill -0 "$HTTP_PID" 2>/dev/null; then
    fail "fixture HTTP server exited before reporting a port"
  fi
  if [ -s "$HTTP_PORT_FILE" ]; then
    read -r PORT <"$HTTP_PORT_FILE" || true
    if [[ "$PORT" =~ ^[0-9]+$ ]] && [ "$PORT" -gt 0 ] && [ "$PORT" -lt 65536 ]; then
      break
    fi
    PORT=""
  fi
  sleep 0.1
done
if [ -z "$PORT" ]; then
  fail "fixture HTTP server did not report a port within 10s"
fi
FIXTURE_URL="http://127.0.0.1:$PORT/fixture.html"

# Register the native messaging host in the throwaway config root.
if ! timeout --kill-after=3 20 "$FAZAI_BIN" browser install --browser helium >"$INSTALL_LOG" 2>&1; then
  fail "fazai browser install --browser helium failed"
fi
MANIFEST="$PROFILE_DIR/NativeMessagingHosts/com.fazai.browser.json"
if [ ! -f "$MANIFEST" ]; then
  fail "native host manifest missing: $MANIFEST"
fi
if [ ! -x "$CONFIG_HOME/fazai/browser-host" ]; then
  fail "native host wrapper missing or not executable: $CONFIG_HOME/fazai/browser-host"
fi

# Real daemon, headless, on the throwaway socket and config/state directories.
T_DAEMON_START="$(now_ms)"
setsid --wait timeout --foreground --signal=TERM --kill-after=10 900 "$FAZAI_BIN" daemon --headless >"$DAEMON_LOG" 2>&1 &
DAEMON_PID=$!
DAEMON_IDENT="$(wait_process_identity "$DAEMON_PID" || true)"
if [ -z "$DAEMON_IDENT" ]; then
  fail "daemon did not become its own process group"
fi
read -r DAEMON_PGID DAEMON_START <<<"$DAEMON_IDENT"

status_is_ready() {
  local status="$1"
  printf '%s' "$status" | python3 -c '
import json, sys
try:
    s = json.load(sys.stdin)
    ok = isinstance(s, dict) and isinstance(s.get("state"), str) and bool(s["state"])
except Exception:
    ok = False
sys.exit(0 if ok else 1)
' 2>/dev/null
}

status_browser_value() {
  # Prints health.Browser; exits 0 only when the key is present and is a string.
  local status="$1"
  printf '%s' "$status" | python3 -c '
import json, sys
try:
    s = json.load(sys.stdin)
    h = s.get("health") or {}
    if "Browser" in h:
        v = h["Browser"]
    elif "browser" in h:
        v = h["browser"]
    else:
        sys.exit(1)
    if not isinstance(v, str):
        sys.exit(1)
    print(v)
except Exception:
    sys.exit(1)
' 2>/dev/null
}

DAEMON_READY=0
DAEMON_DEADLINE=$(( $(now_ms) + 30000 ))
while [ "$(now_ms)" -lt "$DAEMON_DEADLINE" ]; do
  if ! kill -0 "$DAEMON_PID" 2>/dev/null; then
    fail "daemon exited before answering ctl status"
  fi
  status="$(timeout --kill-after=2 5 "$FAZAI_BIN" ctl status 2>>"$CTL_LOG" || true)"
  if [ -n "$status" ] && status_is_ready "$status"; then
    DAEMON_READY=1
    break
  fi
  sleep 0.25
done
if [ "$DAEMON_READY" != 1 ]; then
  fail "daemon did not answer ctl status within 30s"
fi
T_DAEMON_READY="$(now_ms)"

# Wait for the initial disconnected browser health state so the later empty-value poll cannot
# pass on a zero-valued health struct before any probe ran.
SAW_DISCONNECTED=0
DISC_DEADLINE=$(( $(now_ms) + 20000 ))
while [ "$(now_ms)" -lt "$DISC_DEADLINE" ]; do
  if ! kill -0 "$DAEMON_PID" 2>/dev/null; then
    fail "daemon exited before reporting browser health"
  fi
  status="$(timeout --kill-after=2 5 "$FAZAI_BIN" ctl status 2>>"$CTL_LOG" || true)"
  if [ -n "$status" ]; then
    browser_health="$(status_browser_value "$status" || true)"
    if [ -n "$browser_health" ]; then
      SAW_DISCONNECTED=1
      break
    fi
  fi
  sleep 0.25
done
if [ "$SAW_DISCONNECTED" != 1 ]; then
  fail "health.Browser never reported the initial disconnected state within 20s"
fi
printf 'initial health.Browser: %s\n' "$browser_health"

# Never reuse or close an agent-browser session we did not start.
existing_state=0
session_state || existing_state=$?
case "$existing_state" in
  1) ;;
  0) fail "agent-browser session $SESSION is already active; close it before running the harness" ;;
  *) fail "could not inspect agent-browser session $SESSION state" ;;
esac

T_BROWSER_START="$(now_ms)"
OWN_AGENT_BROWSER=1
if ! timeout --kill-after=5 90 agent-browser \
  --session "$SESSION" \
  --headed \
  --executable-path "$HELIUM_BIN" \
  --profile "$PROFILE_DIR" \
  --extension "$EXT_DIR" \
  --args "--ozone-platform=wayland" \
  open "$FIXTURE_URL" >"$AGENT_BROWSER_LOG" 2>&1; then
  fail "agent-browser failed to open the fixture page with Helium"
fi

CONNECTED=0
CONNECT_DEADLINE=$(( $(now_ms) + CONNECT_TIMEOUT * 1000 ))
while [ "$(now_ms)" -lt "$CONNECT_DEADLINE" ]; do
  if ! kill -0 "$DAEMON_PID" 2>/dev/null; then
    fail "daemon exited while waiting for the browser extension to connect"
  fi
  status="$(timeout --kill-after=2 5 "$FAZAI_BIN" ctl status 2>>"$CTL_LOG" || true)"
  if [ -n "$status" ]; then
    if browser_health="$(status_browser_value "$status")" && [ -z "$browser_health" ]; then
      CONNECTED=1
      break
    fi
  fi
  sleep 0.25
done
if [ "$CONNECTED" != 1 ]; then
  fail "browser extension did not connect within ${CONNECT_TIMEOUT}s (health.Browser stayed non-empty)"
fi
T_BROWSER_CONNECTED="$(now_ms)"
printf 'browser extension connected (health.Browser empty)\n'

page_url="$(timeout --kill-after=2 20 agent-browser --session "$SESSION" get url 2>>"$AGENT_BROWSER_LOG" || true)"
if [ "$page_url" != "$FIXTURE_URL" ]; then
  fail "browser opened '$page_url', expected '$FIXTURE_URL'"
fi

PROMPT="Use only the fazai browser tools on the open local fixture page; do not use desktop or shell tools. Call browser_snapshot, fill the input labelled Name with exactly \"$PROMPT_VALUE\", click the Apply button, verify the page shows \"$EXPECTED_RESULT\" with a browser read tool (browser_snapshot or browser_text), then call browser_screenshot to capture the active tab. Reply with the text shown in #result."

T_TURN_START="$(now_ms)"
if ! timeout --kill-after=5 20 "$FAZAI_BIN" ctl ask "$PROMPT" >>"$CTL_LOG" 2>&1; then
  fail "fazai ctl ask failed"
fi

TURN_DONE=0
PENDING_SEEN=""
TURN_DEADLINE=$(( $(now_ms) + TURN_TIMEOUT * 1000 ))
while [ "$(now_ms)" -lt "$TURN_DEADLINE" ]; do
  if ! kill -0 "$DAEMON_PID" 2>/dev/null; then
    fail "daemon exited during the agent turn"
  fi
  status="$(timeout --kill-after=2 5 "$FAZAI_BIN" ctl status 2>>"$CTL_LOG" || true)"
  if [ -n "$status" ]; then
    parsed="$(printf '%s' "$status" | python3 -c '
import json, sys
try:
    s = json.load(sys.stdin)
    p = s.get("pending")
    print(s.get("state") or "-")
    print(json.dumps(p, separators=(",", ":"), sort_keys=True) if p else "-")
except Exception:
    pass
' 2>/dev/null || true)"
    if [ -n "$parsed" ] && [[ "$parsed" == *$'\n'* ]]; then
      state="${parsed%%$'\n'*}"
      pending="${parsed#*$'\n'}"
      if [ "$pending" != "-" ] && [ "$pending" != "$PENDING_SEEN" ]; then
        PENDING_SEEN="$pending"
        printf 'PENDING_APPROVAL: %s\n' "$pending" >>"$PENDING_LOG"
        printf 'PENDING_APPROVAL: %s\n' "$pending" >&2
      fi
      case "$state" in
        done)
          TURN_DONE=1
          break
          ;;
        error)
          fail "agent turn ended in state error"
          ;;
      esac
    fi
  fi
  sleep 0.5
done
if [ "$TURN_DONE" != 1 ]; then
  if [ -n "$PENDING_SEEN" ]; then
    fail "agent turn did not finish within ${TURN_TIMEOUT}s; approval was left pending for the orchestrator (not auto-approved)"
  fi
  fail "agent turn did not reach state done within ${TURN_TIMEOUT}s"
fi
T_TURN_END="$(now_ms)"

check_browser_steps() {
  python3 - "$DAEMON_LOG" <<'PY'
import json
import sys

ok_tools = []
failed = []
non_browser = {}
with open(sys.argv[1], "r", encoding="utf-8", errors="replace") as f:
    for line in f:
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            ev = json.loads(line)
        except json.JSONDecodeError:
            continue
        kind = ev.get("Kind")
        if kind not in ("step_started", "step_finished"):
            continue
        step = ev.get("Step") or {}
        tool = step.get("Tool")
        if not isinstance(tool, str) or not tool:
            continue
        if not tool.startswith("browser_"):
            non_browser.setdefault(tool, set()).add(kind)
            continue
        if kind != "step_finished":
            continue
        if step.get("Status") == "ok":
            ok_tools.append(tool)
        else:
            failed.append("%s (%s): %s" % (tool, step.get("Status"), step.get("Error", "")))

read_tools = ("browser_snapshot", "browser_text")
stage = 0
matched = []
for tool in ok_tools:
    if stage == 0 and tool == "browser_snapshot":
        stage = 1
        matched.append(tool)
    elif stage == 1 and tool == "browser_fill":
        stage = 2
        matched.append(tool)
    elif stage == 2 and tool == "browser_click":
        stage = 3
        matched.append(tool)
    elif stage == 3 and tool in read_tools:
        stage = 4
        matched.append(tool)
    elif stage == 4 and tool == "browser_screenshot":
        stage = 5
        matched.append(tool)

print("browser tools ok:", ", ".join(ok_tools) if ok_tools else "(none)")
print("ordered proof:", " -> ".join(matched) if matched else "(incomplete)")
bad = False
if non_browser:
    print("unexpected non-browser steps:", "; ".join(
        "%s (%s)" % (tool, ",".join(sorted(kinds))) for tool, kinds in sorted(non_browser.items())))
    bad = True
if failed:
    print("browser tools failed:", "; ".join(failed))
    bad = True
if stage != 5:
    print("missing ordered sequence: browser_snapshot -> browser_fill -> browser_click -> browser_snapshot|browser_text -> browser_screenshot")
    bad = True
sys.exit(1 if bad else 0)
PY
}

LOGS_OK=0
last_log_check=""
LOG_DEADLINE=$(( $(now_ms) + 10000 ))
while [ "$(now_ms)" -lt "$LOG_DEADLINE" ]; do
  if last_log_check="$(check_browser_steps 2>&1)"; then
    LOGS_OK=1
    printf '%s\n' "$last_log_check" | tee "$BROWSER_TOOLS_LOG"
    break
  fi
  sleep 0.25
done
if [ "$LOGS_OK" != 1 ]; then
  printf '%s\n' "${last_log_check:-no browser tool events found in daemon.log}" >&2
  fail "daemon event log does not show the ordered browser_snapshot -> browser_fill -> browser_click -> read verification -> browser_screenshot steps with no desktop/shell steps"
fi

result_text="$(timeout --kill-after=3 20 agent-browser --session "$SESSION" get text '#result' 2>>"$AGENT_BROWSER_LOG" || true)"
result_text="$(printf '%s' "$result_text" | tr -d '\r')"
if [ "$result_text" != "$EXPECTED_RESULT" ]; then
  fail "independent agent-browser check failed: #result is '$result_text', want '$EXPECTED_RESULT'"
fi

if ! timeout --kill-after=3 30 agent-browser --session "$SESSION" screenshot "$RESULT_SHOT" >>"$AGENT_BROWSER_LOG" 2>&1; then
  fail "agent-browser screenshot capture failed"
fi
if [ ! -s "$RESULT_SHOT" ]; then
  fail "agent-browser screenshot file is missing or empty: $RESULT_SHOT"
fi

T_END="$(now_ms)"
printf 'fazai live agent harness: PASS\n'
printf 'result: %s\n' "$result_text"
printf 'elapsed_ms: daemon_ready=%d browser_connected=%d agent_turn=%d total=%d\n' \
  "$(( T_DAEMON_READY - T_DAEMON_START ))" \
  "$(( T_BROWSER_CONNECTED - T_BROWSER_START ))" \
  "$(( T_TURN_END - T_TURN_START ))" \
  "$(( T_END - T0 ))"
printf 'logs:\n'
printf '  run_dir=%s\n' "$RUN_DIR"
printf '  fazai_socket=%s\n' "$FAZAI_SOCKET"
printf '  daemon_log=%s\n' "$DAEMON_LOG"
printf '  fixture_log=%s\n' "$HTTP_LOG"
printf '  agent_browser_log=%s\n' "$AGENT_BROWSER_LOG"
printf '  agent_browser_namespace=%s\n' "$AGENT_BROWSER_NAMESPACE"
printf '  agent_browser_config=%s\n' "$AGENT_BROWSER_CONFIG"
printf '  agent_browser_socket_dir=%s\n' "$AGENT_BROWSER_SOCKET_DIR"
printf '  browser_tools=%s\n' "$BROWSER_TOOLS_LOG"
printf '  install_log=%s\n' "$INSTALL_LOG"
printf '  ctl_log=%s\n' "$CTL_LOG"
printf '  screenshot=%s\n' "$RESULT_SHOT"
