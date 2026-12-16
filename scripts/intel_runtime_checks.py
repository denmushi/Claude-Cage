"""Checks run while packaging the Intel Mac runtime, before it is published.

The functions take parsed paths and install names so they can be exercised
without macOS tools; package-intel-macos-runtime.py supplies otool output."""
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

SYSTEM_PREFIXES = ("/System/", "/usr/lib/")
# Built from pinned source by build-intel-macos-runtime.sh into
# _output/intel-runtime/dependencies. A copy from Homebrew or another host
# prefix would bring that host's PCRE2 with it.
PRIVATE_LIBRARY = re.compile(r"^lib(glib|gobject|gmodule|gio|gthread)-2\.0[.-]")
# PCRE2 is linked statically into the private GLib (#1673); a shared
# libpcre2 in the runtime means GLib and PCRE2 can disagree at load time.
STATIC_ONLY_LIBRARY = re.compile(r"^libpcre2-")
# What the launcher runs: internal/host/runtime_darwin_amd64.go prepends
# runtime/bin to PATH and sets no DYLD_ variables; Lima then runs these by
# name. (expected first line of --version)
SMOKE_COMMANDS = (
    ("qemu-img", re.compile(r"^qemu-img version 11\.1\.3\b")),
    ("qemu-system-x86_64", re.compile(r"^QEMU emulator version 11\.1\.3\b")),
)


def check_closure(sources, cache):
    """Refuse dynamic libraries that must not come from the build host."""
    private = (Path(cache) / "dependencies").resolve()
    for source in map(Path, sources):
        if STATIC_ONLY_LIBRARY.match(source.name):
            raise RuntimeError(f"PCRE2 must be linked statically into GLib, not bundled as {source}")
        if PRIVATE_LIBRARY.match(source.name) and not source.resolve().is_relative_to(private):
            raise RuntimeError(f"{source.name} must come from the private GLib build in {private}, not {source}")


def check_relocated(runtime, references):
    """Every non-system install name must resolve inside runtime/lib.

    references maps each packaged file to the install names it carries after
    install_name_tool (otool -L, including a dylib's own id)."""
    lib = Path(runtime) / "lib"
    for target, names in references.items():
        target = Path(target)
        prefix = "@executable_path/../lib/" if target.parent.name == "bin" else "@loader_path/"
        for name in names:
            if name.startswith(SYSTEM_PREFIXES):
                continue
            leaf = name[len(prefix):]
            if not name.startswith(prefix) or not leaf or "/" in leaf or not (lib / leaf).is_file():
                raise RuntimeError(f"{target.name} loads {name}, which is not a library in the runtime")


def launcher_environment(runtime, base=None):
    env = {k: v for k, v in (os.environ if base is None else base).items() if not k.startswith("DYLD_")}
    # Only the bundled bin directory ahead of the system tools: no Homebrew
    # or build prefix can stand in for a bundled executable.
    env["PATH"] = os.pathsep.join([str(Path(runtime) / "bin"), "/usr/bin", "/bin", "/usr/sbin", "/sbin"])
    return env


def smoke_test(runtime, base=None, timeout=120):
    """Run the bundled executables from the packaged layout so dyld errors
    (such as a missing PCRE2 symbol) fail the build, not the first VM start."""
    runtime = Path(runtime)
    env = launcher_environment(runtime, base)
    with tempfile.TemporaryDirectory(prefix="cage-runtime-smoke-") as cwd:
        for name, expected in SMOKE_COMMANDS:
            bundled = runtime / "bin" / name
            found = shutil.which(name, path=env["PATH"])
            if found is None or Path(found).resolve() != bundled.resolve():
                raise RuntimeError(f"{name} on the launcher PATH is {found}, not the bundled {bundled}")
            try:
                result = subprocess.run([found, "--version"], env=env, cwd=cwd, capture_output=True,
                                        text=True, timeout=timeout)
            except subprocess.TimeoutExpired as error:
                raise RuntimeError(f"Bundled {name} --version did not finish in {timeout} s") from error
            first = (result.stdout.splitlines() or [""])[0]
            if result.returncode != 0 or not expected.match(first):
                raise RuntimeError(f"Bundled {name} --version failed (exit {result.returncode}):\n"
                                   f"{result.stdout}{result.stderr}".rstrip())
