//go:build !windows

package workbench

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
)

// Two independent sign-ins may resolve to the same (manual-only) account.
// Neither a global draft nor the pool scheduler should capture the other tab.
func TestCodeLoginReturnsToEachInitiatingTerminal(t *testing.T) {
	s := testServer(t)
	home := t.TempDir()
	project, _ := filepath.EvalSymlinks(t.TempDir())
	s.ready = true
	s.desktopAction = func(_ context.Context, instance string, a claudeAccount, action string) error {
		if action != "browser" || instance != a.BrowserInstanceID || !validClaudeID(instance) {
			t.Errorf("wrong account browser %s", instance)
		}
		return nil
	}
	s.preferences.Workspace = project
	if err := writePrivate(filepath.Join(s.profile, "environment.json"), map[string]string{"directory": project}); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 24)
	list := claudeAccountList{Accounts: []claudeAccount{{ID: id, Email: "existing@example.org", Source: "managed", Status: "ready", Enabled: false}}}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	s.claudeAccounts.probe = func(_ context.Context, guest string) (claudeGuestSnapshot, error) {
		return claudeGuestSnapshot{LoggedIn: true, Email: "existing@example.org"}, nil
	}
	var discarded atomic.Int32
	s.claudeAccounts.discardProfile = func(context.Context, string) error {
		discarded.Add(1)
		return nil
	}
	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		if strings.Contains(command, "claude-account login") {
			return "read confirmation"
		}
		if strings.Contains(command, "exec bash -i") {
			return "exec cat"
		}
		return "echo '{}'"
	})
	t.Cleanup(func() { s.beginClose(); s.terminals.close(); s.activities.Wait() })
	var logins []*terminalSession
	for _, allow := range []bool{false, true} {
		payload, _ := json.Marshal(map[string]any{"kind": "claude", "workspace": project, "claude_account_id": "login", "auto_handoff": allow})
		w := request(s, "POST", "/api/terminals", s.origin, string(payload), true)
		var result struct{ ID, Kind, Workspace string }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Kind != "claude-login" || result.Workspace != project {
			t.Fatalf("login admission %d %s", w.Code, w.Body)
		}
		logins = append(logins, s.terminals.get(result.ID))
	}
	if logins[0].browserInstanceID != logins[0].loginGuestID || logins[1].browserInstanceID != logins[1].loginGuestID || logins[0].loginGuestID == logins[1].loginGuestID || !validClaudeID(logins[0].loginGuestID) {
		t.Fatal("login drafts were shared")
	}
	for i, login := range logins {
		if err := login.enqueueInput(t.Context(), "confirmed\r"); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		var record *mobileRecord
		for time.Now().Before(deadline) {
			next := s.terminals.get(login.id)
			summary := next.summary()
			if next != login && summary["cli_session_id"] != "" {
				s.mobileCLI.mu.Lock()
				record, _ = s.mobileCLI.record(s.profile, summary["cli_session_id"].(string))
				s.mobileCLI.mu.Unlock()
				if record != nil {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		if record == nil {
			t.Fatal("Code did not replace completed login", login.summary())
		}
		want := []string{"wait", "allow"}[i]
		if record.SwitchPolicy != want || record.Account.ID != id || record.Account.GuestID != id || record.Workspace != project {
			t.Fatalf("wrong startup binding or quota policy: %+v", record)
		}
	}
	if discarded.Load() != 0 {
		t.Fatal("completed logins discarded their directories")
	}
}

func TestAbandonedCodeLoginDiscardsItsUnusedProfile(t *testing.T) {
	s := testServer(t)
	home := t.TempDir()
	project, _ := filepath.EvalSymlinks(t.TempDir())
	s.ready = true
	s.desktopAction = func(_ context.Context, instance string, a claudeAccount, action string) error {
		if action != "browser" || instance != a.BrowserInstanceID || !validClaudeID(instance) {
			t.Errorf("wrong account browser %s", instance)
		}
		return nil
	}
	s.preferences.Workspace = project
	if err := writePrivate(filepath.Join(s.profile, "environment.json"), map[string]string{"directory": project}); err != nil {
		t.Fatal(err)
	}
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) { return claudeGuestSnapshot{}, nil }
	discarded := make(chan string, 1)
	s.claudeAccounts.discardProfile = func(_ context.Context, id string) error {
		discarded <- id
		return nil
	}
	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		if strings.Contains(command, "claude-account login") {
			return "read confirmation"
		}
		return "echo '{}'"
	})
	t.Cleanup(func() { s.beginClose(); s.terminals.close(); s.activities.Wait() })
	existingID := strings.Repeat("a", 24)
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{
		{ID: existingID, Source: "managed", Email: "existing@example.org", Status: "logged-out"},
	}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, account string
		dismiss       bool
	}{
		{"login exits", "login", false},
		{"close new tab", "login", true},
		{"close existing account login", existingID, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, _ := json.Marshal(map[string]any{"kind": "claude", "workspace": project, "claude_account_id": tc.account})
			w := request(s, "POST", "/api/terminals", s.origin, string(payload), true)
			var result struct{ ID, Kind string }
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Kind != "claude-login" {
				t.Fatalf("login admission %d %s", w.Code, w.Body)
			}
			login := s.terminals.get(result.ID)
			if tc.dismiss {
				if w := request(s, "DELETE", "/api/terminals/"+result.ID, s.origin, "", true); w.Code != http.StatusOK {
					t.Fatalf("close login tab: %d %s", w.Code, w.Body)
				}
			} else if err := login.enqueueInput(t.Context(), "closed\r"); err != nil {
				t.Fatal(err)
			}
			s.activities.Wait()
			if !tc.dismiss {
				dismissed, kept := s.terminals.dismissEnded([]terminalTarget{targetOf(login)})
				if len(dismissed) != 1 || dismissed[0] != login.id || len(kept) != 0 {
					t.Errorf("unsuccessful login was never released for cleanup: dismissed=%v kept=%v", dismissed, kept)
				}
			}
			select {
			case id := <-discarded:
				if tc.account == existingID || id != login.loginGuestID {
					t.Fatalf("discarded %s for login in %s", id, login.loginGuestID)
				}
			default:
				if tc.account != existingID {
					t.Fatal("abandoned Code login kept its active directory")
				}
			}
		})
	}
}

