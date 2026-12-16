package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

func guestProbeExitError(t *testing.T, code int) error {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestGuestProbeExitHelper$")
	cmd.Env = append(os.Environ(), "CAGE_TEST_GUEST_PROBE_EXIT="+strconv.Itoa(code))
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != code {
		t.Fatalf("helper exit = %v, want %d", err, code)
	}
	return err
}

func TestGuestProbeExitHelper(t *testing.T) {
	if code, err := strconv.Atoi(os.Getenv("CAGE_TEST_GUEST_PROBE_EXIT")); err == nil {
		os.Exit(code)
	}
}

func TestGuestProbeErrorsNameTheFailedLink(t *testing.T) {
	background := context.Background()
	transport := classifyGuestProbeError(background, guestProbeExitError(t, 255))
	if transport.kind != "transport" || !strings.Contains(transport.Error(), "SSH 连接中断") || !guestProbeTransportLost(fmt.Errorf("wrapped: %w", transport)) {
		t.Fatalf("exit status 255 was not attributed to the SSH connection: %v", transport)
	}
	if probe := classifyGuestProbeError(background, guestProbeExitError(t, 3)); probe.kind != "exit" || !strings.Contains(probe.Error(), "退出码 3") || guestProbeTransportLost(probe) {
		t.Fatalf("a probe exit was not reported as such: %v", probe)
	}
	expired, cancel := context.WithTimeout(background, -time.Second)
	defer cancel()
	if probe := classifyGuestProbeError(expired, guestProbeExitError(t, 255)); probe.kind != "timeout" || guestProbeTransportLost(probe) {
		t.Fatalf("a killed probe past its deadline is a timeout, not a lost connection: %v", probe)
	}
	stopped, stop := context.WithCancel(background)
	stop()
	if probe := classifyGuestProbeError(stopped, errors.New("signal: killed")); probe.kind != "cancelled" {
		t.Fatalf("a cancelled probe was misreported: %v", probe)
	}
	if probe := classifyGuestProbeError(background, errors.New("guest control response exceeded its limit")); probe.kind != "other" || !strings.Contains(probe.Error(), "exceeded its limit") {
		t.Fatalf("an unknown failure lost its cause: %v", probe)
	}
}

// The monitor's guest settings read only reads. A dropped SSH connection
// gets one fresh connection; nothing else is retried, and a second loss
// still closes the gate.
func TestMonitorGuestSettingsRetriesOnlyALostSSHConnection(t *testing.T) {
	cfg := cage.DefaultConfig()
	cfg.Timezone = "Asia/Shanghai"
	matching := guestObservation{TZ: cfg.Timezone, SystemTimezone: cfg.Timezone, Lang: cfg.Locale, LCAll: cfg.Locale, LocaleValid: true,
		LocaleExpected: cfg.Locale, LocaleGenerated: boolp(true), LocaleLoadable: boolp(true),
		LocaltimeTarget: "/usr/share/zoneinfo/" + cfg.Timezone, UTCOffsetExpected: intp(28800), UTCOffsetActual: intp(28800), UTCOffsetSystem: intp(28800)}
	good, _ := json.Marshal(matching)
	matching.TZ = "Etc/UTC"
	stale, _ := json.Marshal(matching)
	lost, failed := guestProbeExitError(t, 255), guestProbeExitError(t, 1)
	for _, tc := range []struct {
		name        string
		failures    []error
		output      []byte
		calls       int
		issue       string
		recoverable bool
		retried     bool
	}{
		{name: "answered", output: good, calls: 1},
		{name: "recovered", failures: []error{lost}, output: good, calls: 2, retried: true},
		{name: "lost twice", failures: []error{lost, lost}, output: good, calls: 2, issue: "SSH 连接中断", recoverable: true, retried: true},
		{name: "probe exit", failures: []error{failed}, output: good, calls: 1, issue: "退出码 1", recoverable: true},
		{name: "unknown failure", failures: []error{errors.New("guest control response exceeded its limit")}, output: good, calls: 1, issue: "系统时区或语言的运行状态无法确认，请重新检测", recoverable: true},
		{name: "stale settings", output: stale, calls: 1, issue: "系统时区或语言的运行状态无法确认"},
		{name: "stale after loss", failures: []error{lost}, output: stale, calls: 2, issue: "系统时区或语言的运行状态无法确认", retried: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			calls := 0
			s.safetyProbeControl = func(context.Context, string) ([]byte, error) {
				calls++
				if calls <= len(tc.failures) {
					return nil, tc.failures[calls-1]
				}
				return tc.output, nil
			}
			timing := s.startMonitorTiming()
			issue, recoverable := s.monitorGuestSettings(context.Background(), cfg, timing)
			if calls != tc.calls {
				t.Fatalf("probe ran %d times, want %d", calls, tc.calls)
			}
			if tc.issue == "" && issue != "" || !strings.Contains(issue, tc.issue) || recoverable != tc.recoverable {
				t.Fatalf("issue = %q recoverable = %t, want %q %t", issue, recoverable, tc.issue, tc.recoverable)
			}
			if len(issue) > 200 {
				t.Fatalf("the gate keeps 200 bytes of a close reason; issue is %d", len(issue))
			}
			retried := slices.ContainsFunc(timing.stages, func(stage string) bool { return strings.HasPrefix(stage, "guest_settings_transport_lost_ms=") })
			if retried != tc.retried {
				t.Fatalf("timing stages %v, retried = %t", timing.stages, tc.retried)
			}
			data, _ := os.ReadFile(filepath.Join(s.profile, "logs", "events.jsonl"))
			want := 0
			for _, failure := range tc.failures {
				if failure == lost {
					want++
				}
			}
			if got := strings.Count(string(data), "stage=environment failure=transport exit=255 elapsed_ms="); got != want {
				t.Fatalf("recorded %d lost connections, want %d: %s", got, want, data)
			}
		})
	}
}
