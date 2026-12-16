package workbench

import (
	"sync"
	"time"
)

// sessionTickets are the one-time tokens that open a workbench session: a
// ticket is issued to a client this program started or authenticated, is
// good for one minute and for one use. They have a lock of their own; nothing
// else in the workbench is held while one is issued or redeemed.
type sessionTickets struct {
	mu      sync.Mutex
	issued  map[string]sessionTicket
	current func() time.Time // the clock; time.Now unless a test sets it
}

type sessionTicket struct {
	expires time.Time
	scope   ticketScope
}

const sessionTicketLifetime = time.Minute

func (t *sessionTickets) now() time.Time {
	if t.current != nil {
		return t.current()
	}
	return time.Now()
}

// issue returns a new ticket and forgets the ones that expired unused.
func (t *sessionTickets) issue(scope ticketScope) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if t.issued == nil {
		t.issued = map[string]sessionTicket{}
	}
	for token, ticket := range t.issued {
		if now.After(ticket.expires) {
			delete(t.issued, token)
		}
	}
	token := randomToken()
	t.issued[token] = sessionTicket{expires: now.Add(sessionTicketLifetime), scope: scope}
	return token
}

// redeem spends a ticket. It is gone afterwards whether or not it was still
// valid, so a ticket seen once on the wire cannot be tried again.
func (t *sessionTickets) redeem(token string) (ticketScope, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ticket, ok := t.issued[token]
	delete(t.issued, token)
	if !ok || !t.now().Before(ticket.expires) {
		return ticketPlain, false
	}
	return ticket.scope, true
}
