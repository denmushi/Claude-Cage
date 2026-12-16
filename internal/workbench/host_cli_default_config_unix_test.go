//go:build !windows

package workbench

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The archive runs exactly as an ordinary shell's login watch triggers it,
// against an SSH stand-in for the guest (the fixture is Unix-only). Its stored
// record then drives the unpinned `cage claude` selection.
func TestCLIKeepsDefaultConfigAfterShellArchivesLogin(t *testing.T) {
	s := testServer(t)
	const email, org = "owner@example.org", "home"
	reading := claudeGuestSnapshot{LoggedIn: true, Email: email, Organization: org}
	signedIn := atomic.Bool{}
	signedIn.Store(true)
	s.claudeAccounts.probe = func(_ context.Context, guest string) (claudeGuestSnapshot, error) {
		if guest != "default" || !signedIn.Load() {
			return claudeGuestSnapshot{}, nil
		}
		return reading, nil
	}
	var archived atomic.Value
	mobileTestSSHRewrite(t, s, t.TempDir(), []string{"PATH=/usr/bin:/bin"}, func(command string) string {
		if strings.Contains(command, "claude-account archive-login ") {
			archived.Store(command)
			return `printf '%s' '{"logged_in":true,"email":"` + email + `","organization":"` + org + `"}'`
		}
		return "exit 97"
	})
	if _, _, err := s.inspectClaudeDefault(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	list, err := s.loadClaudeAccounts()
	if err != nil || len(list.Accounts) != 1 {
		t.Fatalf("archive registered %+v, %v", list.Accounts, err)
	}
	account := list.Accounts[0]
	if command, _ := archived.Load().(string); !strings.Contains(command, " default ") || account.Source != "managed" || account.guestID() == "default" || account.Enabled {
		t.Fatalf("the default login was not archived into its own directory: %+v %q", account, command)
	}

	got, err := s.cliDefaultAccount(context.Background(), filepath.Join(s.profile, "project"))
	if err != nil || got.ID != account.ID || got.GuestID != "default" || got.Subject != reading.subject() {
		t.Fatalf("cage claude left the environment's configuration after archiving: %+v, %v", got, err)
	}

	// Once the default directory is signed out, the archived login carries on.
	signedIn.Store(false)
	got, err = s.cliDefaultAccount(context.Background(), filepath.Join(s.profile, "project"))
	if err != nil || got.ID != account.ID || got.GuestID != account.guestID() {
		t.Fatalf("signed-out default did not fall back to the archived login: %+v, %v", got, err)
	}

	// An explicit choice keeps the archived directory.
	signedIn.Store(true)
	if err = os.WriteFile(filepath.Join(s.profile, "host-cli-account.json"), []byte(`{"id":"`+account.ID+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = s.cliDefaultAccount(context.Background(), filepath.Join(s.profile, "project"))
	if err != nil || got.GuestID != account.guestID() {
		t.Fatalf("pinned account left its own directory: %+v, %v", got, err)
	}
}
