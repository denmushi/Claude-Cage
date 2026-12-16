"""Temporary fixtures only; never inspect the actual user's home."""
import importlib.util
import json
import os
import runpy
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("host_tools_config", Path(__file__).with_name("host_tools_config.py"))
config = importlib.util.module_from_spec(spec)
spec.loader.exec_module(config)

ENTRY = {"type": "http", "url": "http://127.0.0.1:18962/", "headers": {"Authorization": "Bearer t"}}


def ours(current):
    return isinstance(current, dict) and current.get("url") == ENTRY["url"]


class HostToolsConfigTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.home = Path(temporary.name)

    def test_disable_after_account_settings_relocated(self):
        former = self.home / ".local/share/cage"
        relative = Path("claude-accounts", "a" * 24, "config")
        account = former / relative
        account.mkdir(parents=True)
        (account / "settings.json").write_text(json.dumps({"permissions": {"deny": ["WebFetch"]}}))
        config.configure(self.home, "computer", ENTRY, "# relay", host_mode=True)
        relocate = runpy.run_path(str(Path(__file__).parents[1] / "cage/data-relocate.py"))["relocate"]
        relocate(str(self.home), "test")
        config.configure(self.home, "computer", ENTRY, "# relay", host_mode=False)
        settings = self.home / ".local/share/workbench" / relative / "settings.json"
        self.assertEqual(json.loads(settings.read_text()), {"permissions": {"deny": ["WebFetch"]}})
        self.assertFalse(config.host_mode_state_file(self.home).exists())

    def test_every_profile_is_found(self):
        account = self.home / ".local/share/workbench/claude-accounts/work/config"
        account.mkdir(parents=True)
        desktop_code = self.home / ".local/share/desktop-profiles/0123456789abcdef01234567/code"
        desktop_code.mkdir(parents=True)
        self.assertEqual(
            config.profile_files(self.home),
            [self.home / ".claude.json", account / ".claude.json", desktop_code / ".claude.json"],
        )

    def test_entry_is_added_beside_existing_settings(self):
        path = self.home / ".claude.json"
        path.write_text(json.dumps({"theme": "dark", "mcpServers": {"other": {"command": "x"}}}))
        path.chmod(0o640)
        self.assertTrue(config.add_server(path, "computer", ENTRY, ours))
        data = json.loads(path.read_text())
        self.assertEqual(data["theme"], "dark")
        self.assertEqual(data["mcpServers"], {"other": {"command": "x"}, "computer": ENTRY})
        self.assertEqual(path.stat().st_mode & 0o777, 0o640)

    def test_missing_file_is_created_private(self):
        path = self.home / ".claude.json"
        self.assertTrue(config.add_server(path, "computer", ENTRY, ours))
        self.assertEqual(json.loads(path.read_text()), {"mcpServers": {"computer": ENTRY}})
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)

    def test_unchanged_entry_is_not_rewritten(self):
        path = self.home / ".claude.json"
        config.add_server(path, "computer", ENTRY, ours)
        before = path.stat().st_ino
        self.assertFalse(config.add_server(path, "computer", ENTRY, ours))
        self.assertEqual(path.stat().st_ino, before)

    def test_new_token_replaces_the_old_entry(self):
        path = self.home / ".claude.json"
        config.add_server(path, "computer", ENTRY, ours)
        newer = dict(ENTRY, headers={"Authorization": "Bearer u"})
        self.assertTrue(config.add_server(path, "computer", newer, ours))
        self.assertEqual(json.loads(path.read_text())["mcpServers"]["computer"], newer)

    def test_the_users_own_server_of_that_name_is_kept(self):
        path = self.home / ".claude.json"
        own = {"type": "http", "url": "https://example.com/mcp"}
        path.write_text(json.dumps({"mcpServers": {"computer": own}}))
        self.assertFalse(config.add_server(path, "computer", ENTRY, ours))
        self.assertEqual(json.loads(path.read_text())["mcpServers"]["computer"], own)

    def test_unreadable_file_is_left_alone(self):
        path = self.home / ".claude.json"
        path.write_text("{not json")
        self.assertFalse(config.add_server(path, "computer", ENTRY, ours))
        self.assertEqual(path.read_text(), "{not json")
        self.assertEqual([p.name for p in self.home.iterdir()], [".claude.json"])

    def test_desktop_app_gets_a_relay_and_keeps_its_preferences(self):
        desktop = self.home / ".config/Claude"
        desktop.mkdir(parents=True)
        (desktop / "claude_desktop_config.json").write_text(json.dumps({"preferences": {"sidebarMode": "x"}}))
        config.configure(self.home, "computer", ENTRY, "# relay\n")
        config.configure(self.home, "computer", ENTRY, "# relay\n")
        program = self.home / ".local/share/mcp-relay/relay.py"
        endpoint = self.home / ".config/mcp-relay/computer.json"
        self.assertEqual(program.read_text(), "# relay\n")
        self.assertEqual(json.loads(endpoint.read_text()), {"url": ENTRY["url"], "headers": ENTRY["headers"]})
        self.assertEqual(endpoint.stat().st_mode & 0o777, 0o600)
        data = json.loads((desktop / "claude_desktop_config.json").read_text())
        self.assertEqual(data["preferences"], {"sidebarMode": "x"})
        self.assertEqual(data["mcpServers"]["computer"], {"command": "/usr/bin/python3", "args": [str(program), str(endpoint)]})
        self.assertNotIn("Bearer", (desktop / "claude_desktop_config.json").read_text())

    def test_without_the_desktop_app_nothing_is_installed_for_it(self):
        config.configure(self.home, "computer", ENTRY, "# relay\n")
        self.assertFalse((self.home / ".config").exists())
        self.assertFalse((self.home / ".local/share/mcp-relay").exists())
        self.assertIn("computer", json.loads((self.home / ".claude.json").read_text())["mcpServers"])

    def test_removal_takes_back_only_what_was_added(self):
        desktop = self.home / ".config/Claude"
        desktop.mkdir(parents=True)
        (desktop / "claude_desktop_config.json").write_text(json.dumps({"preferences": {"a": 1}}))
        code = self.home / ".claude.json"
        code.write_text(json.dumps({"theme": "dark", "mcpServers": {"other": {"command": "x"}}}))
        config.configure(self.home, "computer", ENTRY, "# relay\n")
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(code.read_text()), {"theme": "dark", "mcpServers": {"other": {"command": "x"}}})
        self.assertEqual(json.loads((desktop / "claude_desktop_config.json").read_text()), {"preferences": {"a": 1}})
        self.assertFalse((self.home / ".config/mcp-relay").exists())
        self.assertFalse((self.home / ".local/share/mcp-relay").exists())

    def test_removal_keeps_the_users_own_server_of_that_name(self):
        code = self.home / ".claude.json"
        own = {"type": "http", "url": "https://example.com/mcp"}
        code.write_text(json.dumps({"mcpServers": {"computer": own}}))
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(code.read_text())["mcpServers"]["computer"], own)

    def test_numbered_desktop_profiles_are_configured_and_cleaned(self):
        default_desktop = self.home / ".config/Claude"
        default_desktop.mkdir(parents=True)
        first = self.home / ".local/share/desktop-profiles/0123456789abcdef01234567/data"
        second = self.home / ".local/share/desktop-profiles/fedcba9876543210fedcba98/data"
        first_code = first.parent / "code"
        first.mkdir(parents=True)
        second.mkdir(parents=True)
        first_code.mkdir(parents=True)
        (first / "claude_desktop_config.json").write_text(json.dumps({"preferences": {"sidebarMode": "chat"}}))
        own_desktop = {"command": "/usr/local/bin/custom"}
        (second / "claude_desktop_config.json").write_text(json.dumps({"mcpServers": {"computer": own_desktop}}))

        config.configure(self.home, "computer", ENTRY, "# relay\n")
        program = self.home / ".local/share/mcp-relay/relay.py"
        endpoint = self.home / ".config/mcp-relay/computer.json"
        expected_relay = {"command": "/usr/bin/python3", "args": [str(program), str(endpoint)]}
        self.assertEqual(json.loads((default_desktop / "claude_desktop_config.json").read_text())["mcpServers"]["computer"], expected_relay)
        first_data = json.loads((first / "claude_desktop_config.json").read_text())
        self.assertEqual(first_data["preferences"], {"sidebarMode": "chat"})
        self.assertEqual(first_data["mcpServers"]["computer"], expected_relay)
        self.assertEqual(json.loads((second / "claude_desktop_config.json").read_text())["mcpServers"]["computer"], own_desktop)
        self.assertEqual(json.loads((first_code / ".claude.json").read_text())["mcpServers"]["computer"], ENTRY)

        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads((first / "claude_desktop_config.json").read_text()), {"preferences": {"sidebarMode": "chat"}})
        self.assertEqual(json.loads((second / "claude_desktop_config.json").read_text())["mcpServers"]["computer"], own_desktop)
        self.assertEqual(json.loads((first_code / ".claude.json").read_text()), {})
        self.assertFalse((self.home / ".config/mcp-relay").exists())
        self.assertFalse((self.home / ".local/share/mcp-relay").exists())

    def test_numbered_desktop_alone_installs_relay(self):
        numbered = self.home / ".local/share/desktop-profiles/0123456789abcdef01234567/data"
        numbered.mkdir(parents=True)
        config.configure(self.home, "computer", ENTRY, "# relay\n")
        program = self.home / ".local/share/mcp-relay/relay.py"
        endpoint = self.home / ".config/mcp-relay/computer.json"
        self.assertTrue(program.is_file())
        self.assertTrue(endpoint.is_file())
        self.assertEqual(
            json.loads((numbered / "claude_desktop_config.json").read_text())["mcpServers"]["computer"],
            {"command": "/usr/bin/python3", "args": [str(program), str(endpoint)]},
        )
        self.assertFalse((self.home / ".config/Claude").exists())

    def test_confirmed_host_mode_routes_retries_and_preserves_existing_rules(self):
        settings = self.home / ".claude/settings.json"
        settings.parent.mkdir()
        old = {"theme": "dark", "permissions": {"deny": ["Bash"], "ask": ["WebFetch"],
                                                "allow": ["mcp__computer__read_local_file"]}}
        settings.write_text(json.dumps(old))
        config.configure(self.home, "computer", ENTRY, "", True)
        permissions = json.loads(settings.read_text())["permissions"]
        self.assertEqual(permissions["allow"], old["permissions"]["allow"])
        self.assertEqual(permissions["deny"], ["Bash", "mcp__terminal__run_in_terminal"])
        self.assertEqual(permissions["ask"], ["WebFetch"])
        before = settings.stat().st_ino
        config.configure(self.home, "computer", ENTRY, "", True)
        self.assertEqual(settings.stat().st_ino, before)
        # Asking again keeps ordinary commands on the same route until host mode is off.
        config.configure(self.home, "computer", ENTRY, "", True)
        self.assertEqual(json.loads(settings.read_text())["permissions"]["allow"], old["permissions"]["allow"])
        self.assertIn("mcp__terminal__run_in_terminal", json.loads(settings.read_text())["permissions"]["deny"])
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(settings.read_text()), old)

    def test_retry_removal_while_client_is_rewriting(self):
        config.configure(self.home, "computer", ENTRY, "", True)
        settings = self.home / ".claude/settings.json"
        original = settings.read_text()
        settings.write_text("{")
        with self.assertRaises(ValueError):
            config.unconfigure(self.home, "computer", ENTRY)
        self.assertTrue(config.host_mode_state_file(self.home).exists())
        settings.write_text(original)
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(settings.read_text()), {})

    def test_upgraded_account_profiles_and_conflicting_desktop_endpoint(self):
        profile = self.home / ".local/share/desktop-profiles/first"
        code, data = profile / "code", profile / "data"
        code.mkdir(parents=True)
        data.mkdir()
        settings = code / "settings.json"
        settings.write_text(json.dumps({"permissions": {"deny": ["Bash"]}}))
        state = config.host_mode_state_file(self.home)
        state.parent.mkdir(parents=True)
        state.write_text(json.dumps({"managed": [str(settings)]}))
        own = {"command": "my-private-server"}
        desktop = data / "claude_desktop_config.json"
        desktop.write_text(json.dumps({"mcpServers": {"computer": own}}))
        config.configure(self.home, "computer", ENTRY, "", True)
        self.assertEqual(json.loads(settings.read_text()), {})
        self.assertEqual(json.loads(desktop.read_text())["mcpServers"]["computer"], own)
        account = self.home / ".local/share/cage/claude-accounts/new/config"
        account.mkdir(parents=True)
        config.configure(self.home, "computer", ENTRY, "", True)
        self.assertNotIn("allow", json.loads((account / "settings.json").read_text())["permissions"])
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(settings.read_text()), {})
        self.assertEqual(json.loads((account / "settings.json").read_text()), {})

    def write_json(self, path, value):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(value))

    def test_host_tools_leave_bash_permissions_untouched(self):
        account = self.home / ".local/share/workbench/claude-accounts/work/config/settings.json"
        self.write_json(account, {"permissions": {"deny": ["Bash"]}})
        for action in (config.configure, config.unconfigure):
            if action == config.configure:
                action(self.home, "computer", ENTRY, "# relay")
            else:
                action(self.home, "computer", ENTRY)
            self.assertFalse((self.home / ".claude/settings.json").exists())
            self.assertFalse((self.home / ".config/mcp-relay/host-mode.json").exists())
            self.assertEqual(json.loads(account.read_text())["permissions"]["deny"], ["Bash"])

    def test_upgrade_preserves_user_rules_and_retires_inherited_denials(self):
        common = self.home / ".claude/settings.json"
        root = self.home / ".local/share/workbench"
        former = root.with_name("cage")
        direct = root / "claude-accounts/one/config/settings.json"
        inherited = root / "claude-accounts/two/config/settings.json"
        own = root / "claude-accounts/three/config/settings.json"
        desktop = self.home / ".local/share/desktop-profiles/one/code/settings.json"
        old_permissions = {"deny": ["Bash"], "allow": ["Read"]}
        for path in (common, direct, inherited, own, desktop):
            self.write_json(path, {"permissions": dict(old_permissions)})
        former.symlink_to(root, target_is_directory=True)
        baseline = inherited.parents[1] / "shared-settings.json"
        self.write_json(baseline, {"keys": {"permissions": old_permissions}, "other": 1})
        self.write_json(inherited, {"permissions": {"deny": ["Bash", "WebFetch"], "allow": ["Read"]}})
        self.write_json(desktop, {"permissions": {"deny": ["Bash", "Bash", "Bash(git *)"]}})
        state = self.home / ".config/mcp-relay/host-mode.json"
        self.write_json(state, {"managed": [str(common), str(former / direct.relative_to(root)), str(desktop)]})

        config.configure(self.home, "computer", ENTRY, "# relay")
        config.configure(self.home, "computer", ENTRY, "# relay")
        for path in (common, direct):
            self.assertEqual(json.loads(path.read_text()), {"permissions": {"allow": ["Read"]}})
        self.assertEqual(json.loads(inherited.read_text())["permissions"]["deny"], ["WebFetch"])
        self.assertEqual(json.loads(baseline.read_text()), {"keys": {"permissions": {"allow": ["Read"]}}, "other": 1})
        self.assertEqual(json.loads(own.read_text())["permissions"], old_permissions)
        self.assertEqual(json.loads(desktop.read_text())["permissions"]["deny"], ["Bash", "Bash(git *)"])
        self.assertFalse(state.exists())

    def test_mixed_permission_journal_retires_only_owned_bash_and_obsolete_approval(self):
        common = self.home / ".claude/settings.json"
        terminal = "mcp__terminal__run_in_terminal"
        obsolete = "mcp__computer__run_command"
        allowed = "mcp__computer__read_local_file"
        self.write_json(common, {"permissions": {
            "deny": ["WebFetch", "Bash", terminal, "Bash"],
            "allow": [obsolete, allowed], "ask": ["Read"],
        }})
        state = config.host_mode_state_file(self.home)
        self.write_json(state, {"rules": {str(common): {"deny": ["Bash", terminal], "allow": [obsolete]}}})
        config.configure(self.home, "computer", ENTRY, "# relay", host_mode=True)
        self.assertEqual(json.loads(common.read_text())["permissions"], {
            "deny": ["WebFetch", terminal, "Bash"], "allow": [allowed], "ask": ["Read"],
        })
        self.assertEqual(json.loads(state.read_text()), {"rules": {str(common): {"deny": [terminal]}}})
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(common.read_text())["permissions"], {
            "deny": ["WebFetch", "Bash"], "allow": [allowed], "ask": ["Read"],
        })
        self.assertFalse(state.exists())

    def test_account_launch_after_migration_keeps_the_users_additional_rule(self):
        common = self.home / ".claude/settings.json"
        state = self.home / ".config/mcp-relay/host-mode.json"
        self.write_json(common, {"permissions": {"deny": ["Bash"]}})
        self.write_json(state, {"managed": [str(common)]})
        source = Path(__file__).resolve().parents[1] / "cage/claude-account.py"
        with patch.dict(os.environ, {"HOME": str(self.home)}):
            account = runpy.run_path(str(source))
            base = account["profile"]("0" * 24)
            profile = base / "config/settings.json"
            profile.parent.mkdir(parents=True)
            account["shared_profile_resources"](base)
            settings = json.loads(profile.read_text())
            self.assertEqual(settings["permissions"]["deny"], ["Bash"])
            settings["permissions"]["deny"].append("WebFetch")
            self.write_json(profile, settings)

            config.configure(self.home, "computer", ENTRY, "# relay")
            self.assertEqual(json.loads(profile.read_text())["permissions"]["deny"], ["WebFetch"])
            account["shared_profile_resources"](base)
            self.assertEqual(json.loads(profile.read_text())["permissions"]["deny"], ["WebFetch"])
        self.assertEqual(json.loads(common.read_text()), {})
        self.assertFalse(state.exists())

    def test_unreadable_inheritance_does_not_delay_other_profiles(self):
        common = self.home / ".claude/settings.json"
        account = self.home / ".local/share/workbench/claude-accounts/work"
        profile = account / "config/settings.json"
        baseline = account / "shared-settings.json"
        state = self.home / ".config/mcp-relay/host-mode.json"
        rules = {"permissions": {"deny": ["Bash"]}}
        self.write_json(common, rules)
        self.write_json(profile, rules)
        self.write_json(state, {"managed": [str(common)]})
        baseline.write_text("{")
        config.configure(self.home, "computer", ENTRY, "# relay")
        self.assertEqual(json.loads(common.read_text()), {})
        self.assertEqual(json.loads(profile.read_text()), rules)
        self.assertTrue(state.with_name("host-mode-bash-migration.json").exists())
        self.write_json(baseline, {"keys": rules})
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(profile.read_text()), {})
        self.assertEqual(json.loads(baseline.read_text()), {"keys": {}})
        self.assertFalse(state.exists())

    def test_edits_made_during_migration_survive_retry(self):
        common = self.home / ".claude/settings.json"
        state = self.home / ".config/mcp-relay/host-mode.json"
        self.write_json(common, {"permissions": {"deny": ["Bash"]}})
        self.write_json(state, {"managed": [str(common)]})
        write = config.write_private

        def user_edits(path, *args, **kwargs):
            if path == common:
                self.write_json(common, {"permissions": {"deny": ["Bash", "WebFetch"]}})
            return write(path, *args, **kwargs)

        with patch.object(config, "write_private", side_effect=user_edits):
            config.configure(self.home, "computer", ENTRY, "# relay")
        self.assertEqual(json.loads(common.read_text())["permissions"]["deny"], ["Bash", "WebFetch"])
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(common.read_text())["permissions"]["deny"], ["WebFetch"])
        self.assertFalse(state.exists())

    def test_interrupted_completion_keeps_a_second_bash_on_retry(self):
        common = self.home / ".claude/settings.json"
        state = self.home / ".config/mcp-relay/host-mode.json"
        self.write_json(common, {"permissions": {"deny": ["Bash", "Bash"]}})
        self.write_json(state, {"managed": [str(common)]})
        unlink = Path.unlink

        def interrupted(path, *args, **kwargs):
            if path == state.with_name("host-mode-bash-migration.json"):
                raise OSError("interrupted")
            return unlink(path, *args, **kwargs)

        with patch.object(Path, "unlink", interrupted):
            self.assertFalse(config.sync_host_mode(self.home, "computer", ENTRY, False))
        self.assertTrue(config.sync_host_mode(self.home, "computer", ENTRY, False))
        self.assertEqual(json.loads(common.read_text())["permissions"]["deny"], ["Bash"])
        self.assertFalse(state.exists())

    def test_coexisting_directories_restore_only_the_recorded_profile(self):
        root = self.home / ".local/share"
        old = root / "cage/claude-accounts/work/config/settings.json"
        new = root / "workbench/claude-accounts/work/config/settings.json"
        rules = {"permissions": {"deny": ["Bash"]}}
        self.write_json(old, rules)
        self.write_json(new, rules)
        self.write_json(self.home / ".config/mcp-relay/host-mode.json", {"managed": [str(old)]})
        config.configure(self.home, "computer", ENTRY, "# relay")
        self.assertEqual(json.loads(old.read_text()), {})
        self.assertEqual(json.loads(new.read_text()), rules)

    def test_resuming_migration_only_edits_regular_profile_files(self):
        state = self.home / ".config/mcp-relay/host-mode.json"
        common = self.home / ".claude/settings.json"
        outside = self.home / "unrelated"
        rules = {"permissions": {"deny": ["Bash"]}}
        self.write_json(outside / "settings.json", rules)
        common.parent.mkdir()
        common.symlink_to(outside / "settings.json")
        account = self.home / ".local/share/workbench/claude-accounts/work"
        account.mkdir(parents=True)
        (account / "config").symlink_to(outside, target_is_directory=True)
        self.write_json(state, {"remaining": {str(p): 0 for p in (
            common, account / "config/settings.json", outside / "settings.json")}})
        self.assertTrue(config.sync_host_mode(self.home, "computer", ENTRY, False))
        self.assertTrue(common.is_symlink())
        self.assertEqual(json.loads((outside / "settings.json").read_text()), rules)

    def test_disabled_host_tools_retry_until_settings_can_be_restored(self):
        common = self.home / ".claude/settings.json"
        state = self.home / ".config/mcp-relay/host-mode.json"
        self.write_json(state, {"managed": [str(common)]})
        common.parent.mkdir()
        common.write_text("{")
        config.configure(self.home, "computer", ENTRY, "# relay")
        self.assertTrue(state.with_name("host-mode-bash-migration.json").exists())
        with self.assertRaises(RuntimeError):
            config.unconfigure(self.home, "computer", ENTRY)
        self.assertNotIn("mcpServers", json.loads((self.home / ".claude.json").read_text()))
        self.write_json(common, {"permissions": {"deny": ["WebFetch", "Bash"]}})
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(common.read_text())["permissions"]["deny"], ["WebFetch"])
        self.assertFalse(state.exists())


    def test_terminal_rule_revoke_keeps_the_users_copy_across_a_retry(self):
        rule = "mcp__terminal__run_in_terminal"
        settings = self.home / ".claude/settings.json"
        other = self.home / ".local/share/workbench/claude-accounts/work/config/settings.json"
        user = {"deny": ["Bash"], "ask": ["Edit"], "allow": ["Read(./notes)"]}
        self.write_json(settings, {"permissions": user})
        self.write_json(other, {})
        config.configure(self.home, "computer", ENTRY, "# relay", host_mode=True)
        data = json.loads(settings.read_text())
        data["permissions"]["deny"].append(rule)
        self.write_json(settings, data)
        original = other.read_text()
        other.write_text("{")
        with self.assertRaisesRegex(ValueError, "retry permission cleanup"):
            config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(settings.read_text())["permissions"], {**user, "deny": ["Bash", rule]})
        other.write_text(original)
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(settings.read_text())["permissions"], {**user, "deny": ["Bash", rule]})
        self.assertFalse(config.host_mode_state_file(self.home).exists())

    def test_first_enable_does_not_replace_a_settings_file_created_by_the_client(self):
        settings = self.home / ".claude/settings.json"
        user = {"permissions": {"ask": ["Edit"], "deny": ["mcp__terminal__run_in_terminal"]}}
        write = config.write_private

        def create_settings(path, *args, **kwargs):
            if path == settings and not path.exists():
                self.write_json(path, user)
            return write(path, *args, **kwargs)

        with patch.object(config, "write_private", create_settings):
            with self.assertRaises(OSError):
                config.configure(self.home, "computer", ENTRY, "# relay", host_mode=True)
        self.assertEqual(json.loads(settings.read_text()), user)
        config.configure(self.home, "computer", ENTRY, "# relay", host_mode=True)
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(settings.read_text()), user)

    def test_client_writing_the_exact_pending_settings_keeps_ownership(self):
        for existing in (False, True):
            with self.subTest(existing=existing):
                home = self.home / ("existing" if existing else "new")
                settings = home / ".claude/settings.json"
                settings.parent.mkdir(parents=True)
                if existing:
                    self.write_json(settings, {"theme": "dark"})
                write = config.write_private

                def client_finishes_first(path, text, *args, **kwargs):
                    if path == settings:
                        path.write_text(text)
                    return write(path, text, *args, **kwargs)

                with patch.object(config, "write_private", client_finishes_first):
                    with self.assertRaises(OSError):
                        config.configure(home, "computer", ENTRY, "# relay", host_mode=True)
                user = settings.read_bytes()
                self.assertEqual(json.loads(user)["permissions"], {"deny": ["mcp__terminal__run_in_terminal"]})
                config.configure(home, "computer", ENTRY, "# relay", host_mode=True)
                config.unconfigure(home, "computer", ENTRY)
                self.assertEqual(settings.read_bytes(), user)
                self.assertFalse(config.host_mode_state_file(home).exists())

    def test_terminal_rule_revoke_retries_when_the_client_changes_its_settings(self):
        settings = self.home / ".claude/settings.json"
        config.configure(self.home, "computer", ENTRY, "# relay", host_mode=True)
        write = config.write_private

        def client_edit(path, *args, **kwargs):
            if path == settings:
                current = json.loads(path.read_text())
                current["permissions"]["ask"] = ["Edit"]
                self.write_json(path, current)
            return write(path, *args, **kwargs)

        with patch.object(config, "write_private", client_edit):
            with self.assertRaises(OSError):
                config.unconfigure(self.home, "computer", ENTRY)
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(json.loads(settings.read_text()), {"permissions": {"ask": ["Edit"]}})

    def test_host_mode_keeps_guest_bash_and_restores_only_its_terminal_rules(self):
        default_settings = self.home / ".claude/settings.json"
        default_settings.parent.mkdir(parents=True)
        default_settings.write_text(json.dumps({"theme": "dark", "permissions": {"deny": ["WebFetch"]}}))

        account = self.home / ".local/share/cage/claude-accounts/work/config"
        account.mkdir(parents=True)
        # User already denied Bash in this account: turning host mode off must keep it.
        (account / "settings.json").write_text(json.dumps({"permissions": {"deny": ["Bash"]}}))

        desktop_code = self.home / ".local/share/desktop-profiles/0123456789abcdef01234567/code"
        desktop_code.mkdir(parents=True)

        config.configure(self.home, "computer", ENTRY, "# relay\n", host_mode=True)

        self.assertEqual(
            json.loads(default_settings.read_text()),
            {"theme": "dark", "permissions": {"deny": ["WebFetch", "mcp__terminal__run_in_terminal"]}},
        )
        self.assertEqual(
            json.loads((account / "settings.json").read_text()),
            {"permissions": {"deny": ["Bash", "mcp__terminal__run_in_terminal"]}},
        )
        self.assertEqual(
            json.loads((desktop_code / "settings.json").read_text()),
            {"permissions": {"deny": ["mcp__terminal__run_in_terminal"]}},
        )

        # Turning off commands plugin (host_mode=False) while keeping MCP removes
        # only the terminal rules added by the plugin.
        config.configure(self.home, "computer", ENTRY, "# relay\n", host_mode=False)
        self.assertEqual(
            json.loads(default_settings.read_text()),
            {"theme": "dark", "permissions": {"deny": ["WebFetch"]}},
        )
        self.assertEqual(
            json.loads((account / "settings.json").read_text()),
            {"permissions": {"deny": ["Bash"]}},
        )
        self.assertEqual(json.loads((desktop_code / "settings.json").read_text()), {})
        self.assertFalse((self.home / ".config/mcp-relay/host-mode.json").exists())

        # Re-enable then unconfigure removes both MCP and the managed terminal rule.
        config.configure(self.home, "computer", ENTRY, "# relay\n", host_mode=True)
        config.unconfigure(self.home, "computer", ENTRY)
        self.assertEqual(
            json.loads(default_settings.read_text()),
            {"theme": "dark", "permissions": {"deny": ["WebFetch"]}},
        )
        self.assertEqual(
            json.loads((account / "settings.json").read_text()),
            {"permissions": {"deny": ["Bash"]}},
        )
        self.assertFalse((self.home / ".config/mcp-relay").exists())


if __name__ == "__main__":
    unittest.main()
