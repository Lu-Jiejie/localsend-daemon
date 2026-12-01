#!/usr/bin/env python3
"""Smoke test for localsend-daemon.

Spawns the daemon on a spare port and exercises the whole v2.2 receiver flow the
way a LocalSend peer would:  register -> info -> prepare-upload -> upload -> done,
plus the error paths (wrong token, PIN required, traversal, collisions).

Usage:  python test_smoke.py /path/to/localsend-daemon[.exe]
"""

import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

PIN = "1234"


def free_port():
    """Ask the OS for an unused port so a stray daemon can never confuse us."""
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


PORT = free_port()
PIN_PORT = free_port()
while PIN_PORT == PORT:
    PIN_PORT = free_port()


def wait_port(port, timeout=10.0):
    deadline = time.time() + timeout
    while time.time() < deadline:
        with socket.socket() as s:
            s.settimeout(0.3)
            if s.connect_ex(("127.0.0.1", port)) == 0:
                return True
        time.sleep(0.1)
    return False


def request(method, port, path, body=None, ctype="application/json"):
    url = f"http://127.0.0.1:{port}{path}"
    data = body
    if isinstance(body, (dict, list)):
        data = json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, method=method)
    if data is not None:
        req.add_header("Content-Type", ctype)
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            raw = resp.read()
            return resp.status, raw
    except urllib.error.HTTPError as e:
        return e.code, e.read()
    except (urllib.error.URLError, ConnectionResetError, OSError) as e:
        return 0, str(e).encode()


def json_of(raw):
    try:
        return json.loads(raw.decode())
    except Exception:
        return None


results = []


def check(name, ok, detail=""):
    results.append((name, ok, detail))
    print(("PASS  " if ok else "FAIL  ") + name + (f"  [{detail}]" if detail and not ok else ""))


MIRROR_PREFS = """<?xml version='1.0' encoding='utf-8' standalone='yes' ?>
<map>
    <string name="flutter.ls_alias">手机</string>
    <string name="flutter.ls_device_model">Pixel Test</string>
    <string name="flutter.ls_device_type">mobile</string>
    <long name="flutter.ls_port" value="{port}" />
    <boolean name="flutter.ls_https" value="false" />
    <string name="flutter.ls_quick_save">paired</string>
    <string name="flutter.ls_receive_pin">4321</string>
    <string name="flutter.ls_security_context">{{"privateKey":"","publicKey":"","certificate":"","certificateHash":"{fp}"}}</string>
    <string name="flutter.ls_destination">{dest}</string>
    <set name="flutter.ls_favorites">
        <string>{{"id":"fav-1","fingerprint":"{fav}","ip":"192.168.0.5","port":53317,"alias":"PC","customAlias":false}}</string>
    </set>
    <set name="flutter.ls_network_blacklist">
        <string>10.9.9.9</string>
        <string>172.16.0.0/24</string>
    </set>
</map>
"""


def mirror_checks(exe, workdir):
    """The daemon must adopt the app's identity and accept rules."""
    port = free_port()
    fp = "0123456789ABCDEF0123456789ABCDEF"
    fav = "AAAABBBBCCCCDDDDEEEEFFFF00001111"
    app_dest = os.path.join(workdir, "appdest")
    prefs = os.path.join(workdir, "FlutterSharedPreferences.xml")
    with open(prefs, "w", encoding="utf-8") as f:
        f.write(MIRROR_PREFS.format(port=port, fp=fp, fav=fav, dest=app_dest))

    cfg = os.path.join(workdir, "config_mirror.json")
    with open(cfg, "w", encoding="utf-8") as f:
        # no download_dir: the app's "save to folder" setting must win
        json.dump({}, f)

    log = open(os.path.join(workdir, "daemon_mirror.log"), "w", encoding="utf-8")
    proc = subprocess.Popen(
        [exe, "-config", cfg, "-app-prefs", prefs, "-no-multicast-listen"],
        stdout=log, stderr=subprocess.STDOUT,
    )
    try:
        if not wait_port(port):
            check("mirror daemon listens on the app's port", False, str(port))
            return
        check("mirror daemon listens on the app's port", True)

        status, raw = request("GET", port, "/api/localsend/v2/info")
        info = json_of(raw) or {}
        check("mirror: alias comes from the app", info.get("alias") == "手机", str(info))
        check("mirror: fingerprint = app certificateHash", info.get("fingerprint") == fp, str(info.get("fingerprint")))
        check("mirror: deviceModel comes from the app", info.get("deviceModel") == "Pixel Test", str(info))

        files = {"1": {"id": "1", "fileName": "x.txt", "size": 2, "fileType": "text/plain"}}
        sender = {"alias": "PC", "version": "2.2", "deviceType": "desktop", "fingerprint": fav, "port": 53317, "protocol": "http"}

        status, _ = request("POST", port, "/api/localsend/v2/prepare-upload", {"info": sender, "files": files})
        check("mirror: app's receive PIN is enforced -> 401", status == 401, str(status))

        stranger = dict(sender, fingerprint="DEADBEEF" * 8)
        status, _ = request("POST", port, f"/api/localsend/v2/prepare-upload?pin=4321", {"info": stranger, "files": files})
        check("mirror: quick_save=paired rejects a non-favorite -> 403", status == 403, str(status))

        blocked = dict(sender, fingerprint=fav)
        status, raw = request("POST", port, f"/api/localsend/v2/prepare-upload?pin=4321", {"info": sender, "files": files})
        check("mirror: quick_save=paired accepts a favorite -> 200", status == 200, f"{status} {raw[:120]}")

        payload = json_of(raw) or {}
        tokens = payload.get("files", {})
        session = payload.get("sessionId", "")
        body = "hi"
        status, _ = request(
            "POST", port,
            f"/api/localsend/v2/upload?sessionId={session}&fileId=1&token={tokens.get('1', '')}",
            body.encode(),
            ctype="application/octet-stream",
        )
        check("mirror: upload accepted", status == 200, str(status))
        landed = os.path.isfile(os.path.join(app_dest, "x.txt"))
        check("mirror: the app's destination is used", landed, app_dest)
    finally:
        proc.terminate()
        log.close()


