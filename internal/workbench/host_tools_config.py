# Adds one MCP server to every Claude client of this user: Claude Code reads
# it over HTTP, the desktop app starts a small relay program instead.
# ENTRY and RELAY (JSON strings) are defined by the lines placed before this
# script; the server's name is the first argument and "add" or "remove" the
# second.
import json
import os
import sys
import tempfile
from pathlib import Path


def data_root(home):
    # Environments whose components predate the current names keep the data
    # under the former one until their next update moves it.
    current = home / ".local/share/workbench"
    former = home / ".local/share/cage"
    return former if not os.path.lexists(current) and former.is_dir() else current


def profile_files(home):
    files = [home / ".claude.json"]
    accounts = data_root(home) / "claude-accounts"
    files += [d / ".claude.json" for d in sorted(accounts.glob("*/config")) if d.is_dir()]
    desktops = home / ".local/share/desktop-profiles"
    files += [d / ".claude.json" for d in sorted(desktops.glob("*/code")) if d.is_dir()]
    return files


def desktop_config_dirs(home):
    dirs = []
    default = home / ".config/Claude"
    if default.is_dir():
        dirs.append(default)
    desktops = home / ".local/share/desktop-profiles"
    dirs += [d for d in sorted(desktops.glob("*/data")) if d.is_dir()]
    return dirs


MISSING = object()


def write_private(path, text, mode=0o600, *, original=None):
    """Replaces path in one step; returns whether its content changed."""
    try:
        current = path.read_bytes()
    except FileNotFoundError:
        current = MISSING
    if original is not None and current != original:
        raise OSError("client settings changed during synchronization")
    if current == text.encode("utf-8"):
        return False
    path.parent.mkdir(parents=True, exist_ok=True)
    handle, temporary = tempfile.mkstemp(dir=path.parent, prefix="." + path.name + ".")
    try:
        with os.fdopen(handle, "w", encoding="utf-8") as output:
            output.write(text)
        os.chmod(temporary, mode)
        if original is MISSING:
            # Install only if the client has not created its own settings meanwhile.
            os.link(temporary, path)
            os.unlink(temporary)
        else:
            if original is not None and path.read_bytes() != original:
                raise OSError("client settings changed during synchronization")
            os.replace(temporary, path)
    except BaseException:
        os.unlink(temporary)
        raise
    return True


def add_server(path, name, entry, ours):
    """Adds the entry to a client's configuration; returns whether it wrote.

    ours tells whether an existing entry of this name is one written here, as
    opposed to the user's own server, which is kept.
    """
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        data = {}
    except ValueError:
        # The client may be part-way through rewriting it; the next start retries.
        return False
    if not isinstance(data, dict):
        return False
    servers = data.get("mcpServers")
    if not isinstance(servers, dict):
        servers = {}
    current = servers.get(name)
    if current == entry or (current is not None and not ours(current)):
        return False
    servers[name] = entry
    data["mcpServers"] = servers
    mode = path.stat().st_mode & 0o777 if path.exists() else 0o600
    return write_private(path, json.dumps(data, indent=2), mode)


def remove_server(path, name, ours):
    """Removes the entry written here from a client's configuration."""
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (FileNotFoundError, ValueError):
        return False
    servers = data.get("mcpServers") if isinstance(data, dict) else None
    if not isinstance(servers, dict) or name not in servers or not ours(servers[name]):
        return False
    del servers[name]
    if not servers:
        del data["mcpServers"]
    return write_private(path, json.dumps(data, indent=2), path.stat().st_mode & 0o777)


def relay_files(home, name):
    return home / ".local/share/mcp-relay/relay.py", home / ".config/mcp-relay" / (name + ".json")


def host_mode_state_file(home):
    return home / ".config/mcp-relay/host-mode.json"


def read_managed_rules(state_path, bash_state):
    try:
        state = json.loads(state_path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}
    # Publish the migration journal before relinquishing ownership in this one.
    # If interrupted between writes, reuse the pending journal on the next run.
    rules = state.get("rules", {})
    managed = {path for path in state.get("managed", []) if isinstance(path, str)}
    for key, owned in list(rules.items()):
        if "Bash" in owned.get("deny", []):
            managed.add(key)
            owned["deny"] = [rule for rule in owned["deny"] if rule != "Bash"]
            if not owned["deny"]:
                del owned["deny"]
            if not owned:
                del rules[key]
    if managed or "remaining" in state:
        if not bash_state.exists():
            pending = {"remaining": state["remaining"]} if "remaining" in state else {"managed": sorted(managed)}
            write_private(bash_state, json.dumps(pending))
        save_managed_rules(state_path, rules)
    return rules


