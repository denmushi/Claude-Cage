"""Update the system hostname and keep backups until committed."""

import base64
import fcntl
import json
import os
import re
import socket
import subprocess
import sys
import tempfile
from pathlib import Path


HOSTNAME = Path("/etc/hostname")
HOSTS = Path("/etc/hosts")
BACKUP = Path("/var/lib/misc/hostname-change.json")
LOCK = Path("/run/lock/hostname-change.lock")


def replace_file(path, content):
    path = path.resolve()
    try:
        metadata = path.stat()
    except FileNotFoundError:
        metadata = None
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as output:
        temporary = Path(output.name)
        try:
            if metadata:
                os.fchown(output.fileno(), metadata.st_uid, metadata.st_gid)
                os.fchmod(output.fileno(), metadata.st_mode & 0o777)
            output.write(content)
            output.flush()
            os.fsync(output.fileno())
            temporary.replace(path)
        finally:
            temporary.unlink(missing_ok=True)


def rename_hosts(contents, old, new):
    found = False
    result = []
    for line in contents.splitlines(keepends=True):
        entry, separator, comment = line.partition(b"#")
        fields = entry.lower().split()
        if fields and fields[0] in (b"127.0.1.1", b"127.0.0.1", b"::1"):
            if old.lower() in fields[1:]:
                entry = re.sub(rb"(?<!\S)" + re.escape(old) + rb"(?!\S)", new, entry, flags=re.IGNORECASE)
                found = True
            found |= new.lower() in fields[1:]
        result.append(entry + separator + comment)
    renamed = b"".join(result)
    if not found:
        if renamed and not renamed.endswith(b"\n"):
            renamed += b"\n"
        renamed += b"127.0.1.1\t" + new + b"\n"
    return renamed


def saved_files(old, new):
    if not BACKUP.exists():
        return None
    data = json.loads(BACKUP.read_bytes())
    if (data["old"], data["new"]) != (old, new):
        raise ValueError("another hostname change has a pending backup")
    return base64.b64decode(data["hostname"]), base64.b64decode(data["hosts"])


def change(old, new):
    if socket.gethostname() != old:
        raise ValueError("the system hostname changed")
    if saved_files(old, new) is not None:
        raise ValueError("a hostname backup already exists")
    hostname, hosts = HOSTNAME.read_bytes(), HOSTS.read_bytes()
    BACKUP.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    replace_file(BACKUP, json.dumps({
        "old": old, "new": new,
        "hostname": base64.b64encode(hostname).decode("ascii"),
        "hosts": base64.b64encode(hosts).decode("ascii"),
    }).encode("ascii"))
    replace_file(HOSTS, rename_hosts(hosts, old.encode(), new.encode()))
    replace_file(HOSTNAME, new.encode() + b"\n")
    subprocess.run(["hostname", "--", new], check=True)


def restore(old, new):
    files = saved_files(old, new)
    if files is None:
        if socket.gethostname() != old:
            raise ValueError("the previous system hostname is unavailable")
        return
    hostname, hosts = files
    replace_file(HOSTS, hosts)
    replace_file(HOSTNAME, hostname)
    subprocess.run(["hostname", "--", old], check=True)


if __name__ == "__main__":
    action, old, new = sys.argv[1:]
    with LOCK.open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if action == "change":
            change(old, new)
        elif action == "restore":
            restore(old, new)
        elif action == "commit":
            if saved_files(old, new) is not None:
                BACKUP.unlink()
        else:
            raise ValueError("unknown hostname operation")
