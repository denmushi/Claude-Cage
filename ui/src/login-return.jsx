import React, { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { desktopTitle } from "./account-desktop-state.mjs";
import { api } from "./api";
import { signInHistoryHint } from "./backend-message.mjs";
import { useTranslation } from "./interface-language.mjs";
import { Modal } from "./modal";

// Switch views only. Reopening the OAuth URL here discards the original
// verification form, and forwarding a mail link can cross account boundaries.
export function LoginReturn({ tab, windows = [], tabs = [], select, focus, onCancelLogin }) {
  const tr = useTranslation();
  const [anchor, setAnchor] = useState(null);
  const [status, setStatus] = useState(0);
  const verification = tab?.emailVerification;
  useEffect(() => {
    if (!anchor || !verification) return;
    let live = true;
    api("/browser/login-status", { id: tab.id }).then(result => {
      if (live && result.status) setStatus(result.status);
    }).catch(() => {}); // Earlier agents do not expose resource timing.
    return () => { live = false; };
  }, [anchor, verification, tab?.id]);
  if (tab && !verification && (!windows.length || tab.login || tab.kind !== "web")) return null;
  const originalTabs = verification ? tabs.filter(item => item.id !== tab.id && !item.emailVerification &&
    (item.login || /^https:\/\/claude\.(ai|com)\/(cai\/)?login([/?#]|$)/.test(item.url))) : [];
  const close = () => { setAnchor(null); setStatus(0); };
  const label = windows.length || originalTabs.length ? tr("返回登录窗口") : tr("邮箱验证");
  return <>
    <button type="button" aria-haspopup="dialog" onClick={event => setAnchor(event.currentTarget)}>{label}</button>
    {anchor && createPortal(<Modal title={tr("邮箱验证")} anchor={anchor} onClose={close}>
      <div className="modal-body login-return">
        {status > 0 && <p role="status">{tr("邮箱验证失败（HTTP {0}）", status)}</p>}
        <p>{tr(signInHistoryHint)}</p>
        {(!tab || verification) && <p>{tr("链接过期后，请在原浏览器申请新邮件。若 Claude 提示无法完成登录，请停止重试并联系 Claude 支持。")}</p>}
        {onCancelLogin && <button type="button" onClick={() => { close(); onCancelLogin(); }}>{tr("取消授权")}</button>}
        {windows.map(entry => <button type="button" key={entry.id} onClick={() => { close(); focus(entry); }}>
          {desktopTitle(entry)}
        </button>)}
        {originalTabs.map((item, index) => <button type="button" key={item.id} onClick={() => { close(); select(item.id); }}>
          {item.title} {originalTabs.length > 1 && index + 1}
        </button>)}
      </div>
    </Modal>, document.body)}
  </>;
}
