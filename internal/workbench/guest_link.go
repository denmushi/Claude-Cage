package workbench

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

// Guest is the Linux environment as one part of the workbench sees it.
//
// New code takes a Guest instead of the Server. It then says what it needs
// from the environment, can be built and tested against a stand-in, and adds
// nothing to the Server's fields, methods or lock.
type Guest interface {
	// Run executes a script on a connection of its own and returns at most
	// 64 KiB of what it wrote.
	Run(ctx context.Context, script string) ([]byte, error)
	// Quick is Run on the connection the status polls share: for idempotent
	// scripts that run often or while the user waits, and that do not depend
	// on environment changed after that connection was opened.
	Quick(ctx context.Context, script string) ([]byte, error)
	// QuickInput is Quick for a script that reads standard input and may
	// answer with up to limit bytes.
	QuickInput(ctx context.Context, script string, input []byte, limit int) (stdout []byte, stderr string, err error)
	// Command prepares a process in the environment whose input and output
	// stay with the caller: a stream that outlives one answer.
	Command(ctx context.Context, remote string) *exec.Cmd
}

// guestPlace says where the environment is and how long the workbench that
// uses it lives. The Server knows; a test can name a stand-in.
type guestPlace interface {
	// The environment's SSH host alias.
	sshTarget() string
	// The directory whose ssh.config reaches it.
	instanceDir() string
	// Ends with the workbench: the shared connection must not outlive it.
	lifetimeContext() context.Context
}

// guestLink is the way into the environment: every script and stream the
// workbench runs there goes through it, over SSH bound to this profile's
// single environment. It knows nothing else about the workbench.
type guestLink struct {
	once    sync.Once
	place   guestPlace
	profile string
	session guestSession
	preauth sshPreauthGate
}

var _ Guest = (*guestLink)(nil)

// link returns the Server's way into its environment. Servers are also made
// as plain values, so it is set up on first use.
func (s *Server) link() *guestLink {
	s.guestLink.once.Do(func() { s.guestLink.place, s.guestLink.profile = s, s.profile })
	return &s.guestLink
}

// errSSHUnavailable is returned when the host has no trusted OpenSSH client.
var errSSHUnavailable = errors.New("找不到可信的 OpenSSH 客户端（ssh）：请通过系统软件包安装；NixOS 与 GNU Guix 需将 OpenSSH 加入系统配置")

// ssh prepares an SSH process to the environment. forwarding keeps the
// forwards the arguments ask for; everything else refuses them.
func (g *guestLink) ssh(ctx context.Context, forwarding bool, args ...string) *exec.Cmd {
	return g.sshProgram(ctx, sshExecutable(), "-q", forwarding, args...)
}

// sshReporting is ssh for a connection whose caller explains its failure.
// VERBOSE includes the INFO handshake lines and the "Authenticated to" line
// Windows OpenSSH prints from ssh_userauth2, so the browser dial can leave
// the handshake gate without waiting for the process to exit. The caller
// classifies the bounded output rather than exposing it.
func (g *guestLink) sshReporting(ctx context.Context, program string, args ...string) *exec.Cmd {
	return g.sshProgram(ctx, program, "-oLogLevel=VERBOSE", false, args...)
}

func (g *guestLink) sshProgram(ctx context.Context, program, verbosity string, forwarding bool, args ...string) *exec.Cmd {
	cfg := filepath.Join(g.place.instanceDir(), "ssh.config")
	forwards := "ClearAllForwardings=yes"
	if forwarding {
		forwards = "ClearAllForwardings=no"
	}
	base := []string{verbosity, "-e", "none", "-F", cfg, "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "PermitLocalCommand=no", "-o", "PasswordAuthentication=no", "-o", "KbdInteractiveAuthentication=no", "-o", "ProxyCommand=none", "-o", "ProxyJump=none", "-o", "ConnectTimeout=8", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=4", "-o", "ForwardAgent=no", "-o", "IdentityAgent=none", "-o", "ForwardX11=no", "-o", forwards, "-o", "ControlPath=none"}
	cmd := exec.CommandContext(ctx, program, append(base, args...)...)
	if program == "" {
		// No trusted client: fail at Start rather than look ssh up anywhere.
		cmd.Err = errSSHUnavailable
	}
	cmd.Env = sshEnvironment()
	host.HideCommandWindow(cmd)
	return cmd
}

