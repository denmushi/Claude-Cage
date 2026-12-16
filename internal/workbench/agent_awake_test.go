package workbench

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/keepawake"
)

func TestAgentAwakeSettingsAndPairing(t *testing.T) {
	const path = "/api/agent-awake"
	s := testServer(t)
	t.Cleanup(func() { s.stopAgentAwake(false); s.stopPhone() })
	get := func() agentAwakeView {
		t.Helper()
		reply := desktopRequestForTest(s, http.MethodGet, path, nil)
		var v agentAwakeView
		if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &v) != nil {
			t.Fatal(reply.Code, reply.Body.String())
		}
		return v
	}
	save := func(body string, code int) {
		t.Helper()
		reply := desktopRequestForTest(s, http.MethodPost, path, []byte(body))
		if reply.Code != code {
			t.Fatal(reply.Code, reply.Body.String())
		}
	}
	if v := get(); v.Enabled || v.PairedMode != "always" || v.Reason != "disabled" || v.Active {
		t.Fatal(v)
	}
	const activity = `{"enabled":true,"pairedMode":"activity"}`
	if !s.supportsAgentAwake() {
		save(activity, 403)
		return
	}
	if response := request(s, "POST", path, s.origin, activity, true); response.Code != 403 {
		t.Fatal("untrusted write", response.Code)
	}
	save(`{"enabled":true}`, 400)
	s.phones.mu.Lock()
	s.phones.slots = []*phoneSlot{{}}
	s.ensurePowerLocked()
	original := s.phones.powerCtx
	s.phones.mu.Unlock()
	if original == nil {
		t.Fatal("paired phone failed to hold power")
	}
	save(activity, 200)
	if original.Err() == nil {
		t.Fatal("switch retained the pairing assertion")
	}
	if v := get(); !v.Paired || !v.Enabled || v.PairedMode != "activity" {
		t.Fatal(v)
	}
	restarted := &Server{profile: s.profile}
	defer restarted.stopAgentAwake(false)
	if err := restarted.loadAgentAwake(); err != nil || !restarted.phones.activityOnly || restarted.agentAwake.run == nil {
		t.Fatal("restore", err)
	}
	save(`{"enabled":false,"pairedMode":"activity"}`, 200)
	if v := get(); v.Active || !v.Paired || v.Reason != "disabled" {
		t.Fatal(v)
	}
	save(`{"enabled":false,"pairedMode":"always"}`, 200)
	if s.phones.powerCtx == nil || !get().Paired {
		t.Fatal("lost pairing or did not restore phone assertion")
	}
}

func TestAgentAwakeAssertionDeadlineIndependentOfGuest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	run := &agentAwakeRun{done: make(chan struct{})}
	defer func() { cancel(); <-run.done }()
	started, stopped := make(chan struct{}), make(chan struct{})
	probe := func(ctx context.Context) agentAwakeSample {
		return agentAwakeSample{snapshot: keepawake.Snapshot{BootID: "11111111-2222-3333-4444-555555555555", Tasks: []keepawake.Task{{ID: strings.Repeat("1", 32), State: "approval", AgeSeconds: 599}}}}
	}
	go run.watch(ctx, probe, func(ctx context.Context, report func(keepawake.State)) {
		close(started)
		report(keepawake.State{Active: true})
		<-ctx.Done()
		report(keepawake.State{})
		close(stopped)
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("approval failed to hold")
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("approval remained awake until next poll")
	}
}

