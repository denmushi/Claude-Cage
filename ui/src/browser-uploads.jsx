import React, { useEffect, useRef, useState } from "react";
import { api, uploadFile, native, nativeAvailable } from "./api";
import { fileInputActionPayload } from "./desktop-file-routing.mjs";
import { getClientContext } from "./client-context.mjs";
import { Modal } from "./views";
import { useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";

function uploadAction(request, name) {
  const path = !request.target || request.target === "browser" ? `/browser/upload-${name}` : `/input/files/${name}`;
  return api(path, fileInputActionPayload(request));
}

// Retry only if a later poll still reports this chooser. The view filters
// requests on each render, but keeps the original objects from the poll.
function cancelUpload(request, pending, onError) {
  const connection = getClientContext().connection_id;
  void uploadAction(request, "cancel").catch(error => {
    if (connection !== getClientContext().connection_id) return;
    pending.set(request.id, { request, connection });
    if (error.status !== 409) onError?.(error.message);
  });
}

export function BrowserUploads({ requests = [], onStatus }) {
  const tr = useTranslation();
  const [hidden, setHidden] = useState([]);
  const request = requests.find((item) => !item.directory && !hidden.includes(item.id) && (!item.kind || item.kind === "chooser"));
  const [progress, setProgress] = useState("");
  const [error, setError] = useState("");
  const [percent, setPercent] = useState(0);
  const transfer = useRef();
  const pendingCancels = useRef(new Map());
  useEffect(() => {
    const pending = pendingCancels.current;
    for (const [id, previous] of pending) {
      const next = requests.find(item => item.id === id);
      if (next === previous.request) continue;
      // Delete before dispatch so an in-flight cancel is never repeated.
      pending.delete(id);
      if (next && previous.connection === getClientContext().connection_id) cancelUpload(next, pending);
    }
  }, [requests]);
  useEffect(() => {
    setProgress("");
    setError("");
    return () => transfer.current?.abort();
  }, [request?.id]);
  if (!request) return null;
  const target = request.target || "browser";
  const connection = getClientContext().connection_id;
  const active = () => connection === getClientContext().connection_id;
  const close = () => {
    // Several requests can finish before polling refreshes the list.
    setHidden(previous => [...previous.filter(id => requests.some(item => item.id === id)), request.id]);
    setProgress("");
  };
  const cancel = () => {
    transfer.current?.abort();
    if (!active()) return;
    close();
    cancelUpload(request, pendingCancels.current, onStatus);
  };
  const finish = async (controller) => {
    if (controller.signal.aborted || !active()) return;
    await uploadAction(request, "finish");
    if (controller.signal.aborted) return;
    close();
    onStatus("所选文件已交给应用，请在应用中确认上传结果");
  };
  const fail = (controller, error) => {
    if (controller.signal.aborted || !active()) return;
    close();
    // Discard the partial batch without replacing the reason it failed.
    cancelUpload(request, pendingCancels.current);
    onStatus(tr("{0}；请重新点击上传按钮", localizeBackendMessage(error.message, tr)));
  };
  const select = async (files) => {
    if (!files.length) return;
    if (
      files.length > (request.multiple ? 100 : 1) ||
      files.some((file) => file.size > 2 * 1024 ** 3)
    ) {
      setError("每个文件不能超过 2 GB；多选最多 100 个文件。");
      return;
    }
    const controller = new AbortController();
    transfer.current = controller;
    setError("");
    try {
      for (let i = 0; i < files.length; i++) {
        const file = files[i];
        setProgress(tr("正在传递 {0}/{1}：{2}", i + 1, files.length, file.name));
        setPercent(0);
        await uploadFile(
          `/input/files/${target}/${request.id}?${new URLSearchParams({ name: file.name })}`,
          file,
          {
            signal: controller.signal,
            onProgress: (loaded, total) =>
              setPercent(
                total ? Math.min(100, Math.floor((loaded * 100) / total)) : 100,
              ),
          },
        );
      }
      setProgress("正在交给应用…");
      await finish(controller);
    } catch (error) {
      fail(controller, error);
    }
  };
  const choose = async () => {
    const controller = new AbortController();
    transfer.current = controller;
    setError("");
    try {
      const selection = await native("chooseUploadFiles", { multiple: request.multiple });
      if (controller.signal.aborted) return;
      if (selection.canceled) { cancel(); return; }
      setProgress("正在传递所选文件…");
      await native("uploadHostFiles", { target, id: request.id, selection: selection.fileSelection });
      await finish(controller);
    } catch (error) {
      fail(controller, error);
    }
  };
  return (
    <Modal
      title={tr("上传本机文件")}
      onClose={cancel}
      footer={<button onClick={cancel}>{tr("取消上传")}</button>}
    >
      <div className="modal-body browser-upload-body">
        <p>
          {tr("选择要上传的图片、视频或文档。仅传递所选文件，目标网页或应用负责处理附件。")}
        </p>
        <p className="field-help">{tr("支持的格式自动清理定位、时区等元数据。无法安全清理时，可在设置→通用中明确开启“允许未支持格式原样传递”；原样文件可能保留元数据。")}</p>
        {nativeAvailable() ? <button className="primary" disabled={Boolean(progress)} onClick={() => void choose()}>{tr("选择本机文件")}</button> : <label className="field">
          {tr("选择本机文件")}
          <input
            key={request.id}
            type="file"
            multiple={request.multiple}
            disabled={Boolean(progress)}
            onChange={(event) =>
              void select(Array.from(event.target.files || []))
            }
          />
        </label>}
        {progress && (
          <>
            <p role="status">
              {tr(progress)}{nativeAvailable() ? "" : ` · ${percent}%`}
            </p>
            <progress aria-label={tr("文件传递进度")} max="100" value={nativeAvailable() ? undefined : percent} />
          </>
        )}
        {error && <p role="alert">{localizeBackendMessage(error, tr)}</p>}
      </div>
    </Modal>
  );
}
