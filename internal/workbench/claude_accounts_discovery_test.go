package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestClaudeDefaultDiscoveryJoinAndLiveIdentity(t *testing.T) {
	s := testServer(t)
	s.ready = true
	at := time.Now().Unix()
	a := claudeGuestSnapshot{LoggedIn: true, Email: "a@example.org", Organization: "personal", Quota: &claudeQuota{ObservedAt: at, FiveHour: &claudeWindow{UsedPercentage: 37, ResetsAt: at + 300}}}
	b := claudeGuestSnapshot{LoggedIn: true, Email: "b@example.org", Organization: "work"}
	current := a
	var unavailable bool
	var probes int
	s.claudeAccounts.probe = func(_ context.Context, id string) (claudeGuestSnapshot, error) {
		if id != "default" {
			t.Errorf("unexpected probe %q", id)
		}
		probes++
		if unavailable {
			return claudeGuestSnapshot{}, errors.New("SSH unavailable")
		}
		return current, nil
	}
	panel := func() claudePanel {
		t.Helper()
		w := request(s, "GET", "/api/claude-accounts", "", "", true)
		var v claudePanel
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatal(w.Code, w.Body)
		}
		return v
	}
	join := func(person claudeGuestSnapshot, status int) {
		t.Helper()
		w := request(s, "POST", "/api/claude-accounts", s.origin, `{"action":"join","identity":"`+person.subject()+`"}`, true)
		if w.Code != status {
			t.Fatalf("join got %d, want %d (%s)", w.Code, status, w.Body)
		}
	}
	if v := panel(); v.DetectionStatus != "ready" || len(v.Accounts) != 1 || v.Accounts[0].Email != a.Email || v.Accounts[0].Enabled {
		t.Fatal(v)
	}
	_ = panel()
	if probes != 1 {
		t.Fatal("panel did not cache initial probe", probes)
	}
	if _, err := os.Stat(filepath.Join(s.profile, "claude-accounts.json")); err != nil {
		t.Fatal("discovered identity was not archived")
	}
	current = b
	join(a, 409)
	current = a
	join(a, 200)
	choice, err := s.selectClaudeAccount("", false, "/p")
	if err != nil || choice.Subject != a.subject() || choice.GuestID != "default" || !validClaudeID(choice.ID) {
		t.Fatal(choice, err)
	}
	current = b
	if _, err = s.selectClaudeAccount("", false, "/p"); err == nil {
		t.Fatal("selected a default identity that was no longer present")
	}
	if v := panel(); len(v.Accounts) != 2 || v.Accounts[1].Email != b.Email || v.Accounts[1].Enabled || v.Accounts[0].Status != "changed" {
		t.Fatal(v)
	}
	join(b, 200)
	joined, err := s.selectClaudeAccount("", false, "/p")
	if err != nil || joined.ID == choice.ID || joined.Subject != b.subject() || choice.Subject != a.subject() {
		t.Fatalf("selection lost the original snapshot: %+v %+v %v", choice, joined, err)
	}
	if v := panel(); v.Detected != nil || len(v.Accounts) != 2 || v.Accounts[1].Quota != nil {
		t.Fatalf("inherited A's quota or registered B twice: %+v", v)
	}
	unavailable = true
	if _, err = s.selectClaudeAccount("", false, "/p"); err == nil {
		t.Fatal("stale default identity passed a failed live check")
	}
	if v := panel(); v.DetectionStatus != "unavailable" || v.DetectionError == "" || v.Detected != nil {
		t.Fatal(v)
	}
	if _, err = s.selectClaudeAccount(choice.ID, true, ""); err == nil {
		t.Fatal("login tool could mutate default credentials")
	}
}

