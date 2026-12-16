import { adjacentTerminal, containsPane, reconcileSplits } from "./terminal-splits.mjs";

export function terminalLayoutScope(status, namespace = "") {
  const directory = status?.environment_identity_directory || status?.environment_directory;
  return directory ? JSON.stringify([namespace, directory]) : "";
}
export const terminalPaneIDs = tabs => new Set(tabs.filter(tab => tab.kind === "terminal" && !tab.incognito).map(tab => tab.id));

const emptyGroups = Object.freeze([]);

export function createTerminalLayoutState() {
  return { scope: "", groups: emptyGroups, restored: false, pending: emptyGroups, storageError: false };
}

// A known environment switch retires the in-memory owner. Returning to that
// environment later must hydrate its preferences again, not prune them against
// a partially populated local catalog from the new visit.
export function retireOtherTerminalLayout(state, scope) {
  return scope && state.scope && state.scope !== scope ? createTerminalLayoutState() : state;
}

export function canPlaceTerminalSplit(tabs, target, pane, pendingPane = "") {
  const available = terminalPaneIDs(tabs);
  return Boolean(pane) && target !== pane && available.has(target) && (available.has(pane) || pane === pendingPane);
}

// Readiness gates the first hydration, not editing an already-known layout.
// Keep the layout and its owner together so a new scope cannot inherit groups.
export function terminalLayoutView(state, scope, tabsScope = scope) {
  const owned = state.scope === scope;
  const restored = !scope || (owned && state.restored);
  const canEdit = !scope || tabsScope === scope;
  return {
    groups: owned && canEdit ? state.groups : emptyGroups,
    restored,
    canEdit,
    canReconcile: canEdit && (restored || (owned && state.pending.length > 0)),
    canPersist: Boolean(canEdit && scope && restored && !state.storageError),
  };
}

export function changeTerminalLayoutState(state, scope, update, tabsScope = scope, force = false) {
  // Status can announce a new environment before its terminal catalog arrives.
  // Never mark that environment edited using panes from the old catalog.
  if (scope && tabsScope !== scope) return state;
  const owned = state.scope === scope;
  const previous = owned ? state.groups : emptyGroups;
  // Keep the operation, not a stale snapshot. It can be replayed on a newer
  // storage value or the first recovered layout without losing other groups.
  const groups = update(previous);
  if (owned && groups === previous && !force) return state;
  return { scope, groups, restored: owned && state.restored,
    pending: scope ? [...(owned ? state.pending : emptyGroups), update] : emptyGroups,
    storageError: owned && state.storageError };
}

export const applyTerminalLayoutChanges = (groups, pending) => pending.reduce((value, change) => change(value), groups);

export function restoreTerminalLayoutState(state, scope, recovered) {
  if (state.scope === scope && state.restored) return state;
  return rebaseTerminalLayoutState(state, scope, recovered);
}

export function rebaseTerminalLayoutState(state, scope, recovered, committed = 0, storageError = false) {
  const pending = state.scope === scope ? state.pending.slice(committed) : emptyGroups;
  return { scope, groups: applyTerminalLayoutChanges(recovered, pending), restored: true, pending, storageError };
}

export function failTerminalLayoutStorage(state, scope) {
  if (state.scope === scope && state.storageError) return state;
  return { ...(state.scope === scope ? state : createTerminalLayoutState()), scope, storageError: true };
}

export function reconcileTerminalLayout(groups, available, layout) {
  const next = reconcileSplits(groups, available);
  let neighbor = "";
  if (next !== groups && !layout.other && !available.has(layout.active)) {
    const group = groups.find(tree => containsPane(tree, layout.active));
    neighbor = group ? adjacentTerminal(group, layout.active, available) : "";
  }
  return { groups: next, neighbor };
}

// Layout recovery accepts only existing terminal panes, never commands or
// new sessions. Bound the amount of data read from local preferences.
const maxSnapshotBytes = 65536;
const maxNodes = 256;
const maxDepth = 24;

function validatedGroups(groups, available) {
  if (!Array.isArray(groups)) return [];
  const panes = new Set(), dividers = new Set();
  let remaining = maxNodes;
  const visit = (node, depth) => {
    if (remaining-- <= 0 || depth > maxDepth) return null;
    if (typeof node === "string") {
      if (!node.startsWith("terminal:") || !available.has(node) || panes.has(node)) return null;
      panes.add(node);
      return node;
    }
    if (!node || typeof node !== "object" || Array.isArray(node) ||
      typeof node.id !== "string" || !node.id || node.id.length > 128 || dividers.has(node.id) ||
      !["x", "y"].includes(node.axis) || !Number.isFinite(node.ratio) || node.ratio < 0 || node.ratio > 1) return null;
    dividers.add(node.id);
    const first = visit(node.first, depth + 1), second = visit(node.second, depth + 1);
    return first && second ? { id: node.id, axis: node.axis, ratio: node.ratio, first, second } : first || second;
  };
  const result = [];
  for (const group of groups) {
    if (remaining <= 0) break;
    const tree = visit(group, 0);
    if (tree && typeof tree !== "string") result.push(tree);
  }
  return result;
}

// Persistence validates the complete stored tree without filtering against a
// window's potentially older catalog. Invalid data is not an empty layout.
function strictStoredGroups(groups) {
  if (!Array.isArray(groups)) throw new Error("storage");
  const panes = new Set(), dividers = new Set();
  let remaining = maxNodes;
  const visit = (node, depth) => {
    if (remaining-- <= 0 || depth > maxDepth) throw new Error("storage");
    if (typeof node === "string") {
      if (!node.startsWith("terminal:") || node.length <= 9 || panes.has(node)) throw new Error("storage");
      panes.add(node); return node;
    }
    if (!node || typeof node !== "object" || Array.isArray(node) ||
      typeof node.id !== "string" || !node.id || node.id.length > 128 || dividers.has(node.id) ||
      !["x", "y"].includes(node.axis) || !Number.isFinite(node.ratio) || node.ratio < 0 || node.ratio > 1) throw new Error("storage");
    dividers.add(node.id);
    return { id:node.id, axis:node.axis, ratio:node.ratio, first:visit(node.first,depth+1), second:visit(node.second,depth+1) };
  };
  return groups.map(group=>{
    if (typeof group === "string") throw new Error("storage");
    return visit(group,0);
  });
}

export function decodeStoredTerminalLayout(raw, scope) {
  if (!scope) throw new Error("storage");
  if (raw === null) return [];
  if (typeof raw !== "string" || raw.length > maxSnapshotBytes) throw new Error("storage");
  const value = JSON.parse(raw);
  if (value?.version !== 1 || value.scope !== scope) throw new Error("storage");
  return strictStoredGroups(value.groups);
}

export function encodeStoredTerminalLayout(scope, groups) {
  if (!scope) throw new Error("storage");
  const raw = JSON.stringify({ version:1, scope, groups:strictStoredGroups(groups) });
  if (raw.length > maxSnapshotBytes) throw new Error("storage");
  return raw;
}

export function decodeTerminalLayout(raw, scope, tabs) {
  if (!scope || typeof raw !== "string" || raw.length > maxSnapshotBytes) return [];
  try {
    const value = JSON.parse(raw);
    if (value?.version !== 1 || value.scope !== scope) return [];
    return validatedGroups(value.groups, terminalPaneIDs(tabs));
  } catch { return []; }
}

export function encodeTerminalLayout(scope, groups, tabs) {
  return JSON.stringify({ version: 1, scope, groups: validatedGroups(groups, terminalPaneIDs(tabs)) });
}
