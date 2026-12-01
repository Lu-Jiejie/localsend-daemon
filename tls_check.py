"""Ad-hoc check: does the daemon serve TLS with the app's own certificate?

Reads the real security context out of a LocalSend settings.json, builds a fake
FlutterSharedPreferences.xml from it, starts the daemon and compares the served
certificate's SHA-256 with the app's certificateHash.

Usage: python tls_check.py <path/to/settings.json> <path/to/localsend-daemon.exe>
"""

import hashlib
import html
import json
import os
import socket
import ssl
import subprocess
import sys
import tempfile
import time
import urllib.request


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def main():
    settings_path = sys.argv[1]
    exe = sys.argv[2]
    prefs_src = json.load(open(settings_path, encoding="utf-8"))
    sc = prefs_src["flutter.ls_security_context"]
    fp = json.loads(sc)["certificateHash"].upper()
    port = free_port()

    work = tempfile.mkdtemp(prefix="lsmirror-")
    xml = f"""<?xml version='1.0' encoding='utf-8' standalone='yes' ?>
<map>
    <string name="flutter.ls_alias">手机(TLS 测试)</string>
    <long name="flutter.ls_port" value="{port}" />
    <boolean name="flutter.ls_https" value="true" />
    <string name="flutter.ls_quick_save">on</string>
    <string name="flutter.ls_security_context">{html.escape(sc, quote=False)}</string>
</map>
"""
    prefs = os.path.join(work, "FlutterSharedPreferences.xml")
    with open(prefs, "w", encoding="utf-8") as f:
        f.write(xml)
    cfg = os.path.join(work, "config.json")
    with open(cfg, "w", encoding="utf-8") as f:
        json.dump({"download_dir": os.path.join(work, "dl")}, f)

    proc = subprocess.Popen(
        [exe, "-config", cfg, "-app-prefs", prefs, "-no-multicast-listen", "-no-yield"],
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, encoding="utf-8", errors="replace",
    )
    try:
        deadline = time.time() + 10
        while time.time() < deadline:
            with socket.socket() as s:
                s.settimeout(0.3)
                if s.connect_ex(("127.0.0.1", port)) == 0:
                    break
            time.sleep(0.1)

        ctx = ssl.create_default_context()
        ctx.check_hostname = False
        ctx.verify_mode = ssl.CERT_NONE
        with urllib.request.urlopen(f"https://127.0.0.1:{port}/api/localsend/v2/info", context=ctx, timeout=5) as r:
            info = json.loads(r.read())

        with socket.create_connection(("127.0.0.1", port)) as sock:
            with ctx.wrap_socket(sock, server_hostname="127.0.0.1") as ts:
                der = ts.getpeercert(binary_form=True)
        served = hashlib.sha256(der).hexdigest().upper()

        print("alias from app :", info["alias"] == "手机(TLS 测试)", info["alias"])
        print("fingerprint     :", info["fingerprint"].upper() == fp)
        print("served cert hash:", served)
        print("app  cert hash  :", fp)
        print("MATCH           :", served == fp)
        ok = served == fp and info["fingerprint"].upper() == fp
        print("RESULT:", "OK" if ok else "MISMATCH")
    finally:
        proc.terminate()
        out = proc.communicate()[0]
        print("--- daemon log ---")
        print(out[-900:])


if __name__ == "__main__":
    main()
