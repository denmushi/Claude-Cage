package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestClaudeDesktopSnapshotFailureReason(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("snapshot executes in the Linux guest; fixture requires POSIX executables")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	dir := t.TempDir()
	for name, script := range map[string]string{
		"dpkg-query": "#!/bin/sh\nprintf 'install ok installed\\n4.4212.0\\n'\n",
		"systemctl":  "#!/bin/sh\nif [ \"$1\" = is-active ]; then printf '%s\\n' \"$TEST_ACTIVE\"; else printf '%s\\n' \"$TEST_RESULT\"; fi\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ active, result, want string }{
		{"failed", "oom-kill", "oom-kill"}, {"failed", "exit-code", ""}, {"active", "oom-kill", ""},
	} {
		cmd := exec.Command("sh", "-c", claudeDesktopSnapshot)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "TEST_ACTIVE="+tc.active, "TEST_RESULT="+tc.result)
		out, err := cmd.CombinedOutput()
		var state claudeDesktopState
		if err != nil || json.Unmarshal(out, &state) != nil {
			t.Fatalf("snapshot: %v %s", err, out)
		}
		if state.FailureReason != tc.want || state.Failed != (tc.active == "failed") || state.Running != (tc.active == "active") {
			t.Fatalf("%+v: %+v", tc, state)
		}
	}
}

func TestClaudeDesktopControlBoundary(t *testing.T) {
	s := testServer(t)
	for _, path := range []string{"/api/claude-desktop/install", "/api/claude-desktop/update", "/api/claude-desktop/start", "/api/claude-desktop/stop"} {
		if w := request(s, "POST", path, s.origin, "{}", false); w.Code != 401 {
			t.Fatalf("%s without session: %d", path, w.Code)
		}
		if w := request(s, "POST", path, "https://claude.ai", "{}", true); w.Code != 403 {
			t.Fatalf("%s cross-origin: %d", path, w.Code)
		}
		if w := request(s, "POST", path, s.origin, `{"command":"touch /tmp/untrusted"}`, true); w.Code != 400 {
			t.Fatalf("%s accepted arbitrary command: %d", path, w.Code)
		}
		if w := request(s, "POST", path, s.origin, "{}", true); w.Code != 409 {
			t.Fatalf("%s must require running VM: %d", path, w.Code)
		}
	}
	for _, body := range []string{`{"width":1,"height":1000}`, `{"width":8193,"height":1000}`, `{"width":1000,"height":8193}`, `{"width":"1024;command","height":768}`,
		`{"width":1000,"height":800,"scale":0.5}`, `{"width":1000,"height":800,"scale":4.5}`, `{"width":1000,"height":800,"scale":"2;command"}`} {
		if w := request(s, "POST", "/api/claude-desktop/resize", s.origin, body, true); w.Code != 400 {
			t.Fatalf("invalid geometry: %d", w.Code)
		}
	}
}

