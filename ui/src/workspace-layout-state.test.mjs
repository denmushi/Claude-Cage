import assert from "node:assert/strict";
import test from "node:test";
import { applyTerminalLayoutChanges, canPlaceTerminalSplit, changeTerminalLayoutState, createTerminalLayoutState, decodeTerminalLayout, encodeTerminalLayout, reconcileTerminalLayout,
  decodeStoredTerminalLayout, encodeStoredTerminalLayout, failTerminalLayoutStorage, rebaseTerminalLayoutState,
  restoreTerminalLayoutState, retireOtherTerminalLayout, terminalLayoutScope, terminalLayoutView, terminalPaneIDs } from "./workspace-layout-state.mjs";
import { splitTerminal, resizeTerminalSplit, removeTerminalPanes } from "./terminal-splits.mjs";

const a = "terminal:a", b = "terminal:b", c = "terminal:c";
const tabs = [a, b, c].map(id => ({ id, kind: "terminal" }));
const scope = terminalLayoutScope({ environment_identity_directory: "/env" }, "local");
const tree = () => resizeTerminalSplit(splitTerminal(splitTerminal([], a, b, "right", "outer"), b, c, "bottom", "inner"), "inner", 0.7);

test("layout recovery preserves nested splits and divider ratios of existing panes", () => {
  const groups = tree();
  assert.deepEqual(decodeTerminalLayout(encodeTerminalLayout(scope, groups, tabs), scope, tabs), groups);
  assert.equal(groups[0].second.ratio, 0.7);
});

test("closed and missing panes collapse without creating a terminal", () => {
  const raw = encodeTerminalLayout(scope, tree(), tabs);
  const remaining = [tabs[0], tabs[2]];
  assert.deepEqual(decodeTerminalLayout(raw, scope, remaining), [
    { id: "outer", axis: "x", ratio: 0.5, first: a, second: c },
  ]);
  assert.deepEqual(decodeTerminalLayout(raw, scope, remaining.slice(0, 1)), []);
  assert.deepEqual(decodeTerminalLayout(raw, scope, []), []);
});

test("layout data is isolated by environment and client namespace", () => {
  const raw = encodeTerminalLayout(scope, tree(), tabs);
  assert.deepEqual(decodeTerminalLayout(raw, terminalLayoutScope({ environment_identity_directory: "/other" }, "local"), tabs), []);
  assert.deepEqual(decodeTerminalLayout(raw, terminalLayoutScope({ environment_identity_directory: "/env" }, "another-client"), tabs), []);
  assert.deepEqual(decodeTerminalLayout(raw, "", tabs), []);
  assert.equal(terminalLayoutScope({ workspace: "/project" }), "");
});

test("invalid preferences, duplicate panes and unknown metadata are safely discarded", () => {
  assert.deepEqual(decodeTerminalLayout("not json", scope, tabs), []);
  assert.deepEqual(decodeTerminalLayout(JSON.stringify({ version: 2, scope, groups: tree() }), scope, tabs), []);
  assert.deepEqual(decodeTerminalLayout(" ".repeat(65537), scope, tabs), []);
  const raw = JSON.stringify({ version: 1, scope, groups: [
    { id: "good", axis: "x", ratio: 0.3, first: a, second: b, extra: "ignored" },
    { id: "bad", axis: "z", ratio: 0.5, first: a, second: c },
    { id: "repeat", axis: "y", ratio: 0.5, first: a, second: c },
  ] });
  assert.deepEqual(decodeTerminalLayout(raw, scope, tabs), [{ id: "good", axis: "x", ratio: 0.3, first: a, second: b }]);
  const privateTabs = [tabs[0], { ...tabs[1], incognito: true }, { id: c, kind: "browser" }];
  assert.deepEqual([...terminalPaneIDs(privateTabs)], [a]);
  assert.deepEqual(decodeTerminalLayout(raw, scope, privateTabs), []);
});

test("reconciliation keeps references and selects the nearest surviving terminal", () => {
  const groups = tree();
  const previous = reconcileTerminalLayout(groups, terminalPaneIDs(tabs), { active: b });
  assert.equal(previous.groups, groups);
  assert.equal(previous.neighbor, "");
  const closed = reconcileTerminalLayout(groups, new Set([a, c]), { active: b });
  assert.equal(closed.neighbor, c);
  assert.equal(closed.groups[0].second, c);
  assert.equal(reconcileTerminalLayout(groups, new Set([a, c]), { active: b, other: "web" }).neighbor, "");
});

