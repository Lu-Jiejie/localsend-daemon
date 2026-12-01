# localsend-daemon

*A Magisk / KernelSU / APatch module that adds the one thing LocalSend's Android app is missing: a receive side that stays visible in the background.*

![release](https://img.shields.io/github/v/release/Lu-Jiejie/localsend-daemon?style=flat-square)
![platform](https://img.shields.io/badge/platform-Android%208%2B%20(root)-3ddc84?style=flat-square)
![module](https://img.shields.io/badge/Magisk%20%7C%20KernelSU%20%7C%20APatch-module-orange?style=flat-square)
![protocol](https://img.shields.io/badge/LocalSend%20protocol-v2.2-0468d7?style=flat-square)
![deps](https://img.shields.io/badge/Go-zero%20dependencies-00add8?style=flat-square)
![tests](https://img.shields.io/badge/protocol%20tests-37%2F37-brightgreen?style=flat-square)

English • [简体中文](README.zh-CN.md) • [How it works](#how-it-works) • [Install](#install) • [Verify](#verify) • [Control panel](#control-panel) • [Configuration](#configuration) • [Limitations](#limitations) • [Build](#build)

LocalSend on Android can only be found while its app process is alive. The foreground service is demand-driven — it exists only while a transfer runs — so the moment the process is frozen, pushed into Doze or swiped away, port 53317 is gone and the PC stops seeing the phone. **This module fills that gap.** Flash it into your root manager and a daemon holds 53317 permanently, borrowing the app's identity wholesale: the PC still sees one and the same device, and every setting is still edited in the official app.

It is not a LocalSend fork and not another file-transfer app — sending, the UI and all settings stay with the official app; what this adds is the always-on receive side underneath it.

## How it works

**Why the app disappears.** Its foreground service is demand-driven (`TransferNotification` keeps a refcount, valid only while transfers are active). Without a foreground service there is no foreground priority: the cached-app freezer, App Standby and Doze freeze or kill the process, and the listener on 53317 dies with it. Phone → PC still works (it dials out), but PC → phone discovery breaks.

**Why the daemon doesn't.** `service.sh` runs from `init`, launches the daemon with `nohup` and exits immediately, so the daemon becomes a **child of init (uid 0)** — it is not in Android's app process table, and the freezer, Doze and "swipe away" never touch it. The script's supervisor loop restarts it within 5 seconds if it ever dies.

**Discovery.** The PC multicasts an announce to `224.0.0.167:53317` → the daemon answers with a unicast `POST /register` → the PC dials back the source IP and the device lands in its list.

> [!NOTE]
> There is no `MulticastLock` on the Rust side, so with the screen off the Wi-Fi driver may filter multicast. The daemon then degrades to "announce only", which still works: the PC keeps answering every announce (measured on a real device).

**Why it is the same device.** The PC keys devices by **fingerprint** (the app's `securityContext.certificateHash`), so an identical fingerprint means an identical entry. The daemon reads the app's own settings file and reuses its alias, port, https certificate, receive PIN, quick-save mode, favorites and IP filters, destination folder and device model:

```
/data/data/org.localsend.localsend_app/shared_prefs/FlutterSharedPreferences.xml
```

The destination is remapped from `/storage/emulated/N/…` to the root-writable `/data/media/N/…`, and the model is derived the same way the app does it — the **brand** (`Build.BRAND`, e.g. `Redmi`), not `ro.product.model`.

**Yielding.** The official app wants 53317 for itself when it is open. The daemon scans `/proc` every 300 ms, stops listening and announcing the moment the app appears, and takes the port back after you swipe it away. The device stays in the same entry the whole time; only the process serving it changes (and while the app serves, transfers follow the app's rules and its confirmation dialogs).

Scope is the receive side of LocalSend protocol v2.2 only — `announce`, `/register`, `/info`, `/prepare-upload`, `/upload`, `/cancel` — with zero third-party dependencies.

## Install

Grab **`localsend-daemon-v0.5.7.zip`** from [Releases](https://github.com/Lu-Jiejie/localsend-daemon/releases/latest) and flash it in KernelSU / Magisk / APatch (*Modules → Install from storage*). From a shell:

```bash
curl -LO https://github.com/Lu-Jiejie/localsend-daemon/releases/latest/download/localsend-daemon-v0.5.7.zip
adb push localsend-daemon-v0.5.7.zip /sdcard/Download/
adb shell su -c 'ksud module install /sdcard/Download/localsend-daemon-v0.5.7.zip'        # KernelSU
adb shell su -c 'magisk --install-module /sdcard/Download/localsend-daemon-v0.5.7.zip'   # Magisk
```

Building from source instead: `pwsh -File build.ps1` writes the same zip into `dist/` (see [Build](#build)).

Reboot, or start it right away with `su -c 'sh /data/adb/modules/localsend_daemon/service.sh'`.

> [!IMPORTANT]
> Upgrading from v0.3.x (module id `localsend_recv`)? Remove that module in the manager **first**, then install this one — the id changed, and two daemons would fight over the same port. You do not need to keep the official app alive or exempt it from battery optimisation, but do **keep the app installed**: alias, fingerprint, port and PIN live in its settings. Without it the daemon falls back to its own `config.json` and becomes a second device.

## Verify

```bash
adb shell su -c 'pgrep -af localsend-daemon'                    # is it running?
adb shell su -c 'ss -lnpt | grep -E "5331[0-9]"'                # is the port bound (port comes from the app)?
adb shell su -c 'cat /data/local/tmp/localsend-daemon.log'      # what was mirrored, is it yielding?
# phone browser: http://127.0.0.1:53317/
```

A healthy start looks like:

```
mirroring app settings from …/FlutterSharedPreferences.xml: alias="…" fingerprint=… port=53317 tls=true …
serving on :53317 (https) as "…"
```

Open the app and you should see `official app is running — standing by until it exits`; swipe it away and the log returns to `taking the port back` and `serving on :…`.

## Control panel

![The control panel: status dot and subtitle, three action buttons, the identity card and the log](docs/control-panel.jpg)

Two switches after flashing, both backed by the same logic:

- **Control panel** (the WebUI entry on the KernelSU module page): a status dot leading the subtitle — green running, amber standing by for the app (or waiting for the daemon to come up), red stopped or broken — followed by alias, port, model, destination, PID, uptime and recent log lines, plus **Start / Stop / Restart** and **Copy** (takes the whole log to the clipboard, so it can be pasted straight into a bug report).
- **Action button** (KernelSU, Magisk and APatch all have it): one tap toggles between running and stopped, and prints the resulting status in the manager.

The dot reports what is actually true: the panel combines the pid files with a `/proc` scan and a listen check on the configured port, so a stale state file cannot make it claim a service that is not running — and a daemon left behind by an older release still shows up, and gets adopted on the next start.

It is the same `ctl.sh` underneath, so a shell works too:

```bash
su -c 'sh /data/adb/modules/localsend_daemon/ctl.sh status'
su -c 'sh /data/adb/modules/localsend_daemon/ctl.sh stop'
su -c 'sh /data/adb/modules/localsend_daemon/ctl.sh start'
su -c 'sh /data/adb/modules/localsend_daemon/ctl.sh logs 60'
```

> [!NOTE]
> "Stopped" is a runtime state, not a setting: the module starts again after a reboot (otherwise one accidental stop would disable it for good — the very problem this module exists to fix). To turn it off permanently, disable the module in the manager. While stopped the official app is unaffected; the phone is simply not discoverable from the PC, which is what "stopped" should mean.

The daemon publishes a runtime snapshot to `/data/adb/localsend-daemon/runtime.json`, so the panel still shows the last known identity, port and destination while the service is stopped.

## Configuration

**There is only one configuration: the official app.** Alias, port, protocol, PIN, quick-save mode, favorites, filters and destination are all read from it; changes apply within 10 seconds, no module restart needed.

`/data/adb/localsend-daemon/config.json` only matters in two cases: the app is missing (fallback values), or you want to override something temporarily.

```json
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
```

| Field | Meaning |
| --- | --- |
| `download_dir` | Empty = follow the app's "save to folder"; set it to override |
| `mirror_app` | Default `true`. `false` stops reading the app and uses this file's `alias`/`port`/`fingerprint`/`pin` (the PC then sees a different device) |
| `yield_to_app` | Default `true`. `false` keeps the port even while the app runs (the app then cannot bind it) |
| `pin` / `alias` / `port` / `fingerprint` / `device_model` / `device_type` | Only used when `mirror_app=false` |
| `announce_seconds` / `app_package` / `app_prefs` / `https` / `no_multicast_listen` | Announce interval, alternative package/path, protocol and announce-only switches for non-mirrored mode |

After editing, run `su -c 'pkill -f localsend-daemon'` — the supervisor restarts it.

## Limitations

- **Receive only**: sending stays in the official app (same identity, always available).
- **No notifications**: transfers are logged only; files do not land in the gallery (`save_to_gallery` goes through MediaStore, which only the app can write to).
- **One active session**: only one sender at a time, matching upstream behaviour. A sender that dies mid-transfer leaves the session idle for 10 minutes, after which it is dropped — an abandoned transfer cannot block the next one forever.
- **Uploads are bounded**: a file is written only as far as its declared size (8 GiB when the sender declares 0), and a failed or truncated upload leaves no file behind, so a half-written file never shows up in the download folder.
- **`quick_save=off` cannot prompt**: the app asks "accept?" in that mode and the daemon has no UI, so without a PIN it simply refuses (with the reason in the log). Either switch the app to `on` or set a PIN.

## Build

```powershell
pwsh -File build.ps1            # cross-compile linux/arm64+arm+amd64, pack dist/localsend-daemon-v0.5.7.zip
pwsh -File build.ps1 -Test      # also run the protocol smoke test (37 checks)
```

The artifact is a flashable module zip: all three static binaries are bundled and picked by ABI at boot (arm64 ≈ 7 MB, Go standard library only, no cgo).

## Layout

```
main.go            config, startup, multicast announce/answer, yielding
server.go          v2.2 receive endpoints (register/info/prepare-upload/upload/cancel)
mirror.go          reads the app's FlutterSharedPreferences, replays identity, TLS cert and accept rules
state.go           publishes the runtime snapshot (runtime.json) that the control panel reads
module/            module skeleton
  module.prop      module metadata (id / version / description)
  service.sh       boot entry point, just calls ctl.sh start
  ctl.sh           start / stop / restart / status / logs
  supervisor.sh    restart loop (respects the "stopped" state)
  action.sh        manager Action button: one-tap toggle
  webroot/         control panel (single-file index.html, no external assets)
  uninstall.sh     stops everything and cleans /data/adb/localsend-daemon
test_smoke.py      protocol smoke test (37 checks: status codes, traversal, duplicates, size, mirroring, yielding, model)
mirror_test.go     Go unit tests (destination mapping, accept policy)
model_test.go      Go unit test (model matches the app: brand, Pascal-cased)
tls_check.py       verifies the served certificate matches the app fingerprint using a real settings.json
test_ctl.sh        control-plane test: start/stop/toggle, port release, yielding, orphan adoption, stale state
test_webui.mjs     control-panel render test (node, DOM stub): one case per status state, both languages
build.ps1          cross-compile + module zip
```

Uninstall: remove the module in KernelSU / Magisk; `uninstall.sh` stops the supervisor and the daemon and cleans `/data/adb/localsend-daemon` plus the log. **Received files are left untouched**, and the official app is unaffected.
