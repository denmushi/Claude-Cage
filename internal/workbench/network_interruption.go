package workbench

import (
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

// Diagnostic evidence only. The gate remains the sole owner of permission.
type networkInterruption struct {
	runID, configuration string
	ClosedAt             *time.Time `json:"closed_at,omitempty"`
	Reason               string     `json:"reason,omitempty"`
	LastCheckedAt        *time.Time `json:"last_checked_at,omitempty"`
	LastError            string     `json:"last_error,omitempty"`
	Next                 *time.Time `json:"next,omitempty"`
	RecoveryStatus       string     `json:"recovery_status,omitempty"`
	// Wait is a fixed token for the status bar: guest_memory, host_memory,
	// both_memory, memory, or browser_check. It is not free text.
	Wait string `json:"wait,omitempty"`
}

// Called when publishing an accepted gate state, with s.mu held. A status poll
// after a controller restart cannot identify the first reason of an old closure.
func (s *Server) observeInterruptionLocked(old *cage.GateStatus, state cage.GateStatus) string {
	incident := s.safety.interruption
	if s.networkPaused || s.closing || (incident != nil && (incident.runID != state.RunID || incident.configuration != state.Configuration)) {
		s.safety.interruption = nil
		return ""
	}
	at := state.ChangedAt
	if incident != nil && state.Mode == cage.GateOpen {
		s.safety.interruption = nil
		return "reopened" + transitionTime(at)
	}
	if old == nil || old.Mode != cage.GateOpen || state.Mode != cage.GateClosed || old.RunID != state.RunID || old.Configuration != state.Configuration || state.Epoch != old.Epoch+1 {
		return ""
	}
	incident = &networkInterruption{runID: state.RunID, configuration: state.Configuration, Reason: diagnostics.Redact(state.Reason)}
	if !at.IsZero() {
		incident.ClosedAt = &at
	}
	s.safety.interruption = incident
	return "closed" + transitionTime(at) + " reason=" + incident.Reason
}

func transitionTime(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return " at=" + at.UTC().Format(time.RFC3339Nano)
}

// next is zero for a user-requested check that has no retry scheduled here.
func (s *Server) recordInterruptionCheckLocked(incident *networkInterruption, message string, next time.Time) {
	now := time.Now()
	incident.LastCheckedAt, incident.LastError = &now, message
	event := "recheck_failed"
	if !next.IsZero() {
		event += " next=" + next.UTC().Format(time.RFC3339Nano)
	}
	_ = diagnostics.New(s.profile).Record("warn", "network-interruption", event+" reason="+message)
}

// Copy scheduling data from the current recovery only: a manual action can
// supersede its timer between status polls.
func (s *Server) interruptionStatusLocked(now time.Time) *networkInterruption {
	gate := s.safety.Gate
	if gate == nil || s.networkPaused || s.closing || gate.Mode == cage.GateOpen {
		return nil
	}
	recovery, next, wait := s.networkRecoveryStatusLocked(now)
	current := s.safety.interruption
	if current == nil && recovery == "" {
		return nil
	}
	var view networkInterruption
	if current != nil {
		view = *current
	}
	view.RecoveryStatus = recovery
	view.Next = next
	if wait != "" {
		view.Wait = wait
	}
	return &view
}
