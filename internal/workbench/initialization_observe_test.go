package workbench

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// initializationAs sends a trusted local initialization request with the
// given initiator: "setup" is the desktop window, "agent" an agent tool call.
func initializationAs(s *Server, initiator, action string) *httptest.ResponseRecorder {
	method, body := http.MethodGet, ""
	if action != "" {
		method, body = http.MethodPost, `{"action":"`+action+`"}`
	}
	r := httptest.NewRequest(method, s.origin+"/api/environment/initialization", strings.NewReader(body))
	r.Header.Set("Origin", s.origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(jobInitiatorHeader, initiator)
	r.AddCookie(&http.Cookie{Name: s.cookieName(), Value: s.session})
	r.AddCookie(&http.Cookie{Name: s.cookieName() + "-desktop", Value: trustedViewProof(s.token)})
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	return w
}

func initializationViewAs(t *testing.T, s *Server, initiator string) initializationView {
	t.Helper()
	var view initializationView
	if w := initializationAs(s, initiator, ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
		t.Fatalf("initialization status: %d %s", w.Code, w.Body.String())
	}
	return view
}

// runAgentJob admits a real agent job and returns once its worker holds s.op.
func runAgentJob(t *testing.T, s *Server, kind string) (Job, func()) {
	t.Helper()
	running, release := make(chan struct{}), make(chan struct{})
	job, err := s.jobs.submitWithInitiator(&s.op, kind, jobInitiatorAgent, 0, nil, nil, func() error {
		close(running)
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	awaitJobSignal(t, running)
	finished := false
	finish := func() {
		if !finished {
			finished = true
			close(release)
			awaitJobIdle(t, &s.jobs)
		}
	}
	t.Cleanup(finish)
	return job, finish
}

func initializationRecordExists(t *testing.T, s *Server) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(s.profile, "initialization.json"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestInitializationStatusShowsAgentFirstInstallWithoutWriting(t *testing.T) {
	s := testServer(t)
	s.releaseDesktopOnboarding() // the agent took over first-run setup
	job, finish := runAgentJob(t, s, "start")

	// The window's single read already shows the install; it sends no begin.
	if view := initializationViewAs(t, s, jobInitiatorSetup); !view.Required || !view.Started || view.Tracked || view.Prepared {
		t.Fatalf("status during agent install: %+v", view)
	}
	// Mutations keep the operation lock, including the agent's own begin.
	for _, initiator := range []string{jobInitiatorAgent, jobInitiatorSetup} {
		action := map[string]string{jobInitiatorAgent: "begin", jobInitiatorSetup: "install"}[initiator]
		if w := initializationAs(s, initiator, action); w.Code != http.StatusConflict {
			t.Fatalf("%s %s during install: %d %s", initiator, action, w.Code, w.Body.String())
		}
	}
	if initializationRecordExists(t, s) {
		t.Fatal("reading or rejected requests wrote the initialization record")
	}
	s.mu.Lock()
	released := s.desktopOnboardingReleased
	s.mu.Unlock()
	if current := s.jobs.snapshot(); !released || current.ID != job.ID || current.Initiator != jobInitiatorAgent || !current.Running || current.CanceledBy != "" {
		t.Fatalf("observing changed ownership: released=%v job=%+v", released, current)
	}

	// Idle: the ordinary first-run flow is unchanged.
	finish()
	if view := initializationViewAs(t, s, jobInitiatorSetup); !view.Required || view.Started {
		t.Fatalf("idle fresh profile: %+v", view)
	}
	if w := initializationAs(s, jobInitiatorSetup, "begin"); w.Code != http.StatusOK {
		t.Fatalf("idle begin: %d %s", w.Code, w.Body.String())
	}
	data, err := os.ReadFile(filepath.Join(s.profile, "initialization.json"))
	var record initializationRecord
	if err != nil || json.Unmarshal(data, &record) != nil || record != (initializationRecord{Version: 1}) {
		t.Fatalf("idle begin record %s %v", data, err)
	}
	if view, err := s.initializationState(); err != nil || !view.Tracked || !view.DesktopActive {
		t.Fatalf("idle begin did not claim desktop onboarding: %+v %v", view, err)
	}
}

// The window read status before the agent's install was admitted, so it sends
// begin. Desktop setup gets a read-only answer whether the job's worker holds
// s.op or is still waiting for it.
func TestInitializationSetupBeginRacingAgentInstallIsReadOnly(t *testing.T) {
	s := testServer(t)
	if view := initializationViewAs(t, s, jobInitiatorSetup); view.Started {
		t.Fatalf("idle status reported started: %+v", view)
	}
	_, finish := runAgentJob(t, s, "start")
	if w := initializationAs(s, jobInitiatorSetup, "begin"); w.Code != http.StatusOK || w.Body.String() != "{\"completed\":false}\n" {
		t.Fatalf("setup begin while install holds s.op: %d %q", w.Code, w.Body.String())
	}
	finish()

	s.setJobForTest(Job{ID: "admitted", Kind: "guest-install", Initiator: jobInitiatorAgent, Running: true})
	if w := initializationAs(s, jobInitiatorSetup, "begin"); w.Code != http.StatusOK {
		t.Fatalf("setup begin before the worker runs: %d %s", w.Code, w.Body.String())
	}
	if w := initializationAs(s, jobInitiatorAgent, "begin"); w.Code != http.StatusConflict {
		t.Fatalf("agent begin was answered as an observer: %d %s", w.Code, w.Body.String())
	}
	if initializationRecordExists(t, s) {
		t.Fatal("observing wrote the initialization record")
	}
	if !s.op.TryLock() {
		t.Fatal("observing leaked the operation lock")
	}
	s.op.Unlock()
}

func TestInitializationIgnoresUnrelatedJobsAndReadyEnvironments(t *testing.T) {
	s := testServer(t)
	_, finish := runAgentJob(t, s, "proxy")
	if view := initializationViewAs(t, s, jobInitiatorSetup); !view.Required || view.Started {
		t.Fatalf("unrelated job reported as an install: %+v", view)
	}
	if w := initializationAs(s, jobInitiatorSetup, "begin"); w.Code != http.StatusConflict {
		t.Fatalf("begin during unrelated job: %d %s", w.Code, w.Body.String())
	}
	finish()

	// An existing environment's start is no first installation. A begin that
	// raced setup finishing gets begin's existing no-op reply, without writes.
	base := filepath.Join(s.profile, "state", "lima", "base")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{filepath.Join(base, "lima.yaml"): "vmType: qemu\n", filepath.Join(base, "diffdisk"): "disk", filepath.Join(s.profile, "state", ".agent-vm-base-version"): "fixture"} {
		if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runAgentJob(t, s, "start")
	if view := initializationViewAs(t, s, jobInitiatorSetup); view.Required || view.Started || !view.Prepared {
		t.Fatalf("start of prepared environment: %+v", view)
	}
	if w := initializationAs(s, jobInitiatorSetup, "begin"); w.Code != http.StatusOK || w.Body.String() != "{\"completed\":true}\n" {
		t.Fatalf("setup begin after setup finished: %d %q", w.Code, w.Body.String())
	}
	if initializationRecordExists(t, s) {
		t.Fatal("begin on a ready environment wrote the initialization record")
	}
}

func TestInitializationBeginObservationKeepsAccountGate(t *testing.T) {
	s := testServer(t)
	account, err := loadLocalAccount(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	s.account = account
	t.Cleanup(account.lock)
	runAgentJob(t, s, "start")
	if w := initializationAs(s, jobInitiatorSetup, "begin"); w.Code != http.StatusLocked {
		t.Fatalf("begin without an account: %d %s", w.Code, w.Body.String())
	}
}

func TestOpeningFreshWindowLeavesAgentInstallInControl(t *testing.T) {
	s := agentTestController(t)
	// Hold the shared operation lock so the real environment.start request
	// returns its job ID before its worker can finish on this offline profile.
	s.op.Lock()
	unlocked := false
	defer func() {
		if !unlocked {
			s.op.Unlock()
		}
	}()
	data, err := AgentCall(t.Context(), s.configPath, "environment.start", json.RawMessage(`{"guest_system":"debian-13"}`))
	if err != nil {
		t.Fatal(err)
	}
	var original Job
	if err := json.Unmarshal(data, &original); err != nil || original.ID == "" || !original.Running {
		t.Fatalf("agent start: %+v %v", original, err)
	}
	for i := 0; i < 2; i++ {
		view := initializationViewAs(t, s, jobInitiatorSetup)
		if !view.Required || !view.Started || view.DesktopActive || view.Tracked {
			t.Fatalf("opening or reopening claimed first-run setup: %+v", view)
		}
		w := requestWithHeader(s, "GET", "/api/status", "", jobInitiatorHeader, jobInitiatorSetup)
		var status struct {
			Job Job `json:"job"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || status.Job.ID != original.ID || !status.Job.Running || status.Job.Initiator != jobInitiatorAgent {
			t.Fatalf("setup poll did not follow the Agent job: %+v (HTTP %d)", status.Job, w.Code)
		}
	}
	s.op.Unlock()
	unlocked = true
	finished := awaitJobIdle(t, &s.jobs)
	if finished.ID != original.ID || finished.Canceled || finished.CanceledBy != "" || finished.Initiator != jobInitiatorAgent {
		t.Fatalf("opening the window altered the running job: %+v", finished)
	}
	if s.desktopOnboardingActive() || initializationRecordExists(t, s) {
		t.Fatal("observation took over the Agent's next installation attempt")
	}
}

func TestReopenDuringFirstInstallWithPreparedDisk(t *testing.T) {
	s := testServer(t)
	job, _ := runAgentJob(t, s, "start")
	// The base is now on disk, but startEnvironment is still starting the
	// new instance and checking its services under the same setup progress.
	dir := s.instanceDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lima.yaml", "disk"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s.jobs.execution().setSetupProgress(&SetupProgress{Phase: "services", Label: "正在启动本机环境"})
	view := initializationViewAs(t, s, jobInitiatorSetup)
	if !view.Required || !view.Started || !view.Prepared || s.jobs.snapshot().ID != job.ID {
		t.Fatalf("reopening the desktop lost late installation progress: %+v", view)
	}
}
