"""Issue #1397: QEMU's patched mkvenv.py must give venv/ensurepip (create) and
pip (ensuregroup) the caller's PATH with only the entries whose Path.resolve()
fails removed; everything else stays as it was, in order.

Usage: python -I scripts/qemu-mkvenv-path.test.py <QEMU source>/python/scripts/mkvenv.py
Windows CI runs it against the patched source when rebuilding QEMU.
"""
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location("mkvenv", sys.argv.pop(1))
mkvenv = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mkvenv)

UNRESOLVABLE = r"C:\cage-issue-1397-unresolvable"
UNRESOLVABLE_PATH = Path(UNRESOLVABLE)
ENTRIES = ["relative\\tools", "C:\\\u00dcn\u00efcode tools", UNRESOLVABLE, "C:\\Windows", "C:\\Windows", ""]
real_resolve = Path.resolve


def resolve(self, *args, **kwargs):
    # Compare Path objects, not os.fspath() strings: on Windows Path
    # normalizes separators (r"C:\x" -> "C:/x"), so a raw-string check
    # against UNRESOLVABLE never matches and no OSError is raised.
    if self == UNRESOLVABLE_PATH:
        raise OSError(22, "Simulated unresolvable PATH entry", os.fspath(self), 649)
    return real_resolve(self, *args, **kwargs)


def observe():
    """PATH in mkvenv and in a child started with inherited environment, as
    venv starts ensurepip and pip_install() starts pip."""
    child = subprocess.run(
        [sys.executable, "-I", "-c", "import json, os; print(json.dumps(os.environ.get('PATH')))"],
        capture_output=True, text=True, check=True,
    )
    return os.environ.get("PATH"), json.loads(child.stdout)


@unittest.skipUnless(os.name == "nt", "mkvenv filters PATH only on Windows")
class UnresolvablePathEntries(unittest.TestCase):
    def run_main(self, command, path):
        environment = {name: value for name, value in os.environ.items() if name.upper() != "PATH"}
        if path is not None:
            environment["PATH"] = path
        downstream = {"create": "make_venv", "ensuregroup": "ensure_group"}[command[0]]
        seen = []
        with mock.patch.dict(os.environ, environment, clear=True), \
                mock.patch.object(Path, "resolve", resolve), \
                mock.patch.object(sys, "argv", ["mkvenv.py", *command]), \
                mock.patch.object(mkvenv, downstream, lambda *args, **kwargs: seen.append(observe())):
            self.assertEqual(mkvenv.main(), 0)
        return seen[0]

    def test_create_and_ensuregroup_drop_only_unresolvable_entries(self):
        expected = os.pathsep.join(entry for entry in ENTRIES if entry != UNRESOLVABLE)
        for command in (["create", "pyvenv"], ["ensuregroup", "--dir", "wheels", "pythondeps.toml", "meson"]):
            with self.subTest(command=command[0]):
                self.assertEqual(self.run_main(command, os.pathsep.join(ENTRIES)), (expected, expected))

    def test_unset_or_empty_path_is_not_created(self):
        self.assertEqual(self.run_main(["create", "pyvenv"], None), (None, None))
        self.assertEqual(self.run_main(["create", "pyvenv"], "")[0], "")


if __name__ == "__main__":
    unittest.main(verbosity=2)
