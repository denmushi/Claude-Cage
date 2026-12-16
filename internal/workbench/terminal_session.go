package workbench

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

var errTerminalInputFull = errors.New("terminal input queue is full")

type terminalPTY interface {
	io.ReadWriteCloser
	Resize(cols, rows uint16) error
	Wait() error
	Kill() error
}

// normalExit is set only when the process ended by itself with status 0; a
// stop, host disconnect, lock or input failure closes the PTY first.
// hostStarted records launch provenance. hostInput is cleared when the host
// terminal detaches, so it cannot identify the launcher afterwards.
type terminalSession struct {
	programStatus         terminalProgramStatus
	backgroundLogin       bool
	mu                    sync.Mutex
	id, title             string
	creationOrder         int
	sharedID              string
	connectionID          string
	conversationEnded     bool
	paused                bool
	workspace             string
	kind, claudeAccountID string
	loginGuestID          string
	browserInstanceID     string
	physicalProfile       string
	loginRequested        time.Time
	loginPrefix           int
	loginLinkMu           sync.Mutex
	loginLinkCleanup      sync.Once
	claudeAccountSource   string
	worktree              string // Claude Code worktree name of the session it serves.
	cmd                   *exec.Cmd
	file                  terminalPTY
	history               []byte
	outputEnd             uint64
	viewEpoch             context.Context
	viewGeneration        string
	viewStream            uint64
	replay                *terminalReplay
	loginNotice           string
	loginPending          bool // a Code login may still launch its replacement
	dismissed             bool
	exitOK                bool
	exitCode              int
	normalExit            bool
	hostInput             bool
	hostStarted           bool
	closed                bool
	clients               map[chan []byte]bool
	done                  chan struct{}
	inputs                chan string
	stopping              chan struct{}
	closeOnce             sync.Once
	cliStartupDone        chan struct{}
}

func (t *terminalSession) accountID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.claudeAccountID
}

func (t *terminalSession) ended() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.endedLocked()
}

// The PTY can be closing while its process and final output are still pending.
func (t *terminalSession) endedLocked() bool {
	if !t.closed || t.done == nil {
		return t.closed
	}
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// A managed Claude terminal may have returned to its shell after /exit.
func (t *terminalSession) activityLocked() (ended, claudeRunning bool) {
	ended = t.endedLocked()
	return ended, !ended && t.kind == "claude" && !t.conversationEnded
}

func (t *terminalSession) replaceable() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closed && !t.dismissed && t.loginPending
}

func (t *terminalSession) ownsConversation() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.closed && !t.conversationEnded
}

func newTerminalSession(file terminalPTY) *terminalSession {
	return &terminalSession{file: file, clients: map[chan []byte]bool{}, done: make(chan struct{}), inputs: make(chan string, 8), stopping: make(chan struct{})}
}

func (t *terminalSession) summary() map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	closed, claudeRunning := t.activityLocked()
	return map[string]any{"id": t.id, "title": t.title, "closed": closed, "workspace": t.workspace, "kind": t.kind,
		"claude_account_id": t.claudeAccountID, "claude_account_source": t.claudeAccountSource, "cli_session_id": t.sharedID, "paused": t.paused,
		"background_login": t.backgroundLogin, "login_notice": t.loginNotice, "cli_starting": t.cliStartupPendingLocked(), "host_input": t.hostInput,
		"worktree": t.worktree, "browser_instance_id": t.browserInstanceID,
		// generation distinguishes a login tab from the terminal that later
		// replaces it under the same ID; bulk actions name both values.
		"host_started": t.hostStarted, "generation": t.creationOrder,
		"claude_running": claudeRunning, "login_pending": t.loginPending}
}

func (t *terminalSession) cliStartupPendingLocked() bool {
	if t.cliStartupDone == nil || t.closed {
		return false
	}
	select {
	case <-t.cliStartupDone:
		return false
	default:
		return true
	}
}

func (t *terminalSession) finishCLIStartup() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cliStartupPendingLocked() {
		close(t.cliStartupDone)
	}
}

// Mark the stop before releasing the manager lock. An authorization worker
// must not replace a stopped login, and repeat requests must not queue more
// goroutines while the console is draining. run joins the close before Wait.
func (t *terminalSession) requestStop() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	t.loginPending = false
	t.closed = true
	go t.closePTY()
	return true
}

