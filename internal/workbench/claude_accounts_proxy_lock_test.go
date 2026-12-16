package workbench

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Signal when the handler selects on the outstanding usage call, without
// relying on a fixed delay for disk IO or goroutine scheduling.
type usageWaitContext struct {
	context.Context
	waiting chan struct{}
}

func (c usageWaitContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

// #1743. A different operation must still be admitted while an account waits
// for its old route. Re-read the registry after the lookup, even on deletion.
func TestAccountUsageWaitAllowsOtherOperations(t *testing.T) {
	for _, tc := range []struct {
		action string
		cancel bool
	}{{"update", false}, {"delete", false}, {"update", true}, {"delete", true}} {
		action, name := tc.action, tc.action
		if tc.cancel {
			name += "/cancel"
		}
		t.Run(name, func(t *testing.T) {
			s := testServer(t)
			id, other := strings.Repeat("a", 24), strings.Repeat("b", 24)
			list := claudeAccountList{Accounts: []claudeAccount{{ID: id, Label: "工作", Email: "work@example.org", Organization: "org", Enabled: true, Status: "ready", ProxyNodeID: strings.Repeat("c", 24)}, {ID: other, Label: "草稿"}}}
			if err := s.saveClaudeAccounts(list); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			hash := claudeIdentityHash("work@example.org", "org")
			m := &s.claudeAccounts
			m.usageActive = map[string]*claudeUsageCall{hash: {done: done}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			observed := usageWaitContext{ctx, make(chan struct{}, 1)}
			req := httptest.NewRequest(http.MethodPost, s.origin+"/api/claude-accounts", strings.NewReader(`{"action":"`+action+`","id":"`+id+`","proxy_node_id":""}`)).WithContext(observed)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			finished := make(chan struct{})
			go func() { defer close(finished); s.mutateClaudeAccounts(rec, req) }()
			select {
			case <-observed.waiting:
			case <-finished:
				t.Fatalf("did not wait: %d %s", rec.Code, rec.Body)
			case <-time.After(5 * time.Second):
				t.Fatal("usage wait not reached")
			}
			if tc.cancel {
				cancel()
				select {
				case <-finished:
				case <-time.After(5 * time.Second):
					t.Fatal("cancelled request still waiting for usage")
				}
			}
			_, err := s.cancelClaudeDraft(other)
			m.mu.Lock()
			delete(m.usageActive, hash)
			close(done)
			m.mu.Unlock()
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
				t.Fatal("account operation stuck")
			}
			if err != nil {
				t.Fatalf("unrelated draft blocked during %s: %v", action, err)
			}
			if !tc.cancel && rec.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", action, rec.Code, rec.Body)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			saved, err := s.loadClaudeAccounts()
			if err != nil {
				t.Fatal(err)
			}
			if saved.find(other) != nil {
				t.Fatal("reintroduced a discarded draft")
			}
			a := saved.find(id)
			if tc.cancel {
				if a == nil || a.ProxyNodeID != strings.Repeat("c", 24) {
					t.Fatal("cancelled request changed account")
				}
			} else if action == "delete" && a != nil || action == "update" && (a == nil || a.ProxyNodeID != "") {
				t.Fatal("account change not saved")
			}
		})
	}
}
