package workbench

import (
	"testing"
	"time"
)

func TestSessionTicketIsGoodOnceForOneMinuteAndKeepsItsScope(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tickets := sessionTickets{current: func() time.Time { return now }}

	plain, remote := tickets.issue(ticketPlain), tickets.issue(ticketRemoteDesktop)
	if plain == remote || len(plain) < 32 {
		t.Fatalf("tickets must be distinct and unguessable: %q %q", plain, remote)
	}
	if scope, ok := tickets.redeem(remote); !ok || scope != ticketRemoteDesktop {
		t.Fatalf("scope = %v, ok = %v", scope, ok)
	}
	if _, ok := tickets.redeem(remote); ok {
		t.Fatal("a ticket was accepted twice")
	}
	if _, ok := tickets.redeem("never-issued"); ok {
		t.Fatal("an unknown ticket was accepted")
	}

	// Still good just before the minute ends, not at its end.
	now = now.Add(sessionTicketLifetime - time.Nanosecond)
	late := tickets.issue(ticketTrustedView)
	if scope, ok := tickets.redeem(plain); !ok || scope != ticketPlain {
		t.Fatalf("a ticket within its minute was refused: %v %v", scope, ok)
	}
	expired := tickets.issue(ticketPlain)
	now = now.Add(sessionTicketLifetime)
	if _, ok := tickets.redeem(expired); ok {
		t.Fatal("a ticket was accepted at the end of its minute")
	}
	// An expired ticket is spent by the attempt, and unused ones are dropped
	// when the next is issued.
	now = now.Add(time.Second)
	tickets.issue(ticketPlain)
	if len(tickets.issued) != 1 {
		t.Fatalf("%d tickets kept, want only the newest", len(tickets.issued))
	}
	if _, ok := tickets.redeem(late); ok {
		t.Fatal("a dropped ticket was accepted")
	}
}

func TestServerTicketsNeedNoSetUp(t *testing.T) {
	s := &Server{}
	ticket := s.issueScopedTicket(ticketTrustedView)
	if scope, ok := s.consumeScopedTicket(ticket); !ok || scope != ticketTrustedView {
		t.Fatalf("scope = %v, ok = %v", scope, ok)
	}
	if s.consumeTicket(ticket) || s.consumeTicket(s.issueTicket()+"x") {
		t.Fatal("a spent or altered ticket was accepted")
	}
}
