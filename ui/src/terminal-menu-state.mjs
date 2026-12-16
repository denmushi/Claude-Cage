export function eligibleAutoAccounts(accounts) {
  return Array.isArray(accounts)
    ? accounts.filter((account) => account.enabled && account.status === "ready")
    : [];
}

export function autoSelectionUnavailable(accounts) {
  return Array.isArray(accounts) && eligibleAutoAccounts(accounts).length === 0;
}

export function defaultTerminalAccount(accounts) {
  if (!Array.isArray(accounts)) return "auto";
  if (eligibleAutoAccounts(accounts).length > 0) return "auto";
  return accounts.find((account) => account.status === "ready")?.id || "login";
}

// Mirrors the host rule for `claude --worktree <name>`: a plain local name,
// never a PR/MR URL, #number, option, path, dot, whitespace or shell syntax.
const WORKTREE_NAME = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/;

// Blank is accepted: the host generates a safe name.
export function terminalWorktreeNameValid(name) {
  const value = String(name ?? "").trim();
  return value === "" || WORKTREE_NAME.test(value) && !/^[0-9]+$/.test(value);
}

// The request field: absent when not chosen, "" for a generated name.
export function terminalWorktreeRequest(enabled, name) {
  if (!enabled) return undefined;
  return String(name ?? "").trim();
}

export function reconcileTerminalAccount({ account, accounts, manual }) {
  if (!Array.isArray(accounts)) return account;
  if (!manual) return defaultTerminalAccount(accounts);
  if (account === "login") return "login";
  if (account === "auto") {
    return eligibleAutoAccounts(accounts).length > 0
      ? "auto"
      : defaultTerminalAccount(accounts);
  }
  return accounts.some((item) => item.id === account)
    ? account
    : defaultTerminalAccount(accounts);
}
