import React, { useEffect, useRef, useState } from "react";
import { api } from "./api";
import { InlineSelect } from "./inline-select";
import { useInterfaceLanguage, useTranslation } from "./interface-language.mjs";
import { useWindowVisibility } from "./window-visibility";

export function AgentAwakeSettings() {
  const tr = useTranslation();
  const { active: language } = useInterfaceLanguage();
  const visible = useWindowVisibility();
  const [state, setState] = useState(null);
  const [readError, setReadError] = useState("");
  const [saveError, setSaveError] = useState("");
  const [saving, setSaving] = useState(false);
  const revision = useRef(0);
  const writing = useRef(false);

  useEffect(() => {
    if (!visible) return;
    let mounted = true;
    let timer;
    async function refresh() {
      const before = revision.current;
      if (!writing.current) {
        try {
          const next = await api("/agent-awake");
          if (mounted && before === revision.current) {
            setState(next);
            setReadError("");
            if (!next.supported) return;
          }
        } catch (e) {
          if (mounted && before === revision.current) setReadError(e.message);
        }
      }
      if (mounted) timer = setTimeout(refresh, 5000);
    }
    refresh();
    return () => { mounted = false; clearTimeout(timer); };
  }, [visible]);

  async function save(enabled, pairedMode) {
    if (writing.current) return;
    writing.current = true;
    revision.current++;
    setSaving(true);
    setSaveError("");
    try {
      const next = await api("/agent-awake", { enabled, pairedMode });
      setState(next);
      setReadError("");
    } catch (e) {
      setSaveError(e.message);
    } finally {
      writing.current = false;
      setSaving(false);
    }
  }

  if (!state?.supported) {
    return readError ? <p role="alert" className="error-message">{readError}</p> : null;
  }
  const reason = {
    running: tr("运行中"),
    approval: tr("等待审批"),
    cooldown: tr("任务已结束，短暂保持唤醒"),
    idle: tr("Agent 空闲"),
    lowBattery: tr("电量过低，已暂停"),
    unknown: tr("状态未知"),
  }[state.reason] || tr("状态未知");
  const until = Date.parse(state.expiresAt);
  return <div className="settings-card" aria-busy={saving}>
    <label className="settings-row settings-switch-row">
      <span className="settings-row-copy">
        <strong>{tr("Agent 工作时保持唤醒")}</strong>
        <small>{tr("本地 Claude Code 或 Codex CLI 执行任务时，Mac 可以熄屏并继续运行。")}</small>
      </span>
      <input type="checkbox" role="switch" aria-label={tr("Agent 工作时保持唤醒")}
        checked={state.enabled} aria-disabled={saving} onChange={e => save(e.target.checked, state.pairedMode)} />
    </label>
    {state.paired && <div className="settings-row">
      <div className="settings-row-copy">
        <strong>{tr("手机配对")}</strong>
        {!state.enabled && state.pairedMode === "activity" && <small>{tr("保持唤醒已关闭，Mac 可正常休眠。")}</small>}
      </div>
      <div className="settings-row-control">
        <InlineSelect aria-label={tr("手机配对")} value={state.pairedMode} aria-disabled={saving}
          onValueChange={mode => save(mode === "activity" || state.enabled, mode)}>
          <option value="always">{tr("配对期间始终保持唤醒")}</option>
          <option value="activity">{tr("仅在 Agent 工作时")}</option>
        </InlineSelect>
      </div>
    </div>}
    {state.enabled && !readError && <div className="settings-row">
      <div className="settings-row-copy">
        <strong>{reason}</strong>
        <small>{state.active ? tr("Agent 防休眠已生效") : tr("Agent 当前未阻止休眠")}
          {state.active && Number.isFinite(until) && " · " + tr("有效至 {0}", new Date(until).toLocaleTimeString(language))}
        </small>
      </div>
    </div>}
    {state.error && !readError && <p role="alert" className="error-message">{tr("主机防休眠未生效：")}{tr(state.error)}</p>}
    {(saveError || readError) && <p role="alert" className="error-message">{saveError || readError}</p>}
  </div>;
}