func TestClaudeDefaultManagedDuplicateAndFallback(t *testing.T) {
	s := testServer(t)
	read := claudeGuestSnapshot{LoggedIn: true, Email: "managed@example.org", Organization: "team"}
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) { return read, nil }
	list := claudeAccountList{Accounts: []claudeAccount{
		{ID: strings.Repeat("a", 24), Source: "managed", Email: read.Email, Organization: read.Organization, Enabled: true, Status: "ready"},
		{ID: strings.Repeat("b", 24), Source: "default", Email: "old@example.org", Organization: "team", Enabled: true, Status: "ready"},
	}}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	s.ready = true
	v, _, err := s.claudePanelView(context.Background())
	if err != nil || v.Detected != nil || v.Accounts[1].Status != "changed" {
		t.Fatal(v, err)
	}
	if err = s.joinClaudeDefault(context.Background(), read.subject()); err != nil {
		t.Fatal(err)
	}
	noReadings := func(context.Context, []string) (map[string]claudeGuestQuota, error) { return nil, nil }
	selection, err := s.allocateClaudeAccount(list, "", noReadings)
	if err != nil || selection.ID != list.Accounts[0].ID || selection.GuestID != selection.ID || selection.Subject != read.subject() {
		t.Fatal(selection, err)
	}
	got, _ := s.loadClaudeAccounts()
	if len(got.Accounts) != 2 {
		t.Fatal("second copy of the same subscribed identity")
	}
}

func TestClaudeOneStepLoginSurvivesLockAndRestart(t *testing.T) {
	s := testServer(t)
	var current claudeGuestSnapshot
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) { return current, nil }
	// The first request only reserves a private directory for the official CLI.
	login, err := s.selectClaudeAccount("", true, "")
	if err != nil || !validClaudeID(login.ID) || login.GuestID != login.ID {
		t.Fatal(login, err)
	}
	retry, err := s.selectClaudeAccount("", true, "")
	if err != nil || login != retry {
		t.Fatal("retry created another profile", login, retry, err)
	}
	list, _ := s.loadClaudeAccounts()
	if len(list.Accounts) != 0 || list.PendingLogin != login.ID {
		t.Fatal("pending attempt exposed an account")
	}
	if legacy, err := s.selectClaudeAccount("", false, ""); err != nil || legacy.ID != "" {
		t.Fatal("pending login blocked existing workflow", legacy, err)
	}
	s.account.lock()
	current = claudeGuestSnapshot{LoggedIn: true, Email: "real@example.org", Organization: "work", Plan: "pro"}
	if err = s.confirmClaudeLogin(context.Background(), login.ID); err == nil {
		t.Fatal("registered while locked")
	}
	s.account.setKey(make([]byte, 32))
	restarted := &Server{profile: s.profile, account: s.account, ready: true}
	restarted.claudeAccounts.probe = func(_ context.Context, id string) (claudeGuestSnapshot, error) {
		if id == "default" {
			return claudeGuestSnapshot{}, nil
		}
		if id != login.ID {
			t.Fatal("opened wrong profile", id)
		}
		return current, nil
	}
	v, _, err := restarted.claudePanelView(context.Background())
	if err != nil || len(v.Accounts) != 1 || v.Accounts[0].ID != login.ID || v.Accounts[0].Label != current.Email || v.Accounts[0].Enabled || v.Accounts[0].Status != "ready" || v.Accounts[0].Source != "managed" {
		t.Fatalf("successful login was not recovered: %+v %v", v, err)
	}
	list, _ = restarted.loadClaudeAccounts()
	if list.PendingLogin != "" {
		t.Fatal("finished enrollment retained pending marker")
	}
	if err = restarted.confirmClaudeLogin(context.Background(), login.ID); err != nil {
		t.Fatal(err)
	}
	list, _ = restarted.loadClaudeAccounts()
	if len(list.Accounts) != 1 {
		t.Fatal("repeated completion registered twice")
	}
}

