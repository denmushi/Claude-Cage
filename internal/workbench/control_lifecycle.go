package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

const controlProtocol = 1

type ControllerIdentity struct {
	Version  string `json:"version"`
	Build    string `json:"build"`
	Protocol int    `json:"protocol"`
	PID      int    `json:"pid"`
}

func currentController() (ControllerIdentity, error) {
	build, err := version.ExecutableIdentity()
	return ControllerIdentity{Version: version.Version, Build: build, Protocol: controlProtocol, PID: os.Getpid()}, err
}

func (identity ControllerIdentity) matches(other ControllerIdentity) bool {
	return identity.Build != "" && identity.Build == other.Build && identity.Protocol == other.Protocol
}

type launchResponse struct {
	ConfigPath     string             `json:"config_path,omitempty"`
	ClientOnly     bool               `json:"client_only,omitempty"`
	DesktopGateway bool               `json:"desktop_gateway,omitempty"`
	SessionID      string             `json:"session_id,omitempty"`
	URL            string             `json:"url"`
	Controller     ControllerIdentity `json:"controller"`
}

func (s *Server) launcherAuthenticated(w http.ResponseWriter, r *http.Request) bool {
	var input struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &input) {
		return false
	}
	if !equalSecret(input.Token, s.token) {
		http.Error(w, "Launcher refused", http.StatusUnauthorized)
		return false
	}
	return true
}

func (s *Server) handoff(w http.ResponseWriter, r *http.Request) {
	if !s.launcherAuthenticated(w, r) {
		return
	}
	if !s.op.TryLock() {
		http.Error(w, handoffBusyOperation, http.StatusConflict)
		return
	}
	s.handoffLocked(w)
}

// Each refusal names the condition that kept the controller running. The
// launcher reports it with stop_required; the conditions themselves are unchanged.
const (
	handoffBusyOperation = "后台正在执行其他操作。"
	handoffBusyJob       = "有环境任务正在运行。"
	handoffBusyVM        = "环境仍在运行。"
	handoffVMUnknown     = "无法确认环境是否已停止。"
	handoffBusyTerminal  = "仍有终端会话在运行。"
	handoffBusyMobile    = "手机仍在使用此环境。"
	handoffNotReady      = "后台尚未准备好交接。"
)

// handoffLocked takes ownership of the operation lock and releases it on all paths.
func (s *Server) handoffLocked(w http.ResponseWriter) {
	s.handoffWithVMOwnerLocked(w, "")
}

// Installation activation may retain its newly provisioned, verified guest.
// Ordinary updates pass no permitted owner and still require a stopped VM.
func (s *Server) handoffWithVMOwnerLocked(w http.ResponseWriter, permittedOwner string) {
	owners, probeError := controllerVMOwners(s.profile)
	vmBusy := probeError != nil || len(owners) != 0 && (permittedOwner == "" || len(owners) != 1 || owners[0] != permittedOwner)
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		s.op.Unlock()
		http.Error(w, "后台正在更新，请重新打开 Cage。", http.StatusServiceUnavailable)
		return
	}
	reason := ""
	switch {
	case s.jobs.snapshot().Running:
		reason = handoffBusyJob
	case probeError != nil:
		reason = handoffVMUnknown
	case vmBusy:
		reason = handoffBusyVM
	case s.terminals.hasLive():
		reason = handoffBusyTerminal
	case len(s.mobileCLI.activeAccounts()) != 0:
		reason = handoffBusyMobile
	case s.shutdown == nil:
		reason = handoffNotReady
	}
	if reason != "" {
		s.mu.Unlock()
		s.op.Unlock()
		http.Error(w, reason, http.StatusConflict)
		return
	}
	s.closing = true
	s.mu.Unlock()
	if err := managedproxy.Stop(s.profile); err != nil {
		s.mu.Lock()
		s.closing = false
		s.mu.Unlock()
		s.op.Unlock()
		http.Error(w, "代理尚未停止，未继续后台更新。", http.StatusConflict)
		return
	}
	// A fixed length keeps the complete acknowledgement readable even if
	// cancellation prevents net/http from writing a final chunk afterwards.
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", "18")
	_, _ = w.Write([]byte("{\"stopping\":true}\n"))
	// Publish the acknowledgement before cancelling this request. Admission is
	// already sealed; shutdown must not wait for requests while holding op.
	_ = http.NewResponseController(w).Flush()
	s.op.Unlock()
	go s.shutdown()
}

// handoffPreservingVMLocked retires the control service while leaving an
// already-running guest intact so a replacement controller in the active
// desktop session can reattach without interrupting the VM. Active jobs,
// terminals, and mobile CLI sessions still refuse handoff.
func (s *Server) handoffPreservingVMLocked(w http.ResponseWriter) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		s.op.Unlock()
		http.Error(w, "后台正在更新，请重新打开 Cage。", http.StatusServiceUnavailable)
		return
	}
	reason := ""
	switch {
	case s.jobs.snapshot().Running:
		reason = handoffBusyJob
	case s.terminals.hasLive():
		reason = handoffBusyTerminal
	case len(s.mobileCLI.activeAccounts()) != 0:
		reason = handoffBusyMobile
	case s.shutdown == nil:
		reason = handoffNotReady
	}
	if reason != "" {
		s.mu.Unlock()
		s.op.Unlock()
		http.Error(w, reason, http.StatusConflict)
		return
	}
	s.closing = true
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", "18")
	_, _ = w.Write([]byte("{\"stopping\":true}\n"))
	_ = http.NewResponseController(w).Flush()
	s.op.Unlock()
	go s.shutdown()
}

func controllerHasVM(profile string) bool {
	running, err := controllerVMState(profile)
	return err != nil || running
}

// Callers that display a state must distinguish a missing VM from a failed probe.
func controllerVMState(profile string) (bool, error) {
	owners, err := controllerVMOwners(profile)
	return len(owners) != 0, err
}

// Upper bound for one probe of the environment's running state.
const vmProbeTimeout = 15 * time.Second

func controllerVMOwners(profile string) ([]string, error) {
	if containerenv.Configured(profile) {
		environment, err := containerenv.Load(profile)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		state, err := environment.State(ctx)
		if err != nil || !state.Running {
			return nil, err
		}
		return []string{fmt.Sprintf("%s/%d", state.ContainerID, state.PID)}, nil
	}
	records, err := cage.RunningRecordPaths(filepath.Join(profile, "state", "lima"))
	if err != nil {
		return nil, err
	}
	var owners []string
	for _, path := range records {
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(b)) == 0 || !json.Valid(b) {
			// Only a crash or power loss can leave an empty or cut-off record
			// (see cage.Config.RecordRunningAt); it names no live owner.
			continue
		}
		var record struct {
			PID     int    `json:"pid"`
			Started string `json:"started"`
		}
		if json.Unmarshal(b, &record) != nil || record.PID <= 0 {
			return nil, errors.New("环境进程记录无效")
		}
		if processExists(record.PID) && cage.ProcessStartMatches(record.PID, record.Started) {
			owners = append(owners, fmt.Sprintf("%s/%d", filepath.Base(filepath.Dir(path)), record.PID))
		}
	}
	return owners, nil
}