test("only initial hydration is gated by readiness; restored layouts can still be edited and saved", () => {
  let state = createTerminalLayoutState();
  assert.equal(terminalLayoutView(state, scope).canReconcile, false);
  assert.equal(terminalLayoutView(state, scope).canPersist, false);
  state = restoreTerminalLayoutState(state, scope, tree());
  const restored = terminalLayoutView(state, scope);
  assert.equal(restored.canReconcile, true);
  assert.equal(restored.canPersist, true);
  // When readiness drops the last known list still supports an explicit close.
  const remaining = [tabs[0], tabs[2]];
  const closed = reconcileTerminalLayout(restored.groups, terminalPaneIDs(remaining), { active: b });
  assert.equal(closed.neighbor, c);
  state = changeTerminalLayoutState(state, scope, groups=>removeTerminalPanes(groups,new Set([b])));
  const updated = terminalLayoutView(state, scope);
  assert.equal(updated.canPersist, true);
  assert.deepEqual(decodeTerminalLayout(encodeTerminalLayout(scope, updated.groups, remaining), scope, remaining), closed.groups);
  assert.equal(changeTerminalLayoutState(state, scope, groups => groups), state);
});

test("a split created before initial hydration merges with unrelated stored preferences", () => {
  const create=groups=>splitTerminal(groups,"terminal:d","terminal:e","bottom","new");
  const created = create([]);
  let state = changeTerminalLayoutState(createTerminalLayoutState(), scope, create);
  assert.deepEqual(terminalLayoutView(state, scope).groups, created);
  assert.equal(terminalLayoutView(state, scope).canReconcile, true);
  assert.equal(terminalLayoutView(state, scope).canPersist, false);
  state = restoreTerminalLayoutState(state, scope, tree());
  assert.deepEqual(terminalLayoutView(state, scope).groups, [...tree(),...created]);
  assert.equal(terminalLayoutView(state, scope).canPersist, true);
  assert.equal(restoreTerminalLayoutState(state, scope, tree()), state);
});

test("scope changes never reuse another environment's pending or restored groups", () => {
  const different = terminalLayoutScope({ environment_identity_directory: "/other" }, "local");
  const state = restoreTerminalLayoutState(createTerminalLayoutState(), scope, tree());
  const view = terminalLayoutView(state, different);
  assert.deepEqual(view.groups, []);
  assert.equal(view.canPersist, false);
  const edited = changeTerminalLayoutState(state, different, previous => {
    assert.deepEqual(previous, []);
    return splitTerminal(previous, a, b, "right", "new-scope");
  });
  assert.equal(terminalLayoutView(edited, scope).canPersist, false);
  assert.equal(terminalLayoutView(edited, different).groups[0].id, "new-scope");
});

test("a pending environment switch rejects edits and saves from the previous terminal catalog", () => {
  const different = terminalLayoutScope({ environment_identity_directory: "/other" }, "local");
  const otherTabs = ["terminal:x", "terminal:y"].map(id => ({ id, kind:"terminal" }));
  const saved = splitTerminal([], otherTabs[0].id, otherTabs[1].id, "bottom", "saved-other");
  let state = restoreTerminalLayoutState(createTerminalLayoutState(), scope, tree());
  const pending = terminalLayoutView(state, different, scope);
  assert.equal(pending.canEdit, false);
  assert.equal(pending.canReconcile, false);
  assert.equal(pending.canPersist, false);
  assert.deepEqual(pending.groups, []);
  const stale = changeTerminalLayoutState(state, different, () => {
    assert.fail("An edit using the old environment's catalog must not be applied");
  }, scope);
  assert.equal(stale, state);
  state = restoreTerminalLayoutState(stale, different, saved);
  assert.equal(terminalLayoutView(state, different, different).groups, saved);
  const oldCatalog = terminalLayoutView(state, different, scope);
  assert.equal(oldCatalog.canPersist, false);
  assert.equal(oldCatalog.canReconcile, false);
  assert.deepEqual(decodeTerminalLayout(encodeTerminalLayout(different, state.groups, otherTabs), different, otherTabs), saved);
});