NO_MODEL_PREFS = """<?xml version='1.0' encoding='utf-8' standalone='yes' ?>
<map>
    <string name="flutter.ls_alias">手机</string>
    <long name="flutter.ls_port" value="{port}" />
    <boolean name="flutter.ls_https" value="false" />
    <string name="flutter.ls_quick_save">on</string>
</map>
"""


def model_checks(exe, workdir):
    """The app reports the *brand* (device_info_helper: androidInfo.brand), so a
    stale config.json device_model must not leak into the device list."""
    port = free_port()
    prefs = os.path.join(workdir, "FlutterSharedPreferences_nomodel.xml")
    with open(prefs, "w", encoding="utf-8") as f:
        f.write(NO_MODEL_PREFS.format(port=port))

    cfg = os.path.join(workdir, "config_nomodel.json")
    with open(cfg, "w", encoding="utf-8") as f:
        json.dump({"device_model": "23113RKC6C"}, f)

    log = open(os.path.join(workdir, "daemon_nomodel.log"), "w", encoding="utf-8")
    proc = subprocess.Popen(
        [exe, "-config", cfg, "-app-prefs", prefs, "-no-multicast-listen"],
        stdout=log, stderr=subprocess.STDOUT,
    )
    try:
        if not wait_port(port):
            check("model: daemon listens", False, str(port))
            return
        _, raw = request("GET", port, "/api/localsend/v2/info")
        info = json_of(raw) or {}
        model = info.get("deviceModel") or ""
        check(
            "model: no app override -> daemon's own brand, not config device_model",
            bool(model) and model != "23113RKC6C",
            str(info),
        )
    finally:
        proc.terminate()
        log.close()


def yield_checks(exe, workdir):
    """While the app runs the daemon must release the port, and take it back."""
    port = free_port()
    marker = os.path.join(workdir, "app-running.marker")
    cfg = os.path.join(workdir, "config_yield.json")
    with open(cfg, "w", encoding="utf-8") as f:
        json.dump({"alias": "YieldTest", "download_dir": os.path.join(workdir, "dl4")}, f)

    log = open(os.path.join(workdir, "daemon_yield.log"), "w", encoding="utf-8")
    proc = subprocess.Popen(
        [exe, "-config", cfg, "-port", str(port), "-no-multicast-listen", "-simulate-app-file", marker],
        stdout=log, stderr=subprocess.STDOUT,
    )

    def listening():
        with socket.socket() as s:
            s.settimeout(0.3)
            return s.connect_ex(("127.0.0.1", port)) == 0

    def wait_state(want, timeout=8.0):
        deadline = time.time() + timeout
        while time.time() < deadline:
            if listening() == want:
                return True
            time.sleep(0.2)
        return False

    try:
        check("yield: serves when the app is not running", wait_state(True))

        open(marker, "w").close()
        check("yield: releases the port while the app runs", wait_state(False))

        os.remove(marker)
        check("yield: takes the port back when the app exits", wait_state(True))
    finally:
        proc.terminate()
        log.close()


