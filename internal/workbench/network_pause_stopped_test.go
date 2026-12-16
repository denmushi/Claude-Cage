package workbench

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

func gateRecordPath(s *Server) string { return filepath.Join(s.instanceDir(), "cage-gate.json") }

func assertPauseDurable(t *testing.T, s *Server) {
	t.Helper()
	if !s.networkPaused {
		t.Fatal("pause intent was not kept in memory")
	}
	reloaded := reloadedIntentServer(t, s)
	if err := reloaded.restoreNetworkIntent(); err != nil || !reloaded.networkPaused {
		t.Fatal("pause intent was not persisted", err)
	}
}

func TestManualPauseAcknowledgesStoppedEnvironmentWithoutGate(t *testing.T) {
	s := testServer(t)
	w := request(s, "POST", "/api/safety/close", s.origin, "{}", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"paused":true`) {
		t.Fatalf("stopped environment pause rejected: %d %s", w.Code, w.Body.String())
	}
	assertPauseDurable(t, s)
	s.mu.Lock()
	open := s.networkOpenLocked(time.Now())
	s.mu.Unlock()
	if open {
		t.Fatal("pause reported external networking open")
	}
	if _, err := os.Lstat(gateRecordPath(s)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("pause created a gate record", err)
	}
	if s.vmRunning() || s.jobs.snapshot().Running {
		t.Fatal("pause started the environment or a job")
	}
}

func TestManualPauseWithStoppedGateController(t *testing.T) {
	for _, tc := range []struct {
		name string
		pid  int
		want int
	}{
		{"stopped", -1, 200},
		{"running", os.Getpid(), 400},
		{"unknown", 0, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			if err := os.MkdirAll(s.instanceDir(), 0700); err != nil {
				t.Fatal(err)
			}
			cfg, err := loadConfig(s.configPath)
			if err != nil {
				t.Fatal(err)
			}
			gate, err := cage.NewEgressGate(cfg)
			if err != nil {
				t.Fatal(err)
			}
			stop, err := cage.StartGateControl(s.configPath, s.instanceDir(), gate)
			if err != nil {
				t.Fatal(err)
			}
			s.publishGate(gate.Status())
			stop()
			if _, err := s.gateClient(); err != nil {
				t.Fatal("expected a valid record after the listener stopped", err)
			}
			if tc.pid >= 0 {
				if err := writePrivate(filepath.Join(s.instanceDir(), "cage-running.json"), map[string]int{"pid": tc.pid}); err != nil {
					t.Fatal(err)
				}
			}
			w := request(s, "POST", "/api/safety/close", s.origin, "{}", true)
			assertPauseDurable(t, s)
			if w.Code != tc.want {
				t.Fatalf("pause returned %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if w.Code == 200 && (s.safety.Gate != nil || !strings.Contains(w.Body.String(), `"paused":true`)) {
				t.Fatal("expected a confirmed pause without the stopped controller's status")
			}
		})
	}
}

func TestManualPauseWithoutGateFailsUnlessEnvironmentConfirmedStopped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, s *Server)
	}{
		{"running environment", func(t *testing.T, s *Server) {
			if err := writePrivate(filepath.Join(s.instanceDir(), "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
				t.Fatal(err)
			}
		}},
		{"unknown environment state", func(t *testing.T, s *Server) {
			// vmRunning collapses this invalid record to false; it is not stopped.
			if err := writePrivate(filepath.Join(s.instanceDir(), "cage-running.json"), map[string]int{"pid": 0}); err != nil {
				t.Fatal(err)
			}
			if s.vmRunning() {
				t.Fatal("fixture should look stopped to vmRunning")
			}
		}},
		{"corrupt gate record", func(t *testing.T, s *Server) {
			if err := writePrivate(gateRecordPath(s), map[string]string{}); err != nil {
				t.Fatal(err)
			}
		}},
		{"unavailable gate record", func(t *testing.T, s *Server) {
			if err := os.MkdirAll(gateRecordPath(s), 0700); err != nil {
				t.Fatal(err)
			}
		}},
		{"lifecycle job admitted", func(t *testing.T, s *Server) {
			s.setJobForTest(Job{Kind: "start", Running: true})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			if err := os.MkdirAll(s.instanceDir(), 0700); err != nil {
				t.Fatal(err)
			}
			tc.prepare(t, s)
			if w := request(s, "POST", "/api/safety/close", s.origin, "{}", true); w.Code == 200 {
				t.Fatalf("pause acknowledged without a confirmed stopped environment: %s", w.Body.String())
			}
			assertPauseDurable(t, s)
		})
	}
}

func TestManualPauseWithoutGateFailsWhileLifecycleLockHeld(t *testing.T) {
	s := testServer(t)
	s.op.Lock()
	w := request(s, "POST", "/api/safety/close", s.origin, "{}", true)
	s.op.Unlock()
	if w.Code == 200 {
		t.Fatalf("pause acknowledged during a lifecycle operation: %s", w.Body.String())
	}
	assertPauseDurable(t, s)
}

func TestManualPauseStoppedEnvironmentReportsPersistenceFailure(t *testing.T) {
	s := testServer(t)
	if err := os.Mkdir(filepath.Join(s.profile, "network-intent.json"), 0700); err != nil {
		t.Fatal(err)
	}
	w := request(s, "POST", "/api/safety/close", s.origin, "{}", true)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "无法保存") {
		t.Fatalf("persistence failure not reported: %d %s", w.Code, w.Body.String())
	}
	if !s.networkPaused {
		t.Fatal("persistence failure left networking unpaused")
	}
}

func TestNonPauseRevocationWithoutGateStillFails(t *testing.T) {
	s := testServer(t)
	if err := s.revokeNetworkNow("proxy changed", false); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("proxy revocation hid the missing gate record", err)
	}
	if err := s.pauseNetworkNow("stopping"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("internal pause hid the missing gate record", err)
	}
}
