package workbench

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

//go:embed linux-account-desktop.sh
var linuxAccountDesktopBody string

var linuxAccountDesktop = "stop_default_desktop() {\n" + stopDefaultDesktop + "\n}\n" +
	strings.Replace(linuxAccountDesktopBody, "@desktop_start_seconds@", fmt.Sprint(int(cage.ClaudeDesktopStartTimeout/time.Second)), 1)

type desktopEntry struct {
	Generation        int    `json:"generation,omitempty"`
	AccountID         string `json:"account_id,omitempty"`
	ID                string `json:"id"`
	Number            uint32 `json:"number"`
	Label             string `json:"label"`
	Running           bool   `json:"running"`
	Dedicated         bool   `json:"dedicated"`
	BrowserProfile    bool   `json:"browser_profile,omitempty"`
	AccountBound      bool   `json:"account_bound,omitempty"`
	ProxyNodeID       string `json:"proxy_node_id,omitempty"`
	BrowserStandalone bool   `json:"browser_standalone,omitempty"`
	BrowserOnly       bool   `json:"browser_only,omitempty"`
}

func (s *Server) accountDesktopsSupported() bool {
	// Both the VM and the cloud container run the same systemd user
	// sessions. A client-only controller has no guest of its own.
	return !s.clientOnly
}

// A dedicated route requires the local VM egress gate. An account window
// in a cloud container uses the environment route, with its own HOME.
func (s *Server) accountNetworksSupported() bool {
	return s.localVMStorage()
}

