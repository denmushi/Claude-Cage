export function formatApprovalPayload(request) {
  if (!request || typeof request !== "object") {
    return { text: "", kind: "text", isEmpty: true, badge: "" };
  }
  if (request.kind === "command") {
    const text = typeof request.command === "string" ? request.command : "";
    const shell = typeof request.shell === "string" && request.shell.trim() ? request.shell.trim() : "shell";
    return { text, kind: "command", isEmpty: !text.trim(), badge: shell };
  }
  const raw = typeof request.arguments === "string" ? request.arguments.trim() : "";
  if (!raw || raw === "{}") {
    return { text: "", kind: "json", isEmpty: true, badge: "JSON" };
  }
  try {
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed) && Object.keys(parsed).length === 0) {
      return { text: "", kind: "json", isEmpty: true, badge: "JSON" };
    }
    // Show the text the host checked, not a re-serialized copy: decoding would
    // turn an escaped invisible or bidirectional character into a real one and
    // collapse duplicate keys.
    return { text: raw, kind: "json", isEmpty: false, badge: "JSON" };
  } catch {
    return { text: raw, kind: "text", isEmpty: false, badge: "" };
  }
}

// A request that takes the place of another must not inherit a click aimed at
// the one before it.
export const approvalAllowDelayMs = 500;

export function approvalChannelsForContext(context, runtimeURL) {
  if (!context || typeof context !== "object") return [];
  const channels = [
    {
      key: "client",
      eventsUrl: "/api/client/approvals/events",
      respondPath: (id) => `/client/approvals/${encodeURIComponent(id)}`,
    },
  ];
  if (
    context.desktop_gateway &&
    context.mode === "local" &&
    context.connection?.state === "connected" &&
    typeof runtimeURL === "function"
  ) {
    channels.push({
      key: `runtime:${context.connection_id || "local"}`,
      eventsUrl: runtimeURL("/host-tools/approvals/events"),
      respondPath: (id) => `/host-tools/approvals/${encodeURIComponent(id)}`,
    });
  }
  return channels;
}

export function upsertApprovalQueue(queue, entry) {
  if (!entry || !entry.id) return queue;
  const index = queue.findIndex((item) => item.id === entry.id);
  if (index >= 0) {
    const next = queue.slice();
    next[index] = { ...next[index], ...entry };
    return next;
  }
  return [...queue, entry];
}

export function removeApprovalFromQueue(queue, id) {
  if (!id) return queue;
  const next = queue.filter((item) => item.id !== id);
  return next.length === queue.length ? queue : next;
}

export function approvalRemainingSeconds(request, now = Date.now()) {
  if (!request) return 0;
  if (typeof request.expires_at === "number" && Number.isFinite(request.expires_at)) {
    return Math.max(0, Math.ceil((request.expires_at - now) / 1000));
  }
  if (typeof request.timeout_sec === "number" && request.timeout_sec > 0) {
    return Math.ceil(request.timeout_sec);
  }
  return 0;
}

export function approvalProgressRatio(request, now = Date.now()) {
  if (!request || typeof request.timeout_sec !== "number" || request.timeout_sec <= 0) return 1;
  if (typeof request.expires_at !== "number" || !Number.isFinite(request.expires_at)) return 1;
  const totalMs = request.timeout_sec * 1000;
  const remainMs = Math.max(0, request.expires_at - now);
  return Math.max(0, Math.min(1, remainMs / totalMs));
}
