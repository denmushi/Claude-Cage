//go:build !windows

package cage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeDesktopSystemctl stands in for systemd. A start runs the session in a
// process group of its own and, like systemctl start, returns once the unit
// is ready (active) or has failed. The unit fails when its session ends
// before becoming ready, or when it is still starting after UNIT_TIMEOUT
// seconds, which stands for TimeoutStartSec; its processes are then killed.
// With EARLY_READY set the unit is ready at once, as account and plugin app
// units are when their session bus announces readiness.
const fakeDesktopSystemctl = `#!/bin/bash
state="$UNIT_DIR/state"
cmd=$1; shift
[ "$cmd" = --quiet ] && { cmd=$1; shift; }
[ "${1:-}" = --quiet ] && shift
kill_session() {
  if [ -f "$UNIT_DIR/session.pid" ]; then kill -KILL -- "-$(cat "$UNIT_DIR/session.pid")" 2>/dev/null || :; fi
}
case "$cmd" in
  is-active) [ "$(cat "$state")" = active ] ;;
  is-failed) [ "$(cat "$state")" = failed ] ;;
  reset-failed) set-unit-state inactive ;;
  start)
    echo start >> "$UNIT_DIR/calls"
    if [ "$(cat "$state")" = inactive ]; then
      set-unit-state activating
      # Job control gives the session a process group of its own.
      set -m
      bash -c 'bash "$SESSION"; case $(cat "$UNIT_DIR/state") in activating|active) set-unit-state failed ;; esac' >/dev/null 2>&1 </dev/null &
      echo $! > "$UNIT_DIR/session.pid"
      set +m
      if [ -n "${EARLY_READY:-}" ]; then set-unit-state active; fi
    fi
    end=$((SECONDS + UNIT_TIMEOUT))
    while [ "$(cat "$state")" = activating ]; do
      if [ "$SECONDS" -ge "$end" ]; then kill_session; set-unit-state failed; exit 1; fi
      sleep .1
    done
    [ "$(cat "$state")" = active ]
    ;;
  stop)
    echo stop >> "$UNIT_DIR/calls"
    kill_session
    rm -f "$RUNTIME/unlock"
    set-unit-state inactive
    ;;
esac
`

// fakeDesktopSession is the unit's session: it opens the unlock channel after
// CHANNEL_DELAY seconds, then starts an application that opens a window after
// WINDOW_DELAY seconds, or exits with status 1 after APP_EXIT seconds when that
// is set. Waiting for the window is the real desktop_follow.
const fakeDesktopSession = `set -euo pipefail
export XDG_RUNTIME_DIR="$RUNTIME"
sleep "$CHANNEL_DELAY"
mkfifo -m 0600 "$RUNTIME/unlock"
read -r key < "$RUNTIME/unlock" || :
rm -f "$RUNTIME/unlock"
printf %s "$key" > "$UNIT_DIR/key"
if [ -n "${APP_EXIT:-}" ]; then
  bash -c 'sleep "$APP_EXIT"; exit 1' &
else
  bash -c 'sleep "$WINDOW_DELAY"; touch "$UNIT_DIR/window"; exec sleep 600' &
fi
app=$!
. "$HELPER"
desktop_follow "$app" "$UNIT_DIR/notify"
`

type fakeDesktop struct {
	t       *testing.T
	dir     string
	runtime string
	script  string
	env     []string
}