func TestClaudeUnsuccessfulLoginAndDuplicateStayOutsidePool(t *testing.T) {
	s := testServer(t)
	var current claudeGuestSnapshot
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) { return current, nil }
	login, err := s.selectClaudeAccount("", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.confirmClaudeLogin(context.Background(), login.ID); err != nil {
		t.Fatal(err)
	}
	list, _ := s.loadClaudeAccounts()
	if len(list.Accounts) != 0 || list.PendingLogin != "" {
		t.Fatalf("cancelled login became a profile: %+v", list)
	}
	current = claudeGuestSnapshot{LoggedIn: true, Email: "same@example.org"}
	s.claudeAccounts.recoverLogin = func(context.Context, string, string, string) (claudeGuestSnapshot, error) { return current, nil }
	original := strings.Repeat("1", 24)
	list.Accounts = append(list.Accounts, claudeAccount{ID: original, Source: "managed", Email: current.Email, Enabled: false, Status: "ready"})
	if err = s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	login, err = s.selectClaudeAccount("", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.confirmClaudeLogin(context.Background(), login.ID); err != nil {
		t.Fatal(err)
	}
	list, _ = s.loadClaudeAccounts()
	if list.PendingLogin != "" || len(list.Accounts) != 1 || list.Accounts[0].Enabled || list.Accounts[0].ID != original {
		t.Fatal("duplicate login altered membership", list)
	}
}

func TestClaudeAbandonedLoginDiscardsItsUnusedProfile(t *testing.T) {
	s := testServer(t)
	ctx := context.Background()
	var current claudeGuestSnapshot
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) { return current, nil }
	var discarded []string
	s.claudeAccounts.discardProfile = func(_ context.Context, id string) error {
		discarded = append(discarded, id)
		return nil
	}
	login, err := s.selectClaudeAccount("", true, "")
	if err != nil {
		t.Fatal(err)
	}
	// Another attempt may already be signing in with the same directory.
	s.terminals.sessions = map[string]*terminalSession{"login": {claudeAccountID: login.ID, kind: "claude-login"}}
	if err = s.confirmClaudeLogin(ctx, login.ID); err != nil {
		t.Fatal(err)
	}
	if len(discarded) != 0 {
		t.Fatal("discarded a profile while its login was open", discarded)
	}
	delete(s.terminals.sessions, "login")
	if err = s.confirmClaudeLogin(ctx, login.ID); err != nil {
		t.Fatal(err)
	}
	if len(discarded) != 1 || discarded[0] != login.GuestID {
		t.Fatal("abandoned login kept its profile", discarded)
	}
	discarded = nil
	login, err = s.selectClaudeAccount("", true, "")
	if err != nil {
		t.Fatal(err)
	}
	current = claudeGuestSnapshot{LoggedIn: true, Email: "real@example.org", Organization: "work"}
	if err = s.confirmClaudeLogin(ctx, login.ID); err != nil {
		t.Fatal(err)
	}
	list, _ := s.loadClaudeAccounts()
	if len(discarded) != 0 || list.find(login.ID) == nil {
		t.Fatal("completed login lost its profile", discarded, list)
	}
}

func TestClaudeDuplicateLoginRecoversOriginalManagedProfile(t *testing.T) {
	for _, status := range []string{"signed_out", "changed", "ready"} {
		t.Run(status, func(t *testing.T) {
			s := testServer(t)
			ctx := context.Background()
			id, guest := strings.Repeat("a", 24), strings.Repeat("b", 24)
			reading := claudeGuestSnapshot{LoggedIn: true, Email: "same@example.org", Organization: "work", Plan: "pro"}
			list := claudeAccountList{Accounts: []claudeAccount{{ID: id, ProfileID: guest, Source: "managed", Label: "工作账号", HandoffGroup: "papers", Email: reading.Email, Organization: reading.Organization, Status: status}}}
			if err := s.saveClaudeAccounts(list); err != nil {
				t.Fatal(err)
			}
			login, err := s.selectClaudeAccount("", true, "")
			if err != nil {
				t.Fatal(err)
			}
			var restored bool
			s.claudeAccounts.probe = func(_ context.Context, profile string) (claudeGuestSnapshot, error) {
				if profile == login.GuestID || profile == guest && restored {
					return reading, nil
				}
				return claudeGuestSnapshot{}, nil
			}
			s.claudeAccounts.recoverLogin = func(_ context.Context, target, source, subject string) (claudeGuestSnapshot, error) {
				if target != guest || source != login.GuestID || subject != reading.subject() {
					t.Fatalf("wrong recovery destination: %s %s %s", target, source, subject)
				}
				restored = true
				return reading, nil
			}
			if err := s.refreshClaudeAccount(ctx, login.ID); err != nil {
				t.Fatal(err)
			}
			notice := s.claudeAccounts.loginNotice
			if err := s.confirmClaudeLogin(ctx, login.ID); err != nil {
				t.Fatal(err)
			}
			if notice == "" || s.claudeAccounts.loginNotice != notice {
				t.Fatal("terminal completion replaced the recovery result", s.claudeAccounts.loginNotice)
			}
			got, err := s.loadClaudeAccounts()
			if err != nil || len(got.Accounts) != 1 || got.PendingLogin != "" || !restored {
				t.Fatalf("successful login was discarded: %+v %v", got, err)
			}
			a := got.Accounts[0]
			if a.ID != id || a.guestID() != guest || a.Status != "ready" || a.Enabled || a.Label != "工作账号" || a.HandoffGroup != "papers" {
				t.Fatalf("recovery changed account settings or conversation directory: %+v", a)
			}
			// A controller restart and a future allocation must still use the
			// original profile, so existing conversation bindings remain valid.
			restarted := &Server{profile: s.profile, account: s.account}
			restarted.claudeAccounts.probe = s.claudeAccounts.probe
			if err := restarted.refreshClaudeAccount(ctx, id); err != nil {
				t.Fatal(err)
			}
			got, _ = restarted.loadClaudeAccounts()
			got.Accounts[0].Enabled = true
			if err := restarted.saveClaudeAccounts(got); err != nil {
				t.Fatal(err)
			}
			choice, err := restarted.allocateClaudeAccount(got, "", func(context.Context, []string) (map[string]claudeGuestQuota, error) { return nil, nil })
			if err != nil || choice.ID != id || choice.GuestID != guest || choice.Subject != reading.subject() {
				t.Fatal(choice, err)
			}
		})
	}
}

