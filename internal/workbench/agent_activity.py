"""Snapshot live CLI work inside the local Linux environment. Stdout is metadata only."""
import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import time
import uuid


PROC = Path("/proc")
TICKS = os.sysconf("SC_CLK_TCK")
MAX_RECORD = 2 << 20
MAX_TAIL = 4 << 20
TERMINAL_ID = re.compile(r"[0-9a-f]{32}\Z")
ROLLOUT = re.compile(r"rollout-.*-([\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12})\.jsonl\Z")
APPROVAL_REASONS = {"permission prompt", "sandbox request", "worker request", "goal proposal"}


def opaque(*values):
    return hashlib.sha256("\0".join(map(str, values)).encode()).hexdigest()[:32]


def process_stat(directory):
    # Linux /proc/PID/stat fields 3 onwards. A command name can contain ' )'.
    try:
        fields = (directory / "stat").read_bytes().rsplit(b") ", 1)[1].split()
        if fields[0] in (b"Z", b"X", b"x", b"T", b"t"):
            return None
        return fields
    except (FileNotFoundError, ProcessLookupError):
        return None


def read_json(path, limit):
    # Registrations may be stale. Never block on special files in a writable home.
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW), "rb") as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_size > limit:
            raise ValueError("invalid registration")
        value = json.loads(stream.read(limit + 1))
        if not isinstance(value, dict):
            raise ValueError("invalid registration")
        return value


def claude_program(exe, args=()):
    # The native installer names its executable after the installed version.
    return (exe.name in ("claude", "claude.exe")
            or (exe.parent.parts[-2:] == ("claude", "versions") and re.fullmatch(r"\d+\.\d+\.\d+(?:[-.].+)?", exe.name))
            or (exe.name in ("node", "bun") and any(b"/@anthropic-ai/claude-code/" in arg for arg in args[:3])))


def mobile_runner(args):
    return b"--permission-prompt-tool" in args and b"stdio" in args


def claude_task(registry, path, now):
    pid = path.stem
    fields = process_stat(PROC / pid)
    if fields is None:
        return None
    row = read_json(path, 64 << 10)
    if row.get("pid") != int(pid) or str(row.get("procStart")) != fields[19].decode():
        if row.get("procStart") is None:
            raise ValueError("missing process identity")
        return None  # An unrelated process has reused this registration's PID.
    if row.get("kind") not in ("interactive", "bg") or row.get("entrypoint") in (
            "claude-desktop", "claude-desktop-3p", "local-agent", "local_agent", "remote_desktop"):
        return None
    # The workbench tracks its own stream-json mobile conversations separately.
    args = (PROC / pid / "cmdline").read_bytes().split(b"\0")
    if mobile_runner(args):
        return None
    exe = Path(os.readlink(PROC / pid / "exe").removesuffix(" (deleted)"))
    if not claude_program(exe, args):
        raise ValueError("unrecognized session owner")
    sid = str(uuid.UUID(str(row["sessionId"])))
    key = opaque("claude", registry, sid, pid, row["procStart"])
    status = row.get("status")
    if status == "busy":
        return {"id": key, "state": "running"}
    if status == "waiting":
        reason = row.get("waitingFor")
        if reason in APPROVAL_REASONS:
            entered = row.get("statusUpdatedAt")
            if not isinstance(entered, (int, float)) or not 0 < entered <= (now + 1) * 1000:
                raise ValueError("missing wait start")
            return {"id": opaque(key, entered), "state": "approval",
                    "ageSeconds": max(0, int(now - entered / 1000))}
        if reason not in ("input needed", "dialog open"):
            raise ValueError("unrecognized wait")
    elif status != "idle":
        raise ValueError("unrecognized activity")
    return None


def observe_claude(home, snapshot, now):
    root = home / ".local/share/workbench"
    if not os.path.lexists(root) and (home / ".local/share/cage").is_dir():
        root = home / ".local/share/cage"
    accounts = root / "claude-accounts"
    registries = {(home / ".claude/sessions").resolve()}
    registries.update(path.resolve() for path in accounts.glob("*/config/sessions"))
    registered = set()
    for registry in registries:
        for path in registry.glob("*.json"):
            if not path.stem.isascii() or not path.stem.isdecimal():
                continue
            registered.add(path.stem)
            try:
                task = claude_task(registry, path, now)
                if task:
                    snapshot["tasks"].append(task)
            except (FileNotFoundError, ProcessLookupError):
                continue
            except (OSError, KeyError, IndexError, TypeError, ValueError):
                snapshot["unknown"] = True
    return registered


