package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

const browserResponseLimit = 1 << 20
const browserOrigin = "http://127.0.0.1:18500"

// browserClient owns host connections to the guest browser controller. Closing
// it cancels those connections; the guest browser process remains untouched.
type browserClient struct {
	ctx    context.Context
	cancel context.CancelFunc
	http   *http.Client
}

func newBrowserClient(parent context.Context) *browserClient {
	ctx, cancel := context.WithCancel(parent)
	return &browserClient{ctx: ctx, cancel: cancel, http: &http.Client{
		Transport:     &http.Transport{Proxy: nil, IdleConnTimeout: 30 * time.Second, MaxIdleConnsPerHost: 4, DialContext: (&net.Dialer{Timeout: 8 * time.Second}).DialContext},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") },
	}}
}

func (c *browserClient) closeIdle() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func (c *browserClient) close() {
	c.cancel()
	c.http.CloseIdleConnections()
}

// net/http detaches a dial from request cancellation so it can pool the
// resulting connection. Preserve only the signal needed while queued for SSH.
type browserRequestDoneKey struct{}

// The response owns cancellation until its body is closed. This also covers
// event subscriptions, whose lifetime extends beyond receiving HTTP headers.
func (c *browserClient) open(parent context.Context, token, method, path, contentType string, body io.Reader, length int64, timeout time.Duration) (*http.Response, error) {
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(c.ctx, cancel)
	finish := func() { stop(); cancel() }
	if timeout > 0 {
		var cancelTimeout context.CancelFunc
		ctx, cancelTimeout = context.WithTimeout(ctx, timeout)
		finish = func() { stop(); cancelTimeout(); cancel() }
	}
	ctx = context.WithValue(ctx, browserRequestDoneKey{}, ctx.Done())
	req, err := http.NewRequestWithContext(ctx, method, browserOrigin+path, body)
	if err != nil {
		finish()
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", contentType)
		req.ContentLength = length
	}
	response, err := c.http.Do(req)
	if err != nil {
		finish()
		return nil, err
	}
	response.Body = &browserResponseBody{ReadCloser: response.Body, finish: finish}
	return response, nil
}

type browserResponseBody struct {
	io.ReadCloser
	finish func()
}

func (b *browserResponseBody) Close() error {
	b.finish()
	return b.ReadCloser.Close()
}

