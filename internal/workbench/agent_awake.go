package workbench

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/keepawake"
)

//go:embed agent_activity.py
var agentActivityProbe []byte

const agentAwakePoll = 5 * time.Second

type awakePreferences struct {
	Enabled    bool   `json:"enabled"`
	PairedMode string `json:"pairedMode"`
}

type agentAwakeController struct {
	mu    sync.Mutex
	prefs awakePreferences
	run   *agentAwakeRun
}

type agentAwakeRun struct {
	cancel   context.CancelFunc
	done     chan struct{}
	mu       sync.Mutex
	decision keepawake.Decision
	power    keepawake.State
}

func (s *Server) supportsAgentAwake() bool {
	// This policy targets macOS idle sleep for a VM hosted by this workload.
	// Windows and Linux retain their existing paired-device policy.
	return runtime.GOOS == "darwin" && !s.desktopEntry && s.localVMStorage()
}

func (s *Server) loadAgentAwake() error {
	if !s.supportsAgentAwake() {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(s.profile, "agent-awake.json"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var prefs awakePreferences
	if json.Unmarshal(data, &prefs) != nil || !validPairedMode(prefs.PairedMode) {
		return errors.New("无法读取 Agent 防休眠设置")
	}
	a := &s.agentAwake
	a.mu.Lock()
	defer a.mu.Unlock()
	s.applyAgentAwakeLocked(prefs)
	return nil
}

func validPairedMode(mode string) bool { return mode == "always" || mode == "activity" }

// The settings lock serializes persistence, paired-device policy, and the
// observer's lifetime. The observer uses its own lock for status publication.
func (s *Server) applyAgentAwakeLocked(prefs awakePreferences) {
	a := &s.agentAwake
	a.prefs = prefs
	p := &s.phones
	var released <-chan struct{}
	p.mu.Lock()
	p.activityOnly = prefs.PairedMode == "activity"
	if p.activityOnly {
		released = s.stopPowerLocked()
	} else {
		s.ensurePowerLocked()
	}
	p.mu.Unlock()
	if released != nil {
		<-released
	}
	if !prefs.Enabled {
		a.stopLocked()
	} else if a.run == nil {
		s.startAgentAwakeLocked()
	}
}

func (s *Server) startAgentAwakeLocked() {
	ctx, cancel := context.WithCancel(s.lifetimeContext())
	run := &agentAwakeRun{cancel: cancel, done: make(chan struct{}), decision: keepawake.Decision{Reason: "unknown"}}
	s.agentAwake.run = run
	go run.watch(ctx, s.sampleAgentAwake, keepawake.Run)
}

func (a *agentAwakeController) stopLocked() {
	if a.run != nil {
		a.run.cancel()
		<-a.run.done
		a.run = nil
	}
}

func (s *Server) stopAgentAwake(restart bool) {
	a := &s.agentAwake
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopLocked()
	if restart && a.prefs.Enabled {
		s.startAgentAwakeLocked()
	}
}

type agentAwakeView struct {
	awakePreferences
	Supported bool       `json:"supported"`
	Paired    bool       `json:"paired"`
	Active    bool       `json:"active"`
	Reason    string     `json:"reason"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Error     string     `json:"error,omitempty"`
}

func (s *Server) agentAwakeSettings(w http.ResponseWriter, r *http.Request) {
	supported := s.supportsAgentAwake()
	a := &s.agentAwake
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.Method == http.MethodPost {
		if !supported || !s.hasTrustedView(r) {
			http.Error(w, "请在本机 Mac 工作台设置 Agent 防休眠", http.StatusForbidden)
			return
		}
		var input struct {
			Enabled    *bool  `json:"enabled"`
			PairedMode string `json:"pairedMode"`
		}
		if !readJSON(w, r, &input, 1024) {
			return
		}
		if input.Enabled == nil || !validPairedMode(input.PairedMode) {
			http.Error(w, "请选择 Agent 防休眠和手机配对策略", http.StatusBadRequest)
			return
		}
		prefs := awakePreferences{*input.Enabled, input.PairedMode}
		if err := writePrivate(filepath.Join(s.profile, "agent-awake.json"), prefs); err != nil {
			requestError(w, err)
			return
		}
		s.applyAgentAwakeLocked(prefs)
	}
	s.phones.mu.Lock()
	view := agentAwakeView{awakePreferences: a.prefs, Supported: supported, Paired: len(s.phones.slots) > 0, Reason: "disabled"}
	s.phones.mu.Unlock()
	if view.PairedMode == "" {
		view.PairedMode = "always"
	}
	if run := a.run; run != nil {
		run.mu.Lock()
		view.Reason, view.Active, view.Error = run.decision.Reason, run.power.Active, run.power.Error
		if !run.decision.ExpiresAt.IsZero() {
			deadline := run.decision.ExpiresAt
			view.ExpiresAt = &deadline
		}
		run.mu.Unlock()
	}
	jsonReply(w, view)
}

type agentAwakeSample struct {
	snapshot    keepawake.Snapshot
	resetReason string
	err         error
}

func (s *Server) sampleAgentAwake(ctx context.Context) agentAwakeSample {
	if !s.supportsAgentAwake() || (s.remote != nil && s.remote.isRemote()) || !s.vmRunning() {
		return agentAwakeSample{resetReason: "idle"}
	}
	s.mu.Lock()
	ready := s.ready && !s.closing
	s.mu.Unlock()
	if !ready {
		return agentAwakeSample{err: errors.New("environment unavailable")}
	}
	low, err := keepawake.LowBattery(ctx)
	if err != nil {
		return agentAwakeSample{err: err}
	}
	if low {
		return agentAwakeSample{resetReason: "lowBattery"}
	}
	raw, _, err := s.link().QuickInput(ctx, "exec /usr/bin/python3 -I -", agentActivityProbe, 64<<10)
	var sample struct {
		keepawake.Snapshot
		Terminals []awakeTerminalBinding `json:"terminals"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &sample)
		if err == nil && sample.Tasks == nil {
			err = errors.New("incomplete guest activity snapshot")
		}
	}
	if err == nil {
		now := time.Now()
		s.terminals.applyAwakeTerminals(&sample.Snapshot, sample.Terminals, now)
		sample.Tasks = append(sample.Tasks, s.mobileCLI.awakeTasks(now)...)
	}
	return agentAwakeSample{snapshot: sample.Snapshot, err: err}
}

