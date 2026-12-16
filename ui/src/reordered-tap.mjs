// With an IME active WebKit can deliver a trackpad tap's release just
// before its press. Compare arrival times: the event timestamps can go
// backwards too. Only inspect the initial press, never a captured move.
const releases = new WeakMap();

export function rememberDragRelease(event) {
  if (event.pointerType !== "mouse" || event.button !== 0 || !event.isPrimary) return;
  releases.set(event.currentTarget, {
    id: event.pointerId, target: event.target, time: performance.now(),
  });
}

export function reorderedTap(event, tabButton) {
  const up = releases.get(event.currentTarget);
  releases.delete(event.currentTarget);
  if (!up || event.pointerType !== "mouse" || !event.isPrimary || event.button !== 0 ||
      event.buttons !== 0 || up.id !== event.pointerId || performance.now() - up.time > 30) return false;

  // Only restore selection on the very same tab. Never synthesize a
  // click for its close button, a history action, or an unrelated control.
  if (tabButton?.matches('[role="tab"]') && tabButton.contains(up.target)) {
    const doc = tabButton.ownerDocument;
    const listeners = new AbortController();
    const cancel = () => {
      clearTimeout(timer);
      listeners.abort();
    };
    const timer = setTimeout(() => {
      cancel();
      if (tabButton.isConnected && !tabButton.disabled) tabButton.click();
    }, 80);
    for (const type of ["click", "pointerdown", "keydown", "visibilitychange"]) {
      doc.addEventListener(type, cancel, { capture: true, signal: listeners.signal });
    }
  }
  return true;
}
