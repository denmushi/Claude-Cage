package workbench

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func claudeAuthorizationURL(raw string) bool {
	if len(raw) > 8192 || strings.ContainsAny(raw, "\r\n\t \\") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery == "" {
		return false
	}
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	if path != "/oauth/authorize" && path != "/cai/oauth/authorize" {
		return false
	}
	switch strings.ToLower(u.Host) {
	case "claude.ai", "claude.com", "console.anthropic.com", "platform.claude.com", "platform.anthropic.com":
		return true
	}
	return false
}

func (s *Server) terminalLoginLink(w http.ResponseWriter, r *http.Request) {
	var input struct {
		URL  string `json:"url"`
		Open bool   `json:"open,omitempty"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if !claudeAuthorizationURL(input.URL) {
		http.Error(w, "请选择 Claude 官方授权链接", 400)
		return
	}
	terminal := s.terminals.get(r.PathValue("id"))
	if terminal == nil {
		http.NotFound(w, r)
		return
	}
	terminal.loginLinkMu.Lock()
	defer terminal.loginLinkMu.Unlock()
	if !terminal.ownsConversation() {
		http.Error(w, "登录终端已关闭，请重新发起登录", 409)
		return
	}
	s.mu.Lock()
	ready, token := s.ready, s.credentials.Token
	s.mu.Unlock()
	if !ready {
		http.Error(w, "请先启动工作环境", 409)
		return
	}

	if !s.op.TryLock() {
		requestError(w, errTerminalBusy)
		return
	}
	defer s.op.Unlock()
	a, err := s.accountForRoute(terminal.accountID())
	if err != nil {
		requestError(w, err)
		return
	}
	if a.ID != "" && !a.BrowserProfile && s.accountDesktopsSupported() {
		a, err = s.prepareAccountBrowser(a.ID, a.guestID())
		if err != nil {
			requestError(w, err)
			return
		}
	}
	login := terminal.id
	if terminal.loginGuestID != "" {
		// Match the official CLI helper's browser and cleanup key.
		login = terminal.loginGuestID
	}
	if a.BrowserProfile {
		if err := s.openAccountBrowserPage(r.Context(), a, input.URL); err != nil {
			requestError(w, err)
			return
		}
		terminal.mu.Lock()
		terminal.loginRequested = time.Now()
		terminal.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		jsonReply(w, map[string]string{"desktop_instance_id": a.BrowserInstanceID, "account_id": a.ID})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	open := map[string]any{"login": login, "url": input.URL, "private": false}
	if a.Source != "" {
		open["account"] = a.ID
	}
	if a.ProxyNodeID != "" {
		if err := s.ensureAccountNetwork(ctx, a.ID, a.ProxyNodeID); err != nil {
			requestError(w, err)
			return
		}
		open["route"] = a.ID
	}
	payload, _ := json.Marshal(open)
	data, err := s.guestAPI(ctx, token, "POST", "/login-open", payload)
	if terminal.loginGuestID == "" {
		terminal.loginLinkCleanup.Do(func() {
			go func() {
				lifetime := s.lifetimeContext()
				select {
				case <-lifetime.Done():
					return
				case <-terminal.done:
				}
				terminal.loginLinkMu.Lock()
				defer terminal.loginLinkMu.Unlock()
				ctx, cancel := context.WithTimeout(lifetime, 8*time.Second)
				defer cancel()
				body, _ := json.Marshal(map[string]string{"login": login})
				_, _ = s.guestAPI(ctx, token, "POST", "/login-finish", body)
			}()
		})
	}
	var tab struct {
		ID string `json:"id"`
	}
	if err != nil || json.Unmarshal(data, &tab) != nil || tab.ID == "" {
		http.Error(w, "Cage 浏览器未能打开授权页，请检查浏览器连接并重试", 502)
		return
	}
	terminal.mu.Lock()
	terminal.loginRequested = time.Now()
	terminal.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	jsonReply(w, map[string]any{"id": tab.ID, "incognito": false})
}