func (g *guestLink) Command(ctx context.Context, remote string) *exec.Cmd {
	return g.ssh(ctx, false, "-T", g.place.sshTarget(), "--", remote)
}

func (g *guestLink) Run(ctx context.Context, script string) ([]byte, error) {
	data, _, err := g.output(ctx, script, "", false)
	return data, err
}

// output runs a script on a connection of its own. What it writes to stderr
// is returned when asked for, and recorded when a diagnostic source is named.
func (g *guestLink) output(ctx context.Context, script, diagnosticSource string, captureStderr bool) ([]byte, string, error) {
	// SSH enters the user's default shell. Run control scripts in Bash so
	// zsh initialization cannot change their redirection or error behavior.
	cmd := g.Command(ctx, "exec /bin/bash --noprofile --norc -c "+shellescape.Quote(script))
	var stderr fileControlStderr
	if captureStderr {
		cmd.Stderr = &stderr
		if diagnosticSource != "" {
			defer func() {
				if len(stderr.data) > 0 {
					_ = diagnostics.New(g.profile).Record("warn", diagnosticSource, "guest control stderr: "+string(stderr.data))
				}
			}()
		}
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	if err = cmd.Start(); err != nil {
		return nil, "", err
	}
	data, readErr := io.ReadAll(io.LimitReader(pipe, (64<<10)+1))
	if readErr != nil || len(data) > 64<<10 {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, string(stderr.data), errors.New("guest control response exceeded its limit")
	}
	if err = cmd.Wait(); err != nil {
		return nil, string(stderr.data), err
	}
	return data, string(stderr.data), nil
}

func (g *guestLink) sessionCommand(ctx context.Context) *exec.Cmd {
	return g.Command(ctx, "exec /usr/bin/python3 -I -u -c "+shellescape.Quote(guestSessionServer))
}

// shared runs a script on the shared connection, with standard input and an
// output bound when limit is positive. sent is false when the script did not
// reach the guest and the caller should open a connection of its own.
func (g *guestLink) shared(ctx context.Context, script string, input []byte, limit int) (reply guestSessionReply, sent bool, err error) {
	return g.session.runInput(ctx, g.place.lifetimeContext(), g.sessionCommand, script, input, limit)
}

func (g *guestLink) Quick(ctx context.Context, script string) ([]byte, error) {
	reply, sent, err := g.shared(ctx, script, nil, 0)
	if !sent {
		return g.Run(ctx, script)
	}
	if err != nil {
		return nil, err
	}
	if len(reply.stdout) > 64<<10 {
		return nil, errors.New("guest control response exceeded its limit")
	}
	if reply.code != 0 {
		return nil, fmt.Errorf("guest control script: exit status %d", reply.code)
	}
	return reply.stdout, nil
}

func (g *guestLink) QuickInput(ctx context.Context, script string, input []byte, limit int) (stdout []byte, stderr string, err error) {
	// The guest keeps a little more than the limit, so that an answer over
	// it can be told from one that fits exactly.
	reply, sent, err := g.shared(ctx, script, input, limit+256)
	if !sent {
		var output bytes.Buffer
		var captured fileControlStderr
		cmd := g.inputCommand(ctx, script)
		cmd.Stdin = bytes.NewReader(input)
		cmd.Stdout = &boundedStatusWriter{buffer: &output, remaining: limit}
		cmd.Stderr = &captured
		cmd.WaitDelay = 2 * time.Second
		err = cmd.Run()
		return output.Bytes(), string(captured.data), err
	}
	if err != nil {
		return nil, "", err
	}
	if len(reply.stdout) > limit {
		return nil, string(reply.stderr), errors.New("guest control response exceeded its limit")
	}
	if reply.code != 0 {
		return reply.stdout, string(reply.stderr), fmt.Errorf("guest control script: exit status %d", reply.code)
	}
	return reply.stdout, string(reply.stderr), nil
}

// inputCommand runs the script on a connection of its own, in the shell the
// shared connection would have used.
func (g *guestLink) inputCommand(ctx context.Context, script string) *exec.Cmd {
	return g.Command(ctx, "exec /bin/bash --noprofile --norc -c "+shellescape.Quote(script))
}
