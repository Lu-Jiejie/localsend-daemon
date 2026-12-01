#!/system/bin/sh
# Stop the daemon when the module is removed. Received files are left alone;
# only the daemon's own config/log data is cleaned up.
#
# Order matters: kill the supervisor loop first, otherwise it would restart the
# daemon right after we kill it.

pkill -f '/modules/localsend_recv/service.sh' 2>/dev/null
sleep 1
pkill -f 'localsend-recv' 2>/dev/null

rm -rf /data/adb/localsend-recv
rm -f /data/local/tmp/localsend-recv.log /data/local/tmp/localsend-recv.log.1
