package cage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"
)

func accountReady(n *nodeHandler) int {
	w := httptest.NewRecorder()
	n.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/ready", nil))
	return w.Code
}

func TestAccountLeaseTransientDoesNotInterruptOrExtend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := fixtureGate(t)
		report := fixtureGrant(t, g)
		var failure error
		n := &nodeHandler{parent: g, life: t.Context(), fingerprint: g.Status().Configuration,
			verify: func(context.Context) error { return failure }}
		if got := accountReady(n); got != 204 {
			t.Fatal("initial verification failed", got)
		}
		active := n.permit
		failure = fmt.Errorf("exit: %w", ErrExitProbeTimeout)
		time.Sleep(31 * time.Second)
		if got := accountReady(n); got != 204 || active.Err() != nil {
			t.Fatalf("temporary timeout interrupted an authorized session: HTTP %d, %v", got, active.Err())
		}
		// Keep the main route open beyond the account's independent deadline.
		if err := g.Renew(report.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(58 * time.Second)
		if got := accountReady(n); got != 204 || active.Err() != nil {
			t.Fatalf("the same lease should still be valid at 89s: HTTP %d", got)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if active.Err() == nil || g.Status().Mode != GateOpen {
			t.Fatal("an idle account session outlived its 90s lease")
		}
		if got := accountReady(n); got != 403 {
			t.Fatalf("a timeout without a valid permit returned HTTP %d", got)
		}
	})
}

func TestAccountLeaseRecoveryAndDefiniteFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := fixtureGate(t)
		report := fixtureGrant(t, g)
		var failure error
		n := &nodeHandler{parent: g, life: t.Context(), fingerprint: g.Status().Configuration,
			verify: func(context.Context) error { return failure }}
		if accountReady(n) != 204 {
			t.Fatal("initial check failed")
		}
		active := n.permit
		left, right := net.Pipe()
		defer right.Close()
		c, err := n.track(left, g.Status().Epoch, active)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := c.SetWriteDeadline(time.Now().Add(48 * time.Second)); err != nil {
			t.Fatal(err)
		}
		// A second connection already waiting to send must follow both
		// renewed leases without the caller having to reset its deadline.
		sender, peer := net.Pipe()
		defer peer.Close()
		pending, err := n.track(sender, g.Status().Epoch, active)
		if err != nil {
			t.Fatal(err)
		}
		defer pending.Close()
		written := make(chan error, 1)
		go func() { _, err := pending.Write([]byte("y")); written <- err }()
		synctest.Wait()
		time.Sleep(31 * time.Second)
		failure = errNodeProbeTimeout
		if accountReady(n) != 204 {
			t.Fatal("temporary failure stopped traffic")
		}
		failure = nil
		time.Sleep(16 * time.Second)
		if accountReady(n) != 204 {
			t.Fatal("new probe failed")
		}
		if err := g.Renew(report.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(44 * time.Second)
		if active.Err() != nil {
			t.Fatal("successful refresh interrupted the session")
		}
		_ = peer.SetReadDeadline(time.Now().Add(time.Second))
		if count, err := peer.Read(make([]byte, 1)); err != nil || count != 1 || <-written != nil {
			t.Fatalf("pending write failed despite renewal: %v", err)
		}
		if _, err := c.Write([]byte("x")); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("renewal overrode the caller's shorter deadline: %v", err)
		}
		if err := c.SetWriteDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		received := make(chan int, 1)
		go func() {
			n, _ := right.Read(make([]byte, 1))
			received <- n
		}()
		if _, err := c.Write([]byte("x")); err != nil || <-received != 1 {
			t.Fatalf("renewed connection failed after the original deadline: %v", err)
		}
		failure = errors.New("wrong exit")
		if got := accountReady(n); got != 403 || active.Err() == nil {
			t.Fatalf("confirmed exit mismatch retained permission: HTTP %d", got)
		}
		failure = nil
		if accountReady(n) != 403 {
			t.Fatal("retried during failure cooldown")
		}
		time.Sleep(2 * time.Second)
		if accountReady(n) != 204 || active.Err() == nil {
			t.Fatal("recovery reused a revoked permit")
		}
	})
}

func TestAccountLeaseRequiresCurrentGate(t *testing.T) {
	g := fixtureGate(t)
	fixtureGrant(t, g)
	started, release := make(chan struct{}), make(chan struct{})
	probes := 0
	n := &nodeHandler{parent: g, life: t.Context(), fingerprint: g.Status().Configuration, verify: func(context.Context) error {
		probes++
		if probes == 1 {
			close(started)
			<-release
		}
		return nil
	}}
	result := make(chan int, 1)
	go func() { result <- accountReady(n) }()
	<-started
	g.Close("pause")
	fixtureGrant(t, g)
	close(release)
	if got := <-result; got != 403 {
		t.Errorf("stale check after pause reported HTTP %d", got)
	}
	if accountReady(n) != 204 || probes != 2 {
		t.Fatalf("new gate reused old evidence, probes=%d", probes)
	}
	active := n.permit
	g.Close("pause")
	fixtureGrant(t, g)
	if accountReady(n) != 204 || probes != 3 || active.Err() == nil {
		t.Fatalf("reopened session reused old authorization, probes=%d", probes)
	}
}

