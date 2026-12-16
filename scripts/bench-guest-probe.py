#!/usr/bin/env python3
"""What the environment costs while it is observed, as JSON.

    bench-guest-probe.py [--seconds N]
    cage run python3 - --seconds N < scripts/bench-guest-probe.py   (from the host)

Runs inside the Debian environment and only reads /proc and socket counters:
memory, the CPU each kind of process used during the window, and for every
display server its size, its CPU and what it sent to viewers. Nothing is
started, stopped or drawn; what the numbers mean depends on what the
workbench was doing meanwhile (left alone, scrolling a page, ...), which the
caller records. Standard library only.
"""
import argparse
import json
import os
import re
import subprocess
import time

TICKS = os.sysconf("SC_CLK_TCK")
PAGE = os.sysconf("SC_PAGE_SIZE")

# First match wins; the rest of the environment is "other".
KINDS = (
    ("display server", re.compile(r"(^|/)X(0)?tigervnc( |$)")),
    ("browser", re.compile(r"(^|/)chrom(e|ium)\b")),
    ("claude desktop", re.compile(r"claude-desktop")),
    ("editor", re.compile(r"code-server")),
    ("claude code", re.compile(r"(^|/)claude( |$)")),
)


def classify(command):
    for kind, pattern in KINDS:
        if pattern.search(command):
            return kind
    return "other"


def parse_stat(text):
    """CPU ticks (user + system) of a /proc/PID/stat line; comm may hold spaces."""
    fields = text[text.rindex(")") + 2:].split()
    return int(fields[11]) + int(fields[12])


def parse_display(command):
    """The display, size and viewer endpoint of an Xtigervnc command line."""
    args = command.split()
    option = lambda name: args[args.index(name) + 1] if name in args[:-1] else None
    display = next((arg for arg in args[1:] if re.fullmatch(r":\d+", arg)), None)
    port = option("-rfbport")
    return {
        "display": display,
        "geometry": option("-geometry"),
        "tcp_port": int(port) if port and port.isdigit() and int(port) > 0 else None,
    }


def parse_sent(text):
    """Connections and bytes sent, from `ss -tinH` for one listening port."""
    sent = [int(value) for value in re.findall(r"\bbytes_sent:(\d+)", text)]
    return len(sent), sum(sent)


def processes():
    found = {}
    for entry in os.listdir("/proc"):
        if not entry.isdigit():
            continue
        try:
            with open(f"/proc/{entry}/cmdline", "rb") as file:
                command = file.read().replace(b"\0", b" ").decode(errors="replace").strip()
            if not command:
                continue  # kernel thread
            with open(f"/proc/{entry}/stat") as file:
                ticks = parse_stat(file.read())
            with open(f"/proc/{entry}/statm") as file:
                resident = int(file.read().split()[1]) * PAGE
        except (FileNotFoundError, ProcessLookupError, PermissionError):
            continue
        found[int(entry)] = {"command": command, "ticks": ticks, "resident": resident}
    return found


def busy_ticks():
    with open("/proc/stat") as file:
        values = [int(value) for value in file.readline().split()[1:]]
    return sum(values) - values[3] - values[4]  # all but idle and iowait


def memory():
    values = {}
    with open("/proc/meminfo") as file:
        for line in file:
            name, value = line.split(":")
            values[name] = int(value.split()[0]) * 1024
    return {
        "total_bytes": values["MemTotal"],
        "available_bytes": values["MemAvailable"],
        "swap_used_bytes": values["SwapTotal"] - values["SwapFree"],
    }


def sent(port):
    try:
        result = subprocess.run(["ss", "-tinH", f"sport = :{port}"], capture_output=True, text=True, timeout=5)
    except (OSError, subprocess.TimeoutExpired):
        return None
    return parse_sent(result.stdout) if result.returncode == 0 else None


def summarize(before, after, seconds):
    """Per-kind totals and per-display CPU from two process snapshots."""
    cores = lambda pid: max(0, after[pid]["ticks"] - before.get(pid, {"ticks": 0})["ticks"]) / TICKS / seconds
    kinds = {}
    displays = []
    for pid, process in after.items():
        kind = classify(process["command"])
        total = kinds.setdefault(kind, {"kind": kind, "processes": 0, "resident_bytes": 0, "cpu_cores": 0.0})
        total["processes"] += 1
        total["resident_bytes"] += process["resident"]
        total["cpu_cores"] += cores(pid)
        if kind == "display server" and "Xtigervnc" in process["command"].split()[0]:
            displays.append({**parse_display(process["command"]), "cpu_cores": round(cores(pid), 3)})
    for total in kinds.values():
        total["cpu_cores"] = round(total["cpu_cores"], 3)
    return sorted(kinds.values(), key=lambda total: -total["resident_bytes"]), sorted(displays, key=lambda d: d["display"] or "")


def observe(seconds):
    before, busy, started = processes(), busy_ticks(), time.monotonic()
    ports = {parse_display(p["command"])["tcp_port"] for p in before.values() if classify(p["command"]) == "display server"} - {None}
    sent_before = {port: sent(port) for port in ports}
    time.sleep(seconds)
    elapsed = time.monotonic() - started
    after = processes()
    kinds, displays = summarize(before, after, elapsed)
    for display in displays:
        port = display.pop("tcp_port")
        first, last = sent_before.get(port), sent(port) if port else None
        # Unix-socket displays have no per-connection counters to read.
        display["viewers"] = last[0] if last else None
        display["sent_bytes_per_second"] = round(max(0, last[1] - first[1]) / elapsed) if first and last else None
    return {
        "seconds": round(elapsed, 1),
        "cpus": os.cpu_count(),
        "busy_cores": round((busy_ticks() - busy) / TICKS / elapsed, 3),
        "memory": memory(),
        # Resident sizes count pages shared between processes once per process.
        "kinds": kinds,
        "displays": displays,
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--seconds", type=float, default=30)
    arguments = parser.parse_args()
    print(json.dumps(observe(max(1.0, arguments.seconds)), indent=2))
