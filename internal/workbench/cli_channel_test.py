import concurrent.futures
import importlib.util
import io
import json
import os
from pathlib import Path
import select
import subprocess
import sys
import tempfile
import time
import unittest
import uuid
from unittest.mock import patch

sys.dont_write_bytecode = True
source = Path(__file__).with_name("cli_channel.py").resolve()
spec = importlib.util.spec_from_file_location("channel", source)
channel = importlib.util.module_from_spec(spec)
spec.loader.exec_module(channel)


class ChannelTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        # macOS /var and /private/var identify one directory. Match the
        # production config resolver so catalog order cannot duplicate it.
        self.home = Path(temporary.name).resolve()
        self.env = {**os.environ, "HOME": str(self.home), "CLAUDE_CONFIG_DIR": str(self.home / ".claude"), "TMPDIR": str(self.home)}
        environment = patch.dict(os.environ, self.env)
        environment.start()
        self.addCleanup(environment.stop)
        self.root = self.home / ".local/share/workbench/cli-channels"
        root_patch = patch.object(channel, "ROOT", self.root)
        root_patch.start()
        self.addCleanup(root_patch.stop)
        self.session = str(uuid.uuid4())
        self.project = str(self.home / "project")

    def history(self, session, workspace, messages):
        path = self.home / ".claude/projects/project" / (session + ".jsonl")
        path.parent.mkdir(parents=True, exist_ok=True)
        rows = [{"cwd": workspace, "uuid": str(uuid.uuid4()), **message} for message in messages]
        path.write_text("\n".join(json.dumps(row) for row in rows) + "\n")
        return path

    def test_codex_receipt_belongs_to_one_terminal(self):
        factory = channel.client_runtime()["CodexMailbox"]
        mailbox, other = factory(), factory()
        send = {"name": "send_to_codex", "arguments": {"message": "Review the test."}}
        with self.assertRaises(ValueError):
            mailbox.call({"name": "send_to_codex", "arguments": {"message": "Review", "threadId": self.session}})
        receipt = mailbox.call(send)
        self.assertEqual(receipt["status"], "pending")
        self.assertNotIn("message", receipt)
        fetch = {"name": "codex_result", "arguments": {"request_id": receipt["id"]}}
        with self.assertRaises(ValueError):
            other.call(fetch)
        with self.assertRaises(ValueError):
            mailbox.call(send)
        self.assertEqual(mailbox.exchange({"action":"codex-read"}), {"id":receipt["id"],"message":"Review the test."})
        mailbox.exchange({"action":"codex-done","id":receipt["id"],"status":"completed","answer":"Done."})
        self.assertEqual(mailbox.call(fetch)["answer"], "Done.")

    def test_channel_body_preserves_markup(self):
        request = str(uuid.uuid4())
        body = "show </channel> literally\n<channel cage_request=\"other\">example</channel>"
        self.assertEqual(channel.channel_message('<channel source="cage" cage_request="' + request + '">\n' + body + '\n</channel>'), (request, body))
        self.assertEqual(channel.channel_message('<channel source="session" request_id="' + request + '">\n' + body + '\n</channel>'), (request, body))
        self.assertEqual(channel.clip_text("你好abc", 4), "你")

    def test_account_switch_preserves_tools_and_receipt(self):
        tool = {"type":"tool_use","id":"tool-completed","name":"Bash","input":{"command":"already completed"}}
        path = self.history(self.session,self.project,[
            {"type":"user","message":{"content":"perform task"}},
            {"type":"assistant","message":{"content":[tool]}},
            {"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tool-completed","content":"done"}]}},
        ])
        connection,switch_id,target = [str(uuid.uuid4()) for _ in range(3)]
        request = {"cli_id":self.session,"config":str(self.home / ".claude"),"connection":connection,"workspace":self.project,"target_cli_id":target,"switch_id":switch_id}
        channel.save(self.root/connection/"state.json",{"cli_id":self.session,"config":request["config"],"workspace":self.project,"busy":False,"requests":{"accepted":"digest"}})
        completed = type("Result",(),{"returncode":0,"stdout":"[]"})()
        original = path.read_bytes()
        with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=completed):
            result=channel.prepare_account_switch(request)
            self.assertEqual(Path(result["transcript"]).read_bytes(),original)
            self.assertEqual(channel.prepare_account_switch(request),result)
        target_config = self.home / ".claude"
        target_log = self.history(target, self.project, [{"type": "system"}])
        channel.save(self.root / str(uuid.uuid4()) / "state.json", {
            "cli_id": target, "config": str(target_config), "resume_transcript": result["transcript"],
        })
        pending = channel.view(target_config, target)
        self.assertFalse(pending["native_history"])
        self.assertEqual(pending["turns"][0]["prompt"], "perform task")
        target_log.write_bytes(original)
        self.assertTrue(channel.view(target_config, target)["native_history"])
        receipt=channel.read_json(Path(result["transcript"]).with_name("receipt.json"))
        self.assertEqual(receipt["requests"],{"accepted":"digest"})
        self.assertEqual(path.read_bytes(),original)
        payload={"hook_event_name":"PreToolUse","session_id":self.session}
        with patch.object(channel.sys,"stdin",io.StringIO(json.dumps(payload))):
            denied=channel.hook(connection)
        self.assertEqual(denied["hookSpecificOutput"]["permissionDecision"],"deny")
        self.assertTrue(channel.cancel_account_switch(request)["ok"])
        self.assertFalse(Path(result["transcript"]).exists())
        self.assertTrue(path.exists())

    def test_account_switch_accepts_project_worktrees_and_refuses_other_projects(self):
        completed=type("Result",(),{"returncode":0,"stdout":"[]"})()
        for cwd,accepted in ((self.project+"/.claude/worktrees/agent-live",True),(self.project+"/src",True),
                             (self.project+"-other",False),(str(self.home/"elsewhere"),False)):
            session,connection,switch_id,target=[str(uuid.uuid4()) for _ in range(4)]
            path=self.history(session,cwd,[{"type":"user","message":{"content":"start"}},{"type":"assistant","message":{"content":"continued in worktree"}}])
            request={"cli_id":session,"config":str(self.home/".claude"),"connection":connection,"workspace":self.project,"target_cli_id":target,"switch_id":switch_id}
            channel.save(self.root/connection/"state.json",{"cli_id":session,"config":request["config"],"workspace":self.project,"busy":False})
            # The idle source CLI reports the worktree it last worked in.
            live=[{"pid":4242,"sessionId":session,"cwd":cwd,"status":"idle","kind":"interactive"}]
            with patch.object(channel,"active_sessions",return_value=live),patch.object(channel.subprocess,"run",return_value=completed), \
                    patch.object(channel,"terminate_cli") as terminate:
                if accepted:
                    self.assertEqual(Path(channel.prepare_account_switch(request)["transcript"]).read_bytes(),path.read_bytes())
                    terminate.assert_called_once_with(4242)
                else:
                    with self.assertRaisesRegex(ValueError,"尚未安全停止"): channel.prepare_account_switch(request)
                    terminate.assert_not_called()
            # Without a live process the frozen history is checked on its own.
            with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=completed):
                if not accepted:
                    with self.assertRaisesRegex(ValueError,"历史项目"): channel.prepare_account_switch(request)
                    self.assertFalse((self.root.parent/"cli-account-switches"/switch_id/"history.jsonl").exists())

    def test_account_switch_continues_a_session_never_opened_through_cage(self):
        path=self.history(self.session,self.project,[{"type":"user","message":{"content":"older work"}}])
        backups=self.home/".claude/file-history"/self.session; backups.mkdir(parents=True); (backups/"x@v1").write_text("checkpoint")
        switch_id,target=str(uuid.uuid4()),str(uuid.uuid4())
        request={"cli_id":self.session,"config":str(self.home/".claude"),"connection":"","workspace":self.project,"target_cli_id":target,"switch_id":switch_id}
        completed=type("Result",(),{"returncode":0,"stdout":"[]"})()
        running=[{"sessionId":self.session,"pid":4242,"cwd":self.project,"status":"idle","kind":"interactive"}]
        # A process (for example the account's own Desktop) still owns it: refuse, and never signal it.
        with patch.object(channel,"active_sessions",return_value=running),patch.object(channel.subprocess,"run",return_value=completed),patch.object(channel,"terminate_cli") as terminate:
            with self.assertRaisesRegex(ValueError,"正在运行"): channel.prepare_account_switch(request)
            terminate.assert_not_called()
        agent_running=type("Result",(),{"returncode":0,"stdout":json.dumps([{"sessionId":self.session,"pid":os.getpid()}])})()
        with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=agent_running),patch.object(channel,"terminate_cli") as terminate:
            with self.assertRaisesRegex(ValueError,"正在运行"): channel.prepare_account_switch(request)
            terminate.assert_not_called()
        self.assertFalse((self.root.parent/"cli-account-switches"/switch_id).exists())
        with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=completed):
            transcript=Path(channel.prepare_account_switch(request)["transcript"])
            self.assertEqual(channel.prepare_account_switch(request)["transcript"],str(transcript))
        self.assertEqual(transcript.read_bytes(),path.read_bytes())
        self.assertEqual((transcript.parent/"file-history"/self.session/"x@v1").read_text(),"checkpoint")
        self.assertEqual(json.loads((transcript.parent/"receipt.json").read_text())["binding"]["connection"],"")
        self.assertEqual(list(self.root.glob("*/state.json")),[])
        self.assertTrue(path.exists())
        self.assertTrue(channel.cancel_account_switch(request)["ok"])
        self.assertFalse(transcript.exists())
        self.assertTrue(path.exists())

    def test_account_switch_refuses_busy_and_unresolved_tools(self):
        path=self.history(self.session,self.project,[{"type":"assistant","message":{"content":[{"type":"tool_use","id":"uncertain","name":"Bash","input":{}}]}}])
        connection,switch_id,target=[str(uuid.uuid4()) for _ in range(3)]
        request={"cli_id":self.session,"config":str(self.home/".claude"),"connection":connection,"workspace":self.project,"target_cli_id":target,"switch_id":switch_id}
        state={"cli_id":self.session,"config":request["config"],"workspace":self.project,"busy":True}
        channel.save(self.root/connection/"state.json",state)
        with patch.object(channel.os,"kill") as kill:
            with self.assertRaises(ValueError): channel.prepare_account_switch(request)
            kill.assert_not_called()
        state["busy"]=False
        channel.save(self.root/connection/"state.json",state)
        completed=type("Result",(),{"returncode":0,"stdout":"[]"})()
        with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=completed):
            with self.assertRaisesRegex(ValueError,"工具"): channel.prepare_account_switch(request)
        self.assertTrue(path.exists())
        self.assertFalse((self.root.parent/"cli-account-switches"/switch_id/"history.jsonl").exists())

    def test_account_switch_ignores_api_request_blob_snapshots(self):
        tool_id = "toolu_01done"
        tool = {"type": "tool_use", "id": tool_id, "name": "Bash", "input": {"command": "already completed"}}
        blob_only = {"type": "tool_use", "id": "toolu_blob_only", "name": "Bash", "input": {"command": "blob-command-secret"}}
        path = self.home / ".claude/projects/project" / (self.session + ".jsonl")
        path.parent.mkdir(parents=True, exist_ok=True)
        rows = [
            {"type": "api-request-blob", "hash": "user-first", "sessionId": self.session,
             "message": {"role": "user", "content": "blob-user-secret"}},
            {"type": "user", "cwd": self.project, "uuid": str(uuid.uuid4()),
             "message": {"role": "user", "content": "perform task"}},
            {"type": "assistant", "cwd": self.project, "uuid": str(uuid.uuid4()),
             "message": {"role": "assistant", "content": [tool]}},
            {"type": "api-request-blob", "hash": "before-result", "sessionId": self.session,
             "message": {"role": "assistant", "content": [tool, {"type": "text", "text": "blob-before-secret"}]}},
            {"type": "user", "cwd": self.project, "uuid": str(uuid.uuid4()),
             "message": {"role": "user", "content": [{"type": "tool_result", "tool_use_id": tool_id, "content": "done"}]}},
            {"type": "api-request-blob", "hash": "after-result", "sessionId": self.session, "uuid": str(uuid.uuid4()),
             "message": {"role": "assistant", "content": [tool, blob_only, {"type": "text", "text": "blob-after-secret"}]}},
            {"type": "api-request-blob", "hash": "system", "sessionId": self.session,
             "message": {"role": "system", "content": "blob-system-secret"}},
            {"type": "assistant", "isSidechain": True, "cwd": self.project, "uuid": str(uuid.uuid4()),
             "message": {"content": [{"type": "tool_use", "id": "side-tool", "name": "Bash", "input": {}}]}},
        ]
        path.write_text("".join(json.dumps(row) + "\n" for row in rows))
        connection, switch_id, target = [str(uuid.uuid4()) for _ in range(3)]
        request = {"cli_id": self.session, "config": str(self.home / ".claude"), "connection": connection,
                   "workspace": self.project, "target_cli_id": target, "switch_id": switch_id}
        channel.save(self.root / connection / "state.json",
                     {"cli_id": self.session, "config": request["config"], "workspace": self.project, "busy": False})
        completed = type("Result", (), {"returncode": 0, "stdout": "[]"})()
        original = path.read_bytes()
        with patch.object(channel, "active_sessions", return_value=[]), patch.object(channel.subprocess, "run", return_value=completed):
            result = channel.prepare_account_switch(request)
        self.assertEqual(Path(result["transcript"]).read_bytes(), original)
        view = channel.view(self.home / ".claude", self.session)
        self.assertEqual([turn["prompt"] for turn in view["turns"]], ["perform task"])
        self.assertEqual(view["turns"][0]["text"], "")
        self.assertEqual([(item["id"], item["status"]) for item in view["turns"][0]["tools"]], [(tool_id, "completed")])
        self.assertEqual(view["title"], "perform task")
        rendered = json.dumps(view)
        for secret in ("blob-user-secret", "blob-before-secret", "blob-after-secret", "blob-system-secret", "blob-command-secret", "toolu_blob_only", "side-tool"):
            self.assertNotIn(secret, rendered)
        workspace, title = channel.history_summary(path)
        self.assertEqual((workspace, title), (self.project, "perform task"))

        # A tool_result that exists only inside a snapshot does not complete the tool.
        open_session = str(uuid.uuid4())
        open_path = self.home / ".claude/projects/project" / (open_session + ".jsonl")
        open_rows = [
            {"type": "assistant", "cwd": self.project, "uuid": str(uuid.uuid4()),
             "message": {"role": "assistant", "content": [{"type": "tool_use", "id": "toolu_open", "name": "Bash", "input": {}}]}},
            {"type": "api-request-blob", "hash": "result-only", "sessionId": open_session,
             "message": {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_open", "content": "not a turn"}]}},
        ]
        open_path.write_text("".join(json.dumps(row) + "\n" for row in open_rows))
        open_connection, open_switch, open_target = [str(uuid.uuid4()) for _ in range(3)]
        open_request = {"cli_id": open_session, "config": request["config"], "connection": open_connection,
                        "workspace": self.project, "target_cli_id": open_target, "switch_id": open_switch}
        channel.save(self.root / open_connection / "state.json",
                     {"cli_id": open_session, "config": request["config"], "workspace": self.project, "busy": False})
        with patch.object(channel, "active_sessions", return_value=[]), patch.object(channel.subprocess, "run", return_value=completed):
            with self.assertRaisesRegex(ValueError, "历史仍有结果未确认的工具，不能自动接续"):
                channel.prepare_account_switch(open_request)
        self.assertFalse((self.root.parent / "cli-account-switches" / open_switch / "history.jsonl").exists())

    def test_failure_hook_reports_kind_and_new_turn_clears_it(self):
        payload={"hook_event_name":"StopFailure","session_id":self.session,"error":"rate_limit","error_details":"private upstream diagnostic"}
        with patch.object(channel.sys,"stdin",io.StringIO(json.dumps(payload))):channel.hook(self.session)
        state=channel.read_json(self.root/self.session/"state.json")
        self.assertEqual(state["account_failure"],"rate_limit")
        self.assertNotIn("private upstream",json.dumps(state))
        with patch.object(channel.sys,"stdin",io.StringIO(json.dumps({**payload,"hook_event_name":"UserPromptSubmit"}))):channel.hook(self.session)
        self.assertNotIn("account_failure",channel.read_json(self.root/self.session/"state.json"))

    def test_first_display_delta_after_launch(self):
        with channel.state_file(self.session) as state:
            state["display"] = None
        payload = {"hook_event_name":"MessageDisplay","session_id":self.session,"message_id":"reply","index":0,"delta":"hello"}
        with patch.object(channel.sys,"stdin",io.StringIO(json.dumps(payload))):
            channel.hook(self.session)
        self.assertEqual(channel.read_json(self.root / self.session / "state.json")["display"]["text"],"hello")

    def test_ready_channel_wins_over_a_newer_unready_duplicate(self):
        config = str(channel.config_directory("default"))
        ready, starting = str(uuid.uuid4()), str(uuid.uuid4())
        channel.save(self.root / ready / "state.json", {"cli_id":self.session,"config":config,"pid":os.getpid(),"channel_pid":os.getpid(),"updated_at":1})
        channel.save(self.root / starting / "state.json", {"cli_id":self.session,"config":config,"pid":os.getpid(),"channel_pid":None,"updated_at":2})
        self.assertEqual(channel.connection_for(self.session,Path(config))[0],ready)

    def test_launch_retains_pending_permission_mode(self):
        config = str(channel.config_directory("default"))
        channel.save(channel.handoff_receipt(config,self.session),{"resume_task":True,"permission_mode":"manual"})
        connection = str(uuid.uuid4())
        with patch.object(channel,"migrate_cage_policy"), patch.object(channel,"active_session",return_value=False), patch.object(channel.os,"execvpe") as execute:
            channel.launch({"id":connection,"resume":self.session,"prefix":["claude"],"config":config})
        self.assertEqual(execute.call_args.args[1][-2:],["--permission-mode","manual"])
        self.assertTrue(channel.read_json(self.root / connection / "state.json")["resume_task"])

    def test_launch_selects_the_configured_session_channel(self):
        connection = str(uuid.uuid4())
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": connection, "prefix": ["claude"]})
        args = execute.call_args.args[1]
        config = channel.read_json(Path(args[args.index("--mcp-config") + 1]))
        selected = args[args.index("--dangerously-load-development-channels") + 1]
        self.assertEqual(selected, "server:" + connection)
        self.assertEqual(list(config["mcpServers"]), [connection])
        settings = channel.read_json(Path(args[args.index("--settings") + 1]))
        self.assertNotIn("cage", json.dumps(config).lower())
        self.assertNotIn("cage", json.dumps(settings).lower())
        self.assertFalse(any(key.upper().startswith("CAGE_") for key in execute.call_args.args[2]))

    def test_truncated_guest_cli_explains_reinstall_and_keeps_history(self):
        tool = self.home / "claude"
        tool.write_text('#!/bin/sh\necho "error: claude is truncated. Part of its embedded program is missing." >&2\nexit 1\n')
        tool.chmod(0o700)
        self.history(self.session, self.project, [{"type": "user", "message": {"content": "still readable"}}])
        (self.home / ".claude/sessions").mkdir(parents=True)
        with patch.dict(os.environ, {"PATH": str(self.home)}), patch.object(sys, "platform", "linux"):
            with self.assertRaises(channel.ClaudeMissing):
                channel.discover({"accounts": ["default"], "workspaces": [self.project]})
            item = channel.view(self.home / ".claude", self.session)
            self.assertEqual([turn["prompt"] for turn in item["turns"]], ["still readable"])
            tool.write_text("#!/bin/sh\necho 'other CLI error' >&2\nexit 1\n")
            with self.assertRaisesRegex(ValueError, "无法检查原会话"):
                channel.running_sessions()

    @unittest.skipUnless(sys.platform.startswith("linux"), "missing CLI diagnostics are specific to the Linux guest")
    def test_missing_cli_is_explained_and_saved_history_stays_readable(self):
        empty = self.home / "no-tools"
        empty.mkdir()
        self.history(self.session, self.project, [{"type": "user", "message": {"content": "kept across the update"}}])
        (self.home / ".claude/sessions").mkdir(parents=True)
        with patch.dict(os.environ, {"PATH": str(empty)}), patch.dict(channel.client_runtime(), {"claude_installing": lambda: False}):
            with self.assertRaises(channel.ClaudeMissing) as raised:
                channel.running_sessions(str(self.home / ".claude"))
            self.assertEqual(str(raised.exception), channel.CLAUDE_MISSING_MESSAGE)
            # Discovery and opening surface it; the controller maps the exit.
            with self.assertRaises(channel.ClaudeMissing):
                channel.discover({"accounts": ["default"], "workspaces": [self.project]})
            # A new terminal says the same instead of a bare "No such file".
            with patch.object(channel, "migrate_cage_policy"), self.assertRaises(channel.ClaudeMissing):
                channel.launch({"id": str(uuid.uuid4()), "prefix": ["claude"]})
            # The saved transcript stays readable without the CLI.
            item = channel.view(self.home / ".claude", self.session)
            self.assertEqual([turn["prompt"] for turn in item["turns"]], ["kept across the update"])
            self.assertFalse(item["running"])
        # While the installer holds its lock the existing notice still applies.
        with patch.dict(os.environ, {"PATH": str(empty)}), patch.dict(channel.client_runtime(), {"claude_installing": lambda: True}):
            with self.assertRaises(SystemExit) as installing:
                channel.running_sessions(str(self.home / ".claude"))
            self.assertEqual(installing.exception.code, 76)

    @unittest.skipUnless(sys.platform.startswith("linux"), "missing CLI diagnostics are specific to the Linux guest")
    def test_missing_cli_exit_status_reaches_the_controller(self):
        empty = self.home / "no-tools"
        empty.mkdir()
        request = {"accounts": ["default"], "workspaces": [self.project]}
        self.history(self.session, self.project, [{"type": "user", "message": {"content": "kept"}}])
        result = subprocess.run([sys.executable, "-I", str(source), "discover", json.dumps(request)],
                                env={**self.env, "PATH": str(empty)}, capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, channel.CLAUDE_MISSING_EXIT, result.stderr)
        self.assertIn(channel.CLAUDE_MISSING_MESSAGE, result.stderr)
        self.assertNotIn("Traceback", result.stderr)

    def test_launch_adds_bound_directories_as_literal_arguments(self):
        directory = self.home / "backend ' $literal"
        directory.mkdir()
        connection = str(uuid.uuid4())
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": connection, "prefix": ["claude"], "additional_directories": [str(directory)]})
        args = execute.call_args.args[1]
        self.assertEqual(args[args.index("--add-dir") + 1], str(directory))
        self.assertFalse(any(key.upper().startswith("CAGE_") for key in execute.call_args.args[2]))
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel.os, "execvpe") as execute:
            with self.assertRaisesRegex(ValueError, "项目文件夹未连接"):
                channel.launch({"id": str(uuid.uuid4()), "prefix": ["claude"], "additional_directories": [str(directory / "missing")]})
            execute.assert_not_called()

    def enter_repository(self, git=True):
        repository = Path(self.project)
        repository.mkdir(exist_ok=True)
        if git:
            subprocess.run(["git", "init", "--quiet", str(repository)], check=True)
        previous = os.getcwd()
        os.chdir(repository)
        self.addCleanup(os.chdir, previous)
        return repository

    def test_launch_adds_worktree_pair_only_for_a_fresh_git_root_launch(self):
        repository = self.enter_repository()
        connection = str(uuid.uuid4())
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": connection, "session_id": self.session, "prefix": ["claude"], "worktree": "feature-a"})
        args = execute.call_args.args[1]
        self.assertEqual(args.count("--worktree"), 1)
        self.assertEqual(args[args.index("--worktree") + 1], "feature-a")
        self.assertEqual(args[args.index("--session-id") + 1], self.session)
        self.assertNotIn("--resume", args)
        # The CLI starts from the base tree; its SessionStart hook moves the record.
        self.assertEqual(channel.read_json(self.root / connection / "state.json")["workspace"], str(repository))
        # Ordinary and resumed launches are unchanged.
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": str(uuid.uuid4()), "prefix": ["claude"]})
        self.assertNotIn("--worktree", execute.call_args.args[1])
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel, "active_session", return_value=False), \
                patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": str(uuid.uuid4()), "resume": self.session, "prefix": ["claude"]})
        self.assertNotIn("--worktree", execute.call_args.args[1])
        self.assertEqual(execute.call_args.args[1][execute.call_args.args[1].index("--resume") + 1], self.session)

    def test_launch_refuses_unsafe_worktree_requests_without_starting(self):
        repository = self.enter_repository()
        (repository / ".claude/worktrees/taken").mkdir(parents=True)
        requests = [{"worktree": name} for name in (
            "", "-x", "--help", "#12", "12", "https://github.com/o/r/pull/1", "a/b", "../x", "..", "a.b",
            "a b", "a;b", "$(id)", "`id`", "x" * 65, 7, ["feature"])]
        requests += [
            {"worktree": "feature-a", "resume": self.session},
            {"worktree": "feature-a", "resume_transcript": "/tmp/history.jsonl", "switch_id": str(uuid.uuid4())},
            {"worktree": "feature-a", "prefix": ["ccs", "work"]},
            {"worktree": "taken"},
        ]
        for extra in requests:
            connection = str(uuid.uuid4())
            request = {"id": connection, "prefix": ["claude"], **extra}
            with self.subTest(extra=extra), patch.object(channel, "migrate_cage_policy"), \
                    patch.object(channel, "active_session", return_value=False), patch.object(channel.os, "execvpe") as execute:
                with self.assertRaises(ValueError):
                    channel.launch(request)
                execute.assert_not_called()
                self.assertFalse((self.root / connection).exists())

    def test_launch_refuses_worktree_outside_a_main_git_root(self):
        repository = self.enter_repository(git=False)
        for marker in (None, "file"):
            if marker == "file":
                (repository / ".git").write_text("gitdir: /elsewhere\n")
            with patch.object(channel, "migrate_cage_policy"), patch.object(channel.os, "execvpe") as execute:
                with self.assertRaisesRegex(ValueError, "Git 仓库根目录"):
                    channel.launch({"id": str(uuid.uuid4()), "prefix": ["claude"], "worktree": "feature-a"})
                execute.assert_not_called()

    def test_worktree_preserves_branch_when_previous_directory_is_gone(self):
        repository = self.enter_repository()
        subprocess.run(["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                        "commit", "--quiet", "--allow-empty", "-m", "Original work"], cwd=repository, check=True)
        subprocess.run(["git", "branch", "worktree-archived"], cwd=repository, check=True)
        with self.assertRaisesRegex(ValueError, "同名独立工作树分支已存在"):
            channel.worktree_arguments({"prefix": ["claude"], "worktree": "archived"})
        self.assertEqual(channel.worktree_arguments({"prefix": ["claude"], "worktree": "fresh"}), ["--worktree", "fresh"])

    @unittest.skipIf(os.name == "nt", "fixture uses POSIX symbolic links")
    def test_worktree_requires_parent_inside_the_project_without_redirect(self):
        repository = self.enter_repository()
        elsewhere = self.home / "different"
        elsewhere.mkdir()
        (repository / ".claude").symlink_to(elsewhere, target_is_directory=True)
        with self.assertRaisesRegex(ValueError, "通过链接指向其他位置"):
            channel.worktree_arguments({"prefix": ["claude"], "worktree": "feature-a"})

    def enter_linked_worktree(self):
        repository = self.enter_repository()
        subprocess.run(["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                        "commit", "--quiet", "--allow-empty", "-m", "Original work"], check=True)
        tree = repository / ".claude/worktrees/cage-0123abcd"
        subprocess.run(["git", "worktree", "add", "--quiet", "--detach", str(tree)], check=True)
        (tree / "src").mkdir()
        return repository, tree

    @unittest.skipIf(os.name == "nt", "the managed terminal runs in the POSIX guest")
    def test_real_worktree_resume_and_switch_reject_replacements_before_launch(self):
        repository, tree = self.enter_linked_worktree()
        sibling = tree.with_name("other")
        subprocess.run(["git", "worktree", "add", "--quiet", "--detach", str(sibling)], check=True)
        binary = self.home / "bin/claude"
        binary.parent.mkdir()
        binary.write_text("#!/bin/sh\nif [ \"$1\" = agents ]; then echo '[]'; exit; fi\npwd -P > cli-started\n")
        binary.chmod(0o700)
        env = {**self.env, "PATH": str(binary.parent) + os.pathsep + os.environ["PATH"]}
        switch_id = str(uuid.uuid4())
        history = self.root.parent / "cli-account-switches" / switch_id / "history.jsonl"
        history.parent.mkdir(parents=True)
        history.write_text("{}\n")
        for mode in ("resume", "switch"):
            def launch(directory, allowed):
                request = {"id": str(uuid.uuid4()), "prefix": ["claude"], "worktree_root": str(tree)}
                if mode == "resume":
                    request["resume"] = self.session
                else:
                    request.update(resume_transcript=str(history), switch_id=switch_id)
                result = subprocess.run([sys.executable, "-I", str(source), "launch", json.dumps(request)],
                                        cwd=directory, env=env, capture_output=True, text=True, timeout=10)
                marker = directory / "cli-started"
                if allowed:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(marker.read_text().strip(), str(directory))
                    marker.unlink()
                else:
                    self.assertFalse(marker.exists(), f"{mode} started in {directory.resolve()}")
                    self.assertIn("工作树", result.stderr)
                    self.assertFalse((self.root / request["id"] / "state.json").exists())
            with self.subTest(mode=mode):
                launch(tree / "src", True)
                marker = tree / ".git"
                saved = marker.read_bytes()
                marker.write_bytes((sibling / ".git").read_bytes())
                try:
                    launch(tree, False)
                finally:
                    marker.write_bytes(saved)
                original = tree.with_name("parked")
                tree.rename(original)
                tree.symlink_to(repository, target_is_directory=True)
                try:
                    launch(tree, False)
                finally:
                    tree.unlink()
                    original.rename(tree)
                self.assertFalse((repository / "cli-started").exists())
                # A new repository at the recorded path is not this project's linked worktree.
                tree.rename(original)
                subprocess.run(["git", "init", "--quiet", str(tree)], check=True)
                try:
                    launch(tree, False)
                finally:
                    tree.rename(tree.with_name("unrelated-" + mode))
                    original.rename(tree)
                self.assertEqual(history.read_text(), "{}\n")

    def test_switch_from_worktree_subdirectory_keeps_history_in_the_same_tree(self):
        _, tree = self.enter_linked_worktree()
        state = {"cli_id": self.session, "config": str(self.home / ".claude"), "workspace": str(tree / "src")}
        connection = str(uuid.uuid4())
        request = {**state, "worktree_root": str(tree), "connection": connection,
                   "target_cli_id": str(uuid.uuid4())}
        live = [{"pid": 4242, "sessionId": self.session, "cwd": str(tree), "status": "idle", "kind": "interactive"}]
        for cwd in (str(tree), str(tree / ".." / "other")):
            path = self.history(self.session, cwd, [{"type": "user", "message": {"content": "start"}},
                                {"type": "assistant", "cwd": str(tree / "src"), "message": {"content": "done"}}])
            request["switch_id"] = str(uuid.uuid4())
            channel.save(self.root / connection / "state.json", state)
            with self.subTest(cwd=cwd), patch.object(channel, "running_sessions", return_value=live if cwd == str(tree) else []), \
                    patch.object(channel, "terminate_cli") as terminate:
                if cwd == str(tree):
                    result = channel.prepare_account_switch(request)
                    terminate.assert_called_once_with(4242)
                    self.assertEqual(Path(result["transcript"]).read_bytes(), path.read_bytes())
                else:
                    with self.assertRaisesRegex(ValueError, "历史项目"):
                        channel.prepare_account_switch(request)

    def test_handoff_refuses_unregistered_worktree_before_stopping_source(self):
        repository = self.enter_repository()
        tree = repository / ".claude/worktrees/feature"
        tree.mkdir(parents=True)
        config = str(self.home / ".claude")
        connection = str(uuid.uuid4())
        state = {"cli_id": self.session, "config": config, "workspace": str(tree)}
        channel.save(self.root / connection / "state.json", state)
        request = {**state, "worktree_root": str(tree), "connection": connection,
                   "target_cli_id": str(uuid.uuid4()), "switch_id": str(uuid.uuid4())}
        live = [{"pid": 4242, "sessionId": self.session, "cwd": str(tree), "status": "idle", "kind": "interactive"}]
        with patch.object(channel, "running_sessions", return_value=live), patch.object(channel, "live", return_value=False), \
                patch.object(channel, "terminate_cli") as terminate:
            for action in (channel.handoff_session, channel.prepare_account_switch):
                with self.subTest(action=action.__name__), self.assertRaisesRegex(ValueError, "工作树"):
                    action(request)
            terminate.assert_not_called()
        self.assertEqual(channel.read_json(self.root / connection / "state.json"), state)

    def test_session_start_records_the_worktree_directory(self):
        connection = str(uuid.uuid4())
        tree = self.project + "/.claude/worktrees/feature-a"
        channel.save(self.root / connection / "state.json", {"cli_id": self.session, "workspace": self.project})
        payload = {"hook_event_name": "SessionStart", "session_id": self.session, "cwd": tree}
        with patch.object(channel.sys, "stdin", io.StringIO(json.dumps(payload))):
            channel.hook(connection)
        self.assertEqual(channel.read_json(self.root / connection / "state.json")["workspace"], tree)

    @unittest.skipIf(os.name == "nt", "POSIX executable fixture")
    def test_bound_directory_reaches_isolated_child_and_host_write(self):
        default = Path(self.project)
        default.mkdir()
        extra = self.home / "backend ' $literal"
        extra.mkdir()
        binaries = self.home / "bin"
        binaries.mkdir()
        executable = binaries / "claude"
        executable.write_text("#!" + sys.executable + "\n" +
            "import json,os,sys\nfrom pathlib import Path\n" +
            "directory=Path(sys.argv[sys.argv.index('--add-dir')+1])\n" +
            "(directory/'from-child.txt').write_text('shared')\n" +
            "print(json.dumps({'cwd':os.getcwd(),'args':sys.argv[1:],'env':dict(os.environ)}))\n")
        executable.chmod(0o700)
        env = {**self.env, "PATH": str(binaries) + os.pathsep + os.environ.get("PATH", os.defpath), "CAGE_TEST_INTERNAL": "must-stay-internal"}
        request = {"id": str(uuid.uuid4()), "prefix": ["claude"], "additional_directories": [str(extra)]}
        result = subprocess.run([sys.executable, "-I", str(source), "launch", json.dumps(request)],
            cwd=default, env=env, capture_output=True, text=True, timeout=10, check=True)
        received = json.loads(result.stdout)
        self.assertEqual(received["cwd"], str(default))
        self.assertEqual(received["args"][received["args"].index("--add-dir")+1], str(extra))
        self.assertFalse(any(key.upper().startswith("CAGE_") for key in received["env"]))
        self.assertEqual((extra / "from-child.txt").read_text(), "shared")

    def test_handoff_preserves_executing_tools(self):
        request = {"cli_id":self.session, "config":str(self.home / ".claude"), "workspace":self.project}
        for status in ("busy", None):
            rows = [{"sessionId":self.session, "pid":1234, "cwd":self.project, "status":status, "kind":"interactive"}]
            with patch.object(channel, "active_sessions", return_value=rows), patch.object(channel.os, "kill") as kill:
                self.assertTrue(channel.handoff_session(request)["running"])
                kill.assert_not_called()

    def test_handoff_rechecks_idle_identity_and_waits_for_exit(self):
        request = {"cli_id":self.session, "config":str(self.home / ".claude"), "workspace":self.project}
        row = {"sessionId":self.session, "pid":1234, "cwd":self.project, "status":"idle", "kind":"interactive"}
        with patch.object(channel, "active_sessions", return_value=[row]), patch.object(channel, "live", return_value=False), patch.object(channel.os, "kill") as kill:
            self.assertFalse(channel.handoff_session(request)["running"])
            kill.assert_called_once_with(1234, channel.signal.SIGTERM)
        with patch.object(channel, "active_sessions", side_effect=[[row], [{**row, "status":"busy"}]]), patch.object(channel.os, "kill") as kill:
            self.assertTrue(channel.handoff_session(request)["running"])
            kill.assert_not_called()

    def test_handoff_accepts_a_session_in_a_project_worktree(self):
        request = {"cli_id":self.session, "config":str(self.home / ".claude"), "workspace":self.project}
        for cwd, accepted in ((self.project + "/.claude/worktrees/agent", True), (self.project + "-other", False)):
            row = {"sessionId":self.session, "pid":1234, "cwd":cwd, "status":"idle", "kind":"interactive"}
            with patch.object(channel, "active_sessions", return_value=[row]), patch.object(channel, "live", return_value=False), patch.object(channel.os, "kill") as kill:
                if accepted:
                    self.assertFalse(channel.handoff_session(request)["running"])
                    kill.assert_called_once_with(1234, channel.signal.SIGTERM)
                else:
                    with self.assertRaisesRegex(ValueError, "项目已变化"):
                        channel.handoff_session(request)
                    kill.assert_not_called()

    def test_account_switch_carries_rewind_backups_to_the_target_account(self):
        self.history(self.session, self.project, [{"type":"user","message":{"content":"edit"}}])
        backups = self.home / ".claude/file-history" / self.session
        backups.mkdir(parents=True)
        (backups / "abc@v1").write_text("before edit")
        connection, switch_id, target = [str(uuid.uuid4()) for _ in range(3)]
        request = {"cli_id":self.session,"config":str(self.home / ".claude"),"connection":connection,"workspace":self.project,"target_cli_id":target,"switch_id":switch_id}
        channel.save(self.root/connection/"state.json",{"cli_id":self.session,"config":request["config"],"workspace":self.project,"busy":False})
        completed = type("Result",(),{"returncode":0,"stdout":"[]"})()
        with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=completed):
            transcript = channel.prepare_account_switch(request)["transcript"]
        (backups / "abc@v1").write_text("changed after the freeze")
        target_config = self.home / "target-config"
        target_config.mkdir()
        with patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": str(target_config)}), patch.object(channel, "migrate_cage_policy"), \
                patch.object(channel, "active_session", return_value=False), patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": switch_id, "prefix": ["claude"], "session_id": target, "resume_transcript": transcript, "switch_id": switch_id})
        arguments = execute.call_args.args[1]
        self.assertIn("--fork-session", arguments)
        self.assertEqual((target_config / "file-history" / self.session / "abc@v1").read_text(), "before edit")
        self.assertTrue(channel.cancel_account_switch(request)["ok"])
        self.assertEqual((target_config / "file-history" / self.session / "abc@v1").read_text(), "before edit")

    def test_handoff_waiting_task_requires_fresh_approval(self):
        request = {"cli_id":self.session, "config":str(self.home / ".claude"), "workspace":self.project}
        row = {"sessionId":self.session, "pid":1234, "cwd":self.project, "status":"waiting", "kind":"interactive"}
        with patch.object(channel, "active_sessions", return_value=[row]), patch.object(channel, "live", return_value=False), patch.object(channel.os, "kill") as kill:
            self.assertFalse(channel.handoff_session(request)["running"])
            kill.assert_called_once_with(1234, channel.signal.SIGTERM)
        self.assertTrue(channel.read_json(channel.handoff_receipt(request["config"], self.session))["resume_task"])
        with patch.object(channel, "active_sessions", return_value=[{**row, "cwd":self.project + "-other"}]), patch.object(channel.os, "kill") as kill:
            with self.assertRaises(ValueError): channel.handoff_session(request)
            kill.assert_not_called()

    @patch.object(channel, "running_sessions", return_value=[])
    def test_catalog_activity_requires_live_busy_process(self, _registry):
        self.history(self.session, self.project, [{"type":"user", "message":{"content":"hello"}}])
        connection = str(uuid.uuid4())
        with channel.state_file(connection) as state:
            state.update(cli_id=self.session, config=str(self.home / ".claude"), workspace=self.project,
                         pid=os.getpid(), busy=True)
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        item = channel.discover(request)[0]
        self.assertTrue(item["active"])
        self.assertTrue(item["running"])
        self.assertTrue(channel.view(self.home / ".claude", self.session)["active"])
        with channel.state_file(connection) as state:
            state["busy"] = False
        item = channel.discover(request)[0]
        self.assertFalse(item["active"], "idle CLI was shown as active")
        self.assertTrue(item["running"], "idle owned process was shown as stopped")
        with channel.state_file(connection) as state:
            state.update(busy=True, closed=True)
        item = channel.discover(request)[0]
        self.assertFalse(item["active"], "closed CLI retained activity")
        self.assertFalse(item["running"])

    def test_discovery_reports_external_idle_process_and_clears_after_exit(self):
        self.history(self.session, self.project, [{"type":"user", "message":{"content":"hello"}}])
        other = str(uuid.uuid4())
        self.history(other, self.project, [{"type":"user", "message":{"content":"other"}}])
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        registry = [{"sessionId": self.session, "pid": os.getpid(), "status":"idle"}]
        registration = self.home / ".claude/sessions" / (str(os.getpid()) + ".json")
        channel.save(registration, registry[0])
        completed = subprocess.CompletedProcess([], 0, json.dumps(registry), "")
        with patch.object(channel.subprocess, "run", return_value=completed) as run:
            found = {item["cli_id"]: item for item in channel.discover(request)}
            self.assertTrue(found[self.session]["running"])
            self.assertFalse(found[self.session]["active"])
            self.assertFalse(found[other]["running"])
            self.assertEqual(run.call_count, 1, "registry must be read once per config, not per history")
            self.assertEqual(run.call_args.kwargs["env"]["CLAUDE_CONFIG_DIR"], str(self.home / ".claude"))
            # Unchanged registrations reuse the listing on later polls.
            self.assertTrue({item["cli_id"]: item for item in channel.discover(request)}[self.session]["running"])
            self.assertEqual(run.call_count, 1, "unchanged registrations reran the registry listing")
            # The CLI removes its registration when it exits.
            completed.stdout = "[]"
            registration.unlink()
            self.assertFalse(any(item["running"] for item in channel.discover(request)))
            self.assertEqual(run.call_count, 2)

    def test_discovery_identifies_desktop_from_live_registration_only(self):
        self.history(self.session, self.project, [{"type":"user", "entrypoint":"claude-desktop", "message":{"content":"hello"}}])
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        row = {"sessionId":self.session, "pid":os.getpid(), "startedAt":123, "status":"idle"}
        registry = self.home / ".claude/sessions" / (str(os.getpid()) + ".json")
        channel.save(registry, {**row, "entrypoint":"claude-desktop"})
        with patch.object(channel, "running_sessions", return_value=[row]):
            for entrypoint in ("claude-desktop", "claude-desktop-3p", "local-agent", "local_agent", "remote_desktop", "cli", "claude-vscode", "sdk-ts", "", "future-client"):
                with self.subTest(entrypoint=entrypoint):
                    channel.save(registry, {**row, "entrypoint":entrypoint})
                    self.assertEqual(channel.discover(request)[0]["claude_desktop"], entrypoint in ("claude-desktop", "claude-desktop-3p", "local-agent", "local_agent", "remote_desktop"))
            for invalid in ({**row, "startedAt":122}, {**row, "sessionId":str(uuid.uuid4())}, {**row, "pid":1}):
                channel.save(registry, {**invalid, "entrypoint":"claude-desktop"})
                self.assertFalse(channel.discover(request)[0]["claude_desktop"], "stale registration claimed Desktop ownership")
            registry.write_text("invalid json")
            self.assertFalse(channel.discover(request)[0]["claude_desktop"])
            registry.unlink()
            self.assertFalse(channel.discover(request)[0]["claude_desktop"], "transcript origin was used as live ownership")
            row["entrypoint"] = "claude-desktop"
            channel.save(registry, row)  # the CLI rewrites its registration
            self.assertTrue(channel.discover(request)[0]["claude_desktop"], "explicit CLI source was ignored")
            registry.unlink()
        with patch.object(channel, "running_sessions", return_value=[]):
            self.assertFalse(channel.discover(request)[0]["claude_desktop"])

    def test_discovery_running_flag_follows_process_and_registrations(self):
        self.history(self.session, self.project, [{"type":"user", "message":{"content":"hello"}}])
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        registrations = self.home / ".claude/sessions"
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        rows = [{"sessionId": self.session, "pid": child.pid, "status": "idle"}]
        listing = patch.object(channel, "running_sessions", side_effect=lambda config="": [dict(row) for row in rows])
        calls = listing.start()
        self.addCleanup(listing.stop)
        channel.save(registrations / (str(child.pid) + ".json"), rows[0])
        self.assertTrue(channel.discover(request)[0]["running"])
        self.assertTrue(channel.discover(request)[0]["running"])
        self.assertEqual(calls.call_count, 1)
        # A process that dies without removing its registration is not running
        # on the very next poll: liveness is checked on every call.
        child.kill(); child.wait()
        self.assertFalse(channel.discover(request)[0]["running"])
        self.assertEqual(calls.call_count, 1)
        # A new registration reruns the listing on the next poll.
        other = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (other.kill(), other.wait()))
        rows[:] = [{"sessionId": self.session, "pid": other.pid, "status": "idle"}]
        channel.save(registrations / (str(other.pid) + ".json"), rows[0])
        self.assertTrue(channel.discover(request)[0]["running"])
        self.assertEqual(calls.call_count, 2)
        # The listing is also refreshed after AGENTS_REFRESH seconds.
        with patch.object(channel.time, "time", return_value=time.time() + channel.AGENTS_REFRESH + 1):
            channel.discover(request)
        self.assertEqual(calls.call_count, 3)

    @unittest.skipUnless(os.name == "posix", "requires POSIX job control")
    def test_a_process_check_that_times_out_does_not_end_the_session(self):
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(30)"])
        self.addCleanup(child.wait)
        self.addCleanup(child.kill)
        slow = subprocess.TimeoutExpired(["ps"], 2)
        with patch.object(channel.sys, "platform", "darwin"), patch.object(channel.os, "name", "posix"), \
                patch.object(channel.subprocess, "check_output", side_effect=slow):
            self.assertEqual(channel.process_status(child.pid), "running")
            self.assertTrue(channel.live(child.pid))
        gone = subprocess.CalledProcessError(1, ["ps"])
        with patch.object(channel.sys, "platform", "darwin"), patch.object(channel.os, "name", "posix"), \
                patch.object(channel.subprocess, "check_output", side_effect=gone):
            self.assertEqual(channel.process_status(child.pid), "exited")

    def test_paused_terminal_owns_session_without_channel_input_or_handoff(self):
        config = self.home / ".claude"
        self.history(self.session, self.project, [{"type": "user", "message": {"content": "retain history"}}])
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        connection = str(uuid.uuid4())
        request = {"cli_id": self.session, "config": str(config), "workspace": self.project,
                   "connection": connection, "switch_id": str(uuid.uuid4()), "target_cli_id": str(uuid.uuid4())}
        catalog = {"accounts": ["default"], "workspaces": [self.project]}
        with channel.state_file(connection) as state:
            state.update(cli_id=self.session, config=str(config), workspace=self.project, pid=child.pid,
                         pid_birth=channel.process_birth(child.pid), busy=True, channel_pid=os.getpid())
        running_token = channel.view_token(config, self.session)[0]
        os.kill(child.pid, channel.signal.SIGSTOP)
        self.assertTrue(os.WIFSTOPPED(os.waitpid(child.pid, os.WUNTRACED)[1]))
        with patch.object(channel, "running_sessions", return_value=[]), patch.object(channel, "terminate_cli") as terminate:
            self.assertEqual(channel.active_session_state(self.session, str(config)), {"running": True, "paused": True})
            self.assertTrue(channel.active_session(self.session, str(config)))
            paused_view = channel.view(config, self.session)
            self.assertNotEqual(channel.view_token(config, self.session)[0], running_token)
            for item in (paused_view, channel.discover(catalog)[0]):
                self.assertTrue(item["paused"])
                self.assertTrue(item["running"])
                self.assertFalse(item["active"])
                self.assertEqual(item["workspace"], self.project)
            self.assertEqual(paused_view["turns"][0]["prompt"], "retain history")
            self.assertFalse(paused_view["can_send"])
            self.assertFalse(paused_view["channel_ready"])
            for action in ("send", "approve", "stop", "resume"):
                self.assertIn("暂停", channel.rpc({**request, "action": action})["error"])
            self.assertTrue(channel.handoff_session(request)["paused"])
            with self.assertRaisesRegex(ValueError, "暂停"):
                channel.prepare_account_switch(request)
            terminate.assert_not_called()
            self.assertNotIn("account_switch", channel.read_json(self.root / connection / "state.json"))
            self.assertFalse(channel.handoff_receipt(config, self.session).exists())
        os.kill(child.pid, channel.signal.SIGCONT)
        self.assertTrue(os.WIFCONTINUED(os.waitpid(child.pid, os.WCONTINUED)[1]))
        resumed = channel.view(config, self.session)
        self.assertFalse(resumed["paused"])
        self.assertTrue(resumed["can_send"])

    @unittest.skipUnless(os.name == "posix", "requires POSIX job control")
    def test_view_stays_readable_when_suspended_hook_holds_receipt_lock(self):
        config = self.home / ".claude"
        row_id = str(uuid.uuid4())
        connection = str(uuid.uuid4())
        self.history(self.session, self.project, [{"type": "user", "uuid": row_id, "message": {"content": "delivered"}}])
        folder = self.root / connection
        folder.mkdir(parents=True)
        # Freeze a real lock owner, just as Ctrl+Z can stop a foreground hook.
        child = subprocess.Popen([sys.executable, "-c", (
            "import fcntl, os, signal, sys\n"
            "with open(sys.argv[1], 'a') as lock:\n"
            "    fcntl.flock(lock, fcntl.LOCK_EX)\n"
            "    os.kill(os.getpid(), signal.SIGSTOP)\n"), str(folder / "lock")])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        self.assertTrue(os.WIFSTOPPED(os.waitpid(child.pid, os.WUNTRACED)[1]))
        path = folder / "state.json"
        channel.save(path, {"cli_id": self.session, "config": str(config), "workspace": self.project,
                            "pid": child.pid, "pid_birth": channel.process_birth(child.pid),
                            "sent": [{"id": row_id, "text": "delivered"}]})
        # A view that waited for the held lock would never return; the limit
        # only has to outlast a slow interpreter start on a loaded runner.
        read = subprocess.run([sys.executable, "-I", str(source), "view", "-"],
                              input=json.dumps({"cli_id": self.session, "connection": connection, "config": str(config)}),
                              text=True, env=self.env, capture_output=True, check=True, timeout=15)
        view = json.loads(read.stdout)
        self.assertTrue(view["paused"])
        self.assertEqual([turn["prompt"] for turn in view["turns"]], ["delivered"])
        self.assertTrue(channel.read_json(path)["sent"])
        os.kill(child.pid, channel.signal.SIGCONT)
        child.wait(timeout=3)
        channel.view(config, self.session)
        self.assertEqual(channel.read_json(path)["sent"], [])

    @unittest.skipUnless(os.name == "posix", "requires POSIX job control")
    def test_stale_pid_cannot_occupy_or_handoff_an_unrelated_stopped_process(self):
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        os.kill(child.pid, channel.signal.SIGSTOP)
        self.assertTrue(os.WIFSTOPPED(os.waitpid(child.pid, os.WUNTRACED)[1]))
        connection = str(uuid.uuid4())
        config = self.home / ".claude"
        state = {"cli_id": self.session, "config": str(config), "workspace": self.project,
                 "pid": child.pid, "channel_pid": os.getpid()}
        path = self.root / connection / "state.json"
        with patch.object(channel, "running_sessions", return_value=[]) as registry, patch.object(channel, "terminate_cli") as terminate:
            for metadata in ({}, {"pid_birth": "previous-process"}):
                with self.subTest(metadata=metadata):
                    channel.save(path, {**state, **metadata})
                    self.assertFalse(channel.active_session(self.session, str(config)))
                    self.assertFalse(channel.view(config, self.session)["paused"])
                    self.assertFalse(channel.handoff_session(state)["running"])
                    terminate.assert_not_called()
            self.assertTrue(registry.called)
        channel.save(path, state)
        with patch.object(channel, "running_sessions", return_value=[{"sessionId": self.session, "pid": child.pid}]):
            # waitpid has already reported the stop. On a busy macOS runner,
            # ps can still answer late or time out once and look like "running".
            deadline = time.monotonic() + 6
            observed = None
            while True:
                observed = channel.process_status(child.pid)
                paused = channel.view(config, self.session)["paused"] and channel.active_session_state(self.session, str(config))["paused"]
                if paused or time.monotonic() >= deadline:
                    break
                time.sleep(0.1)
            self.assertTrue(paused, f"stopped pid {child.pid} last process status {observed}")

    @unittest.skipUnless(os.name == "posix", "requires POSIX job control")
    def test_paused_manually_reopened_session_blocks_handoff_and_switch(self):
        config = self.home / ".claude"
        self.history(self.session, self.project, [{"type": "user", "message": {"content": "history"}}])
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        os.kill(child.pid, channel.signal.SIGSTOP)
        self.assertTrue(os.WIFSTOPPED(os.waitpid(child.pid, os.WUNTRACED)[1]))
        row = {"sessionId": self.session, "pid": child.pid, "cwd": self.project,
               "status": "waiting", "kind": "interactive"}
        channel.save(config / "sessions" / (str(child.pid) + ".json"), row)
        old = str(uuid.uuid4())
        channel.save(self.root / old / "state.json",
                     {"cli_id": self.session, "config": str(config), "workspace": self.project,
                      "pid": os.getpid(), "closed": True, "busy": True, "channel_pid": os.getpid()})
        req = {"cli_id": self.session, "config": str(config), "workspace": self.project,
               "connection": "", "switch_id": str(uuid.uuid4()), "target_cli_id": str(uuid.uuid4())}
        with patch.object(channel, "running_sessions", return_value=[row]), patch.object(channel, "terminate_cli") as terminate:
            self.assertTrue(channel.active_session_state(self.session, str(config))["paused"])
            detail = channel.view(config, self.session)
            listing = channel.discover({"accounts": ["default"], "workspaces": [self.project]})[0]
            for item in (detail, listing):
                self.assertTrue(item["running"])
                self.assertTrue(item["external_running"])
                self.assertTrue(item["paused"])
                self.assertFalse(item["active"])
                self.assertEqual(item["connection"], "")
            self.assertFalse(detail["can_send"])
            token = channel.view_token(config, self.session)[0]
            self.assertTrue(channel.handoff_session(req)["paused"])
            with self.assertRaisesRegex(ValueError, "暂停"):
                channel.prepare_account_switch(req)
            self.assertFalse(channel.handoff_receipt(config, self.session).exists())
            terminate.assert_not_called()
            os.kill(child.pid, channel.signal.SIGCONT)
            self.assertTrue(os.WIFCONTINUED(os.waitpid(child.pid, os.WCONTINUED)[1]))
            self.assertNotEqual(channel.view_token(config, self.session)[0], token)
            detail = channel.view(config, self.session)
            self.assertTrue(detail["external_running"])
            self.assertFalse(detail["paused"])
            self.assertFalse(detail["channel_ready"])

    def test_discovery_fresh_request_bypasses_guest_listing_cache(self):
        # A forced refresh from the workbench ("fresh") must rerun the process
        # listing even when the guest's cached listing is still valid.
        self.history(self.session, self.project, [{"type":"user", "message":{"content":"hello"}}])
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        rows = [{"sessionId": self.session, "pid": child.pid, "status": "idle"}]
        listing = patch.object(channel, "running_sessions", side_effect=lambda config="": [dict(row) for row in rows])
        calls = listing.start()
        self.addCleanup(listing.stop)
        channel.save(self.home / ".claude/sessions" / (str(child.pid) + ".json"), rows[0])
        channel.discover(request)
        channel.discover(request)
        self.assertEqual(calls.call_count, 1)
        self.assertTrue(channel.discover({**request, "fresh": True})[0]["running"])
        self.assertEqual(calls.call_count, 2)
        channel.running_sessions_cached(str(self.home / ".claude"), fresh=True)
        self.assertEqual(calls.call_count, 3)
        # Without fresh the refreshed cache is used again.
        channel.discover(request)
        self.assertEqual(calls.call_count, 3)

    def test_view_token_changes_with_every_view_input(self):
        config = self.home / ".claude"
        path = self.history(self.session, self.project, [{"type":"user", "message":{"content":"hello"}}])
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        connection = str(uuid.uuid4())
        with channel.state_file(connection) as state:
            state.update(cli_id=self.session, config=str(config), workspace=self.project, pid=child.pid)
        token, running = channel.view_token(config, self.session)
        self.assertTrue(running)
        self.assertEqual(channel.view_token(config, self.session), (token, True), "token is not stable")
        tokens = {token}
        def changed(step):
            current, _ = channel.view_token(config, self.session)
            self.assertNotIn(current, tokens, step + " kept the previous token")
            tokens.add(current)
        with path.open("a") as stream:
            stream.write(json.dumps({"type":"assistant", "uuid":str(uuid.uuid4()), "message":{"content":"reply"}}) + "\n")
        changed("an appended transcript")
        info = path.stat()
        time.sleep(0.05)  # change times advance at the kernel clock tick
        rewritten = path.read_text().replace("reply", "REPLY")
        path.write_text(rewritten)
        os.utime(path, ns=(info.st_atime_ns, info.st_mtime_ns))
        changed("an in-place rewrite with the same size and time")
        with channel.state_file(connection) as state:
            state["busy"] = True
        changed("a connection state change")
        child.kill(); child.wait()
        changed("a process exit")
        self.assertFalse(channel.view_token(config, self.session)[1])
        other = str(uuid.uuid4())
        with channel.state_file(other) as state:
            state.update(cli_id=self.session, config=str(config), workspace=self.project)
        changed("another connection for the session")
        path.unlink()
        changed("a removed transcript")

    def test_discovery_while_last_character_is_being_written(self):
        path = self.history(self.session, self.project, [{"type": "system"}])
        other = str(uuid.uuid4())
        self.history(other, self.project, [{"type": "user", "message": {"content": "second"}}])
        last = ('{"type":"user","uuid":"' + str(uuid.uuid4()) + '","message":{"content":"更新"}}\n').encode()
        split = last.index("新".encode()) + 1
        with path.open("ab") as stream:
            stream.write(last[:split])
        before = path.read_bytes()
        request = {"accounts": ["default"], "workspaces": {self.project: self.project}}
        with patch.object(channel, "running_sessions", return_value=[]):
            rows = {r["cli_id"]: r["title"] for r in channel.discover(request)}
            self.assertEqual(rows, {self.session: "Claude Code", other: "second"})
            self.assertEqual(channel.view(self.home / ".claude", self.session)["turns"], [])
            # A best-effort display read must not relax deletion checks.
            with self.assertRaises(channel.PurgeNotStarted):
                channel.purge_session({"cli_id": self.session, "account": "default", "workspace": self.project})
            self.assertEqual(path.read_bytes(), before)
            with path.open("ab") as stream:
                stream.write(last[split:])
            rows = {r["cli_id"]: r["title"] for r in channel.discover({**request, "fresh": True})}
            self.assertEqual(rows[self.session], "更新")
            self.assertEqual(channel.view(self.home / ".claude", self.session)["turns"][0]["prompt"], "更新")

    def test_invalid_utf8_between_turns_cannot_move_a_reply_to_an_earlier_turn(self):
        path = self.history(self.session, self.project, [
            {"type": "user", "message": {"content": "first"}},
            {"type": "assistant", "message": {"content": "reply one"}},
            {"type": "user", "message": {"content": "second"}},
            {"type": "assistant", "message": {"content": "reply two"}},
        ])
        path.write_bytes(path.read_bytes().replace(b"second", b"\xe6"))
        with self.assertRaises(UnicodeDecodeError):
            channel.view(self.home / ".claude", self.session)

    def test_purge_checks_an_incomplete_tail_even_after_finding_the_title(self):
        path = self.history(self.session, self.project, [{"type": "user", "message": {"content": "first"}}])
        with path.open("ab") as stream:
            stream.write(('{"type":"system","data":"' + "中" * 25000 + '"}\n').encode())
            stream.write(b'{"cwd":"/other","type":"user","message":{"content":"\xe6')
        before = path.read_bytes()
        request = {"cli_id": self.session, "account": "default", "workspace": self.project}
        with patch.object(channel, "active_session", return_value=False):
            with self.assertRaises(channel.PurgeNotStarted):
                channel.purge_session(request)
            self.assertEqual(path.read_bytes(), before)
            # The 64 KiB sample itself can begin in the middle of a valid character.
            path.write_bytes(before[:before.rindex(b"\n")+1])
            self.assertTrue(channel.purge_session(request)["ok"])

    def test_discovery_summary_cache_follows_transcript_changes(self):
        path = self.history(self.session, self.project, [{"type":"user", "message":{"content":"first title"}}])
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        with patch.object(channel, "running_sessions", return_value=[]):
            with patch.object(channel, "history_summary", wraps=channel.history_summary) as summary:
                self.assertEqual(channel.discover(request)[0]["title"], "first title")
                self.assertEqual(channel.discover(request)[0]["title"], "first title")
                self.assertEqual(summary.call_count, 1, "unchanged transcript was reread")
                with path.open("a") as stream:
                    stream.write(json.dumps({"type":"custom-title", "customTitle":"renamed", "uuid":str(uuid.uuid4())}) + "\n")
                self.assertEqual(channel.discover(request)[0]["title"], "renamed")
                self.assertEqual(summary.call_count, 2)
                path.unlink()
                self.assertEqual(channel.discover(request), [])
        cached = channel.read_json(channel.cache_path("summaries", str(self.home / ".claude")))
        self.assertEqual(cached, {}, "removed transcript kept a cache entry")
        self.assertTrue(str(channel.cache_path("agents", "x")).startswith(str(self.home)))

    def test_auto_title_skips_command_records_and_refreshes_legacy_cache(self):
        config = self.home / ".claude"
        request = {"accounts": ["default"], "workspaces": {self.project: self.project}}
        cases = (
            ("model-only-tag", [
                {"type": "user", "message": {"content": "<command-name>/model</command-name>"}},
                {"type": "user", "message": {"content": "Review the demo project"}},
            ], "Review the demo project"),
            ("clear-with-metadata-and-output", [
                {"type": "user", "message": {"content": "<local-command-caveat>Caveat: local commands</local-command-caveat>"}},
                {"type": "user", "message": {"content": "<command-name>/clear</command-name>\n            <command-message>clear</command-message>\n            <command-args></command-args>"}},
                {"type": "user", "message": {"content": "<local-command-stdout></local-command-stdout>"}},
                {"type": "user", "message": {"content": "<command-message>model</command-message>\n<command-name>/model</command-name>\n<command-args>opus</command-args>"}},
                {"type": "user", "message": {"content": "<local-command-stderr>Set model failed</local-command-stderr>"}},
                {"type": "user", "isCompactSummary": True, "message": {"content": "compacted summary"}},
                {"type": "user", "message": {"content": "Fix the login redirect"}},
            ], "Fix the login redirect"),
            ("command-only-session", [
                {"type": "user", "message": {"content": "<command-name>/clear</command-name>\n<command-message>clear</command-message>\n<command-args></command-args>"}},
                {"type": "user", "message": {"content": "<local-command-stdout></local-command-stdout>"}},
            ], "Claude Code"),
            ("command-only-with-custom-title", [
                {"type": "user", "message": {"content": "<command-name>/clear</command-name>"}},
                {"type": "custom-title", "customTitle": "Pinned manual title"},
            ], "Pinned manual title"),
            ("plain-text-mentioning-tag", [
                {"type": "user", "message": {"content": "为什么显示 <command-name>/clear</command-name>"}},
            ], "为什么显示 <command-name>/clear</command-name>"[:40]),
            ("tag-prefix-with-plain-text", [
                {"type": "user", "message": {"content": "<command-name>/clear</command-name> 怎么跳过"}},
            ], "<command-name>/clear</command-name> 怎么跳过"[:40]),
            ("unclosed-tag-kept", [
                {"type": "user", "message": {"content": "<command-name>/clear"}},
            ], "<command-name>/clear"),
            ("custom-title-not-filtered", [
                {"type": "user", "message": {"content": "Review the demo project"}},
                {"type": "custom-title", "customTitle": "<command-name>/clear</command-name>"},
            ], "<command-name>/clear</command-name>"),
        )
        with patch.object(channel, "running_sessions", return_value=[]):
            for name, messages, expected in cases:
                with self.subTest(case=name):
                    session = str(uuid.uuid4())
                    path = self.history(session, self.project, messages)
                    try:
                        workspace, summary_title = channel.history_summary(path)
                        self.assertEqual(workspace, self.project)
                        self.assertEqual(summary_title or "Claude Code", expected)
                        opened = channel.view(config, session)
                        self.assertEqual(opened["title"], expected)
                        if name == "model-only-tag":
                            self.assertEqual([t["prompt"] for t in opened["turns"]],
                                             ["<command-name>/model</command-name>", "Review the demo project"])
                        found = {item["cli_id"]: item for item in channel.discover(request)}
                        self.assertEqual(found[session]["title"], expected)
                    finally:
                        path.unlink(missing_ok=True)

        # Legacy v1 summary cache entries (3-element list) must be recomputed once.
        legacy_session = str(uuid.uuid4())
        path = self.history(legacy_session, self.project, [
            {"type": "user", "message": {"content": "<command-name>/clear</command-name>"}},
            {"type": "user", "message": {"content": "Real prompt after clear"}},
        ])
        summary_path = channel.cache_path("summaries", str(config))
        channel.save(summary_path, {str(path): [channel.stamp(path.lstat()), self.project, "<command-name>/clear</command-name>"]})
        with patch.object(channel, "running_sessions", return_value=[]):
            with patch.object(channel, "history_summary", wraps=channel.history_summary) as summary:
                self.assertEqual(channel.discover(request)[0]["title"], "Real prompt after clear")
                self.assertEqual(summary.call_count, 1, "legacy cached command title was not refreshed")
                self.assertEqual(channel.discover(request)[0]["title"], "Real prompt after clear")
                self.assertEqual(summary.call_count, 1, "refreshed versioned summary cache was not reused")

    def test_purge_removes_only_target_transcripts_and_retries(self):
        target = self.history(self.session, self.project, [{"type":"user", "message":{"content":"delete this"}}])
        other = self.history(str(uuid.uuid4()), self.project, [{"type":"user", "message":{"content":"keep this"}}])
        child = target.parent / self.session / "subagents" / "agent-fixture.jsonl"
        child.parent.mkdir(parents=True)
        child.write_text("child history")
        project_file = self.home / "project" / "main.py"
        project_file.parent.mkdir()
        project_file.write_text("project content")
        request = {"cli_id":self.session, "account":"default", "workspace":self.project, "expect_history":True}
        with patch.object(channel, "active_session", return_value=True):
            with self.assertRaises(ValueError): channel.purge_session(request)
        self.assertTrue(target.exists())
        with patch.object(channel, "active_session", return_value=False):
            with self.assertRaises(ValueError): channel.purge_session({**request, "workspace":self.project + "-other"})
            self.assertTrue(channel.purge_session(request)["ok"])
            self.assertTrue(channel.purge_session(request)["ok"])
        self.assertFalse(target.exists())
        self.assertFalse(child.parent.parent.exists())
        self.assertTrue(other.exists())
        self.assertEqual(project_file.read_text(), "project content")

    def test_purge_finishes_terminal_session_that_never_wrote_history(self):
        # Claude Code writes <id>.jsonl only after the first turn. A terminal
        # opened and closed without a conversation leaves only its channel.
        config = channel.config_directory("default").resolve()
        (config / "projects").mkdir(parents=True)
        state = self.root / str(uuid.uuid4()) / "state.json"
        channel.save(state, {"cli_id": self.session, "config": str(config), "workspace": self.project, "closed": True})
        request = {"cli_id": self.session, "account": "default", "workspace": self.project, "expect_history": True}
        other = self.home / "other-config"
        (other / "projects").mkdir(parents=True)
        with patch.object(channel, "active_session", return_value=False):
            # The channel proves only its own config; another one still fails.
            with self.assertRaisesRegex(ValueError, "未找到原始会话"):
                channel.purge_session({**request, "config": str(other)})
            self.assertEqual(channel.purge_session(request), {"ok": True})
            self.assertEqual(channel.purge_session(request), {"ok": True})
        self.assertFalse(state.parent.exists())

    def test_only_cage_default_policy_is_migrated(self):
        policy = self.home / "managed-settings.json"
        original = {"permissions": {"defaultMode": "bypassPermissions"}, "tui": "fullscreen"}
        policy.write_text(json.dumps(original))
        def path(value):
            return policy if str(value) == "/etc/claude-code/managed-settings.json" else Path(value)
        def migrate(args, **kwargs):
            code = args[-1].replace("/etc/claude-code/managed-settings.json", str(policy))
            exec(code, {"__name__": "migration_test"})
        with patch.object(channel, "Path", path), patch.object(channel.sys, "platform", "linux"), patch.object(channel.subprocess, "run", side_effect=migrate) as run:
            self.assertTrue(channel.migrate_cage_policy())
            self.assertTrue(json.loads(policy.read_text())["channelsEnabled"])
            backup = policy.with_name("managed-settings.json.before-channels")
            self.assertEqual(json.loads(backup.read_text()), original)
            blocked = {**original, "channelsEnabled": False}
            policy.write_text(json.dumps(blocked))
            channel.migrate_cage_policy()
            self.assertEqual(json.loads(policy.read_text()), blocked)
            self.assertEqual(run.call_count, 1)

    @patch.object(channel, "running_sessions", return_value=[])
    def test_history_projects_and_channel_identity(self, _registry):
        request = str(uuid.uuid4())
        self.history(self.session, self.project + "/nested", [
            {"type": "user", "message": {"content": "desktop question"}},
            {"type": "assistant", "message": {"content": [{"type": "text", "text": "desktop answer"}]}},
            {"type": "assistant", "message": {"model":"<synthetic>", "content": [{"type": "text", "text": "No response requested."}]}},
            {"type": "user", "isMeta": True, "message": {"content": "system metadata"}},
            {"type": "user", "isMeta": True, "message": {"content": '<channel source="cage" cage_request="' + request + '">\nphone question\n</channel>'}},
            {"type": "user", "message": {"content": [{"type": "tool_result", "content": "private tool output"}]}},
            {"type": "assistant", "message": {"content": [{"type": "text", "text": "phone answer"}]}},
        ])
        self.history(str(uuid.uuid4()), self.project + "-other", [{"type": "user", "message": {"content": "outside project"}}])
        found = channel.discover({"accounts": ["default"], "workspaces": [self.project]})
        self.assertEqual([item["cli_id"] for item in found], [self.session])
        view = channel.view(channel.config_directory("default"), self.session)
        self.assertFalse(view["can_send"])
        self.assertEqual(len(view["turns"]), 2)
        self.assertEqual(view["turns"][1]["id"], request)
        self.assertEqual(view["turns"][1]["prompt"], "phone question")
        self.assertEqual(view["turns"][1]["text"], "phone answer")
        self.assertNotIn("private tool output", json.dumps(view))

    @unittest.skipUnless(os.name == "posix", "guest relocation runs on POSIX")
    def test_discover_keeps_active_account_terminal_after_relocation(self):
        account = "a" * 24
        former = self.home / ".local/share/cage"
        config = former / "claude-accounts" / account / "config"
        history = config / "projects/project" / (self.session + ".jsonl")
        history.parent.mkdir(parents=True)
        history.write_text(json.dumps({"cwd": self.project, "uuid": self.session, "type": "user",
                                       "message": {"content": "existing history"}}) + "\n")
        connection = str(uuid.uuid4())
        state = former / "cli-channels" / connection / "state.json"
        state.parent.mkdir(parents=True)
        state.write_text(json.dumps({"cli_id": self.session, "workspace": self.project, "config": str(config),
                                     "pid": os.getpid(), "pid_birth": channel.process_birth(os.getpid())}))
        relocation = source.parents[1] / "cage/data-relocate.py"
        subprocess.run([sys.executable, "-I", str(relocation), str(self.home), "test"],
                       check=True, capture_output=True, env=self.env)

        with patch.object(channel, "running_sessions", return_value=[{"sessionId": self.session, "pid": os.getpid()}]):
            rows = channel.discover({"accounts": [account], "workspaces": [self.project], "fresh": True})
            self.assertEqual(len(rows), 1)
            self.assertEqual(rows[0]["cli_id"], self.session)
            self.assertEqual(rows[0]["connection"], connection)
            self.assertTrue(rows[0]["running"])
            self.assertFalse(rows[0]["external_running"])
            view = channel.view(channel.config_directory(account), self.session)
            self.assertEqual(view["connection"], connection)
            self.assertEqual([turn["prompt"] for turn in view["turns"]], ["existing history"])

    @unittest.skipUnless(os.name == "posix", "guest relocation runs on POSIX")
    def test_recovered_history_reads_appends_through_both_paths(self):
        account = "a" * 24
        share = self.home / ".local/share"
        share.mkdir(parents=True)
        moved = self.home / "other-volume"
        moved.mkdir()
        current = share / "workbench"
        current.symlink_to(moved)
        former = share / "cage"
        former.symlink_to("workbench")
        relative = Path("claude-accounts", account, "config")
        name = Path("projects/project", self.session + ".jsonl")
        recovery = share / "workbench.recovered-fixture"
        recovery.mkdir(mode=0o700)
        backing = recovery / "cage" / relative / name
        backing.parent.mkdir(parents=True)
        normal = current / relative / name
        normal.parent.mkdir(parents=True)
        normal.symlink_to(backing)
        unrelated = str(uuid.uuid4())
        (normal.parent / (unrelated + ".jsonl")).symlink_to(backing)

        def append(writer, content):
            row = {"cwd": self.project, "uuid": str(uuid.uuid4()), "type": "user", "message": {"content": content}}
            writer.write(json.dumps(row) + "\n")
            writer.flush()

        with backing.open("a", encoding="utf-8") as writer, patch.object(channel, "running_sessions", return_value=[]):
            append(writer, "first prompt")
            config = current / relative
            request = {"accounts": [account], "workspaces": [self.project]}
            first = channel.discover(request)
            self.assertEqual([row["cli_id"] for row in first], [self.session])
            token = channel.view_token(config, self.session)

            append(writer, "old terminal appended this")
            self.assertNotEqual(channel.view_token(config, self.session), token)
            self.assertEqual([row["cli_id"] for row in channel.discover(request)], [self.session])
            self.assertEqual(channel.view(config, unrelated)["turns"], [])
            for root in (former, current, moved):
                self.assertEqual([row["prompt"] for row in channel.view(root / relative, self.session)["turns"]],
                                 ["first prompt", "old terminal appended this"])

        subpath = name.parent / self.session / "subagents"
        children = config / subpath
        children.mkdir(parents=True)
        stored = recovery / "cage" / relative / subpath
        stored.mkdir(parents=True)
        for filename in ("agent-linked.jsonl", "agent-hardlinked.jsonl", "agent-conflict.jsonl"):
            (stored / filename).write_text(filename)
        (children / "agent-linked.jsonl").symlink_to(stored / "agent-linked.jsonl")
        os.link(stored / "agent-hardlinked.jsonl", children / "agent-hardlinked.jsonl")
        (children / "agent-conflict.jsonl").write_text("different current data")
        (children / "agent-foreign.jsonl").symlink_to(stored / "agent-conflict.jsonl")

        purge = {"cli_id": self.session, "config": str(config), "workspace": self.project, "expect_history": True}
        unlink = Path.unlink
        def interrupted(path, *args, **kwargs):
            if path == normal.parent.resolve() / normal.name:
                raise OSError("interrupted before removing alias")
            return unlink(path, *args, **kwargs)
        with patch.object(channel, "active_session", return_value=False):
            with patch.object(Path, "unlink", interrupted), self.assertRaisesRegex(OSError, "interrupted"):
                channel.purge_session(purge)
            self.assertFalse(backing.exists())
            self.assertTrue(normal.is_symlink())
            self.assertEqual(channel.purge_session(purge), {"ok": True})
            self.assertEqual(channel.purge_session(purge), {"ok": True})
        self.assertFalse(os.path.lexists(normal))
        self.assertFalse((stored / "agent-linked.jsonl").exists())
        self.assertFalse((stored / "agent-hardlinked.jsonl").exists())
        self.assertEqual((stored / "agent-conflict.jsonl").read_text(), "agent-conflict.jsonl")

    def test_history_pairs_tool_only_rows_and_keeps_task_notice(self):
        self.history(self.session, self.project, [
            {"type": "user", "message": {"content": "run"}},
            {"type": "assistant", "message": {"content": [
                {"type": "tool_use", "id": "tool-1", "name": "Bash", "input": {"description": "检查结果", "command": "private-command"}},
                {"type": "tool_use", "id": "tool-2", "name": "Read", "input": {"file_path": "result.md"}},
            ]}},
            {"type": "user", "message": {"content": [
                {"type": "tool_result", "tool_use_id": "tool-2", "content": "private-output"},
                {"type": "tool_result", "tool_use_id": "tool-1", "is_error": True},
            ]}},
            {"type": "user", "isMeta": True, "message": {"content": "<task-notification><summary>完成</summary></task-notification>"}},
        ])
        view = channel.view(channel.config_directory("default"), self.session)
        self.assertEqual(len(view["turns"]), 2)
        tools = view["turns"][0]["tools"]
        self.assertEqual([(t["name"], t["status"], t["detail"]) for t in tools],
                         [("Bash", "failed", "检查结果"), ("Read", "completed", "result.md")])
        self.assertTrue(view["turns"][1]["prompt"].startswith("<task-notification>"))
        self.assertNotIn("private-", json.dumps(view))

    def test_concurrent_send_and_stale_approval(self):
        with channel.state_file(self.session) as state:
            state.update(cli_id=self.session, config=str(channel.config_directory("default")), workspace=self.project, pid=os.getpid())
        process = subprocess.Popen([sys.executable, "-I", str(source), "serve", self.session],
                                   env=self.env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        def stop():
            process.stdin.close()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
            process.stdout.close()
            process.stderr.close()
        self.addCleanup(stop)
        def event(message):
            process.stdin.write(json.dumps({"jsonrpc": "2.0", **message}) + "\n")
            process.stdin.flush()
        event({"id": 1, "method": "initialize", "params": {"protocolVersion": "2024-11-05"}})
        handshake = json.loads(process.stdout.readline())["result"]
        self.assertIn("claude/channel/permission", handshake["capabilities"]["experimental"])
        self.assertNotIn("cage", json.dumps(handshake).lower())
        self.assertNotIn("guest", json.dumps(handshake).lower())
        event({"method": "notifications/initialized"})
        def rpc(**fields):
            result = subprocess.run([sys.executable, "-I", str(source), "rpc", "-"], env=self.env, text=True,
                                    input=json.dumps({"cli_id": self.session, "connection": self.session, **fields}), capture_output=True, check=True)
            return json.loads(result.stdout)
        request = str(uuid.uuid4())
        with concurrent.futures.ThreadPoolExecutor(2) as workers:
            replies = list(workers.map(lambda _: rpc(action="send", request_id=request, text="once"), range(2)))
        self.assertEqual(replies, [{"ok": True}, {"ok": True}])
        sent = json.loads(process.stdout.readline())
        self.assertEqual(sent["params"]["meta"]["request_id"], request)
        self.assertFalse(select.select([process.stdout], [], [], 0.1)[0])
        self.assertIn("error", rpc(action="send", request_id=request, text="changed"))
        event({"method": "notifications/claude/channel/permission_request", "params": {
            "request_id": "abcde", "tool_name": "Bash", "input_preview": '{"command":"echo test"}'}})
        path = self.root / self.session / "state.json"
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline and not channel.read_json(path).get("approvals"):
            time.sleep(0.01)
        approval = channel.read_json(path)["approvals"][0]
        self.assertIn("error", rpc(action="approve", approval_id=str(uuid.uuid4()), allow=True))
        self.assertEqual(rpc(action="approve", approval_id=approval["id"], allow=False), {"ok": True})
        self.assertEqual(json.loads(process.stdout.readline())["params"], {"request_id": "abcde", "behavior": "deny"})
        self.assertIn("error", rpc(action="approve", approval_id=approval["id"], allow=True))
        with channel.state_file(self.session) as state:
            state["resume_task"] = True
        self.assertEqual(rpc(action="resume"), {"ok":True})
        self.assertEqual(rpc(action="resume"), {"ok":True})
        resumed = json.loads(process.stdout.readline())
        self.assertEqual(resumed["params"]["meta"], {"resume":"true"})
        self.assertFalse(select.select([process.stdout], [], [], 0.1)[0], "resume was injected twice")

    def test_launch_preserves_status_line_padding_and_utf8_state(self):
        utf8_path = self.root / "utf8.json"
        channel.save(utf8_path, {"title": "中文会话🚀"})
        self.assertEqual(channel.read_json(utf8_path)["title"], "中文会话🚀")
        fake_account = self.home / "claude-account"
        fake_account.write_text(
            "def profile(name): return name\n"
            "def has_status_line(base): return False\n"
            "def status_line(command): return {'type': 'command', 'command': command, 'padding': 2}\n",
            encoding="utf-8",
        )
        connection = str(uuid.uuid4())
        account_id = "1" * 24
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel, "active_session", return_value=False), \
                patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": connection, "session_id": self.session,
                            "prefix": ["env", "ACCOUNT_SUBJECT=" + "a" * 64, str(fake_account), "run", account_id]})
        self.assertTrue(execute.called)
        settings = channel.read_json(self.root / connection / "settings.json")
        self.assertEqual(settings["statusLine"]["padding"], 2)

    def test_clear_reuses_terminal_without_resuming_previous_account_history(self):
        connection, fresh = str(uuid.uuid4()), str(uuid.uuid4())
        config = self.home / ".claude"
        old = self.history(self.session, self.project, [{"type": "user", "message": {"content": "original task"}}])
        original = old.read_bytes()
        frozen = self.root.parent / "cli-account-switches" / connection / "history.jsonl"
        frozen.parent.mkdir(parents=True)
        frozen.write_bytes(original)
        with channel.state_file(connection) as state:
            state.update(cli_id=self.session, config=str(config), workspace=self.project,
                         channel_pid=os.getpid(), pid=os.getpid(), account_resume=True,
                         resume_task=True, resume_transcript=str(frozen))
        def fire(event, session_id, **extra):
            payload = {"hook_event_name": event, "session_id": session_id, "cwd": self.project, **extra}
            with patch.object(channel.sys, "stdin", io.StringIO(json.dumps(payload))):
                channel.hook(connection)
        fire("SessionStart", self.session, source="compact")
        prior = channel.view(config, self.session)
        self.assertTrue(prior["resume_pending"])
        self.assertEqual(prior["turns"][0]["prompt"], "original task")
        fire("StopFailure", self.session, error="rate_limit")
        fire("SessionEnd", self.session, reason="clear")
        fire("SessionStart", fresh, source="clear")
        view = channel.view(config, fresh)
        self.assertEqual(view["connection"], connection)
        self.assertTrue(view["running"])
        self.assertEqual(view["turns"], [])
        self.assertEqual(view["account_failure"], "")
        self.assertFalse(view["resume_pending"])
        self.assertTrue(view["can_send"])
        self.assertEqual(frozen.read_bytes(), original)
        self.assertEqual(old.read_bytes(), original)
        self.assertEqual(channel.view(config, self.session)["turns"][0]["prompt"], "original task")
        # A delayed end notification for the old session cannot take the PTY back.
        fire("UserPromptSubmit", fresh)
        fire("SessionEnd", self.session, reason="clear")
        self.assertTrue(channel.view(config, fresh)["active"])

    def test_turn_completion_state_deduplicates_and_suppresses_failures(self):
        connection = str(uuid.uuid4())
        state_path = self.root / connection / "state.json"
        def fire(event_name, **extra):
            payload = {"hook_event_name": event_name, "session_id": self.session, "cwd": self.project, **extra}
            with patch.object(channel.sys, "stdin", io.StringIO(json.dumps(payload))):
                channel.hook(connection)

        # Stray Stop before any prompt does not advance turn_done.
        fire("Stop")
        self.assertIsNone(channel.read_json(state_path).get("turn_done"))

        # Turn 1 completes normally; duplicate Stop keeps turn_done at 1.
        fire("UserPromptSubmit")
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 1)
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 1)

        # Turn 2 ends with StopFailure; subsequent Stop must not advance turn_done.
        fire("UserPromptSubmit")
        fire("StopFailure", error="rate_limit")
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 1)

        # Turn 3 canceled via stopped flag; Stop must not advance turn_done.
        fire("UserPromptSubmit")
        with channel.state_file(connection) as state:
            state["stopped"] = True
            state["busy"] = False
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 1)

        # Turn 4 ends via SessionEnd; no completion advance.
        fire("UserPromptSubmit")
        fire("SessionEnd")
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 1)

        # Turn 5 completes normally (continuous second completed turn).
        fire("UserPromptSubmit")
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 2)

    def test_late_stop_does_not_release_a_newer_send(self):
        connection = str(uuid.uuid4())
        state_path = self.root / connection / "state.json"
        transcript = self.home / "transcript.jsonl"
        transcript.write_text(json.dumps({"type": "user", "message": {"content": "earlier"}}) + "\n")
        def fire(event_name):
            payload = {"hook_event_name": event_name, "session_id": self.session, "cwd": self.project, "transcript_path": str(transcript)}
            with patch.object(channel.sys, "stdin", io.StringIO(json.dumps(payload))):
                channel.hook(connection)

        fire("UserPromptSubmit")
        # The phone stops the turn, then a new send is admitted before the
        # cancelled turn's Stop hook arrives.
        with channel.state_file(connection) as state:
            state.update(stopped=True, busy=False)
        request_id = str(uuid.uuid4())
        with channel.state_file(connection) as state:
            state.pop("stopped", None)
            state["pending_send"] = request_id
        fire("Stop")
        state = channel.read_json(state_path)
        self.assertEqual(state.get("pending_send"), request_id, "late Stop released the newer send")
        self.assertIsNone(state.get("turn_done"), "late Stop counted as a completed reply")
        # Once Claude has taken the message, its own Stop completes the turn.
        with transcript.open("a") as stream:
            stream.write(json.dumps({"type": "user", "isMeta": True, "message": {"content": f'<channel source="cage" request_id="{request_id}">\nhi\n</channel>'}}) + "\n")
        fire("Stop")
        state = channel.read_json(state_path)
        self.assertIsNone(state.get("pending_send"))
        self.assertEqual(state.get("turn_done"), 1)
        # A missing transcript never releases a send.
        with channel.state_file(connection) as state:
            state["pending_send"] = str(uuid.uuid4())
        transcript.unlink()
        fire("Stop")
        self.assertIsNotNone(channel.read_json(state_path).get("pending_send"))

    def watcher(self, request):
        source = Path(__file__).with_name("cli_events_watch.py")
        helper = Path(__file__).with_name("cli_channel.py").read_text(encoding="utf-8")
        # Mirror the host: the watcher reuses cli_channel.py's ROOT line.
        root = next(line for line in helper.split("\n") if line.startswith("ROOT = "))
        script = self.home / "watch.py"
        script.write_text("import os\nfrom pathlib import Path\n_controller_context = dict(os.environ)\n" + root + "\n" + source.read_text(encoding="utf-8"))
        watcher = subprocess.Popen(
            [sys.executable, "-I", str(script), json.dumps(request)],
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, env=self.env,
        )
        self.addCleanup(lambda: (watcher.kill(), watcher.wait(timeout=5), watcher.stdout.close(), watcher.stderr.close()))
        return watcher

    def read_event(self, watcher, timeout=5):
        ready = select.select([watcher.stdout], [], [], timeout)[0]
        self.assertTrue(ready, "watcher produced no event")
        return json.loads(watcher.stdout.readline())

    def test_watch_streams_fresh_events_for_active_connections(self):
        for inotify in (True, False):
            with self.subTest(inotify=inotify):
                stale, active, old, late = (str(uuid.uuid4()) for _ in range(4))
                now = time.time()
                channel.save(self.root / stale / "state.json", {"cli_id": self.session, "turn_done": 3, "updated_at": now})
                channel.save(self.root / active / "state.json", {"cli_id": self.session, "turn_done": 1, "updated_at": now})
                # A completion from before the stream started is a backlog.
                channel.save(self.root / old / "state.json", {"cli_id": self.session, "turn_done": 4, "updated_at": now - 600,
                                                             "approvals": [{"id": "a-old"}]})
                watcher = self.watcher({"connections": [active, old, late], "heartbeat": 30, "inotify": inotify})
                # The first event also waits for the guest Python interpreter to start.
                first = self.read_event(watcher, timeout=15)
                self.assertEqual(first["id"], f"{active}:turn:1")
                self.assertEqual(first["event"], "turn_completed")
                channel.save(self.root / active / "state.json", {"cli_id": self.session, "turn_done": 2, "updated_at": time.time()})
                self.assertEqual(self.read_event(watcher)["id"], f"{active}:turn:2")
                # Inactive connections are never read.
                channel.save(self.root / stale / "state.json", {"cli_id": self.session, "turn_done": 4, "updated_at": time.time()})
                channel.save(self.root / old / "state.json", {"cli_id": self.session, "turn_done": 5, "updated_at": time.time()})
                self.assertEqual(self.read_event(watcher)["id"], f"{old}:turn:5")
                # A connection whose directory appears after the watcher started.
                channel.save(self.root / late / "state.json", {"cli_id": self.session, "approvals": [{"id": "a1"}], "updated_at": time.time()})
                event = self.read_event(watcher)
                self.assertEqual((event["id"], event["event"]), (f"{late}:approval:a1", "approval_requested"))
                self.assertFalse(select.select([watcher.stdout], [], [], 0.3)[0], "unexpected extra event")

if __name__ == "__main__":
    unittest.main()
