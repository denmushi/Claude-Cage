import hashlib
import os
import runpy
import signal
import subprocess
import sys
import tempfile
import textwrap
import unittest
from unittest.mock import patch
from pathlib import Path

SOURCE = Path(__file__).with_name("data-relocate.py")
ACCOUNT = "3b604337ab587cb90026d295"


def snapshot(root):
    """Every entry with its bytes, mode, times and file identity."""
    result = {}
    for directory, subdirectories, files in os.walk(root):
        subdirectories.sort()
        for name in sorted(subdirectories + files):
            path = os.path.join(directory, name)
            relative = os.path.relpath(path, root)
            info = os.lstat(path)
            entry = {"mode": info.st_mode, "uid": info.st_uid, "mtime": info.st_mtime_ns, "inode": (info.st_dev, info.st_ino)}
            if os.path.isdir(path) and not os.path.islink(path):
                # Adding the marker or following a link changes the time of
                # the directory that holds it, nothing else.
                del entry["mtime"]
            if os.path.islink(path):
                entry["link"] = os.readlink(path)
            elif os.path.isfile(path):
                entry["sha256"] = hashlib.sha256(Path(path).read_bytes()).hexdigest()
                entry["size"] = info.st_size
            result[relative] = entry
    return result


class Relocation(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.home = os.path.realpath(self.temporary.name)
        # Every path the tests touch lies inside this temporary home.
        self.assertTrue(self.home.startswith(os.path.realpath(tempfile.gettempdir()) + os.sep))
        self.share = os.path.join(self.home, ".local", "share")
        self.former = os.path.join(self.share, "cage")
        self.current = os.path.join(self.share, "workbench")
        self.module = runpy.run_path(str(SOURCE))

    def tearDown(self):
        self.temporary.cleanup()

    def inside(self, path):
        self.assertTrue(os.path.realpath(path).startswith(self.home + os.sep), path)

    def former_layout(self):
        def write(relative, data, mode=0o600):
            path = os.path.join(self.former, relative)
            os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
            with open(path, "wb") as stream:
                stream.write(data)
            os.chmod(path, mode)
            os.utime(path, ns=(1_700_000_000_123_456_789, 1_700_000_000_123_456_789))
        config = os.path.join("claude-accounts", ACCOUNT, "config")
        write(os.path.join(config, ".credentials.json"), b'{"claudeAiOauth":{"refreshToken":"r"}}')
        write(os.path.join(config, ".claude.json"), b'{"oauthAccount":{"emailAddress":"a@example.com"}}')
        write(os.path.join(config, "projects", "-home-x-p", "s.jsonl"), os.urandom(200_000))
        write(os.path.join("claude-accounts", ACCOUNT, "quota.json"), b"{}")
        write(os.path.join("claude-shared", "backups", "runtime-memory", "m.md"), "记忆\n".encode())
        write(os.path.join("attachments", "files", "a.bin"), os.urandom(4096), 0o640)
        write(os.path.join("desktop-downloads", "report.pdf"), os.urandom(1024))
        write(os.path.join("mobile-cli-identities", "sid"), b"{}")
        write(os.path.join("cli-channels", "c", "state.json"), b"{}")
        os.makedirs(os.path.join(self.home, ".claude", "skills"), exist_ok=True)
        os.symlink(os.path.join(self.home, ".claude", "skills"), os.path.join(self.former, config, "skills"))
        os.symlink("../quota.json", os.path.join(self.former, config, "quota-link"))
        os.symlink(os.path.join(self.former, "attachments", "files"), os.path.join(self.former, "attachments", "latest"))
        os.chmod(self.former, 0o700)
        return snapshot(self.former)

    def assert_moved(self, before):
        self.assertTrue(os.path.islink(self.former))
        self.assertEqual(os.readlink(self.former), "workbench")
        self.assertTrue(os.path.isdir(self.current) and not os.path.islink(self.current))
        after = snapshot(self.current)
        marker = after.pop(".relocated", None)
        self.assertIsNotNone(marker)
        before = dict(before)
        before.pop(".relocated", None)
        # The link that named the former absolute path follows the data;
        # it is a new link with the same meaning.
        moved_link = os.path.join("attachments", "latest")
        self.assertEqual(before[moved_link]["link"], os.path.join(self.former, "attachments", "files"))
        self.assertEqual(after[moved_link]["link"], os.path.join(self.current, "attachments", "files"))
        before.pop(moved_link)
        after.pop(moved_link)
        self.assertEqual(before, after)
        # Readable under both names, byte for byte.
        config = os.path.join("claude-accounts", ACCOUNT, "config", ".credentials.json")
        self.assertEqual(Path(self.former, config).read_bytes(), Path(self.current, config).read_bytes())
        self.inside(self.current)

    def run_script(self, *extra):
        return subprocess.run([sys.executable, "-I", str(SOURCE), self.home, "20261120T000000Z", *extra],
                              capture_output=True, text=True, env={"PATH": os.environ.get("PATH", ""), "HOME": self.home})

    def test_new_environment_is_left_alone(self):
        self.assertEqual(self.module["relocate"](self.home, "s"), "nothing")
        self.assertFalse(os.path.lexists(self.share))

    def test_move_keeps_every_byte_and_is_repeatable(self):
        before = self.former_layout()
        result = self.run_script()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assert_moved(before)
        moved = snapshot(self.current)
        for _ in range(2):
            self.assertEqual(self.module["relocate"](self.home, "again"), "linked")
            self.assertEqual(snapshot(self.current), moved)
        self.assertEqual(sorted(os.listdir(self.share)), ["cage", "workbench"])

    def test_killed_after_the_rename_finishes_on_the_next_run(self):
        before = self.former_layout()
        program = ("import os,runpy,signal,sys\n"
                   "m=runpy.run_path(sys.argv[1])\n"
                   "m['relocate'].__globals__['link_former']=lambda share: os.kill(os.getpid(), signal.SIGKILL)\n"
                   "m['relocate'](sys.argv[2],'s')\n")
        killed = subprocess.run([sys.executable, "-I", "-c", program, str(SOURCE), self.home])
        self.assertEqual(killed.returncode, -signal.SIGKILL)
        self.assertFalse(os.path.lexists(self.former))
        self.assertTrue(os.path.isdir(self.current))
        self.assertEqual(self.module["relocate"](self.home, "s"), "linked")
        self.assert_moved(before)

    def test_killed_before_the_rename_starts_again(self):
        before = self.former_layout()
        program = ("import os,runpy,signal,sys\n"
                   "m=runpy.run_path(sys.argv[1])\n"
                   "g=m['relocate'].__globals__\n"
                   "real=g['os'].rename\n"
                   "class Os: pass\n"
                   "def rename(a,b):\n"
                   "  if a.endswith('/cage'): os.kill(os.getpid(), signal.SIGKILL)\n"
                   "  real(a,b)\n"
                   "import types\n"
                   "g['os']=types.SimpleNamespace(**{k:getattr(os,k) for k in dir(os) if not k.startswith('__')})\n"
                   "g['os'].rename=rename\n"
                   "m['relocate'](sys.argv[2],'s')\n")
        killed = subprocess.run([sys.executable, "-I", "-c", program, str(SOURCE), self.home])
        self.assertEqual(killed.returncode, -signal.SIGKILL)
        self.assertTrue(os.path.isdir(self.former) and not os.path.islink(self.former))
        self.assertFalse(os.path.lexists(self.current))
        self.assertEqual(self.module["relocate"](self.home, "s"), "moved")
        self.assert_moved(before)

    def test_recreated_former_directory_is_recovered_on_retry(self):
        self.former_layout()
        config = Path("claude-accounts", ACCOUNT, "config")
        original = config / "projects/-home-x-p/s.jsonl"
        later = config / "projects/-home-x-p/later.jsonl"
        other = Path("claude-accounts/new-account/config/projects/project/new.jsonl")
        metadata = config / ".claude.json"
        first_history = Path(self.former, original).read_bytes()
        first_metadata = Path(self.former, metadata).read_bytes()
        program = (
            "import os,runpy,signal,sys\n"
            "m=runpy.run_path(sys.argv[1])\n"
            "g=m['relocate'].__globals__\n"
            "g[sys.argv[3]]=lambda *args: os.kill(os.getpid(), signal.SIGKILL)\n"
            "m['relocate'](sys.argv[2],'s')\n"
        )

        def interrupt(function):
            stopped = subprocess.run([sys.executable, "-I", "-c", program, str(SOURCE), self.home, function])
            self.assertEqual(stopped.returncode, -signal.SIGKILL)

        interrupt("link_former")
        self.assertFalse(os.path.lexists(self.former))
        for pathname, content in ((later, b"later history"), (other, b"new account"), (metadata, b"new metadata")):
            path = Path(self.former, pathname)
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)
        # Retry can itself stop after linking the former name, before merging.
        interrupt("merge_recovered")
        result = self.run_script()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(os.readlink(self.former), "workbench")
        for root in (self.former, self.current):
            self.assertEqual(Path(root, original).read_bytes(), first_history)
            self.assertEqual(Path(root, later).read_bytes(), b"later history")
            self.assertEqual(Path(root, other).read_bytes(), b"new account")
            self.assertEqual(Path(root, metadata).read_bytes(), first_metadata)
        recovery, = Path(self.share).glob("workbench.recovered-*")
        self.assertEqual(Path(recovery, "cage", metadata).read_bytes(), b"new metadata")
        self.assertEqual(self.module["relocate"](self.home, "s"), "linked")

    def test_cross_device_recovery_preserves_live_and_static_data(self):
        volume = None
        try:
            if os.stat("/dev/shm").st_dev != os.stat(self.home).st_dev:
                volume = tempfile.TemporaryDirectory(dir="/dev/shm")
        except OSError:
            pass
        if volume is not None:
            self.addCleanup(volume.cleanup)
        external = Path(volume.name if volume is not None else self.home, "legacy-data")
        external.mkdir()
        Path(self.share).mkdir(parents=True)
        Path(self.former).symlink_to(external)
        (external / "original.txt").write_bytes(b"original data")

        program = textwrap.dedent("""\
            import errno, os, runpy, signal, sys
            from pathlib import Path
            script, home, phase, emulate = sys.argv[1:]
            module = runpy.run_path(script)
            functions = module["relocate"].__globals__

            def kill():
                os.kill(os.getpid(), signal.SIGKILL)

            if phase == "rename":
                functions["link_former"] = lambda _: kill()
            link = os.link
            share = Path(home) / ".local/share"

            def link_entry(source, target, **kwargs):
                source_path = Path(source)
                if emulate == "True" and source_path.is_relative_to(share):
                    first = source_path.relative_to(share).parts[0]
                    if first.startswith("workbench.recovered-"):
                        raise OSError(errno.EXDEV, "test: source on another device")
                if source_path.parent.name.startswith(".recover-copy-") and Path(target).name == "race.txt":
                    with Path(target).open("xb") as concurrent:
                        concurrent.write(b"concurrent data")
                return link(source, target, **kwargs)

            os.link = link_entry

            def copy_file(source, destination):
                if phase == "partial":
                    destination.write(source.read(3))
                    destination.flush()
                    kill()
                destination.write(b"x" * len(source.read()))

            if phase in ("partial", "corrupt"):
                functions["shutil"].copyfileobj = copy_file
            sys.argv = [script, home, "test"]
            module["main"]()
        """)

        def run(phase):
            return subprocess.run(
                [sys.executable, "-I", "-c", program, str(SOURCE), self.home, phase, str(volume is None)],
                capture_output=True, text=True,
            )

        self.assertEqual(run("rename").returncode, -signal.SIGKILL)
        self.assertFalse(os.path.lexists(self.former))
        Path(self.former).mkdir()
        Path(self.former, "original.txt").write_bytes(b"conflicting data")
        recovered = Path(self.former, "later.txt")
        recovered.write_bytes(b"data written after the rename")
        recovered.chmod(0o640)
        os.utime(recovered, ns=(1_700_000_000_123_456_789,) * 2)
        expected = recovered.stat()
        Path(self.former, "latest").symlink_to("later.txt")
        history = Path("claude-accounts", ACCOUNT, "config/projects/project/session.jsonl")
        Path(self.former, history).parent.mkdir(parents=True)
        writer = Path(self.former, history).open("ab")
        self.addCleanup(writer.close)
        first = b'{"type":"user","message":"first"}\n'
        second = b'{"type":"assistant","message":"second"}\n'
        writer.write(first)
        writer.flush()

        self.assertEqual(run("partial").returncode, -signal.SIGKILL)
        self.assertFalse(Path(self.current, "later.txt").exists())
        bad = run("corrupt")
        self.assertNotEqual(bad.returncode, 0)
        self.assertIn("copy did not verify", bad.stderr)
        self.assertFalse(Path(self.current, "later.txt").exists())

        recovery, = Path(self.share).glob("workbench.recovered-*")
        parked = recovery / "cage"
        (parked / "race.txt").write_bytes(b"parked data")
        resumed = run("resume")
        self.assertEqual(resumed.returncode, 0, resumed.stderr)
        self.assertEqual(os.readlink(self.former), "workbench")
        self.assertTrue(Path(self.current, history).is_symlink())
        for root in (self.former, self.current):
            self.assertEqual(Path(root, history).read_bytes(), first)
            self.assertTrue(os.path.samestat(Path(root, history).stat(), os.fstat(writer.fileno())))
        writer.write(second)
        writer.flush()
        for _ in range(2):
            self.assertEqual(self.module["relocate"](self.home, "test"), "linked")
            for root in (self.former, self.current):
                self.assertEqual(Path(root, history).read_bytes(), first + second)
        for root in (self.former, self.current):
            self.assertEqual(Path(root, "original.txt").read_bytes(), b"original data")
            self.assertEqual(Path(root, "latest").read_bytes(), b"data written after the rename")
            self.assertEqual(Path(root, "race.txt").read_bytes(), b"concurrent data")
        final = Path(self.current, "later.txt").stat()
        self.assertEqual((final.st_mode, final.st_mtime_ns), (expected.st_mode, expected.st_mtime_ns))
        self.assertEqual((final.st_uid, final.st_gid), (expected.st_uid, expected.st_gid))
        self.assertNotEqual((final.st_dev, final.st_ino), (expected.st_dev, expected.st_ino))
        self.assertEqual((parked / "original.txt").read_bytes(), b"conflicting data")
        self.assertEqual((parked / "race.txt").read_bytes(), b"parked data")

    def test_marker_failure_keeps_current_directory_in_place(self):
        self.former_layout()
        Path(self.current).mkdir()
        original = Path(self.current, "data")
        original.write_bytes(b"existing")

        def unwritable(_):
            raise PermissionError("former directory is read-only")

        with patch.dict(self.module["relocate"].__globals__, write_marker=unwritable):
            with self.assertRaises(PermissionError):
                self.module["relocate"](self.home, "s")
        self.assertEqual(original.read_bytes(), b"existing")
        self.assertFalse(list(Path(self.share).glob("workbench.before-relocation-*")))

    def test_relink_preserves_existing_files_at_old_staging_names(self):
        self.former_layout()
        former_staging = Path(self.share, ".cage.link")
        former_staging.write_bytes(b"existing file")
        relink_staging = Path(self.former, "attachments", ".latest.relink")
        relink_staging.write_bytes(b"existing attachment")
        result = self.run_script()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(former_staging.read_bytes(), b"existing file")
        self.assertEqual(Path(self.current, "attachments", relink_staging.name).read_bytes(), b"existing attachment")
        self.assertEqual(os.readlink(Path(self.current, "attachments", "latest")),
                         os.path.join(self.current, "attachments", "files"))

    def test_data_already_at_the_current_name_is_set_aside_unchanged(self):
        before = self.former_layout()
        written = os.path.join(self.current, "claude-accounts", ACCOUNT, "config")
        os.makedirs(written)
        Path(written, ".claude.json").write_text("{}")
        early = snapshot(self.current)
        result = self.module["relocate"](self.home, "20261120T000000Z")
        aside = os.path.join(self.share, "workbench.before-relocation-20261120T000000Z")
        self.assertEqual(result, "moved, earlier data kept at " + aside)
        self.assertEqual(snapshot(aside), early)
        self.assert_moved(before)

    def test_mismatch_restores_the_former_names(self):
        before = self.former_layout()
        Path(self.share, "workbench").mkdir()
        Path(self.share, "workbench", "early").write_text("kept")
        early = snapshot(self.current)
        calls = []
        real = self.module["directories"]
        def changed(root):
            calls.append(root)
            found = real(root)
            if len(calls) == 2:
                found["claude-accounts"] = (0, 0)
            return found
        self.module["relocate"].__globals__["directories"] = changed
        with self.assertRaises(self.module["RelocationError"]):
            self.module["relocate"](self.home, "s")
        self.assertTrue(os.path.isdir(self.former) and not os.path.islink(self.former))
        restored = snapshot(self.former)
        restored.pop(".relocated")
        before.pop(".relocated", None)
        self.assertEqual(restored, before)
        self.assertEqual(snapshot(self.current), early)
        self.assertFalse(any(name.startswith("workbench.before") for name in os.listdir(self.share)))
        # Once the cause is gone, the next run moves the data.
        self.module["relocate"].__globals__["directories"] = real
        self.assertTrue(self.module["relocate"](self.home, "t").startswith("moved"))

    def test_data_that_cannot_be_renamed_stays_and_is_referenced(self):
        before = self.former_layout()
        g = self.module["relocate"].__globals__
        real = os.rename
        def rename(a, b):
            if a == self.former:
                raise OSError(18, "Invalid cross-device link")
            real(a, b)
        import types
        g["os"] = types.SimpleNamespace(**{k: getattr(os, k) for k in dir(os) if not k.startswith("__")})
        g["os"].rename = rename
        try:
            self.assertEqual(self.module["relocate"](self.home, "s"), "referenced")
        finally:
            g["os"] = os
        self.assertEqual(os.readlink(self.current), self.former)
        after = snapshot(self.former)
        after.pop(".relocated")
        before.pop(".relocated", None)
        self.assertEqual(after, before)
        self.assertEqual(self.module["relocate"](self.home, "s"), "referenced")

    def test_former_link_to_another_place_moves_as_a_link(self):
        elsewhere = os.path.join(self.home, "data")
        os.makedirs(os.path.join(elsewhere, "claude-accounts"))
        Path(elsewhere, "claude-accounts", "x").write_text("x")
        os.makedirs(self.share)
        os.symlink(elsewhere, self.former)
        self.assertEqual(self.module["relocate"](self.home, "s"), "moved")
        self.assertEqual(os.readlink(self.current), elsewhere)
        self.assertEqual(os.readlink(self.former), "workbench")
        self.assertEqual(Path(self.former, "claude-accounts", "x").read_text(), "x")

    def test_unrelated_file_at_the_former_name_is_left_alone(self):
        os.makedirs(self.share)
        Path(self.former).write_text("not ours")
        self.assertEqual(self.module["relocate"](self.home, "s"), "nothing")
        self.assertEqual(Path(self.former).read_text(), "not ours")
        self.assertFalse(os.path.lexists(self.current))

    def test_rollback_after_completion_returns_the_former_layout(self):
        before = self.former_layout()
        self.assertEqual(self.module["relocate"](self.home, "s"), "moved")
        self.module["rollback"](self.share)
        self.assertTrue(os.path.isdir(self.former) and not os.path.islink(self.former))
        self.assertFalse(os.path.lexists(self.current))
        after = snapshot(self.former)
        after.pop(".relocated")
        before.pop(".relocated", None)
        # The absolute link names the former path again; it is a new link.
        moved_link = os.path.join("attachments", "latest")
        self.assertEqual(after.pop(moved_link)["link"], before.pop(moved_link)["link"])
        self.assertEqual(after, before)


if __name__ == "__main__":
    unittest.main()