func awakeTaskID(session, request string) string {
	sum := sha256.Sum256([]byte(session + "\x00" + request))
	return hex.EncodeToString(sum[:16])
}

// Cage owns the live subprocess and the approval channel of mobile CLI turns.
// Only the current turn id and its original approval deadline enter the policy.
func (m *mobileCLIStore) awakeTasks(now time.Time) []keepawake.Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	var tasks []keepawake.Task
	for session, run := range m.active {
		if run.cancel == nil || len(run.record.Turns) == 0 {
			continue
		}
		turn := run.record.Turns[len(run.record.Turns)-1]
		if turn.Status != "running" {
			continue
		}
		task := keepawake.Task{ID: awakeTaskID(session, turn.ID), State: "running"}
		if run.pending != nil && turn.Approval != nil {
			task.ID = awakeTaskID(session, turn.Approval.ID)
			task.State = "approval"
			if deadline, ok := run.pending.ctx.Deadline(); ok {
				task.AgeSeconds = max(0, int64((10*time.Minute-deadline.Sub(now))/time.Second))
			}
		}
		tasks = append(tasks, task)
	}
	return tasks
}

// Observation can block on SSH. Independently time the host assertion so a
// stalled guest cannot extend either the activity lease or an approval.
func (run *agentAwakeRun) watch(ctx context.Context, sample func(context.Context) agentAwakeSample, hold func(context.Context, func(keepawake.State))) {
	defer close(run.done)
	results := make(chan agentAwakeSample)
	samplerDone := make(chan struct{})
	go func() {
		defer close(samplerDone)
		ticker := time.NewTicker(agentAwakePoll)
		defer ticker.Stop()
		for ctx.Err() == nil {
			probe, cancel := context.WithTimeout(ctx, 6*time.Second)
			result := sample(probe)
			cancel()
			select {
			case results <- result:
			case <-ctx.Done():
				return
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() { <-samplerDone }()
	var policy keepawake.AgentPolicy
	var release func()
	stop := func() {
		if release != nil {
			release()
			release = nil
		}
	}
	defer stop()
	var expires <-chan time.Time
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for ctx.Err() == nil {
		var decision keepawake.Decision
		select {
		case <-ctx.Done():
			return
		case <-expires:
			decision = policy.Decision(time.Now())
		case result := <-results:
			now := time.Now()
			if result.resetReason != "" {
				policy.Reset()
				decision.Reason = result.resetReason
			} else {
				if result.err != nil || policy.Observe(now, result.snapshot) != nil {
					policy.Unavailable()
				}
				decision = policy.Decision(now)
			}
		}
		if decision.Hold && release == nil {
			powerCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			release = func() {
				cancel()
				<-done
			}
			go func() {
				defer close(done)
				hold(powerCtx, func(state keepawake.State) { run.mu.Lock(); run.power = state; run.mu.Unlock() })
			}()
		} else if !decision.Hold {
			stop()
		}
		run.mu.Lock()
		run.decision = decision
		run.mu.Unlock()
		timer.Stop()
		expires = nil
		if decision.Hold && !decision.ExpiresAt.IsZero() {
			timer.Reset(time.Until(decision.ExpiresAt))
			expires = timer.C
		}
	}
}