func TestObservedLoginPreservesSiblingSession(t *testing.T) {
	s, id, project := metadataFixture(t)
	a, b := strings.Repeat("a", 24), strings.Repeat("b", 24)
	accounts := claudeAccountList{Accounts: []claudeAccount{
		{ID: a, Email: "a@example.org", Source: "managed", Status: "ready", HandoffGroup: "test"},
		{ID: b, Email: "b@example.org", Source: "managed", Status: "ready", HandoffGroup: "test", Enabled: true}}}
	if err := s.saveClaudeAccounts(accounts); err != nil {
		t.Fatal(err)
	}
	s.claudeAccounts.probe = func(_ context.Context, dir string) (claudeGuestSnapshot, error) {
		return claudeGuestSnapshot{LoggedIn: true, Email: "b@example.org"}, nil
	}
	first, _ := s.mobileCLI.record(s.profile, id)
	first.Account = claudeSelection{a, a, claudeIdentityHash("a@example.org", "")}
	first.Connection = "22222222-2222-4222-8222-222222222222"
	first.Launcher = "claude"
	// The first session owns the browser. Both terminals retain their own
	// connection IDs and private histories while observing the same directory.
	other := *first
	other.ID = "00000000-0000-4000-8000-000000000001"
	other.Connection = "11111111-1111-4111-8111-111111111111"
	other.TerminalID = "other"
	for _, rec := range []*mobileRecord{first, &other} {
		if err := writePrivate(mobileRecordPath(s.profile, rec.ID), rec); err != nil {
			t.Fatal(err)
		}
		terminal := newTerminalSession(nil)
		terminal.id, terminal.sharedID, terminal.connectionID, terminal.claudeAccountID = rec.TerminalID, rec.ID, rec.Connection, a
		terminal.closed = true
		close(terminal.done)
		s.terminals.sessions[rec.TerminalID] = terminal
	}
	mobileTestSSHRewrite(t, s, project, []string{"HOME=" + project, "PATH=/usr/bin:/bin"}, func(string) string { return `echo '{"ok":true}'` })
	for _, rec := range []*mobileRecord{&other, first} {
		state := codeLoginObservation{current: codeLoginHint{Stamp: "1", Subject: claudeIdentityHash("b@example.org", ""), Owner: first.Connection}, connection: rec.Connection}
		if !s.observeCodeLogin(t.Context(), rec.snapshot(), &state) {
			t.Fatal("ignored changed identity")
		}
		got, _ := s.mobileCLI.record(s.profile, rec.ID)
		if rec == first {
			if got.Account.ID != b || got.Account.GuestID != a {
				t.Fatal("login owner did not retain its actual directory", got.Account)
			}
		} else if got.Account != rec.Account || !strings.Contains(s.terminals.get(rec.TerminalID).summary()["login_notice"].(string), "已停止") {
			t.Fatal("sibling was rebound", got.Account)
		}
	}
}

func TestUnboundCodeLoginNeedsItsOwnRequestWhenSharingProfile(t *testing.T) {
	var manager terminalManager
	first, second := newTerminalSession(nil), newTerminalSession(nil)
	first.kind, second.kind = "claude", "claude"
	manager.sessions = map[string]*terminalSession{"first": first}
	if !manager.ownsLoginRequest(first, "default", true) {
		t.Fatal("a single unbound terminal should detect its initial login")
	}
	manager.sessions["second"] = second
	if manager.ownsLoginRequest(first, "default", true) {
		t.Fatal("ambiguous initial login claimed by a terminal")
	}
	second.loginRequested = time.Now()
	if manager.ownsLoginRequest(first, "default", true) || !manager.ownsLoginRequest(second, "default", true) {
		t.Fatal("new login attributed to the wrong terminal")
	}
}

