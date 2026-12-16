package workbench

import (
	"context"
	"strings"
	"sync"
)

// sshPreauthGate serializes browser-control SSH handshakes. One dial reaches
// the guest sshd at a time. The gate opens again when that handshake
// authenticates or the process ends, so the next browser dial can start. It
// does not delay terminals, files, or other management SSH, and a finished
// failure does not refuse the next attempt.
type sshPreauthGate struct {
	once sync.Once
	slot chan struct{}
}

// A transport dial can outlive the HTTP request. Stop waiting as soon as
// the request, dial or browser client ends. Once admitted, a tunnel belongs
// to the pool and can serve requests beyond the one that triggered it.
func (g *sshPreauthGate) begin(ctx, lifetime context.Context) (func(), error) {
	g.once.Do(func() { g.slot = make(chan struct{}, 1) })
	requestDone, _ := ctx.Value(browserRequestDoneKey{}).(<-chan struct{})
	select {
	case <-requestDone:
		return nil, context.Canceled
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-lifetime.Done():
		return nil, lifetime.Err()
	case g.slot <- struct{}{}:
	}
	// Cancellation and the slot can become ready together.
	select {
	case <-requestDone:
		<-g.slot
		return nil, context.Canceled
	case <-ctx.Done():
		<-g.slot
		return nil, ctx.Err()
	case <-lifetime.Done():
		<-g.slot
		return nil, lifetime.Err()
	default:
		return sync.OnceFunc(func() { <-g.slot }), nil
	}
}

// sshRefusalStage distinguishes an SSH handshake or authentication refusal
// from a later controller-token refusal. The strings are fixed and carry
// nothing OpenSSH printed.
func sshRefusalStage(failure *browserSSHFailure) string {
	if failure == nil {
		return ""
	}
	switch failure.code {
	case "browser.ssh.auth":
		return "ssh_auth"
	case "browser.ssh.timeout", "browser.ssh.interrupted", "browser.ssh.failed":
		return "ssh_transport"
	case "browser.ssh.handshake":
		return "ssh_handshake"
	default:
		return "ssh_other"
	}
}

// sshAuthenticated is the line OpenSSH prints at LogLevel VERBOSE after
// userauth, on Linux and on Windows OpenSSH (ssh_userauth2). The socket form
// names the address; a non-socket transport says "via proxy". Either form
// contains this prefix.
func sshAuthenticated(stderr string) bool {
	return strings.Contains(strings.ToLower(stderr), "authenticated to")
}
