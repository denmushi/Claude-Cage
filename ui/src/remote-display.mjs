// SSH can accept the socket but never forward the RFB greeting. Disconnect
// just that attempt so the existing retry path can open a fresh stream.
// An established display can stay idle indefinitely.
export function limitDisplayHandshake(client) {
  const timer = setTimeout(() => client.disconnect(), 15000);
  const clear = () => {
    clearTimeout(timer);
    client.removeEventListener("connect", clear);
    client.removeEventListener("disconnect", clear);
  };
  client.addEventListener("connect", clear);
  client.addEventListener("disconnect", clear);
  return clear;
}

// The guest reports its running pixel density. Zoom changes its logical workspace size,
// while noVNC fits the resulting framebuffer into the available CSS area.
// A guest that follows its viewer is given pixelRatio, the density of the
// screen showing it: it renders one pixel per screen pixel, and zoom changes
// the density instead of the pixel count. The reduced-clarity setting (1.5)
// caps the density at 1.5x so screens at 150% or lower stay 1:1 sharp.
export function displayGeometry({ width, height }, { desktop = false, zoom = 1, density = 2, pixelRatio, hostScale = 1 } = {}) {
  if (width < (desktop ? 320 : 160) || height < 240) return null;
  const follow = pixelRatio > 0;
  const automatic = desktop && zoom === "auto" && !follow;
  const zoomFactor = (Number.isFinite(zoom) && zoom > 0 ? zoom : 1) * (follow ? hostScale : 1);
  let scale = !follow && desktop && Number.isFinite(density) && density >= 1 && density <= 8
    ? density : density === 1.5 ? 1.5 : 2;
  let ratio = scale / zoomFactor;
  if (follow) ratio = Math.max(1, Math.min(scale, pixelRatio));
  // Native Windows uses guest DPI; Linux follows the host screen density.
  // Only native automatic mode limits allocation to twelve million pixels.
  const limit = Math.min(1, 8192 / (width * ratio), 8192 / (height * ratio),
    automatic ? Math.sqrt(12_000_000 / (width * height * ratio * ratio)) : 1);
  // A full-density 2× framebuffer fits an integer CSS canvas when its
  // dimensions are even. Preserve single-pixel steps at other densities and limits.
  const step = ratio === 2 && limit === 1 ? 2 : 1;
  const pixelsWide = Math.floor(width * ratio * limit / step) * step;
  const pixelsHigh = Math.floor(height * ratio * limit / step) * step;
  if (follow) {
    scale = Math.round(Math.max(0.75, Math.min(4, ratio * limit * zoomFactor)) * 64) / 64;
    if (!desktop && hostScale > 1) {
      // Chromium requires at least 160×240 logical pixels and accepts
      // density in 1/64 steps. Round the fitting density down to stay inside the pane.
      const fitting = Math.floor(64 * Math.min(pixelsWide / 160, pixelsHigh / 240)) / 64;
      scale = Math.min(scale, Math.max(0.75, fitting));
    }
  }
  return {
    width: Math.max(desktop ? 320 : Math.ceil(160 * scale), pixelsWide),
    height: Math.max(desktop ? 240 : Math.ceil(240 * scale), pixelsHigh),
    ...(follow ? { scale } : {}),
  };
}

// Reports that the window moved to a screen of another density, or that the
// page zoom changed. A media query matches one ratio only, so each change
// registers the next. A window dragged to another screen keeps its CSS size,
// so no resize follows, and a host WebView may deliver no media change either:
// the ratio is also compared once a second. Returns the function that stops.
export function watchPixelRatio(changed, view = window, { interval = 1000 } = {}) {
  let query, ratio, stopped = false;
  const update = () => {
    if (stopped) return;
    query.removeEventListener?.("change", update);
    listen();
    changed();
  };
  const listen = () => {
    ratio = view.devicePixelRatio;
    query = view.matchMedia(`(resolution: ${ratio}dppx)`);
    query.addEventListener?.("change", update, { once: true });
  };
  listen();
  const timer = view.setInterval?.(() => { if (view.devicePixelRatio !== ratio) update(); }, interval);
  return () => { stopped = true; view.clearInterval?.(timer); query.removeEventListener?.("change", update); };
}

