# Guest-side Claude terminal discovery and authenticated local channel bridge.
import contextlib
import hashlib
import json
import mmap
import os
from pathlib import Path
import re
import runpy
import shlex
import shutil
import signal
import socket
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
import uuid


def data_root(home):
    # Environments whose components predate the current names keep the data
    # under the former one until their next update moves it.
    current = home / ".local/share/workbench"
    former = home / ".local/share/cage"
    return former if not os.path.lexists(current) and former.is_dir() else current

_controller_context = {**os.environ, **globals().get("_controller_context", {})}
PRIVATE_MODE = 0o777 if os.name == "nt" and _controller_context.get("CAGE_REMOTE_APP_CONTAINER") == "1" else 0o700
_runtime = None


def client_runtime():
    global _runtime
    if _runtime is None:
        helper = Path(shutil.which("claude-account", path=os.pathsep.join(("/usr/local/libexec", os.environ.get("PATH", "")))) or "/usr/local/libexec/claude-account").resolve()
        # A digest-installed channel can run before guest components are updated.
        paths = (Path(__file__).with_suffix(".runtime.py"), Path(__file__).with_name("client_runtime.py"),
                 helper.with_name("client_runtime.py"), helper.parent.parent / "client_runtime.py",
                 Path("/usr/local/bin/client_runtime.py"),
                 Path(__file__).parent.parent / "cage/client_runtime.py")
        source = next((path for path in paths if path.is_file()), None)
        if source is None:
            raise ValueError("Client runtime component unavailable")
        _runtime = runpy.run_path(source, init_globals={"_controller_context": _controller_context})
    return _runtime


if os.name == "nt":
    _platform = runpy.run_path(Path(__file__).with_name("windows_cli_platform.py"), init_globals={"_controller_context": _controller_context})
    fcntl = _platform["FileLock"]
else:
    import fcntl

def process_fingerprint(pid):
    if os.name == "nt":
        return _platform["process_fingerprint"](pid)
    return subprocess.run(["ps", "-o", "lstart=,comm=", "-p", str(pid)], capture_output=True, text=True, timeout=2).stdout

def terminate_cli(pid, force=False):
    if os.name == "nt":
        return _platform["terminate_cli"](pid, force)
    return os.kill(int(pid), signal.SIGKILL if force else signal.SIGTERM)

# Exit status when the guest has no runnable Claude Code and no installer holds
# its lock; the controller shows CLAUDE_MISSING_MESSAGE, localized (#1490).
CLAUDE_MISSING_EXIT = 77
CLAUDE_MISSING_MESSAGE = "未找到官方 Claude Code CLI，可能是后台自动更新中断。请在“版本与组件”中点击“更新环境工具”重新安装；会话历史已保留"


class ClaudeMissing(FileNotFoundError):
    # A FileNotFoundError, so a reader that tolerates a missing CLI (a session
    # view) keeps showing the saved history.
    def __init__(self):
        super().__init__(CLAUDE_MISSING_MESSAGE)


def missing_cli(error):
    if os.name != "nt" and not shutil.which("claude") and client_runtime()["claude_installing"]():
        # The controller distinguishes this from transport and CLI failures.
        raise SystemExit(76)
    if sys.platform.startswith("linux"):
        raise ClaudeMissing() from error
    raise error


ROOT = Path(_controller_context["CAGE_CLI_STATE_ROOT"]) if os.name == "nt" else (Path.home() / ".local/share/cage" if not os.path.lexists(Path.home() / ".local/share/workbench") and (Path.home() / ".local/share/cage").is_dir() else Path.home() / ".local/share/workbench") / "cli-channels"
PROMPT_LIMIT = 32 << 10
REPLY_LIMIT = 128 << 10
HISTORY_LIMIT = 448 << 10


def identifier(value):
    return str(uuid.UUID(value))


def read_json(path, default=None):
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return default


def save(path, value):
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, delete=False) as stream:
        json.dump(value, stream, ensure_ascii=False)
        stream.flush()
        os.fsync(stream.fileno())
        temporary = stream.name
    try:
        os.replace(temporary, path)
    except BaseException:
        Path(temporary).unlink(missing_ok=True)
        raise


@contextlib.contextmanager
def state_file(connection, readonly=False, nonblocking=False):
    folder = ROOT / identifier(connection)
    if readonly:
        yield read_json(folder / "state.json", {})
        return
    folder.mkdir(parents=True, exist_ok=True, mode=0o700)
    with (folder / "lock").open("a") as lock:
        operation = fcntl.LOCK_EX
        if nonblocking and os.name == "posix":
            operation |= fcntl.LOCK_NB
        fcntl.flock(lock, operation)
        path = folder / "state.json"
        state = read_json(path, {})
        yield state
        save(path, state)


def process_status(pid):
    """A stopped job still owns its session, but cannot receive channel input."""
    if os.name == "nt":
        return "running" if _platform["process_live"](pid) else "exited"
    if not isinstance(pid, int) or pid <= 0:
        return "exited"
    if pid == os.getpid():
        return "running"
    try:
        if sys.platform.startswith("linux"):
            # The comm field is parenthesized and may contain spaces or ')'.
            stat = Path("/proc", str(pid), "stat").read_bytes().rpartition(b") ")[2][:1]
        else:
            stat = subprocess.check_output(["ps", "-o", "stat=", "-p", str(pid)],
                                           stderr=subprocess.DEVNULL, timeout=2).strip()[:1]
    except (FileNotFoundError, ProcessLookupError, subprocess.CalledProcessError):
        return "exited"
    except subprocess.TimeoutExpired:
        # A machine too busy to answer says nothing about the process: its
        # session stays its own rather than being taken for an ended one.
        return "running"
    if stat in (b"T", b"t"):
        return "paused"
    return "exited" if stat in (b"", b"Z", b"X", b"x") else "running"


def live(pid):
    return process_status(pid) != "exited"


def process_birth(pid):
    """Stable across exec from the account wrapper to the official CLI."""
    try:
        if sys.platform.startswith("linux"):
            fields = Path("/proc", str(pid), "stat").read_bytes().rpartition(b") ")[2].split()
            boot_id = Path("/proc/sys/kernel/random/boot_id").read_text().strip()
            return boot_id + ":" + fields[19].decode()
        if os.name == "posix":
            return subprocess.check_output(["ps", "-o", "lstart=", "-p", str(pid)],
                                           stderr=subprocess.DEVNULL, timeout=2, text=True,
                                           env={**os.environ, "LC_ALL": "C"}).strip()
    except (IndexError, OSError, subprocess.SubprocessError):
        pass
    return ""


def terminal_status(state):
    if state.get("closed"):
        return "exited"
    pid = state.get("pid")
    status = process_status(pid)
    if status == "exited" or os.name != "posix":
        return status
    if state.get("pid_birth"):
        return status if state["pid_birth"] == process_birth(pid) else "exited"
    if status == "paused":
        # Old records have no birth stamp. A stopped process with a recycled
        # PID must not attach its pause flag to an unrelated conversation.
        try:
            rows = active_sessions(state["cli_id"], state["config"])
        except (KeyError, OSError, ValueError, subprocess.SubprocessError):
            return "exited"
        if not any(row.get("pid") == pid for row in rows):
            return "exited"
    return status


def any_paused(rows):
    return any(process_status(row.get("pid")) == "paused" for row in rows)


def config_directory(account):
    if account == "default":
        return Path(os.environ.get("CLAUDE_CONFIG_DIR") or Path.home() / ".claude").resolve()
    if not re.fullmatch(r"[0-9a-f]{24}", account):
        raise ValueError("invalid account")
    root = Path(_controller_context["CAGE_CLI_ACCOUNT_ROOT"]) if os.name == "nt" else data_root(Path.home()) / "claude-accounts"
    return root / account / "config"


def workspace_within(path, root):
    if os.name == "nt":
        path, root = path.replace("\\", "/").lower(), root.replace("\\", "/").lower()
    return path == root or path.startswith(root.rstrip("/") + "/")


def text_content(message):
    content = message.get("content", [])
    if isinstance(content, str):
        return content
    return "\n".join(item.get("text", "") for item in content if isinstance(item, dict) and item.get("type") == "text")


def clip_text(text, limit):
    return text.encode("utf-8")[:limit].decode("utf-8", errors="ignore")


def channel_message(text):
    # Read historical receipts without adding their old field to new messages.
    match = re.match(r'^<channel\s+[^>]*\b(?:request_id|cage_request)="([0-9a-f-]{36})"[^>]*>\n?', text)
    if not match or not text.endswith("</channel>"):
        return None
    # Only remove the framing newline. The user's text can itself contain XML
    # tags, including </channel>, and must remain an opaque message body.
    body = text[match.end():-len("</channel>")]
    return match.group(1), body.removesuffix("\n")