func (c *browserClient) request(ctx context.Context, token, method, path string, body []byte) ([]byte, error) {
	timeout := 5 * time.Second
	switch path {
	case "/new", "/login-open", "/editor":
		timeout = 25 * time.Second
	case "/audit", "/paste-image", "/tailnet":
		timeout = 20 * time.Second
	case "/editor-restart":
		timeout = 30 * time.Second
	case "/extensions":
		timeout = 25 * time.Second
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	response, err := c.open(ctx, token, method, path, "application/json", reader, int64(len(body)), timeout)
	if err != nil {
		failure := browserTransportError(browserOperation(path), err, "请确认环境仍在运行，并重新连接浏览器；持续失败时在设置中导出诊断包。")
		route, _, _ := strings.Cut(path, "?")
		diagnostics.Log("warn", "browser", fmt.Sprintf("operation=%s transport=%v", route, failure))
		return nil, failure
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, browserResponseLimit+1))
	if err != nil {
		return nil, browserTransportError(browserOperation(path), err, "浏览器结果没有完整返回，请重新连接后核对本次操作是否已生效。")
	}
	if len(data) > browserResponseLimit {
		return nil, errors.New(browserOperation(path) + "失败：浏览器返回的数据超过 1 MiB，已停止读取。请关闭不再使用的标签页或扩展后再试；持续出现时导出诊断包。")
	}
	if response.StatusCode != http.StatusOK {
		route, _, _ := strings.Cut(path, "?")
		if response.StatusCode == http.StatusUnauthorized {
			// The controller rejected the bearer token after SSH had already
			// authenticated. Keep this distinct from an sshd handshake refusal.
			diagnostics.Log("warn", "browser", "operation="+route+" stage=controller_auth http=401")
			return nil, browserServiceStatusFailure(route, response.StatusCode)
		}
		var result struct {
			Error string `json:"error"`
			Code  string `json:"code"`
			Stage string `json:"stage"`
		}
		_ = json.Unmarshal(data, &result)
		stage, code := knownAuditFields(result.Stage, result.Code)
		// Older guests sent Node's ENOSPC message in a 400. Never forward
		// the raw message: it can contain a private path.
		if path == "/homepage" && ((response.StatusCode == http.StatusInsufficientStorage && result.Code == "disk_full") ||
			(response.StatusCode == http.StatusBadRequest && strings.HasPrefix(result.Error, "ENOSPC:"))) {
			diagnostics.Log("warn", "browser", "operation=/homepage reason=disk_full")
			return nil, errors.New("客机磁盘空间不足，无法保存浏览器主页。请在设置的“环境与恢复”中查看客机磁盘用量并清理 APT 安装包缓存，再重新检测。")
		}
		if code == "" && commandTimedOut(result.Error) {
			code = "cdp_timeout"
			if stage == "" {
				stage = commandTimeoutStage(result.Error)
			}
		}
		if code == "cdp_timeout" || code == "browser_busy" {
			diagnostics.Log("warn", "browser", fmt.Sprintf("operation=%s http=%d stage=%s code=%s", route, response.StatusCode, stage, code))
			return nil, withAuditClass(browserControlFailure(path, code), stage, code)
		}
		if result.Error == "Browser is starting" {
			diagnostics.Log("warn", "browser", fmt.Sprintf("operation=%s http=%d reason=%s%s", route, response.StatusCode, result.Error, auditFieldSuffix(stage, code)))
			return nil, withAuditClass(usererror.Coded("browser.control.starting", browserOperation(path), "浏览器仍在启动", "请等待启动完成后再操作。", nil), stage, code)
		}

		known := map[string]string{
			"Tab no longer exists": "标签页已关闭。请重新打开网页后再操作。",
			"Input target changed": "接收内容的页面已切换。请回到原页面并重新点击输入框。",
			"Image target changed": "接收图片的页面已切换。请回到原页面并重新点击输入框。",
			"Copy target changed":  "要复制内容的页面已切换。请回到原页面重新复制。",
			"Image too large":      "图片超过允许大小。请缩小图片后重新粘贴。",
			"Invalid PNG":          "图片不是有效的 PNG 文件。请重新复制或导出图片。",
			"Only HTTP(S) URLs without credentials are accepted":         "网址中包含账号或密码。请使用不带登录凭据的 http 或 https 网址。",
			"Only HTTP(S) URLs and supported browser pages are accepted": "不支持这个网址类型。请使用 http 或 https 网址。",
			"Unknown browser action":                                     "浏览器组件不支持这次操作。请更新环境组件后再试。",
			"Split controller unavailable":                               "分屏组件没有就绪。请更新环境组件后重新打开分屏。",
			"Editor authentication is unavailable":                       "编辑器的本地登录会话不可用。请从 Cage 重新打开编辑器。",
			"Editor is not installed":                                    "请先在设置中更新环境工具，再打开编辑器。",
			"文件接收网页已切换，请返回原网页重试":                                         "文件接收网页已切换，请返回原网页重试。",
			"浏览器组件未能恢复，请重启环境":                                            "浏览器组件未能恢复，请保存工作后重启环境。",
			"不同浏览会话不能分屏":                                                 "所选页面属于不同浏览会话，无法放在同一个分屏中。请在同一会话中打开两个网页。",
			"无痕标签暂不支持双网页分屏":                                              "无痕标签暂不支持双网页分屏。请使用普通标签页。",
			"设置页请在单个浏览器窗格内使用":                                            "设置页请在单个浏览器窗格内使用。请先退出分屏。",
			"扩展 ZIP 不能超过 32 MB":                                          "扩展 ZIP 不能超过 32 MB。请缩小扩展包后重新导入。",
			"网页已切换，请重新打开 Cookie 管理":                                      "网页已切换。请重新打开 Cookie 管理。",
			"当前标签不可管理 Cookie":                                            "当前标签不可管理 Cookie。请切换到普通网页标签。",
			"当前页面没有网站 Cookie，请选择所有网站":                                    "当前页面没有网站 Cookie。请选择所有网站。",
			"Cookie 操作无效":                                                "Cookie 操作参数无效。请核对 mode、scope、query 与 page。",
			"请选择要删除的 Cookie":                                             "请选择要删除的 Cookie。",
			"诊断时区无效":                                                     "诊断时区无效。请重新应用时区设置后再试。",
			"浏览器配置诊断未完成":                                                 "浏览器配置诊断未完成。请重新检测，或重启环境后再试。",
			"诊断页面无法连接":                                                   "浏览器诊断页面无法连接。请重新检测，或重启环境后再试。",
			"诊断页面尚未就绪":                                                   "浏览器诊断页面尚未就绪。请重新检测，或重启环境后再试。",
			"浏览器诊断未完成":                                                   "浏览器诊断未完成。请重新检测，或重启环境后再试。",
			"Failed to open new tab - no browser is open":                "浏览器当前没有打开的窗口。请打开任意浏览器标签页或更新环境组件后再试。",
			"Browser window did not change state":                        "浏览器窗口状态切换超时，请重试。",
			"登录任务无效":                                                     "登录任务无效，请重新发起授权。",
			"仅可打开官方登录地址":                                                 "仅可打开官方登录地址。",
			"授权账号无效":                                                     "授权账号无效，请刷新账号列表后重试。",
			"授权页面未能打开":                                                   "浏览器未能打开授权页面，请检查浏览器状态并重试。",
			"账号出口无效":                                                     "账号独立出口配置无效，请检查节点设置后重试。",
		}
		if reason := known[result.Error]; reason != "" {
			diagnostics.Log("warn", "browser", fmt.Sprintf("operation=%s http=%d reason=%s%s", route, response.StatusCode, result.Error, auditFieldSuffix(stage, code)))
			return nil, withAuditClass(errors.New(browserOperation(path)+"失败："+reason), stage, code)
		}
		diagnostics.Log("warn", "browser", fmt.Sprintf("operation=%s http=%d%s", route, response.StatusCode, auditFieldSuffix(stage, code)))
		return nil, withAuditClass(browserServiceStatusFailure(path, response.StatusCode), stage, code)
	}
	return data, nil
}

