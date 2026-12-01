#!/system/bin/sh
# localsend-daemon boot script (Magisk / KernelSU / APatch).
#
# The daemon is started as an orphan process owned by init: it is not in
# Android's app process table, so the cached-app freezer, App Standby and Doze
# never touch it. Everything else (config seeding, log rotation, the supervisor
# loop, start/stop bookkeeping) lives in ctl.sh, which the WebUI and the manager
# Action button call as well — so all three paths behave the same.

MODDIR=${0%/*}

# Migration guard: an earlier release used the id localsend_recv and a binary
# named localsend-recv-*. Both would fight over the same port, so drop any stale
# process left behind by that install.
if command -v pkill >/dev/null 2>&1; then
    pkill -f 'localsend-recv' 2>/dev/null
fi

# Boot always starts the service again, even if it was stopped from the UI
# before the reboot: "stopped" is a runtime state, not a persistent setting.
exec sh "$MODDIR/ctl.sh" start
