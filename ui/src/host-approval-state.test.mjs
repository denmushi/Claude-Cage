import assert from "node:assert/strict";
import test from "node:test";
import {
  approvalChannelsForContext,
  approvalProgressRatio,
  approvalRemainingSeconds,
  formatApprovalPayload,
  removeApprovalFromQueue,
  upsertApprovalQueue,
} from "./host-approval-state.mjs";

test("formatApprovalPayload formats commands, JSON arguments, empty objects, and plain text", () => {
  assert.deepEqual(
    formatApprovalPayload({ kind: "command", command: "unity -batchmode -quit", shell: "zsh" }),
    { text: "unity -batchmode -quit", kind: "command", isEmpty: false, badge: "zsh" },
  );
  assert.deepEqual(
    formatApprovalPayload({ kind: "command", command: "ls -la" }),
    { text: "ls -la", kind: "command", isEmpty: false, badge: "shell" },
  );
  assert.deepEqual(
    formatApprovalPayload({ kind: "tool", arguments: '{"scene":"Main","play":true}' }),
    { text: '{"scene":"Main","play":true}', kind: "json", isEmpty: false, badge: "JSON" },
  );
  // Escaped invisible characters and duplicate keys stay as the host saw them.
  const disguised = '{"path":"x\\u202egnp.exe","path":"safe"}';
  assert.equal(formatApprovalPayload({ kind: "tool", arguments: disguised }).text, disguised);
  assert.deepEqual(
    formatApprovalPayload({ kind: "tool", arguments: "{}" }),
    { text: "", kind: "json", isEmpty: true, badge: "JSON" },
  );
  assert.deepEqual(
    formatApprovalPayload({ kind: "tool", arguments: "   " }),
    { text: "", kind: "json", isEmpty: true, badge: "JSON" },
  );
  assert.deepEqual(
    formatApprovalPayload({ kind: "tool", arguments: "plain text payload" }),
    { text: "plain text payload", kind: "text", isEmpty: false, badge: "" },
  );
});

test("approvalChannelsForContext selects client and runtime channels cleanly across modes", () => {
  const runtimeURL = (path) => `/api${path}?connection=c1`;
  const desktopLocal = approvalChannelsForContext(
    { desktop_gateway: true, mode: "local", connection_id: "c1", connection: { state: "connected" } },
    runtimeURL,
  );
  assert.equal(desktopLocal.length, 2);
  assert.equal(desktopLocal[0].eventsUrl, "/api/client/approvals/events");
  assert.equal(desktopLocal[1].eventsUrl, "/api/host-tools/approvals/events?connection=c1");
  assert.equal(desktopLocal[1].respondPath("id-1"), "/host-tools/approvals/id-1");

  const desktopRemote = approvalChannelsForContext(
    { desktop_gateway: true, mode: "remote", connection_id: "r1", connection: { state: "connected" } },
    runtimeURL,
  );
  assert.equal(desktopRemote.length, 1);
  assert.equal(desktopRemote[0].eventsUrl, "/api/client/approvals/events");
  assert.equal(desktopRemote[0].respondPath("id-2"), "/client/approvals/id-2");

  const standalone = approvalChannelsForContext(
    { desktop_gateway: false, mode: "local", connection_id: "local" },
    runtimeURL,
  );
  assert.equal(standalone.length, 1);
  assert.equal(standalone[0].eventsUrl, "/api/client/approvals/events");
});

test("approval queue deduplicates replayed IDs and removes resolved ones", () => {
  let queue = [];
  queue = upsertApprovalQueue(queue, { id: "a", command: "ls" });
  queue = upsertApprovalQueue(queue, { id: "b", command: "pwd" });
  queue = upsertApprovalQueue(queue, { id: "a", command: "ls -la" });
  assert.deepEqual(queue, [
    { id: "a", command: "ls -la" },
    { id: "b", command: "pwd" },
  ]);
  queue = removeApprovalFromQueue(queue, "a");
  assert.deepEqual(queue, [{ id: "b", command: "pwd" }]);
  assert.strictEqual(removeApprovalFromQueue(queue, "missing"), queue);
});

test("approval countdown and progress clamp safely to [0, 1]", () => {
  const req = { timeout_sec: 120, expires_at: 1_120_000 };
  assert.equal(approvalRemainingSeconds(req, 1_060_000), 60);
  assert.equal(approvalProgressRatio(req, 1_060_000), 0.5);
  assert.equal(approvalRemainingSeconds(req, 1_200_000), 0);
  assert.equal(approvalProgressRatio(req, 1_200_000), 0);
  assert.equal(approvalProgressRatio(req, 900_000), 1);
});
