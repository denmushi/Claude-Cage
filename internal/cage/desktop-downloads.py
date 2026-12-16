"""SaveFile destinations and completed Desktop exports (runs as cage, never root)."""
import ctypes as C
from datetime import datetime, timezone
import errno
try:
    import fcntl
except ImportError:
    fcntl = None
from importlib.machinery import SourceFileLoader
import json
import os
from pathlib import Path
import re
import select
import signal
import stat
import struct
import threading
import time
import uuid

LIMIT = 2 * 1024 ** 3
TEMP_SUFFIXES = ('.crdownload', '.part', '.tmp', '.download', '.opdownload')


def valid_name(name):
    try:
        return (isinstance(name, str) and bool(name) and len(name.encode()) <= 255
                and name not in ('.', '..') and not re.search(r'[/\\\x00-\x1f]', name))
    except UnicodeEncodeError:
        return False


def _is_temp_download_name(name):
    lower = name.lower()
    return name.startswith('.') or any(lower.endswith(suffix) for suffix in TEMP_SUFFIXES)


def _stat_fingerprint(info):
    return [info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns]


def _ignore_sigio():
    sigio = getattr(signal, 'SIGIO', None)
    if sigio is None or threading.current_thread() is not threading.main_thread():
        return
    try:
        if signal.getsignal(sigio) == signal.SIG_DFL:
            signal.signal(sigio, signal.SIG_IGN)
    except (OSError, ValueError):
        pass


def _proc_has_open_writer(device, inode):
    """Fallback when kernel leases are unavailable."""
    try:
        entries = os.listdir('/proc')
    except OSError:
        return False
    for pid in entries:
        if not pid.isdigit():
            continue
        fd_dir = f'/proc/{pid}/fd'
        try:
            fds = os.listdir(fd_dir)
        except OSError:
            continue
        for num in fds:
            try:
                st = os.stat(f'{fd_dir}/{num}')
                if st.st_dev != device or st.st_ino != inode:
                    continue
                with open(f'/proc/{pid}/fdinfo/{num}', 'r') as info:
                    for line in info:
                        if line.startswith('flags:'):
                            flags = int(line.split()[1], 8)
                            if (flags & 3) in (os.O_WRONLY, os.O_RDWR):
                                return True
                            break
            except (OSError, ValueError, IndexError):
                continue
    return False


def target_writer_state(path):
    """Return 'missing', 'open', 'closed', or 'invalid' for a download target."""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        return 'missing'
    except OSError:
        # Symlinks (ELOOP) or unreadable entries are handed to save() to fail cleanly.
        return 'invalid'
    try:
        return _writer_state(fd)
    finally:
        os.close(fd)


def _writer_state(fd):
    info = os.fstat(fd)
    if not stat.S_ISREG(info.st_mode):
        return 'invalid'
    sigio = getattr(signal, 'SIGIO', None)
    can_lease = (fcntl is not None and sigio is not None
                 and signal.getsignal(sigio) != signal.SIG_DFL)
    if can_lease:
        setlease = getattr(fcntl, 'F_SETLEASE', 1024)
        try:
            fcntl.fcntl(fd, setlease, fcntl.F_RDLCK)
            try:
                fcntl.fcntl(fd, setlease, fcntl.F_UNLCK)
            except OSError:
                pass
            return 'closed'
        except OSError as error:
            if error.errno == errno.EAGAIN:
                return 'open'
            if error.errno not in (errno.EINVAL, errno.ENOSYS, errno.EOPNOTSUPP, errno.EPERM, errno.EACCES):
                raise
    return 'open' if _proc_has_open_writer(info.st_dev, info.st_ino) else 'closed'


