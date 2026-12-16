import React, { useEffect, useRef, useState } from "react";
import { api } from "./api";
import { SafetyMessage } from "./safety-message";
import { InlineSelect } from "./inline-select";
import { useTranslation } from "./interface-language.mjs";
import { buildSettingsPayload, cleanFallbackLines, dnsPresets, dnsEndpointStatusText, showAlternativeDNSHint } from "./initialization-dns-state.mjs";

export function DNSPreset({ fallback = false, draft, update, disabled }) {
  const tr = useTranslation();
  const saved = cleanFallbackLines(draft.dns_fallback_urls);
  const label = tr("{0}预设", fallback ? tr("备用加密 DNS") : tr("加密 DNS"));
  return (
    <InlineSelect aria-label={label} displayLabel={label} value="" disabled={disabled || (fallback && saved.length >= 4)}
      onValueChange={url => {
        if (fallback) update("dns_fallback_urls", [...saved, url]);
        else update("dns_url", url);
      }}>
      {dnsPresets.map(([name, url]) => (
        <option key={url} value={url} disabled={fallback && (url === draft.dns_url || saved.includes(url))}>
          {name} · {new URL(url).hostname}
        </option>
      ))}
    </InlineSelect>
  );
}

export function DNSCheckResult({ result }) {
  const tr = useTranslation();
  if (!result) return null;
  return (
    <div className="initialization-dns-results" role="status">
      <p className="field-help">{tr("经所选节点解析 {0}", result.target)}</p>
      {result.node_failure && <p className="initialization-notice" role="alert"><SafetyMessage message={result.node_failure} /></p>}
      <ul>
        {(result.endpoints || []).map((endpoint, idx) => (
          <li key={`${endpoint.host}-${endpoint.role}-${idx}`} data-status={endpoint.status}>
            <code>{endpoint.host}</code>
            <span className={`initialization-dns-status initialization-dns-status--${endpoint.status}`}>
              {dnsEndpointStatusText(endpoint, tr)}
            </span>
          </li>
        ))}
      </ul>
      {showAlternativeDNSHint(result) && <p className="field-help">{tr("如果节点测速或出口验证正常，可改用 Quad9 等其他加密 DNS，再测试一次。")}</p>}
    </div>
  );
}

export function SettingsDNSCheck({ draft, disabled }) {
  const tr = useTranslation();
  const [result, setResult] = useState(null);
  const [error, setError] = useState("");
  const [testing, setTesting] = useState(false);
  const request = useRef(null);
  useEffect(() => () => request.current?.abort(), []);
  async function check() {
    const controller = new AbortController();
    request.current = controller;
    setTesting(true);
    setError("");
    setResult(null);
    try {
      const next = await api("/settings/dns-check", buildSettingsPayload(draft, draft), undefined, {}, {signal: controller.signal});
      if (!controller.signal.aborted) setResult(next);
    } catch (e) {
      if (!controller.signal.aborted) setError(e.message);
    } finally {
      if (!controller.signal.aborted) setTesting(false);
    }
  }
  return <>
    <button type="button" disabled={disabled || testing} onClick={check}>
      {testing ? tr("正在测试加密 DNS…") : tr("测试加密 DNS")}
    </button>
    <DNSCheckResult result={result} />
    {error && <p role="alert"><SafetyMessage message={error} /></p>}
  </>;
}
