#!/usr/bin/env python3
"""Smoke test for localsend-recv.

Spawns the daemon on a spare port and exercises the whole v2.2 receiver flow the
way a LocalSend peer would:  register -> info -> prepare-upload -> upload -> done,
plus the error paths (wrong token, PIN required, traversal, collisions).

Usage:  python test_smoke.py /path/to/localsend-recv[.exe]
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


def json_of(raw):
    try:
        return json.loads(raw.decode())
    except Exception:
        return None


results = []


def check(name, ok, detail=""):
    results.append((name, ok, detail))
    print(("PASS  " if ok else "FAIL  ") + name + (f"  [{detail}]" if detail and not ok else ""))


def main():
    try:  # keep non-ASCII aliases printable on a GBK console
        sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    except Exception:
        pass
    exe = sys.argv[1] if len(sys.argv) > 1 else "localsend-recv.exe"
    workdir = tempfile.mkdtemp(prefix="lsrecv-")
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
