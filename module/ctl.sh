#!/system/bin/sh
# localsend-daemon control plane.
#
# Everything that starts, stops or reports the daemon goes through here, so the
# boot script (service.sh), the manager Action button (action.sh) and the WebUI
# all behave identically.
#
#   ctl.sh start             start the supervisor (boot always does this)
#   ctl.sh stop              stop the supervisor and the daemon
#   ctl.sh restart
#   ctl.sh toggle            start when stopped, stop when running
#   ctl.sh status [--json]   human summary, or JSON for the WebUI
#   ctl.sh logs [lines]      tail the daemon log
#
# Paths are overridable through LS_MODDIR / LS_DATA_DIR / LS_LOG / LS_BIN so the
# script can be exercised off-device; on a phone the defaults are correct.

set -u

MODDIR=${LS_MODDIR:-${0%/*}}
DATA=${LS_DATA_DIR:-/data/adb/localsend-daemon}
LOG=${LS_LOG:-/data/local/tmp/localsend-daemon.log}
MAX_LOG=${LS_MAX_LOG:-1048576}

STATE="$DATA/state"
SUP_PID="$DATA/supervisor.pid"
DMN_PID="$DATA/daemon.pid"
RUNTIME="$DATA/runtime.json"
CONFIG="$DATA/config.json"

mkdir -p "$DATA" 2>/dev/null

log() { printf '[%s] [ctl] %s\n' "$(date '+%m-%d %H:%M:%S')" "$*" >>"$LOG" 2>/dev/null; }

have() { command -v "$1" >/dev/null 2>&1; }

daemon_bin() {
    if [ -n "${LS_BIN:-}" ]; then
        printf '%s' "$LS_BIN"
        return
    fi
    abi=""
    if have getprop; then
        abi=$(getprop ro.product.cpu.abi 2>/dev/null)
    fi
    case "$abi" in
        arm64*)       printf '%s' "$MODDIR/bin/localsend-daemon-arm64" ;;
        arm*)         printf '%s' "$MODDIR/bin/localsend-daemon-arm" ;;
        x86_64*|x64*) printf '%s' "$MODDIR/bin/localsend-daemon-amd64" ;;
        *)            printf '%s' "$MODDIR/bin/localsend-daemon-arm64" ;;
    esac
}

seed_config() {
    [ -f "$CONFIG" ] && return 0
    cat >"$CONFIG" <<'JSON'
{
    "alias": "LocalSend",
    "port": 53317,
    "download_dir": "",
    "pin": "",
    "fingerprint": "",
    "device_model": "",
    "device_type": "mobile",
    "announce_seconds": 10,
    "mirror_app": true,
    "yield_to_app": true
}
JSON
    chmod 600 "$CONFIG" 2>/dev/null
    log "seeded $CONFIG"
}

rotate_log() {
    [ -f "$LOG" ] || { : >"$LOG" 2>/dev/null; return 0; }
    size=$(wc -c <"$LOG" 2>/dev/null || echo 0)
    if [ "${size:-0}" -gt "$MAX_LOG" ]; then
        mv -f "$LOG" "$LOG.1" 2>/dev/null
        : >"$LOG" 2>/dev/null
    fi
}

alive() { [ -n "${1:-}" ] && [ "$1" != "0" ] && kill -0 "$1" 2>/dev/null; }

read_pid() { sed -n '1p' "$1" 2>/dev/null | tr -cd '0-9'; }

# running_pid prints the pid stored in a pid file, but only while it is alive.
running_pid() {
    p=$(read_pid "$1")
    if alive "$p"; then printf '%s' "$p"; else printf ''; fi
}

# wait_gone PID SECONDS -> 0 when the process disappeared.
wait_gone() {
    p=$1
    n=$((${2:-3} * 10))
    while [ "$n" -gt 0 ]; do
        alive "$p" || return 0
        sleep 0.1 2>/dev/null || sleep 1
        n=$((n - 1))
    done
    alive "$p" && return 1
    return 0
}

terminate() {
    p=$1
    alive "$p" || return 0
    kill -TERM "$p" 2>/dev/null
    wait_gone "$p" 3 && return 0
    log "pid $p ignored SIGTERM, sending SIGKILL"
    kill -KILL "$p" 2>/dev/null
    wait_gone "$p" 1
}

state_value() { sed -n '1p' "$STATE" 2>/dev/null | tr -d '\r\n'; }

do_start() {
    rotate_log
    seed_config
    # Write the state before spawning: the supervisor reads it before every
    # restart, so an early "stopped" can never leak through.
    printf 'running\n' >"$STATE"

    bin=$(daemon_bin)
    if [ ! -x "$bin" ]; then
        log "start: binary missing or not executable: $bin"
        printf 'error: binary not found: %s\n' "$bin" >&2
        return 1
    fi

    spid=$(running_pid "$SUP_PID")
    if [ -n "$spid" ]; then
        log "start: supervisor already running (pid $spid)"
    else
        LS_MODDIR="$MODDIR" LS_DATA_DIR="$DATA" LS_LOG="$LOG" LS_BIN="$bin" \
            nohup sh "$MODDIR/supervisor.sh" >>"$LOG" 2>&1 &
        log "start: supervisor spawned (bin=$bin)"
    fi

    # Give the daemon a moment to appear so the UI does not show a stale state.
    i=0
    while [ "$i" -lt 50 ]; do
        [ -n "$(running_pid "$DMN_PID")" ] && break
        sleep 0.1 2>/dev/null || sleep 1
        i=$((i + 1))
    done
    return 0
}

do_stop() {
    printf 'stopped\n' >"$STATE"

    spid=$(running_pid "$SUP_PID")
    [ -n "$spid" ] && terminate "$spid"

    dpid=$(running_pid "$DMN_PID")
    [ -n "$dpid" ] && terminate "$dpid"

    # Catch anything left over from an older install or a lost pid file.
    if have pkill; then
        pkill -f "$MODDIR/bin/localsend-daemon" 2>/dev/null
        pkill -f 'localsend-recv' 2>/dev/null
    fi

    rm -f "$DMN_PID" "$SUP_PID" 2>/dev/null
    log "stop: done"
    return 0
}

do_status_json() {
    st=$(state_value)
    # A fresh install has no state file yet; that is "stopped", not "unknown".
    [ -n "$st" ] || st="stopped"
    dpid=$(running_pid "$DMN_PID")
    spid=$(running_pid "$SUP_PID")
    rt='null'
    if [ -s "$RUNTIME" ]; then
        # Only hand the UI something that at least looks like an object; a
        # half-written file would break JSON.parse on the other side.
        first=$(head -c 1 "$RUNTIME" 2>/dev/null)
        if [ "$first" = "{" ]; then
            rt=$(cat "$RUNTIME" 2>/dev/null)
        fi
    fi
    printf '{"state":"%s","daemon_pid":%s,"supervisor_pid":%s,"log":"%s","runtime":%s}\n' \
        "$st" "${dpid:-0}" "${spid:-0}" "$LOG" "$rt"
}

do_status() {
    st=$(state_value)
    [ -n "$st" ] || st="stopped"
    dpid=$(running_pid "$DMN_PID")
    spid=$(running_pid "$SUP_PID")

    printf 'state:      %s\n' "$st"
    if [ -n "$dpid" ]; then
        printf 'daemon:     running (pid %s)\n' "$dpid"
    else
        printf 'daemon:     not running\n'
    fi
    if [ -n "$spid" ]; then
        printf 'supervisor: running (pid %s)\n' "$spid"
    else
        printf 'supervisor: not running\n'
    fi
    if [ -s "$RUNTIME" ]; then
        printf 'alias:      %s\n' "$(field alias)"
        printf 'port:       %s\n' "$(field port)"
        printf 'protocol:   %s\n' "$(field protocol)"
        printf 'model:      %s\n' "$(field device_model)"
        printf 'directory:  %s\n' "$(field download_dir)"
        printf 'yielding:   %s\n' "$(field yielding)"
        printf 'updated:    %s\n' "$(field updated)"
    fi
    printf 'config:     %s\n' "$CONFIG"
    printf 'log:        %s\n' "$LOG"
}

# field pulls one string/number value out of runtime.json without needing jq.
field() {
    key=$1
    sed -n 's/.*"'"$key"'": *"\{0,1\}\([^",]*\)"\{0,1\},\{0,1\}$/\1/p' "$RUNTIME" 2>/dev/null | sed -n '1p'
}

case "${1:-status}" in
    start)   do_start ;;
    stop)    do_stop ;;
    restart) do_stop; do_start ;;
    toggle)
        if [ -n "$(running_pid "$DMN_PID")" ]; then do_stop; else do_start; fi
        ;;
    status)
        if [ "${2:-}" = "--json" ]; then do_status_json; else do_status; fi
        ;;
    logs)     tail -n "${2:-40}" "$LOG" 2>/dev/null ;;
    *)
        printf 'usage: %s {start|stop|restart|toggle|status [--json]|logs [lines]}\n' "$0" >&2
        exit 1
        ;;
esac
