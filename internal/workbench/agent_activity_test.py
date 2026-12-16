"""Exercise the guest probe against registrations, process generations and live writer descriptors."""
import datetime
import importlib.util
import json
from pathlib import Path
import tempfile
import time
import unittest
from unittest.mock import patch
import uuid

spec = importlib.util.spec_from_file_location("activity", Path(__file__).with_name("agent_activity.py"))
activity = importlib.util.module_from_spec(spec)
spec.loader.exec_module(activity)


class GuestActivityTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.proc = self.root / "proc"
        self.proc.mkdir()
        fake_proc = patch.object(activity, "PROC", self.proc)
        fake_proc.start()
        self.addCleanup(fake_proc.stop)
        self.now = time.time()
        self.registry = self.root / ".claude/sessions"
        self.registry.mkdir(parents=True)

    def process(self, pid):
        proc = self.proc / str(pid)
        proc.mkdir()
        (proc / "fd").mkdir()
        (proc / "fdinfo").mkdir()
        fields = ["S", "1", str(pid), "1", "6", str(pid)] + ["0"] * 13 + ["1000"]
        (proc / "stat").write_text(str(pid) + " (app ) works) " + " ".join(fields))
        (proc / "cmdline").write_bytes(b"codex\0")
        (proc / "environ").write_bytes(b"TERM_SESSION_ID=" + b"c" * 32 + b"\0")
        return proc

    def claude(self, registry, session, pid, status, reason=None):
        registry.mkdir(parents=True, exist_ok=True)
        exe = self.proc / str(pid) / "exe"
        if not exe.is_symlink():
            exe.symlink_to("/usr/local/bin/claude")
        row = {"sessionId": session, "pid": pid, "procStart": "1000", "kind": "interactive",
               "entrypoint": "cli", "status": status, "waitingFor": reason,
               "statusUpdatedAt": int((self.now - 300) * 1000), "name": "private prompt"}
        (registry / (str(pid) + ".json")).write_text(json.dumps(row))

    def claude_snapshot(self, when):
        snap = {"tasks": [], "unknown": False}
        activity.observe_claude(self.root, snap, when)
        return snap

    def test_parallel_accounts_approval_and_exit(self):
        session = str(uuid.uuid4())
        other = self.root / ".local/share/cage/claude-accounts/private-account/config/sessions"
        owner, child = self.process(314), self.process(315)
        self.claude(self.registry, session, 314, "waiting", "permission prompt")
        self.claude(other, session, 315, "busy")
        snap = self.claude_snapshot(self.now)
        self.assertFalse(snap["unknown"])
        self.assertEqual({"running", "approval"}, {task["state"] for task in snap["tasks"]})
        approval = next(t for t in snap["tasks"] if t["state"] == "approval")
        self.assertEqual(300, approval["ageSeconds"])
        self.assertNotIn("private", json.dumps(snap))
        self.assertNotIn(session, json.dumps(snap))
        later = self.claude_snapshot(self.now + 120)
        self.assertIn({**approval, "ageSeconds": 420}, later["tasks"])
        self.claude(self.registry, session, 314, "waiting", "input needed")
        self.assertEqual(["running"], [t["state"] for t in self.claude_snapshot(self.now)["tasks"]])
        # A reused PID with an abandoned busy registration cannot hold awake.
        (child / "stat").write_text((child / "stat").read_text()[:-4] + "2345")
        self.assertEqual([], self.claude_snapshot(self.now)["tasks"])
        (owner / "stat").unlink()
        self.assertEqual([], self.claude_snapshot(self.now)["tasks"])

    def test_managed_account_in_a_fresh_environment(self):
        registry = self.root / ".local/share/workbench/claude-accounts" / ("a" * 24) / "config/sessions"
        self.process(315)
        self.claude(registry, str(uuid.uuid4()), 315, "busy")
        self.assertEqual(["running"], [task["state"] for task in self.claude_snapshot(self.now)["tasks"]])

    def writer(self, proc, source, state, fd=4):
        sid = str(uuid.uuid4())
        path = self.root / "sessions" / ("rollout-2026-11-10T00-00-00-" + sid + ".jsonl")
        path.parent.mkdir(exist_ok=True)
        rows = [{"type": "session_meta", "payload": {"source": source, "id": sid}}]
        rows.extend(self.event(t) for t in state)
        path.write_bytes(b"".join(json.dumps(row).encode() + b"\n" for row in rows))
        (proc / "fd" / str(fd)).symlink_to(path)
        (proc / "fdinfo" / str(fd)).write_text("flags:\t02402002\n")
        return path

    def event(self, state):
        return {"type": "event_msg", "payload": {"type": state}, "timestamp":
                datetime.datetime.fromtimestamp(self.now - 5, datetime.timezone.utc).isoformat()}

    def sample_codex(self, proc, when=None):
        when = self.now if when is None else when
        return activity.observe_codex_process(proc, when, 1000 / activity.TICKS + 50 + when - self.now)

    def test_live_codex_writer_idle_rollout_and_child(self):
        proc = self.process(44)
        root = self.writer(proc, "cli", ["task_started"])
        child = self.writer(proc, {"subagent": {"thread_spawn": {}}}, ["task_started"], 5)
        self.writer(proc, "exec", ["task_started"], 6)
        (proc / "fdinfo/6").write_text("flags:\t0100000\n")
        tasks, bindings, unknown = self.sample_codex(proc)
        self.assertFalse(unknown)
        self.assertEqual(2, len(tasks))
        self.assertEqual(1, len(bindings))
        self.assertIn(bindings[0]["taskId"], [t["id"] for t in tasks])
        self.assertAlmostEqual(50, bindings[0]["processAgeSeconds"])
        # No CPU or output heartbeat is needed while the same owner still
        # holds an open turn. A completed main turn leaves its child intact.
        self.assertEqual(tasks, self.sample_codex(proc, self.now + 600)[0])
        with root.open("a") as stream:
            print(json.dumps(self.event("task_complete")), file=stream)
        remaining, bindings, _ = self.sample_codex(proc)
        self.assertAlmostEqual(5, bindings[0]["idleSinceSeconds"], places=4)
        self.assertEqual(1, len(remaining))
        self.assertNotEqual(bindings[0]["taskId"], remaining[0]["id"])
        with child.open("a") as stream:
            print(json.dumps(self.event("turn_aborted")), file=stream)
        self.assertEqual([], self.sample_codex(proc)[0])
        (proc / "stat").unlink()  # Agent was killed, even if files remain.
        self.assertEqual(([], [], False), self.sample_codex(proc))

    def test_unconfirmed_tool_wait_requires_live_foreground(self):
        proc = self.process(45)
        path = self.writer(proc, "cli", ["task_started"])
        with path.open("a") as stream:
            print(json.dumps({"type": "response_item", "payload": {
                "type": "function_call", "call_id": "c", "arguments": "private"}}), file=stream)
        tasks, bindings, unknown = self.sample_codex(proc)
        self.assertFalse(unknown)
        self.assertEqual([], tasks)
        self.assertTrue(bindings[0]["unknown"])
        self.assertEqual("c" * 32, bindings[0]["terminalId"])
        (proc / "environ").write_bytes(b"")
        self.assertEqual(([], [], True), self.sample_codex(proc))
        with path.open("a") as stream:
            print(json.dumps({"type": "response_item", "payload": {
                "type": "function_call_output", "call_id": "c",
                "output": "x" * 40000}}), file=stream)
        self.assertEqual("running", self.sample_codex(proc)[0][0]["state"])
        with path.open("a") as stream:
            stream.write('{"type":"event_msg"')
        self.assertEqual(([], [], True), self.sample_codex(proc))


if __name__ == "__main__":
    unittest.main()