func TestObservedLoginDoesNotActOnAReassignedTerminal(t *testing.T) {
	for _, source := range []string{"sibling", "owner"} {
		t.Run(source, func(t *testing.T) {
			s, id, _ := metadataFixture(t)
			a, b := strings.Repeat("a", 24), strings.Repeat("b", 24)
			if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{
				{ID: a, Email: "a@example.org", Source: "managed", Status: "ready"},
				{ID: b, Email: "b@example.org", Source: "managed", Status: "ready"},
			}}); err != nil {
				t.Fatal(err)
			}
			record, err := s.mobileCLI.record(s.profile, id)
			if err != nil {
				t.Fatal(err)
			}
			record.Launcher, record.Connection = "claude", "22222222-2222-4222-8222-222222222222"
			record.Account = claudeSelection{ID: a, GuestID: a, Subject: claudeIdentityHash("a@example.org", "")}
			if err := writePrivate(mobileRecordPath(s.profile, id), record); err != nil {
				t.Fatal(err)
			}
			tab := s.terminals.get(record.TerminalID)
			tab.closed, tab.connectionID, tab.claudeAccountID = false, record.Connection, a
			// Discovery reassigns the same PTY on /clear while auth status is in flight.
			s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
				tab.mu.Lock()
				tab.sharedID = "11111111-1111-4111-8111-111111111111"
				tab.mu.Unlock()
				return claudeGuestSnapshot{LoggedIn: true, Email: "b@example.org"}, nil
			}
			hint := codeLoginHint{Stamp: "2", Subject: claudeIdentityHash("b@example.org", ""), Owner: "sibling"}
			if source == "owner" {
				hint.Owner = record.Connection
			}
			state := codeLoginObservation{current: hint, connection: record.Connection}
			s.observeCodeLogin(t.Context(), record.snapshot(), &state)
			got, err := s.mobileCLI.record(s.profile, id)
			if err != nil {
				t.Fatal(err)
			}
			if got.Account != record.Account || tab.loginNotice != "" || tab.claudeAccountID != a {
				t.Fatalf("stale login changed history or terminal: account=%+v terminal=%v", got.Account, tab.summary())
			}
			if err := tab.enqueueInput(t.Context(), "hello"); err != nil {
				t.Fatalf("the new session cannot accept input: %v", err)
			}
		})
	}
}

func TestCloudBackgroundLoginUsesDedicatedBrowser(t *testing.T) {
	s := testServer(t)
	s.ready = true
	home := t.TempDir()
	project, _ := filepath.EvalSymlinks(t.TempDir())
	s.preferences.Workspace = project
	if err := writePrivate(filepath.Join(s.profile, "environment.json"), map[string]string{"directory": project}); err != nil {
		t.Fatal(err)
	}
	engine := filepath.Join(home, "podman")
	r, err := containerenv.Configure(s.profile, containerenv.Config{Engine: "podman", Executable: engine, Image: "sha256:" + strings.Repeat("a", 64), CPUs: 1, MemoryBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	installContainerFixture(t, engine, r, true)
	var opened string
	s.desktopAction = func(_ context.Context, instance string, a claudeAccount, action string) error {
		if action != "browser" || instance != a.BrowserInstanceID || a.ProxyNodeID != "" {
			t.Errorf("unexpected browser %s", instance)
		}
		opened = instance
		return nil
	}
	s.claudeAccounts.probe = func(_ context.Context, id string) (claudeGuestSnapshot, error) {
		if id == "default" {
			return claudeGuestSnapshot{}, nil
		}
		return claudeGuestSnapshot{LoggedIn: true, Email: "cloud@example.org"}, nil
	}
	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		if strings.Contains(command, "claude-account login") && strings.Contains(command, "ACCOUNT_BROWSER=") {
			return "read confirmation"
		}
		return "exit 1"
	})
	t.Cleanup(func() { s.beginClose(); s.terminals.close(); s.activities.Wait() })
	w := request(s, "POST", "/api/terminals", s.origin, `{"kind":"claude-login","background_login":true,"login_proxy_node":""}`, true)
	var session struct {
		ID      string
		Browser string `json:"browser_instance_id"`
		Account string `json:"claude_account_id"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &session) != nil || !validClaudeID(opened) || session.Browser != opened {
		t.Fatalf("missing login target: %d %s", w.Code, w.Body)
	}
	terminal := s.terminals.get(session.ID)
	if terminal == nil {
		t.Fatal("authorization did not wait for its own browser")
	}
	if err := terminal.enqueueInput(t.Context(), "confirmed\r"); err != nil {
		t.Fatal(err)
	}
	s.terminals.workers.Wait()
	list, err := s.loadClaudeAccounts()
	a := list.find(session.Account)
	if err != nil || a == nil || a.Status != "ready" || a.BrowserInstanceID != opened || list.PendingLogin != "" || s.terminals.get(session.ID) != nil {
		t.Fatal("login did not return a bound account", list, err)
	}
}
