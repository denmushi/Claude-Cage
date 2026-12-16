import { readFileSync, readdirSync } from "node:fs";
import { isMainModule } from "./is-main-module.mjs";

// Checks that the three desktop shells dispatch the same native bridge
// actions, as listed in desktop/native-actions.json, and that the workbench
// calls no action the manifest lacks. Actions run on every platform unless
// the manifest's "unsupported" names the platform with a reason.
const root = new URL("../", import.meta.url);
const read = path => readFileSync(new URL(path, root), "utf8");
export const manifestPath = "desktop/native-actions.json";
export const shells = {
  macos: { file: "desktop/Cage.swift", start: "switch action {" },
  windows: { file: "desktop/windows/MainWindow.cs", start: 'switch (request.Text("action"))' },
  linux: { file: "desktop/linux/cage-desktop.c", start: 'const char *name = text_member(request, "action");', end: 'reply_error(reply, "未知原生操作。")' },
};

// Blank string contents and line comments, keeping offsets, so braces and
// colons inside them do not count.
const blank = source => source.replace(/"(?:\\.|[^"\\\n])*"|\/\/[^\n]*/g,
  token => token[0] === '"' ? `"${" ".repeat(token.length - 2)}"` : " ".repeat(token.length));

// The case labels directly inside the switch that starts at `start`; nested
// switches sit one brace deeper and are skipped.
function switchCases(source, start) {
  const plain = blank(source);
  let at = plain.indexOf("{", start), depth = 0;
  const names = [];
  for (let i = at; i < plain.length; i++) {
    if (plain[i] === "{") depth++;
    else if (plain[i] === "}" && --depth === 0) return names;
    else if (depth === 1 && plain.startsWith("case", i) && !/\w/.test(plain[i - 1] + plain[i + 4])) {
      const colon = plain.indexOf(":", i);
      names.push(...[...source.slice(i, colon).matchAll(/"(\w+)"/g)].map(m => m[1]));
    }
  }
  return [];
}

export function shellActions(name, source = read(shells[name].file)) {
  const { file, start, end } = shells[name];
  const from = source.indexOf(start);
  if (from < 0) throw new Error(`${file}: dispatch start not found (${start}); update shells in scripts/check-native-actions.mjs`);
  if (!end) return switchCases(source, from);
  const to = source.indexOf(end, from);
  if (to < 0) throw new Error(`${file}: dispatch end not found (${end}); update shells in scripts/check-native-actions.mjs`);
  return [...source.slice(from, to).matchAll(/strcmp\(name,\s*"(\w+)"\)/g)].map(m => m[1]);
}

export function uiActions(dir = new URL("ui/src/", root)) {
  const found = new Map();
  for (const entry of readdirSync(dir, { recursive: true })) {
    if (!/\.(?:m?js|jsx)$/.test(entry) || /\.test\./.test(entry)) continue;
    for (const m of readFileSync(new URL(entry, dir), "utf8").matchAll(/\bnative\(\s*["'`](\w+)["'`]/g))
      found.set(m[1], found.get(m[1]) ?? `ui/src/${entry}`);
  }
  return found;
}

export function loadManifest(text = read(manifestPath)) {
  const { actions, unsupported = {} } = JSON.parse(text);
  return { actions: new Set(actions), unsupported };
}

export function check({ manifest = loadManifest(), sources = {}, ui = uiActions() } = {}) {
  const errors = [];
  const { actions, unsupported } = manifest;
  for (const [action, platforms] of Object.entries(unsupported)) {
    if (!actions.has(action)) errors.push(`${manifestPath}: unsupported.${action} names an action not in "actions"`);
    for (const [platform, reason] of Object.entries(platforms)) {
      if (!shells[platform]) errors.push(`${manifestPath}: unsupported.${action}.${platform} is not one of ${Object.keys(shells)}`);
      if (typeof reason !== "string" || !reason.trim()) errors.push(`${manifestPath}: unsupported.${action}.${platform} needs a one-line reason`);
    }
  }
  const counts = {};
  for (const [platform, { file }] of Object.entries(shells)) {
    const found = new Set(shellActions(platform, sources[platform]));
    counts[platform] = found.size;
    // A broken extractor must fail loudly, not report every action missing or none.
    if (found.size < actions.size / 2) {
      errors.push(`${file}: found only ${found.size} dispatched actions; the extractor in scripts/check-native-actions.mjs no longer matches this file`);
      continue;
    }
    for (const action of found) {
      if (!actions.has(action)) errors.push(`${file}: dispatches "${action}", which ${manifestPath} does not list; add it there (with "unsupported" entries for platforms that lack it)`);
      else if (unsupported[action]?.[platform]) errors.push(`${file}: dispatches "${action}", but ${manifestPath} marks it unsupported on ${platform}; remove that exception`);
    }
    for (const action of actions) {
      if (!found.has(action) && !unsupported[action]?.[platform])
        errors.push(`${file}: does not dispatch "${action}"; implement it, or mark it unsupported on ${platform} in ${manifestPath} with a reason`);
    }
  }
  if (ui.size < 10) errors.push(`ui/src: found only ${ui.size} native("…") calls; the extractor in scripts/check-native-actions.mjs no longer matches`);
  for (const [action, file] of ui) {
    if (!actions.has(action)) errors.push(`${file}: calls native("${action}"), which ${manifestPath} does not list; add it there and to each shell`);
  }
  return { errors, counts, ui: ui.size };
}

if (isMainModule(import.meta.url)) {
  const { errors, counts, ui } = check();
  if (errors.length) {
    console.error(errors.join("\n"));
    process.exit(1);
  }
  console.log(`Native actions match ${manifestPath}: ${Object.entries(counts).map(([p, n]) => `${p} ${n}`).join(", ")}; ui calls ${ui}.`);
}
