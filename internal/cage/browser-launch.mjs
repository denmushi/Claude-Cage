import { accessSync, closeSync, constants, fstatSync, lstatSync, openSync, readlinkSync, readSync } from "node:fs";
import { dirname, isAbsolute, join, relative, resolve, sep } from "node:path";

export const defaultBrowserExecutable = "/usr/bin/chromium";
const overrideFile = "/etc/workbench/browser-executable";
const maxPathBytes = 4096;

function trusted(info, owner) {
  return info.uid === owner && !(info.mode & 0o022);
}

// A writable parent lets another account replace an otherwise protected file.
function checkParents(path, root, owner) {
  let dir = root;
  for (const part of relative(root, dirname(path)).split(sep)) {
    if (part === "..") throw new Error("outside the trusted root");
    dir = join(dir, part);
    const info = lstatSync(dir);
    if (!info.isDirectory() || !trusted(info, owner)) throw new Error("untrusted directory");
  }
}

function checkedExecutable(path, root, owner) {
  // Follow administrator-owned alternatives, validating each link and its
  // parents. Pass the resolved executable to spawn, never the original link.
  for (let links = 0; links <= 40; links++) {
    checkParents(path, root, owner);
    const info = lstatSync(path);
    if (info.isSymbolicLink() && info.uid === owner) {
      path = resolve(dirname(path), readlinkSync(path));
      continue;
    }
    if (!info.isFile() || !trusted(info, owner)) throw new Error("untrusted executable");
    accessSync(path, constants.X_OK);
    return path;
  }
  throw new Error("too many links");
}

export function resolveBrowserExecutable({ file = overrideFile, root = "/", owner = 0, warn = console.warn } = {}) {
  let fd;
  try {
    // The guest administrator controls the override. Reject special files and
    // links before reading so a malformed configuration cannot hang startup.
    checkParents(file, root, owner);
    fd = openSync(file, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
    const info = fstatSync(fd);
    if (!info.isFile() || !trusted(info, owner) || info.size > maxPathBytes) {
      throw new Error("untrusted browser executable configuration");
    }
    const bytes = Buffer.alloc(maxPathBytes + 1);
    const length = readSync(fd, bytes, 0, bytes.length, 0);
    if (length !== info.size) throw new Error("incomplete browser executable path");
    const path = new TextDecoder("utf-8", { fatal: true }).decode(bytes.subarray(0, length)).replace(/\r?\n$/, "");
    if (!isAbsolute(path) || resolve(path) !== path || /[\x00-\x1f\x7f]/.test(path)) {
      throw new Error("browser executable must be a single absolute path");
    }
    return checkedExecutable(path, root, owner);
  } catch (error) {
    if (fd !== undefined || error.code !== "ENOENT") {
      warn("Configured browser executable is unavailable. Using the installed Chromium.");
    }
    return defaultBrowserExecutable;
  } finally {
    if (fd !== undefined) closeSync(fd);
  }
}

// The controller and all phone sessions share one selection. An attempt owns
// its child until the normal control pipe replies, including cleanup on error.
export function browserLauncher(select = resolveBrowserExecutable, warn = console.warn) {
  let binary;
  return async (start, signal) => {
    signal?.throwIfAborted();
    // A phone can start long after the desktop. Recheck trust immediately
    // before spawn and never switch to a new override mid-session.
    if (binary !== defaultBrowserExecutable) {
      const checked = select();
      binary = binary && binary !== checked ? defaultBrowserExecutable : checked;
    }
    const selected = binary;
    try {
      return await start(selected);
    } catch (error) {
      if (selected === defaultBrowserExecutable || signal?.aborted) throw error;
      if (binary !== defaultBrowserExecutable)
        warn("Configured browser failed to start. Using the installed Chromium.");
      binary = defaultBrowserExecutable;
      return start(binary);
    }
  };
}

// An administrator's wrapper may start Chromium as a subprocess. Keep the
// attempt in its own process group so a failed handshake leaves no profile
// owner behind when the installed browser starts.
export function separateBrowserGroup(binary) {
  return binary !== defaultBrowserExecutable && process.platform !== "win32";
}

export async function stopFailedBrowser(child, detached) {
  if (!child.pid) return;
  const stop = signal => {
    try {
      if (detached) process.kill(-child.pid, signal);
      else child.kill(signal);
    } catch (error) {
      if (error.code !== "ESRCH") throw error;
    }
  };
  if (child.exitCode === null && child.signalCode === null) {
    const exited = new Promise(resolve => child.once("exit", resolve));
    stop("SIGTERM");
    const force = setTimeout(() => stop("SIGKILL"), 1500);
    try { await exited; } finally { clearTimeout(force); }
  }
  if (detached) stop("SIGKILL");
  for (const pipe of child.stdio.slice(3)) pipe?.destroy();
}