def reverse_records(stream):
    end = stream.seek(0, os.SEEK_END)
    start = max(0, end - MAX_TAIL)
    rest = b""
    first = True
    while end > start:
        offset = max(start, end - (32 << 10))
        stream.seek(offset)
        lines = (stream.read(end - offset) + rest).split(b"\n")
        if first and lines.pop() != b"":
            raise ValueError("incomplete rollout")
        first = False
        rest = lines[0]
        if offset == 0:
            lines = [b""] + lines
        for line in reversed(lines[1:]):
            # Read only typed events relevant to work. Messages and images
            # never enter the snapshot and are not deserialized.
            if b'"event_msg"' not in line[:100] and b'"response_item"' not in line[:100]:
                continue
            if not any(token in line[:190] for token in (
                    b'"task_started"', b'"task_complete"', b'"turn_started"', b'"turn_complete"',
                    b'"turn_aborted"', b'"function_call"', b'"function_call_output"',
                    b'"custom_tool_call"', b'"custom_tool_call_output"')):
                continue
            if len(line) > MAX_RECORD:
                raise ValueError("record too large")
            obj = json.loads(line)
            if not isinstance(obj, dict) or not isinstance(obj.get("payload"), dict):
                raise ValueError("invalid rollout record")
            yield obj
        end = offset
    if start:
        raise ValueError("turn boundary outside observation window")


def event_time(record):
    return datetime.datetime.fromisoformat(record["timestamp"].replace("Z", "+00:00")).timestamp()


def rollout_status(stream, process_started):
    # Inspect the official writer's live descriptor, never an abandoned history file.
    stream.seek(0)
    raw = stream.readline(MAX_RECORD)
    if not raw.endswith(b"\n"):
        raise ValueError("missing session metadata")
    first = json.loads(raw)
    if not isinstance(first, dict) or first.get("type") != "session_meta" or not isinstance(first.get("payload"), dict):
        raise ValueError("missing session metadata")
    meta = first["payload"]
    source = meta.get("source")
    child = isinstance(source, dict) and "subagent" in source
    if not child and source not in ("cli", "exec"):
        return None, "outside", None
    sid = str(uuid.UUID(str(meta["id"])))
    kind = "child" if child else source
    finished_calls = set()
    unresolved = False
    for row in reverse_records(stream):
        event = row.get("payload", {})
        name = event.get("type")
        if row["type"] == "event_msg":
            if name in ("task_complete", "turn_complete", "turn_aborted"):
                return (sid, kind), "idle", event_time(row)
            if name in ("task_started", "turn_started"):
                started = event_time(row)
                if started + 1 < process_started:
                    return (sid, kind), "unknown", None  # Reopening a crashed run cannot revive its turn.
                return (sid, kind), "unknown" if unresolved else "running", None
        if row["type"] == "response_item" and kind != "exec":
            # Codex omits approval requests from its durable history. Until the
            # live terminal confirms one, a dispatched interactive tool can be
            # waiting for a user or executing. Neither guess can renew a lease.
            call = event.get("call_id")
            if name in ("function_call_output", "custom_tool_call_output") and isinstance(call, str):
                finished_calls.add(call)
            if name in ("function_call", "custom_tool_call") and call not in finished_calls:
                unresolved = True
    return (sid, kind), "idle", None


def session_terminal(proc, fields):
    # A background process inherits this variable too. Require the actual TTY
    # foreground group, then bind the report to the current process generation.
    if int(fields[4]) == 0 or fields[2] != fields[5]:
        return None
    for item in (proc / "environ").read_bytes().split(b"\0"):
        if item.startswith(b"TERM_SESSION_ID="):
            value = item[16:].decode("ascii")
            if TERMINAL_ID.fullmatch(value):
                return value
    return None


