import React, {
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import {
  ArrowDownToLine,
  File,
  FolderOpen,
  Save,
  X,
} from "lucide-react";
import { api, native, nativeAvailable } from "./api";
import {
  assertConnection,
  getClientContext,
  isRemoteClient,
  runtimeURL,
} from "./client-context.mjs";
import { translate, useTranslation } from "./interface-language.mjs";
import { nativeChooserMatches, runNativeDesktopChooser } from "./desktop-file-routing.mjs";

export function useDownloadNotifications(
  downloads = [],
  onStatus,
  uploading = false,
) {
  const previous = useRef(new Map());
  const mountedAt = useRef(Date.now());
  const observed = useRef(new Set()),
    prompted = useRef(new Set()),
    queue = useRef(Promise.resolve());
  useEffect(() => {
    for (const item of downloads) {
      const sharedBrowserFile = item.target !== "desktop" && item.state === "saved" &&
        item.path && !isRemoteClient();
      if (
        ["downloading", "saving"].includes(item.state) ||
        (item.target === "desktop" &&
          Date.parse(item.startedAt) >= mountedAt.current)
      )
        observed.current.add(item.id);
      if (item.state === "failed" && previous.current.get(item.id)?.state !== "failed")
        onStatus(
          translate("“{0}”未能保存：{1}", item.name, item.error ? translate(item.error) : translate("请在下载列表中重试")),
        );
      if (
        (item.target === "desktop" || sharedBrowserFile) &&
        item.autoPrompt !== false &&
        observed.current.has(item.id) &&
        previous.current.get(item.id)?.state !== item.state
      ) {
        if (item.state === "downloading")
          onStatus(translate("正在下载“{0}”，可在浏览器右上角的下载列表查看", item.name));
        if (item.state === "saved")
          onStatus(translate("“{0}”已保存到下载暂存目录", item.name));
      }
      if (item.openError && previous.current.get(item.id)?.openError !== item.openError)
        onStatus(`“${item.name}”${item.openError}`, "error");
      if (
        nativeAvailable() &&
        !uploading &&
        item.autoPrompt !== false &&
        observed.current.has(item.id) &&
        !prompted.current.has(item.id) &&
        ((item.state === "saved" && !sharedBrowserFile) ||
          (item.target !== "desktop" &&
            item.state === "failed" &&
            item.retryable))
      ) {
        prompted.current.add(item.id);
        queue.current = queue.current
          .then(() => saveDownload(item))
          .catch((error) => onStatus(error.message, "error"));
      }
    }
    previous.current = new Map(downloads.map((item) => [item.id, { state: item.state, openError: item.openError }]));
  }, [downloads, uploading]);
}

// With the Cage window hidden nobody can answer a file request, and every poll
// makes the guest inspect its application windows. Downloads still arrive.
function desktopFilesPollDelay(failures, windowVisible) {
  return Math.min((windowVisible ? 1500 : 4500) * 2 ** Math.min(failures, 4), 15000);
}

// nativeDesktops lists the desktop IDs on screen whose choosers the native
// bridge may answer (see nativeChooserDesktops); null answers none.
export function useDesktopFiles(ready, onStatus, nativeDesktops, windowVisible = true) {
  const connection = getClientContext().connection_id;
  const windowShown = useRef(windowVisible);
  windowShown.current = windowVisible;
  const wake = useRef(null);
  useEffect(() => {
    // A request raised while hidden should not wait out the slow interval.
    if (windowVisible) wake.current?.();
  }, [windowVisible]);
  const [files, setFiles] = useState({ uploads: [], downloads: [] });
  const viewDesktops = useRef(nativeDesktops);
  viewDesktops.current = nativeDesktops;
  const desktopsKey = nativeDesktops?.join(",") || "";
  useEffect(() => {
    // A chooser already pending for the desktop just shown opens at once.
    if (desktopsKey) wake.current?.();
  }, [desktopsKey]);
  const status = useRef(onStatus);
  status.current = onStatus;
  useEffect(() => {
    if (!ready) {
      setFiles({ uploads: [], downloads: [] });
      return;
    }
    let disposed = false,
      timer,
      failures = 0;
    const handled = new Map();
    let polling = false;
    const poll = async () => {
      polling = true;
      try {
        const value = await api("/input/files/desktop/requests");
        failures = 0;
        if (!disposed)
          setFiles({
            uploads: value.uploads || [],
            downloads: value.downloads || [],
          });
        for (const request of value.uploads || []) {
          if (disposed || !nativeAvailable()) break;
          if (request.directory || (request.kind && request.kind !== "chooser") || handled.get(request.id) === "done") continue;
          // Re-read for each request: the view may change while a chooser is open.
          if (!nativeChooserMatches(request, viewDesktops.current)) continue;
          const state = await runNativeDesktopChooser({
            request, state: handled.get(request.id), connection, assertConnection, native, api,
            onStatus: message => { if (!disposed) status.current?.(message); },
          });
          handled.set(request.id, state);
        }
        for (const request of value.opens || []) {
          if (disposed || handled.has(request.id)) continue;
          handled.set(request.id, "done");
          try {
            assertConnection(connection);
            if (!nativeAvailable()) {
              await api("/input/files/desktop/open", {
                id: request.id,
                stage: "complete",
                error: "请在 Cage 桌面应用中打开文件",
              });
              throw new Error(
                "请在 Cage 桌面应用中打开文件，或从下载列表保存文件",
              );
            }
            await native("desktopFileAction", { id: request.id });
          } catch (error) {
            if (!disposed) status.current?.(error.message, "error");
          }
        }
      } catch (error) {
        // Closing Desktop invalidates its outstanding file choosers.
        if (!disposed) {
          setFiles((previous) => ({ ...previous, uploads: [] }));
          if (failures === 0 && error.status !== 409)
            status.current?.(error.message);
          failures++;
        }
      }
      polling = false;
      if (!disposed) timer = setTimeout(poll, desktopFilesPollDelay(failures, windowShown.current));
    };
    wake.current = () => {
      if (disposed || polling) return;
      clearTimeout(timer);
      void poll();
    };
    void poll();
    return () => {
      disposed = true;
      wake.current = null;
      clearTimeout(timer);
    };
  }, [ready, connection]);
  return files;
}

async function saveDownload(item) {
  if (!nativeAvailable()) {
    const link = document.createElement("a");
    link.href = runtimeURL(
      `/browser/files/downloads/${encodeURIComponent(item.id)}/content`,
    );
    link.download = item.name;
    link.click();
    return;
  }
  const result = await native("saveBrowserDownload", {
    id: item.id,
    name: item.name,
  });
  if (result?.path)
    window.dispatchEvent(
      new CustomEvent("cage-download-saved", { detail: result }),
    );
  return result;
}

export function BrowserDownloads({
  downloads = [],
  ready,
  onStatus,
  menu = false,
  anchorRef,
}) {
  const tr = useTranslation();
  const remote = isRemoteClient();
  const panelId = useId();
  const trigger = useRef(),
    panel = useRef();
  const [open, setOpen] = useState(false),
    [retrying, setRetrying] = useState("");
  const [saved, setSaved] = useState([]);
  useLayoutEffect(() => {
    if (!open) return;
    const content = panel.current;
    if (!content) return;
    const anchor = anchorRef?.current || trigger.current;
    const restoreFocus = () => {
      setOpen(false);
      anchor?.focus();
    };
    const position = () => {
      const toolbar = anchor?.closest(".navigation-row");
      const bounds = toolbar?.getBoundingClientRect();
      const width = content.getBoundingClientRect().width;
      const top = Math.min(
        bounds ? bounds.bottom + 8 : 56,
        Math.max(12, window.innerHeight - 160),
      );
      content.style.top = `${top}px`;
      content.style.left = `${Math.max(12, Math.min((bounds?.right || window.innerWidth) - width - 12, window.innerWidth - width - 12))}px`;
      content.style.maxHeight = `${Math.max(0, window.innerHeight - top - 12)}px`;
    };
    position();
    content.querySelector("button")?.focus();
    const dismiss = (event) => {
      if (
        !content.contains(event.target) &&
        !anchor?.contains(event.target)
      )
        setOpen(false);
    };
    const key = (event) => {
      if (event.key !== "Escape") return;
      event.preventDefault();
      event.stopPropagation();
      restoreFocus();
    };
    document.addEventListener("pointerdown", dismiss);
    document.addEventListener("focusin", dismiss);
    document.addEventListener("keydown", key, true);
    document.addEventListener("cage-close-modal", restoreFocus);
    window.addEventListener("resize", position);
    return () => {
      document.removeEventListener("pointerdown", dismiss);
      document.removeEventListener("focusin", dismiss);
      document.removeEventListener("keydown", key, true);
      document.removeEventListener("cage-close-modal", restoreFocus);
      window.removeEventListener("resize", position);
    };
  }, [open, anchorRef]);
  useEffect(() => {
    const refresh = () =>
      api("/browser/files/saved")
        .then((value) => setSaved(Array.isArray(value) ? value : []))
        .catch(() => {});
    refresh();
    window.addEventListener("cage-download-saved", refresh);
    return () => window.removeEventListener("cage-download-saved", refresh);
  }, [open]);
  const items = downloads.map((item) => {
    const local = saved.find((entry) => entry.id === item.id);
    return local
      ? {
          ...item,
          ...local,
          localSaved: true,
          state: "saved",
          retryable: false,
          error: "",
        }
      : item;
  });
  for (const item of saved)
    if (!items.some((entry) => entry.id === item.id))
      items.push({ ...item, localSaved: true, state: "saved" });
  const failed = items.some((item) => item.state === "failed" || item.openError);
  const labels = {
    downloading: "正在下载",
    saving: remote ? "正在保存到云端" : "正在保存到本机",
    saved: remote ? "已保存到云端" : "已保存到本机",
    failed: "保存失败",
    canceled: "下载已取消",
  };
  return (
    <>
      <button
        ref={trigger}
        className={
          menu
            ? "browser-menu-item browser-download-button"
            : "icon-button browser-download-button"
        }
        role={menu ? "menuitem" : undefined}
        aria-label={tr("浏览器下载")}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        title={failed ? tr("有下载需要处理，点击查看") : tr("下载文件")}
        onClick={() => setOpen((value) => !value)}
      >
        <ArrowDownToLine size={16} />
        {failed && !menu && <span className="browser-download-warning" aria-hidden="true" />}
        {menu && <span>{tr("下载")}</span>}
      </button>
      {open &&
        createPortal(
          <section
            ref={panel}
            id={panelId}
            className="browser-download-panel"
            role="dialog"
            aria-label={tr("下载文件")}
            data-browser-dialog
          >
            <header className="browser-download-heading">
              <h2>{tr("下载")}</h2>
              <button
                className="icon-button"
                aria-label={tr("关闭面板")}
                title={tr("关闭下载")}
                onClick={() => {
                  setOpen(false);
                  (anchorRef?.current || trigger.current)?.focus();
                }}
              >
                <X size={17} />
              </button>
            </header>
            <div className="browser-download-list">
              {!items.length && (
                <div className="browser-download-empty">
                  <ArrowDownToLine size={28} />
                  <strong>{tr("暂无下载")}</strong>
                  <p>{tr("下载的文件会显示在这里。")}</p>
                </div>
              )}
              {items.map((item) => (
                <article key={item.id} className="browser-download-item">
                  <File
                    size={22}
                    className="browser-download-file-icon"
                    aria-hidden="true"
                  />
                  <div className="browser-download-content">
                    <strong title={item.name}>{item.name}</strong>
                    <p className="download-status">
                      <span className="download-state">
                        {item.localSaved
                          ? tr("已保存到本机")
                          : labels[item.state] ? tr(labels[item.state]) : tr("状态待确认")}
                        {item.state === "downloading" &&
                          item.totalBytes > 0 &&
                          ` · ${Math.min(100, Math.floor((item.receivedBytes / item.totalBytes) * 100))}%`}
                      </span>
                      {item.path && (
                        <span className="download-path" title={item.path}>
                          {remote
                            ? item.localSaved
                              ? tr("本机：")
                              : tr("云端：")
                            : ""}
                          {item.path}
                        </span>
                      )}
                    </p>
                    {item.state === "downloading" && (
                      <progress
                        aria-label={tr("{0} 下载进度", (item.name))}
                        value={
                          item.totalBytes > 0 ? item.receivedBytes : undefined
                        }
                        max={item.totalBytes > 0 ? item.totalBytes : 1}
                      />
                    )}
                    {item.error && <p role="status">{item.error}</p>}
                    {item.openError && <p role="status">{item.openError}</p>}
                    {(item.state === "saved" || item.retryable) && (
                      <div className="download-actions">
                        {(item.state === "saved" ||
                          item.target !== "desktop") && (
                          <button
                            className="download-text-action"
                            disabled={Boolean(retrying)}
                            onClick={async () => {
                              setRetrying(item.id);
                              try {
                                await saveDownload(item);
                              } catch (error) {
                                onStatus(error.message);
                              } finally {
                                setRetrying("");
                              }
                            }}
                          >
                            <Save size={13} />
                            {retrying === item.id ? tr("正在保存…") : tr("另存为…")}
                          </button>
                        )}
                        {nativeAvailable() &&
                          item.state === "saved" &&
                          (!remote || item.localSaved) &&
                          [
                            ["open", "打开文件"],
                            ["reveal", "在文件夹中显示"],
                          ].map(([operation, label]) => (
                            <button
                              className={
                                operation === "open"
                                  ? "download-text-action"
                                  : "icon-button download-reveal"
                              }
                              key={operation}
                              aria-label={tr(label)}
                              title={tr(label)}
                              onClick={async () => {
                                try {
                                  await native("browserDownloadAction", {
                                    operation,
                                    id: item.id,
                                  });
                                } catch (error) {
                                  onStatus(error.message);
                                }
                              }}
                            >
                              {operation === "reveal" ? (
                                <FolderOpen size={16} />
                              ) : (
                                tr(label)
                              )}
                            </button>
                          ))}
                        {item.retryable && (
                          <button
                            className="download-text-action"
                            disabled={!ready || Boolean(retrying)}
                            onClick={async () => {
                              setRetrying(item.id);
                              try {
                                await api(
                                  item.target === "desktop"
                                    ? "/input/files/download-retry"
                                    : "/browser/download-retry",
                                  {
                                    id: item.id,
                                    ...(item.target === "desktop"
                                      ? { target: "desktop" }
                                      : {}),
                                  },
                                );
                              } catch (error) {
                                onStatus(error.message);
                              } finally {
                                setRetrying("");
                              }
                            }}
                          >
                            {retrying === item.id ? tr("正在重试…") : tr("重试保存")}
                          </button>
                        )}
                        {item.retryable && item.target !== "desktop" && (
                          <button
                            className="download-text-action"
                            disabled={!ready || Boolean(retrying)}
                            onClick={async () => {
                              setRetrying(`discard:${item.id}`);
                              try {
                                await api("/browser/download-discard", {
                                  id: item.id,
                                });
                              } catch (error) {
                                onStatus(error.message);
                              } finally {
                                setRetrying("");
                              }
                            }}
                          >
                            {retrying === `discard:${item.id}`
                              ? tr("正在丢弃…")
                              : tr("丢弃文件")}
                          </button>
                        )}
                      </div>
                    )}
                  </div>
                </article>
              ))}
            </div>
          </section>,
          document.body,
        )}
    </>
  );
}