// Serialize guest changes: a slow old request must finish before the newest
// size is applied. Failed changes get bounded retries even without another
// window resize. Disposing never starts another request.
export function displaySizeSync(resize, { onError = () => {}, onSuccess = () => {}, delay = 160 } = {}) {
  let desired, applied = "", timer, busy = false, disposed = false, retries = 0;
  const key = (size) => size ? `${size.width}x${size.height}@${size.scale ?? ""}` : "";
  const schedule = (ms) => { clearTimeout(timer); timer = setTimeout(apply, ms); };
  async function apply() {
    timer = null;
    if (disposed || busy || !desired || key(desired) === applied) return;
    const target = desired;
    let retryDelay;
    busy = true;
    try {
      await resize(target);
      if (!disposed) {
        applied = key(target);
        if (key(desired) === applied) { retries = 0; onSuccess(); }
      }
    } catch (error) {
      if (!disposed && key(desired) === key(target)) {
        onError(error);
        if (retries < 3) retryDelay = 500 * 2 ** retries++;
      }
    } finally {
      busy = false;
      if (!disposed) {
        if (key(desired) !== key(target)) schedule(delay);
        else if (retryDelay !== undefined) schedule(retryDelay);
      }
    }
  }
  return {
    update(size) {
      if (disposed || !size || key(size) === key(desired)) return;
      desired = size;
      // Replace a retry timer, but let an ordinary resize tick fire during a drag.
      if (!busy && (timer == null || retries > 0)) schedule(delay);
      retries = 0;
    },
    retry() { if (!disposed) { applied = ""; retries = 0; schedule(0); } },
    // The newest size this viewer asked for.
    target: () => desired,
    dispose() { disposed = true; clearTimeout(timer); },
  };
}

// Linux GTK3 leaves devicePixelRatio at 1 when X11 scales via Xft.dpi.
// The native shell exposes that multiplier on window.cageHostDisplayScale.
export function hostDisplayScale(view = window) {
  const value = Number(view?.cageHostDisplayScale);
  return Number.isFinite(value) && value > 1 ? Math.min(4, value) : 1;
}

// Keeps a guest display sized for the pane showing it, at the density of the
// screen when the guest follows its viewer (follow). resize(size) applies a
// size and resolves to the guest's reply; a reply without the requested
// density means the guest kept its own, and the viewer sizes for that one.
// The guest may also keep another size than this viewer asked for: a second
// viewer resized it, or its display restarted at the default size. It is
// asked again once after each change and when the user clicks, at most every
// three seconds, so two viewers never take turns. Returns update, retry and
// dispose.
export function followDisplaySize({
  client, container, resize, desktop = false, zoom = () => 1, density, follow = false,
  onError = () => {}, onSuccess = () => {}, view = window, verifyDelay = 1500,
}) {
  let followScreen = follow, disposed = false, verifyTimer, reasserted = -Infinity;
  const reassert = () => {
    const want = sizeSync.target(), shown = client.cageFramebufferSize;
    if (disposed || !want || !shown?.width || (shown.width === want.width && shown.height === want.height)) return;
    if (view.performance.now() - reasserted < 3000) return;
    reasserted = view.performance.now();
    sizeSync.retry();
  };
  const update = () => {
    if (disposed) return;
    sizeSync.update(displayGeometry(container.getBoundingClientRect(), {
      desktop, zoom: zoom(), density,
      hostScale: followScreen ? hostDisplayScale(view) : 1,
      pixelRatio: followScreen ? view.devicePixelRatio : undefined,
    }));
  };
  const sizeSync = displaySizeSync(
    async (size) => {
      const reply = await resize(size);
      if (size.scale !== undefined && reply?.scale !== size.scale && followScreen) {
        followScreen = false;
        update();
      }
    },
    {
      onError,
      onSuccess: () => {
        onSuccess();
        clearTimeout(verifyTimer);
        verifyTimer = setTimeout(reassert, verifyDelay);
      },
    },
  );
  container.addEventListener("pointerdown", reassert, true);
  view.addEventListener?.("cage-display-scale", update);
  const observer = new view.ResizeObserver(update);
  observer.observe(container);
  const unwatch = watchPixelRatio(() => {
    // Rescale the current frame for the new screen at once; the guest's
    // frame for it follows.
    if (!disposed) client.scaleViewport = true;
    update();
  }, view);
  update();
  return {
    update,
    retry: () => sizeSync.retry(),
    dispose() {
      if (disposed) return;
      disposed = true;
      sizeSync.dispose();
      clearTimeout(verifyTimer);
      container.removeEventListener("pointerdown", reassert, true);
      view.removeEventListener?.("cage-display-scale", update);
      observer.disconnect();
      unwatch();
    },
  };
}