func TestAccountLeaseOneRefreshDoesNotBlockTraffic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := fixtureGate(t)
		fixtureGrant(t, g)
		release := make(chan struct{})
		calls := 0
		n := &nodeHandler{parent: g, raw: &Egress{}, life: t.Context(), fingerprint: g.Status().Configuration, verify: func(context.Context) error {
			calls++
			if calls == 1 {
				return nil
			}
			<-release
			return errors.New("wrong exit")
		}}
		if accountReady(n) != 204 {
			t.Fatal("initial check failed")
		}
		epoch, active := g.Status().Epoch, n.permit
		left, right := net.Pipe()
		defer right.Close()
		conn, err := n.track(left, epoch, active)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		time.Sleep(31 * time.Second)
		// AAAA uses the real HTTP and DNS paths but requires no outbound query.
		query, err := new(dns.Msg).SetQuestion("offline.example.", dns.TypeAAAA).Pack()
		if err != nil {
			t.Fatal(err)
		}
		requests := make(chan int, 8)
		for range cap(requests) {
			go func() {
				w := httptest.NewRecorder()
				n.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/dns", bytes.NewReader(query)))
				requests <- w.Code
			}()
		}
		ready := make(chan int, 1)
		go func() { ready <- accountReady(n) }()
		synctest.Wait()
		if calls != 2 || len(requests) != cap(requests) || len(ready) != 0 {
			t.Errorf("while refreshing: probes=%d, data completed=%d, readiness completed=%d", calls, len(requests), len(ready))
		}
		for len(requests) > 0 {
			if got := <-requests; got != 200 {
				t.Errorf("authorized DNS returned HTTP %d", got)
			}
		}
		close(release)
		synctest.Wait()
		if <-ready != 403 || active.Err() == nil || g.Status().Connections != 0 {
			t.Fatal("confirmed failure did not stop the active session")
		}
		if _, err := conn.Write([]byte("x")); !errors.Is(err, ErrGateClosed) {
			t.Fatalf("write after revocation: %v", err)
		}
	})
}

func TestAccountLeaseBoundsPendingIO(t *testing.T) {
	for _, first := range []string{"account", "environment"} {
		t.Run(first, func(t *testing.T) { testLeaseBoundsPendingIO(t, first) })
	}
}

func testLeaseBoundsPendingIO(t *testing.T, first string) {
	synctest.Test(t, func(t *testing.T) {
		g := fixtureGate(t)
		report := fixtureGrant(t, g)
		start := time.Now()
		if first == "environment" {
			g.timer.Stop()
			time.Sleep(10 * time.Second)
		}
		n := &nodeHandler{parent: g, life: t.Context(), fingerprint: g.Status().Configuration, verify: func(context.Context) error { return nil }}
		if accountReady(n) != 204 {
			t.Fatal("initial check failed")
		}
		left, right := net.Pipe()
		defer right.Close()
		c, err := n.track(left, g.Status().Epoch, n.permit)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		// Leave the expiry callback pending, as can occur on wake.
		n.timer.Stop()
		time.Sleep(time.Until(start.Add(89 * time.Second)))
		if first == "account" {
			if err := g.Renew(report.ID); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.SetDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		sent, received := make(chan int, 1), make(chan int, 1)
		go func() { count, _ := c.Write([]byte("old")); sent <- count }()
		go func() { count, _ := c.Read(make([]byte, 3)); received <- count }()
		synctest.Wait()
		if len(sent)+len(received) != 0 {
			t.Fatal("I/O ended before expiration")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		_ = right.SetDeadline(time.Now().Add(time.Second))
		_, _ = right.Write([]byte("old"))
		got, _ := right.Read(make([]byte, 3))
		_ = right.Close()
		if written, read := <-sent, <-received; written != 0 || got != 0 || read != 0 {
			t.Fatalf("pending traffic continued past the %s deadline: wrote %d, peer received %d, read %d", first, written, got, read)
		}
	})
}

func TestAccountLeaseLateSuccessCannotReviveConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := fixtureGate(t)
		report := fixtureGrant(t, g)
		slow := false
		n := &nodeHandler{parent: g, life: t.Context(), fingerprint: g.Status().Configuration, verify: func(context.Context) error {
			if slow {
				time.Sleep(10 * time.Second)
			}
			return nil
		}}
		if accountReady(n) != 204 {
			t.Fatal("initial check failed")
		}
		active := n.permit
		time.Sleep(85 * time.Second)
		if err := g.Renew(report.ID); err != nil {
			t.Fatal(err)
		}
		// Simulate wake before the expiration callback gets CPU time.
		n.timer.Stop()
		slow = true
		if got := accountReady(n); got != 403 || active.Err() == nil {
			t.Fatalf("late success renewed old authorization: HTTP %d", got)
		}
		slow = false
		if accountReady(n) != 204 || n.permit == active {
			t.Fatal("fresh verification did not replace the expired permit")
		}
	})
}
