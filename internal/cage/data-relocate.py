"""Give the user's data directory of earlier versions its current name.

It runs once per update from the session that applies the components, as the
work account, before any current program is installed. It is never written
into the environment. Renaming the original directory keeps its files and
open handles intact. Recovery can also publish additions across file systems.

The former name stays as a relative link to the current one, so programs that
were started before the update, or an earlier version restored after a failed
update, find the same files. Nothing is ever deleted here.

States after an interruption at any point, and what the next run does:
- nothing changed yet: start again;
- data previously at the current name set aside: kept as it is, start again;
- directory renamed but the link not yet in place: the marker inside the
  directory says so, and the link is added. If an old process recreated the
  former directory, its additions are recovered into the moved data;
- link in place: nothing to do.
"""

import errno
import fcntl
import os
import re
import shutil
import stat
import sys
import tempfile
from pathlib import Path

CURRENT_NAME = "workbench"
FORMER_NAME = "cage"
# Written inside the directory before it is renamed. It records that the
# directory came from the former name, so an interrupted run can finish.
MARKER = ".relocated"


class RelocationError(Exception):
    pass


def identity(path):
    info = os.lstat(path)
    return info.st_dev, info.st_ino


def directories(root):
    """The directories that hold accounts, sign-ins and conversations.

    A rename keeps every one of them. Files are not compared: a running
    program may replace one (Claude saves its settings and credentials by
    writing a new file in their place) while the move happens.
    """
    found = {}
    for name in sorted(os.listdir(root)):
        path = os.path.join(root, name)
        if os.path.isdir(path) and not os.path.islink(path):
            found[name] = identity(path)
    accounts = os.path.join(root, "claude-accounts")
    if os.path.isdir(accounts) and not os.path.islink(accounts):
        for account in sorted(os.listdir(accounts)):
            for relative in ("", "config", os.path.join("config", "projects")):
                path = os.path.join(accounts, account, relative)
                if os.path.isdir(path) and not os.path.islink(path):
                    found[os.path.join("claude-accounts", account, relative)] = identity(path)
    return found


def fsync_directory(path):
    descriptor = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(descriptor)
    finally:
        os.close(descriptor)


def write_marker(directory):
    path = os.path.join(directory, MARKER)
    if os.path.lexists(path):
        read_marker(directory)
        return
    with open(path, "x") as stream:
        os.fsync(stream.fileno())
    fsync_directory(directory)


def read_marker(directory):
    path = os.path.join(directory, MARKER)
    if not stat.S_ISREG(os.lstat(path).st_mode):
        raise RelocationError("The relocation marker is not a regular file.")
    with open(path, encoding="ascii", errors="replace") as stream:
        recovery = stream.read(128)
    if recovery and not re.fullmatch(r"workbench\.recovered-[a-zA-Z0-9_-]{1,64}", recovery):
        raise RelocationError("The relocation marker is invalid.")
    return recovery


def record_recovery(current, name):
    with tempfile.TemporaryDirectory(prefix=".relocation-", dir=current) as staging:
        marker = os.path.join(staging, MARKER)
        with open(marker, "w", encoding="ascii") as stream:
            stream.write(name)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(marker, os.path.join(current, MARKER))
    fsync_directory(current)


def compatibility_link(former):
    return os.path.islink(former) and os.readlink(former) == CURRENT_NAME


def link_former(share):
    """Put the relative link at the former name; replace nothing."""
    former = os.path.join(share, FORMER_NAME)
    os.symlink(CURRENT_NAME, former)
    fsync_directory(share)