class Downloads:
    def __init__(self, directory, workspace, copier, home_dir=None, watch_user_downloads=False):
        _ignore_sigio()
        self.directory, self.workspace, self.copier = Path(directory), workspace, copier
        self.directory.mkdir(parents=True, exist_ok=True, mode=0o700)
        self.home_dir = Path(home_dir).resolve() if home_dir else Path.home().resolve()
        self.user_downloads_dir = self.home_dir / 'Downloads'
        self.manifest = self.directory / 'state.json'
        self.lock = threading.RLock()
        self.state_changed = threading.Condition(self.lock)
        self.copy_lock = threading.Lock()
        self._watcher_lock_fd = None
        self._watcher_stop = threading.Event()
        self.records = {}
        try:
            if self.manifest.stat().st_size > 1024 * 1024:
                raise ValueError('下载记录过大')
            records = json.loads(self.manifest.read_text())
            for item in records[-100:]:
                if (not re.fullmatch(r'[a-f0-9-]{36}', item['id']) or not valid_name(item['name'])
                        or not valid_name(item['sourceName'])):
                    continue
                if item['state'] in ('downloading', 'saving'):
                    item.update(state='failed', error='下载或保存被中断；已完整写入的文件可重试保存。')
                item['retryable'] = bool(item.get('complete') and self.source(item).is_file()
                                         and item['state'] == 'failed')
                self.records[item['id']] = item
        except (OSError, ValueError, TypeError, KeyError):
            self.records = {}
        if watch_user_downloads:
            self._start_user_downloads_watcher()

    def close(self):
        self._watcher_stop.set()
        if self._watcher_lock_fd is not None:
            try:
                os.close(self._watcher_lock_fd)
            except OSError:
                pass
            self._watcher_lock_fd = None

    def source(self, item):
        if item.get('sourcePath'):
            return Path(item['sourcePath'])
        return self.directory / item['id'] / item['sourceName']

    def persist(self):
        finished = [key for key, item in self.records.items() if item['state'] in ('saved', 'failed', 'canceled')]
        for key in finished[:-50]:
            del self.records[key]
        temporary = self.manifest.with_suffix('.tmp')
        with temporary.open('w') as output:
            os.chmod(temporary, 0o600)
            json.dump(list(self.records.values()), output, ensure_ascii=False)
            output.flush()
            os.fsync(output.fileno())
        temporary.replace(self.manifest)
        self.state_changed.notify_all()

    def snapshot(self):
        with self.lock:
            return [{key: value for key, value in item.items()
                     if key not in ('sourceName', 'complete', 'sourcePath', 'sourceStat')}
                    for item in reversed(list(self.records.values()))]

    def _wait_for_item(self, item, timeout=15.0):
        deadline = time.monotonic() + timeout
        while item['state'] in ('downloading', 'saving'):
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            self.state_changed.wait(remaining)

    def _ensure_workspace_downloads_dir(self):
        parent = os.open(self.workspace, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            try:
                os.mkdir('Downloads', mode=0o755, dir_fd=parent)
            except FileExistsError:
                pass
            destination = os.open('Downloads', os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
            os.close(destination)
        finally:
            os.close(parent)
        return os.path.join(self.workspace, 'Downloads')

    def _open_user_file(self, candidate):
        try:
            rel = candidate.relative_to(self.home_dir)
        except ValueError:
            return None
        if (not rel.parts or any(part.startswith('.') for part in rel.parts)
                or not valid_name(candidate.name) or _is_temp_download_name(candidate.name)):
            return None
        # Keep each parent pinned while opening its child. A directory rename
        # during publication or retry cannot redirect this read through a link.
        flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
        parent = os.open(self.home_dir, flags)
        try:
            home_dev = os.fstat(parent).st_dev
            for part in rel.parts[:-1]:
                child = os.open(part, flags, dir_fd=parent)
                os.close(parent)
                parent = child
            fd = os.open(rel.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
        finally:
            os.close(parent)
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_dev != home_dev or info.st_size > LIMIT:
            os.close(fd)
            return None
        return fd

    def _match_user_record_locked(self, path, fingerprint):
        for item in reversed(list(self.records.values())):
            if item.get('sourcePath') != path:
                continue
            if item.get('sourceStat') != fingerprint:
                continue
            if item['state'] in ('downloading', 'saving', 'saved'):
                return item
        return None

    def _publish_user_file(self, candidate, auto_prompt=True):
        path = str(candidate)
        try:
            fd = self._open_user_file(candidate)
        except OSError:
            return None
        if fd is None:
            return None
        try:
            if _writer_state(fd) != 'closed':
                raise ValueError('文件尚未保存完成，请稍后重试')
            info = os.fstat(fd)
            fingerprint = _stat_fingerprint(info)
            with self.lock:
                existing = self._match_user_record_locked(path, fingerprint)
                if existing is not None:
                    self._wait_for_item(existing)
                    if existing['state'] == 'saved':
                        return existing
                    if existing['state'] in ('downloading', 'saving'):
                        raise ValueError('文件尚未保存完成，请稍后重试')
                if sum(item['state'] in ('downloading', 'saving') for item in self.records.values()) >= 50:
                    raise ValueError('同时下载的文件过多，请等待下载完成')
                key = str(uuid.uuid4())
                item = dict(
                    id=key,
                    name=candidate.name,
                    sourceName=candidate.name,
                    sourcePath=path,
                    sourceStat=fingerprint,
                    state='saving',
                    target='desktop',
                    startedAt=datetime.now(timezone.utc).isoformat(),
                    complete=True,
                    retryable=False,
                )
                if not auto_prompt:
                    item['autoPrompt'] = False
                self.records[key] = item
                self.persist()
            try:
                with self.copy_lock:
                    result = self.copier(fd, info.st_size, self.workspace, candidate.name)
                with self.lock:
                    item.update(
                        state='saved',
                        path=result['path'],
                        name=result['name'],
                        receivedBytes=result['bytes'],
                        totalBytes=result['bytes'],
                        retryable=False,
                    )
                    item.pop('error', None)
                    self.persist()
                return item
            except Exception as error:
                self.failed(item, error)
                raise ValueError(str(error)) from error
        finally:
            os.close(fd)

    def _start_user_downloads_watcher(self):
        if fcntl is None:
            return
        try:
            lock_dir = self.home_dir / '.local/share/workbench/desktop-downloads'
            lock_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
            lock_path = lock_dir / '.downloads-watch.lock'
            lock_fd = os.open(lock_path, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
            try:
                fcntl.flock(lock_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except OSError:
                os.close(lock_fd)
                return
            self._watcher_lock_fd = lock_fd
            if self.user_downloads_dir.is_symlink():
                return
            self.user_downloads_dir.mkdir(parents=True, exist_ok=True, mode=0o755)
            libc = C.CDLL(None, use_errno=True)
            inotify_fd = libc.inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
            if inotify_fd < 0:
                return
            watch = libc.inotify_add_watch(inotify_fd, os.fsencode(self.user_downloads_dir), 0x2 | 0x8 | 0x40 | 0x80 | 0x200)
            if watch < 0:
                os.close(inotify_fd)
                return
            threading.Thread(target=self._watch_user_downloads, args=(inotify_fd,), daemon=True).start()
        except OSError:
            return

    def _watch_user_downloads(self, fd):
        wrote = set()
        moved = set()
        try:
            while not self._watcher_stop.is_set():
                if not select.select([fd], [], [], 1.0)[0]:
                    continue
                try:
                    data = os.read(fd, 65536)
                except BlockingIOError:
                    continue
                offset = 0
                while offset + 16 <= len(data):
                    _, mask, _, length = struct.unpack_from('iIII', data, offset)
                    name = os.fsdecode(data[offset + 16:offset + 16 + length].split(b'\0')[0])
                    offset += 16 + length
                    if mask & 0x4000:
                        wrote.clear()
                        moved.clear()
                        continue
                    if not name or not valid_name(name) or _is_temp_download_name(name):
                        continue
                    if mask & (0x40 | 0x200):
                        wrote.discard(name)
                        moved.discard(name)
                        continue
                    if mask & 0x2:
                        wrote.add(name)
                    if mask & 0x80:
                        moved.add(name)
                    if (mask & 0x80) or ((mask & 0x8) and (name in wrote or name in moved)):
                        target = self.user_downloads_dir / name
                        state = target_writer_state(target)
                        if state in ('open', 'missing'):
                            continue
                        wrote.discard(name)
                        moved.discard(name)
                        if state != 'closed':
                            continue
                        threading.Thread(
                            target=self._publish_user_file_quietly,
                            args=(target,),
                            daemon=True,
                        ).start()
        except OSError:
            pass
        finally:
            os.close(fd)

    def _publish_user_file_quietly(self, target):
        try:
            self._publish_user_file(target, auto_prompt=True)
        except Exception:
            pass

    def resolve_open(self, path):
        """Resolve a guest path to a host-visible download record or pass through."""
        with self.lock:
            for item in reversed(list(self.records.values())):
                if item.get('sourcePath'):
                    continue
                source = self.source(item)
                if path in (str(source), str(source.parent)):
                    self._wait_for_item(item)
                    if item['state'] != 'saved':
                        raise ValueError('文件尚未保存完成，请稍后重试')
                    is_dir = path == str(source.parent)
                    return {
                        'path': str(Path(item['path']).parent) if is_dir else item['path'],
                        'download_id': item['id'],
                        'directory': is_dir,
                    }
        try:
            info = os.lstat(path)
        except OSError:
            return {'path': path}
        if stat.S_ISLNK(info.st_mode):
            return {'path': path}
        candidate = Path(path).resolve()
        if stat.S_ISDIR(info.st_mode):
            try:
                home_dev = os.stat(self.home_dir).st_dev
            except OSError:
                return {'path': path}
            if candidate == self.user_downloads_dir and info.st_dev == home_dev:
                with self.lock:
                    for item in reversed(list(self.records.values())):
                        source_path = item.get('sourcePath')
                        if not source_path or item['state'] != 'saved':
                            continue
                        try:
                            Path(source_path).relative_to(self.user_downloads_dir)
                        except ValueError:
                            continue
                        return {
                            'path': str(Path(item['path']).parent),
                            'download_id': item['id'],
                            'directory': True,
                        }
                try:
                    return {'path': self._ensure_workspace_downloads_dir(), 'directory': True}
                except OSError:
                    return {'path': path}
            return {'path': path}
        if stat.S_ISREG(info.st_mode):
            published = self._publish_user_file(candidate, auto_prompt=False)
            if published is not None and published['state'] == 'saved':
                return {
                    'path': published['path'],
                    'download_id': published['id'],
                    'directory': False,
                }
        return {'path': path}

    def host_visible_path(self, path):
        """Translate retained SaveFile staging locations to the published file."""
        return self.resolve_open(path)['path']

    def begin(self, name):
        if not valid_name(name):
            raise ValueError('下载文件名无效')
        with self.lock:
            if sum(item['state'] in ('downloading', 'saving') for item in self.records.values()) >= 50:
                raise ValueError('同时下载的文件过多，请等待下载完成')
            key = str(uuid.uuid4())
            folder = self.directory / key
            folder.mkdir(mode=0o700)
            # Watch before handing the URI to Chromium, including very small exports.
            libc = C.CDLL(None, use_errno=True)
            fd = libc.inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
            if fd < 0:
                raise OSError(C.get_errno(), '无法监听下载完成')
            watch = libc.inotify_add_watch(fd, os.fsencode(folder), 0x2 | 0x8 | 0x80 | 0x200)
            if watch < 0:
                os.close(fd)
                raise OSError(C.get_errno(), '无法监听下载目录')
            item = dict(id=key, name=name, sourceName=name, state='downloading', target='desktop',
                        startedAt=datetime.now(timezone.utc).isoformat(), complete=False, retryable=False)
            self.records[key] = item
            try:
                self.persist()
            except Exception:
                del self.records[key]
                os.close(fd)
                raise
            threading.Thread(target=self.watch, args=(item, fd), daemon=True).start()
            return str(self.source(item))

    def watch(self, item, fd):
        wrote_target = False
        moved_target = False
        try:
            while True:
                if not select.select([fd], [], [], 1800)[0]:
                    raise ValueError('长时间未收到完整文件，请从原应用重新下载')
                data = os.read(fd, 65536)
                offset = 0
                while offset + 16 <= len(data):
                    _, mask, _, length = struct.unpack_from('iIII', data, offset)
                    name = os.fsdecode(data[offset + 16:offset + 16 + length].split(b'\0')[0])
                    offset += 16 + length
                    if mask & 0x4000:  # IN_Q_OVERFLOW: never infer completion from size stability.
                        raise ValueError('下载完成通知丢失，请重新下载')
                    if mask & 0x200 and (name == item['sourceName'] + '.crdownload'
                                         or (name == item['sourceName'] and (wrote_target or moved_target))):
                        with self.lock:
                            item.update(state='canceled', retryable=False)
                            self.persist()
                        return
                    if name != item['sourceName']:
                        continue
                    if mask & 0x2:
                        wrote_target = True
                    if mask & 0x80:
                        moved_target = True
                    # Chromium may reserve the final name with an empty file
                    # before writing .crdownload, or rename an active download
                    # into place while still holding the file descriptor open
                    # for writing. Publish only after all writers have closed.
                    if (mask & 0x80) or ((mask & 0x8) and (wrote_target or moved_target)):
                        state = target_writer_state(self.source(item))
                        if state in ('open', 'missing'):
                            continue
                        with self.lock:
                            item.update(complete=True, state='saving')
                            self.persist()
                        self.save(item)
                        return
        except Exception as error:
            self.failed(item, error)
        finally:
            os.close(fd)

    def failed(self, item, error):
        with self.lock:
            item.update(state='failed', error=str(error)[:300],
                        retryable=bool(item['complete'] and self.source(item).is_file()))
            try:
                self.persist()
            except OSError:
                item['error'] = '无法保存下载记录，请检查客机可用空间'
                self.state_changed.notify_all()

    def save(self, item):
        try:
            with self.copy_lock:
                if item.get('sourcePath'):
                    source = self._open_user_file(self.source(item))
                    if source is None:
                        raise ValueError('下载源文件无效')
                else:
                    source = os.open(self.source(item), os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
                try:
                    info = os.fstat(source)
                    if not stat.S_ISREG(info.st_mode):
                        raise ValueError('下载源文件无效')
                    if item.get('sourcePath') and (_stat_fingerprint(info) != item['sourceStat']
                                                   or _writer_state(source) != 'closed'):
                        raise ValueError('下载源文件已变化，请从原应用重新保存')
                    result = self.copier(source, info.st_size, self.workspace, item['sourceName'])
                finally:
                    os.close(source)
            with self.lock:
                item.update(state='saved', path=result['path'], name=result['name'],
                            receivedBytes=result['bytes'], totalBytes=result['bytes'], retryable=False)
                item.pop('error', None)
                self.persist()
            # Retain the private source: applications may reuse a SaveFile URI.
        except Exception as error:
            self.failed(item, error)

    def retry(self, key):
        with self.lock:
            item = self.records.get(key)
            if not item or item['state'] != 'failed' or not item['retryable']:
                raise ValueError('完整下载源文件不可用，请重新下载')
            item.update(state='saving', retryable=False)
            self.persist()
            threading.Thread(target=self.save, args=(item,), daemon=True).start()
        return {'ok': True}


def downloads_directory(runtime=None):
    base = Path.home() / '.local/share/workbench/desktop-downloads'
    if runtime:
        name = Path(runtime).name
        if re.fullmatch(r'desktop-[a-f0-9]{24}', name):
            return base / name
    return base


def create_downloads(runtime=None):
    helper = SourceFileLoader('cage_download_copy', '/usr/local/libexec/save-download').load_module()
    with open('/etc/workbench/desktop-downloads.json') as config:
        workspace = json.load(config)['workspace']
    return Downloads(downloads_directory(runtime), workspace, helper.copy_to_workspace, watch_user_downloads=True)
