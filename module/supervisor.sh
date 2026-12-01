#!/system/bin/sh
# localsend-daemon supervisor.
#
# Started by ctl.sh (which also starts it at boot through service.sh). It keeps
# the daemon alive, and it is the only thing that knows the daemon's pid, so the
# control script can stop both in the right order: supervisor first (otherwise it
# would restart the daemon we just killed), then the daemon.

set -u

MODDIR=${LS_MODDIR:-${0%/*}}
DATA=${LS_DATA_DIR:-/data/adb/localsend-daemon}
LOG=${LS_LOG:-/data/local/tmp/localsend-daemon.log}

STATE="$DATA/state"
SUP_PID="$DATA/supervisor.pid"
DMN_PID="$DATA/daemon.pid"
CONFIG="$DATA/config.json"

log() { printf '[%s] [supervisor] %s\n' "$(date '+%m-%d %H:%M:%S')" "$*" >>"$LOG" 2>/dev/null; }

daemon_bin() {
    if [ -n "${LS_BIN:-}" ]; then
        printf '%s' "$LS_BIN"
        return
    fi
    abi=""
    if command -v getprop >/dev/null 2>&1; then
        abi=$(getprop ro.product.cpu.abi 2>/dev/null)
    fi
    case "$abi" in
        arm64*)       printf '%s' "$MODDIR/bin/localsend-daemon-arm64" ;;
        arm*)         printf '%s' "$MODDIR/bin/localsend-daemon-arm" ;;
        x86_64*|x64*) printf '%s' "$MODDIR/bin/localsend-daemon-amd64" ;;
        *)            printf '%s' "$MODDIR/bin/localsend-daemon-arm64" ;;
    esac
}

state_value() { sed -n '1p' "$STATE" 2>/dev/null | tr -d '\r\n'; }

BIN=$(daemon_bin)
# Same reason as in ctl.sh: the payload arrives without the exec bit.
[ -x "$BIN" ] || chmod 755 "$BIN" 2>/dev/null
printf '%s\n' "$$" >"$SUP_PID"
log "supervisor up (pid $$, bin=$BIN)"

while :; do
    if [ "$(state_value)" = "stopped" ]; then
        log "state=stopped, exiting"
        break
    fi

    "$BIN" -config "$CONFIG" >>"$LOG" 2>&1 &
    child=$!
    printf '%s\n' "$child" >"$DMN_PID"
    log "daemon started (pid $child)"

    wait "$child"
    rc=$?

    rm -f "$DMN_PID" 2>/dev/null

    if [ "$(state_value)" = "stopped" ]; then
        log "daemon exited rc=$rc after stop request, exiting"
        break
    fi

    log "daemon exited rc=$rc, restarting in 5s"
    sleep 5
done

rm -f "$SUP_PID" 2>/dev/null
log "supervisor gone"