def copy_recovered_file(source, target):
    with tempfile.TemporaryDirectory(prefix=".recover-copy-", dir=os.path.dirname(target)) as staging:
        staged = os.path.join(staging, "entry")
        flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
        with os.fdopen(os.open(source, flags), "rb") as original, open(staged, "x+b") as copied:
            initial = os.fstat(original.fileno())
            if not stat.S_ISREG(initial.st_mode):
                raise RelocationError("The recovered file changed type during recovery.")

            shutil.copyfileobj(original, copied)
            copied.flush()
            original.seek(0)
            copied.seek(0)
            blocks = iter(lambda: original.read(1 << 20), b"")
            if any(copied.read(len(block)) != block for block in blocks) or copied.read(1):
                raise RelocationError("The recovered file copy did not verify.")

            copied_fd = copied.fileno()
            destination = os.fstat(copied_fd)
            if (destination.st_uid, destination.st_gid) != (initial.st_uid, initial.st_gid):
                os.fchown(copied_fd, initial.st_uid, initial.st_gid)
            os.fchmod(copied_fd, stat.S_IMODE(initial.st_mode))
            os.utime(copied_fd, ns=(initial.st_atime_ns, initial.st_mtime_ns))
            os.fsync(copied_fd)

            final = os.fstat(original.fileno())
            if (initial.st_size, initial.st_mtime_ns, initial.st_ctime_ns) != (
                final.st_size, final.st_mtime_ns, final.st_ctime_ns
            ) or not os.path.samestat(final, os.lstat(source)):
                raise RelocationError("The recovered file changed during recovery.")

            # Both names are on the destination volume. Linking publishes
            # the verified copy atomically and preserves an existing entry.
            os.link(staged, target)


def publish_recovered(source, target):
    try:
        os.link(source, target, follow_symlinks=False)
        return
    except OSError as error:
        if error.errno != errno.EXDEV:
            raise
    if os.path.lexists(target):
        return
    mode = os.lstat(source).st_mode
    if stat.S_ISREG(mode) and not source.endswith(".jsonl"):
        copy_recovered_file(source, target)
    elif stat.S_ISLNK(mode):
        os.symlink(os.readlink(source), target)
    else:
        # An older terminal may still be appending to a transcript. Keep the
        # normal path on the same inode as that writer and as live sockets.
        os.symlink(os.path.realpath(source), target)


def merge_recovered(source, current):
    """Publish additional entries without overwriting data at the current name."""
    with os.scandir(source) as entries:
        for entry in entries:
            target = os.path.join(current, entry.name)
            if entry.is_dir(follow_symlinks=False):
                try:
                    os.mkdir(target, stat.S_IMODE(entry.stat(follow_symlinks=False).st_mode))
                except FileExistsError:
                    pass
                if not os.path.islink(target) and os.path.isdir(target):
                    merge_recovered(entry.path, target)
            else:
                try:
                    publish_recovered(entry.path, target)
                except FileExistsError:
                    pass
    fsync_directory(current)


def finish_relocation(share, former, current):
    kept = []
    recovery = read_marker(current)
    while True:
        linked = compatibility_link(former)
        if not linked and not os.path.lexists(former):
            try:
                link_former(share)
            except FileExistsError:
                continue  # An older process recreated the directory again.
            linked = True
        if recovery:
            folder = os.path.join(share, recovery)
            source = os.path.join(folder, FORMER_NAME)
            if not os.path.isdir(folder) or os.path.islink(folder):
                raise RelocationError("The relocation recovery folder is missing or invalid.")
            if os.path.lexists(source):
                if not os.path.isdir(source) or os.path.islink(source):
                    raise RelocationError("The recovered data directory is invalid.")
                merge_recovered(source, current)
                kept.append(source)
            elif not linked:
                if not os.path.isdir(former) or os.path.islink(former):
                    raise RelocationError("The former data path was recreated and is not a directory.")
                os.rename(former, source)
                fsync_directory(folder)
                fsync_directory(share)
                continue
            record_recovery(current, "")
            recovery = ""
        if linked:
            return kept
        if not os.path.isdir(former) or os.path.islink(former):
            raise RelocationError("The former data path was recreated and is not a directory.")
        folder = tempfile.mkdtemp(prefix=CURRENT_NAME + ".recovered-", dir=share)
        fsync_directory(share)
        recovery = os.path.basename(folder)
        record_recovery(current, recovery)