func TestClaudeDesktopUpdateStopsAndRestartsRunningInstances(t *testing.T) {
	acctA := strings.Repeat("a", 24)
	acctBrowserOnly := strings.Repeat("b", 24)
	acctStopped := strings.Repeat("c", 24)

	setupServer := func(t *testing.T) (*Server, *[]string) {
		t.Helper()
		s := testServer(t)
		accounts := []claudeAccount{
			{ID: acctA, Label: "工作", DesktopInstanceID: acctA},
			{ID: acctBrowserOnly, Label: "浏览器", DesktopInstanceID: acctBrowserOnly, BrowserProfile: true},
			{ID: acctStopped, Label: "备用", DesktopInstanceID: acctStopped},
		}
		if err := s.saveClaudeAccounts(claudeAccountList{Accounts: accounts}); err != nil {
			t.Fatal(err)
		}
		var trace []string
		s.desktopAction = func(_ context.Context, instance string, _ claudeAccount, action string) error {
			trace = append(trace, action+":"+instance)
			return nil
		}
		s.claudeDesktopHooks = &claudeDesktopTestHooks{
			inspect: func(context.Context) (map[string]desktopObservation, error) {
				return map[string]desktopObservation{
					"default":       {Running: true},
					acctA:           {Running: true, BrowserOnly: false},
					acctBrowserOnly: {Running: true, BrowserOnly: true},
					acctStopped:     {Running: false},
				}, nil
			},
			stopDefault: func(context.Context) error {
				trace = append(trace, "stop:default")
				return nil
			},
			startDefault: func() error {
				trace = append(trace, "start:default")
				return nil
			},
			maintenance: func(_ context.Context, script string) error {
				if !strings.Contains(script, "claude-desktop") {
					t.Fatalf("unexpected maintenance script: %q", script)
				}
				trace = append(trace, "maintenance")
				return nil
			},
		}
		return s, &trace
	}

	t.Run("stops-updates-and-restarts-active-desktops", func(t *testing.T) {
		s, trace := setupServer(t)
		beforeRev := s.desktopCatalogRevision.Load()
		if err := s.updateClaudeDesktop(); err != nil {
			t.Fatalf("updateClaudeDesktop: %v", err)
		}
		want := []string{
			"stop:" + acctA,
			"stop:default",
			"maintenance",
			"start:default",
			"start:" + acctA,
		}
		if !reflect.DeepEqual(*trace, want) {
			t.Fatalf("trace=%v, want %v", *trace, want)
		}
		if s.desktopCatalogRevision.Load() <= beforeRev {
			t.Fatal("expected desktopCatalogRevision to advance after update")
		}
	})

	t.Run("corrupt-recovery-record-does-not-block-update", func(t *testing.T) {
		s, trace := setupServer(t)
		if err := os.MkdirAll(s.instanceDir(), 0700); err != nil {
			t.Fatal(err)
		}
		recoveryPath := filepath.Join(s.instanceDir(), "claude-desktop-update.json")
		if err := os.WriteFile(recoveryPath, []byte("{corrupt"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := s.updateClaudeDesktop(); err != nil {
			t.Fatalf("corrupt recovery record blocked update: %v", err)
		}
		want := []string{
			"stop:" + acctA, "stop:default", "maintenance", "start:default", "start:" + acctA,
		}
		if !reflect.DeepEqual(*trace, want) {
			t.Fatalf("trace=%v, want %v", *trace, want)
		}
	})

	t.Run("failed-stop-reopens-earlier-desktops-before-maintenance", func(t *testing.T) {
		s, trace := setupServer(t)
		s.claudeDesktopHooks.stopDefault = func(context.Context) error { return errors.New("default stop failed") }
		err := s.updateClaudeDesktop()
		want := []string{"stop:" + acctA, "start:" + acctA}
		if err == nil || !strings.Contains(err.Error(), "default stop failed") || !reflect.DeepEqual(*trace, want) {
			t.Fatalf("trace=%v, err=%v", *trace, err)
		}
	})

	t.Run("package-retry-restores-legacy-instance-and-observed-login", func(t *testing.T) {
		s, trace := setupServer(t)
		list, err := s.loadClaudeAccounts()
		if err != nil {
			t.Fatal(err)
		}
		list.find(acctA).DesktopInstanceID = "" // An instance created before registration.
		list.find(acctStopped).Email = "switched@example.com"
		list.find(acctStopped).Organization = "org"
		if err = s.saveClaudeAccounts(list); err != nil {
			t.Fatal(err)
		}
		s.claudeDesktopHooks.inspect = func(context.Context) (map[string]desktopObservation, error) {
			return map[string]desktopObservation{
				"default":       {Running: true},
				acctA:           {Running: true, Identity: &claudeGuestSnapshot{LoggedIn: true, Email: "switched@example.com", Organization: "org"}},
				acctBrowserOnly: {Running: true, BrowserOnly: true},
			}, nil
		}
		maintenance := s.claudeDesktopHooks.maintenance
		s.claudeDesktopHooks.maintenance = func(context.Context, string) error {
			*trace = append(*trace, "maintenance-fail")
			return errors.New("apt failed")
		}
		err = s.updateClaudeDesktop()
		want := []string{"stop:" + acctA, "stop:default", "maintenance-fail"}
		if err == nil || !strings.Contains(err.Error(), "apt failed") || !reflect.DeepEqual(*trace, want) {
			t.Fatalf("trace=%v, err=%v", *trace, err)
		}
		// Both native services are down now. The browser-only service stays up.
		s.claudeDesktopHooks.inspect = func(context.Context) (map[string]desktopObservation, error) {
			return map[string]desktopObservation{acctBrowserOnly: {Running: true, BrowserOnly: true}}, nil
		}
		s.desktopAction = func(_ context.Context, instance string, owner claudeAccount, action string) error {
			*trace = append(*trace, action+":"+instance+"="+owner.Email)
			return nil
		}
		s.claudeDesktopHooks.maintenance = maintenance
		if err = s.updateClaudeDesktop(); err != nil {
			t.Fatal(err)
		}
		want = append(want, "maintenance", "start:default", "start:"+acctStopped+"=switched@example.com")
		if !reflect.DeepEqual(*trace, want) {
			t.Fatalf("trace=%v, want %v", *trace, want)
		}
		// Once restored, a user-closed instance stays closed on the next update.
		if err = s.updateClaudeDesktop(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(*trace, append(want, "maintenance")) {
			t.Fatalf("unexpected reopen: %v", *trace)
		}
	})

	t.Run("reopens-unmigrated-running-account-without-a-new-login", func(t *testing.T) {
		s, trace := setupServer(t)
		list, err := s.loadClaudeAccounts()
		if err != nil {
			t.Fatal(err)
		}
		list.find(acctA).DesktopInstanceID = ""
		if err = s.saveClaudeAccounts(list); err != nil {
			t.Fatal(err)
		}
		if err = s.updateClaudeDesktop(); err != nil {
			t.Fatal(err)
		}
		if (*trace)[len(*trace)-1] != "start:"+acctA {
			t.Fatalf("legacy window not restored: %v", *trace)
		}
	})

	t.Run("restart-failure-reports-updated-and-reopen-error", func(t *testing.T) {
		s, trace := setupServer(t)
		start := s.claudeDesktopHooks.startDefault
		s.claudeDesktopHooks.startDefault = func() error {
			return errors.New("display timeout")
		}
		err := s.updateClaudeDesktop()
		if err == nil || !strings.Contains(err.Error(), "Claude Desktop 已更新") || !strings.Contains(err.Error(), "display timeout") {
			t.Fatalf("unexpected restart error: %v", err)
		}
		*trace = nil
		s.claudeDesktopHooks.inspect = func(context.Context) (map[string]desktopObservation, error) {
			return map[string]desktopObservation{}, nil
		}
		s.claudeDesktopHooks.startDefault = start
		if err = s.updateClaudeDesktop(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(*trace, []string{"maintenance", "start:default"}) {
			t.Fatalf("retry should only reopen the outstanding window: %v", *trace)
		}
	})
}

func TestClaudeDesktopInputBoundary(t *testing.T) {
	s := testServer(t)
	path := "/api/claude-desktop/input"
	if w := request(s, "GET", path, s.origin, "", false); w.Code != 401 {
		t.Fatalf("without session: %d", w.Code)
	}
	if w := request(s, "GET", path, "https://claude.ai", "", true); w.Code != 403 {
		t.Fatalf("cross-origin: %d", w.Code)
	}
	if w := request(s, "GET", path, s.origin, "", true); w.Code != 409 {
		t.Fatalf("must require running environment: %d", w.Code)
	}
}
