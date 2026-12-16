import { mobileText } from "./language.mjs";
import React, { useEffect, useMemo, useRef, useState } from "react";
import { createPortal, flushSync } from "react-dom";
import { ArrowDownLeft, ArrowLeft, ArrowRight, BookOpen, Check, CornerDownLeft, Delete, Gauge, Globe2, History, ImagePlus, Keyboard, LoaderCircle, Maximize, Monitor, RotateCw, Star, Zap, ZoomIn, X } from "lucide-react";
import { PhoneFavorites } from "./phone-favorites";
import { PhoneHistory } from "./phone-history";
import { browserRequest } from "./transport.mjs";
import { buildAddressSuggestions } from "../browser-omnibox.mjs";
import { connectDisplay, desktopDragDelta, desktopReleaseDelta, framePoint } from "./browser-session.mjs";
import { uploadDesktopPhotoBatch } from "./desktop-photo-upload.mjs";
import "./remote-browser.css";

function Tool({icon: Icon, label, ...props}) {
  return <button type="button" className="icon-button" aria-label={label} title={label} {...props}>
    <Icon size={19} aria-hidden="true" />
  </button>;
}

function AddressBar({frame, goToAddress, onNotice}) {
  const [address, setAddress] = useState(null);
  const [focused, setFocused] = useState(false);
  const [invalid, setInvalid] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [favorites, setFavorites] = useState([]);
  const [history, setHistory] = useState([]);
  const submission = useRef(false);
  const inputRef = useRef(null);
  const wrapRef = useRef(null);
  const lastLoaded = useRef(0);
  const current = frame?.url === "about:blank" ? "" : frame?.url || "";

  const loadSources = async () => {
    const now = Date.now();
    if (now - lastLoaded.current < 5000) return;
    lastLoaded.current = now;
    try {
      const data = await browserRequest("/favorites");
      if (Array.isArray(data?.items)) setFavorites(data.items);
    } catch { /* ignore */ }
    try {
      const data = await browserRequest("/history", { body: { mode: "list", query: "", limit: 50 } });
      if (Array.isArray(data?.items)) setHistory(data.items);
    } catch { /* ignore on older hosts */ }
  };

  useEffect(() => {
    if (!focused) return;
    const dismiss = (event) => {
      if (!wrapRef.current?.contains(event.target)) setFocused(false);
    };
    document.addEventListener("pointerdown", dismiss);
    return () => document.removeEventListener("pointerdown", dismiss);
  }, [focused]);

  const draft = address ?? "";
  const suggestions = useMemo(() => {
    if (!focused || address === null || !draft.trim()) return [];
    return buildAddressSuggestions({
      query: draft,
      favorites,
      history,
      allowSearch: false,
      publicOnly: true,
      limit: 6,
    });
  }, [focused, address, draft, favorites, history]);

  const openURL = async (href, rawToMatch = null) => {
    if (submission.current) return;
    submission.current = true;
    setSubmitting(true);
    setFocused(false);
    setInvalid(false);
    onNotice("");
    try {
      const opened = await goToAddress(href);
      if (opened && (rawToMatch === null || inputRef.current?.value.trim() === rawToMatch)) {
        inputRef.current?.blur();
        setAddress(null);
      }
    } catch (error) {
      onNotice(error.message);
    } finally {
      submission.current = false;
      setSubmitting(false);
    }
  };

  const navigate = async event => {
    event.preventDefault();
    if (submission.current) return;
    const field = event.currentTarget.elements[0];
    const raw = field.value.trim();
    let url;
    try {
      if (!raw) throw new Error();
      url = new URL(raw.includes("://") ? raw : "https://" + raw);
      if (!["https:", "http:"].includes(url.protocol) || url.username || url.password || url.href.length > 16384) throw new Error();
    } catch {
      setInvalid(true); onNotice(mobileText("请输入有效的 HTTP 或 HTTPS 网址。"));
      return;
    }
    await openURL(url.href, raw);
  };

  return <div className="remote-address-wrap" ref={wrapRef}>
    <form className="remote-address" onSubmit={navigate}>
        <Globe2 size={16} aria-hidden="true" />
        <input ref={inputRef} aria-label={mobileText("远程网页地址")} aria-invalid={invalid} inputMode="url" enterKeyHint="go" autoCapitalize="none"
          autoCorrect="off" autoComplete="off" spellCheck={false} placeholder={mobileText("输入网址")} disabled={!frame}
          value={address ?? current}
          onFocus={event => { setFocused(true); event.target.select(); }}
          onChange={event => {
            const next = event.target.value;
            setAddress(next);
            setInvalid(false);
            onNotice("");
            if (next.trim()) void loadSources();
          }}
          onKeyDown={event => {if (event.key === "Escape") {setAddress(null); setFocused(false); setInvalid(false); onNotice(""); event.target.blur();}}} />
        <button type="submit" aria-label={mobileText("前往网址")} aria-busy={submitting} disabled={!frame || submitting}>{submitting ? <LoaderCircle className="spin" size={17} /> : <ArrowDownLeft size={17} />}</button>
      </form>
      {suggestions.length > 0 && (
        <ul className="remote-suggestions" role="listbox" aria-label={mobileText("网址建议")}>
          {suggestions.map((item) => (
            <li key={item.id} role="option">
              <button
                type="button"
                className="remote-suggestion"
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => openURL(item.url)}
              >
                {item.kind === "favorite" ? <Star size={15} /> : item.kind === "history" ? <History size={15} /> : <Globe2 size={15} />}
                <span>
                  <strong>{item.title}</strong>
                  <small>{item.displayURL}</small>
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>;
}

function RemoteKeyboard({frame, busy, send, onClose}) {
  const [draft, setDraft] = useState("");
  const insert = async event => {
    event.preventDefault();
    if (!draft || !frame.focus || busy || new TextEncoder().encode(draft).length > 8192) return;
    if (await send({type: "text", focus: frame.focus, text: draft}, frame)) setDraft("");
  };
  const tooLong = new TextEncoder().encode(draft).length > 8192;
  return <form className="remote-keyboard" onSubmit={insert}>
    <input autoFocus type={frame.password ? "password" : "text"} aria-label={mobileText("待插入文字")} placeholder={frame.password ? mobileText("输入密码") : mobileText("输入文字")}
      autoComplete="off" autoCapitalize="none" spellCheck={false} autoCorrect="off" enterKeyHint="done"
      maxLength={8192} value={draft} onChange={e => setDraft(e.target.value)}
      onKeyDown={e => {if (e.key === "Enter" && (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229)) e.preventDefault();}} />
    <button type="submit" className="icon-button" aria-label={mobileText("插入文字")} title={mobileText("插入文字")} disabled={busy || !draft || tooLong}><Check size={19} /></button>
    <Tool label={mobileText("删除前一字符")} icon={Delete} disabled={busy || !!draft} onClick={() => send({type: "key", key: "Backspace", focus: frame.focus}, frame)} />
    <Tool label={mobileText("发送回车")} icon={CornerDownLeft} disabled={busy || !!draft} onClick={() => send({type: "key", key: "Enter", focus: frame.focus}, frame)} />
    <Tool label={mobileText("收起输入框")} icon={X} onClick={onClose} />
    {tooLong && <p role="alert" className="remote-note">{mobileText("单次输入最多 8192 字节，请分段输入。")}</p>}
  </form>;
}

// Login windows accept one printable ASCII key at a time. No form draft,
// clipboard, text insertion or implicit Enter is used for these fields.
function LoginKeyboard({frame, busy, session, onClose}) {
  const keys = useRef([]);
  const sending = useRef(false);
  const [sequence, wake] = useState(0);
  const [notice, setNotice] = useState("");
  useEffect(() => () => { keys.current.length = 0; }, []);
  useEffect(() => {
    if (busy || sending.current || !keys.current.length || !session?.canSend(frame, frame.focus)) return;
    const key = keys.current.shift();
    sending.current = true;
    void session.send({type:"key", key, focus:frame.focus}, frame).then(ok => {
      if (!ok) {
        keys.current.length = 0;
        setNotice(mobileText("输入焦点或连接已变化，请检查远程输入框。"));
      }
      sending.current = false;
      if (keys.current.length) wake(value => value + 1);
    });
  }, [frame, busy, session, sequence]);
  const press = key => {
    if (keys.current.length >= 32) {setNotice(mobileText("请稍候，前面的按键正在发送。")); return;}
    keys.current.push(key); setNotice(""); wake(value => value + 1);
  };
  return <div className="remote-keyboard">
    <input type="password" autoFocus aria-label={mobileText("逐键登录输入")} placeholder={mobileText("逐键输入英文或符号")}
      autoComplete="off" autoCapitalize="none" spellCheck={false} autoCorrect="off" enterKeyHint="done"
      onPaste={e => e.preventDefault()} onDrop={e => e.preventDefault()}
      onInput={e => {
        const value = e.currentTarget.value;
        e.currentTarget.value = "";
        if (e.nativeEvent.inputType === "deleteContentBackward") {press("Backspace"); return;}
        if (!e.nativeEvent.isComposing && /^[ -~]$/.test(value)) press(value);
        else if (value) setNotice(mobileText("登录键盘支持逐个输入英文、数字和符号。"));
      }}
      onKeyDown={e => {
        if (["Backspace","Tab","Enter"].includes(e.key) && !e.nativeEvent.isComposing) {
          e.preventDefault(); press(e.key);
        }
      }} />
    <Tool label={mobileText("删除前一字符")} icon={Delete} onClick={() => press("Backspace")} />
    <Tool label={mobileText("发送回车")} icon={CornerDownLeft} onClick={() => press("Enter")} />
    <Tool label={mobileText("收起输入框")} icon={X} onClick={onClose} />
    {notice && <p className="remote-note" role="alert">{notice}</p>}
  </div>;
}

function remoteHost(url) {
  try { return new URL(url).hostname; } catch { return ""; }
}

const DESKTOP_QUALITY_KEY = "cage-mobile-desktop-quality";
function readDesktopQuality() {
  try {
    return localStorage.getItem(DESKTOP_QUALITY_KEY) === "smooth" ? "smooth" : "standard";
  } catch {
    return "standard";
  }
}

export function RemoteDisplay({visible, onBack, onReopen, id, tool, start, initialURL, controls, addressSlot}) {
  const desktop = tool === "desktop";
  const name = desktop ? "Claude Desktop" : tool === "claude" ? "Claude.ai" : mobileText("远程浏览器");
  const [reading, setReading] = useState(false);
  const [desktopQuality, setDesktopQuality] = useState(readDesktopQuality);
  const desktopQualityRef = useRef(desktopQuality);
  desktopQualityRef.current = desktopQuality;
  const [photoUpload, setPhotoUpload] = useState(null);
  const photoInput = useRef(null);
  const photoAbort = useRef(null);
  const [showAddress, setShowAddress] = useState(tool === "browser");
  const [addressNotice, setAddressNotice] = useState("");
  const [favorites, setFavorites] = useState(false);
  const [historyOpen, setHistoryOpen] = useState(false);
  const overlayOpen = favorites || historyOpen;
  const surface = useRef(null);
  const stage = useRef(null);
  const gesture = useRef(null);
  const [state, setState] = useState({});
  const [keyboard, setKeyboard] = useState("");
  const preview = location.protocol === "cage-preview:";
  const frame = visible ? state.frame : null;
  // The guest identifies each editable element within its document. The
  // separate frame token changes on resize and protects input coordinates.
  const login = desktop && frame?.window === "login";
  const focus = desktop && frame?.password && !login ? "" : frame?.focus || "";
  const typing = !!focus && keyboard === focus;
  const hostname = tool === "claude" && frame ? remoteHost(frame.url) : "";
  useEffect(() => {
    if (reading && stage.current) stage.current.scrollLeft = (stage.current.scrollWidth - stage.current.clientWidth) / 2;
  }, [reading]);
  useEffect(() => {
    if (preview) return;
    const session = connectDisplay(stage.current, next => {
      if (!next.frame) {gesture.current = null; setKeyboard(""); setFavorites(false); setHistoryOpen(false);}
      setState(next);
    }, id, start, tool, initialURL, desktop ? { quality: desktopQualityRef.current } : undefined);
    controls.current = session;
    const visibility = () => {
      gesture.current = null; setKeyboard("");
      session.visibility(!document.hidden);
    };
    const pageHide = () => {gesture.current = null; setKeyboard(""); session.visibility(false);};
    document.addEventListener("visibilitychange", visibility);
    const offline = () => {gesture.current = null; session.offline();};
    window.addEventListener("offline", offline);
    window.addEventListener("online", session.online);
    window.addEventListener("pagehide", pageHide);
    window.addEventListener("pageshow", visibility);
    visibility();
    return () => {
      photoAbort.current?.abort();
      photoAbort.current = null;
      document.removeEventListener("visibilitychange", visibility);
      window.removeEventListener("offline", offline);
      window.removeEventListener("online", session.online);
      window.removeEventListener("pagehide", pageHide);
      window.removeEventListener("pageshow", visibility);
      session.close();
      controls.current = null;
    };
  }, [id, start, tool, initialURL, preview, controls]);

  const startPhotoBatch = async items => {
    if (!items.length) return;
    photoAbort.current?.abort();
    const controller = new AbortController();
    photoAbort.current = controller;
    const result = await uploadDesktopPhotoBatch({
      sessionId: id,
      items,
      signal: controller.signal,
      onUpdate: next => {
        if (photoAbort.current === controller) setPhotoUpload(next);
      },
    });
    if (photoAbort.current === controller) photoAbort.current = null;
    if (result.completed > 0) controls.current?.nudge?.();
    if (!result.error) setPhotoUpload(null);
  };
  const onPickPhotos = event => {
    const files = Array.from(event.currentTarget.files || []).filter(file => !file.type || file.type.startsWith("image/")).slice(0, 10);
    event.currentTarget.value = "";
    if (!files.length) return;
    void startPhotoBatch(files.map(file => ({ file, name: file.name || "photo" })));
  };

  const send = (payload, expected) => controls.current?.send(payload, expected);
  const point = event => framePoint(surface.current.getBoundingClientRect(), frame, event.clientX, event.clientY);
  const down = event => {
    if (overlayOpen || !frame || !event.isPrimary || event.button !== 0) return;
    const location = point(event);
    if (!location) return;
    controls.current.cancelScroll();
    event.currentTarget.setPointerCapture?.(event.pointerId);
    gesture.current = {pointer: event.pointerId, location, frame, x:event.clientX, y:event.clientY,
      lastX:0, lastY:0, dragged:false, scrolled:false, axis:"", left:stage.current.scrollLeft, top:stage.current.scrollTop};
  };
  const drag = (start, event) => {
    const dx = start.x - event.clientX, dy = start.y - event.clientY;
    if (!start.dragged && Math.hypot(dx, dy) < 6) return;
    start.dragged = true;
    if (reading) {
      stage.current.scrollLeft = start.left + dx;
      stage.current.scrollTop = start.top + dy;
    } else if (desktop) {
      const {x, y, scale} = start.location;
      const step = desktopDragDelta(start, dx, dy, scale);
      if (step) controls.current.scroll(start.frame, {x, y, ...step});
    } else {
      const {x, y, scale} = start.location;
      const totalX = Math.round(dx / scale), totalY = Math.round(dy / scale);
      controls.current.scroll(start.frame, {x, y, dx:totalX - start.lastX, dy:totalY - start.lastY});
      start.lastX = totalX; start.lastY = totalY;
    }
  };
  const move = event => {
    const start = gesture.current;
    if (start?.pointer === event.pointerId) drag(start, event);
  };
  const up = event => {
    const start = gesture.current;
    if (start?.pointer !== event.pointerId) return;
    gesture.current = null;
    drag(start, event);
    const {x, y, scale} = start.location;
    if (!start.dragged) void send({type:"tap", x, y}, start.frame);
    else if (desktop && !reading) {
      const rest = desktopReleaseDelta(start, start.x - event.clientX, start.y - event.clientY, scale);
      if (rest) controls.current.scroll(start.frame, {x, y, ...rest});
    }
  };
  const wheel = event => {
    if (overlayOpen || !frame) return;
    if (reading) {
      stage.current.scrollBy(event.deltaX, event.deltaY); return;
    }
    const location = point(event);
    if (!location) return;
    const units = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? frame.height : 1;
    const delta = value => Math.max(-3200, Math.min(3200, Math.round(value * units / location.scale)));
    const input = {x:location.x, y:location.y, dx:delta(event.deltaX), dy:delta(event.deltaY)};
    controls.current.scroll(frame, input);
  };
  return <section className="remote-browser" aria-label={name}>
    {!desktop && addressSlot && frame && (showAddress
      ? createPortal(<AddressBar frame={frame} goToAddress={async url => {const opened = await controls.current.navigate(url); if (opened) { setFavorites(false); setHistoryOpen(false); } return opened;}} onNotice={setAddressNotice} />, addressSlot)
      : hostname && hostname !== "claude.ai" && createPortal(<span className="remote-domain" title={hostname}><Globe2 size={14} />{hostname}</span>, addressSlot))}
    {frame && state.homeNotice && <p className="remote-home-note" role="status">{state.homeNotice}</p>}
    {frame && showAddress && addressNotice && <p className="remote-note" role="alert">{addressNotice}</p>}
    <div ref={stage} className={frame && !overlayOpen ? "remote-stage interactive" : "remote-stage"} onPointerDown={down} onPointerMove={move} onPointerUp={up}
      onPointerCancel={() => {gesture.current = null; controls.current?.cancelScroll();}} onWheel={wheel} onContextMenu={e => {if (!overlayOpen) e.preventDefault();}}>
      {frame && favorites ? <PhoneFavorites frame={frame} navigate={url => controls.current.navigate(url)} onClose={() => setFavorites(false)}/> :
       frame && historyOpen ? <PhoneHistory navigate={url => controls.current.navigate(url)} onClose={() => setHistoryOpen(false)} /> :
       frame ? <div className={reading ? "display-surface reading" : "display-surface"} ref={surface}>
        <img className="remote-screen" alt={desktop ? mobileText("远程 Desktop 画面") : mobileText("远程浏览器画面")} src={frame.image} draggable={false} />
      </div> :
        <div className="remote-empty" role={state.error ? "alert" : "status"}>
          {preview ? <><Globe2 aria-hidden="true" /><p>{mobileText("连接真实电脑后，即可使用{0}。", name)}</p></> :
            state.error ? <><p>{state.error}</p>
              {state.uncertain && <p className="note">{mobileText("输入结果待确认，请先查看最新画面。")}</p>}
              <button className="action secondary" onClick={() => {
                setKeyboard(""); setState({});
                if (state.reopen) onReopen();
                else controls.current.refresh();
              }}>{state.reopen ? mobileText("重新打开") : mobileText("重新读取画面")}</button></> :
              <><LoaderCircle className="spin" aria-hidden="true" /><p>{state.waiting
                ? desktop ? mobileText("正在启动远程 Claude Desktop…") : mobileText("正在启动远程浏览器…")
                : mobileText("正在读取远程画面…")}</p></>}
        </div>}
    </div>
    {desktop && photoUpload && (
      <div className={photoUpload.error ? "remote-upload-bar error" : "remote-upload-bar"} role={photoUpload.error ? "alert" : "status"}>
        <div className="remote-upload-copy">
          <span>
            {photoUpload.active
              ? mobileText("正在添加图片 ({0}/{1}) · {2}%", photoUpload.current, photoUpload.total, photoUpload.percent)
              : photoUpload.error}
          </span>
          {photoUpload.active && (
            <div className="remote-upload-track" aria-hidden="true">
              <div className="remote-upload-fill" style={{ width: `${Math.max(4, photoUpload.percent)}%` }} />
            </div>
          )}
        </div>
        {photoUpload.active ? (
          <button type="button" className="action" onClick={() => { photoAbort.current?.abort(); setPhotoUpload(null); }}>{mobileText("取消")}</button>
        ) : (
          <>
            {photoUpload.remaining?.length > 0 && (
              <button type="button" className="action" onClick={() => void startPhotoBatch(photoUpload.remaining)}>{mobileText("重试")}</button>
            )}
            <Tool label={mobileText("关闭提示")} icon={X} onClick={() => setPhotoUpload(null)} />
          </>
        )}
      </div>
    )}
    {desktop && <input ref={photoInput} type="file" accept="image/*" multiple hidden onChange={onPickPhotos} />}
    {typing ? (login
      ? <LoginKeyboard key={focus} frame={frame} busy={state.busy} session={controls.current} onClose={() => setKeyboard("")} />
      : <RemoteKeyboard key={focus} frame={frame} busy={state.busy} send={send} onClose={() => setKeyboard("")} />) :
    <nav className="remote-tools" aria-label={desktop ? mobileText("远程桌面操作") : mobileText("远程网页操作")}>
      {desktop ? <>
        <Tool label={mobileText("断开远程桌面")} icon={X} onClick={onBack} />
        <button type="button" className="action" disabled={!frame} aria-pressed={reading} onClick={() => setReading(!reading)}>
          {reading ? <Maximize size={17} /> : <ZoomIn size={17} />}{reading ? mobileText("全幅") : mobileText("放大阅读")}
        </button>
        <button type="button" className="action" disabled={!frame} aria-pressed={desktopQuality === "smooth"}
          title={desktopQuality === "smooth" ? mobileText("流畅优先，点击切回高清") : mobileText("切换流畅优先")}
          onClick={() => {
            const next = desktopQuality === "smooth" ? "standard" : "smooth";
            setDesktopQuality(next);
            try { localStorage.setItem(DESKTOP_QUALITY_KEY, next); } catch {}
            controls.current?.setQuality(next);
          }}>
          {desktopQuality === "smooth" ? <Zap size={17} /> : <Gauge size={17} />}
          {desktopQuality === "smooth" ? mobileText("流畅") : mobileText("高清")}
        </button>
        {!frame?.shared && frame?.login_supported !== false && <button type="button" className="action" disabled={!frame || state.busy}
          onClick={() => send({type:login ? "desktop" : "login"}, frame)}>
          {login ? <Monitor size={17} /> : <Globe2 size={17} />}{login ? mobileText("返回 Desktop") : mobileText("登录窗口")}
        </button>}
        {frame?.photo_upload_supported && !login && (
          <Tool
            label={focus ? mobileText("添加图片") : mobileText("请先点击对话输入框后再添加图片")}
            icon={ImagePlus}
            disabled={!frame || !focus || state.busy || photoUpload?.active}
            onClick={() => photoInput.current?.click()}
          />
        )}
      </> : <>
        <Tool label={mobileText("关闭远程浏览器")} icon={X} onClick={onBack} />
        <Tool label={mobileText("上一页")} icon={ArrowLeft} disabled={!frame || state.busy || overlayOpen} onClick={() => send({type:"back"}, frame)} />
        <Tool label={mobileText("下一页")} icon={ArrowRight} disabled={!frame || state.busy || overlayOpen} onClick={() => send({type:"forward"}, frame)} />
        {tool === "claude" && <Tool label={mobileText("网页地址")} aria-pressed={showAddress} icon={Globe2} disabled={!frame} onClick={() => {setAddressNotice(""); setShowAddress(!showAddress);}} />}
        {tool === "browser" && <Tool label={mobileText("收藏夹")} icon={BookOpen} disabled={!frame} aria-expanded={favorites}
          onClick={() => {gesture.current = null; controls.current.cancelScroll(); setHistoryOpen(false); setFavorites(!favorites);}} />}
        {tool === "browser" && <Tool label={mobileText("浏览历史")} icon={History} disabled={!frame} aria-expanded={historyOpen}
          onClick={() => {gesture.current = null; controls.current.cancelScroll(); setFavorites(false); setHistoryOpen(!historyOpen);}} />}
        <Tool label={mobileText("重新加载网页")} icon={RotateCw} disabled={!frame || state.busy || overlayOpen} onClick={() => send({type:"reload"}, frame)} />
      </>}
      <Tool label={mobileText("输入文字")} icon={Keyboard} disabled={!focus || state.busy || overlayOpen}
        onClick={() => flushSync(() => setKeyboard(focus))} />
    </nav>}
    {desktop && frame?.login_supported === false && <p className="remote-home-note" role="status">{mobileText("需要登录时，请在电脑的 Cage 中完成 Claude Desktop 登录，手机会继续使用同一登录状态。")}</p>}
  </section>;
}