def rewrite_absolute_links(current, former_path, current_path):
    """Links inside the data that name the former absolute path follow it."""
    prefix = former_path + os.sep
    for directory, subdirectories, files in os.walk(current):
        for name in subdirectories + files:
            path = os.path.join(directory, name)
            if not os.path.islink(path):
                continue
            target = os.readlink(path)
            if target == former_path or target.startswith(prefix):
                with tempfile.TemporaryDirectory(prefix=".relink-", dir=directory) as staging:
                    staged = os.path.join(staging, "link")
                    os.symlink(current_path + target[len(former_path):], staged)
                    os.replace(staged, path)


def set_aside(share, current, stamp):
    """Data found at the current name before the move is kept, not merged."""
    base = os.path.join(share, CURRENT_NAME + ".before-relocation-" + stamp)
    aside = base
    suffix = 1
    while os.path.lexists(aside):
        aside = f"{base}-{suffix}"
        suffix += 1
    os.rename(current, aside)
    fsync_directory(share)
    return aside


def relocate(home, stamp):
    share = os.path.join(home, ".local", "share")
    try:
        descriptor = os.open(share, os.O_RDONLY | os.O_DIRECTORY)
    except FileNotFoundError:
        return "nothing"
    try:
        fcntl.flock(descriptor, fcntl.LOCK_EX)
        return relocate_locked(share, stamp)
    finally:
        os.close(descriptor)


def relocate_locked(share, stamp):
    former = os.path.join(share, FORMER_NAME)
    current = os.path.join(share, CURRENT_NAME)
    former_path = os.path.abspath(former)
    current_path = os.path.abspath(current)

    if not compatibility_link(former) and os.path.islink(current) and os.path.realpath(current) == os.path.realpath(former):
        # The data could not be moved earlier; the current name refers to it.
        return "referenced"
    if os.path.isdir(current) and os.path.lexists(os.path.join(current, MARKER)):
        kept = finish_relocation(share, former, current)
        rewrite_absolute_links(current, former_path, current_path)
        return "recovered, later data kept at " + ", ".join(kept) if kept else "linked"
    if compatibility_link(former):
        return "linked"
    if not os.path.isdir(former):
        return "nothing"

    write_marker(former)
    before_root = identity(former)
    before = directories(former)
    aside = None
    if os.path.lexists(current):
        aside = set_aside(share, current, stamp)
    try:
        os.rename(former, current)
    except OSError:
        # Another file system or a mount point: the data stays where it is and
        # the current name refers to it.
        if aside is None:
            os.symlink(former_path, current)
            fsync_directory(share)
            return "referenced"
        os.rename(aside, current)
        fsync_directory(share)
        raise RelocationError("The data directory could not be renamed; nothing was changed.")
    fsync_directory(share)
    after = directories(current) if os.path.isdir(current) else {}
    if identity(current) != before_root or any(after.get(name) != value for name, value in before.items()):
        rollback(share, aside)
        raise RelocationError("The renamed data directory did not match; the previous names were restored.")
    kept = finish_relocation(share, former, current)
    rewrite_absolute_links(current, former_path, current_path)
    if kept:
        return "recovered, later data kept at " + ", ".join(kept)
    return "moved" if aside is None else "moved, earlier data kept at " + aside


def rollback(share, aside=None):
    """Restore the former name, and what was at the current name, if any."""
    former = os.path.join(share, FORMER_NAME)
    current = os.path.join(share, CURRENT_NAME)
    if os.path.islink(former) and os.readlink(former) == CURRENT_NAME:
        os.unlink(former)
    if not os.path.lexists(former) and os.path.isdir(current) and not os.path.islink(current):
        os.rename(current, former)
        rewrite_absolute_links(former, os.path.abspath(current), os.path.abspath(former))
    if aside and os.path.lexists(aside) and not os.path.lexists(current):
        os.rename(aside, current)
    fsync_directory(share)


def main():
    home = sys.argv[1] if len(sys.argv) > 1 else str(Path.home())
    stamp = sys.argv[2] if len(sys.argv) > 2 else str(os.getpid())
    try:
        result = relocate(home, stamp)
    except (OSError, RelocationError) as error:
        sys.exit("Data directory: " + str(error))
    if result.startswith(("moved", "recovered")):
        print("Data directory: " + result)


if __name__ == "__main__":
    main()