func (c *browserClient) events(ctx context.Context, token string) (io.ReadCloser, error) {
	response, err := c.open(ctx, token, http.MethodGet, "/events", "", nil, 0, 0)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, serviceHTTPFailure("接收浏览器状态", response.StatusCode)
	}
	return response.Body, nil
}

func (c *browserClient) file(ctx context.Context, token, method, path string, body io.Reader, length int64) (*http.Response, error) {
	return c.open(ctx, token, method, path, "application/octet-stream", body, length, 30*time.Minute)
}

// Guests built before the audit stage/code response sent a CDP timeout as this
// exact 400 sentence. Newer guests send stage and code, and commandTimeoutStage
// is not used. Delete this pattern and commandTimeoutStage once those older
// guest images no longer need to be read — a Cage release that no longer
// accepts a guest from before this classification.
var commandTimeoutPattern = regexp.MustCompile(`^Browser command timed out: ([A-Za-z][A-Za-z0-9]*\.[A-Za-z][A-Za-z0-9]*)$`)

func commandTimedOut(message string) bool {
	return commandTimeoutPattern.MatchString(message)
}

// commandTimeoutStage mirrors commandTimeoutStage in browser-audit.mjs, but
// only for the legacy sentence above. The JavaScript copy is what a current
// guest reports. Do not add stages here that the guest does not already send.
func commandTimeoutStage(message string) string {
	match := commandTimeoutPattern.FindStringSubmatch(message)
	if len(match) != 2 {
		return "command"
	}
	switch match[1] {
	case "Target.createTarget":
		return "create_target"
	case "Target.attachToTarget":
		return "attach_target"
	case "Target.activateTarget":
		return "activate_target"
	case "Runtime.evaluate":
		return "read_settings"
	case "Page.navigate":
		return "navigate"
	}
	if strings.HasPrefix(match[1], "Browser.") {
		return "window"
	}
	return "command"
}

func knownAuditFields(stage, code string) (string, string) {
	switch stage {
	case "tab_open", "create_target", "attach_target", "activate_target", "read_settings", "navigate", "window", "command", "readiness", "request", "audit":
	default:
		stage = ""
	}
	switch code {
	case "cdp_timeout", "browser_busy", "not_ready", "unreachable", "incomplete", "internal", "invalid_timezone", "invalid_request":
	default:
		code = ""
	}
	return stage, code
}

// classifiedBrowserError carries the stage and code already accepted by
// knownAuditFields. The original guest text stays on the inner error only
// when that error is one of the fixed messages.
type classifiedBrowserError struct {
	stage, code string
	err         error
}

func withAuditClass(err error, stage, code string) error {
	if err == nil || (stage == "" && code == "") {
		return err
	}
	return classifiedBrowserError{stage: stage, code: code, err: err}
}

func (e classifiedBrowserError) Error() string { return e.err.Error() }
func (e classifiedBrowserError) Unwrap() error { return e.err }

func auditFieldSuffix(stage, code string) string {
	if stage == "" && code == "" {
		return ""
	}
	return fmt.Sprintf(" stage=%s code=%s", stage, code)
}

func browserControlFailure(path, code string) error {
	switch code {
	case "browser_busy":
		return usererror.Coded("browser.control.busy", browserOperation(path), "浏览器正在打开标签，这次操作暂时无法完成", "请稍候再试。", nil)
	default:
		return usererror.Coded("browser.control.timeout", browserOperation(path), "浏览器控制暂时无响应，命令超时", "请稍候再试；若正在打开标签，等待页面出现后再操作。", nil)
	}
}

// browserServiceStatusFailure names an HTTP failure from the browser controller
// when the body has no recognized stage. Callers keep or retry the lease by
// this code, not by the Chinese sentence.
func browserServiceStatusFailure(path string, status int) error {
	switch status {
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return usererror.Coded("browser.control.unavailable", browserOperation(path), "环境内的服务尚未就绪或已停止响应", "请先确认环境已启动；等待后仍无法连接时，查看环境设置中的组件状态。", nil)
	case http.StatusGatewayTimeout:
		return usererror.Coded("browser.control.gateway_timeout", browserOperation(path), "等待环境内服务响应超时", "请检查环境负载并稍后再试；持续超时则导出诊断包。", nil)
	default:
		return serviceHTTPFailure(browserOperation(path), status)
	}
}
