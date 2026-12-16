import { isMac as defaultIsMac, primaryModifier, shortcutKey } from "./platform.mjs";

// Decide which global workbench shortcut (if any) owns a keydown event.
// On macOS, Cmd never collides with Linux terminal or guest Ctrl chords.
// On Windows/Linux, primaryModifier is Ctrl, so terminal and remote desktop
// surfaces must receive their own Ctrl+W/D/L/O/T/H/, chords untouched.
export function resolveWorkbenchShortcut(
  event,
  {
    isMac = defaultIsMac,
    inEnvironmentDialog = false,
    inBrowserDialog = false,
    hasDialog = false,
    hasModal = false,
    inDesktopPane = false,
    inTerminal = false,
    hasProjectDialog = false,
    hasRename = false,
    hasCurrentTab = false,
    desktopOpen = false,
    switchTabCount = 0,
  } = {},
) {
  if (inEnvironmentDialog || !primaryModifier(event, !isMac)) return null;
  const key = shortcutKey(event);

  if (inBrowserDialog) {
    return key === "w" && !event.shiftKey ? { type: "close-modal" } : null;
  }
  if (hasDialog) {
    return key === "w" && !event.shiftKey ? { type: "close-dialog" } : null;
  }
  // Remote desktop panes (multi-account DesktopPane, default Claude Desktop,
  // and plugin desktop apps) own their own Ctrl shortcuts on Windows/Linux,
  // including Ctrl+W and Ctrl+, even when hosted inside a management page.
  if (inDesktopPane && !isMac) return null;

  if (key === "," && !event.shiftKey && !hasProjectDialog && !hasRename) {
    return { type: "open-settings" };
  }
  if (hasModal) {
    return key === "w" && !event.shiftKey ? { type: "close-modal" } : null;
  }
  if (inDesktopPane) return null;

  // Standard Windows/Linux tab switching works in both terminal and browser.
  if (!isMac && switchTabCount > 1) {
    if (key === "tab") {
      return { type: "switch-relative", direction: event.shiftKey ? -1 : 1 };
    }
    if (!event.shiftKey && (key === "pageup" || key === "pagedown")) {
      return { type: "switch-relative", direction: key === "pageup" ? -1 : 1 };
    }
  }

  // In a terminal on Windows/Linux, plain Ctrl+W/D/L/O/T/H belong to the shell
  // and CLI apps (Claude Code, vim, bash). Keep Shift-modified and tab-index
  // workbench chords available.
  if (inTerminal && !isMac) {
    if (key === "enter" && event.shiftKey) return { type: "new-terminal" };
    if (key === "w" && event.shiftKey && hasCurrentTab && !desktopOpen) {
      return { type: "close-tab" };
    }
    if (!event.shiftKey && /^[1-9]$/.test(key)) {
      return { type: "switch-index", digit: Number(key) };
    }
    if (event.shiftKey && ["[", "]", "{", "}"].includes(key)) {
      return { type: "switch-relative", direction: ["[", "{"].includes(key) ? -1 : 1 };
    }
    return null;
  }

  if (key === "o") {
    return event.shiftKey ? { type: "show-favorites" } : { type: "open-project" };
  }
  if (key === "t" && !event.shiftKey) return { type: "new-page" };
  if (key === "n" && event.shiftKey) return { type: "new-incognito" };
  if (key === "d" && !event.shiftKey) return { type: "add-favorite" };
  if ((isMac && key === "y" && !event.shiftKey) || (!isMac && key === "h" && !event.shiftKey)) {
    return { type: "show-history" };
  }
  if (key === "enter" && event.shiftKey) return { type: "new-terminal" };
  if (key === "l" && !event.shiftKey) return { type: "focus-address" };
  if (key === "w" && !event.shiftKey && hasCurrentTab && !desktopOpen) {
    return { type: "close-tab" };
  }
  if (!event.shiftKey && /^[1-9]$/.test(key)) {
    return { type: "switch-index", digit: Number(key) };
  }
  if (event.shiftKey && ["[", "]", "{", "}"].includes(key)) {
    return { type: "switch-relative", direction: ["[", "{"].includes(key) ? -1 : 1 };
  }
  return null;
}

// Readline editing sequences are for the shell. Alternate-screen programs
// such as Vim handle the original key combinations themselves.
export function macTerminalEditingInput(event, bufferType, isMac = defaultIsMac) {
  if (!isMac || bufferType !== "normal" || event.type !== "keydown" ||
      event.isComposing || event.keyCode === 229 || event.ctrlKey || event.shiftKey ||
      event.metaKey === event.altKey) return null;
  switch (event.key) {
    case "ArrowLeft": return event.metaKey ? "\x01" : "\x1bb";
    case "ArrowRight": return event.metaKey ? "\x05" : "\x1bf";
    case "Backspace": return event.metaKey ? "\x01\x0b" : "\x1b\x7f";
    default: return null;
  }
}

export function terminalZoomAction(event) {
  const key = (event.key || "").toLowerCase();
  const code = event.code || "";
  if (code === "Minus" || code === "NumpadSubtract" || key === "-" || key === "_") {
    return "out";
  }
  if (code === "Equal" || code === "NumpadAdd" || key === "+" || key === "=") {
    return "in";
  }
  if (code === "Digit0" || code === "Numpad0" || key === "0" || key === ")") {
    return "reset";
  }
  return null;
}