// The start script runs only in the Debian guest. The tests need POSIX FIFOs,
// process groups and signals, so they run on the macOS and Linux hosts only.
func newFakeDesktop(t *testing.T, channelDelay, unitTimeout int, extra ...string) *fakeDesktop {
	t.Helper()
	for _, tool := range []string{"bash", "mkfifo", "timeout"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " unavailable")
		}
	}
	dir := t.TempDir()
	f := &fakeDesktop{t: t, dir: dir, runtime: filepath.Join(dir, "run")}
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{bin, f.runtime} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "state"), []byte("inactive\n"), 0600); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(bin, "set-unit-state"): `#!/bin/sh
set -eu
printf '%s\n' "$1" > "$UNIT_DIR/state.$$"
mv -f "$UNIT_DIR/state.$$" "$UNIT_DIR/state"
`,
		filepath.Join(bin, "systemctl"):        fakeDesktopSystemctl,
		filepath.Join(bin, "sudo"):             "#!/bin/sh\nexec \"$@\"\n",
		filepath.Join(bin, "xprop"):            "#!/bin/sh\n[ -f \"$UNIT_DIR/window\" ] && echo '_NET_CLIENT_LIST(WINDOW): window id # 0x400001' || echo '_NET_CLIENT_LIST:  no such atom on any window.'\n",
		filepath.Join(bin, "systemd-notify"):   "#!/bin/sh\n[ \"$1\" = --ready ] && [ \"$NOTIFY_SOCKET\" = \"$UNIT_DIR/notify\" ] && set-unit-state active\n",
		filepath.Join(dir, "session.sh"):       fakeDesktopSession,
		filepath.Join(dir, "desktop-start.sh"): desktopStart,
	}
	for name, content := range files {
		if err := os.WriteFile(name, []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
	f.script = strings.ReplaceAll(claudeDesktopStart, "/run/desktop-session", f.runtime)
	f.script = strings.ReplaceAll(f.script, "/usr/local/lib/desktop-start.sh", filepath.Join(dir, "desktop-start.sh"))
	f.env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "UNIT_DIR="+dir, "RUNTIME="+f.runtime,
		"SESSION="+filepath.Join(dir, "session.sh"), "HELPER="+filepath.Join(dir, "desktop-start.sh"),
		"CHANNEL_DELAY="+strconv.Itoa(channelDelay), "UNIT_TIMEOUT="+strconv.Itoa(unitTimeout), "WINDOW_DELAY=0")
	f.env = append(f.env, extra...)
	t.Cleanup(func() {
		if pid, ok := f.sessionPID(); ok {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
	return f
}

func (f *fakeDesktop) command(key string) *exec.Cmd {
	cmd := exec.Command("bash", "-c", f.script, "cage-claude-start")
	cmd.Env = f.env
	cmd.Stdin = strings.NewReader(key)
	return cmd
}

func (f *fakeDesktop) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.dir, name))
	return strings.TrimSpace(string(b))
}

func (f *fakeDesktop) sessionPID() (int, bool) {
	pid, err := strconv.Atoi(f.read("session.pid"))
	return pid, err == nil && pid > 0
}

// sessionAlive reports whether any process of the session is left: the
// session, the application or anything they started.
func (f *fakeDesktop) sessionAlive() bool {
	pid, ok := f.sessionPID()
	return ok && syscall.Kill(-pid, 0) == nil
}