def main():
    try:  # keep non-ASCII aliases printable on a GBK console
        sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    except Exception:
        pass
    exe = sys.argv[1] if len(sys.argv) > 1 else "localsend-daemon.exe"
    workdir = tempfile.mkdtemp(prefix="lsdaemon-")
    dl = os.path.join(workdir, "dl")
    os.makedirs(dl, exist_ok=True)

    cfg_path = os.path.join(workdir, "config.json")
    with open(cfg_path, "w", encoding="utf-8") as f:
        json.dump({"alias": "TestDaemon", "port": PORT, "device_type": "mobile", "announce_seconds": 2}, f)

    env = dict(os.environ)
    log = open(os.path.join(workdir, "daemon.log"), "w", encoding="utf-8")
    proc = subprocess.Popen(
        [exe, "-config", cfg_path, "-port", str(PORT), "-dir", dl, "-no-multicast-listen"],
        stdout=log, stderr=subprocess.STDOUT, env=env,
    )
    pin_cfg = os.path.join(workdir, "config_pin.json")
    with open(pin_cfg, "w", encoding="utf-8") as f:
        json.dump({"alias": "PinDaemon", "port": PIN_PORT, "pin": PIN}, f)
    pin_proc = subprocess.Popen(
        [exe, "-config", pin_cfg, "-port", str(PIN_PORT), "-dir", os.path.join(workdir, "dl2"), "-no-multicast-listen"],
        stdout=log, stderr=subprocess.STDOUT, env=env,
    )

    try:
        ok = wait_port(PORT) and wait_port(PIN_PORT)
        check("daemon listens on both ports", ok)
        if not ok:
            return

        # --- status page / info -------------------------------------------------
        status, raw = request("GET", PORT, "/")
        check("GET / -> 200", status == 200, str(status))
        check("GET / mentions alias", b"TestDaemon" in raw, raw[:80])

        status, raw = request("GET", PORT, "/api/localsend/v2/info")
        info = json_of(raw) or {}
        check("GET info -> 200", status == 200, str(status))
        check("info has alias", info.get("alias") == "TestDaemon", str(info))
        check("info has fingerprint", len(info.get("fingerprint", "")) == 32, str(info.get("fingerprint")))
        check("info omits port/protocol", "port" not in info and "protocol" not in info, str(info))

        # --- register -----------------------------------------------------------
        peer = {
            "alias": "PC", "version": "2.2", "deviceModel": "Windows",
            "deviceType": "desktop", "fingerprint": "f" * 32,
            "port": 53317, "protocol": "http", "download": False,
        }
        status, raw = request("POST", PORT, "/api/localsend/v2/register", peer)
        reg = json_of(raw) or {}
        check("register -> 200 + our fingerprint", status == 200 and reg.get("fingerprint") == info.get("fingerprint"), f"{status} {reg}")

        # --- prepare-upload -----------------------------------------------------
        a_body = b"hello"
        b_body = b"abc"
        files = {
            "1": {"id": "1", "fileName": "a.txt", "size": len(a_body), "fileType": "text/plain"},
            "2": {"id": "2", "fileName": "sub/dir/b.txt", "size": len(b_body), "fileType": "text/plain"},
        }
        status, raw = request("POST", PORT, "/api/localsend/v2/prepare-upload", {"info": peer, "files": files})
        prep = json_of(raw) or {}
        sid = prep.get("sessionId")
        tokens = prep.get("files") or {}
        check("prepare-upload -> 200 + session", status == 200 and bool(sid), f"{status} {prep}")
        check("prepare-upload issues both tokens", set(tokens) == {"1", "2"}, str(tokens))

        status, _ = request("POST", PORT, "/api/localsend/v2/prepare-upload", {"info": peer, "files": files})
        check("second prepare-upload -> 409 (busy)", status == 409, str(status))

        status, _ = request("POST", PORT, "/api/localsend/v2/prepare-upload", {"info": peer, "files": {}})
        check("prepare-upload without files -> 409 or 400", status in (400, 409), str(status))

        # --- upload -------------------------------------------------------------
        q = f"?sessionId={sid}&fileId=1&token=deadbeef"
        status, _ = request("POST", PORT, "/api/localsend/v2/upload" + q, a_body, "application/octet-stream")
        check("upload with wrong token -> 403", status == 403, str(status))

        q = f"?sessionId={sid}&fileId=1&token={tokens['1']}"
        status, _ = request("POST", PORT, "/api/localsend/v2/upload" + q, a_body, "application/octet-stream")
        check("upload file 1 -> 200", status == 200, str(status))
        p1 = os.path.join(dl, "a.txt")
        check("file 1 content", os.path.exists(p1) and open(p1, "rb").read() == a_body)

        q = f"?sessionId={sid}&fileId=2&token={tokens['2']}"
        status, _ = request("POST", PORT, "/api/localsend/v2/upload" + q, b_body, "application/octet-stream")
        check("upload nested file 2 -> 200", status == 200, str(status))
        p2 = os.path.join(dl, "sub", "dir", "b.txt")
        check("nested file created", os.path.exists(p2) and open(p2, "rb").read() == b_body, p2)

        # session should be gone now
        status, _ = request("POST", PORT, "/api/localsend/v2/cancel?sessionId=" + str(sid))
        check("cancel finished session -> 200", status == 200, str(status))

        # --- traversal + collision ---------------------------------------------
        evil = {"id": "9", "fileName": "../../evil.txt", "size": 3, "fileType": "text/plain"}
        status, raw = request("POST", PORT, "/api/localsend/v2/prepare-upload", {"info": peer, "files": {"9": evil}})
        prep = json_of(raw) or {}
        sid2, tok2 = prep.get("sessionId"), (prep.get("files") or {}).get("9")
        status, _ = request("POST", PORT, f"/api/localsend/v2/upload?sessionId={sid2}&fileId=9&token={tok2}", b"xyz", "application/octet-stream")
        inside = os.path.join(dl, "evil.txt")
        escaped = os.path.abspath(os.path.join(dl, "..", "..", "evil.txt"))
        check("traversal stays inside download dir", status == 200 and os.path.exists(inside) and not os.path.exists(escaped), f"{status} {inside}")

        status, raw = request("POST", PORT, "/api/localsend/v2/prepare-upload", {"info": peer, "files": {"1": {"id": "1", "fileName": "a.txt", "size": 5, "fileType": "text/plain"}}})
        prep = json_of(raw) or {}
        sid3, tok3 = prep.get("sessionId"), (prep.get("files") or {}).get("1")
        status, _ = request("POST", PORT, f"/api/localsend/v2/upload?sessionId={sid3}&fileId=1&token={tok3}", b"again", "application/octet-stream")
        dup = os.path.join(dl, "a (1).txt")
        check("duplicate name -> 'a (1).txt'", status == 200 and os.path.exists(dup) and open(dup, "rb").read() == b"again")

        # size mismatch must be rejected
        status, raw = request("POST", PORT, "/api/localsend/v2/prepare-upload", {"info": peer, "files": {"1": {"id": "1", "fileName": "short.txt", "size": 99, "fileType": "text/plain"}}})
        prep = json_of(raw) or {}
        sid4, tok4 = prep.get("sessionId"), (prep.get("files") or {}).get("1")
        status, _ = request("POST", PORT, f"/api/localsend/v2/upload?sessionId={sid4}&fileId=1&token={tok4}", b"tooshort", "application/octet-stream")
        check("size mismatch -> 500", status == 500, str(status))

        # --- PIN ----------------------------------------------------------------
        status, _ = request("POST", PIN_PORT, "/api/localsend/v2/prepare-upload", {"info": peer, "files": files})
        check("pin daemon rejects without pin -> 401", status == 401, str(status))
        status, raw = request("POST", PIN_PORT, "/api/localsend/v2/prepare-upload?pin=" + PIN, {"info": peer, "files": files})
        check("pin daemon accepts with pin -> 200", status == 200, str(status))
        status, _ = request("POST", PIN_PORT, "/api/localsend/v2/prepare-upload?pin=wrong", {"info": peer, "files": files})
        check("pin daemon rejects wrong pin -> 401", status == 401, str(status))

        # --- mirror mode --------------------------------------------------------
        mirror_checks(exe, workdir)

        # --- model without an app override --------------------------------------
        model_checks(exe, workdir)

        # --- yield / standby ----------------------------------------------------
        yield_checks(exe, workdir)
    finally:
        for p in (proc, pin_proc):
            p.terminate()
        log.close()

    print()
    failed = [r for r in results if not r[1]]
    print(f"{len(results) - len(failed)}/{len(results)} checks passed")
    if failed:
        print("daemon log:", os.path.join(workdir, "daemon.log"))
        print(open(os.path.join(workdir, "daemon.log"), "r", encoding="utf-8", errors="replace").read()[-3000:])
        sys.exit(1)
    shutil.rmtree(workdir, ignore_errors=True)


if __name__ == "__main__":
    main()
