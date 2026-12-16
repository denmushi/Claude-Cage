import { randomUUID } from "node:crypto";
import { collectDeviceObservation } from "./device-observation.mjs";

// A settings sample shares Chromium with tab creation. Give it longer than the
// 4.5s command default so a tab that just finished opening can still be read
// inside the host's audit budget, without holding the sample open indefinitely.
export const settingsReadTimeout = 8000;

async function openSettingsTarget(cdp, url, timeout = settingsReadTimeout) {
  try {
    return await cdp("Target.createTarget", {
      url, background: true, newWindow: false,
    }, undefined, timeout);
  } catch (error) {
    if (!/no browser is open/i.test(error?.message || "")) throw error;
    // When all normal tabs are closed (or only private/login windows remain),
    // open a minimized default-profile window so Chromium still applies the
    // profile's renderer preferences without flashing over the workspace.
    return cdp("Target.createTarget", {
      url, background: true, newWindow: true, windowState: "minimized",
    }, undefined, timeout);
  }
}

// Read settings in a background blank page in the user profile, excluded from
// Cage's tab strip. Chromium's hidden-target path skips the profile's renderer
// preferences and reads UI-locale defaults even in the default context.
async function readBrowserSettings(cdp, exclusions, expectedTimezone, device) {
  const url = `about:blank#cage-settings-${randomUUID()}`;
  // Target events can arrive before the createTarget reply.
  exclusions.add(url);
  let targetId;
  try {
    ({ targetId } = await openSettingsTarget(cdp, url, settingsReadTimeout));
    const { sessionId } = await cdp("Target.attachToTarget", { targetId, flatten: true }, undefined, settingsReadTimeout);
    const response = await cdp("Runtime.evaluate", {
      expression: `(async () => {
        let expected_timezone;
        try {
          expected_timezone = new Intl.DateTimeFormat('en', {timeZone:${JSON.stringify(expectedTimezone)}}).resolvedOptions().timeZone;
        } catch (error) {
          if (error instanceof RangeError) return {invalidTimezone: true};
          throw error;
        }
        return {timezone: Intl.DateTimeFormat().resolvedOptions().timeZone, expected_timezone,
          language: navigator.language, languages: [...navigator.languages], platform: navigator.platform
          ${device ? `, device: await (${collectDeviceObservation.toString()})()` : ""}};
      })()`,
      awaitPromise: true, returnByValue: true,
    }, sessionId, settingsReadTimeout);
    if (response.exceptionDetails || !response.result?.value)
      throw new Error("浏览器配置诊断未完成");
    if (response.result.value.invalidTimezone) throw new Error("诊断时区无效");
    return response.result.value;
  } finally {
    if (targetId) {
      try {
        await cdp("Target.closeTarget", { targetId });
        exclusions.delete(url);
      } catch {
        // Keep a page whose close failed excluded until the browser exits.
      }
    } else exclusions.delete(url);
  }
}

// Record the command at the call site. Chromium's error text may contain a
// URL or local path and cannot be used as the failure stage.
class AuditCommandError extends Error {
  constructor(method, cause) {
    super(cause?.message, { cause });
    this.stage = commandTimeoutStage(method);
    this.code = cause?.code;
  }
}

