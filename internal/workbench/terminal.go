package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/gorilla/websocket"
)

func (s *Server) listTerminals(w http.ResponseWriter, r *http.Request) {
	jsonReply(w, s.terminalSummaries())
}

func (s *Server) newTerminal(w http.ResponseWriter, r *http.Request) {
	var input terminalRequest
	if !readJSON(w, r, &input) {
		return
	}
	session, err := s.createTerminal(input)
	switch {
	case errors.Is(err, errTerminalsClosed):
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, errTerminalBusy), errors.Is(err, errTerminalNotReady), errors.Is(err, errTerminalLimit):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, errTerminalStart):
		http.Error(w, err.Error(), http.StatusInternalServerError)
	case err != nil:
		requestError(w, err)
	default:
		jsonReply(w, session.summary())
	}
}

func (s *Server) closeTerminal(w http.ResponseWriter, r *http.Request) {
	if terminal := s.terminals.get(r.PathValue("id")); terminal != nil && !terminal.ended() {
		if id, _ := terminal.summary()["cli_session_id"].(string); id != "" {
			if err := s.setSessionArchived(id, true, nil); errors.Is(err, os.ErrNotExist) {
				s.terminals.remove(terminal.id)
			} else if err != nil {
				requestError(w, err)
				return
			}
			jsonReply(w, map[string]bool{"ok": true})
			return
		}
	}
	s.terminals.remove(r.PathValue("id"))
	jsonReply(w, map[string]bool{"ok": true})
}

type terminalBulkRequest struct {
	Terminals []terminalTarget `json:"terminals"`
}

func readTerminalTargets(w http.ResponseWriter, r *http.Request) ([]terminalTarget, bool) {
	var input terminalBulkRequest
	if !readJSON(w, r, &input) {
		return nil, false
	}
	if len(input.Terminals) > terminalBulkLimit {
		http.Error(w, "终端数量过多", http.StatusBadRequest)
		return nil, false
	}
	return input.Terminals, true
}

// dismissEndedTerminals closes only the named tabs whose process has ended.
// It never stops a process, archives a conversation or touches the environment.
func (s *Server) dismissEndedTerminals(w http.ResponseWriter, r *http.Request) {
	targets, ok := readTerminalTargets(w, r)
	if !ok {
		return
	}
	dismissed, kept := s.terminals.dismissEnded(targets)
	jsonReply(w, map[string]any{"dismissed": nonNil(dismissed), "kept": nonNil(kept)})
}

// stopRunningTerminals ends the named running terminals the user confirmed.
// Their tabs, output, conversations and archives remain.
func (s *Server) stopRunningTerminals(w http.ResponseWriter, r *http.Request) {
	targets, ok := readTerminalTargets(w, r)
	if !ok {
		return
	}
	stopped, skipped, failed := s.terminals.stopRunning(targets, 10*time.Second)
	jsonReply(w, map[string]any{"stopped": nonNil(stopped), "skipped": nonNil(skipped), "failed": nonNil(failed)})
}

func (s *Server) terminalStream(w http.ResponseWriter, r *http.Request) {
	session := s.terminals.get(r.PathValue("id"))
	if session == nil {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()
	modern := query.Get("replay") == "1"
	var cursor *terminalViewCursor
	if modern && query.Has("after") {
		position, err := strconv.ParseUint(query.Get("after"), 10, 64)
		if err != nil {
			http.Error(w, "无效的终端回放位置", http.StatusBadRequest)
			return
		}
		cursor = &terminalViewCursor{position, query.Get("generation"), query.Get("lease")}
	}
	ws, err := s.upgrade(w, r)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(1 << 20)
	epoch, _ := r.Context().Value(accountEpochKey{}).(context.Context)
	var subscription *terminalSubscription
	var replay terminalViewReplay
	if modern {
		subscription, replay = session.subscribeView(epoch, cursor)
		// A window may be hidden again while a large history response is
		// still in flight. Keep its cursor valid until xterm acknowledges it.
		if replay.End > replay.Start {
			session.parkView(epoch, replay, replay.Start)
		}
	} else {
		subscription = session.subscribe()
	}
	defer subscription.Close()
	if subscription.CLIStartup != nil {
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := ws.WriteJSON(map[string]any{"type": "cli-startup", "pending": subscription.CLIStarting}); err != nil {
			return
		}
	}
	if modern {
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if ws.WriteJSON(replay) != nil {
			return
		}
		if err := replay.writePrefix(func(data []byte) error {
			_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
			return ws.WriteMessage(websocket.BinaryMessage, data)
		}); err != nil {
			return
		}
	}
	if len(subscription.History) > 0 {
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		// Replayed output must render without repeating clipboard side effects.
		if !modern && ws.WriteJSON(map[string]string{"type": "history"}) != nil {
			return
		}
		if err := ws.WriteMessage(websocket.BinaryMessage, subscription.History); err != nil {
			return
		}
	}
	replay.blocks, replay.pending, subscription.History = nil, nil, nil
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer ws.Close()
		startup := subscription.CLIStartup
		if !subscription.CLIStarting {
			startup = nil
		}
		for {
			select {
			case <-startup:
				startup = nil
				_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if ws.WriteJSON(map[string]any{"type": "cli-startup", "pending": false}) != nil {
					return
				}
			case chunk, ok := <-subscription.Output:
				if !ok {
					if modern {
						session.mu.Lock()
						ended := session.closed
						session.mu.Unlock()
						if ended {
							_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
							_ = ws.WriteJSON(map[string]string{"type": "terminal-end"})
						}
					}
					return
				}
				_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if ws.WriteMessage(websocket.BinaryMessage, chunk) != nil {
					return
				}
			}
		}
	}()
	defer func() {
		subscription.Close()
		_ = ws.Close()
		<-done
	}()
	for {
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		var input struct {
			Type     string `json:"type"`
			Data     string `json:"data"`
			Cols     uint16 `json:"cols"`
			Rows     uint16 `json:"rows"`
			Position uint64 `json:"position"`
		}
		if json.Unmarshal(data, &input) != nil {
			continue
		}
		if modern {
			switch input.Type {
			case "pause":
				session.parkView(epoch, replay, input.Position)
				return
			case "caught-up":
				session.releaseView(epoch, replay)
				continue
			}
		}
		session.mu.Lock()
		hostInput := session.hostInput
		session.mu.Unlock()
		if hostInput {
			continue
		}
		switch input.Type {
		case "input":
			if err := session.enqueueInputWait(r.Context(), input.Data, terminalInputWait); err != nil {
				return
			}
		case "resize":
			if input.Cols > 1 && input.Cols < 600 && input.Rows > 1 && input.Rows < 400 {
				if err := session.file.Resize(input.Cols, input.Rows); err != nil {
					return
				}
			}
		}
	}
}
