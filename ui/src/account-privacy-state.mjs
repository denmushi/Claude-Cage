// Display rules for the "hide Claude account names" preference. They are kept
// free of React so the masking can be tested directly; account-privacy.jsx
// holds the stored preference and its bindings.
import { desktopTitle } from "./account-desktop-state.mjs";

export function accountCaption(profile, hidden, tr) {
  const number = profile.number ? "#" + String(profile.number).padStart(2, "0") : "";
  if (hidden) return number || tr("Claude 账号");
  return [number, profile.label || profile.email].filter(Boolean).join(" ");
}

// A masked Desktop keeps a reference to the stored entry, so an action started
// from the masked list never writes the placeholder name into pane state.
export function anonymousDesktop(account, tr) {
  const original = originalDesktop(account);
  return { ...original, original, masked: true, label: original.id === "default" ? tr("默认 Desktop") : tr("Claude 账号") };
}

export const originalDesktop = (account) => account?.original || account;

// Rows draw the number inside a small monitor icon. Masked rows repeat it in
// the text, because the generic name alone does not tell instances apart.
export const desktopRowLabel = (account) => account.masked ? desktopTitle(account) : account.label;

// The Desktop rename dialog shows the stored name in its input, so it is not
// rendered once names are hidden. Tab, session and project renames are not
// affected. The caller also uses this while rendering, so the hiding render
// never commits the dialog.
export const renameAfterPrivacyChange = (rename, hidden) => hidden && rename?.desktop ? null : rename;

// Confirmation dialogs that name an account carry a masked title as well. The
// dialog picks one while rendering, so an open dialog follows the switch.
export const dialogTitle = (dialog, hidden) => hidden && dialog?.privateTitle ? dialog.privateTitle : dialog?.title;

const EMAIL = /[\p{L}\p{N}._%+-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)+/gu;
const escape = (text) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

// Messages from the controller, the guest and the network are not guaranteed
// to leave out names. While names are hidden, each known name, email, command
// name, organization, Cage ID and Desktop name is replaced with the masked
// caption, and any other email address with a generic name. The rest of the
// message, including that an operation failed, stays as it is.
export function accountRedactor({ accounts, detected, desktops, values } = {}, tr) {
  const masks = new Map();
  const add = (value, mask) => {
    const text = typeof value === "string" ? value.trim() : "";
    if (text && text !== mask && !masks.has(text)) masks.set(text, mask);
  };
  for (const account of accounts || []) {
    const mask = accountCaption(account, true, tr);
    for (const value of [account.label, account.email, account.name, account.organization]) add(value, mask);
    if (typeof account.id === "string" && account.id.length >= 8) add(account.id, mask);
  }
  for (const value of [detected?.email, detected?.organization]) add(value, tr("普通终端账号"));
  for (const item of desktops || []) {
    const desktop = originalDesktop(item);
    const builtIn = desktop?.label === "默认 Desktop" || desktop?.label === tr("默认 Desktop");
    if (desktop && !builtIn) add(desktop.label, anonymousDesktop(desktop, tr).label);
  }
  for (const [value, mask] of values || []) add(value, mask);
  // Match whole addresses before aliases, in one pass over the original text.
  // Otherwise an alias like "example" breaks user@example.com before the
  // address can be recognized, or a short name can rewrite "failed".
  const names = [...masks.keys()].sort((a, b) => b.length - a.length).map(name =>
    /^\w+$/.test(name) ? `\\b${name}\\b` : escape(name));
  const sensitive = new RegExp([EMAIL.source, ...names].join("|"), "gu");
  const emailMask = tr("Claude 账号");
  return (text) => {
    if (text === undefined || text === null || text === "") return text;
    return String(text).replace(sensitive, match => masks.get(match) ?? emailMask);
  };
}

export const showText = (text) => text;