// Network probes retain a disposable context with no account cookies.
export async function auditBrowser(
  command,
  exclusions,
  network,
  expectedTimezone,
  device = false,
) {
  const cdp = async (method, ...args) => {
    try { return await command(method, ...args); }
    catch (error) { throw new AuditCommandError(method, error); }
  };
  const settings = await readBrowserSettings(cdp, exclusions, expectedTimezone, device);
  if (!network) return settings;
  const { browserContextId } = await cdp("Target.createBrowserContext", {
    disposeOnDetach: true,
  });
  exclusions.add(browserContextId);
  let targetId;
  try {
    ({ targetId } = await cdp("Target.createTarget", {
      url: "about:blank",
      browserContextId,
      background: true,
      hidden: true,
    }));
    const { sessionId } = await cdp("Target.attachToTarget", {
      targetId,
      flatten: true,
    });
    if (network) {
      const navigation = await cdp(
        "Page.navigate",
        { url: "http://198.18.0.254/" },
        sessionId,
        15000,
      );
      if (navigation.errorText) throw new Error("诊断页面无法连接");
      let loaded = false;
      const deadline = Date.now() + 3000;
      while (Date.now() < deadline) {
        try {
          const state = await cdp(
            "Runtime.evaluate",
            {
              expression:
                "location.hostname === '198.18.0.254' && document.readyState === 'complete'",
              returnByValue: true,
            },
            sessionId,
            500,
          );
          if (state.result?.value === true) {
            loaded = true;
            break;
          }
        } catch {
          /* A navigation may replace the initial execution context. */
        }
        await new Promise((resolve) => setTimeout(resolve, 25));
      }
      if (!loaded) throw new Error("诊断页面尚未就绪");
    }
    const expression = `(async () => {
      const result = {};
      if (${network ? "true" : "false"}) {
        if (location.hostname !== '198.18.0.254') throw new Error('diagnostic navigation incomplete');
        try {
          const response = await fetch('/egress', {cache:'no-store', credentials:'omit', signal:AbortSignal.timeout(14000)});
          result.network = {status:response.status, ...await response.json()};
        } catch { result.network = {status:0, error:'probe_unavailable'}; }
      }
      return result;
    })()`;
    const response = await cdp(
      "Runtime.evaluate",
      { expression, awaitPromise: true, returnByValue: true },
      sessionId,
      16000,
    );
    if (response.exceptionDetails || !response.result?.value)
      throw new Error("浏览器诊断未完成");
    return { ...settings, ...response.result.value };
  } finally {
    try {
      // Hidden targets are owned by the CDP connection, not the context's tab
      // windows. Chromium 156 crashes after its 60s disposal timeout if a
      // hidden page still references the context. Close it before disposal.
      if (targetId) await cdp("Target.closeTarget", { targetId });
      await cdp("Target.disposeBrowserContext", { browserContextId });
      exclusions.delete(browserContextId);
    } catch {
      // If closing the page fails, leave its context alive and excluded from
      // user tabs. Disposing it anyway would recreate the browser crash.
    }
  }
}

const commandTimeout = /^Browser command timed out: ([A-Za-z][A-Za-z0-9]*\.[A-Za-z][A-Za-z0-9]*)$/;

// Fixed stage names only. A raw CDP method is not a log field: an unexpected
// method collapses to "command" so the host never records page text.
export function commandTimeoutStage(method) {
  switch (method) {
    case "Target.createTarget": return "create_target";
    case "Target.attachToTarget": return "attach_target";
    case "Target.activateTarget": return "activate_target";
    case "Runtime.evaluate": return "read_settings";
    case "Page.navigate": return "navigate";
    default:
      return typeof method === "string" && method.startsWith("Browser.") ? "window" : "command";
  }
}

// Turn a browser-control failure into a fixed status, stage and code. Unknown
// exceptions stay "internal" and do not keep the original text, which can
// carry a page address or a local path.
export function classifyAuditFailure(error) {
  const message = String(error?.message || "");
  const timed = message.match(commandTimeout);
  const stage = error instanceof AuditCommandError ? error.stage : "";
  if (timed || error?.code === "cdp_timeout") {
    return {
      status: 503,
      stage: stage || commandTimeoutStage(timed?.[1] || ""),
      code: "cdp_timeout",
      error: "浏览器控制命令超时",
    };
  }
  if (error?.code === "browser_busy") {
    return {
      status: 503,
      stage: "tab_open",
      code: "browser_busy",
      error: "浏览器正在打开标签，时区与语言稍后再采样",
    };
  }
  if (message === "Browser is starting" || /no browser is open/i.test(message)) {
    return { status: 503, stage: "readiness", code: "not_ready",
      error: message === "Browser is starting" ? message : "Failed to open new tab - no browser is open" };
  }
  // Only the request parser may report a client-side error. CDP can
  // independently return messages such as "Request too large".
  if (stage) return { status: 500, stage, code: "internal", error: "浏览器检测未能完成" };
  if (error instanceof SyntaxError || message === "Request too large") {
    return { status: 400, stage: "request", code: "invalid_request", error: "浏览器检测请求无效" };
  }
  const known = {
    "诊断时区无效": [400, "request", "invalid_timezone"],
    "诊断页面无法连接": [503, "navigate", "unreachable"],
    "诊断页面尚未就绪": [503, "navigate", "not_ready"],
    "浏览器配置诊断未完成": [500, "read_settings", "incomplete"],
    "浏览器诊断未完成": [500, "read_settings", "incomplete"],
  };
  if (Object.hasOwn(known, message)) {
    const [status, stage, code] = known[message];
    return { status, stage, code, error: message };
  }
  return { status: 500, stage: "audit", code: "internal", error: "浏览器检测未能完成" };
}

// A settings sample that starts while a tab is being created times out on the
// same Chromium target calls. Wait, bounded, and report still-busy instead of
// racing the open.
export async function waitUntilTabOpenSettles(opening, wait, limitMs = 8000) {
  const started = Date.now();
  while (opening() && Date.now() - started < limitMs) await wait(50);
  return Boolean(opening());
}