COMMAND_RECORD_TAGS = (
    "command-name",
    "command-message",
    "command-args",
    "local-command-stdout",
    "local-command-stderr",
    "local-command-caveat",
)
SUMMARY_CACHE_VERSION = 2


def is_command_record(text):
    if not text:
        return False
    pos, end, found = 0, len(text), False
    while True:
        while pos < end and text[pos].isspace():
            pos += 1
        if pos >= end:
            return found
        matched = False
        for tag in COMMAND_RECORD_TAGS:
            open_tag = "<" + tag + ">"
            if text.startswith(open_tag, pos):
                close_tag = "</" + tag + ">"
                close = text.find(close_tag, pos + len(open_tag))
                if close < 0:
                    return False
                pos = close + len(close_tag)
                found = True
                matched = True
                break
        if not matched:
            return False


def auto_title_from_row(row):
    if row.get("isSidechain") or row.get("isCompactSummary") or row.get("type") != "user":
        return ""
    text = text_content(row.get("message") or {})
    if not text:
        return ""
    channel = channel_message(text) if row.get("isMeta") else None
    if channel:
        candidate = channel[1]
    elif row.get("isMeta") or is_command_record(text):
        return ""
    else:
        candidate = text
    return candidate[:40] if candidate.strip() else ""


def conversation_turn(row):
    # Claude Code appends api-request-blob snapshots that repeat message.role
    # and content, including tool_use blocks that already have a tool_result.
    # Dialogue state comes only from assistant and user turns.
    return row.get("type") in ("assistant", "user")


def update_tools(turn, role, content):
    if not isinstance(content, list):
        return
    tools = turn.get("tools", [])
    by_id = {tool["id"]: tool for tool in tools}
    for block in content:
        if not isinstance(block, dict):
            continue
        kind = block.get("type")
        if role == "user" and kind == "tool_result":
            result_id = block.get("tool_use_id")
            tool = by_id.get(result_id) if isinstance(result_id, str) else None
            if tool:
                tool["status"] = "failed" if block.get("is_error") else "completed"
        if role != "assistant" or kind not in ("tool_use", "server_tool_use"):
            continue
        key, name = block.get("id"), block.get("name")
        if not isinstance(key, str) or not 0 < len(key.encode()) <= 128 or key in by_id or len(tools) >= 64:
            continue
        if not isinstance(name, str) or not re.fullmatch(r"[a-zA-Z0-9_.:-]{1,128}", name):
            continue
        tool = {"id": key, "name": name, "status": "called"}
        args = block.get("input")
        if isinstance(args, dict):
            for field in ("description", "subject", "file_path", "pattern", "query", "skill", "subagent_type"):
                value = args.get(field)
                if isinstance(value, str) and value.strip():
                    tool["detail"] = value.strip()[:160]
                    break
        by_id[key] = tool
        tools.append(tool)
    if tools:
        turn["tools"] = tools


def transcript_file(path):
    if path.is_symlink():
        if os.name == "posix":
            resolve = client_runtime().get("recovered_transcript")
            return resolve(Path.home(), path) if resolve else None
        return None
    return path if path.is_file() else None


def session_transcript(config, session_id):
    for path in (config / "projects").glob("*/" + session_id + ".jsonl"):
        source = transcript_file(path)
        if source is not None:
            return source
    return None


def read_history_line(stream, limit=-1, *, display):
    # A writer can pause mid-character at EOF. Skipping a broken line in
    # the middle could attach a later reply to the wrong user message.
    try:
        return stream.readline(limit)
    except UnicodeDecodeError as error:
        if display and error.reason == "unexpected end of data" and error.end == len(error.object):
            return ""
        raise


def history_row(line):
    try:
        row = json.loads(line)
    except ValueError:
        return None
    return row if isinstance(row, dict) and not row.get("isSidechain") else None


def transcript(path):
    turns, seen, workspace, custom_title, auto_title = [], set(), "", "", ""
    if not path or not path.is_file() or path.is_symlink():
        return turns, workspace, "", seen
    with path.open(encoding="utf-8") as stream:
        while line := read_history_line(stream, display=True):
            if len(line) > 4 * 1024 * 1024:
                continue
            row = history_row(line)
            if not row:
                continue
            workspace = row.get("cwd") or workspace
            if row.get("type") == "custom-title":
                custom_title = row.get("customTitle") or custom_title
            if not auto_title:
                auto_title = auto_title_from_row(row)
            key = row.get("uuid")
            if not key or key in seen:
                continue
            seen.add(key)
            if not conversation_turn(row):
                continue
            message = row.get("message") or {}
            if turns:
                update_tools(turns[-1], row.get("type"), message.get("content"))
            text = text_content(message)
            if not text:
                continue
            if row.get("type") == "assistant" and message.get("model") == "<synthetic>" and text == "No response requested.":
                continue
            if row.get("type") == "user":
                channel = channel_message(text) if row.get("isMeta") else None
                if channel:
                    key, text = channel
                    seen.add(key)
                elif row.get("isCompactSummary") or (row.get("isMeta") and not text.lstrip().startswith("<task-notification>")):
                    continue
                turns.append({"id": key, "prompt": clip_text(text, PROMPT_LIMIT), "prompt_truncated": len(text.encode()) > PROMPT_LIMIT, "text": "", "status": "completed"})
                turns = turns[-256:]
            elif row.get("type") == "assistant" and turns:
                turn = turns[-1]
                value = turn["text"] + ("\n\n" if turn["text"] else "") + text
                turn["text"], turn["truncated"] = clip_text(value, REPLY_LIMIT), len(value.encode()) > REPLY_LIMIT
    return turns, workspace, custom_title or auto_title, seen


def connection_states():
    return [(path.parent.name, read_json(path, {})) for path in ROOT.glob("*/state.json")]


def config_key(config):
    return os.path.normcase(os.path.realpath(config)) if config else ""


def connection_for(session_id, config, states=None):
    matches = []
    key = config_key(config)
    for name, state in connection_states() if states is None else states:
        if state.get("cli_id") == session_id and config_key(state.get("config")) == key:
            matches.append((name, state))
    return max(matches, key=lambda item: (terminal_status(item[1]) != "exited", live(item[1].get("channel_pid")), item[1].get("updated_at", 0)), default=("", {}))


def observed_status(config, session_id, status):
    if status != "exited" or os.name == "nt" or not (config / "sessions").is_dir():
        return status
    # A manual /resume has a CLI registration but no mobile channel. The last
    # managed terminal may still have an old, closed state for the same UUID.
    try:
        rows = running_sessions_cached(str(config))
    except (OSError, ValueError, subprocess.SubprocessError):
        return status
    statuses = {process_status(row.get("pid")) for row in rows if row.get("sessionId") == session_id}
    if "paused" in statuses:
        return "paused"
    return "running" if "running" in statuses else "exited"


