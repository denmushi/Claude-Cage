package keepawake

import (
	"errors"
	"regexp"
	"time"
)

// Snapshot contains only VM boot identity and anonymous activity metadata.
type Snapshot struct {
	BootID  string `json:"bootId"`
	Unknown bool   `json:"unknown"`
	Tasks   []Task `json:"tasks"`
}

type Task struct {
	ID         string `json:"id"`
	State      string `json:"state"`
	AgeSeconds int64  `json:"ageSeconds,omitempty"`
}

type Decision struct {
	Reason    string
	ExpiresAt time.Time
	Hold      bool
}

const (
	activityLease = 90 * time.Second
	approvalGrace = 10 * time.Minute
	cooldown      = time.Minute
)

var bootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
var taskIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type taskLease struct {
	state         string
	confirmedAt   time.Time
	expiresAt     time.Time
	approvalUntil time.Time
}

// AgentPolicy belongs to one local environment. Its owner serializes samples
// and resets it when the environment stops or protection is suspended.
type AgentPolicy struct {
	bootID        string
	lastSample    time.Time
	unknown       bool
	leases        map[string]taskLease
	cooldownUntil time.Time
}

func (p *AgentPolicy) Reset() { *p = AgentPolicy{} }

// Unavailable does not renew existing protection. A lease can survive a short
// sampling interruption, but the deadline continues to run on the host.
func (p *AgentPolicy) Unavailable() {
	p.unknown = true
	p.lastSample = time.Time{}
}

// Observe replaces the last complete snapshot. A partial snapshot renews only
// the tasks it could positively identify.
func (p *AgentPolicy) Observe(now time.Time, snap Snapshot) error {
	if !bootIDPattern.MatchString(snap.BootID) || snap.Tasks == nil {
		p.Unavailable()
		return errors.New("invalid activity snapshot")
	}
	leases := make(map[string]taskLease, len(snap.Tasks))
	for _, task := range snap.Tasks {
		_, duplicate := leases[task.ID]
		if !taskIDPattern.MatchString(task.ID) || duplicate ||
			(task.State != "running" && task.State != "approval") || task.AgeSeconds < 0 {
			p.Unavailable()
			return errors.New("invalid activity task")
		}
		lease := taskLease{state: task.State, confirmedAt: now, expiresAt: now.Add(activityLease)}
		if task.State == "approval" {
			age := time.Duration(min(task.AgeSeconds, int64(approvalGrace/time.Second))) * time.Second
			lease.approvalUntil = now.Add(approvalGrace - age)
			// Duplicate reports (including reconnects) cannot restart the grace period.
			if old := p.leases[task.ID]; p.bootID == snap.BootID && old.state == "approval" && old.approvalUntil.Before(lease.approvalUntil) {
				lease.approvalUntil = old.approvalUntil
			}
			if lease.approvalUntil.Before(lease.expiresAt) {
				lease.expiresAt = lease.approvalUntil
			}
		}
		leases[task.ID] = lease
	}

	if p.bootID != snap.BootID {
		p.Reset()
		p.bootID = snap.BootID
	}
	for id, old := range p.leases {
		if !now.Before(old.expiresAt) {
			continue
		}
		if snap.Unknown {
			if _, seen := leases[id]; !seen {
				leases[id] = old
			}
		} else if len(snap.Tasks) == 0 {
			p.cooldownUntil = now.Add(cooldown)
			break
		}
	}
	if len(snap.Tasks) > 0 {
		p.cooldownUntil = time.Time{}
	}
	p.lastSample, p.unknown, p.leases = now, snap.Unknown, leases
	return nil
}

// Decision must also be evaluated at ExpiresAt when no samples arrive.
func (p *AgentPolicy) Decision(now time.Time) Decision {
	var running, approval, unconfirmed time.Time
	awaitingApproval := false
	for _, lease := range p.leases {
		if !now.Before(lease.expiresAt) {
			if lease.state == "approval" && lease.confirmedAt.Equal(p.lastSample) && now.Before(p.lastSample.Add(activityLease)) {
				awaitingApproval = true
			}
			continue
		}
		until := &running
		switch {
		case p.lastSample.IsZero() || !lease.confirmedAt.Equal(p.lastSample):
			until = &unconfirmed
		case lease.state == "approval":
			until = &approval
		}
		if until.Before(lease.expiresAt) {
			*until = lease.expiresAt
		}
	}
	switch {
	case !running.IsZero():
		return Decision{"running", running, true}
	case !approval.IsZero():
		return Decision{"approval", approval, true}
	case !unconfirmed.IsZero():
		return Decision{"unknown", unconfirmed, true}
	case now.Before(p.cooldownUntil):
		return Decision{"cooldown", p.cooldownUntil, true}
	case awaitingApproval:
		return Decision{Reason: "approval"}
	case p.unknown || p.lastSample.IsZero() || !now.Before(p.lastSample.Add(activityLease)):
		return Decision{Reason: "unknown"}
	default:
		return Decision{Reason: "idle"}
	}
}
