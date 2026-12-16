import { openSync, closeSync, readFileSync, writeFileSync, renameSync, rmSync } from "node:fs";
import { randomUUID } from "node:crypto";

// Rechecks repeat this operation. Leave an already saved homepage alone;
// publish a changed one only after the complete JSON has been written.
export function saveHomepage(file, url) {
  const data = JSON.stringify({ url });
  try {
    if (readFileSync(file, "utf8") === data) return;
  } catch (error) {
    if (error.code !== "ENOENT") throw error;
  }
  const tmp = file + "." + randomUUID() + ".tmp";
  const fd = openSync(tmp, "wx", 0o600);
  try {
    try { writeFileSync(fd, data); } finally { closeSync(fd); }
    renameSync(tmp, file);
  } finally { rmSync(tmp, { force: true }); }
}
