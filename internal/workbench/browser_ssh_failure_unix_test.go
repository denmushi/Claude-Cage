//go:build !windows

package workbench

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

// standInSSH replaces the OpenSSH client of browser control with a Bash
// script for the rest of the test. Each start appends a line to the
// returned count file.
func standInSSH(t *testing.T, body string) (count string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is unavailable")
	}
	dir := t.TempDir()
	count = filepath.Join(dir, "starts")
	script := filepath.Join(dir, "ssh")
	content := "echo start >> '" + count + "'\n" + body + "\n"
	if err := os.WriteFile(script, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	// Run the script as data. On macOS the first execution of each new
	// executable script can take longer than the entire browser timeout.
	previous := browserSSHCommand
	browserSSHCommand = func(g *guestLink, ctx context.Context, args ...string) *exec.Cmd {
		cmd := g.sshReporting(ctx, bash, args...)
		cmd.Args = append([]string{bash, script}, cmd.Args[1:]...)
		return cmd
	}
	t.Cleanup(func() { browserSSHCommand = previous })
	return count
}

func starts(t *testing.T, count string) int {
	t.Helper()
	data, err := os.ReadFile(count)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "start")
}

func browserSSHTestServer(t *testing.T) *Server {
	t.Helper()
	s := testServer(t)
	s.ready, s.credentials.Token = true, "guest-token"
	t.Cleanup(func() { s.browserClient().close() })
	return s
}

func wheel() *browserInput { return &browserInput{X: 1, Y: 1, DeltaY: 10} }

// A failed SSH handshake or forward reaches the user as a short, fixed reason
// with a code, through the product's browser entry, instead of a bare EOF.
// Nothing OpenSSH printed is passed on, and the connection is not retried.
func TestBrowserSSHFailureNamesItsReason(t *testing.T) {
	cases := []struct {
		name, stderr, code, reason string
	}{
		{"refused", "ssh: connect to host 127.0.0.1 port 60022: Connection refused", "browser.ssh.refused", "拒绝连接"},
		{"unreadable config", "Can't open user config file /secret/ssh.config: Permission denied", "browser.ssh.config", "SSH 配置"},
		{"auth", "cage@127.0.0.1: Permission denied (publickey).", "browser.ssh.auth", "拒绝了 SSH 认证"},
		{"host key", "@@@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @@@\nHost key verification failed.", "browser.ssh.host_key", "主机密钥"},
		{"forward", "channel 0: open failed: connect failed: Connection refused\nstdio forwarding failed", "browser.ssh.forward", "浏览器组件没有接受转发"},
		{"handshake", "kex_exchange_identification: Connection closed by remote host\nConnection closed by 127.0.0.1 port 60022", "browser.ssh.handshake", "建立连接时断开"},
		{"unknown", "secret-host-name /home/secret/.ssh/id_ed25519 something odd", "browser.ssh.failed", "未返回可识别的原因"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lines := ""
			for _, line := range strings.Split(tc.stderr, "\n") {
				lines += "printf '%s\\n' " + shellescape.Quote(line) + " >&2\n"
			}
			count := standInSSH(t, lines+"exit 255")
			s := browserSSHTestServer(t)
			started := time.Now()
			_, err := s.browserAction(t.Context(), "wheel", wheel())
			if err == nil {
				t.Fatal("a failed SSH connection reported success")
			}
			if elapsed := time.Since(started); elapsed > 4*time.Second {
				t.Fatalf("the failure took %s to report", elapsed)
			}
			message := err.Error()
			if code := usererror.Code(err); code != tc.code {
				t.Fatalf("code = %q, want %q: %s", code, tc.code, message)
			}
			if !strings.Contains(message, tc.reason) || len(message) > 600 {
				t.Fatalf("reason not named or not short: %s", message)
			}
			for _, private := range []string{"EOF", "127.0.0.1", "60022", "cage@", "secret", "id_ed25519", "channel 0", "Permission denied"} {
				if strings.Contains(message, private) {
					t.Fatalf("message passes on %q: %s", private, message)
				}
			}
			if n := starts(t, count); n != 1 {
				t.Fatalf("SSH started %d times for one request", n)
			}
		})
	}
}

// A working connection answers as before, with its authentication, and the
// SSH process ending after the answer is an ordinary end, not an error.
func TestBrowserSSHNormalEndIsNotAFailure(t *testing.T) {
	count := standInSSH(t, `auth=
while IFS= read -r line; do
  case "$line" in "Authorization: Bearer guest-token"*) auth=1;; esac
  [ "$line" = $'\r' ] && break
done
if [ -z "$auth" ]; then
  printf 'HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\nConnection: close\r\n\r\n'
  exit 0
fi
printf 'HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 11\r\nConnection: close\r\n\r\n{"ok":true}'
exit 0`)
	s := browserSSHTestServer(t)
	for i := range 2 {
		data, err := s.browserAction(t.Context(), "wheel", wheel())
		if err != nil || string(data) != `{"ok":true}` {
			t.Fatalf("request %d: data=%q err=%v", i, data, err)
		}
	}
	if n := starts(t, count); n != 2 {
		t.Fatalf("SSH started %d times for two requests", n)
	}
	// The second connection's end is seen after its answer; it must not
	// surface on the next request either.
	time.Sleep(100 * time.Millisecond)
	if data, err := s.browserAction(t.Context(), "wheel", wheel()); err != nil || string(data) != `{"ok":true}` {
		t.Fatalf("after ordinary ends: data=%q err=%v", data, err)
	}
}

