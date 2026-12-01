#!/system/bin/sh
# Manager Action button (KernelSU / Magisk / APatch): one tap toggles the
# service. Magisk and APatch show this as "Action"; KernelSU also offers the
# WebUI in webroot/ for a full control panel.
#
# Whatever the manager prints here ends up in front of the user.

MODDIR=${0%/*}

sh "$MODDIR/ctl.sh" toggle
echo
sh "$MODDIR/ctl.sh" status
