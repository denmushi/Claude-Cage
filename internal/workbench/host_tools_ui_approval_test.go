package workbench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktop"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
)

func TestHostApprovalPrefersUIAndFallsBackToNative(t *testing.T) {
	var broker uiApprovalBroker
	broker.grace = 60 * time.Millisecond
	defer broker.close()

	var nativeAsked atomic.Int32
	approvals := newHostApprovals()
	approvals.allowAnyDir = true
	approvals.uiAsk = broker.ask
	approvals.ask = func(context.Context, string, string) (desktop.Scope, bool) {
		nativeAsked.Add(1)
		return desktop.Once, true
	}

	req := hostbridge.CommandRequest{Command: "wc -c", Stdin: "sample input", Env: map[string]string{"LANG": "fr_FR.UTF-8"}, TimeoutSeconds: 45, Background: true, Dir: "/p/game", Project: "/p/game", Shell: "zsh"}

	// Without any UI subscriber, falls back immediately to the native dialog.
	if err := approvals.approve(context.Background(), req); err != nil {
		t.Fatalf("fallback approve failed: %v", err)
	}
	if nativeAsked.Load() != 1 {
		t.Fatalf("expected 1 native fallback, got %d", nativeAsked.Load())
	}

	// With a UI subscriber attached, the prompt goes to UI and never touches native ask.
	events, unsub := broker.subscribe()
	defer unsub()

	done := make(chan error, 1)
	go func() {
		done <- approvals.approve(context.Background(), req)
	}()

	select {
	case ev := <-events:
		if ev.kind != "request" || ev.request == nil {
			t.Fatalf("unexpected event: %+v", ev)
		}
		if ev.request.Kind != "command" || ev.request.Target != "local" || ev.request.Command != req.Command || ev.request.Stdin != req.Stdin || ev.request.ProjectGrant || !slices.Equal(ev.request.Permissions, hostCommandsPermissions) || ev.request.Dir != req.Dir || ev.request.Shell != "zsh" || ev.request.ProjectName != "game" {
			t.Fatalf("unexpected request payload: %+v", ev.request)
		}
		var options struct {
			Env            map[string]string `json:"env"`
			Background     bool              `json:"background"`
			TimeoutSeconds int               `json:"timeout_seconds"`
		}
		if err := json.Unmarshal([]byte(ev.request.Options), &options); err != nil || !options.Background || options.TimeoutSeconds != 45 || options.Env["LANG"] != "fr_FR.UTF-8" {
			t.Fatalf("unexpected command options: %q (%v)", ev.request.Options, err)
		}
		if err := broker.respond(ev.request.ID, desktop.Once); err != nil {
			t.Fatalf("respond failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for UI approval request")
	}

	if err := <-done; err != nil {
		t.Fatalf("UI approve failed: %v", err)
	}
	if nativeAsked.Load() != 1 {
		t.Fatalf("native dialog should not have been called when UI answered: %d", nativeAsked.Load())
	}
}

func TestUIApprovalBrokerForceAskRejectsAlways(t *testing.T) {
	var broker uiApprovalBroker
	defer broker.close()

	approvals := newHostApprovals()
	approvals.uiAsk = broker.ask
	approvals.ask = func(context.Context, string, string) (desktop.Scope, bool) {
		t.Error("unexpected native fallback")
		return desktop.Deny, false
	}
	approvals.neverAlways["use-cage/workspace_manage_extension"] = true

	events, unsub := broker.subscribe()
	defer unsub()

	done := make(chan error, 1)
	go func() {
		done <- approvals.approveTool(context.Background(), hostbridge.ToolRequest{
			Plugin:    "use-cage",
			Tool:      "workspace_manage_extension",
			Arguments: `{"action":"reload"}`,
		})
	}()

	var id string
	select {
	case ev := <-events:
		if ev.kind != "request" || ev.request == nil || !ev.request.ForceAsk {
			t.Fatalf("expected ForceAsk request, got %+v", ev)
		}
		id = ev.request.ID
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ForceAsk request")
	}

	if err := broker.respond(id, desktop.Always); err != errApprovalAlwaysNotAllowed {
		t.Fatalf("expected errApprovalAlwaysNotAllowed, got %v", err)
	}
	if err := broker.respond(id, desktop.Once); err != nil {
		t.Fatalf("expected once to succeed after always rejected: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("approveTool failed: %v", err)
	}
}

func TestUIApprovalBrokerReconnectReplaysAndDisconnectFallsBack(t *testing.T) {
	var broker uiApprovalBroker
	broker.grace = 120 * time.Millisecond
	defer broker.close()

	// 1. Reconnect within grace period replays active prompt and succeeds.
	events1, unsub1 := broker.subscribe()
	resultCh := make(chan approvalReply, 1)
	go func() {
		scope, ok := broker.ask(context.Background(), uiApprovalRequest{Kind: "command", Target: "local", Command: "echo hi"})
		resultCh <- approvalReply{scope: scope, answered: ok}
	}()
	ev1 := <-events1
	if ev1.kind != "request" || ev1.request == nil {
		t.Fatalf("expected initial request, got %+v", ev1)
	}
	unsub1()

	time.Sleep(30 * time.Millisecond)
	events2, unsub2 := broker.subscribe()
	defer unsub2()
	ev2 := <-events2
	if ev2.kind != "request" || ev2.request == nil || ev2.request.ID != ev1.request.ID {
		t.Fatalf("expected replayed request %s, got %+v", ev1.request.ID, ev2)
	}
	if err := broker.respond(ev2.request.ID, desktop.Once); err != nil {
		t.Fatal(err)
	}
	got := <-resultCh
	if !got.answered || got.scope != desktop.Once {
		t.Fatalf("unexpected reply after reconnect: %+v", got)
	}
	unsub2()

	// 2. Permanent disconnect falls back (answered=false) after grace period.
	events3, unsub3 := broker.subscribe()
	go func() {
		scope, ok := broker.ask(context.Background(), uiApprovalRequest{Kind: "command", Target: "local", Command: "echo bye"})
		resultCh <- approvalReply{scope: scope, answered: ok}
	}()
	<-events3
	_, unsub4 := broker.subscribe()
	unsub3()
	unsub4()

	select {
	case got := <-resultCh:
		if got.answered || got.scope != desktop.Deny {
			t.Fatalf("expected disconnect fallback (Deny, false), got %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for disconnect fallback")
	}
}

func TestUIApprovalBrokerTimeoutResolvesWithoutFallback(t *testing.T) {
	var broker uiApprovalBroker
	defer broker.close()

	events, unsub := broker.subscribe()
	defer unsub()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	scope, answered := broker.ask(ctx, uiApprovalRequest{Kind: "command", Target: "local", Command: "sleep 1"})
	if !answered || scope != desktop.Deny {
		t.Fatalf("expected timeout to return (Deny, true), got (%v, %v)", scope, answered)
	}
	ev1 := <-events
	ev2 := <-events
	if ev1.kind != "request" || ev2.kind != "resolved" || ev2.resolved == nil || ev2.resolved.Reason != "expired" {
		t.Fatalf("expected request then expired resolved, got %+v then %+v", ev1, ev2)
	}
}

func TestHostApprovalHTTPEndpointsRequireTrustedView(t *testing.T) {
	s := &Server{
		token:   "test-token-12345678901234567890123456789012",
		session: "test-session",
		origin:  "http://localhost:12345",
	}
	defer s.uiApprovals.close()

	// Untrusted request to SSE endpoint must be forbidden.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/host-tools/approvals/events", nil)
	s.hostApprovalEvents(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("untrusted SSE status = %d, want 403", rec.Code)
	}

	// Untrusted respond must be forbidden.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/host-tools/approvals/abc", bytes.NewBufferString(`{"scope":"once"}`))
	req.SetPathValue("id", "abc")
	s.hostApprovalRespond(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("untrusted respond status = %d, want 403", rec.Code)
	}

	// The host agent channel holds the trusted cookie too; it must not see or
	// answer a prompt.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(method, "/api/client/approvals/abc", bytes.NewBufferString(`{"scope":"once"}`))
		req.SetPathValue("id", "abc")
		req.AddCookie(&http.Cookie{Name: s.cookieName() + "-desktop", Value: trustedViewProof(s.token)})
		req.Header.Set(jobInitiatorHeader, jobInitiatorAgent)
		if method == http.MethodGet {
			s.hostApprovalEvents(rec, req)
		} else {
			s.hostApprovalRespond(rec, req)
		}
		if rec.Code != http.StatusForbidden {
			t.Fatalf("agent %s status = %d, want 403", method, rec.Code)
		}
	}

	// Trusted SSE + HTTP respond round-trip.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/client/approvals/events", s.hostApprovalEvents)
	mux.HandleFunc("POST /api/client/approvals/{id}", s.hostApprovalRespond)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	streamCtx, cancelStream := context.WithCancel(context.Background())
	defer cancelStream()
	sseReq, err := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/api/client/approvals/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: s.cookieName() + "-desktop", Value: trustedViewProof(s.token)}
	sseReq.AddCookie(cookie)

	resp, err := ts.Client().Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, ": connected") {
		t.Fatalf("expected connected comment, got %q (%v)", line, err)
	}
	_, _ = reader.ReadString('\n') // blank line

	replyCh := make(chan approvalReply, 1)
	go func() {
		scope, ok := s.uiApprovals.ask(context.Background(), uiApprovalRequest{
			Kind:        "tool",
			Target:      "remote_to_local",
			HostName:    "build-box",
			Plugin:      "unity",
			Tool:        "run_tests",
			Arguments:   `{"mode":"EditMode"}`,
			Permissions: []string{"commands"},
		})
		replyCh <- approvalReply{scope: scope, answered: ok}
	}()

	var eventName, dataLine string
	for {
		l, readErr := reader.ReadString('\n')
		if readErr != nil {
			t.Fatalf("reading SSE event: %v", readErr)
		}
		l = strings.TrimSpace(l)
		if l == "" && dataLine != "" {
			break
		}
		if v, ok := strings.CutPrefix(l, "event: "); ok {
			eventName = v
		}
		if v, ok := strings.CutPrefix(l, "data: "); ok {
			dataLine = v
		}
	}
	if eventName != "request" {
		t.Fatalf("event = %q, want request", eventName)
	}
	var gotReq uiApprovalRequest
	if err := json.Unmarshal([]byte(dataLine), &gotReq); err != nil {
		t.Fatalf("unmarshal SSE payload: %v", err)
	}
	if gotReq.ID == "" || gotReq.Plugin != "unity" || gotReq.Target != "remote_to_local" || gotReq.HostName != "build-box" {
		t.Fatalf("unexpected SSE payload: %+v", gotReq)
	}

	postReq, err := http.NewRequest(http.MethodPost, ts.URL+"/api/client/approvals/"+gotReq.ID, bytes.NewBufferString(`{"scope":"always"}`))
	if err != nil {
		t.Fatal(err)
	}
	postReq.Header.Set("Content-Type", "application/json")
	postReq.AddCookie(cookie)
	postResp, err := ts.Client().Do(postReq)
	if err != nil {
		t.Fatal(err)
	}
	defer postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("respond status = %d, want 200", postResp.StatusCode)
	}

	got := <-replyCh
	if !got.answered || got.scope != desktop.Always {
		t.Fatalf("got reply %+v, want (Always, true)", got)
	}
}