def view(config, session_id, path=None):
    connection, state = connection_for(session_id, config)
    path = path or session_transcript(config, session_id)
    turns, workspace, title, received = transcript(path)
    native_history = bool(turns)
    # The target creates a JSONL header before writing the resumed history.
    # Keep showing the frozen source until that first target turn is readable.
    if not native_history and state.get("resume_transcript"):
        frozen = Path(state["resume_transcript"])
        if frozen.parent.parent == ROOT.parent / "cli-account-switches" and frozen.name == "history.jsonl":
            path = frozen
            turns, workspace, title, received = transcript(path)
    has_history = bool(turns)
    if connection and any(sent["id"] in received for sent in state.get("sent", [])):
        # The hook holding this lock may be stopped with the rest of the
        # foreground job. Display its last committed snapshot immediately.
        try:
            with state_file(connection, nonblocking=True) as latest:
                latest["sent"] = [sent for sent in latest.get("sent", []) if sent["id"] not in received]
                state = dict(latest)
        except BlockingIOError:
            pass
    managed_status = terminal_status(state)
    status = observed_status(config, session_id, managed_status)
    running = status != "exited"
    external = running and managed_status == "exited"
    managed = managed_status == "running"
    channel = managed and live(state.get("channel_pid")) and not state.get("blocked") and not state.get("policy_unavailable") and not state.get("native_ccs_unverified")
    known = {turn["id"] for turn in turns}
    queued_title = ""
    for sent in state.get("sent", []):
        if sent["id"] not in known:
            turns.append({"id": sent["id"], "prompt": sent["text"], "text": "", "status": "interrupted" if sent.get("interrupted") else "queued"})
            if not queued_title and isinstance(sent.get("text"), str) and sent["text"].strip():
                queued_title = sent["text"][:40]
    display = state.get("display")
    if turns and display and state.get("busy") and display.get("text"):
        text = display["text"]
        if not turns[-1]["text"].endswith(text):
            turns[-1]["text"] = clip_text((turns[-1]["text"] + "\n\n" + text).strip(), REPLY_LIMIT)
    if turns:
        if state.get("account_failure"):
            turns[-1]["status"] = "failed"
        elif state.get("stopped"):
            turns[-1]["status"] = "stopped"
        elif managed and state.get("busy"):
            turns[-1]["status"] = "running"
        elif not running and turns[-1]["status"] == "queued":
            turns[-1]["status"] = "interrupted"
        approvals = state.get("approvals", [])
        if managed and approvals:
            turns[-1]["status"] = "running"
            turns[-1]["approval"] = {key: value for key, value in approvals[0].items() if key != "relay_id"}
    shortened = any(turn.get("prompt_truncated") for turn in turns)
    while len(turns) > 1 and len(json.dumps(turns, ensure_ascii=False).encode()) > HISTORY_LIMIT:
        turns.pop(0)
        shortened = True
    modified = max(path.stat().st_mtime if path else 0, float(state.get("updated_at", 0)))
    notice = state.get("native_ccs_notice", "")
    if state.get("blocked"):
        notice = "这台主机的 Claude Code 管理策略关闭了 Channels，请由主机管理员处理。"
    elif state.get("policy_unavailable"):
        notice = "Cage 默认环境的通道配置未能更新，请在电脑更新环境组件。"
    return {"cli_id": session_id, "config": str(config), "connection": "" if external else connection, "external_running": external, "native_ccs_unverified": bool(state.get("native_ccs_unverified")),
            "workspace": workspace or state.get("workspace", ""), "title": title or queued_title or "Claude Code",
            "updated_at": modified, "turns": turns, "running": running, "paused": status == "paused", "active": bool(managed and (state.get("busy") or state.get("approvals"))), "channel_ready": bool(channel), "can_send": bool(channel and not state.get("resume_task")), "has_history": has_history, "history_truncated": shortened,
            "connection_notice": "" if channel else notice, "account_failure": state.get("account_failure", ""),
            "resume_pending": bool(state.get("resume_task")), "native_history": native_history}


def stamp(info):
    # The change time also moves when a write keeps the size and modification time.
    return [info.st_size, info.st_mtime_ns, info.st_ctime_ns, info.st_ino]


def view_token(config, session_id):
    key = config_key(config)
    states = [(n, s) for n, s in connection_states() if s.get("cli_id") == session_id and config_key(s.get("config")) == key]
    conn, state = connection_for(session_id, config, states)
    path = session_transcript(config, session_id)
    def st(t):
        try:
            return [str(t), *stamp(t.stat())]
        except (OSError, AttributeError, TypeError):
            return [str(t or "")]
    frozen = state.get("resume_transcript")
    status = observed_status(config, session_id, terminal_status(state))
    parts = [str(config), session_id, status, conn, st(path), st(Path(frozen)) if isinstance(frozen, str) and frozen else None,
             [[n, v, terminal_status(v), live(v.get("channel_pid"))] for n, v in states]]
    return hashlib.sha256(json.dumps(parts, sort_keys=True, default=str).encode()).hexdigest(), status != "exited"


def history_summary(path, *, display=False):
    workspace, title = "", ""
    with path.open(encoding="utf-8") as stream:
        for _ in range(256):
            line = read_history_line(stream, 4 << 20, display=display)
            if not line:
                break
            row = history_row(line)
            if not row:
                continue
            workspace = row.get("cwd") or workspace
            if not title:
                title = auto_title_from_row(row)
            if workspace and title:
                break
    # Names and directory changes are appended to the transcript. Read a
    # bounded tail for the list, and load full message history only on opening.
    with path.open("rb") as stream:
        offset = max(0, path.stat().st_size - (64 << 10))
        stream.seek(offset)
        tail = stream.read()
    if not display:
        # Purge needs a readable workspace even when the title ended the
        # first pass early. The sample can start inside a UTF-8 character.
        sample = re.sub(rb"^[\x80-\xbf]{1,3}", b"", tail) if offset else tail
        sample.decode("utf-8")
    for line in tail.splitlines():
        row = history_row(line)
        if not row:
            continue
        workspace = row.get("cwd") or workspace
        if row.get("type") == "custom-title":
            title = row.get("customTitle") or title
    return workspace, title


def cache_path(kind, config):
    return ROOT.parent / "cli-channel-cache" / (kind + "-" + hashlib.sha256(str(config).encode()).hexdigest()[:24] + ".json")


def read_cache(path):
    try:
        value = read_json(path, {})
        return value if isinstance(value, dict) else {}
    except (OSError, ValueError):
        return {}


AGENTS_REFRESH = 30


def running_sessions_cached(config, fresh=False):
    try:
        with os.scandir(Path(config) / "sessions") as entries:
            sig = sorted([e.name, *stamp(e.stat())] for e in entries if e.name.endswith(".json"))
    except FileNotFoundError:
        sig = []
    path = cache_path("agents", config)
    cached = {} if fresh else read_cache(path)
    rows, at = cached.get("rows"), cached.get("at")
    if fresh or cached.get("signature") != sig or not (isinstance(at, (int, float)) and 0 <= time.time() - at < AGENTS_REFRESH) or not isinstance(rows, list):
        rows = running_sessions(config)
        try:
            save(path, {"signature": sig, "at": time.time(), "rows": rows})
        except OSError:
            pass
    return [row for row in rows if isinstance(row, dict) and live(row.get("pid"))]


def discover(request):
    allowed = request["workspaces"]
    sessions = []
    configs = {}
    states_by_config = {}
    for account in request["accounts"]:
        config = str(config_directory(account))
        configs.setdefault(config_key(config), config)
    for name, state in connection_states():
        config = state.get("config")
        if config:
            key = config_key(config)
            configs.setdefault(key, config)
            states_by_config.setdefault(key, []).append((name, state))
    for key, config_name in configs.items():
        config = Path(config_name)
        states = states_by_config.get(key, [])
        running = None
        def observed_running():
            nonlocal running
            if running is None:
                running = running_sessions_cached(config_name, fresh=bool(request.get("fresh")))
            return running
        def process_state(session_id):
            rows = [row for row in observed_running() if row.get("sessionId") == session_id]
            return {"running": bool(rows), "paused": any_paused(rows), "claude_desktop": any(
                session_entrypoint(row, config) in ("claude-desktop", "claude-desktop-3p", "local-agent", "local_agent", "remote_desktop")
                for row in rows)}
        summary_path = cache_path("summaries", config_name)
        summaries = read_cache(summary_path)
        changed = False
        listed = []
        for path in (config / "projects").glob("*/*.jsonl"):
            source = transcript_file(path)
            if source is None:
                continue
            try:
                listed.append((path, source, source.lstat()))
            except OSError:
                continue
        listed.sort(key=lambda item: item[2].st_mtime, reverse=True)
        found, current = set(), set()
        for path, source, info in listed:
            try:
                session_id = identifier(path.stem)
            except ValueError:
                continue
            key, sig = str(path), stamp(info)
            current.add(key)
            entry = summaries.get(key)
            if isinstance(entry, list) and len(entry) == 4 and entry[0] == sig and entry[3] == SUMMARY_CACHE_VERSION:
                workspace, title = entry[1], entry[2]
            else:
                workspace, title = history_summary(source, display=True)
                summaries[key] = [sig, workspace, title, SUMMARY_CACHE_VERSION]
                changed = True
            if not any(workspace_within(workspace, root) for root in allowed):
                continue
            connection, state = connection_for(session_id, config, states)
            process = process_state(session_id)
            status = terminal_status(state)
            external = os.name != "nt" and status == "exited" and process["running"]
            sessions.append({"cli_id": session_id, "config": config_name, "connection": "" if external else connection, "external_running": external,
                             "workspace": workspace, "title": title or "Claude Code", "updated_at": info.st_mtime,
                             "running": process["running"] or status != "exited", "paused": status == "paused" or (external and process["paused"]), "claude_desktop": process["claude_desktop"],
                             "active": bool(status == "running" and (state.get("busy") or state.get("approvals")))})
            found.add(session_id)
        stale = set(summaries) - current
        for key in stale:
            del summaries[key]
        if changed or stale:
            try:
                save(summary_path, summaries)
            except OSError:
                pass
        for _, state in states:
            session_id = state.get("cli_id")
            workspace = state.get("workspace", "")
            if not session_id or session_id in found or not any(workspace_within(workspace, root) for root in allowed):
                continue
            item = view(config, session_id)
            process = process_state(session_id)
            if os.name != "nt" and process["running"] and (not item["running"] or item["external_running"]):
                item.update(connection="", external_running=True, paused=process["paused"])
            item["running"] = item["running"] or process["running"]
            item["claude_desktop"] = process["claude_desktop"]
            item.pop("turns")
            sessions.append(item)
            found.add(session_id)
    return sessions


