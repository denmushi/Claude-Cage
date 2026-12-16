export const isWindows = /Win/i.test(globalThis.navigator?.platform || "");
export const isMac = /Mac/i.test(globalThis.navigator?.platform || "");
export const isLinux = /^Linux\b/i.test(globalThis.navigator?.platform || "") &&
  !/Android|CrOS/i.test(globalThis.navigator?.userAgent || "");
export const usesControl = !isMac;
export const primaryModifier = (event, control = usesControl) =>
  control ? event.ctrlKey && !event.altKey && !event.metaKey : event.metaKey;
export const terminalModifier = (event, control = usesControl) =>
  control ? primaryModifier(event, true) && event.shiftKey : event.metaKey;
export function shortcutKey(event, code = event.code) {
  const key = (event.key || "").toLowerCase();
  if (event.isComposing || !/^[^\x00-\x7f]$/u.test(key)) return key;
  if (/^Key[A-Z]$/.test(code)) return code[3].toLowerCase();
  if (code === "Comma") return ",";
  if (code === "BracketLeft") return "[";
  if (code === "BracketRight") return "]";
  return key;
}
export function shortcut(mac, control = usesControl) {
  return control
    ? mac.replaceAll("⌘", "Ctrl+").replaceAll("⇧", "Shift+").replaceAll("↵", "Enter")
    : mac;
}
