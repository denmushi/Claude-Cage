package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktop"
)

const (
	uiApprovalDisconnectGrace = 2 * time.Second
	uiApprovalHeartbeat       = 20 * time.Second
)

var (
	errApprovalNotFound         = errors.New("该授权请求已结束或不存在")
	errApprovalAlwaysNotAllowed = errors.New("此操作不支持始终允许")
)

// uiApprovalRequest carries structured metadata for a pending host command or
// plugin tool approval so the trusted Cage desktop window can present a clear,
// theme-matched confirmation dialog instead of a raw OS alert.
type uiApprovalRequest struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`   // "command" or "tool"
	Target       string   `json:"target"` // "local", "remote", or "remote_to_local"
	HostName     string   `json:"host_name,omitempty"`
	Project      string   `json:"project,omitempty"`
	ProjectName  string   `json:"project_name,omitempty"`
	Dir          string   `json:"dir,omitempty"`
	Shell        string   `json:"shell,omitempty"`
	Options      string   `json:"options,omitempty"`
	Stdin        string   `json:"stdin,omitempty"`
	ProjectGrant bool     `json:"project_grant,omitempty"`
	Command      string   `json:"command,omitempty"`
	Plugin       string   `json:"plugin,omitempty"`
	Tool         string   `json:"tool,omitempty"`
	Arguments    string   `json:"arguments,omitempty"`
	Permissions  []string `json:"permissions,omitempty"`
	FromView     bool     `json:"from_view,omitempty"`
	ForceAsk     bool     `json:"force_ask,omitempty"`
	TimeoutSec   int      `json:"timeout_sec"`
	ExpiresAt    int64    `json:"expires_at"`
}

type uiApprovalEvent struct {
	kind     string // "request" or "resolved"
	request  *uiApprovalRequest
	resolved *uiApprovalResolved
}

type uiApprovalResolved struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type uiApprovalPending struct {
	request uiApprovalRequest
	reply   chan desktop.Scope
}

// uiApprovalBroker coordinates approval prompts between host tool gates and
// subscribed trusted desktop windows. When no trusted window is attached, ask
// returns answered=false so the caller falls back to desktop.AskScope.
type uiApprovalBroker struct {
	askMu sync.Mutex

	mu          sync.Mutex
	closed      bool
	subscribers map[chan uiApprovalEvent]struct{}
	active      *uiApprovalPending
	emptySince  chan struct{} // closed when subscribers drop to zero; replaced on subscribe
	grace       time.Duration
}

func (b *uiApprovalBroker) gracePeriod() time.Duration {
	if b.grace > 0 {
		return b.grace
	}
	return uiApprovalDisconnectGrace
}

func (b *uiApprovalBroker) subscribe() (<-chan uiApprovalEvent, func()) {
	ch := make(chan uiApprovalEvent, 8)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	if b.subscribers == nil {
		b.subscribers = map[chan uiApprovalEvent]struct{}{}
	}
	if len(b.subscribers) == 0 {
		b.emptySince = make(chan struct{})
	}
	b.subscribers[ch] = struct{}{}
	if b.active != nil {
		req := b.active.request
		ch <- uiApprovalEvent{kind: "request", request: &req}
	}
	b.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			if _, ok := b.subscribers[ch]; ok {
				delete(b.subscribers, ch)
				close(ch)
				if len(b.subscribers) == 0 && b.emptySince != nil {
					select {
					case <-b.emptySince:
					default:
						close(b.emptySince)
					}
				}
			}
			b.mu.Unlock()
		})
	}
}

func (b *uiApprovalBroker) broadcastLocked(ev uiApprovalEvent) {
	for ch := range b.subscribers {
		select {
		case ch <- ev:
		default:
			// Drop oldest queued event so the latest prompt or resolution is not lost.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- ev:
			default:
			}
		}
	}
}

func (b *uiApprovalBroker) close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	if b.emptySince != nil {
		select {
		case <-b.emptySince:
		default:
			close(b.emptySince)
		}
	}
	for ch := range b.subscribers {
		close(ch)
		delete(b.subscribers, ch)
	}
	if b.active != nil {
		close(b.active.reply)
		b.active = nil
	}
	b.mu.Unlock()
}

func (b *uiApprovalBroker) ask(ctx context.Context, req uiApprovalRequest) (desktop.Scope, bool) {
	b.askMu.Lock()
	defer b.askMu.Unlock()

	if ctx.Err() != nil {
		return desktop.Deny, true
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return desktop.Deny, true
	}
	if len(b.subscribers) == 0 {
		b.mu.Unlock()
		return desktop.Deny, false
	}
	now := time.Now()
	timeout := hostApprovalWait
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > 0 && rem < timeout {
			timeout = rem
		}
	}
	req.ID = randomToken()[:24]
	req.TimeoutSec = max(1, int(timeout.Round(time.Second)/time.Second))
	req.ExpiresAt = now.Add(timeout).UnixMilli()
	if len(req.Permissions) > 0 {
		req.Permissions = append([]string(nil), req.Permissions...)
	}

	pending := &uiApprovalPending{
		request: req,
		reply:   make(chan desktop.Scope, 1),
	}
	b.active = pending
	emptyCh := b.emptySince
	copyReq := req
	b.broadcastLocked(uiApprovalEvent{kind: "request", request: &copyReq})
	b.mu.Unlock()

	clearPending := func(reason string) {
		b.mu.Lock()
		if b.active == pending {
			b.active = nil
			b.broadcastLocked(uiApprovalEvent{
				kind:     "resolved",
				resolved: &uiApprovalResolved{ID: req.ID, Reason: reason},
			})
		}
		b.mu.Unlock()
	}

	var graceTimer *time.Timer
	var graceCh <-chan time.Time
	stopGrace := func() {
		if graceTimer != nil {
			graceTimer.Stop()
			graceTimer = nil
			graceCh = nil
		}
	}
	defer stopGrace()

	for {
		select {
		case scope, ok := <-pending.reply:
			if !ok {
				return desktop.Deny, true
			}
			clearPending("answered")
			return scope, true
		case <-ctx.Done():
			reason := "canceled"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				reason = "expired"
			}
			clearPending(reason)
			return desktop.Deny, true
		case <-emptyCh:
			// All desktop UI streams closed; wait briefly in case the window is
			// reloading or reconnecting SSE before falling back to an OS dialog.
			emptyCh = nil
			b.mu.Lock()
			closed := b.closed
			hasSubs := len(b.subscribers) > 0
			if hasSubs {
				emptyCh = b.emptySince
			}
			b.mu.Unlock()
			if closed {
				clearPending("closed")
				return desktop.Deny, true
			}
			if !hasSubs && graceTimer == nil {
				graceTimer = time.NewTimer(b.gracePeriod())
				graceCh = graceTimer.C
			}
		case <-graceCh:
			stopGrace()
			b.mu.Lock()
			if !b.closed && len(b.subscribers) > 0 {
				emptyCh = b.emptySince
				b.mu.Unlock()
				continue
			}
			b.mu.Unlock()
			clearPending("disconnected")
			return desktop.Deny, false
		}
	}
}

func (b *uiApprovalBroker) respond(id string, scope desktop.Scope) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active == nil || b.active.request.ID != id {
		return errApprovalNotFound
	}
	if b.active.request.ForceAsk && scope == desktop.Always {
		return errApprovalAlwaysNotAllowed
	}
	pending := b.active
	b.active = nil
	b.broadcastLocked(uiApprovalEvent{
		kind:     "resolved",
		resolved: &uiApprovalResolved{ID: id, Reason: "answered"},
	})
	select {
	case pending.reply <- scope:
	default:
	}
	return nil
}

// approvalFromWindow reports a request from the Cage window itself. The host
// agent channel carries the same trusted cookie, and automation must not be
// able to read or answer a prompt meant for the person at the window.
func (s *Server) approvalFromWindow(r *http.Request) bool {
	return s.hasTrustedView(r) && requestInitiator(r) != jobInitiatorAgent
}

func (s *Server) hostApprovalEvents(w http.ResponseWriter, r *http.Request) {
	if !s.approvalFromWindow(r) {
		http.Error(w, "授权弹窗仅发送到本机 Cage 窗口", http.StatusForbidden)
		return
	}
	controller := http.NewResponseController(w)
	defer func() {
		if r.Context().Err() == nil {
			_ = controller.SetWriteDeadline(time.Time{})
		}
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")

	events, unsubscribe := s.uiApprovals.subscribe()
	defer unsubscribe()

	writeSSE := func(chunk string) error {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := w.Write([]byte(chunk)); err != nil {
			return err
		}
		return controller.Flush()
	}
	if err := writeSSE(": connected\n\nretry: 500\n\n"); err != nil {
		return
	}
	life := s.lifetimeContext()
	ticker := time.NewTicker(uiApprovalHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-life.Done():
			return
		case <-ticker.C:
			if err := writeSSE(": heartbeat\n\n"); err != nil {
				return
			}
		case ev, ok := <-events:
			if !ok {
				return
			}
			var payload []byte
			var err error
			switch ev.kind {
			case "request":
				payload, err = json.Marshal(ev.request)
			case "resolved":
				payload, err = json.Marshal(ev.resolved)
			default:
				continue
			}
			if err != nil {
				continue
			}
			if err := writeSSE("event: " + ev.kind + "\ndata: " + string(payload) + "\n\n"); err != nil {
				return
			}
		}
	}
}

func (s *Server) hostApprovalRespond(w http.ResponseWriter, r *http.Request) {
	if !s.approvalFromWindow(r) {
		http.Error(w, "请在本机 Cage 窗口处理授权请求", http.StatusForbidden)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		// Also support manual dispatch from /api/client/approvals/<id>.
		id = strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/client/approvals/"))
	}
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "授权请求标识无效", http.StatusBadRequest)
		return
	}
	var body struct {
		Scope string `json:"scope"`
	}
	if !readJSON(w, r, &body, 4<<10) {
		return
	}
	scope, ok := parseApprovalScope(strings.TrimSpace(body.Scope))
	if !ok {
		http.Error(w, "授权选项无效", http.StatusBadRequest)
		return
	}
	if err := s.uiApprovals.respond(id, scope); err != nil {
		switch {
		case errors.Is(err, errApprovalNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, errApprovalAlwaysNotAllowed):
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			requestError(w, err)
		}
		return
	}
	jsonReply(w, map[string]bool{"ok": true})
}