// stopPTY waits for teardown and reports whether a stop was already in progress.
func (t *terminalSession) stopPTY() bool {
	t.mu.Lock()
	stopped := t.closed
	t.closed = true
	t.mu.Unlock()
	t.closePTY()
	return stopped
}

func (t *terminalSession) closePTY() {
	t.closeOnce.Do(func() {
		if t.stopping != nil {
			close(t.stopping)
		}
		if t.file != nil {
			// Close may wait inside ConPTY. Never hold the session mutex while
			// the reader needs it to drain the final output and finish.
			_ = t.file.Kill()
			_ = t.file.Close()
		}
	})
}

func (t *terminalSession) close() {
	t.mu.Lock()
	t.dismissed = true
	t.forgetReplayLocked()
	t.mu.Unlock()
	t.stopPTY()
	if t.done != nil {
		<-t.done
	}
}

// Input belongs to the session once admitted. A viewer never waits inside a
// PTY write, so disconnecting or locking the account can drain its handler
// while a guest process is not reading input. A full queue rejects the viewer
// immediately, so the handler never waits to read a WebSocket close either.
// Keep only the length of a matching command prefix, never the input line.
// This also identifies the origin on platforms whose native login browser
// cannot invoke the guest's BROWSER launcher.
func (t *terminalSession) noteLoginInputLocked(data string) {
	const command = "/login"
	if t.kind != "claude" {
		return
	}
	for _, c := range []byte(data) {
		switch c {
		case '\r', '\n':
			if t.loginPrefix == len(command) {
				t.loginRequested = time.Now()
			}
			t.loginPrefix = 0
		case 3, 21:
			t.loginPrefix = 0
		case 8, 127:
			if t.loginPrefix > 0 && t.loginPrefix <= len(command) {
				t.loginPrefix--
			}
		default:
			if t.loginPrefix < len(command) && c == command[t.loginPrefix] {
				t.loginPrefix++
			} else {
				t.loginPrefix = len(command) + 1
			}
		}
	}
}

func (t *terminalSession) enqueueInput(ctx context.Context, input string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return os.ErrClosed
	}
	// A stale viewer can still send keystrokes after a stop. Keep its stream
	// open, but never queue that line for the job or its eventual shell.
	if t.paused {
		return nil
	}
	select {
	case t.inputs <- input:
		t.noteLoginInputLocked(input)
		return nil
	default:
		return errTerminalInputFull
	}
}

// terminalInputWait bounds how long a burst of client input, such as a
// terminal answering many queries at once, may wait for the PTY writer.
const terminalInputWait = 2 * time.Second

