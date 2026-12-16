package workbench

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestManualRecheckRestartsAStuckBrowserOnceBeforeChecking(t *testing.T) {
	grace, wait, poll := browserControlGrace, browserControlRestartWait, browserControlPoll
	browserControlGrace, browserControlRestartWait, browserControlPoll = 30*time.Millisecond, 200*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { browserControlGrace, browserControlRestartWait, browserControlPoll = grace, wait, poll })
	starting := browserControlError{errors.New("浏览器仍在启动。请等待启动完成后再操作。")}

	for _, tc := range []struct {
		name string
		// attach answers by the number of restarts so far and the attempt
		// since the last restart.
		attach   func(restarts, attempt int) error
		restarts int
		wantErr  string
	}{
		{name: "ready", attach: func(int, int) error { return nil }},
		{name: "starting within the grace", attach: func(_, attempt int) error {
			if attempt < 2 {
				return starting
			}
			return nil
		}},
		{name: "not a browser failure", attach: func(int, int) error { return errors.New("环境尚未启动") }},
		{name: "stuck until restarted", restarts: 1, attach: func(restarts, attempt int) error {
			// A restarted controller still reports it is starting at first:
			// the check must wait for it rather than start at once.
			if restarts == 0 || attempt < 3 {
				return starting
			}
			return nil
		}},
		{name: "still stuck after the restart", restarts: 1, wantErr: "重启后仍未就绪", attach: func(int, int) error { return starting }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restarts, attempt, readyAfterRestart := 0, 0, false
			attach := func() error {
				err := tc.attach(restarts, attempt)
				attempt++
				if err == nil && restarts > 0 {
					readyAfterRestart = true
				}
				return err
			}
			restart := func(context.Context) error {
				restarts++
				attempt = 0
				return nil
			}
			err := recoverBrowserControl(context.Background(), attach, restart, func(string) {})
			if restarts != tc.restarts {
				t.Fatalf("restarts = %d, want %d", restarts, tc.restarts)
			}
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "浏览器仍在启动")) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if tc.restarts > 0 && tc.wantErr == "" && !readyAfterRestart {
				t.Fatal("the check may start only after the restarted browser answered")
			}
		})
	}
}

func TestBrowserProbeErrorKeepsTheControllerReason(t *testing.T) {
	err := error(browserProbeError{errors.New("浏览器仍在启动。请等待启动完成后再操作。")})
	if !strings.Contains(err.Error(), "浏览器检测未返回完整结果：浏览器仍在启动") {
		t.Fatalf("got %v", err)
	}
}