def observe_codex_process(proc, now, uptime):
    fields = process_stat(proc)
    if fields is None:
        return [], [], False
    age = max(0, uptime - int(fields[19]) / TICKS)
    process_key = opaque("codex", proc.name, fields[19].decode())
    terminal = session_terminal(proc, fields)
    tasks, terminals, cli_sessions = [], [], []
    unknown = False
    found = False
    cli_args = (proc / "cmdline").read_bytes().split(b"\0")[1:]
    for fd in (proc / "fd").iterdir():
        try:
            target = Path(os.readlink(fd))
            match = ROLLOUT.fullmatch(target.name)
            if not match or "sessions" not in target.parts:
                continue
            fdinfo = (proc / "fdinfo" / fd.name).read_text().splitlines()
            flags = next(int(line.split()[1], 8) for line in fdinfo if line.startswith("flags:"))
            if flags & os.O_ACCMODE == os.O_RDONLY:
                continue  # A CLI can also read archived history in its session picker.
            with os.fdopen(os.open(fd, os.O_RDONLY | os.O_NONBLOCK), "rb") as stream:
                if not stat.S_ISREG(os.fstat(stream.fileno()).st_mode):
                    continue
                session, status, ended = rollout_status(stream, now - age)
            found = True
            if session is None:
                continue
            sid, kind = session
            if match.group(1) != sid:
                raise ValueError("mismatched writer")
            key = opaque(process_key, sid)
            if kind == "cli":
                cli_sessions.append((key, status, ended))
            if status == "running":
                tasks.append({"state": "running", "id": key})
            elif status == "unknown" and kind != "cli":
                unknown = True
        except (FileNotFoundError, ProcessLookupError):
            continue
        except (OSError, ValueError, TypeError, IndexError, KeyError):
            unknown = True
    auxiliary = any(arg in cli_args for arg in (b"app-server", b"mcp-server", b"exec-server"))
    unobserved = not found and not auxiliary
    cli_unknown = unobserved or any(status == "unknown" for _, status, _ in cli_sessions)
    if (terminal and len(cli_sessions) <= 1 and (cli_sessions or unobserved)
            and not auxiliary and not any(arg in cli_args for arg in (b"exec", b"e", b"review"))):
        # No rollout is materialized before the first turn or with --ephemeral.
        key = cli_sessions[0][0] if cli_sessions else process_key
        binding = {"terminalId": terminal, "taskId": key, "processAgeSeconds": age, "unknown": cli_unknown}
        ended = cli_sessions[0][2] if cli_sessions else None
        if ended is not None and ended <= now:
            binding["idleSinceSeconds"] = now - ended
        terminals.append(binding)
    else:
        unknown |= cli_unknown
    current = process_stat(proc)
    if current is None or current[19] != fields[19]:
        return [], [], False
    if current[2:6] != fields[2:6] and terminals:
        terminals = []
        unknown |= cli_unknown
    return tasks, terminals, unknown


def snapshot():
    result = {"bootId": str(uuid.UUID((PROC / "sys/kernel/random/boot_id").read_text().strip())),
              "tasks": [], "terminals": [], "unknown": False}
    now = time.time()
    uptime = float((PROC / "uptime").read_text().split()[0])
    registered = observe_claude(Path.home(), result, now)
    for proc in PROC.iterdir():
        if not proc.name.isdecimal():
            continue
        try:
            if proc.stat().st_uid != os.getuid():
                continue
            exe = Path(os.readlink(proc / "exe").removesuffix(" (deleted)"))
            if proc.name not in registered and claude_program(exe) and process_stat(proc):
                args = (proc / "cmdline").read_bytes().split(b"\0")
                if not mobile_runner(args):
                    result["unknown"] = True
            program = exe.name
            if program != "codex" and not re.fullmatch(r"codex-(?:aarch64|x86_64)-unknown-linux-(?:musl|gnu)", program):
                continue
            tasks, terminals, unknown = observe_codex_process(proc, now, uptime)
            result["tasks"].extend(tasks)
            result["terminals"].extend(terminals)
            result["unknown"] |= unknown
        except (FileNotFoundError, ProcessLookupError):
            continue
        except (OSError, IndexError, ValueError):
            # Linux can deny access to unrelated user processes' executable links.
            if program_is_codex(proc):
                result["unknown"] = True
    result["tasks"] = list({t["id"]: t for t in result["tasks"]}.values())
    return result


def program_is_codex(proc):
    try:
        return (proc / "comm").read_text().strip().startswith("codex")
    except OSError:
        return False


if __name__ == "__main__":
    print(json.dumps(snapshot(), separators=(",", ":")))
