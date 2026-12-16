"""使用临时配置和存档检查云端探测及错架构包拒收，不启动容器引擎。"""

import gzip
import hashlib
import io
import os
from pathlib import Path
import socket
import subprocess
import sys
import tarfile
import tempfile
import unittest


@unittest.skipUnless(sys.platform.startswith("linux"), "需要 Linux shell 工具")
class LifecycleTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="cage-cloud-test-")
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        self.profile = root / "profile" / "config.json"
        self.host_root = self.profile.parent / "cloud-host"
        self.commands = root / "commands"
        self.commands.mkdir()
        self.stub("uname", 'if [ "$1" = "-m" ]; then echo "$TEST_ARCH"; else echo Linux; fi')
        self.stub("id", 'if [ "$1" = "-u" ]; then echo 1000; else echo cage-test; fi')
        self.stub("df", 'echo "/dev/test 10000000 1 9999999 1% /"')
        for name in ("newuidmap", "newgidmap", "iptables", "ip"):
            self.stub(name, "exit 0")
        self.stub("systemctl", 'case "$*" in *"show -p ControlGroup"*) echo /test;; esac')
        self.bus = root / "bus"
        listener = socket.socket(socket.AF_UNIX)
        self.addCleanup(listener.close)
        listener.bind(str(self.bus))
        self.cgroup = root / "cgroup" / "test"
        self.cgroup.mkdir(parents=True)
        (self.cgroup / "cgroup.controllers").write_text("cpu memory pids\n", encoding="ascii")
        idmap = root / "subid"
        idmap.write_text("cage-test:100000:65536\n", encoding="ascii")
        # 容器执行测试时不一定有 FUSE/TUN 和 subordinate ID；只替换这些宿主机输入。
        source = Path(__file__).with_name("lifecycle.sh").read_text(encoding="utf-8")
        self.source = (source.replace("/dev/fuse", "/dev/null").replace("/dev/net/tun", "/dev/null")
                       .replace("/etc/subuid /etc/subgid", f'"{idmap}" "{idmap}"')
                       .replace("/run/user/$(id -u)/bus", str(self.bus)))
        self.environment = {
            "HOME": str(root), "PATH": os.pathsep.join((str(self.commands), os.defpath)),
            "CGROUP_FS_ROOT": str(self.cgroup.parent),
        }

    def stub(self, name, body):
        command = self.commands / name
        command.write_text("#!/bin/sh\n" + body + "\n", encoding="utf-8")
        command.chmod(0o700)

    def lifecycle(self, arch, action, *args, payload=None, config=None):
        if config is None:
            config = str(self.profile)
        return subprocess.run(
            ["bash", "-c", self.source, "cage-cloud", action, "cage", config, *args],
            env={**self.environment, "TEST_ARCH": arch},
            input=payload, capture_output=True, timeout=10, check=False,
        )

    @staticmethod
    def archive(entries, mode="w"):
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode=mode) as bundle:
            for name, data in entries.items():
                member = tarfile.TarInfo(name)
                member.size = len(data)
                bundle.addfile(member, io.BytesIO(data))
        return buffer.getvalue()

    def assert_arch_rejected(self, entries):
        payload = self.archive(entries)
        result = self.lifecycle("aarch64", "install", hashlib.sha256(payload).hexdigest(), payload=payload)
        self.assertEqual(result.returncode, 78, result.stderr)
        self.assertFalse((self.host_root / "kit-id").exists())
        self.assertFalse((self.host_root / "bin").exists())
        self.assertEqual(self.lifecycle("aarch64", "probe").stdout, b"missing:arm64")

    def test_probe_keeps_amd64_and_reports_arm64(self):
        for arch, expected in (("x86_64", b"missing"), ("aarch64", b"missing:arm64")):
            with self.subTest(arch=arch):
                result = self.lifecycle(arch, "probe")
                self.assertEqual((result.returncode, result.stdout), (0, expected), result.stderr)
        self.assertEqual(self.lifecycle("riscv64", "probe").returncode, 61)

    def test_noninteractive_ssh_finds_iptables_in_sbin(self):
        sbin = self.commands.parent / "sbin"
        sbin.mkdir()
        (self.commands / "iptables").rename(sbin / "iptables")
        self.source = self.source.replace("/usr/sbin:/sbin", str(sbin))
        result = self.lifecycle("x86_64", "probe")
        self.assertEqual((result.returncode, result.stdout), (0, b"missing"), result.stderr)
        (sbin / "iptables").unlink()
        self.assertEqual(self.lifecycle("x86_64", "probe").returncode, 81)

    def test_user_manager_without_session_bus_stops_before_upload(self):
        self.bus.unlink()
        self.bus.touch()
        for action in ("probe", "install"):
            result = self.lifecycle("x86_64", action, "1" * 64, payload=b"")
            self.assertEqual((result.returncode, result.stdout), (80, b""), result.stderr)
            self.assertFalse(self.profile.parent.exists())

    def test_default_probe_finds_managed_profile_despite_environment_override(self):
        self.environment["CLAUDE_CAGE_CONFIG"] = str(self.profile)
        default = Path(self.environment["HOME"]) / ".claude-cage" / "config.json"
        installed = default.parent / "cloud-host"
        installed.mkdir(parents=True)
        (installed / "owner").write_text(str(default), encoding="ascii")
        (installed / "ready").touch()
        result = self.lifecycle("aarch64", "probe", config="")
        self.assertEqual((result.returncode, result.stdout), (0, b"managed"), result.stderr)

    def test_another_binary_does_not_claim_an_empty_profile(self):
        self.stub("cage", 'mkdir -p "${CLAUDE_CAGE_CONFIG%/*}/logs"; exit 123')
        result = self.lifecycle("aarch64", "probe")
        self.assertEqual((result.returncode, result.stdout), (0, b"missing:arm64"), result.stderr)
        self.assertFalse(self.profile.parent.exists())
        self.profile.parent.mkdir()
        self.profile.write_text("{}", encoding="ascii")
        self.assertEqual(self.lifecycle("aarch64", "probe").returncode, 123)

    def test_owned_incomplete_install_resumes_even_with_another_cage_on_path(self):
        self.host_root.mkdir(parents=True)
        (self.host_root / "owner").write_text(str(self.profile), encoding="ascii")
        self.profile.write_text("{}", encoding="ascii")
        self.stub("cage", "exit 123")
        result = self.lifecycle("aarch64", "probe")
        self.assertEqual((result.returncode, result.stdout), (0, b"missing:arm64"), result.stderr)

    def interrupted_kit(self, legacy=False):
        # First installation stopped during the image build. No account has
        # been created. The existing engine and its units belong to this profile.
        self.host_root.mkdir(parents=True)
        (self.host_root / "owner").write_text(str(self.profile))
        (self.host_root / "kit-id").write_text("1" * 64)
        tools = self.host_root / "engine/tools"
        tools.mkdir(parents=True)
        (tools / ".complete").touch()
        (self.host_root / "bin").mkdir()
        (self.host_root / "bin/cage").write_text("old")
        self.stub("systemctl", 'case "$*" in *" start "*) exit 1;; esac')
        units = Path(self.environment["HOME"]) / ".config/systemd/user"
        units.mkdir(parents=True)
        unit = "cage-cloud-" + hashlib.sha256(str(self.profile).encode()).hexdigest()[:16]
        self.engine_unit = units / (unit + "-engine.service")
        amd64 = bytes.fromhex("7f454c4602010100000000000000000002003e00")
        entries = {"engine-downloads": b"", "cage.gz": gzip.compress(amd64), "mihomo.gz": gzip.compress(amd64)}
        for name, target in (("cage-container-engine.service", self.engine_unit),
                             ("cage-server.service", units / (unit + ".service"))):
            src = Path(__file__).with_name(name).read_text()
            entries[name] = src.encode()
            if legacy and target == self.engine_unit:
                src = "".join(line for line in src.splitlines(True)
                              if not line.startswith(("#", "Environment=DOCKER_IGNORE_BR_NETFILTER_ERROR=")))
            target.write_text(src.replace("%h/.claude-cage/container-engine", str(self.host_root / "engine"))
                              .replace("%h/.claude-cage/config.json", str(self.profile))
                              .replace("%h/.local/lib/cage", str(self.host_root / "bin"))
                              .replace("cage-container-engine", unit + "-engine"))
        payload = self.archive(entries)
        return hashlib.sha256(payload).hexdigest(), payload

    def test_new_kit_can_resume_interrupted_image_build(self):
        digest, payload = self.interrupted_kit(legacy=True)
        original = self.engine_unit.read_bytes()
        self.assertEqual(self.lifecycle("x86_64", "probe").stdout, b"missing")
        # The stub stops us at engine startup, before invoking Docker.
        for _ in range(2):
            result = self.lifecycle("x86_64", "install", digest, payload=payload)
            self.assertEqual(result.returncode, 70, result.stderr)
            self.assertEqual((self.host_root / "kit-id").read_text(), digest)
            self.assertEqual(self.engine_unit.read_bytes(), original)

    def test_new_kit_does_not_replace_unrelated_service_or_existing_profile(self):
        digest, payload = self.interrupted_kit()
        for marker in (self.profile, self.host_root / "image-id", self.host_root / "image-id.new",
                       self.profile.with_name("control.json")):
            with self.subTest(marker=marker.name):
                marker.write_text("preserve")
                result = self.lifecycle("x86_64", "install", digest, payload=payload)
                self.assertEqual(result.returncode, 79, result.stderr)
                self.assertEqual(marker.read_text(), "preserve")
                marker.unlink()
        (self.host_root / "owner").write_text("other")
        self.assertEqual(self.lifecycle("x86_64", "install", digest, payload=payload).returncode, 65)
        (self.host_root / "owner").write_text(str(self.profile))
        self.assertEqual(self.lifecycle("x86_64", "install", digest, payload=b"corrupt").returncode, 69)
        self.engine_unit.write_text("independent")
        self.assertEqual(self.lifecycle("x86_64", "install", digest, payload=payload).returncode, 65)
        self.assertEqual(self.engine_unit.read_text(), "independent")
        self.assertEqual((self.host_root / "kit-id").read_text(), "1" * 64)
        self.assertEqual((self.host_root / "bin/cage").read_text(), "old")

    def test_existing_entry_can_use_an_alternate_config_name(self):
        self.profile.parent.mkdir()
        self.profile.with_name("control.json").write_text("{}", encoding="ascii")
        self.stub("cage", "printf '%s' 'existing-entry'")
        result = self.lifecycle("aarch64", "probe")
        self.assertEqual((result.returncode, result.stdout), (0, b"existing-entry"), result.stderr)

    def test_bad_delegation_and_wrong_arch_have_distinct_errors(self):
        controllers = self.cgroup / "cgroup.controllers"
        controllers.write_text("memory pids\n", encoding="ascii")
        self.assertEqual(self.lifecycle("aarch64", "probe").returncode, 77)
        controllers.write_text("cpu memory pids\n", encoding="ascii")
        amd64_elf = bytes.fromhex("7f454c4602010100000000000000000002003e00")
        self.assert_arch_rejected({"engine-downloads": b"", "cage.gz": gzip.compress(amd64_elf)})

    def test_mixed_engine_architecture_can_be_retried(self):
        amd64_elf = bytes.fromhex("7f454c4602010100000000000000000002003e00")
        arm64_elf = bytes.fromhex("7f454c460201010000000000000000000200b700")
        docker = self.archive({"docker/docker": amd64_elf, "docker/dockerd": amd64_elf}, "w:gz")
        checksum = hashlib.sha256(docker).hexdigest()
        downloads = self.host_root / "downloads"
        downloads.mkdir(parents=True)
        (self.host_root / "owner").write_text(str(self.profile), encoding="ascii")
        name = "docker-test.tgz"
        (downloads / f"{checksum}-{name}").write_bytes(docker)
        self.assert_arch_rejected({
            "engine-downloads": f"{checksum} {name} https://example.invalid/{name}\n".encode(),
            "cage.gz": gzip.compress(arm64_elf), "mihomo.gz": gzip.compress(arm64_elf),
        })


if __name__ == "__main__":
    unittest.main()