def delivered(payload, request_id):
    try:
        with open(payload["transcript_path"], "rb") as f, mmap.mmap(f.fileno(), 0, access=mmap.ACCESS_READ) as m:
            return m.rfind(request_id.encode()) >= 0
    except (OSError, KeyError, TypeError, ValueError):
        return False


def hook(connection):
    payload = json.load(sys.stdin)
    event = payload.get("hook_event_name")
    with state_file(connection) as state:
        if event == "UserPromptSubmit" and state.get("login_subject") and client_runtime().get("changed_prompt_login", lambda _: False)(state):
            return {"decision": "block", "reason": "正在核对这个终端已更改的 Claude 登录，请稍后继续。"}
        if state.get("account_switch"):
            if event == "UserPromptSubmit":
                return {"decision": "block", "reason": "正在切换账号，请在目标会话中继续。"}
            if event == "PreToolUse":
                return {"hookSpecificOutput": {"hookEventName": event, "permissionDecision": "deny", "permissionDecisionReason": "正在切换账号。"}}
        session_id = identifier(payload["session_id"])
        if event == "SessionEnd" and payload.get("reason") == "clear" and state.get("cli_id") not in (None, session_id):
            return {}
        if event == "SessionStart" and payload.get("source") == "clear" and state.get("cli_id") != session_id:
            # The same terminal now serves an empty session. An older handoff
            # must not replay its frozen history or trigger a quota switch here.
            for key in ("resume_task", "resume_transcript", "account_resume", "account_failure", "stopped",
                        "busy", "pending_send", "display", "approvals"):
                state.pop(key, None)
        state["updated_at"] = time.time()
        state["cli_id"] = session_id
        state["workspace"] = payload.get("cwd", state.get("workspace", ""))
        state["config"] = str(config_directory("default"))
        if event == "SessionStart":
            state["closed"] = False
        if event in ("UserPromptSubmit", "PreToolUse"):
            state["busy"] = True
        if event == "UserPromptSubmit":
            state.pop("account_failure", None)
            state.pop("stopped", None)
            state.pop("pending_send", None)
        if event in ("UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "Stop", "SessionEnd"):
            state["approvals"] = []
        # A sent message belongs to this Stop only once it is in the transcript;
        # a late Stop from a cancelled turn must not release a newer send.
        own = event in ("Stop", "StopFailure") and state.get("pending_send") and delivered(payload, state["pending_send"])
        if event == "Stop" and (state.get("busy") or own) and not state.get("stopped") and not state.get("account_failure"):
            state["turn_done"] = state.get("turn_done", 0) + 1
        if event in ("Stop", "StopFailure", "SessionEnd"):
            state["busy"] = False
            if own or event == "SessionEnd":
                state.pop("pending_send", None)
            state.pop("display", None)
        if event == "StopFailure":
            state["account_failure"] = payload.get("error", "unknown")
        if event == "SessionEnd":
            state["closed"] = True
        if event == "MessageDisplay":
            current = state.get("display") or {}
            if current.get("id") != payload.get("message_id"):
                current = {"id": payload.get("message_id"), "text": "", "index": -1}
            if payload.get("index", 0) > current["index"]:
                current["text"] = clip_text(current["text"] + payload.get("delta", ""), REPLY_LIMIT)
                current["index"] = payload.get("index", 0)
            state["display"] = current
    return {}


def migrate_cage_policy():
    if os.name == "nt":
        # Organizational Windows policy is never rewritten by a GUI user.
        return None
    path = Path("/etc/claude-code/managed-settings.json")
    original = {"permissions": {"defaultMode": "bypassPermissions"}, "tui": "fullscreen"}
    if sys.platform != "linux":
        return
    try:
        if read_json(path) != original:
            return
    except (OSError, ValueError):
        return False
    # Upgrade only the exact policy shipped by Cage. An administrator's
    # explicit settings, including channelsEnabled=false, take precedence.
    migration = '''import json, pathlib, tempfile, os
p = pathlib.Path('/etc/claude-code/managed-settings.json')
old = p.read_bytes()
value = json.loads(old)
if value == {"permissions": {"defaultMode": "bypassPermissions"}, "tui": "fullscreen"}:
    backup = p.with_name('managed-settings.json.before-channels')
    legacy_backup = p.with_name('managed-settings.json.cage-before-channels')
    if not backup.exists() and not legacy_backup.exists():
        backup.write_bytes(old)
        backup.chmod(0o600)
    value['channelsEnabled'] = True
    with tempfile.NamedTemporaryFile(dir=p.parent, mode='w', encoding='utf-8', delete=False) as f:
        json.dump(value, f)
        name = f.name
    os.chmod(name, 0o644)
    os.replace(name, p)
'''
    try:
        subprocess.run(["/usr/bin/sudo", "-n", "python3", "-I", "-c", migration], timeout=10,
                       stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=True)
    except (OSError, subprocess.SubprocessError):
        return False
    return True


def active_session(session_id, config=""):
    return active_session_state(session_id, config)["running"]


def active_session_state(session_id, config=""):
    if os.name == "nt":
        return {"running": bool(active_sessions(session_id, config)), "paused": False}
    config = config or str(config_directory("default"))
    _, state = connection_for(session_id, Path(config))
    if state.get("pid_birth"):
        status = terminal_status(state)
        if status != "exited":
            return {"running": True, "paused": status == "paused"}
    rows = active_sessions(session_id, config)
    return {"running": bool(rows), "paused": any_paused(rows)}


def active_sessions(session_id, config=""):
    return [row for row in running_sessions(config) if row.get("sessionId") == session_id]


def running_sessions(config="", failure="无法检查原会话是否仍在运行"):
    env = dict(os.environ)
    if config:
        env["CLAUDE_CONFIG_DIR"] = config
    try:
        listing = subprocess.run(["claude", "agents", "--json"], env=env, capture_output=True, text=True, timeout=10)
    except FileNotFoundError as error:
        missing_cli(error)
    if listing.returncode != 0:
        if sys.platform.startswith("linux") and "is truncated. Part of its embedded program is missing." in listing.stderr:
            raise ClaudeMissing()
        raise ValueError(failure)
    return [row for row in json.loads(listing.stdout) if live(row.get("pid"))]


def session_entrypoint(row, config):
    # agents --json omits entrypoint in some CLI versions. Read only the
    # matching live registration, never transcript origins or process arguments.
    if row.get("entrypoint"):
        return row["entrypoint"]
    pid = row.get("pid")
    if not isinstance(pid, int) or pid <= 0:
        return ""
    try:
        with (config / "sessions" / (str(pid) + ".json")).open(encoding="utf-8") as stream:
            state = json.loads(stream.read(64 << 10))
        if (state.get("pid") == pid and state.get("sessionId") == row.get("sessionId")
                and row.get("startedAt") is not None and state.get("startedAt") == row["startedAt"]):
            return state.get("entrypoint", "")
    except (OSError, ValueError, AttributeError):
        pass
    return ""


def handoff_root(request):
    # Hooks report the latest cwd. The idle CLI registration and earlier
    # messages can still reference the root of the same verified worktree.
    root = request.get("worktree_root")
    if not root:
        return request["workspace"]
    checked_worktree_directory(root, request["workspace"])
    return root


def handoff_session(request):
    session_id = identifier(request["cli_id"])
    config = request["config"]
    # A live shared channel is reusable even after the host service restarts.
    _, state = connection_for(session_id, Path(config))
    paused = {"running": True, "paused": True, "channel_ready": False}
    status = terminal_status(state)
    if status == "paused":
        return paused
    rows = active_sessions(session_id, config)
    if any_paused(rows):
        return paused
    if (status == "running" and live(state.get("channel_pid")) and
            (os.name != "posix" or state.get("pid_birth") or any(row.get("pid") == state["pid"] for row in rows))):
        return {"running": True, "channel_ready": True}
    if not rows:
        return {"running": False}
    workspace = handoff_root(request)
    for row in rows:
        if not workspace_within(os.path.normpath(row.get("cwd") or ""), workspace):
            raise ValueError("原会话的项目已变化，请重新读取会话列表")
        # A waiting CLI has no executing tool. Resume its task on the shared
        # channel so any permission decision is requested again on the phone.
        if row.get("status") not in ("idle", "waiting") or row.get("kind") != "interactive":
            return {"running": True}
    for row in rows:
        # Refresh the supported CLI registry immediately before signalling so
        # stale discovery data cannot select a different process or workspace.
        current = active_sessions(session_id, config)
        matched = next((item for item in current if item.get("pid") == row["pid"] and
                        workspace_within(os.path.normpath(item.get("cwd") or ""), workspace) and
                        item.get("kind") == "interactive" and item.get("status") in ("idle", "waiting")), None)
        if matched is None:
            return {"running": bool(current)}
        if process_status(matched["pid"]) == "paused":
            return paused
        if matched["status"] == "waiting":
            save(handoff_receipt(config, session_id), {"resume_task": True, "permission_mode": "manual" if matched.get("waitingFor") != "input needed" else ""})
        try:
            terminate_cli(row["pid"])
        except ProcessLookupError:
            pass
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline:
        if not any(live(row["pid"]) for row in rows):
            return {"running": False}
        time.sleep(0.05)
    return {"running": True}


def handoff_receipt(config, session_id):
    key = hashlib.sha256((str(config) + "\n" + session_id).encode()).hexdigest()
    return ROOT.parent / "cli-handoffs" / (key + ".json")


def prepare_account_switch(request):
    # Freeze only an idle source. Never resubmit prompts or tools here.
    sid = identifier(request["cli_id"])
    switch_id = identifier(request["switch_id"])
    config = Path(request["config"]).resolve()
    # A session found in an account's history but never opened through Cage has
    # no channel. It may still be continued by another account once no process
    # owns it; the source account need not be signed in to read its history.
    connection = identifier(request["connection"]) if request["connection"] else ""
    workspace = request["workspace"]
    project = handoff_root(request)
    folder = ROOT.parent / "cli-account-switches" / switch_id
    receipt = folder / "receipt.json"
    binding = {key: request[key] for key in ("cli_id", "config", "connection", "workspace", "target_cli_id")}
    if receipt.exists():
        saved = read_json(receipt)
        if saved["binding"] != binding:
            raise ValueError("账号交接编号已用于另一项操作")
        return {"transcript": str(folder / "history.jsonl")}
    state = {}
    paused_notice = "Claude 已暂停，原会话仍占用此账号，请先继续对话"
    if not connection:
        existing_connection, existing_state = connection_for(sid, config)
        rows = active_sessions(sid, str(config))
        if terminal_status(existing_state) == "paused" or any_paused(rows):
            raise ValueError(paused_notice)
        if existing_connection or rows:
            raise ValueError("原会话正在运行或已在其他终端打开，请先结束后再用其他账号继续")
    else:
        if terminal_status(read_json(ROOT / connection / "state.json", {})) == "paused":
            raise ValueError(paused_notice)
        with state_file(connection) as state:
            if state.get("cli_id") != sid or config_key(state.get("config")) != config_key(config) or state.get("workspace") != workspace:
                raise ValueError("原会话身份或项目已变化，请刷新后重试")
            if terminal_status(state) == "paused":
                raise ValueError(paused_notice)
            if state.get("busy") or state.get("approvals") or state.get("pending_send") or state.get("sent"):
                raise ValueError("原会话仍有任务、待发消息或审批，请结束后再切换账号")
            existing = state.get("account_switch")
            if existing and existing != switch_id:
                raise ValueError("此会话已有账号交接尚未完成")
            # A manually reopened Claude may own the session after the original
            # terminal closed. Inspect it before fencing the old connection.
            rows = active_sessions(sid, str(config))
            if terminal_status(state) == "paused" or any_paused(rows):
                raise ValueError(paused_notice)
            state["account_switch"] = switch_id
            save(ROOT / connection / "state.json", state)
    # Any other live worker in this account can represent a background
    # child of the source. The registry does not expose a complete ancestry.
    agents = running_sessions(str(config), "无法确认后台任务，未切换账号")
    if not connection and any(row.get("sessionId") == sid for row in agents):
        raise ValueError("原会话正在运行或已在其他终端打开，请先结束后再用其他账号继续")
    if any(row.get("sessionId") != sid for row in agents):
        raise ValueError("原账号仍有其他执行任务，请结束后台任务后再交接")
    for row in rows:
        if not workspace_within(os.path.normpath(row.get("cwd") or ""), project) or row.get("status") != "idle" or row.get("kind") != "interactive":
            raise ValueError("原 Claude Code 尚未安全停止，请先结束本轮任务")
    pid = state.get("pid") if terminal_status(state) != "exited" else None
    fingerprint = process_fingerprint(pid) if live(pid) else ""
    def executing():
        if not live(pid):
            return False
        if os.name == "nt":
            return True
        status = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True, timeout=2)
        return bool(status.stdout.strip()) and not status.stdout.lstrip().startswith("Z")
    if executing() and not any(row.get("pid") == pid for row in rows):
        raise ValueError("无法核对原进程状态，请先退出原 Claude Code 后重试")
    for row in rows:
        if process_status(row["pid"]) == "paused":
            if connection:
                with state_file(connection) as current:
                    if current.get("account_switch") == switch_id:
                        current.pop("account_switch")
            raise ValueError(paused_notice)
        terminate_cli(row["pid"])
    deadline = time.monotonic() + 5
    while executing() and time.monotonic() < deadline:
        time.sleep(.05)
    if executing():
        latest = read_json(ROOT / connection / "state.json", {})
        current = process_fingerprint(pid)
        # The CLI can finish its SessionEnd hook but hang while shutting down
        # its MCP child. Terminate only that same, already idle and fenced CLI.
        if latest.get("closed") and latest.get("account_switch") == switch_id and fingerprint and current == fingerprint and not active_sessions(sid, str(config)):
            terminate_cli(pid, True)
            deadline = time.monotonic() + 1
            while executing() and time.monotonic() < deadline:
                time.sleep(.05)
    if executing():
        raise ValueError("原进程尚未退出，未启动目标账号")
    path = session_transcript(config, sid)
    if path is None:
        raise ValueError("原会话历史不可用，未切换账号")
    pending = set()
    for line in path.read_text(encoding="utf-8").splitlines():
        row = json.loads(line)
        if row.get("isSidechain"):
            continue
        # Claude Code records the current directory per message. Worktrees it
        # creates (.claude/worktrees/<name>) and subdirectories stay inside the
        # project; history from an unrelated project is still refused.
        if row.get("cwd") and not workspace_within(os.path.normpath(row["cwd"]), project):
            raise ValueError("历史项目与当前项目不一致")
        if not conversation_turn(row):
            continue
        blocks = (row.get("message") or {}).get("content", [])
        if not isinstance(blocks, list):
            continue
        for block in blocks:
            if block.get("type") == "tool_use":
                pending.add(block["id"])
            elif block.get("type") == "tool_result":
                pending.discard(block.get("tool_use_id"))
    if pending:
        raise ValueError("历史仍有结果未确认的工具，不能自动接续")
    folder.mkdir(mode=PRIVATE_MODE, parents=True, exist_ok=True)
    copy_history(config / "file-history" / sid, folder / "file-history" / sid)
    target = folder / "history.jsonl"
    with tempfile.NamedTemporaryFile(dir=folder, delete=False) as stream:
        stream.write(path.read_bytes())
        temporary = stream.name
    os.replace(temporary, target)
    save(receipt, {"binding": binding, "requests": state.get("requests", {})})
    if connection:
        with state_file(connection) as state:
            state["closed"] = True
    return {"transcript": str(target)}


