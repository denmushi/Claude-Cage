import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const buildGuest = fileURLToPath(new URL("./build-guest.sh", import.meta.url));

// The commands that actually run inside the guest during identity-cleanup.
// Running the whole heredoc would truncate host logs and machine-id.
function cleanupStopScript() {
  const text = readFileSync(buildGuest, "utf8");
  const marker = "<<'GUEST'\n";
  const start = text.indexOf(marker);
  assert.notEqual(start, -1, "identity-cleanup heredoc missing");
  const bodyStart = start + marker.length;
  const end = text.indexOf("\nGUEST\n", bodyStart);
  assert.notEqual(end, -1, "identity-cleanup heredoc not closed");
  const lines = text.slice(bodyStart, end).split("\n").map(line => line.trim()).filter(line =>
    line.startsWith("systemctl stop ") || line.startsWith("if systemctl is-active "));
  assert.ok(lines.some(line => line.includes("audio-output.socket") && line.includes("audio-output.service")),
    "cleanup must stop the running audio units");
  assert.ok(lines.some(line => /\bssh\b/.test(line) && line.startsWith("systemctl stop ")),
    "cleanup must still stop ssh");
  return `set -eu\n${lines.join("\n")}\necho continued\n`;
}

// systemd: stopping a unit that is not loaded exits 5 and names the unit.
const systemctlStub = `#!/bin/sh
printf '%s\\n' "$*" >> "$LOG"
cmd=$1
shift
case "$cmd" in
  stop)
    code=0
    for unit in "$@"; do
      case "$unit" in
        audio-output.socket|audio-output.service)
          if [ "$MODE" = active ]; then continue; fi
          echo "Failed to stop $unit: Unit $unit not loaded." >&2
          if [ "$MODE" = hard ]; then exit 1; fi
          code=5
          ;;
        ssh)
          if [ "$MODE" = ssh-fail ]; then exit 1; fi
          ;;
      esac
    done
    exit "$code"
    ;;
  is-active)
    if [ "$MODE" = active ]; then exit 0; fi
    exit 3
    ;;
  *)
    echo "unexpected systemctl $cmd" >&2
    exit 99
    ;;
esac
`;

function runStops(mode) {
  const dir = mkdtempSync(join(tmpdir(), "cage-identity-cleanup-"));
  try {
    const log = join(dir, "calls");
    writeFileSync(join(dir, "systemctl"), systemctlStub, { mode: 0o755 });
    const result = spawnSync("sh", ["-c", cleanupStopScript()], {
      encoding: "utf8",
      env: { ...process.env, PATH: `${dir}:${process.env.PATH ?? ""}`, LOG: log, MODE: mode },
    });
    return {
      status: result.status,
      stdout: result.stdout ?? "",
      stderr: result.stderr ?? "",
      log: readFileSync(log, "utf8"),
    };
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

test("unloaded audio-output units (systemctl exit 5) do not abort identity cleanup", () => {
  const result = runStops("missing");
  assert.equal(result.status, 0, `stderr:\n${result.stderr}\ncalls:\n${result.log}`);
  assert.match(result.stdout, /^continued\n/);
  assert.match(result.stderr, /Unit audio-output\.socket not loaded/);
  assert.match(result.stderr, /Unit audio-output\.service not loaded/);
  assert.match(result.log, /stop ssh\b/);
  assert.match(result.log, /audio-output\.socket/);
  assert.match(result.log, /audio-output\.service/);
});

test("a stop failure other than exit 5 still aborts identity cleanup", () => {
  const result = runStops("hard");
  assert.notEqual(result.status, 0);
  assert.doesNotMatch(result.stdout, /continued/);
});

test("ssh failing to stop still aborts identity cleanup", () => {
  const result = runStops("ssh-fail");
  assert.notEqual(result.status, 0);
  assert.doesNotMatch(result.stdout, /continued/);
  assert.match(result.log, /stop ssh\b/);
});

test("a unit that stays active still aborts identity cleanup", () => {
  const result = runStops("active");
  assert.notEqual(result.status, 0);
  assert.doesNotMatch(result.stdout, /continued/);
});
