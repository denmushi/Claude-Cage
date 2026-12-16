package workbench

import (
	"errors"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

// A report that only aged out is a recoverable monitoring gap; mismatched or
// forged reports must not get the same treatment. Both use the shared sentinel
// so the workbench never matches translated display strings.
func TestExpiredReportIsRecoverableButMismatchIsNot(t *testing.T) {
	now := time.Now()
	valid := cage.SafetyReport{
		Policy: cage.SafetyPolicyVersion, ID: "r", CheckID: "c",
		RunID: "run", Configuration: "cfg", CreatedAt: now.Add(-time.Hour),
	}
	for _, check := range []struct {
		id       string
		critical bool
	}{
		{"egress_policy", true}, {"proxy_transport", true}, {"dns_transport", true},
		{"guest_settings", true}, {"browser_settings", true}, {"filesystem_boundary", true},
		{"management_boundary", true}, {"fail_closed", true}, {"udp_policy", true},
		{"ipv6_policy", true}, {"exit_consistency", true},
	} {
		valid.Checks = append(valid.Checks, cage.SafetyCheck{
			ID: check.id, Title: check.id, Critical: check.critical,
			State: cage.CheckPassed, Evidence: "fixture", CheckedAt: now.Add(-time.Hour),
		})
	}
	if err := valid.Authorizes("run", "cfg", now); err != nil {
		t.Fatal("fixture report must be valid", err)
	}

	expired := valid
	expired.CreatedAt = now.Add(-cage.SafetyReportLifetime - time.Minute)
	if err := expired.Authorizes("run", "cfg", now); !errors.Is(err, cage.ErrReportExpired) {
		t.Fatalf("expired report must return the shared sentinel, got %v", err)
	}

	mismatched := valid
	mismatched.Configuration = "another-cfg"
	if err := mismatched.Authorizes("run", "cfg", now); errors.Is(err, cage.ErrReportExpired) {
		t.Fatal("a mismatched report must not be treated as merely expired")
	}
	if err := mismatched.Authorizes("run", "cfg", now); err == nil {
		t.Fatal("mismatched report must be rejected")
	}
}

// After a manual recovery publishes a fresh grant, the next lease expiry must
// schedule a new recovery instead of being blocked by the old RunID/Epoch.
func TestRecoveryPendingCheckBindsToObservedClosure(t *testing.T) {
	s := testServer(t)
	old := cage.GateStatus{RunID: "old", Epoch: 3, Configuration: "cfg", Mode: cage.GateClosed, Report: &cage.SafetyReport{ID: "r1"}}
	s.publishGate(old)
	s.scheduleNetworkRecovery(old)
	if !pendingRecoveryFor(old, s) {
		t.Fatal("the closure's own recovery must be pending")
	}
	fresh := cage.GateStatus{RunID: "new", Epoch: 4, Configuration: "cfg", Mode: cage.GateOpen, Report: &cage.SafetyReport{ID: "r2"}}
	s.publishGate(fresh)
	if pendingRecoveryFor(old, s) {
		t.Fatal("a fresh grant must invalidate the previous recovery promise")
	}
	// Sleep/wake produces a new closure on the fresh run; the monitor must
	// schedule a new recovery rather than inheriting the stale promise.
	later := cage.GateStatus{RunID: "new", Epoch: 5, Configuration: "cfg", Mode: cage.GateClosed, Report: &cage.SafetyReport{ID: "r2"}}
	s.scheduleNetworkRecovery(later)
	if !pendingRecoveryFor(later, s) {
		t.Fatal("lease expiry on the fresh run did not schedule a new recovery")
	}
}

func pendingRecoveryFor(state cage.GateStatus, s *Server) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recovery.RunID == state.RunID && s.recovery.Epoch == state.Epoch &&
		s.recovery.Configuration == state.Configuration && !s.networkPaused
}
