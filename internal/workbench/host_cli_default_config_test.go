package workbench

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// Records archived by earlier versions carry no marker of their origin; the
// stored shape below is what those versions wrote.
func TestCLIKeepsDefaultConfigForPreviouslyArchivedLogin(t *testing.T) {
	s := testServer(t)
	archived := claudeAccount{ID: strings.Repeat("a", 24), ProfileID: strings.Repeat("b", 24), Source: "managed", Label: "owner@example.org", Email: "owner@example.org", Organization: "home", Status: "ready"}
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{archived}}); err != nil {
		t.Fatal(err)
	}
	current := claudeGuestSnapshot{LoggedIn: true, Email: "Owner@example.org", Organization: "home"}
	s.claudeAccounts.probe = func(_ context.Context, guest string) (claudeGuestSnapshot, error) {
		if guest != "default" {
			t.Fatalf("probed %s", guest)
		}
		return current, nil
	}
	got, err := s.cliDefaultAccount(context.Background(), "")
	if err != nil || got != (claudeSelection{ID: archived.ID, GuestID: "default", Subject: archived.subject()}) {
		t.Fatalf("upgraded archive did not return to the default configuration: %+v, %v", got, err)
	}

	// A browser created to check its exit has no verified identity yet.
	response := request(s, "POST", "/api/claude-account-browsers", s.origin, `{"label":"Another browser"}`, true)
	if response.Code != http.StatusOK {
		t.Fatalf("create account browser: %d %s", response.Code, response.Body.String())
	}
	got, err = s.hostCLIHistoryAccount(t.Context(), nil, "", "")
	if err != nil || got != (claudeSelection{ID: archived.ID, GuestID: "default", Subject: archived.subject()}) {
		t.Fatalf("adding an unbound browser interrupted the existing Code login: %+v, %v", got, err)
	}

	// Another subscription in the default directory is not this account's.
	current = claudeGuestSnapshot{LoggedIn: true, Email: "other@example.org", Organization: "home"}
	got, err = s.cliDefaultAccount(context.Background(), "")
	if err != nil || got.ID != archived.ID || got.GuestID != archived.ProfileID {
		t.Fatalf("another default identity took the archived account: %+v, %v", got, err)
	}
	got, err = s.hostCLIHistoryAccount(t.Context(), nil, "", "")
	if err != nil || got.ID != archived.ID || got.GuestID != archived.ProfileID {
		t.Fatalf("the previous launch changed the available accounts: %+v, %v", got, err)
	}

	// A browser-bound account keeps its independent profile.
	browser := archived
	browser.BrowserProfile, browser.DesktopInstanceID, browser.ProfileID = true, archived.ID, ""
	if err = s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{browser}}); err != nil {
		t.Fatal(err)
	}
	current = claudeGuestSnapshot{LoggedIn: true, Email: archived.Email, Organization: archived.Organization}
	got, err = s.cliDefaultAccount(context.Background(), "")
	if err != nil || got.GuestID != browser.ID {
		t.Fatalf("browser profile account left its directory: %+v, %v", got, err)
	}
}
