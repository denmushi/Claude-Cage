#!/usr/bin/python3
"""Compare a local email handoff with stock Chromium. No real login or debugging port.

In a disposable Debian guest with an en_US.UTF-8 locale and a private display:
dbus-run-session -- xvfb-run -a python3 -I scripts/account-browser-email-smoke.py
"""
import contextlib
import http.server
import json
import os
import queue
import runpy
import shutil
import subprocess
import tempfile
import threading
import time
from pathlib import Path
from urllib.parse import urlsplit

opener = Path(__file__).resolve().parents[1] / "internal/cage/desktop-auth-browser.py"
send = runpy.run_path(str(opener))["send_account_address"]
chromium = shutil.which("chromium")
events = queue.Queue()


class Page(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        path = urlsplit(self.path).path
        if path == "/mail":
            # The mailbox is on localhost and the login site on 127.0.0.1.
            script = f"location.href = '{origin}/magic-link?test=1'"
        elif path == "/login":
            script = """
                localStorage.flow = 'test';
                sessionStorage.original = 'yes';
                addEventListener('storage', e => {
                    if (e.key === 'verified') report('/done', {original: sessionStorage.original === 'yes'});
                });
                report('/ready', {languages: navigator.languages});
            """
        elif path == "/magic-link":
            events.put(("link", self.state()))
            script = """
                report('/verify', {
                    link: location.search === '?test=1', storage: localStorage.flow === 'test',
                    newTab: !sessionStorage.original, languages: navigator.languages
                }).then(() => localStorage.verified = 'yes');
            """
        elif path == "/check":
            script = "report('/check', {storage: localStorage.flow === 'test'})"
        else:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.send_header("Cache-Control", "no-store")
        if path == "/login":
            self.send_header("Set-Cookie", "flow=test; HttpOnly; SameSite=Lax; Path=/; Max-Age=600")
            self.send_header("Set-Cookie", "strict=test; HttpOnly; SameSite=Strict; Path=/")
        self.end_headers()
        self.wfile.write(b"""<!doctype html><script>
            function report(path, data) {
                return fetch(path, {method: 'POST', body: JSON.stringify(data)});
            }
        """ + script.encode() + b"</script>")

    def state(self):
        cookies = self.headers.get("Cookie", "").split("; ")
        return dict(language=self.headers.get("Accept-Language"), site=self.headers.get("Sec-Fetch-Site"),
                    flow="flow=test" in cookies, strict="strict=test" in cookies)

    def do_POST(self):
        data = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        events.put((self.path, self.state() | data))
        self.send_response(204)
        self.end_headers()


def receive(expected):
    name, data = events.get(timeout=20)
    assert name == expected, (expected, name)
    return data


@contextlib.contextmanager
def browser(home, mode, first):
    runtime = home / "run"
    runtime.mkdir(mode=0o700, parents=True, exist_ok=True)
    (runtime / "browser-language").write_text("en-US")
    env = {k: os.environ[k] for k in ("DISPLAY", "XAUTHORITY", "DBUS_SESSION_BUS_ADDRESS", "PATH",
                                     "XDG_CURRENT_DESKTOP", "TZ") if k in os.environ}
    env.update(HOME=str(home), XDG_RUNTIME_DIR=str(runtime), LANG="en_US.UTF-8", LC_ALL="en_US.UTF-8")
    options = dict(cwd=home, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    if mode == "native":
        process = subprocess.Popen([chromium, first], **options)
    else:
        process = subprocess.Popen(["/usr/bin/python3", "-I", opener, "--serve", mode], **options)

    def open_tab(url):
        if mode == "native":
            subprocess.run([chromium, url], timeout=10, check=True, **options)
        elif send(socket, url):
            raise RuntimeError(f"{mode} could not open a tab")

    try:
        if mode != "native":
            socket = runtime / "account-browser.sock"
            deadline = time.monotonic() + 10
            while not socket.exists():
                if process.poll() is not None or time.monotonic() > deadline:
                    raise RuntimeError(f"{mode} did not start")
                time.sleep(.05)
            open_tab(first)
        yield open_tab
    finally:
        process.terminate()
        process.wait(timeout=10)


def handoff(root, mode):
    home = root / mode
    if mode == "start":
        # Cover a Desktop upgrading an old single-language profile, as
        # well as a standalone account browser starting with no preferences.
        prefs = home / ".config/chromium/Default/Preferences"
        prefs.parent.mkdir(parents=True)
        prefs.write_text('{"intl":{"accept_languages":"en-US","selected_languages":"en-US"}}')
    with browser(home, mode, origin + "/login") as open_tab:
        ready = receive("/ready")
        if mode == "browser":
            with browser(root / "other", mode, origin + "/check"):
                other = receive("/check")
                assert not other["flow"] and not other["strict"] and not other["storage"], other
        open_tab(origin.replace("127.0.0.1", "localhost") + "/mail")
        link, verify, done = receive("link"), receive("/verify"), receive("/done")
        assert link["site"] == "cross-site" and link["flow"] and not link["strict"], link
        assert verify["flow"] and verify["strict"] and verify["link"] and verify["storage"], verify
        assert verify["newTab"] and done["original"], done
    if mode != "native":
        with browser(home, mode, origin + "/check"):
            saved = receive("/check")
            assert saved["flow"] and saved["storage"], saved
            assert saved["language"] == verify["language"], saved
    print(mode, ready["languages"], verify["language"], flush=True)
    return ready, link, verify, done


if __name__ == "__main__":
    if not chromium or not os.getuid() or not __debug__:
        raise SystemExit("Run as a regular user with Chromium and Python assertions enabled")
    with tempfile.TemporaryDirectory() as tmp, http.server.ThreadingHTTPServer(("127.0.0.1", 0), Page) as server:
        origin = f"http://127.0.0.1:{server.server_port}"
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            native = handoff(Path(tmp), "native")
            assert native[0]["languages"] == ["en-US", "en"], native[0]
            for mode in ("browser", "start"):
                result = handoff(Path(tmp), mode)
                assert result == native, (mode, result, native)
        finally:
            server.shutdown()
