package workbench

import (
	"context"
	"errors"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

// browserControlError marks an attach that reached the environment while the
// browser controller did not answer its health check, or answered that it is
// still starting.
type browserControlError struct{ error }

func (e browserControlError) Unwrap() error { return e.error }

var (
	// A controller that is merely starting gets this long before a manual
	// recheck restarts it.
	browserControlGrace = 10 * time.Second
	// A restarted controller restores tabs and extensions before it answers;
	// slow hosts need about a minute.
	browserControlRestartWait = 90 * time.Second
	browserControlPoll        = 2 * time.Second
)

// runManualSafetyCheck is the check the user asked for. A browser controller
// that crashed half way or is stuck starting fails every check the same way,
// and a check alone never rebuilds it. Restart it once, wait until it answers,
// and only then check: a check started while it is still starting fails
// again. Automatic rechecks and the monitor never restart the browser.
func (s *Server) runManualSafetyCheck() error {
	s.mu.Lock()
	interruption := s.safety.interruption
	s.mu.Unlock()
	err := s.recoverBrowserControl()
	if err == nil {
		err = s.runSafetyCheck()
	}
	if interruption != nil && err != nil && !errors.Is(err, context.Canceled) {
		s.mu.Lock()
		if s.safety.interruption == interruption && !s.networkPaused && !s.closing {
			message := usererror.Display("检查联网条件", err, "请重新检测。").Error()
			s.recordInterruptionCheckLocked(interruption, diagnostics.Redact(message), time.Time{})
		}
		s.mu.Unlock()
	}
	return err
}

func (s *Server) recoverBrowserControl() error {
	return recoverBrowserControl(s.operationContext(), s.attach, s.restartGuestBrowser, s.setMessage)
}

func (s *Server) restartGuestBrowser(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := s.guest(ctx, "sudo -n systemctl restart browser-session.service")
	return err
}

// recoverBrowserControl returns nil when the check may start, also when attach
// failed for a reason other than the browser: the check reports that itself.
func recoverBrowserControl(ctx context.Context, attach func() error, restart func(context.Context) error, notify func(string)) error {
	err := waitBrowserControl(ctx, attach, browserControlGrace)
	if usererror.Code(err) == "environment.control.attach" {
		return err // attach already tried a fresh connection before recording this failure.
	}
	if !errors.As(err, new(browserControlError)) {
		return nil
	}
	diagnostics.Log("warn", "browser", "manual recheck: browser controller unavailable, restarting it once")
	notify("浏览器控制通道未就绪，正在重启隔离浏览器，就绪后开始检测…")
	if err := restart(ctx); err != nil {
		return usererror.Wrap("重启隔离浏览器", err, "请停止并重新启动环境后再检测；外网保持关闭。")
	}
	if err := waitBrowserControl(ctx, attach, browserControlRestartWait); err != nil {
		if errors.As(err, new(browserControlError)) {
			return errors.New("隔离浏览器重启后仍未就绪：" + diagnostics.Redact(err.Error()) + " 请停止并重新启动环境后再检测；外网保持关闭。")
		}
		return err
	}
	return nil
}

// waitBrowserControl polls attach until the browser controller answers, attach
// fails for another reason, or the wait ends.
func waitBrowserControl(ctx context.Context, attach func() error, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := attach()
		if err == nil || !errors.As(err, new(browserControlError)) || !time.Now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(browserControlPoll):
		}
	}
}
