package workbench

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/keepawake"
)

// A live foreground Codex TUI observed by the guest. Its rollout can say a
// turn is open while the terminal is waiting at a permission prompt.
type awakeTerminalBinding struct {
	TerminalID string   `json:"terminalId"`
	TaskID     string   `json:"taskId"`
	ProcessAge float64  `json:"processAgeSeconds"`
	Unknown    bool     `json:"unknown,omitempty"`
	IdleSince  *float64 `json:"idleSinceSeconds,omitempty"`
}

type terminalProgramStatus struct {
	id         string
	partial    []byte
	state      string
	since      time.Time
	lastReport time.Time
}

const programStatusPrefix = "\x1b]7501;"

// Codex emits small root status records. Keep an incomplete record across
// reads, never a screen history, tool argument, or OSC message.
func (p *terminalProgramStatus) observe(chunk []byte, now time.Time) {
	if len(p.partial) > 0 {
		chunk = append(p.partial, chunk...)
		p.partial = nil
	}
	for len(chunk) > 0 {
		at := bytes.Index(chunk, []byte(programStatusPrefix))
		if at < 0 {
			for n := min(len(chunk), len(programStatusPrefix)-1); n > 0; n-- {
				if bytes.Equal(chunk[len(chunk)-n:], []byte(programStatusPrefix[:n])) {
					p.partial = bytes.Clone(chunk[len(chunk)-n:])
					break
				}
			}
			return
		}
		chunk = chunk[at:]
		payload := chunk[len(programStatusPrefix):]
		end := bytes.IndexAny(payload, "\x07\x1b")
		if end < 0 || (payload[end] == 0x1b && end+1 == len(payload)) {
			if len(payload) <= 160 {
				p.partial = bytes.Clone(chunk)
			}
			return
		}
		if end <= 160 && (payload[end] == 7 || payload[end+1] == '\\') {
			p.status(string(payload[:end]), now)
		}
		chunk = payload[end:]
	}
}

func (p *terminalProgramStatus) status(fields string, now time.Time) {
	var app, state, kind string
	for pair := range strings.SplitSeq(fields, ":") {
		k, v, _ := strings.Cut(pair, "=")
		switch k {
		case "id":
			return // Child status does not replace the foreground turn.
		case "app":
			app = v
		case "state":
			state = v
		case "kind":
			kind = v
		}
	}
	if state == "clear" && app == "" {
		p.state = ""
		return
	}
	if app != "codex" {
		return
	}
	switch state {
	case "working":
		state = "running"
	case "blocked":
		state = "idle" // Waiting for input or authentication.
		if kind == "permission" {
			state = "approval"
		} else if kind == "" {
			state = "unknown"
		}
	case "done", "error", "idle":
		state = "idle"
	default:
		return
	}
	p.lastReport = now
	if state != p.state {
		p.state, p.since = state, now
	}
}

func (m *terminalManager) applyAwakeTerminals(snap *keepawake.Snapshot, bindings []awakeTerminalBinding, now time.Time) {
	if len(bindings) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range bindings {
		resolved := false
		for _, session := range m.sessions {
			session.mu.Lock()
			status := session.programStatus
			closed := session.closed
			session.mu.Unlock()
			if closed || status.id == "" || status.id != b.TerminalID || status.state == "" ||
				now.Sub(status.lastReport).Seconds() > b.ProcessAge {
				continue
			}
			// Identical reports can straddle a process restart in the same PTY.
			// The current process cannot have been waiting longer than its uptime.
			stateAge := min(now.Sub(status.since).Seconds(), b.ProcessAge)
			// The guest may already have persisted completion before the final
			// terminal update was delivered (or after it was lost).
			if b.IdleSince != nil && *b.IdleSince >= 0 && *b.IdleSince < stateAge {
				resolved = true
				break
			}
			snap.Tasks = slices.DeleteFunc(snap.Tasks, func(t keepawake.Task) bool { return t.ID == b.TaskID })
			switch status.state {
			case "unknown":
				snap.Unknown = true
			case "running", "approval":
				task := keepawake.Task{ID: b.TaskID, State: status.state}
				if task.State == "approval" {
					task.ID = awakeTaskID(b.TaskID, strconv.FormatInt(status.since.UnixNano(), 10))
					task.AgeSeconds = int64(stateAge)
				}
				snap.Tasks = append(snap.Tasks, task)
			}
			resolved = true
			break
		}
		if !resolved && b.Unknown {
			snap.Unknown = true
		}
	}
}