func TestClaudeDuplicateLoginRecoveryFailureKeepsOriginalBinding(t *testing.T) {
	for _, scenario := range []string{"unsupported", "wrong_identity", "locked", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			s := testServer(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			id := strings.Repeat("a", 24)
			reading := claudeGuestSnapshot{LoggedIn: true, Email: "same@example.org", Organization: "work"}
			list := claudeAccountList{Accounts: []claudeAccount{{ID: id, Source: "managed", Email: reading.Email, Organization: reading.Organization, Status: "signed_out", Enabled: true}}}
			if err := s.saveClaudeAccounts(list); err != nil {
				t.Fatal(err)
			}
			login, err := s.selectClaudeAccount("", true, "")
			if err != nil {
				t.Fatal(err)
			}
			s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) { return reading, nil }
			s.claudeAccounts.recoverLogin = func(context.Context, string, string, string) (claudeGuestSnapshot, error) {
				switch scenario {
				case "wrong_identity":
					return claudeGuestSnapshot{LoggedIn: true, Email: "other@example.org", Organization: "work"}, nil
				case "locked":
					s.account.lock()
					return reading, nil
				case "cancelled":
					cancel()
					return reading, nil
				default:
					return claudeGuestSnapshot{}, errors.New("keychain-backed login")
				}
			}
			err = s.confirmClaudeLogin(ctx, login.ID)
			if (err != nil) != (scenario == "locked" || scenario == "cancelled") {
				t.Fatal(err)
			}
			got, err := s.loadClaudeAccounts()
			if err != nil || len(got.Accounts) != 1 || got.Accounts[0].Status != "signed_out" || got.Accounts[0].guestID() != id {
				t.Fatal(got, err)
			}
			if scenario == "locked" || scenario == "cancelled" {
				if got.PendingLogin != login.ID {
					t.Fatal("locked login was enrolled")
				}
			} else if !strings.Contains(s.claudeAccounts.loginNotice, "重新登录") {
				t.Fatal("failed recovery gave no actionable login instruction")
			}
		})
	}
}

