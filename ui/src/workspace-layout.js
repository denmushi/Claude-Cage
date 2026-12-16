import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { clientStorageKey } from "./client-context.mjs";
import { focusTab } from "./workspace-state.mjs";
import { reconcileSplits, removeTerminalPanes } from "./terminal-splits.mjs";
import { applyTerminalLayoutChanges, changeTerminalLayoutState, createTerminalLayoutState, decodeStoredTerminalLayout, encodeStoredTerminalLayout,
  failTerminalLayoutStorage, reconcileTerminalLayout, rebaseTerminalLayoutState, terminalLayoutView, terminalPaneIDs } from "./workspace-layout-state.mjs";
import { transactPreference } from "./preference-store.mjs";

function activeLayoutKey(scope) {
  return `${clientStorageKey("cage-active")}:${encodeURIComponent(scope)}`;
}

export function savedLayoutTab(scope, tabs) {
  try {
    const id = localStorage.getItem(activeLayoutKey(scope));
    return tabs.some(tab => tab.id === id && !tab.incognito) ? id : "";
  } catch {
    return "";
  }
}

function storedPaneIDs(groups) {
  const ids = new Set();
  const visit = node => {
    if (typeof node === "string") ids.add(node);
    else { visit(node.first); visit(node.second); }
  };
  for (const group of groups) visit(group);
  return ids;
}