func (s *Server) accountDesktop(w http.ResponseWriter, r *http.Request) {
	id, action := r.PathValue("id"), r.PathValue("action")
	browser := action == "browser" || action == "browser-ip" || action == "browser-claude" || action == "browser-resume"
	if !validClaudeID(id) || !(r.Method == "GET" && (action == "vnc" || action == "vnc-credentials" || action == "clipboard" || action == "input") || r.Method == "POST" && (action == "start" || action == "stop" || action == "resize" || browser)) {
		http.NotFound(w, r)
		return
	}
	var size displaySize
	var scale string
	if action == "resize" {
		var ok bool
		if size, scale, ok = readDisplaySize(w, r); !ok {
			return
		}
	} else if r.Method == "POST" {
		var input struct{}
		if !readJSON(w, r, &input) {
			return
		}
	}
	if !s.accountDesktopsSupported() {
		http.Error(w, "此环境尚未支持独立 Desktop", http.StatusNotImplemented)
		return
	}
	if !s.vmRunning() {
		http.Error(w, "请先启动环境", 409)
		return
	}
	s.claudeAccounts.mu.Lock()
	list, err := s.loadClaudeAccounts()
	s.claudeAccounts.mu.Unlock()
	if err != nil {
		requestError(w, err)
		return
	}
	if list.displayOwner(id) == nil && list.PendingDesktop != id && (list.find(id) == nil || list.DesktopRedirects[id] != "") {
		http.NotFound(w, r)
		return
	}
	run := "/run/desktop-" + id
	switch action {
	case "input":
		// The private HOME is chosen from the authorized instance, never from
		// input text. Its IBus socket is outside the service's private /tmp.
		s.streamDesktopCommand(w, r, `exec env HOME="$HOME/.local/share/desktop-profiles/`+id+`/home" /usr/local/libexec/native-input --relay`)
		return
	case "clipboard":
		s.sharedDesktopClipboard(w, r, id)
		return
	case "vnc":
		s.streamDesktopSocket(w, r, run+"/vnc.sock")
		return
	case "vnc-credentials":
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		// A session with a settings manager renders at the density its viewer
		// names. One started by an earlier version keeps 96 DPI: its viewer
		// sizes the display in CSS pixels.
		b, err := s.guest(ctx, "systemctl is-active --quiet desktop-"+id+".service && cat "+run+`/password && `+cage.NativeInputProbe(`$HOME/.local/share/desktop-profiles/`+id+`/home`)+` && if test -f `+run+`/xsettings.pid; then printf ' %s' "$(cat `+run+`/base-display-scale 2>/dev/null)"; fi`)
		reply, ok := accountDesktopCredentials(b)
		if err != nil || !ok {
			http.Error(w, "此 Desktop 尚未启动", 409)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		jsonReply(w, reply)
		return
	case "resize":
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		output, err := s.guestQuick(ctx, accountDesktopResizeScript(id, size.Width, size.Height, scale))
		if err != nil {
			http.Error(w, "Desktop 画面尺寸未能调整", 502)
			return
		}
		displayResizeReply(w, size, scale, output)
		return
	}
	s.launchRequest(w, r, "desktop-instance-"+action, func() error {
		// Reload inside the job's operation lock. A draft can be removed or
		// its dedicated-network selection can change between admission and execution.
		s.claudeAccounts.mu.Lock()
		current, err := s.loadClaudeAccounts()
		if err != nil {
			s.claudeAccounts.mu.Unlock()
			return err
		}
		selected := current.displayOwner(id)
		// Older callers can launch by account ID only when it still
		// identifies the account's display.
		if action == "start" && selected == nil && current.PendingDesktop != id && current.DesktopRedirects[id] == "" {
			if a := current.find(id); a != nil && a.DesktopInstanceID == "" && !a.BrowserProfile {
				selected = a
			}
		}
		if action == "start" && selected != nil {
			if selected.DesktopInstanceID != "" && selected.DesktopInstanceID != id {
				s.claudeAccounts.mu.Unlock()
				return errors.New("请从原 Desktop 打开此账号")
			}
			if selected.DesktopInstanceID == "" || !selected.BrowserProfile && !selected.DesktopDedicatedNetwork {
				selected.DesktopInstanceID = id
				if !selected.DesktopDedicatedNetwork {
					selected.BrowserInstanceID, selected.BrowserProfile = id, true
				}
				err = s.saveClaudeAccounts(current)
			}
		}
		var owner claudeAccount
		if selected != nil {
			owner = *selected
		}
		s.claudeAccounts.mu.Unlock()
		if err != nil {
			return err
		}
		if selected == nil && current.PendingDesktop != id {
			return errors.New("Desktop 归属已变化，请刷新列表")
		}
		ctx := s.operationContext()
		if action == "browser-resume" {
			if !owner.BrowserProfile || !s.claudeLoginActive(owner.ID) || !validClaudeID(owner.guestID()) {
				return errors.New("授权页面已关闭")
			}
			_, err := s.guest(ctx, "exec "+accountBrowserOpener+" --account-id "+owner.BrowserInstanceID+" --login-id "+owner.guestID()+" --resume-login")
			if err != nil {
				return errors.New("授权页面已关闭")
			}
			return nil
		}
		if browser {
			page := ""
			if action == "browser-ip" {
				page = accountBrowserIPPage
			} else if action == "browser-claude" {
				page = accountBrowserClaudePage
			}
			return s.openAccountBrowserPage(ctx, owner, page)
		}
		return s.changeAccountDesktop(ctx, id, owner, action)
	})
}

// accountDesktopCredentials reads the password, whether native input is
// available and, for a session that follows its viewer, a space and the
// configured density.
func accountDesktopCredentials(b []byte) (map[string]any, bool) {
	if len(b) < 9 || (b[8] != '0' && b[8] != '1') || len(b) > 9 && b[9] != ' ' {
		return nil, false
	}
	dynamic, density := len(b) > 9, 1.0
	if dynamic {
		density = 2
		if strings.TrimSpace(string(b[10:])) == "1.5" {
			density = 1.5
		}
	}
	return map[string]any{"password": string(b[:8]), "native_input": b[8] == '1', "display_scale": density, "dynamic_scale": dynamic}, true
}

// The instance's X display is in its private /tmp and, with a dedicated
// network, in its own network namespace: the mode commands run in both, as
// the workspace user. id is a validated instance ID.
func accountDesktopResizeScript(id string, wid, hei int, scale string) string {
	run := "/run/desktop-" + id
	prelude := `pid=$(systemctl show --property=MainPID --value desktop-` + id + `.service)
test "${pid:-0}" -gt 1
display=$(cat ` + run + `/display)
case $display in ''|*[!0-9]*) exit 1 ;; esac
`
	enter := `sudo -n nsenter --target "$pid" --mount --net --setuid "$(id -u)" --setgid "$(id -g)" -- /usr/bin/env DISPLAY=":$display" XAUTHORITY=` + run + `/Xauthority /bin/bash -se`
	return displayResizeScript(run, prelude, "", enter, wid, hei, scale)
}

func (s *Server) changeAccountDesktop(parent context.Context, instance string, account claudeAccount, action string) error {
	if s.desktopAction != nil {
		return s.desktopAction(parent, instance, account, action)
	}
	var err error
	scope := "stop"
	if action == "delete" {
		scope = "delete"
	}
	starting := action == "start" || action == "browser"
	var key []byte
	if starting {
		scope = "shared"
		if account.DesktopDedicatedNetwork {
			if !s.accountNetworksSupported() {
				return errUnsupportedAccountNetwork
			}
			scope = "dedicated"
		}
		if account.ProxyNodeID != "" {
			if err = s.ensureAccountNetwork(parent, account.ID, account.ProxyNodeID); err != nil {
				return err
			}
			if account.BrowserProfile {
				if err = s.checkAccountBrowserNode(parent, account.ProxyNodeID); err != nil {
					return err
				}
			}
			scope = "node-" + account.ID
		}
		key, err = s.account.desktopKey()
		if err != nil {
			return err
		}
		defer clear(key)
		support := cage.DesktopFileSupportScript() + cage.AccountBrowserSupportScript()
		if err = s.runDesktopScript("set -euo pipefail\n"+support, 20*time.Second); err != nil {
			return err
		}
	}
	code := account.guestID()
	if code == "" {
		code = "default"
	}
	if starting && action != "browser" && validClaudeID(instance) && s.hostToolsServing() {
		prep := fmt.Sprintf("umask 077\nmkdir -p \"$HOME/.local/share/desktop-profiles/%s/data\"", instance)
		if code == "default" {
			prep += fmt.Sprintf(" \"$HOME/.local/share/desktop-profiles/%s/code\"", instance)
		}
		if prepErr := s.runDesktopScript("set -euo pipefail\n"+prep+"\n", 15*time.Second); prepErr == nil {
			s.syncHostToolsConfigNow(parent)
		}
	}
	timeout := 100 * time.Second
	if action == "start" {
		timeout = cage.ClaudeDesktopOpenTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	envPrefix := ""
	if starting && account.ProxyNodeID != "" {
		tz, lang := s.accountRegionOverrides(account.ProxyNodeID)
		if tz != "" {
			envPrefix += "CAGE_ACCOUNT_TZ=" + shellescape.Quote(tz) + " "
		}
		if lang != "" {
			envPrefix += "CAGE_ACCOUNT_LANGUAGE=" + shellescape.Quote(lang) + " "
		}
	}
	profile := "legacy"
	if account.BrowserProfile || action == "start" && validClaudeID(instance) {
		profile = "persistent"
	}
	command := fmt.Sprintf("exec env %s/bin/bash -c %s -- %s %s %s %s %s", envPrefix, shellescape.Quote(linuxAccountDesktop), instance, code, scope, profile, action)
	cmd := s.link().sshProgram(ctx, sshExecutable(), "-oLogLevel=ERROR", false, "-T", s.sshTarget(), "--", command)
	cmd.Stdin = bytes.NewReader(key)
	output, err := cmd.CombinedOutput()
	if err != nil {
		// The profile store redacts sensitive values before bounding the event.
		_ = diagnostics.New(s.profile).Record("warn", "account-desktop", fmt.Sprintf("action=%s err=%v output=%s", action, errors.Join(ctx.Err(), err), bytes.TrimSpace(output)))
		if action == "delete" {
			return errors.New("无法清理客机内的 Desktop 实例数据，暂未删除记录，请重试")
		}
		msg := "Desktop 操作失败，请确认已安装 Claude Desktop 并检查客机服务"
		if action == "browser" {
			msg = "账号浏览器未能打开，请检查 Chromium 和账号出口。"
		}
		if bytes.Contains(output, []byte("请先关闭该账号的 Desktop")) {
			return errors.New("请先关闭该账号的 Desktop，再启用账号浏览器")
		}
		if bytes.Contains(output, []byte("专属网络尚未就绪")) {
			msg = "此账号的专属网络尚未就绪"
		}
		return errors.New(msg)
	}
	if action == "start" {
		s.watchDesktopLogins()
	}
	return nil
}
