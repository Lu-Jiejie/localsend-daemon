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
# Processes are discovered by scanning /proc, not only through the pid files:
# an install flashed over an older release can have a daemon running that was
# started by the previous (pid-file-less) supervisor, and the panel must still
# show the truth.
#
# Paths are overridable through LS_MODDIR / LS_DATA_DIR / LS_LOG / LS_BIN so the
# script can be exercised off-device; on a phone the defaults are correct.

set -u

MODDIR=${LS_MODDIR:-${0%/*}}
DATA=${LS_DATA_DIR:-/data/adb/localsend-daemon}
LOG=${LS_LOG:-/data/local/tmp/localsend-daemon.log}
MAX_LOG=${LS_MAX_LOG:-1048576}
MODID=${LS_MODID:-$(basename "$MODDIR")}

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

# cmdline_of PID prints a process command line, NULs turned into spaces.
cmdline_of() { tr '\0' ' ' <"/proc/$1/cmdline" 2>/dev/null; }

# pids_matching PATTERN -> space separated pids whose command line matches.
# BusyBox only has pgrep -f in some builds, and comm is truncated to 15 chars,
# so scanning /proc by hand is the portable way to find "our" processes. Under
# msys the /proc scan blocks on foreign Windows pids, so use ps -W there; that
# branch only matters when the scripts are exercised on a development machine.
pids_matching() {
    pattern=$1
    case "$(uname -s 2>/dev/null)" in
        MINGW*|MSYS*|CYGWIN*)
            ps -W 2>/dev/null | awk -v pat="$pattern" 'NR > 1 && index($0, pat) { printf "%s ", $1 }'
            return
            ;;
    esac
    for d in /proc/[0-9]*; do
        p=${d#/proc/}
        [ "$p" = "$$" ] && continue
        cmd=$(cmdline_of "$p")
        case "$cmd" in
            *"$pattern"*) printf '%s ' "$p" ;;
        esac
    done
}

# find_daemons: every running daemon binary (normally exactly one).
find_daemons() { pids_matching 'bin/localsend-daemon'; }

# find_supervisor: the supervisor loop that owns the daemon.
find_supervisor() {
    p=$(read_pid "$SUP_PID")
    alive "$p" && { printf '%s' "$p"; return; }
    set -- $(pids_matching "$MODID/supervisor.sh")
    printf '%s' "${1:-}"
}

# find_legacy_loop: the pre-0.5 supervisor, an inline loop inside service.sh.
find_legacy_loop() {
    set -- $(pids_matching "$MODID/service.sh")
    printf '%s' "${1:-}"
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

kill_all_daemons() {
    for p in $(find_daemons); do
        terminate "$p"
    done
    rm -f "$DMN_PID" 2>/dev/null
}

kill_supervisors() {
    p=$(find_supervisor)
    [ -n "$p" ] && terminate "$p"
    p=$(find_legacy_loop)
    [ -n "$p" ] && terminate "$p"
    rm -f "$SUP_PID" 2>/dev/null
}

state_value() { sed -n '1p' "$STATE" 2>/dev/null | tr -d '\r\n'; }

do_start() {
    rotate_log
    seed_config
    printf 'running\n' >"$STATE"

    bin=$(daemon_bin)
    if [ ! -x "$bin" ]; then
        log "start: binary missing or not executable: $bin"
        printf 'error: binary not found: %s\n' "$bin" >&2
        return 1
    fi

    # An install flashed over an older release can still have its inline loop
    # and/or an unmanaged daemon running. Take them down first, otherwise the
    # new supervisor would spawn a second daemon that can never bind the port.
    legacy=$(find_legacy_loop)
    if [ -n "$legacy" ]; then
        log "start: stopping the previous supervisor loop (pid $legacy)"
        terminate "$legacy"
    fi

    if [ -z "$(find_supervisor)" ]; then
        orphans=$(find_daemons)
        if [ -n "$orphans" ]; then
            log "start: adopting unmanaged daemon(s) $orphans — restarting them under supervision"
            for p in $orphans; do terminate "$p"; done
        fi
        LS_MODDIR="$MODDIR" LS_DATA_DIR="$DATA" LS_LOG="$LOG" LS_BIN="$bin" LS_MODID="$MODID" \
            nohup sh "$MODDIR/supervisor.sh" >>"$LOG" 2>&1 &
        log "start: supervisor spawned (bin=$bin)"
    else
        log "start: supervisor already running"
    fi

    # Give the daemon a moment to appear so the UI does not show a stale state.
    i=0
    while [ "$i" -lt 50 ]; do
        [ -n "$(find_daemons)" ] && break
        sleep 0.1 2>/dev/null || sleep 1
        i=$((i + 1))
    done
    return 0
}

do_stop() {
    printf 'stopped\n' >"$STATE"

    # Supervisor first: otherwise it restarts the daemon we are about to kill.
    kill_supervisors
    kill_all_daemons

    # Catch anything left over from an older install.
    if have pkill; then
        pkill -f 'localsend-recv' 2>/dev/null
    fi

    log "stop: done"
    return 0
}

# port_listening PORT -> succeeds when a socket is listening on that port.
# Reading /proc/net/tcp is the one check that works without nc/ss/jq and also
# covers a daemon started by an older release, which never writes runtime.json.
port_listening() {
    hex=$(printf '%04X' "$1" 2>/dev/null) || return 1
    [ -n "$hex" ] || return 1
    awk -v want="$hex" '
        FNR > 1 && $4 == "0A" {
            n = split($2, a, ":")
            if (n == 2 && a[2] == want) { found = 1 }
        }
        END { exit(found ? 0 : 1) }
    ' /proc/net/tcp /proc/net/tcp6 2>/dev/null
}

configured_port() {
    sed -n 's/.*"port": *\([0-9][0-9]*\).*/\1/p' "$CONFIG" 2>/dev/null | sed -n '1p'
}

# effective_state summarises what is actually true right now, not just what the
# state file claims: a stale "running" with no process must not read as healthy.
effective_state() {
    st=$(state_value)
    [ -n "$st" ] || st="stopped"

    d=$(find_daemons)
    s=$(find_supervisor)
    dpid=${d%% *}
    spid=${s%% *}
    yielding=""
    serving=""
    if [ -s "$RUNTIME" ]; then
        yielding=$(field yielding)
        serving=$(field serving)
    fi

    if [ "$st" = "stopped" ] && [ -z "$dpid" ]; then
        printf 'stopped'
    elif [ -z "$dpid" ] && [ -n "$spid" ]; then
        printf 'starting'
    elif [ -z "$dpid" ]; then
        # state says running, nothing is actually alive
        printf 'error'
    elif [ "$yielding" = "true" ]; then
        printf 'standby'
    elif [ "$serving" = "true" ]; then
        printf 'running'
    elif [ -z "$serving" ] && [ -z "$yielding" ]; then
        # No snapshot: the binary predates runtime.json (install flashed over an
        # older release). Ask the kernel who owns the port instead of crying
        # "starting" forever.
        p=$(configured_port)
        if [ -n "$p" ] && port_listening "$p"; then printf 'running'; else printf 'starting'; fi
    else
        printf 'starting'
    fi
}

do_status_json() {
    st=$(state_value)
    [ -n "$st" ] || st="stopped"
    eff=$(effective_state)
    d=$(find_daemons)
    s=$(find_supervisor)
    dpid=${d%% *}
    spid=${s%% *}
    supervised=false
    [ -n "$spid" ] && supervised=true

    rt='null'
    if [ -s "$RUNTIME" ]; then
        # Only hand the UI something that at least looks like an object; a
        # half-written file would break JSON.parse on the other side.
        first=$(head -c 1 "$RUNTIME" 2>/dev/null)
        if [ "$first" = "{" ]; then
            rt=$(cat "$RUNTIME" 2>/dev/null)
        fi
    fi
    n=0
    for p in $d; do n=$((n + 1)); done
    printf '{"state":"%s","effective":"%s","daemon_pid":%s,"daemons":%s,"supervisor_pid":%s,"supervised":%s,"log":"%s","runtime":%s}\n' \
        "$st" "$eff" "${dpid:-0}" "$n" "${spid:-0}" "$supervised" "$LOG" "$rt"
}

do_status() {
    st=$(state_value)
    [ -n "$st" ] || st="stopped"
    eff=$(effective_state)
    d=$(find_daemons)
    s=$(find_supervisor)

    printf 'state:      %s\n' "$st"
    printf 'effective:  %s\n' "$eff"
    if [ -n "$d" ]; then
        printf 'daemon:     running (pid %s)\n' "$d"
    else
        printf 'daemon:     not running\n'
    fi
    if [ -n "$s" ]; then
        printf 'supervisor: running (pid %s)\n' "$s"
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
        if [ -n "$(find_daemons)" ]; then do_stop; else do_start; fi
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
