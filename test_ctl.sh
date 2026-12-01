#!/usr/bin/env bash
# Control-plane test for module/ctl.sh — dev machine only (needs bash, not Android).
#
#   go build -o /tmp/lsd-host.exe . && ./test_ctl.sh /tmp/lsd-host.exe
#
# It fakes the module layout (bin/localsend-daemon-<abi> plus the shell scripts)
# and walks the states the WebUI renders: stopped, starting, running, standby,
# error (stale state file), and the "orphaned daemon" case that an install
# flashed over an older release produces — the one that used to show "starting"
# forever because nothing wrote a pid file.

set -u

BIN=${1:-}
if [ -z "$BIN" ] || [ ! -x "$BIN" ]; then
    echo "usage: $0 <path-to-host-binary>" >&2
    exit 2
fi

ROOT=$(cd "$(dirname "$0")" && pwd)
TMP=$(mktemp -d)
TMPW=$(cygpath -m "$TMP" 2>/dev/null || echo "$TMP")
MOD="$TMP/module"
DATA="$TMP/data"
LOG="$TMP/daemon.log"
MARK="$TMP/app.running"
PORT=${TEST_PORT:-53399}
fails=0

run() { LS_MODDIR="$MOD" LS_DATA_DIR="$DATA" LS_LOG="$LOG" LS_MODID=module sh "$MOD/ctl.sh" "$@"; }
json() { run status --json; }
field() { json 2>/dev/null | PYTHONUTF8=1 python -c "import sys,json;d=json.load(sys.stdin);print(d.get('$1',''))"; }
http_up() { curl -s -m 2 -o /dev/null "http://127.0.0.1:$PORT/api/localsend/v2/info" 2>/dev/null; }
check() {
    if [ "$2" = "$3" ]; then
        echo "PASS  $1"
    else
        echo "FAIL  $1 (expected '$2', got '$3')"
        fails=$((fails + 1))
    fi
}
yn() { [ "$1" = "True" ] && echo yes || echo no; }

cleanup() {
    run stop >/dev/null 2>&1
    sleep 1
    rm -rf "$TMP"
}
trap cleanup EXIT

mkdir -p "$MOD/bin" "$DATA" "$TMP/dl"
cp "$ROOT/module/ctl.sh" "$ROOT/module/supervisor.sh" "$MOD/"
# The daemon is discovered through its command line, so the path must look like
# the real thing: .../bin/localsend-daemon-<abi>.
cp "$BIN" "$MOD/bin/localsend-daemon-arm64"
chmod +x "$MOD/bin/localsend-daemon-arm64"

cat >"$DATA/config.json" <<JSON
{
    "alias": "ctl-test",
    "port": $PORT,
    "download_dir": "$TMPW/dl",
    "pin": "",
    "fingerprint": "",
    "device_model": "",
    "device_type": "mobile",
    "announce_seconds": 60,
    "mirror_app": false,
    "yield_to_app": true,
    "no_multicast_listen": true,
    "simulate_app_file": "$TMPW/app.running"
}
JSON

echo "--- fresh install"
check "no state file yet -> stopped" "stopped" "$(field effective)"
check "no process -> daemon_pid 0" "0" "$(field daemon_pid)"

echo "--- start"
run start >/dev/null 2>&1
sleep 3
check "start -> running" "running" "$(field effective)"
check "start -> daemon found" "yes" "$([ "$(field daemon_pid)" != "0" ] && echo yes || echo no)"
check "start -> supervised" "yes" "$(yn "$(field supervised)")"
check "start -> exactly one daemon" "1" "$(field daemons)"
http_up && check "start -> answers /info" "yes" "yes" || check "start -> answers /info" "yes" "no"

echo "--- start is idempotent"
run start >/dev/null 2>&1
sleep 2
check "second start -> still one daemon" "1" "$(field daemons)"

echo "--- stop"
run stop >/dev/null 2>&1
sleep 2
check "stop -> stopped" "stopped" "$(field effective)"
check "stop -> no daemon" "0" "$(field daemons)"
http_up && check "stop -> port released" "yes" "no" || check "stop -> port released" "yes" "yes"

echo "--- stale state file"
printf 'running\n' >"$DATA/state"
check "state=running but nothing alive -> error" "error" "$(field effective)"

echo "--- orphaned daemon (installed over an older release)"
rm -f "$DATA/state" "$DATA/supervisor.pid" "$DATA/daemon.pid"
"$MOD/bin/localsend-daemon-arm64" -config "$DATA/config.json" >>"$LOG" 2>&1 &
ORPHAN=$!
sleep 3
check "orphan is still detected" "yes" "$([ "$(field daemon_pid)" != "0" ] && echo yes || echo no)"
check "orphan has no supervisor" "no" "$(yn "$(field supervised)")"
check "orphan reads as running, not starting" "running" "$(field effective)"
http_up && check "orphan serves" "yes" "yes" || check "orphan serves" "yes" "no"

echo "--- start adopts the orphan"
run start >/dev/null 2>&1
sleep 4
check "after adopt -> supervised" "yes" "$(yn "$(field supervised)")"
check "after adopt -> running" "running" "$(field effective)"
check "after adopt -> one daemon" "1" "$(field daemons)"
kill "$ORPHAN" 2>/dev/null

echo "--- yielding (official app becomes active)"
: >"$MARK"
sleep 9
check "app open -> standby" "standby" "$(field effective)"
rm -f "$MARK"
sleep 9
check "app closed -> running" "running" "$(field effective)"

echo "--- logs"
check "log has lines" "yes" "$([ -s "$LOG" ] && echo yes || echo no)"

echo
if [ "$fails" -eq 0 ]; then
    echo "ctl.sh: all checks passed"
else
    echo "ctl.sh: $fails check(s) failed"
    exit 1
fi