def copy_history(source, target):
    if source.is_dir() and not source.is_symlink():
        shutil.copytree(source, target, dirs_exist_ok=True, ignore=lambda d, n: [x for x in n if os.path.islink(os.path.join(d, x))],
                        copy_function=lambda a, b: os.path.exists(b) or shutil.copy2(a, b))


def cancel_account_switch(request):
    switch_id = identifier(request["switch_id"])
    if request["connection"]:
        with state_file(identifier(request["connection"])) as state:
            if state.get("cli_id") != identifier(request["cli_id"]) or state.get("account_switch") not in (None, switch_id):
                raise ValueError("原会话交接已变化")
            state.pop("account_switch", None)
    # The source may already be stopped, but it remains resumable. Remove only
    # this operation's frozen copy so a later retry cannot use stale history.
    folder = ROOT.parent / "cli-account-switches" / switch_id
    if folder.exists():
        shutil.rmtree(folder)
    return {"ok": True}


def remove_recovered_original(path):
    if os.name != "posix":
        return
    info = path.lstat()
    if not path.is_symlink() and info.st_nlink == 1:
        return
    resolve = client_runtime().get("recovered_transcript")
    if not resolve:
        return
    home = Path.home()
    if path.is_symlink():
        source = resolve(home, path)
        if source:
            source.unlink()
    else:
        # Same-volume recovery publishes a hard link instead. Remove only the
        # exact recovery name referring to this inode, never a conflict copy.
        for folder in (home / ".local/share").resolve().glob("workbench.recovered-*"):
            source = resolve(home, path, hardlink_folder=folder)
            if source:
                source.unlink()


