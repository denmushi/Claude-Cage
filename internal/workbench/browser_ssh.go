package workbench

import (
	"context"
	"errors"
	"io"
	"net"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

// Tests replace the browser SSH command with a stand-in process.
var browserSSHCommand = func(g *guestLink, ctx context.Context, args ...string) *exec.Cmd {
	return g.sshReporting(ctx, sshExecutable(), args...)
}

// Drain stderr, but retain only a bounded prefix for classification.
const browserSSHStderrLimit = 4 << 10

// Browser control goes through this instance's authenticated SSH connection.
// It never relies on a host port that another application or VM can occupy.
func (s *Server) dialGuestBrowser(ctx context.Context, lifetime context.Context) (net.Conn, error) {
	// One browser handshake at a time. The next dial starts when this one
	// authenticates or the process ends. Other management SSH is not held.
	release, err := s.link().preauth.begin(ctx, lifetime)
	if err != nil {
		return nil, err
	}
	handed := false
	defer func() {
		if !handed {
			release()
		}
	}()
	processContext, cancel := context.WithCancel(lifetime)
	cmd := browserSSHCommand(s.link(), processContext, "-T", "-W", "127.0.0.1:18500", s.sshTarget())
	cmd.WaitDelay = 2 * time.Second
	stderr := &browserSSHStderr{onAuth: release}
	cmd.Stderr = stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		cancel()
		return nil, err
	}
	local, remote := net.Pipe()
	conn := &browserSSHConnection{Conn: local, cancel: cancel, closers: []io.Closer{input, output}, release: release}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := cmd.Start(); err != nil {
		conn.Close()
		remote.Close()
		return nil, err
	}
	handed = true
	written := make(chan struct{})
	go func() {
		defer close(written)
		_, _ = io.Copy(input, remote)
		_ = input.Close()
	}()
	go func() {
		_, _ = io.Copy(remote, output)
		// OpenSSH closes its output as it exits. Let it finish exiting, for
		// at most a second, so that its exit status and report are its own.
		// A closed connection has already stopped it.
		linger := time.AfterFunc(time.Second, cancel)
		waitErr := cmd.Wait()
		linger.Stop()
		cancel()
		// The reason is in place before the reader sees the end.
		failure := classifyBrowserSSH(stderr.String(), waitErr)
		conn.fail(failure)
		release()
		_ = remote.Close()
		<-written
	}()
	if err := ctx.Err(); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

type browserSSHConnection struct {
	net.Conn
	cancel  context.CancelFunc
	closers []io.Closer
	once    sync.Once
	release func()

	mu      sync.Mutex
	closed  bool  // closed by its user: whatever SSH reports later is expected
	failure error // why SSH ended the connection, when it failed
}

func (c *browserSSHConnection) Close() error {
	c.once.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		c.cancel()
		for _, closer := range c.closers {
			_ = closer.Close()
		}
	})
	return c.Conn.Close()
}

func (c *browserSSHConnection) fail(failure *browserSSHFailure) {
	if failure == nil {
		return
	}
	c.mu.Lock()
	closed := c.closed
	if !closed {
		c.failure = failure
	}
	c.mu.Unlock()
	if !closed {
		diagnostics.Log("warn", "browser", "ssh transport failed stage="+sshRefusalStage(failure)+" code="+failure.code)
	}
}

// explain replaces the bare end of the pipe with why SSH ended it.
func (c *browserSSHConnection) explain(err error) error {
	if err == nil {
		return nil
	}
	c.mu.Lock()
	failure := c.failure
	c.mu.Unlock()
	if failure != nil {
		return failure
	}
	return err
}

func (c *browserSSHConnection) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && c.release != nil {
		c.release()
	}
	return n, c.explain(err)
}

func (c *browserSSHConnection) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	return n, c.explain(err)
}

// browserSSHStderr keeps the beginning of what OpenSSH reports. It is only
// matched against known phrases and never shown or recorded: it can name
// hosts, users, ports and key files.
type browserSSHStderr struct {
	mu     sync.Mutex
	data   []byte
	authed bool
	onAuth func()
}

