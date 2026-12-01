#!/system/bin/sh
# Stop the daemon when the module is removed. Received files are left alone;
# only the daemon's own config/log data is cleaned up.
#
# Order matters: ctl.sh stops the supervisor loop first, otherwise it would
# restart the daemon right after we kill it.

MODDIR=${0%/*}

sh "$MODDIR/ctl.sh" stop 2>/dev/null

# Belt and braces for an install whose ctl.sh is already gone.
if command -v pkill >/dev/null 2>&1; then
    pkill -f '/modules/localsend_daemon/' 2>/dev/null
    pkill -f 'localsend-daemon' 2>/dev/null
    pkill -f 'localsend-recv' 2>/dev/null
fi

rm -rf /data/adb/localsend-daemon
rm -f /data/local/tmp/localsend-daemon.log /data/local/tmp/localsend-daemon.log.1