test("local edits before first authoritative hydration remain available when their catalog belongs to the current scope", () => {
  let state = createTerminalLayoutState();
  const early = groups=>splitTerminal(groups, a, b, "right", "early");
  assert.equal(changeTerminalLayoutState(state, scope, early, ""), state);
  state = changeTerminalLayoutState(state, scope, early, scope);
  assert.equal(terminalLayoutView(state, scope, scope).canEdit, true);
  assert.equal(terminalLayoutView(state, scope, scope).canPersist, false);
  state = restoreTerminalLayoutState(state, scope, tree());
  assert.deepEqual(terminalLayoutView(state, scope, scope).groups, early(tree()));
});

test("strict persistence distinguishes absent storage from malformed trees and preserves unknown pane IDs",()=>{
  assert.deepEqual(decodeStoredTerminalLayout(null,scope),[]);
  assert.throws(()=>decodeStoredTerminalLayout("damaged",scope));
  assert.throws(()=>decodeStoredTerminalLayout(JSON.stringify({version:2,scope,groups:tree()}),scope));
  assert.throws(()=>decodeStoredTerminalLayout(JSON.stringify({version:1,scope,groups:[{...tree()[0],second:a}]}),scope));
  const hidden=splitTerminal([],"terminal:hidden-a","terminal:hidden-b","left","hidden");
  const raw=encodeStoredTerminalLayout(scope,[...tree(),...hidden]);
  assert.deepEqual(decodeStoredTerminalLayout(raw,scope),[...tree(),...hidden]);
  assert.deepEqual(decodeTerminalLayout(raw,scope,tabs),tree());
});

test("failed reads cannot enable persistence; recovery retries pending edits against the saved layout",()=>{
  let state=failTerminalLayoutStorage(createTerminalLayoutState(),scope);
  const edit=groups=>splitTerminal(groups,"terminal:d","terminal:e","right","new");
  state=changeTerminalLayoutState(state,scope,edit);
  assert.equal(terminalLayoutView(state,scope).canPersist,false);
  assert.equal(state.restored,false);
  state=rebaseTerminalLayoutState(state,scope,tree());
  assert.equal(terminalLayoutView(state,scope).canPersist,true);
  assert.deepEqual(state.groups,edit(tree()));
  assert.equal(state.pending.length,1);
});

test("acknowledging a committed batch rebases only the remaining optimistic edits on peer changes",()=>{
  const first=groups=>resizeTerminalSplit(groups,"outer",.8);
  const second=groups=>resizeTerminalSplit(groups,"inner",.4);
  let state=restoreTerminalLayoutState(createTerminalLayoutState(),scope,tree());
  state=changeTerminalLayoutState(changeTerminalLayoutState(state,scope,first),scope,second);
  const peer=splitTerminal(first(tree()),"terminal:d","terminal:e","right","peer");
  const acknowledged=rebaseTerminalLayoutState(state,scope,peer,1);
  assert.deepEqual(acknowledged.groups,second(peer));
  assert.deepEqual(acknowledged.pending,[second]);
  assert.deepEqual(applyTerminalLayoutChanges(peer,acknowledged.pending),second(peer));
});

test("returning to an environment after a switch must wait for its fresh catalog before saving", () => {
  const other = terminalLayoutScope({ environment_identity_directory: "/other" }, "local");
  let state = restoreTerminalLayoutState(createTerminalLayoutState(), scope, tree());
  state = retireOtherTerminalLayout(state, other);
  const returned = terminalLayoutView(state, scope, scope);
  assert.equal(returned.restored, false);
  assert.equal(returned.canPersist, false);
  assert.equal(returned.canReconcile, false);
  state = restoreTerminalLayoutState(state, scope, tree());
  assert.deepEqual(terminalLayoutView(state, scope, scope).groups, tree());
  assert.equal(retireOtherTerminalLayout(state, scope), state);
  assert.equal(retireOtherTerminalLayout(state, ""), state);
});

test("split placement rejects closed or previous-environment targets while allowing a confirmed new pane", () => {
  const newPane = "terminal:new";
  assert.equal(canPlaceTerminalSplit(tabs, a, b), true);
  assert.equal(canPlaceTerminalSplit(tabs, "terminal:old-environment", b), false);
  assert.equal(canPlaceTerminalSplit(tabs, "terminal:old-environment", newPane, newPane), false);
  assert.equal(canPlaceTerminalSplit(tabs, a, newPane), false);
  assert.equal(canPlaceTerminalSplit(tabs, a, newPane, newPane), true);
  assert.equal(canPlaceTerminalSplit(tabs, a, a), false);
  assert.equal(canPlaceTerminalSplit(tabs, a, ""), false);
});
