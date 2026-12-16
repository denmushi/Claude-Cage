import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import guest_hostname


class GuestHostnameTest(unittest.TestCase):
    def test_hosts_keeps_unrelated_entries(self):
        original = b"127.0.0.1 localhost\n127.0.1.1\told alias # old\n192.0.2.3 old\n"
        renamed = guest_hostname.rename_hosts(original, b"old", b"new")
        self.assertEqual(renamed, b"127.0.0.1 localhost\n127.0.1.1\tnew alias # old\n192.0.2.3 old\n")
        self.assertEqual(
            guest_hostname.rename_hosts(b"127.0.0.1 localhost", b"old", b"new"),
            b"127.0.0.1 localhost\n127.0.1.1\tnew\n",
        )

    def test_restore_recovers_exact_files_after_partial_write(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            hostname = root / "hostname"
            hosts = root / "hosts"
            backup = root / "state" / "hostname-change.json"
            original_hosts = b"127.0.0.1 localhost\n127.0.1.1 old other\n"
            hostname.write_bytes(b"old\n")
            hosts.write_bytes(original_hosts)
            with (
                patch.multiple(guest_hostname, HOSTNAME=hostname, HOSTS=hosts, BACKUP=backup),
                patch.object(guest_hostname.socket, "gethostname", return_value="old"),
                patch.object(guest_hostname.subprocess, "run") as set_hostname,
            ):
                set_hostname.side_effect = [OSError("cannot change the active hostname"), None]
                with self.assertRaises(OSError):
                    guest_hostname.change("old", "new")
                self.assertEqual(hostname.read_bytes(), b"new\n")
                self.assertTrue(backup.is_file())
                self.assertEqual(backup.stat().st_mode & 0o777, 0o600)
                guest_hostname.restore("old", "new")
                self.assertEqual(hostname.read_bytes(), b"old\n")
                self.assertEqual(hosts.read_bytes(), original_hosts)
                set_hostname.assert_called_with(["hostname", "--", "old"], check=True)

    def test_script_uses_neutral_paths_and_wording(self):
        source = Path(guest_hostname.__file__).read_text(encoding="utf-8").lower()
        for forbidden in ("claude-cage", "cage", "guest", "vm"):
            self.assertNotIn(forbidden, source)
        self.assertEqual(guest_hostname.BACKUP, Path("/var/lib/misc/hostname-change.json"))
        self.assertEqual(guest_hostname.LOCK, Path("/run/lock/hostname-change.lock"))