// Cancelling a request stops its SSH process and reports the cancellation,
// not an SSH failure, even though the stopped process exits abnormally.
//
// The stand-in writes its PID only after it has read the request line, so the
// cancellation reaches a connection that carries this request. net/http dials
// apart from the request's cancellation: a connection that arrives after its
// request was cancelled is kept idle for a later request, and its process
// lives until the client closes it. That reuse is intended and is not what
// this test checks.
func TestBrowserSSHCancelIsNotAFailure(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	standInSSH(t, `IFS= read -r line
case "$line" in "POST /wheel HTTP/1.1"*) ;; *) exit 0;; esac
echo $$ > '`+pidFile+`'
echo 'Connection reset by peer' >&2
exec sleep 30`)
	s := browserSSHTestServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if data, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(data), "\n") {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	started := time.Now()
	_, err := s.browserAction(ctx, "wheel", wheel())
	if err == nil || !errors.Is(err, context.Canceled) || usererror.Code(err) != "" || strings.Contains(err.Error(), "SSH") {
		t.Fatalf("cancellation reported as %v (code %q)", err, usererror.Code(err))
	}
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("cancellation took %s", elapsed)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for processExists(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("SSH process %d survived the cancelled request", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Closing the client while a connection is open is an ordinary end: no
// failure is recorded on it and its process stops.
func TestBrowserSSHCloseDuringReadDoesNotHang(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	standInSSH(t, "echo $$ > '"+pidFile+"'\nexec sleep 30")
	s := browserSSHTestServer(t)
	conn, err := s.dialGuestBrowser(t.Context(), s.browserClient().ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 3)
	go func() { _, err := conn.Read(make([]byte, 1)); done <- err }()
	go func() { _, err := conn.Write([]byte("GET / HTTP/1.1\r\n\r\n")); done <- err }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if data, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(data), "\n") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stand-in SSH did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	go func() { done <- conn.Close() }()
	for range 3 {
		select {
		case err := <-done:
			var failure *browserSSHFailure
			if errors.As(err, &failure) {
				t.Fatalf("closing reported an SSH failure: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("close, read or write hung")
		}
	}
	data, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	deadline = time.Now().Add(5 * time.Second)
	for pid > 0 && processExists(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("SSH process %d survived closing", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Concurrent browser dials share one handshake. When it ends, the waiter
// dials for itself. A management SSH command is not given the browser error.
func TestBrowserSSHDialsAreSerialized(t *testing.T) {
	count := standInSSH(t, "sleep 0.5\nprintf '%s\\n' 'kex_exchange_identification: Connection closed by remote host' >&2\nexit 255")
	s := browserSSHTestServer(t)
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := s.browserAction(context.Background(), "wheel", wheel())
			errs <- err
		}()
	}
	close(start)
	deadline := time.Now().Add(2 * time.Second)
	for starts(t, count) < 1 {
		if time.Now().After(deadline) {
			t.Fatal("first SSH did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	if n := starts(t, count); n != 1 {
		t.Fatalf("concurrent dials started SSH %d times before the first handshake ended", n)
	}
	cmd := s.link().ssh(context.Background(), false, "-T", s.sshTarget(), "--", "true")
	if cmd.Err != nil {
		t.Fatalf("management SSH was refused while a browser handshake was in progress: %v", cmd.Err)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if usererror.Code(err) != "browser.ssh.handshake" {
			t.Fatalf("concurrent dial: %v", err)
		}
	}
	if n := starts(t, count); n != 2 {
		t.Fatalf("the waiting dial did not open its own SSH connection: %d starts", n)
	}
	if _, err := s.browserAction(context.Background(), "wheel", wheel()); usererror.Code(err) != "browser.ssh.handshake" {
		t.Fatalf("next dial: %v", err)
	}
	if n := starts(t, count); n != 3 {
		t.Fatalf("a finished handshake blocked the next dial: %d starts", n)
	}
}

// An authenticated connection drops the gate while it is still open, so a
// browser event stream does not keep the next health check from connecting.
func TestBrowserSSHAuthenticationReleasesTheGate(t *testing.T) {
	count := standInSSH(t, "printf '%s\\n' 'Authenticated to 127.0.0.1 ([127.0.0.1]:22) using \"publickey\".' >&2\nsleep 0.8\nprintf 'HTTP/1.1 200 OK\\r\\nContent-Type: application/json\\r\\nContent-Length: 11\\r\\nConnection: close\\r\\n\\r\\n{\"ok\":true}'\n")
	s := browserSSHTestServer(t)
	errCh := make(chan error, 1)
	go func() {
		_, err := s.browserAction(context.Background(), "wheel", wheel())
		errCh <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for starts(t, count) < 1 {
		if time.Now().After(deadline) {
			t.Fatal("first SSH did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	go func() {
		_, err := s.browserAction(context.Background(), "wheel", wheel())
		errCh <- err
	}()
	deadline = time.Now().Add(400 * time.Millisecond)
	for starts(t, count) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("authenticated connection held the gate: %d starts", starts(t, count))
		}
		time.Sleep(10 * time.Millisecond)
	}
	for range 2 {
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	}
}

func TestBrowserSSHAuthFailureDoesNotSkipTheNextDial(t *testing.T) {
	count := standInSSH(t, "printf '%s\\n' 'Permission denied (publickey).' >&2\nexit 255")
	s := browserSSHTestServer(t)
	for range 2 {
		_, err := s.browserAction(t.Context(), "wheel", wheel())
		if usererror.Code(err) != "browser.ssh.auth" {
			t.Fatalf("auth failure: %v", err)
		}
	}
	if n := starts(t, count); n != 2 {
		t.Fatalf("SSH started %d times for two authentication rejections", n)
	}
}

func TestClassifyBrowserSSHOrdinaryEnds(t *testing.T) {
	if f := classifyBrowserSSH("connection closed by remote host", nil); f != nil {
		t.Fatalf("a clean exit was classified: %v", f)
	}
	killed := exec.Command("bash", "-c", "kill -9 $$")
	if err := killed.Run(); err == nil {
		t.Skip("could not produce a stopped process")
	} else if f := classifyBrowserSSH("", err); f != nil {
		t.Fatalf("a stopped process was classified: %v", f)
	}
}

func TestBrowserSSHFailureReachesUploadEntrypoints(t *testing.T) {
	for _, path := range []string{
		"/api/browser/files/uploads/" + testBrowserFileID + "?name=example.txt",
		"/api/browser/extensions/upload",
	} {
		t.Run(path, func(t *testing.T) {
			count := standInSSH(t, "echo 'private@host: Permission denied (publickey)' >&2; exit 255")
			s := browserSSHTestServer(t)
			resp := request(s, http.MethodPost, path, s.origin, "fixture", true)
			if resp.Code != http.StatusBadGateway || !strings.Contains(resp.Body.String(), "browser.ssh.auth") || strings.Contains(resp.Body.String(), "private@host") {
				t.Fatalf("upload error %d: %s", resp.Code, resp.Body.String())
			}
			if n := starts(t, count); n != 1 {
				t.Fatalf("unexpected SSH starts: %d", n)
			}
		})
	}
}

func TestBrowserSSHInterruptedResponse(t *testing.T) {
	// An action may already have taken effect once its HTTP response starts.
	count := standInSSH(t, `while IFS= read -r line && [ "$line" != $'\r' ]; do :; done
if [ "$(wc -l < "$(dirname "$0")/starts")" -eq 3 ]; then
  printf 'HTTP/1.1 200 OK\r\nContent-Length: 11\r\nConnection: close\r\n\r\n{"ok":true}'
  exit 0
fi
printf 'HTTP/1.1 200 OK\r\nContent-Length: 30\r\n\r\n{"partial":'
echo 'Connection reset by peer private-host' >&2
exit 255`)
	s := browserSSHTestServer(t)
	resp := request(s, http.MethodPost, "/api/browser/wheel", s.origin, `{"x":1,"y":1,"deltaY":10}`, true)
	if resp.Code != http.StatusBadGateway || !strings.Contains(resp.Body.String(), "browser.ssh.interrupted") || strings.Contains(resp.Body.String(), "private-host") {
		t.Fatalf("partial action response %d: %s", resp.Code, resp.Body.String())
	}
	upload := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	s.proxyBrowserFile(upload, req, "guest-token", http.MethodPost, "/upload-file", nil, 0)
	if upload.Code != http.StatusBadGateway || !strings.Contains(upload.Body.String(), "browser.ssh.interrupted") || strings.Contains(upload.Body.String(), "partial") {
		t.Fatalf("partial upload acknowledgement %d: %s", upload.Code, upload.Body.String())
	}
	if n := starts(t, count); n != 2 {
		t.Fatalf("unexpected SSH starts: %d", n)
	}
	retry := request(s, http.MethodPost, "/api/browser/wheel", s.origin, `{"x":1,"y":1,"deltaY":10}`, true)
	if retry.Code != http.StatusOK || strings.TrimSpace(retry.Body.String()) != `{"ok":true}` || starts(t, count) != 3 {
		t.Fatalf("manual retry %d: %s", retry.Code, retry.Body.String())
	}
}