// enqueueInputWait retries a full queue until the writer drains it, keeping
// input order; it fails only when the PTY stays blocked or the request ends.
func (t *terminalSession) enqueueInputWait(ctx context.Context, input string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := t.enqueueInput(ctx, input)
		if !errors.Is(err, errTerminalInputFull) || !time.Now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (t *terminalSession) writeInput() {
	for {
		select {
		case <-t.stopping:
			return
		case input := <-t.inputs:
			if _, err := io.WriteString(t.file, input); err != nil {
				t.stopPTY()
				return
			}
		}
	}
}

type terminalSubscription struct {
	History     []byte
	Output      <-chan []byte
	CLIStartup  <-chan struct{}
	CLIStarting bool
	session     *terminalSession
	channel     chan []byte
}

// subscribe captures history and registers live output under the same lock.
// Every byte belongs to exactly one side of this history/live boundary.
func (t *terminalSession) subscribe() *terminalSubscription {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.subscribeLocked(t.history)
}

const terminalLoginHistory = "邮箱验证码请填回原登录网页。只有 Claude Code 授权码才填入终端。\r\n"

func (t *terminalSession) subscribeLocked(tail []byte) *terminalSubscription {
	channel := make(chan []byte, 64)
	if t.closed {
		close(channel)
	} else {
		t.clients[channel] = true
	}
	var history []byte
	if t.kind == "claude-login" {
		history = []byte(terminalLoginHistory)
	} else {
		history = bytes.Clone(tail)
	}
	return &terminalSubscription{History: history, Output: channel, CLIStartup: t.cliStartupDone,
		CLIStarting: t.cliStartupPendingLocked(), session: t, channel: channel}
}

// Close detaches the viewer; the PTY and its process continue running.
func (s *terminalSubscription) Close() {
	s.session.mu.Lock()
	defer s.session.mu.Unlock()
	if s.session.clients[s.channel] {
		delete(s.session.clients, s.channel)
		close(s.channel)
	}
}

func (t *terminalSession) run() {
	writerDone := make(chan struct{})
	go func() { defer close(writerDone); t.writeInput() }()
	failure := t.read()
	// An SSH process can remain alive after its output closes. Reap it here,
	// distinguishing a natural exit from a stop already requested elsewhere.
	stopped := t.stopPTY()
	waitErr := t.file.Wait()
	<-writerDone
	// Admission is sealed under mu before stopping the writer. Release queued
	// input even when the closed terminal remains visible with its history.
	for len(t.inputs) > 0 {
		<-t.inputs
	}
	t.mu.Lock()
	t.exitOK = waitErr == nil
	t.normalExit = t.exitOK && !stopped
	if t.kind == "claude-login" && !t.exitOK && !t.dismissed {
		t.loginNotice = failure.notice()
		diagnostics.Log("warn", "accounts", "Claude login failed: stage="+string(failure))
	}
	t.exitCode = hostCLIExitCode(waitErr)
	for channel := range t.clients {
		close(channel)
		delete(t.clients, channel)
	}
	t.mu.Unlock()
	close(t.done)
}

type loginFailure string

func (stage loginFailure) notice() string {
	switch stage {
	case "callback":
		return "授权回调未通过，请从原窗口重新授权。"
	case "exchange":
		return "Claude Code 换取凭据失败，请重新授权。"
	case "network":
		return "无法连接 Claude 授权服务，请检查账号网络。"
	case "denied":
		return "Claude 拒绝了本次授权。"
	default:
		return "本次登录未完成。"
	}
}

// Match only the CLI's error prefix, never bare words in URLs or pasted codes.
// An index into public text is enough across PTY reads. Keep no login output.
const loginErrorPrefix = "Couldn't log in: "

var loginErrors = [...]struct {
	text  string
	stage loginFailure
}{
	{loginErrorPrefix + "No authorization code received", "callback"},
	{loginErrorPrefix + "Invalid state parameter", "callback"},
	{loginErrorPrefix + "listen EADDRINUSE", "callback"},
	{loginErrorPrefix + "Token exchange failed", "exchange"},
	{loginErrorPrefix + "Failed to exchange", "exchange"},
	{loginErrorPrefix + "invalid_grant", "exchange"},
	{loginErrorPrefix + "access_denied", "denied"},
	{loginErrorPrefix + "sign_in_not_permitted", "denied"},
	{loginErrorPrefix + "getaddrinfo ENOTFOUND", "network"},
	{loginErrorPrefix + "getaddrinfo EAI_AGAIN", "network"},
}

type loginErrorMatcher [len(loginErrors)]int

func (m *loginErrorMatcher) observe(chunk []byte) loginFailure {
	for _, b := range chunk {
		for i, rule := range loginErrors {
			pattern := rule.text
			if b != pattern[m[i]] {
				m[i] = 0
			}
			if b == pattern[m[i]] {
				m[i]++
				if m[i] == len(pattern) {
					return rule.stage
				}
			}
		}
	}
	return "unknown"
}

func (t *terminalSession) read() loginFailure {
	failure := loginFailure("unknown")
	var matcher loginErrorMatcher
	buffer := make([]byte, 16<<10)
	for {
		n, err := t.file.Read(buffer)
		if n > 0 {
			t.mu.Lock()
			if t.programStatus.id != "" {
				t.programStatus.observe(buffer[:n], time.Now())
			}
			if t.kind != "claude-login" {
				t.recordOutputLocked(buffer[:n])
			} else if failure == "unknown" {
				failure = matcher.observe(buffer[:n])
			}
			var chunk []byte
			if len(t.clients) != 0 {
				chunk = bytes.Clone(buffer[:n])
			}
			for channel := range t.clients {
				select {
				case channel <- chunk:
				default:
					close(channel)
					delete(t.clients, channel)
				}
			}
			t.mu.Unlock()
		}
		if err != nil {
			return failure
		}
	}
}
