package workbench

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
)

func TestSSHAuthenticatedMatchesSocketAndProxyLines(t *testing.T) {
	socket := `Authenticated to 127.0.0.1 ([127.0.0.1]:22) using "publickey".`
	proxy := `Authenticated to lima-base (via proxy) using "publickey".`
	if !sshAuthenticated(socket) || !sshAuthenticated(proxy) || sshAuthenticated("Permission denied (publickey).") {
		t.Fatal("authentication line was not recognized")
	}
	if got := sshRefusalStage(&browserSSHFailure{code: "browser.ssh.interrupted"}); got == "ssh_handshake" {
		t.Fatal("interrupted response mislabeled as a handshake refusal")
	}
	handshake := &browserSSHFailure{code: "browser.ssh.handshake"}
	auth := &browserSSHFailure{code: "browser.ssh.auth"}
	if sshRefusalStage(handshake) != "ssh_handshake" || sshRefusalStage(auth) != "ssh_auth" || sshRefusalStage(nil) != "" {
		t.Fatal("refusal stage was not named")
	}
	if strings.Contains(sshRefusalStage(handshake)+sshRefusalStage(auth), "127.0.0.1") {
		t.Fatal("stage leaked a connection detail")
	}
}

func TestSSHPreauthGateSerializesBrowserDialsOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate sshPreauthGate
		ctx := t.Context()
		release, err := gate.begin(ctx, ctx)
		if err != nil {
			t.Fatal(err)
		}
		joined := make(chan struct{})
		go func() {
			next, err := gate.begin(ctx, ctx)
			if err != nil {
				t.Errorf("queued dial: %v", err)
			} else {
				next()
			}
			close(joined)
		}()
		synctest.Wait()
		select {
		case <-joined:
			t.Fatal("second handshake passed the first")
		default:
		}
		release()
		release()
		<-joined
	})
}

func TestBrowserSSHClosedClientLeavesHandshakeQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s Server
		release, err := s.link().preauth.begin(t.Context(), t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		lifetime, closeClient := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() {
			_, err := s.dialGuestBrowser(t.Context(), lifetime)
			result <- err
		}()
		synctest.Wait()
		closeClient()
		synctest.Wait()
		select {
		case err := <-result:
			if err != context.Canceled {
				t.Fatalf("dial error = %v", err)
			}
		default:
			t.Fatal("closed client still waiting behind another browser handshake")
		}
	})
}
