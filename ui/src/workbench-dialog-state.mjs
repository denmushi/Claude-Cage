// Pure helpers for modal dialog replacement, remote edit/paste routing,
// and initial session bootstrap retries so React views and Node tests share
// the exact same state-transition contracts.

export function supersedeDialog(previous, next) {
  if (previous && previous !== next && typeof previous.resolve === "function") {
    previous.resolve(false);
  }
  return next;
}

export function resolveDesktopEditTarget({
  blocked = false,
  showHome = false,
  pluginDesktopOpen = false,
  managementPage = "",
  terminal = false,
  desktopOpen = false,
  pluginDesktopControl = null,
  terminalControl = null,
  accountDesktopControl = null,
  remoteControl = null,
}) {
  if (blocked) return null;
  if (pluginDesktopOpen) return pluginDesktopControl;
  if (managementPage || showHome) return null;
  if (terminal) return terminalControl;
  if (desktopOpen) return accountDesktopControl;
  return remoteControl;
}

export function resolveTextTransferTarget({
  pluginDesktopOpen = false,
  desktopOpen = false,
  pluginDesktopControl = null,
  accountDesktopControl = null,
  remoteControl = null,
}) {
  if (pluginDesktopOpen) return pluginDesktopControl;
  if (desktopOpen) return accountDesktopControl;
  return remoteControl;
}

export function createSessionBootstrapper({
  initialToken = "",
  postSession,
  clearHash,
  onReady,
  startPolling,
  refresh,
  onError,
}) {
  let pendingToken = initialToken;
  let started = false;
  let inFlight = null;

  return async function bootstrap() {
    if (inFlight) return inFlight;
    inFlight = (async () => {
      try {
        if (!started) {
          if (pendingToken) {
            await postSession(pendingToken);
            pendingToken = "";
            clearHash?.();
          }
          await onReady?.();
          started = true;
          await startPolling();
          return;
        }
        await refresh();
      } catch (error) {
        onError?.(error?.message || String(error));
        throw error;
      } finally {
        inFlight = null;
      }
    })();
    return inFlight;
  };
}