func TestAgentAwakeMobileConcurrentApproval(t *testing.T) {
	now := time.Now()
	pending, cancel := context.WithDeadline(context.Background(), now.Add(3*time.Minute))
	defer cancel()
	record := func(id string) *mobileRecord {
		return &mobileRecord{mobileSession: mobileSession{Turns: []mobileTurn{{ID: id, Status: "running"}}}}
	}
	a := record("11111111-1111-4111-8111-111111111111")
	b := record("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	b.Turns[0].Approval = &mobileApproval{ID: "22222222-2222-4222-8222-222222222222"}
	m := mobileCLIStore{active: map[string]*mobileRun{"first": {cancel: cancel, record: a}, "second": {cancel: cancel, record: b, pending: &mobileDecision{ctx: pending}}}}
	tasks := m.awakeTasks(now)
	if len(tasks) != 2 {
		t.Fatal(tasks)
	}
	states := map[string]keepawake.Task{}
	for _, task := range tasks {
		states[task.State] = task
	}
	if states["approval"].AgeSeconds != 420 || states["running"].ID != awakeTaskID("first", a.Turns[0].ID) {
		t.Fatal(tasks)
	}
	delete(m.active, "first")
	b.Turns[0].Status = "stopping"
	if got := m.awakeTasks(now); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAgentAwakeCodexPermissionFromSameLiveTerminal(t *testing.T) {
	now := time.Now()
	session := newTerminalSession(nil)
	session.programStatus.id = strings.Repeat("a", 32)
	observe := func(s string, when time.Time) {
		// PTY reads need not align even with the escape prefix or terminator.
		for i := range len(s) {
			session.programStatus.observe([]byte{s[i]}, when)
		}
	}
	approval := "\x1b]7501;state=blocked:app=codex:kind=permission\x1b\\"
	observe(approval, now.Add(-8*time.Minute))
	observe(approval, now.Add(-time.Minute))
	observe("\x1b]7501;state=idle:app=codex:id=startup/hooks\x07", now)
	manager := terminalManager{sessions: map[string]*terminalSession{"test": session}}
	key, child := strings.Repeat("1", 32), strings.Repeat("2", 32)
	binding := awakeTerminalBinding{TerminalID: session.programStatus.id, TaskID: key, ProcessAge: 700, Unknown: true}
	snapshot := func(b awakeTerminalBinding) keepawake.Snapshot {
		s := keepawake.Snapshot{Tasks: []keepawake.Task{{ID: key, State: "running"}, {ID: child, State: "running"}}}
		manager.applyAwakeTerminals(&s, []awakeTerminalBinding{b}, now)
		return s
	}
	got := snapshot(binding)
	if got.Unknown || len(got.Tasks) != 2 || got.Tasks[0].ID != child || got.Tasks[1].State != "approval" || got.Tasks[1].AgeSeconds != 480 {
		t.Fatal(got)
	}
	// A durable completion supersedes an older, still visible permission prompt.
	finished := 5.0
	completed := keepawake.Snapshot{Tasks: []keepawake.Task{{ID: child, State: "running"}}}
	binding.IdleSince = &finished
	manager.applyAwakeTerminals(&completed, []awakeTerminalBinding{binding}, now)
	if completed.Unknown || len(completed.Tasks) != 1 || completed.Tasks[0].ID != child {
		t.Fatal(completed)
	}
	binding.IdleSince = nil
	// A new process occupying the same PTY cannot inherit its predecessor's approval.
	binding.ProcessAge = 2
	got = snapshot(binding)
	if !got.Unknown || got.Tasks[0].State != "running" {
		t.Fatal(got)
	}
	observe("\x1b]7501;state=idle:app=codex\x07", now)
	got = snapshot(binding)
	if got.Unknown || len(got.Tasks) != 1 || got.Tasks[0].ID != child {
		t.Fatal(got)
	}
}

func TestAgentAwakeCodexRelaunchInSameTerminal(t *testing.T) {
	for _, tc := range []struct{ status, want string }{
		{"state=working", "running"},
		{"state=blocked:kind=permission", "approval"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			now := time.Now()
			session := newTerminalSession(nil)
			session.programStatus.id = strings.Repeat("a", 32)
			manager := terminalManager{sessions: map[string]*terminalSession{"tab": session}}
			report := []byte("\x1b]7501;app=codex:" + tc.status + "\x07")
			session.programStatus.observe(report, now.Add(-20*time.Minute))
			binding := awakeTerminalBinding{TerminalID: session.programStatus.id, TaskID: strings.Repeat("b", 32), ProcessAge: 5, Unknown: true}
			snapshot := func(at time.Time) keepawake.Snapshot {
				snap := keepawake.Snapshot{Tasks: []keepawake.Task{}}
				manager.applyAwakeTerminals(&snap, []awakeTerminalBinding{binding}, at)
				return snap
			}
			if got := snapshot(now); !got.Unknown || len(got.Tasks) != 0 {
				t.Fatal("new foreground process inherited a stale status", got)
			}
			// The previous process exited without sending clear. The new one
			// sends the same status and has no durable rollout (--ephemeral).
			session.programStatus.observe(report, now.Add(-time.Second))
			got := snapshot(now)
			if got.Unknown || len(got.Tasks) != 1 || got.Tasks[0].State != tc.want {
				t.Fatal("fresh status was discarded", got)
			}
			if tc.want == "approval" {
				first := got.Tasks[0]
				binding.ProcessAge += 60
				session.programStatus.observe(report, now.Add(time.Minute))
				repeated := snapshot(now.Add(time.Minute)).Tasks[0]
				if first.AgeSeconds > 5 || repeated.ID != first.ID || repeated.AgeSeconds != first.AgeSeconds+60 {
					t.Fatal("repeated approval changed its deadline", first, repeated)
				}
			}
		})
	}
}

func TestAgentAwakeBelongsToLocalDesktop(t *testing.T) {
	gateway, local := gatewayFixture(t)
	gateway.desktopEntry = true
	d := gateway.remote.desktop
	generation := chooseLocal(t, d, d.context().ConnectionID)
	path := "/api/agent-awake?connection=" + generation
	input := `{"enabled":true,"pairedMode":"activity"}`
	if w := request(gateway, "POST", path, gateway.origin, input, true); w.Code != 403 || local.commands.Load() != 0 {
		t.Fatal("untrusted window reached local power policy", w.Code)
	}
	if w := desktopRequestForTest(gateway, "POST", path, []byte(input)); w.Code != 200 || local.commands.Load() != 1 {
		t.Fatal("local desktop could not set local policy", w.Code)
	}
	d.mu.Lock()
	d.active.mode = "remote"
	d.mu.Unlock()
	if w := desktopRequestForTest(gateway, "POST", path, []byte(input)); w.Code != 403 || local.commands.Load() != 1 {
		t.Fatal("remote selection reached workload power policy", w.Code)
	}
}