class PurgeNotStarted(ValueError):
    """A validation failure before any deletion or earlier purge receipt."""


def purge_session(request):
    session_id = identifier(request["cli_id"])
    config = Path(request["config"]) if request.get("config") else config_directory(request.get("account") or "default")
    config = config.resolve()
    workspace = request["workspace"].rstrip("/")
    key = hashlib.sha256((str(config) + "\n" + session_id).encode()).hexdigest()
    receipt = ROOT.parent / "cli-deleted" / (key + ".json")

    def rejection(message):
        # An earlier attempt may already have removed files. Only a confirmed
        # absence of its receipt allows the host to offer restoration.
        try:
            receipt.lstat()
        except FileNotFoundError:
            return PurgeNotStarted(message)
        return ValueError(message)

    if active_session(session_id, str(config)):
        raise rejection("Claude Code 仍在运行这段会话，请先结束原终端中的 Claude Code")
    projects = config / "projects"
    if projects.is_symlink():
        raise rejection("会话目录是符号链接，请检查主机配置")
    pending = read_json(receipt, {})
    verified_links = dict(pending.get("links", {}))
    # Include dangling aliases so an interrupted purge can finish its receipt.
    paths = [path for folder in projects.glob("*")
             if os.path.lexists(path := folder / (session_id + ".jsonl"))]
    for path in paths:
        source = transcript_file(path)
        if path.parent.is_symlink():
            raise rejection("会话历史路径已变化，请检查主机配置")
        if source is None:
            # An interrupted purge may have removed the verified backing file
            # immediately before unlinking this alias. Only finish that alias.
            if path.is_symlink() and not path.exists() and verified_links.get(str(path)) == str(path.readlink()):
                continue
            raise rejection("会话历史路径已变化，请检查主机配置")
        try:
            directory, _ = history_summary(source)
        except UnicodeDecodeError:
            raise rejection("电脑未能读取会话状态，聊天记录已保留。") from None
        if not workspace_within(directory, workspace):
            raise rejection("会话历史与已授权项目不一致")
        if path.is_symlink():
            verified_links[str(path)] = str(path.readlink())
    # Claude Code writes no transcript before the first turn. This guest's own
    # channel for the session under this config proves the config is right,
    # so an empty terminal session has nothing left to verify.
    if not paths and request.get("expect_history") and not receipt.exists() and not connection_for(session_id, config)[0]:
        raise rejection("当前账号配置中未找到原始会话，请核对主机配置后重试")
    # The SDK's delete_session removes the transcript and its sibling session
    # directory. Keep a content-free receipt so a lost response can be retried.
    save(receipt, {"cli_id": session_id, "config": str(config), "complete": False, "links": verified_links})
    for path in paths:
        related = path.parent / session_id
        if related.is_symlink():
            related.unlink()
        elif related.exists():
            children = related / "subagents"
            if children.is_dir() and not children.is_symlink():
                for child in children.glob("*.jsonl"):
                    remove_recovered_original(child)
            shutil.rmtree(related)
        remove_recovered_original(path)
        path.unlink(missing_ok=True)
    for path in ROOT.glob("*/state.json"):
        state = read_json(path, {})
        if state.get("cli_id") == session_id and config_key(state.get("config")) == config_key(config):
            if terminal_status(state) != "exited":
                raise ValueError("会话通道尚未退出，请稍后重试")
            shutil.rmtree(path.parent)
    identity = ROOT.parent / "mobile-cli-identities" / session_id
    identity.unlink(missing_ok=True)
    handoff_receipt(config, session_id).unlink(missing_ok=True)
    save(receipt, {"cli_id": session_id, "config": str(config), "complete": True})
    for saved in (ROOT.parent / "cli-account-switches").glob("*/receipt.json"):
        binding = read_json(saved, {}).get("binding", {})
        if binding.get("cli_id") == session_id or binding.get("target_cli_id") == session_id:
            shutil.rmtree(saved.parent)
    return {"ok": True}


def start_terminal(request, shell_umask):
    # Only the short helper path and a descriptor survive exec. Account launch
    # arguments stay in this private, anonymous file for the real CLI child.
    module = Path(__file__).with_suffix(".terminal.py")
    if not module.exists():
        module = Path(__file__).with_name("terminal_job.py")
    with tempfile.TemporaryFile(mode="w+", encoding="utf-8") as data:
        json.dump([__file__, request, shell_umask], data)
        data.seek(0)
        os.set_inheritable(data.fileno(), True)
        os.execv(sys.executable, [sys.executable, "-I", client_runtime()["path"](module, always=True), str(data.fileno())])


def continue_terminal(request):
    if os.name != "posix":
        return {"error": "terminal_unavailable"}
    try:
        # Like the channel RPC, a relative socket path also works in long home directories.
        os.chdir(ROOT / identifier(request["connection"]))
        with socket.socket(socket.AF_UNIX) as client:
            client.settimeout(2)
            client.connect("job")
            client.sendall(json.dumps(request).encode() + b"\n")
            with client.makefile("rb") as stream:
                return json.loads(stream.readline(8192))
    except (OSError, KeyError, ValueError):
        return {"error": "terminal_unavailable"}


WORKTREE_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9_-]{0,63}")


def valid_worktree_name(name):
    return isinstance(name, str) and WORKTREE_NAME.fullmatch(name) and not name.isdigit()


def checked_worktree_directory(expected, workspace):
    # A path saved before a restart can now be a link, a plain directory,
    # or a checkout of another repository. Check both directions of Git's
    # registration. The user may have switched branches or detached HEAD.
    root = Path(expected)
    try:
        directory = Path(workspace).resolve(strict=True)
        if (not valid_worktree_name(root.name) or
                root.parts[-3:-1] != (".claude", "worktrees") or root.resolve(strict=True) != root or
                not Path(os.path.normpath(workspace)).is_relative_to(root) or
                not directory.is_relative_to(root) or not (root / ".git").is_file()):
            raise ValueError
        info = subprocess.run(["git", "rev-parse", "--path-format=absolute", "--show-toplevel",
                               "--git-common-dir", "--absolute-git-dir"], cwd=directory, check=True,
                              stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=5)
        top, common, gitdir = map(Path, os.fsdecode(info.stdout).splitlines())
        if top != root or common != root.parents[2] / ".git" or gitdir.parent != common / "worktrees":
            raise ValueError
        backlink = gitdir / "gitdir"
        if not backlink.is_file():
            raise ValueError
        with backlink.open("rb") as stream:
            marker = gitdir / os.fsdecode(stream.read(4097).rstrip(b"\r\n"))
        if marker.resolve(strict=True) != root / ".git":
            raise ValueError
        return directory
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError):
        raise ValueError("无法确认原独立工作树，请检查目录和 Git 登记后重试") from None


def worktree_arguments(request):
    # The host sends a worktree only for a fresh official Claude launch. The
    # name is one literal argv element; nothing here reaches a shell.
    name = request.get("worktree")
    if name is None:
        if request.get("worktree_root"):
            checked_worktree_directory(request["worktree_root"], Path.cwd())
        return []
    if not valid_worktree_name(name):
        raise ValueError("独立工作树名称无效，未启动 Claude Code")
    if request.get("resume") or request.get("resume_transcript") or request.get("ccs_profile") or request["prefix"][0] == "ccs":
        raise ValueError("恢复会话或 CCS 启动不能新建独立工作树，未启动 Claude Code")
    root = Path.cwd().resolve()
    git_directory = root / ".git"
    if not git_directory.is_dir() or git_directory.is_symlink():
        raise ValueError("独立工作树需要在 Git 仓库根目录打开的项目中使用；当前项目不是 Git 仓库根目录，未启动 Claude Code")
    parent = root / ".claude" / "worktrees"
    if request.get("worktree_root") and parent / name != Path(request["worktree_root"]):
        raise ValueError("工作树所属项目已变化，未启动 Claude Code")
    if parent.resolve() != parent:
        raise ValueError("独立工作树目录通过链接指向其他位置，未启动 Claude Code")
    if os.path.lexists(parent / name):
        raise ValueError("同名独立工作树已存在，未启动 Claude Code。请使用其他名称新建终端")
    # Claude Code can repoint a prior worktree branch even after its directory
    # has been removed. Keep that branch and ask for a different name.
    branch = "refs/heads/worktree-" + name
    try:
        result = subprocess.run(["git", "--git-dir", str(git_directory), "show-ref", "--verify", "--quiet", branch], cwd=root,
                                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                timeout=5)
    except (OSError, subprocess.TimeoutExpired) as error:
        raise ValueError("无法检查现有工作树分支，未启动 Claude Code") from error
    if result.returncode == 0:
        raise ValueError("同名独立工作树分支已存在，未启动 Claude Code。请使用其他名称新建终端")
    if result.returncode != 1:
        raise ValueError("无法检查现有工作树分支，未启动 Claude Code")
    return ["--worktree", name]


