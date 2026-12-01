#!/system/bin/sh
# Stop the daemon when the module is removed. Received files are left alone;
# only the daemon's own config/log data is cleaned up.
#
# Order matters: kill the supervisor loop first, otherwise it would restart the
# daemon right after we kill it.

pkill -f '/modules/localsend_daemon/service.sh' 2>/dev/null
sleep 1
pkill -f 'localsend-daemon' 2>/dev/null

rm -rf /data/adb/localsend-daemon
rm -f /data/local/tmp/localsend-daemon.log /data/local/tmp/localsend-daemon.log.1