func TestClaudeDuplicateLoginRecoveryKeepsTerminalExclusion(t *testing.T) {
	for _, scenario := range []string{"running", "login", "operation_busy", "completed", "other_account", "mobile_running", "mobile_completed", "mobile_other_account"} {
		t.Run(scenario, func(t *testing.T) {
			s := testServer(t)
			id := strings.Repeat("a", 24)
			reading := claudeGuestSnapshot{LoggedIn: true, Email: "same@example.org", Organization: "work"}
			list := claudeAccountList{Accounts: []claudeAccount{{ID: id, Source: "managed", Email: reading.Email, Organization: reading.Organization, Status: "signed_out"}}}
			if err := s.saveClaudeAccounts(list); err != nil {
				t.Fatal(err)
			}
			login, err := s.selectClaudeAccount("", true, "")
			if err != nil {
				t.Fatal(err)
			}
			s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) { return reading, nil }
			var restored bool
			s.claudeAccounts.recoverLogin = func(context.Context, string, string, string) (claudeGuestSnapshot, error) {
				restored = true
				return reading, nil
			}
			session := &terminalSession{kind: "claude", claudeAccountID: id, done: make(chan struct{})}
			switch scenario {
			case "login":
				session.kind = "claude-login"
			case "completed":
				close(session.done)
			case "other_account":
				session.claudeAccountID = strings.Repeat("b", 24)
			case "operation_busy":
				close(session.done)
				s.op.Lock()
				defer s.op.Unlock()
			case "mobile_running", "mobile_completed", "mobile_other_account":
				close(session.done)
				run := &mobileRun{record: &mobileRecord{Account: claudeSelection{ID: id}}, cancel: func() {}, done: session.done}
				if scenario == "mobile_completed" {
					run.cancel = nil
				} else if scenario == "mobile_other_account" {
					run.record.Account.ID = strings.Repeat("b", 24)
				}
				s.mobileCLI.active = map[string]*mobileRun{"mobile": run}
			}
			s.terminals.sessions = map[string]*terminalSession{"original": session}
			if err := s.confirmClaudeLogin(context.Background(), login.ID); err != nil {
				t.Fatal(err)
			}
			allowed := scenario == "completed" || scenario == "other_account" || scenario == "mobile_completed" || scenario == "mobile_other_account"
			got, err := s.loadClaudeAccounts()
			if err != nil || restored != allowed || (got.Accounts[0].Status == "ready") != allowed || got.Accounts[0].guestID() != id {
				t.Fatalf("original terminal exclusion changed: restored=%v, %+v, %v", restored, got, err)
			}
		})
	}
}

func TestClaudeDefaultConcurrentDiscoverySingleProbe(t *testing.T) {
	s := testServer(t)
	s.ready = true
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		return claudeGuestSnapshot{}, nil
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, _, err := s.claudePanelView(context.Background())
			if err != nil || v.DetectionStatus != "signed_out" {
				t.Error(v, err)
			}
		}()
	}
	<-entered
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("concurrent panel refresh duplicated a guest probe")
	}
	s.guestUpdateRequired = true
	v, _, err := s.claudePanelView(context.Background())
	if err != nil || v.DetectionStatus != "update_required" || v.DetectionError == "" {
		t.Fatal(v, err)
	}
	if w := request(s, "POST", "/api/claude-accounts", s.origin, `{"action":"create","label":"phantom"}`, true); w.Code == http.StatusOK {
		t.Fatal("registration without real login accepted")
	}
}

