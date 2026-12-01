#!/system/bin/sh
# localsend-recv boot script (Magisk / KernelSU / APatch).
#
# The daemon is started as an orphan process owned by init: it is not in
# Android's app process table, so the cached-app freezer, App Standby and Doze
# never touch it. A supervisor loop restarts it if it ever exits.

MODDIR=${0%/*}
DATA=/data/adb/localsend-recv
LOG=/data/local/tmp/localsend-recv.log
MAX_LOG=1048576   # 1 MiB, then rotate once to .log.1

mkdir -p "$DATA"

ABI=$(getprop ro.product.cpu.abi)
case "$ABI" in
    arm64*)  BIN="$MODDIR/bin/localsend-recv-arm64" ;;
    arm*)    BIN="$MODDIR/bin/localsend-recv-arm" ;;
    x86_64*) BIN="$MODDIR/bin/localsend-recv-amd64" ;;
    *)       BIN="$MODDIR/bin/localsend-recv-arm64" ;;
esac

# Seed a config on first run. With mirror_app on, everything below is just a
# fallback: alias/fingerprint/port/PIN/destination/model all come from the app.
if [ ! -f "$DATA/config.json" ]; then
    cat > "$DATA/config.json" <<EOF
{
    "alias": "常驻接收",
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
EOF
    chmod 600 "$DATA/config.json"
fi

chmod 755 "$BIN" 2>/dev/null

# Rotate an oversized log from a previous boot.
if [ -f "$LOG" ]; then
    SIZE=$(stat -c %s "$LOG" 2>/dev/null || echo 0)
    [ "$SIZE" -gt "$MAX_LOG" ] && mv -f "$LOG" "$LOG.1"
fi

log() { echo "[$(date '+%m-%d %H:%M:%S')] [service] $*" >> "$LOG"; }

log "starting ($ABI, bin=$BIN)"

# Supervisor: restart whenever the daemon exits for any reason.
(
    while true; do
        "$BIN" -config "$DATA/config.json" >> "$LOG" 2>&1
        log "daemon exited rc=$?, restarting in 5s"
        sleep 5
    done
) &