export function useWorkspaceLayout({ tabs, scope, tabsScope, ready }) {
  const activeKey = clientStorageKey("cage-active");
  const groupsKey = `${clientStorageKey("cage-terminal-splits")}:${encodeURIComponent(scope)}`;
  const [layout, setLayout] = useState(() => {
    try { return { active: localStorage.getItem(activeKey) || "" }; }
    catch { return { active: "" }; }
  });
  const [terminalState, setTerminalState] = useState(createTerminalLayoutState);
  const active = layout.active;
  const { groups: rawGroups, restored, canEdit, canReconcile, canPersist } = terminalLayoutView(terminalState, scope, tabsScope);
  const available = useMemo(()=>terminalPaneIDs(tabs),[tabs]);
  // Never render panes absent from this window, but retain unknown IDs in the
  // persisted tree: a different window may have a newer terminal catalog.
  const terminalGroups = useMemo(()=>reconcileSplits(rawGroups,available),[rawGroups,available]);
  const ownership = useRef(null);
  if (ownership.current?.scope !== scope) ownership.current = { scope, saving:false, known:null };
  const visit = ownership.current;
  visit.tabsScope = tabsScope;
  const setTerminalGroups = useCallback((update,force=false) => {
    if (ownership.current !== visit || visit.tabsScope !== tabsScope) return;
    setTerminalState(previous => ownership.current === visit
      ? changeTerminalLayoutState(previous, scope, update, tabsScope, force) : previous);
  }, [scope, tabsScope, visit]);
  const layoutRef = useRef(layout), activeRef = useRef(active), terminalGroupsRef = useRef(terminalGroups);
  layoutRef.current = layout;
  activeRef.current = active;
  terminalGroupsRef.current = terminalGroups;
  const setActive = useCallback(id => setLayout(previous => focusTab(previous, id)), []);
  const rememberActive = useCallback(id => {
    if (scope && tabsScope !== scope) return;
    try {
      localStorage.setItem(activeKey, id);
      if (scope) localStorage.setItem(activeLayoutKey(scope), id);
    }
    catch { /* Workbench navigation still works when storage is unavailable. */ }
  }, [activeKey, scope, tabsScope]);

  useEffect(() => {
    if (ownership.current === visit) setTerminalState(previous => previous.scope === scope ? previous : createTerminalLayoutState());
  }, [scope,visit]);

  // Wait for the authoritative terminal list, rather than treating the
  // temporary empty list during startup as a set of closed panes.
  const snapshotReady = Boolean(scope && ready && tabsScope === scope);
  const reload = useCallback(() => {
    if (!scope || (!snapshotReady && !restored) || ownership.current !== visit || visit.saving) return;
    try {
      const recovered = decodeStoredTerminalLayout(localStorage.getItem(groupsKey),scope);
      setTerminalState(previous => ownership.current === visit ? rebaseTerminalLayoutState(previous,scope,recovered) : previous);
    } catch {
      setTerminalState(previous => ownership.current === visit ? failTerminalLayoutStorage(previous,scope) : previous);
    }
  }, [snapshotReady, restored, scope, groupsKey, visit]);
  useEffect(() => {
    if (!scope || (!snapshotReady && !restored)) return;
    if (!restored) reload();
    const synchronized = event => { if (event.key === groupsKey || event.key === null) reload(); };
    window.addEventListener("storage",synchronized);
    window.addEventListener("focus",reload);
    return ()=>{window.removeEventListener("storage",synchronized);window.removeEventListener("focus",reload);};
  }, [snapshotReady, restored, scope, groupsKey, reload]);

  useEffect(() => {
    if (!canEdit || ownership.current !== visit) return;
    const previousIDs = visit.known;
    if (!previousIDs) {
      visit.known = new Set(available);
      return;
    }
    // The first hydrated tree may name panes this window has not seen yet.
    // Give them one catalog cycle before treating them as closed, so a peer
    // window's newer write is not deleted during recovery.
    if (restored && !visit.hydrated) {
      visit.hydrated = true;
      visit.known = new Set([...previousIDs, ...storedPaneIDs(rawGroups)]);
      return;
    }
    visit.known = available;
    // Only remove IDs that disappeared from a catalog owned by this visit.
    // Merely not knowing a pane yet is not evidence it was closed.
    const closed = new Set([...previousIDs].filter(id=>!available.has(id)));
    if (closed.size) setTerminalGroups(previous=>removeTerminalPanes(previous,closed),true);
    if (canReconcile) {
      const next = reconcileTerminalLayout(rawGroups,available,layout);
      if (next.neighbor) setLayout(previous => previous.active === active ? { active: next.neighbor } : previous);
    }
  }, [available, rawGroups, layout, active, canEdit, canReconcile, restored, setTerminalGroups, visit]);

  useEffect(() => {
    const batch = terminalState.pending;
    if (!canPersist || !batch.length || ownership.current !== visit || visit.saving) return;
    visit.saving = true;
    let committed;
    void transactPreference({key:groupsKey,scope,decode:decodeStoredTerminalLayout,encode:encodeStoredTerminalLayout,
      isCurrent:()=>ownership.current===visit && visit.tabsScope===scope,
      transform:current=>(committed=applyTerminalLayoutChanges(current,batch)),
    }).then(result=>{
      visit.saving=false;
      if (ownership.current !== visit) return;
      if (!result.ok) {
        setTerminalState(previous=>ownership.current===visit ? failTerminalLayoutStorage(previous,scope) : previous);
        return;
      }
      // A peer may have committed since our write. Rebase remaining optimistic
      // edits on the newest value, dropping only the acknowledged batch.
      let latest=committed,storageError=false;
      try { latest=decodeStoredTerminalLayout(localStorage.getItem(groupsKey),scope); }
      catch {storageError=true;}
      setTerminalState(previous=>ownership.current===visit && previous.pending[0]===batch[0]
        ? rebaseTerminalLayoutState(previous,scope,latest,batch.length,storageError) : previous);
    });
  }, [canPersist, scope, groupsKey, terminalState.pending, visit]);

  return { layout, active, setLayout, setActive, layoutRef, activeRef, terminalGroups,
    setTerminalGroups, terminalGroupsRef, rememberActive, canEditTerminalLayout: canEdit,
    layoutStorageError:terminalState.scope===scope && terminalState.storageError, retryLayoutStorage:reload };
}