func TestClaudeIndependentLoginKeepsDefaultIdentityAndMakesBothAccountsAvailable(t *testing.T) {
	s := testServer(t)
	ctx := context.Background()
	a := claudeGuestSnapshot{LoggedIn: true, Email: "a@example.org", Organization: "home"}
	b := claudeGuestSnapshot{LoggedIn: true, Email: "b@example.org", Organization: "work"}
	current := a
	var independent string
	s.claudeAccounts.probe = func(_ context.Context, id string) (claudeGuestSnapshot, error) {
		switch id {
		case "default":
			return current, nil
		case independent:
			return a, nil
		default:
			return claudeGuestSnapshot{}, errors.New("wrong configuration directory")
		}
	}
	if err := s.joinClaudeDefault(ctx, a.subject()); err != nil {
		t.Fatal(err)
	}
	list, _ := s.loadClaudeAccounts()
	stable := list.bySubject(a.subject()).ID
	list.Accounts[0].Label, list.Accounts[0].Enabled = "个人空间", false
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	current = b
	if err := s.joinClaudeDefault(ctx, b.subject()); err != nil {
		t.Fatal(err)
	}
	next, err := s.selectClaudeAccount("", true, "")
	if err != nil {
		t.Fatal(err)
	}
	independent = next.GuestID
	if err = s.confirmClaudeLogin(ctx, next.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.confirmClaudeLogin(ctx, next.ID); err != nil {
		t.Fatal("duplicate completion probed the wrong directory", err)
	}
	list, err = s.loadClaudeAccounts()
	old := list.find(stable)
	if err != nil || len(list.Accounts) != 2 || old == nil || old.Source != "managed" || old.ProfileID != independent || old.Enabled || old.Label != "个人空间" || old.Status != "ready" {
		t.Fatal(list, err)
	}
	// Re-enabling A must allow new work on both subscriptions simultaneously.
	old.Enabled = true
	if err = s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	read := func(_ context.Context, ids []string) (map[string]claudeGuestQuota, error) {
		if len(ids) != 1 || ids[0] != independent {
			t.Errorf("wrong guest quota directories: %v", ids)
		}
		return nil, nil
	}
	first, err := s.allocateClaudeAccount(list, "", read)
	if err != nil || first.ID != stable || first.GuestID != independent || first.Subject != a.subject() {
		t.Fatal(first, err)
	}
	s.noteClaudeSelection(first.ID, "")
	second, err := s.allocateClaudeAccount(list, "", read)
	if err != nil || second.ID == stable || second.GuestID != "default" || second.Subject != b.subject() {
		t.Fatal(second, err)
	}
	again, err := s.selectClaudeAccount(stable, true, "")
	if err != nil || again.GuestID != independent {
		t.Fatal(again, err)
	}
}

func TestExistingAccountLoginReportsCurrentAttempt(t *testing.T) {
	s := testServer(t)
	account := claudeAccount{ID: strings.Repeat("a", 24), Source: "managed", Email: "a@example.org", Status: "signed_out", CodeUnlinked: true}
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{account}}); err != nil {
		t.Fatal(err)
	}
	s.claudeAccounts.loginNotice = "本次登录未完成，没有添加账号"
	if _, err := s.selectClaudeAccount(account.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	if notice := s.claudeAccounts.loginNotice; notice != "" {
		t.Fatalf("new login inherited the earlier result: %s", notice)
	}
	probeErr := &accountProbeError{message: "读取账号状态超时，请确认环境已启动并检查 Claude Code", cause: context.DeadlineExceeded}
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) { return claudeGuestSnapshot{}, probeErr }
	if err := s.confirmClaudeLogin(context.Background(), account.ID); !errors.Is(err, probeErr) || s.claudeAccounts.loginNotice != probeErr.Error() {
		t.Fatalf("panel did not report the confirmation error: %q, %v", s.claudeAccounts.loginNotice, err)
	}
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) { return claudeGuestSnapshot{}, nil }
	if err := s.confirmClaudeLogin(context.Background(), account.ID); err != nil || s.claudeAccounts.loginNotice != "本次登录未完成。" {
		t.Fatalf("unconfirmed identity left an obsolete result: %q, %v", s.claudeAccounts.loginNotice, err)
	}
}

func TestFailedBrowserLoginDoesNotConfirmPreviousCredentials(t *testing.T) {
	s := testServer(t)
	id := strings.Repeat("a", 24)
	s.claudeAccounts.loginAccount = id
	login := &terminalSession{claudeAccountID: id, browserInstanceID: id, loginNotice: loginFailure("callback").notice()}
	s.finishAccountLogin(login)
	if got := s.claudeAccounts.loginNotice; got != login.loginNotice {
		t.Fatalf("panel lost the callback failure: %q", got)
	}
	s.claudeAccounts.loginAccount = strings.Repeat("b", 24)
	s.claudeAccounts.loginNotice = ""
	s.finishAccountLogin(login)
	if got := s.claudeAccounts.loginNotice; got != "" {
		t.Fatalf("other account received this failure: %q", got)
	}
}