def save_managed_rules(path, rules):
    if rules:
        write_private(path, json.dumps({"rules": rules}, sort_keys=True))
    else:
        path.unlink(missing_ok=True)


def update_rules(path, desired, records, state_path):
    key = str(path)
    previous = records.get(key, {})
    if not desired and not previous:
        return
    try:
        original = path.read_bytes()
        data = json.loads(original.decode("utf-8"))
    except FileNotFoundError:
        original = MISSING
        data = {}
    except ValueError:
        if previous:
            raise ValueError("Client settings are being written; retry permission cleanup") from None
        return
    permissions = data.get("permissions", {}) if isinstance(data, dict) else None
    if not isinstance(permissions, dict):
        if previous:
            raise ValueError("Cannot clean up invalid client permissions")
        return
    permissions = dict(permissions)
    owned = {}
    pending = {}
    retained_ownership = {}
    for kind in ("allow", "deny"):
        current = permissions.get(kind, [])
        if not isinstance(current, list):
            if previous:
                raise ValueError("Cannot clean up invalid client permission rules")
            return
        wanted = desired.get(kind, [])
        prior = previous.get(kind, [])
        added = [rule for rule in wanted if rule not in current or rule in prior]
        if added:
            owned[kind] = added
        values = list(current)
        retained = set(prior)
        for rule in prior:
            if rule not in wanted and rule in values:
                values.remove(rule)
                if rule in values:
                    # The user added another copy. A retry must not remove it.
                    retained.discard(rule)
        if retained:
            retained_ownership[kind] = sorted(retained)
        if retained or added:
            pending[kind] = sorted(retained.union(added))
        values.extend(rule for rule in wanted if rule not in values)
        if values != current:
            if values:
                permissions[kind] = values
            else:
                permissions.pop(kind, None)

    if permissions != data.get("permissions", {}):
        # Journal new entries before writing settings. Keep ownership of removals
        # until settings are replaced so an interrupted revoke can be retried.
        def journal(ownership):
            if ownership:
                records[key] = ownership
            else:
                records.pop(key, None)
            save_managed_rules(state_path, records)

        if pending != previous:
            journal(pending)
        if permissions:
            data["permissions"] = permissions
        else:
            data.pop("permissions", None)
        mode = path.stat().st_mode & 0o777 if path.exists() else 0o600
        try:
            write_private(path, json.dumps(data, indent=2), mode, original=original)
        except OSError:
            # A failed write contributed no new rules to this client.
            if retained_ownership != pending:
                journal(retained_ownership)
            raise
    if owned:
        records[key] = owned
    else:
        records.pop(key, None)


def configured_server(path, name, expected):
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (FileNotFoundError, ValueError):
        return False
    servers = data.get("mcpServers") if isinstance(data, dict) else None
    return isinstance(servers, dict) and servers.get(name) == expected


