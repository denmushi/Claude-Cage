"""Exercise the input socket with a busy GLib main loop, without a desktop."""
import ast
import json
import os
import socket
import socketserver
import tempfile
import threading
import unittest
from pathlib import Path

try:
    from gi.repository import GLib
except ImportError:
    GLib = None


@unittest.skipUnless(GLib, "requires PyGObject and GLib")
class NativeInputTest(unittest.TestCase):
    def test_busy_loop_still_delivers_text(self):
        # Load the socket handler without registering a global input engine.
        source = Path(__file__).with_name("native-ime.py")
        module = ast.parse(source.read_text())
        module.body = [node for node in module.body if isinstance(node, ast.ClassDef)
                       and node.name in ("Handler", "Server")]
        committed = []

        def apply(value):
            committed.append(value["text"])
            return {"available": True}

        scope = dict(globals(), active=None, probe_ready=False, apply=apply, limit=32768)
        exec(compile(module, str(source), "exec"), scope)
        loop = GLib.MainLoop()
        # A continuously ready, normal-priority source models a busy UI.
        busy = GLib.idle_add(lambda: True, priority=GLib.PRIORITY_DEFAULT)
        worker = threading.Thread(target=loop.run, daemon=True)
        worker.start()
        try:
            with tempfile.TemporaryDirectory() as root:
                path = str(Path(root) / "input.sock")
                with scope["Server"](path, scope["Handler"]) as server:
                    for text in ["a", "中文", "!"]:
                        with socket.socket(socket.AF_UNIX) as client:
                            client.settimeout(3)
                            client.connect(path)
                            client.sendall((json.dumps({"mode": "commit", "text": text}) + "\n").encode())
                            server.handle_request()
                            with client.makefile("rb") as response:
                                self.assertEqual(json.loads(response.readline()), {"available": True})
            self.assertEqual(committed, ["a", "中文", "!"])
        finally:
            GLib.source_remove(busy)
            loop.quit()
            worker.join(3)


if __name__ == "__main__":
    unittest.main()