func TestHostFileApprovalUsesUIModalAndRemembersGrant(t *testing.T) {
	a := newHostApprovals()
	a.allowAnyDir = true
	var gotReq uiApprovalRequest
	uiCalls, nativeCalls := 0, 0
	a.uiAsk = func(_ context.Context, req uiApprovalRequest) (desktop.Scope, bool) {
		uiCalls++
		gotReq = req
		return desktop.Always, true
	}
	a.ask = func(context.Context, string, string) (desktop.Scope, bool) {
		nativeCalls++
		return desktop.Deny, true
	}

	req := hostbridge.FileRequest{
		Tool:    "write_local_file",
		Path:    "/tmp/example.txt",
		Summary: "write /tmp/example.txt (12 bytes)",
		Bytes:   12,
		Write:   true,
	}
	if err := a.approveFile(context.Background(), req); err != nil {
		t.Fatalf("first approveFile: %v", err)
	}
	if uiCalls != 1 || nativeCalls != 0 {
		t.Fatalf("calls: ui=%d native=%d, want 1/0", uiCalls, nativeCalls)
	}
	if gotReq.Kind != "tool" || gotReq.Target != "local" || gotReq.Plugin != hostCommandsPlugin || gotReq.Tool != "write_local_file" {
		t.Fatalf("unexpected UI approval request: %+v", gotReq)
	}
	// Second call should reuse the computer-wide always grant without prompting again.
	if err := a.approveFile(context.Background(), req); err != nil {
		t.Fatalf("second approveFile: %v", err)
	}
	if uiCalls != 1 || nativeCalls != 0 {
		t.Fatalf("second call prompted again: ui=%d native=%d", uiCalls, nativeCalls)
	}
}