def sync_host_mode(home, name, entry, enabled, desktop_entry=None):
    state = host_mode_state_file(home)
    bash_state = state.with_name("host-mode-bash-migration.json")
    if not enabled and not state.exists() and not bash_state.exists():
        return True
    if not unlinked(home, state) or not unlinked(home, bash_state):
        raise ValueError("Invalid host permission journal path")
    state.parent.mkdir(parents=True, exist_ok=True)
    # A config refresh and a client launch can synchronize at the same time.
    # Serialize the handoff and both journals through the same directory.
    import fcntl
    descriptor = os.open(state.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        fcntl.flock(descriptor, fcntl.LOCK_EX)
        records = read_managed_rules(state, bash_state)
        restored = cleanup_legacy_settings(home)
        sync_terminal_rules(home, name, entry, enabled, desktop_entry, records, state)
        return restored
    finally:
        os.close(descriptor)


def sync_terminal_rules(home, name, entry, enabled, desktop_entry, records, state_path):
    for profile in profile_files(home):
        is_default = profile.parent == home
        settings = (home / ".claude" if is_default else profile.parent) / "settings.json"
        # Pre-migration journals name the same account settings through the
        # former data directory. Claim those entries only for the same folder.
        current = home / ".local/share/workbench"
        if settings.is_relative_to(current):
            former = home / ".local/share/cage" / settings.relative_to(current)
            if str(former) in records and former.parent.is_dir() and former.parent.samefile(settings.parent):
                owned = records.setdefault(str(settings), {})
                for kind, rules in records.pop(str(former)).items():
                    owned[kind] = list(dict.fromkeys(owned.get(kind, []) + rules))
        desktop = None
        if is_default:
            desktop = home / ".config/Claude"
        elif profile.parent.name == "code":
            desktop = profile.parent.parent / "data"
        desired = {}
        if enabled and configured_server(profile, name, entry):
            # Desktop and Code may share a settings file. A user's own server
            # named "computer" must never inherit the built-in tool approvals.
            if (desktop is None or not desktop.is_dir() or
                    configured_server(desktop / "claude_desktop_config.json", name, desktop_entry)):
                desired["deny"] = ["mcp__terminal__run_in_terminal"]
        update_rules(settings, desired, records, state_path)
    save_managed_rules(state_path, {p: rules for p, rules in records.items() if Path(p).is_file()})


def json_object(contents):
    value = json.loads(contents)
    if not isinstance(value, dict):
        raise ValueError("expected a settings object")
    return value


def bash_denials(settings):
    permissions = settings.get("permissions") if isinstance(settings, dict) else None
    deny = permissions.get("deny") if isinstance(permissions, dict) else None
    return deny if isinstance(deny, list) else []


def unlinked(home, path):
    return Path(os.path.realpath(path)) == home.resolve() / path.relative_to(home)


def account_data_root(home, root):
    # The relocator supports both link directions. Two real directories may
    # also coexist before it moves the former one and sets the other aside.
    if unlinked(home, root):
        return root
    other = root.with_name("cage" if root.name == "workbench" else "workbench")
    if root.is_symlink() and unlinked(home, other) and Path(os.path.realpath(root)) == other.resolve():
        return other
    return None


def migration_path(home, raw):
    """Only the three supported profile layouts and their account records are writable."""
    if not isinstance(raw, str) or not Path(raw).is_relative_to(home):
        return None
    path = Path(raw)
    parts = path.relative_to(home).parts
    account = (parts[:2] == (".local", "share") and len(parts) >= 6
               and parts[2] in ("cage", "workbench") and parts[3] == "claude-accounts")
    if account:
        if parts[5:] not in (("config", "settings.json"), ("shared-settings.json",)) or parts[4] == "..":
            return None
        root = account_data_root(home, home.joinpath(*parts[:3]))
        if root is None:
            return None
        current = root.with_name("workbench")
        marker = current / ".relocated"
        if root.name == "cage" and not root.exists() and unlinked(home, marker) and marker.is_file():
            root = current
        path = root.joinpath(*parts[3:])
    elif parts != (".claude", "settings.json") and not (
        len(parts) == 6 and parts[:3] == (".local", "share", "desktop-profiles")
        and parts[3] != ".." and parts[4:] == ("code", "settings.json")
    ):
        return None
    return path if unlinked(home, path) and (not path.exists() or path.is_file()) else None


def legacy_targets(home, managed):
    targets = {}
    for raw in managed:
        path = migration_path(home, raw)
        if path and path.name == "settings.json":
            targets[str(path)] = None
    if str(home / ".claude/settings.json") in targets:
        for name in ("cage", "workbench"):
            root = account_data_root(home, home / ".local/share" / name)
            if root and unlinked(home, root / "claude-accounts"):
                for shared in (root / "claude-accounts").glob("*/shared-settings.json"):
                    if unlinked(home, shared) and shared.is_file():
                        direct = str(shared.parent / "config/settings.json") in targets
                        targets[str(shared)] = None if direct else "inspect"
    return targets


def retire_bash_rules(home):
    state = host_mode_state_file(home).with_name("host-mode-bash-migration.json")
    if not unlinked(home, state) or not state.is_file():
        return True
    import fcntl
    from contextlib import ExitStack
    # During relocation, old and new account helpers can still use different
    # resource locks. A busy helper leaves this migration for the next sync.
    roots = set()
    for name in ("cage", "workbench"):
        root = home / ".local/share" / name
        if root.is_dir():
            roots.add(account_data_root(home, root))
    roots.discard(None)
    with ExitStack() as locks:
        for root in sorted(roots):
            path = root / "claude-shared/resources.lock"
            if not unlinked(home, path):
                return False
            path.parent.mkdir(parents=True, exist_ok=True)
            lock = locks.enter_context(path.open("a"))
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        try:
            record = json_object(state.read_bytes())
        except FileNotFoundError:
            return True
        if "remaining" in record:
            targets = {}
            for raw, intent in record["remaining"].items():
                path = migration_path(home, raw)
                if path and (intent is None or type(intent) is int and intent >= 0
                             or intent == "inspect" and path.name == "shared-settings.json"):
                    targets[str(path)] = intent
        else:
            targets = legacy_targets(home, record["managed"])

        def save():
            write_private(state, json.dumps({"remaining": targets}), 0o600)

        # Add each inherited account only when its synchronizer recorded that
        # it copied the deny. A broken record stays queued on its own.
        for raw, intent in list(targets.items()):
            if intent != "inspect":
                continue
            shared = Path(raw)
            try:
                baseline = json_object(shared.read_bytes())
                inherited = "Bash" in bash_denials(baseline.get("keys"))
            except FileNotFoundError:
                inherited = False
            except (OSError, ValueError, TypeError):
                continue
            if inherited:
                path = migration_path(home, str(shared.parent / "config/settings.json"))
                if path:
                    targets.setdefault(str(path), None)
                targets[raw] = None
            else:
                del targets[raw]

        for raw, intent in list(targets.items()):
            if intent == "inspect":
                continue
            path = Path(raw)
            try:
                original = path.read_bytes()
                document = json_object(original)
                settings = document.get("keys", {}) if path.name == "shared-settings.json" else document
                deny = bash_denials(settings)
                count = deny.count("Bash")
                if count:
                    if intent is None:
                        # Journal the target count before writing. A retry after
                        # publication must preserve a second Bash added by the user.
                        targets[raw] = intent = count - 1
                        save()
                    if count == intent + 1:
                        deny.remove("Bash")
                        if not deny:
                            del settings["permissions"]["deny"]
                        if not settings["permissions"]:
                            del settings["permissions"]
                        write_private(path, json.dumps(document, indent=2), path.stat().st_mode & 0o777, original=original)
            except FileNotFoundError:
                pass
            except (OSError, ValueError, TypeError):
                continue
            del targets[raw]
        if targets:
            save()
            return False
        state.unlink()
        return True


def cleanup_legacy_settings(home):
    try:
        return retire_bash_rules(home)
    except (OSError, ValueError, KeyError, TypeError, AttributeError):
        return False


def configure(home, name, entry, relay, host_mode=False):
    for file in profile_files(home):
        add_server(file, name, entry, lambda current: isinstance(current, dict) and current.get("url") == entry["url"])
    desktops = desktop_config_dirs(home)
    program, endpoint = relay_files(home, name)
    local = {"command": "/usr/bin/python3", "args": [str(program), str(endpoint)]}
    if desktops:
        write_private(program, relay)
        write_private(endpoint, json.dumps({"url": entry["url"], "headers": entry.get("headers", {})}))
        for desktop in desktops:
            add_server(desktop / "claude_desktop_config.json", name, local, lambda current: isinstance(current, dict) and current.get("args") == local["args"])
    sync_host_mode(home, name, entry, host_mode, local)


def unconfigure(home, name, entry):
    """Takes back what configure wrote, leaving the user's own servers."""
    for file in profile_files(home):
        remove_server(file, name, lambda current: isinstance(current, dict) and current.get("url") == entry["url"])
    restored = sync_host_mode(home, name, entry, False)
    program, endpoint = relay_files(home, name)
    args = [str(program), str(endpoint)]
    for desktop in desktop_config_dirs(home):
        remove_server(desktop / "claude_desktop_config.json", name, lambda current: isinstance(current, dict) and current.get("args") == args)
    # The endpoint file holds the token; the relay program has no other user.
    for file in (endpoint, program):
        try:
            file.unlink()
        except FileNotFoundError:
            pass
    if not restored:
        raise RuntimeError("Could not finish restoring the previous Bash settings")
    for directory in (endpoint.parent, program.parent):
        try:
            directory.rmdir()
        except OSError:
            pass


if __name__ == "__main__":
    if sys.argv[2] == "remove":
        unconfigure(Path.home(), sys.argv[1], json.loads(ENTRY))  # noqa: F821
    else:
        configure(Path.home(), sys.argv[1], json.loads(ENTRY), RELAY, bool(globals().get("HOST_MODE", False)))  # noqa: F821
