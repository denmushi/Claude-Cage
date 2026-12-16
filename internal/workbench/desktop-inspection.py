"""Read only public identity notifications from the local Desktop process."""
import json
import re
import subprocess
from pathlib import Path

identifier = re.compile(r"[0-9a-f]{24}")
home = Path.home()
base = home / ".local/share/desktop-profiles"
# A Desktop opened before the environment's components were updated keeps
# running under the unit name of that time until it is closed.
legacy = "cage-claude-desktop.service"
units = subprocess.check_output([
    "systemctl", "show", "--property=Id,ActiveState,MainPID", "desktop-*.service", legacy
], text=True)
running = {}
for unit in units.strip().split("\n\n"):
    values = dict(line.split("=", 1) for line in unit.splitlines() if "=" in line)
    if values.get("ActiveState") == "active":
        running["desktop-session.service" if values["Id"] == legacy else values["Id"]] = int(values["MainPID"])
result = {}
def inspect(instance, runtime, unit):
    active = unit in running
    result[instance] = {"running": active, "generation": running.get(unit, 0)}
    if active:
        result[instance]["browser_only"] = Path("/run", runtime, "browser-only").is_file()
        try:
            with Path("/run", runtime, "account.json").open() as status:
                observation = json.loads(status.read(4096))
        except (FileNotFoundError, ValueError):
            return
        if isinstance(observation, dict):
            result[instance]["identity"] = observation

if (home / ".config/Claude").is_dir() or "desktop-session.service" in running:
    inspect("default", "desktop-session", "desktop-session.service")
if base.is_dir():
    for folder in base.iterdir():
        if identifier.fullmatch(folder.name) and (folder / "launch.lock").is_file():
            unit = "desktop-" + folder.name
            inspect(folder.name, unit, unit + ".service")
print(json.dumps(result, separators=(",", ":")))