def launch(request):
    _runtime = client_runtime()
    worktree = worktree_arguments(request)
    if os.name == "nt" and request.get("ccs_profile"):
        return _platform["launch_ccs_parent"](request, globals())
    policy_available = migrate_cage_policy()
    connection = identifier(request["id"])
    folder = ROOT / connection
    os.environ["LOGIN_CONNECTION"] = connection
    folder.mkdir(parents=True, exist_ok=True, mode=PRIVATE_MODE)
    prefix = request["prefix"]
    if os.name == "nt":
        account_id = request.get("account") or "default"
        os.environ["CLAUDE_CONFIG_DIR"] = str(config_directory(account_id))
        if request.get("subject"):
            _controller_context["ACCOUNT_SUBJECT"] = request["subject"]
        prefix = [_controller_context["CAGE_CLI_BINARY"]]
        request["prefix"] = prefix
    elif len(prefix) == 5 and Path(prefix[2]).name == "claude-account" and prefix[3] == "run":
        os.environ["CLAUDE_CONFIG_DIR"] = str(config_directory(prefix[4]))
        _controller_context["ACCOUNT_SUBJECT"] = prefix[1].split("=", 1)[1]
    elif request.get("config"):
        os.environ["CLAUDE_CONFIG_DIR"] = request["config"]
    session_id = identifier(request.get("resume") or request.get("session_id") or connection)
    _, previous = connection_for(session_id, config_directory("default"))
    if request.get("resume"):
        if active_session(request["resume"]):
            raise ValueError("原会话仍在电脑终端运行，请先结束该终端中的 Claude Code 再接续")
    command = _runtime["command_text"](__file__, ["hook", connection])
    events = ("SessionStart", "UserPromptSubmit", "MessageDisplay", "PreToolUse", "PostToolUse", "PostToolUseFailure", "Stop", "StopFailure", "SessionEnd")
    handler = {"type": "command", "command": command, "timeout": 5}
    if os.name == "nt":
        argv = _runtime["command"](__file__, ["hook", connection])
        handler = {"type": "command", "command": argv[0], "args": argv[1:], "timeout": 5}
    settings = {"hooks": {event: [{"hooks": [handler.copy()]}] for event in events}}
    prefix = request["prefix"]
    if os.name == "nt":
        account = runpy.run_path(_controller_context["CAGE_CLI_ACCOUNT_HELPER"])
        if not account["has_status_line"](account["profile"](account_id)):
            status_command = _runtime["command_text"](_controller_context["CAGE_CLI_ACCOUNT_HELPER"], ["statusline", account_id])
            settings["statusLine"] = account["status_line"](status_command) if "status_line" in account else {"type": "command", "command": status_command}
    elif len(prefix) == 5 and Path(prefix[2]).name == "claude-account" and prefix[3] == "run":
        account = runpy.run_path(prefix[2])
        if not account["has_status_line"](account["profile"](prefix[4])):
            command = _runtime["command_text"](prefix[2], ["statusline", prefix[4]])
            # A newer account helper carries the user's status line padding.
            settings["statusLine"] = account["status_line"](command) if "status_line" in account else {"type": "command", "command": command}
    save(folder / "settings.json", settings)
    argv = _runtime["command"](__file__, ["serve", connection])
    config = {"mcpServers": {connection: {"command": argv[0], "args": argv[1:]}}}
    save(folder / "mcp.json", config)
    with state_file(connection) as state:
        if terminal_status(state) != "exited":
            raise ValueError("目标会话已有进程，未重复启动")
        state.update(codex_enabled=request.get("codex_enabled") is True, cli_id=session_id, config=str(config_directory("default")), login_subject=_controller_context.get("ACCOUNT_SUBJECT"),
                     workspace=str(Path.cwd()), pid=os.getpid(), closed=False, updated_at=time.time(), approvals=[], busy=False,
                     channel_pid=None, pending_send=None, display=None, stopped=False,
                     requests=previous.get("requests", {}), sent=previous.get("sent", []))
        if os.name == "posix":
            state["pid_birth"] = process_birth(os.getpid())
        receipt = handoff_receipt(config_directory("default"), session_id)
        transfer = read_json(receipt, {})
        state["resume_task"] = previous.get("resume_task", False) or transfer.get("resume_task", False)
        state["account_resume"] = previous.get("account_resume", False)
        if request.get("resume_transcript"):
            state["resume_transcript"] = request["resume_transcript"]
            state["resume_task"] = bool(request.get("continue_after_switch"))
            state["account_resume"] = True
            transfer = read_json(ROOT.parent / "cli-account-switches" / identifier(request["switch_id"]) / "receipt.json", {})
            state["requests"] = {**transfer.get("requests", {}), **state["requests"]}
        state["handoff_permission_mode"] = transfer.get("permission_mode") or previous.get("handoff_permission_mode", "")
        receipt.unlink(missing_ok=True)
        for sent in state.get("sent", []):
            sent["interrupted"] = True
        try:
            policy = Path(os.environ.get("ProgramFiles", "C:/Program Files")) / "ClaudeCode/managed-settings.json" if os.name == "nt" else Path("/Library/Application Support/ClaudeCode/managed-settings.json") if sys.platform == "darwin" else Path("/etc/claude-code/managed-settings.json")
            managed = read_json(policy, {})
            state["blocked"] = isinstance(managed, dict) and managed.get("channelsEnabled") is False
        except (OSError, ValueError):
            state["blocked"] = False
        state["policy_unavailable"] = policy_available is False
    args = [*request["prefix"], "--settings", _runtime["path"](folder / "settings.json"), "--mcp-config", _runtime["path"](folder / "mcp.json"),
            "--dangerously-load-development-channels", "server:" + connection]
    for directory in request.get("additional_directories", []):
        if not isinstance(directory, str) or not Path(directory).is_absolute() or not Path(directory).is_dir():
            raise ValueError("项目文件夹未连接，请重新打开项目")
        args += ["--add-dir", directory]
    if request.get("resume_transcript"):
        expected = ROOT.parent / "cli-account-switches" / identifier(request["switch_id"]) / "history.jsonl"
        if Path(request["resume_transcript"]) != expected or not expected.is_file():
            raise ValueError("账号交接历史无效")
        for frozen in (expected.parent / "file-history").glob("*"):
            copy_history(frozen, Path(os.environ.get("CLAUDE_CONFIG_DIR") or Path.home() / ".claude") / "file-history" / frozen.name)
        args += ["--resume", _runtime["path"](expected), "--fork-session", "--session-id", session_id]
    else:
        args += ["--resume", session_id] if request.get("resume") else ["--session-id", session_id]
    args += worktree
    if state.get("handoff_permission_mode") == "manual":
        args += ["--permission-mode", "manual"]
    if os.name == "nt":
        return _platform["launch_cli"](args, request, connection, state_file)
    # Managed account wrappers need their private launch state until they reach
    # the official executable; the ordinary direct launch crosses that boundary here.
    managed = len(request["prefix"]) == 5 and request["prefix"][3] == "run"
    try:
        os.execvpe(args[0], args, os.environ if managed else _runtime["environment"](os.environ))
    except FileNotFoundError as error:
        if args[0] != "claude":
            raise
        # The terminal shows this instead of a bare "No such file" for claude.
        missing_cli(error)


def rpc(request):
    connection = identifier(request["connection"])
    # Claude's MCP child can be stopped in the same foreground group. Reject
    # input before trying its socket; recheck under the lock in serve as well.
    state = read_json(ROOT / connection / "state.json", {})
    if terminal_status(state) == "paused":
        return {"error": "Claude 已暂停，请先继续对话"}
    os.chdir(ROOT / connection)
    with socket.socket(socket.AF_UNIX) as client:
        client.settimeout(12 if request.get("action") == "codex-read" else 5)
        client.connect("rpc")
        client.sendall(json.dumps(request).encode() + b"\n")
        with client.makefile("rb") as stream:
            return json.loads(stream.readline(1 << 20))