func (w *browserSSHStderr) Write(p []byte) (int, error) {
	w.mu.Lock()
	if room := browserSSHStderrLimit - len(w.data); room > 0 {
		w.data = append(w.data, p[:min(room, len(p))]...)
	}
	notify := !w.authed && sshAuthenticated(string(w.data))
	if notify {
		w.authed = true
	}
	fn := w.onAuth
	w.mu.Unlock()
	if notify && fn != nil {
		fn()
	}
	return len(p), nil
}

func (w *browserSSHStderr) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.data)
}

// browserSSHFailure is a recognized way the SSH connection to the browser
// failed, in fixed words of its own.
type browserSSHFailure struct {
	code   string
	reason string
	next   string
}

func (f *browserSSHFailure) Error() string { return "SSH 连接失败：" + f.reason }

const browserSSHRetry = "请确认环境已启动并运行正常后重新连接浏览器；持续失败时在设置中导出诊断包。"

// classifyBrowserSSH names the failure from OpenSSH's report and exit status.
// It returns nil for an ordinary end: a closed channel or a stopped process.
func classifyBrowserSSH(stderr string, waitErr error) *browserSSHFailure {
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) || exit.ExitCode() <= 0 {
		return nil
	}
	text := strings.ToLower(stderr)
	has := func(phrases ...string) bool {
		for _, phrase := range phrases {
			if strings.Contains(text, phrase) {
				return true
			}
		}
		return false
	}
	failure := func(code, reason, next string) *browserSSHFailure {
		return &browserSSHFailure{code: "browser.ssh." + code, reason: reason, next: next}
	}
	switch {
	// Forwarding is checked first: its report also says "Connection refused".
	case has("open failed", "stdio forwarding failed", "administratively prohibited"):
		return failure("forward", "环境已连接，但浏览器组件没有接受转发，可能仍在启动或已停止", "请等待环境启动完成后重新连接浏览器；持续失败时重启环境。")
	case has("host key verification failed", "remote host identification has changed"):
		return failure("host_key", "环境的 SSH 主机密钥校验未通过", "请在设置中重新检测环境；持续失败时导出诊断包。")
	case has("can't open user config file", "bad owner or permissions on", "bad configuration option", "terminating,"):
		return failure("config", "环境的 SSH 配置缺失或无效", "请在设置中重新检测或修复环境；持续失败时导出诊断包。")
	case has("permission denied", "too many authentication failures", "no supported authentication methods"):
		return failure("auth", "环境拒绝了 SSH 认证", "请在设置中重新检测环境或重启环境；持续失败时导出诊断包。")
	case has("connection refused"):
		return failure("refused", "环境的 SSH 端口拒绝连接，环境可能未运行或仍在启动", browserSSHRetry)
	case has("timed out"):
		return failure("timeout", "连接环境的 SSH 超时", browserSSHRetry)
	case has("no route to host", "network is unreachable", "could not resolve hostname"):
		return failure("unreachable", "无法到达环境的 SSH 地址", browserSSHRetry)
	case has("kex_exchange_identification", "banner exchange"):
		return failure("handshake", "环境的 SSH 在建立连接时断开", browserSSHRetry)
	case has("connection closed by", "connection reset", "broken pipe"):
		return failure("interrupted", "浏览器与环境之间的 SSH 连接已中断", "请重新连接浏览器，核对刚才的操作是否已完成后再重试。")
	}
	// OpenSSH exits with 255 for its own errors. A stopped process has no
	// exit code and a closed channel exits 0: both are ordinary ends.
	if exit.ExitCode() == 255 {
		return failure("failed", "SSH 连接异常结束，未返回可识别的原因", browserSSHRetry)
	}
	return nil
}

// browserTransportError describes a failed request to the guest browser. A
// recognized SSH failure is named with its own code and next step.
func browserTransportError(action string, err error, next string) error {
	var failure *browserSSHFailure
	if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && errors.As(err, &failure) {
		return usererror.Coded(failure.code, action, failure.reason, failure.next, err)
	}
	return usererror.Wrap(action, err, next)
}