func (f *fakeDesktop) waitSessionGone() {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for f.sessionAlive() {
		if time.Now().After(deadline) {
			f.t.Fatal("session processes still running")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Issue #1216: on a slow guest the session opens the unlock channel after
// more than 15 s, while the unit may still be starting. Opening Desktop must
// wait for it and succeed instead of reporting a channel timeout.
func TestClaudeDesktopStartWaitsForSlowUnlockChannel(t *testing.T) {
	t.Parallel()
	f := newFakeDesktop(t, 17, int(ClaudeDesktopStartTimeout.Seconds()))
	out, err := f.command("test-only-key").CombinedOutput()
	if err != nil {
		t.Fatalf("opening a slowly starting Desktop failed: %v %s", err, out)
	}
	if got := f.read("state"); got != "active" {
		t.Fatalf("unit state %q, want active", got)
	}
	if got := f.read("key"); got != "test-only-key" {
		t.Fatalf("session received key %q", got)
	}
	if strings.Contains(f.read("calls"), "stop") {
		t.Fatal("a successful start stopped the unit")
	}
}

// Issue #1177: on a 2 vCPU WHPX guest Claude Desktop's window appeared after
// the session had stopped looking for it (about 20 s), so the unit was never
// reported ready and systemd killed a Desktop that was still starting. A
// window that appears late, but within the unit's own limit, is a successful
// open.
func TestClaudeDesktopStartWaitsForLateWindow(t *testing.T) {
	t.Parallel()
	f := newFakeDesktop(t, 1, int(ClaudeDesktopStartTimeout.Seconds()), "WINDOW_DELAY=25")
	out, err := f.command("test-only-key").CombinedOutput()
	if err != nil {
		t.Fatalf("Desktop whose window appears after 25 s failed to open: %v %s", err, out)
	}
	if got := f.read("state"); got != "active" {
		t.Fatalf("unit state %q, want active", got)
	}
	if !f.sessionAlive() || strings.Contains(f.read("calls"), "stop") {
		t.Fatal("the opened Desktop is not running")
	}
}

// Account Desktops and plugin desktop applications are ready as soon as their
// session bus starts. Their opener used to give up on the unlock channel after
// 16 s; it now waits for as long as the unit runs.
func TestDesktopStartWaitsForChannelOfEarlyReadyUnit(t *testing.T) {
	t.Parallel()
	f := newFakeDesktop(t, 17, int(ClaudeDesktopStartTimeout.Seconds()), "EARLY_READY=1")
	out, err := f.command("test-only-key").CombinedOutput()
	if err != nil {
		t.Fatalf("opening an early-ready unit with a slow channel failed: %v %s", err, out)
	}
	// The unit was ready before the key, so the session may record it later.
	deadline := time.Now().Add(5 * time.Second)
	for f.read("key") != "test-only-key" {
		if time.Now().After(deadline) {
			t.Fatalf("session received key %q", f.read("key"))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if strings.Contains(f.read("calls"), "stop") {
		t.Fatal("a successful start stopped the unit")
	}
}

// An application that exits before showing a window fails the open at once
// with the error the user sees, and nothing of the session keeps running.
func TestClaudeDesktopStartReportsAppExitBeforeWindow(t *testing.T) {
	t.Parallel()
	f := newFakeDesktop(t, 0, int(ClaudeDesktopStartTimeout.Seconds()), "APP_EXIT=2")
	started := time.Now()
	out, err := f.command("test-only-key").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Claude Desktop 未能启动") {
		t.Fatalf("exited Desktop not reported: %v %s", err, out)
	}
	if elapsed := time.Since(started); elapsed > 15*time.Second {
		t.Fatalf("exit reported after %s instead of when it happened", elapsed)
	}
	if got := f.read("state"); got == "active" || got == "activating" {
		t.Fatalf("unit left %q", got)
	}
	f.waitSessionGone()
}

// A window that never appears ends at the unit's limit with an error and no
// processes left, not with a script of its own giving up earlier or later.
func TestClaudeDesktopStartReportsWindowTimeout(t *testing.T) {
	t.Parallel()
	f := newFakeDesktop(t, 0, 3, "WINDOW_DELAY=600")
	out, err := f.command("test-only-key").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Claude Desktop 未能启动") {
		t.Fatalf("window timeout not reported: %v %s", err, out)
	}
	f.waitSessionGone()
}

// An interrupted open must not leave a session waiting for a key that will
// never come: the requested start is stopped and the next open starts clean.
func TestClaudeDesktopStartInterruptedLeavesNoWaitingSession(t *testing.T) {
	t.Parallel()
	f := newFakeDesktop(t, 600, 600)
	cmd := f.command("test-only-key")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !f.sessionAlive() {
		if time.Now().After(deadline) {
			t.Fatal("session never started")
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	if err := cmd.Wait(); err == nil {
		t.Fatal("interrupted open reported success")
	}
	if got := f.read("state"); got != "inactive" {
		t.Fatalf("unit left %q after the open was interrupted", got)
	}
	f.waitSessionGone()
}

// When the unit gives up before the session opens the channel, the error
// names the failed session and nothing keeps running.
func TestClaudeDesktopStartReportsFailedSession(t *testing.T) {
	t.Parallel()
	f := newFakeDesktop(t, 600, 1)
	out, err := f.command("test-only-key").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "图形会话未能启动") {
		t.Fatalf("failed session not reported: %v %s", err, out)
	}
	f.waitSessionGone()
}

// A Desktop that is already running without Cage's keyring is the user's
// own; refusing to reuse it must not stop it.
func TestClaudeDesktopStartKeepsUnmanagedRunningDesktop(t *testing.T) {
	t.Parallel()
	f := newFakeDesktop(t, 0, 45)
	if err := os.WriteFile(filepath.Join(f.dir, "state"), []byte("active\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := f.command("test-only-key").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "请先保存并关闭现有 Claude Desktop") {
		t.Fatalf("unmanaged Desktop not reported: %v %s", err, out)
	}
	if got := f.read("state"); got != "active" || strings.Contains(f.read("calls"), "stop") {
		t.Fatalf("unmanaged Desktop was stopped: state %q", got)
	}
}

// The host's call to cage-claude-start outlasts everything it waits for in
// the guest, and the unit carries the one start limit.
func TestClaudeDesktopStartLimitsNest(t *testing.T) {
	if ClaudeDesktopOpenTimeout <= ClaudeDesktopStartTimeout+claudeDesktopStopTimeout {
		t.Fatalf("host limit %s does not cover start %s and stop %s", ClaudeDesktopOpenTimeout, ClaudeDesktopStartTimeout, claudeDesktopStopTimeout)
	}
	if !strings.Contains(DesktopFileSupportScript(), "/usr/local/lib/desktop-start.sh >/dev/null <<'DESKTOP_START'\n"+desktopStart) {
		t.Fatal("the support script every desktop opener runs does not install the start helper")
	}
	unit := ClaudeDesktopProvisionScript()
	if !strings.Contains(unit, "TimeoutStartSec="+unitSeconds(ClaudeDesktopStartTimeout)+"\n") {
		t.Fatal("unit does not use ClaudeDesktopStartTimeout")
	}
}