func TestOlderClaudeLoginErrorPreservesNewLoginNotice(t *testing.T) {
	s := testServer(t)
	a, b := strings.Repeat("a", 24), strings.Repeat("b", 24)
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{{ID: a, Source: "managed"}, {ID: b, Source: "managed"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.selectClaudeAccount(a, true, ""); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		close(started)
		<-release
		return claudeGuestSnapshot{}, context.DeadlineExceeded
	}
	done := make(chan error, 1)
	go func() { done <- s.confirmClaudeLogin(t.Context(), a) }()
	<-started
	_, err := s.selectClaudeAccount(b, true, "")
	close(release)
	if oldErr := <-done; oldErr == nil || err != nil || s.claudeAccounts.loginNotice != "" {
		t.Fatalf("previous login replaced current result: %q (%v, %v)", s.claudeAccounts.loginNotice, err, oldErr)
	}
}

func TestClaudeLoginConfirmationFollowsDraftArchivedByPanelPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t)
		account := claudeAccount{ID: strings.Repeat("b", 24), Source: "managed", Email: "desktop@example.org", CodeUnlinked: true}
		if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{account}}); err != nil {
			t.Fatal(err)
		}
		draft, err := s.selectClaudeAccount("", true, "")
		if err != nil {
			t.Fatal(err)
		}
		started, release := make(chan struct{}), make(chan struct{})
		var probes int
		s.claudeAccounts.probe = func(_ context.Context, guest string) (claudeGuestSnapshot, error) {
			if guest != draft.GuestID {
				t.Errorf("probed a different login directory: %s", guest)
			}
			probes++
			if probes == 1 {
				close(started)
				<-release
			}
			return claudeGuestSnapshot{LoggedIn: true, Email: account.Email}, nil
		}
		poll, confirmation := make(chan error, 1), make(chan error, 1)
		go func() { poll <- s.refreshClaudeAccount(t.Context(), draft.ID) }()
		<-started
		go func() { confirmation <- s.confirmClaudeLogin(t.Context(), draft.ID) }()
		synctest.Wait()
		close(release)
		if err := <-poll; err != nil {
			t.Fatal(err)
		}
		if err := <-confirmation; err != nil || probes != 2 {
			t.Fatalf("final check after draft was bound to existing account: probes=%d, err=%v", probes, err)
		}
	})
}

func TestCloudInterruptedLoginSettlesWhenIdle(t *testing.T) {
	for _, action := range []string{"panel", "cancel"} {
		for _, mode := range []string{"active", "unavailable", "no_subject", "completed", "signed_out"} {
			t.Run(action+"/"+mode, func(t *testing.T) {
				s := testServer(t)
				s.ready = true
				if err := writePrivate(filepath.Join(s.profile, "container.json"), map[string]string{}); err != nil {
					t.Fatal(err)
				}
				login, err := s.selectClaudeAccount("", true, "")
				if err != nil {
					t.Fatal(err)
				}
				var discarded string
				s.claudeAccounts.discardProfile = func(_ context.Context, id string) error { discarded = id; return nil }
				s.claudeAccounts.probe = func(_ context.Context, id string) (claudeGuestSnapshot, error) {
					if id == login.ID {
						switch mode {
						case "completed":
							return claudeGuestSnapshot{LoggedIn: true, Email: "verified@example.org"}, nil
						case "no_subject":
							return claudeGuestSnapshot{LoggedIn: true}, nil
						case "unavailable":
							return claudeGuestSnapshot{}, errors.New("unavailable")
						case "active":
							t.Fatal("probed active login")
						}
					}
					return claudeGuestSnapshot{}, nil
				}
				if mode == "active" {
					s.terminals.sessions = map[string]*terminalSession{"login": {claudeAccountID: login.ID, kind: "claude-login"}}
				}

				if action == "panel" {
					if mode == "signed_out" {
						// The original cancellation collided with another operation.
						s.op.Lock()
						err = s.confirmClaudeLogin(t.Context(), login.ID)
						s.op.Unlock()
						if err != nil || discarded != "" {
							t.Fatal(err, discarded)
						}
					}
					panel, _, err := s.claudePanelView(t.Context())
					if err != nil || (len(panel.Accounts) == 1) != (mode == "completed") {
						t.Fatal(panel, err)
					}
				} else {
					w := request(s, "POST", "/api/claude-accounts", s.origin, `{"action":"cancel","id":"`+login.ID+`"}`, true)
					want := http.StatusConflict
					if mode == "signed_out" {
						want = http.StatusOK
					}
					if w.Code != want || mode == "no_subject" && !strings.Contains(w.Body.String(), "身份") {
						t.Fatal(w.Code, w.Body.String())
					}
				}
				list, err := s.loadClaudeAccounts()
				if err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "signed_out":
					if list.PendingLogin != "" || len(list.Accounts) != 0 || discarded != login.ID {
						t.Fatal("stale signed-out login", list, discarded)
					}
				case "completed":
					if list.PendingLogin != "" || list.find(login.ID) == nil || discarded != "" {
						t.Fatal("lost completed login", list)
					}
				default:
					if list.PendingLogin != login.ID || discarded != "" {
						t.Fatal("lost in-flight or unverified login", list)
					}
				}
			})
		}
	}
}
