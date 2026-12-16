package workbench

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

func TestNetworkInterruptionSurvivesRechecksOnlyOnTheSameRoute(t *testing.T) {
	s, gate := failedMonitoringServer(t)
	type interruption struct {
		Reason        string
		ClosedAt      time.Time `json:"closed_at"`
		LastError     string    `json:"last_error"`
		LastCheckedAt time.Time `json:"last_checked_at"`
		Next          time.Time
	}
	status := func() *interruption {
		t.Helper()
		w := httptest.NewRecorder()
		s.status(w, httptest.NewRequest("GET", "/api/status", nil))
		var v struct {
			Outage *interruption `json:"network_interruption"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.Outage
	}
	first := status()
	if first == nil || first.Reason != "guest observation timed out" || first.ClosedAt.IsZero() {
		t.Fatalf("missing actual first closure: %+v", first)
	}
	// attach can fail before BeginCheck. The gate then has no new reason.
	err := s.runNetworkRecovery(s.recovery, func() error { return errors.New("DNS 没有响应 at 203.0.113.8") })
	latest := status()
	if err == nil || latest == nil || !latest.ClosedAt.Equal(first.ClosedAt) || latest.Reason != first.Reason ||
		!strings.Contains(latest.LastError, "DNS 没有响应") || strings.Contains(latest.LastError, "203.0.113.8") || latest.LastCheckedAt.IsZero() || !latest.Next.Equal(s.recovery.Next) {
		t.Fatalf("recheck lost origin or leaked the endpoint: %+v", latest)
	}
	if err := gate.BeginCheck(); err != nil {
		t.Fatal(err)
	}
	s.publishGate(gate.Status())
	grantTestGate(t, gate)
	s.publishGate(gate.Status())
	if status() != nil {
		t.Fatal("reopened gate retained active interruption")
	}
	records, err := diagnostics.New(s.profile).EventsSince(first.ClosedAt.Add(-time.Second), "network-interruption")
	if err != nil || len(records) < 3 {
		t.Fatalf("missing closure, recheck or recovery evidence: %d (%v)", len(records), err)
	}
	gate.Close("another failure")
	s.publishGate(gate.Status())
	if status() == nil {
		t.Fatal("second interruption missing")
	}
	if err := s.pauseNetworkNow("manual pause"); err != nil {
		t.Fatal(err)
	}
	if status() != nil {
		t.Fatal("manual pause retained an outage")
	}
	if err := s.resumeNetworkIntentAt(s.safety.pauseVersion); err != nil {
		t.Fatal(err)
	}
	if status() != nil {
		t.Fatal("resume revived a superseded outage")
	}
	if err := gate.BeginCheck(); err != nil {
		t.Fatal(err)
	}
	grantTestGate(t, gate)
	s.publishGate(gate.Status())
	gate.Close("third failure")
	s.publishGate(gate.Status())
	if status() == nil {
		t.Fatal("expected current route interruption")
	}
	replacement := gate.Status()
	replacement.Mode, replacement.Configuration = cage.GateChecking, "replacement-route"
	replacement.Epoch++
	s.publishGate(replacement)
	if status() != nil {
		t.Fatal("new route carried old evidence")
	}

}