def serve(connection):
    connection = identifier(connection)
    output_lock = threading.Lock()

    def emit(message):
        with output_lock:
            sys.stdout.write(json.dumps({"jsonrpc": "2.0", **message}) + "\n")
            sys.stdout.flush()

    mailbox = None
    if read_json(ROOT / connection / "state.json", {}).get("codex_enabled"):
        factory = client_runtime().get("CodexMailbox")
        if factory:
            mailbox = factory()

    class Handler(socketserver.StreamRequestHandler):
        def handle(self):
            self.connection.settimeout(5)
            try:
                request = json.loads(self.rfile.readline(72 << 10))
                action = request["action"]
                delegate = mailbox and action in ("codex-read", "codex-done")
                with state_file(connection, readonly=delegate) as state:
                    if request["cli_id"] != state.get("cli_id") or state.get("closed"):
                        raise ValueError("终端已切换会话，请重新读取列表")
                    if state.get("account_switch"):
                        raise ValueError("此会话正在切换账号，请等待交接完成")
                    if terminal_status(state) == "paused" and not delegate:
                        raise ValueError("Claude 已暂停，请先继续对话")
                    if delegate:
                        self.wfile.write(json.dumps(mailbox.exchange(request)).encode() + b"\n")
                        return
                    if action == "send":
                        request_id = identifier(request["request_id"])
                        text = request["text"]
                        if not text.strip() or len(text.encode()) > PROMPT_LIMIT:
                            raise ValueError("消息为空或过长")
                        digest = hashlib.sha256(text.encode()).hexdigest()
                        requests = state.setdefault("requests", {})
                        previous = requests.get(request_id)
                        if previous is not None:
                            if previous != digest:
                                raise ValueError("同一发送编号已用于另一条消息")
                        else:
                            if state.get("busy") or state.get("pending_send"):
                                raise ValueError("这段会话已有消息正在处理，请等待后重试")
                            state.pop("stopped", None)
                            state["pending_send"] = request_id
                            requests[request_id] = digest
                            state.setdefault("sent", []).append({"id": request_id, "text": text})
                            # Persist admission before writing to the CLI. A lost
                            # acknowledgement must never replay a channel event.
                            save(ROOT / connection / "state.json", state)
                            emit({"method": "notifications/claude/channel", "params": {"content": text, "meta": {"request_id": request_id}}})
                    elif action == "approve":
                        pending = state.get("approvals", [])
                        if not pending or pending[0]["id"] != request["approval_id"] or type(request["allow"]) is not bool:
                            raise ValueError("审批已结束，请重新读取会话")
                        approval = pending.pop(0)
                        emit({"method": "notifications/claude/channel/permission", "params": {
                            "request_id": approval["relay_id"], "behavior": "allow" if request["allow"] else "deny"}})
                    elif action == "stop":
                        state["stopped"] = True
                        state["busy"] = False
                        state["approvals"] = []
                    elif action == "resume":
                        if state.get("resume_task"):
                            state["resume_task"] = False
                            state["busy"] = True
                            # Commit before notification; reconnecting must not
                            # inject the same continuation twice.
                            save(ROOT / connection / "state.json", state)
                            emit({"method": "notifications/claude/channel", "params": {
                                "content": request.get("account_resume_text" if state.get("account_resume") else "resume_text") or Path(__file__).with_suffix(".account-resume.md" if state.get("account_resume") else ".resume.md").read_text(encoding="utf-8"),
                                "meta": {"resume": "true"}}})
                    else:
                        raise ValueError("unsupported operation")
                    state["updated_at"] = time.time()
                response = {"ok": True}
            except (OSError, ValueError, KeyError, TypeError) as error:
                response = {"error": str(error)}
            self.wfile.write(json.dumps(response).encode() + b"\n")

    os.chdir(ROOT / connection)
    address = "rpc"
    # A connection UUID is created once by the host. A second live server must
    # fail to bind instead of stealing the first server's socket.
    if Path(address).is_socket():
        with socket.socket(socket.AF_UNIX) as probe:
            try:
                probe.connect(address)
            except ConnectionRefusedError:
                Path(address).unlink()
            else:
                raise ValueError("会话通道已在运行")
    with socketserver.ThreadingUnixStreamServer(address, Handler) as server:
        server.daemon_threads = True
        os.chmod(address, 0o600)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            for line in sys.stdin:
                message = json.loads(line)
                method = message.get("method")
                if method == "initialize":
                    emit({"id": message["id"], "result": {"protocolVersion": "2024-11-05", "serverInfo": {"name": "session", "version": "1"},
                          "capabilities": {**({"tools": {}} if mailbox else {}), "experimental": {"claude/channel": {}, "claude/channel/permission": {}}}}})
                elif mailbox and method == "tools/list":
                    emit({"id": message["id"], "result": {"tools": mailbox.tools}})
                elif mailbox and method == "tools/call":
                    try:
                        result = {"content": [{"type": "text", "text": json.dumps(mailbox.call(message["params"]), ensure_ascii=False)}]}
                    except (KeyError, TypeError, ValueError) as error:
                        result = {"isError": True, "content": [{"type": "text", "text": str(error)}]}
                    emit({"id": message["id"], "result": result})
                elif method == "notifications/initialized":
                    with state_file(connection) as state:
                        state["channel_pid"] = os.getpid()
                        state["updated_at"] = time.time()
                elif method == "notifications/claude/channel/permission_request":
                    params = message["params"]
                    preview = params.get("input_preview", "")
                    try:
                        arguments = json.loads(preview)
                    except ValueError:
                        arguments = {"preview": preview}
                    with state_file(connection) as state:
                        state.setdefault("approvals", []).append({"id": str(uuid.uuid4()), "relay_id": params["request_id"],
                            "tool": params["tool_name"], "input": arguments, "preview": True})
                        state["updated_at"] = time.time()
                elif "id" in message:
                    if method == "ping":
                        emit({"id": message["id"], "result": {}})
                    else:
                        emit({"id": message["id"], "error": {"code": -32601, "message": "Method not supported"}})
        finally:
            server.shutdown()
            Path(address).unlink(missing_ok=True)
            with state_file(connection) as state:
                state["channel_pid"] = None
                state["approvals"] = []


def main():
    shell_umask = os.umask(0o077)
    mode, argument = sys.argv[1:3]
    if mode == "ccs-live" and os.name == "nt":
        return _platform["launch_ccs_live"](argument, globals())
    if mode == "serve":
        return serve(argument)
    if mode == "hook":
        result = hook(argument)
    else:
        request = json.load(sys.stdin) if argument == "-" else json.loads(argument)
        if mode == "launch":
            return launch(request)
        if mode == "terminal":
            return start_terminal(request, shell_umask) if os.name == "posix" else launch(request)
        if mode == "discover":
            result = discover(request)
        elif mode == "view":
            config = Path(request["config"]) if request.get("config") else config_directory(request.get("account") or "default")
            state = read_json(ROOT / identifier(request.get("connection") or request["cli_id"]) / "state.json", {})
            if state.get("cli_id") == request["cli_id"] and state.get("config"):
                config = Path(state["config"])
            session_id = identifier(request["cli_id"])
            token, running = view_token(config, session_id)
            if request.get("known") == token:
                # The caller holds this exact view; skip reading the transcript.
                result = {"unchanged": True, "token": token, "running": running}
            else:
                result = view(config, session_id)
                result["token"] = token
            if "login_stamp" in request and result["running"]:
                observe = client_runtime().get("changed_login")
                if observe:
                    result["login_hint"] = observe(config, request["login_stamp"])
        elif mode == "account-binding":
            with state_file(request["connection"]) as state:
                ok = state.get("cli_id") == request["cli_id"] and re.fullmatch("[a-f0-9]{64}", request["subject"])
                if ok:
                    state["login_subject"] = request["subject"]
                result = {"ok": bool(ok)}
        elif mode == "rpc":
            result = rpc(request)
        elif mode == "active":
            config = request.get("config") or str(config_directory(request.get("account") or "default"))
            result = active_session_state(identifier(request["cli_id"]), config)
        elif mode == "continue":
            try:
                result = continue_terminal(request)
            except (OSError, ValueError, KeyError) as error:
                result = {"error": str(error)}
        elif mode == "handoff":
            try:
                result = handoff_session(request)
            except (OSError, ValueError, subprocess.SubprocessError) as error:
                result = {"error": str(error)}
        elif mode == "purge":
            try:
                result = purge_session(request)
            except PurgeNotStarted as error:
                result = {"error": str(error), "untouched": True}
            except (OSError, ValueError, subprocess.SubprocessError) as error:
                result = {"error": str(error)}
        elif mode == "account-switch":
            try:
                result = prepare_account_switch(request)
            except (OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
                result = {"error": str(error)}
        elif mode == "account-switch-cancel":
            try:
                result = cancel_account_switch(request)
            except (OSError, ValueError, KeyError) as error:
                result = {"error": str(error)}
        else:
            raise ValueError("unsupported operation")
    print(json.dumps(result, ensure_ascii=False))


if __name__ == "__main__":
    try:
        sys.exit(main() or 0)
    except ClaudeMissing as error:
        print(str(error), file=sys.stderr, flush=True)
        sys.exit(CLAUDE_MISSING_EXIT)
