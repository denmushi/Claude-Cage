package keepawake

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

const (
	bootOne = "c2204589-f95e-4f93-bbba-7c61c5cb3f21"
	bootTwo = "fa384367-f63f-49a2-92c6-0268fb0cfb2e"
	taskA   = "8fa3478fa1c4b95db386fac0bf340014"
	taskB   = "58e0c535c89149a78f2b4650cb51f7d2"
)

type policyCheck struct {
	*testing.T
	p     AgentPolicy
	start time.Time
}

func (c *policyCheck) at(seconds int) time.Time {
	return c.start.Add(time.Duration(seconds) * time.Second)
}

func (c *policyCheck) sample(seconds int, unknown bool, tasks ...Task) {
	c.Helper()
	if tasks == nil {
		tasks = []Task{}
	}
	if err := c.p.Observe(c.at(seconds), Snapshot{BootID: bootOne, Unknown: unknown, Tasks: tasks}); err != nil {
		c.Fatal(err)
	}
}

func (c *policyCheck) want(seconds int, reason string, expiry int) {
	c.Helper()
	want := Decision{Reason: reason}
	if expiry > 0 {
		want.Hold = true
		want.ExpiresAt = c.at(expiry)
	}
	got := c.p.Decision(c.at(seconds))
	if got != want {
		c.Fatalf("at +%ds got %+v, want %+v", seconds, got, want)
	}
}

func TestLastConcurrentActivityStartsOneCooldown(t *testing.T) {
	c := policyCheck{T: t, start: time.Now()}
	first, second := Task{ID: taskA, State: "running"}, Task{ID: taskB, State: "running"}
	c.sample(0, false, first, second)
	c.sample(5, false, second)
	c.want(5, "running", 95)
	c.sample(10, false)
	c.want(10, "cooldown", 70)
	c.sample(35, false)
	c.want(69, "cooldown", 70)
	c.want(70, "idle", 0)
	c.sample(71, false, first)
	c.want(71, "running", 161)
}

func TestApprovalRespectsOriginalDeadlineAndIndependentWork(t *testing.T) {
	c := policyCheck{T: t, start: time.Now()}
	approval := Task{ID: taskA, State: "approval", AgeSeconds: 545}
	work := Task{ID: taskB, State: "running"}
	c.sample(0, false, approval)
	c.want(0, "approval", 55)
	c.p.Unavailable()
	c.want(10, "unknown", 55)
	approval.AgeSeconds = 0 // A duplicate must not restart the original deadline.
	c.sample(30, false, approval, work)
	c.want(30, "running", 120)
	c.sample(45, false, approval)
	c.want(45, "approval", 55)
	c.want(55, "approval", 0)
	c.sample(65, false, approval)
	c.want(65, "approval", 0)
	c.sample(70, false, Task{ID: taskA, State: "running"})
	c.want(70, "running", 160)
}

func TestApprovalNeedsFreshObservationEvenDuringTenMinuteGrace(t *testing.T) {
	c := policyCheck{T: t, start: time.Now()}
	c.sample(0, false, Task{ID: taskA, State: "approval", AgeSeconds: 2})
	c.want(0, "approval", 90)
	c.p.Unavailable()
	c.want(89, "unknown", 90)
	c.want(90, "unknown", 0)
	c.sample(100, false, Task{ID: taskA, State: "approval", AgeSeconds: math.MaxInt64})
	c.want(100, "approval", 0)
}

func TestPartialSnapshotDoesNotRenewUnobservedWork(t *testing.T) {
	c := policyCheck{T: t, start: time.Now()}
	work := Task{ID: taskA, State: "running"}
	c.sample(0, false, work)
	c.sample(30, true, Task{ID: taskB, State: "approval", AgeSeconds: 585})
	c.want(30, "approval", 45)
	c.want(45, "unknown", 90)
	c.sample(70, true)
	c.want(89, "unknown", 90)
	c.want(90, "unknown", 0)
	c.sample(120, false)
	c.want(120, "idle", 0)
}

func TestRebootAndExplicitResetReleaseImmediately(t *testing.T) {
	c := policyCheck{T: t, start: time.Now()}
	c.sample(0, false, Task{ID: taskA, State: "running"})
	if err := c.p.Observe(c.at(1), Snapshot{BootID: bootTwo, Tasks: []Task{}}); err != nil {
		t.Fatal(err)
	}
	c.want(1, "idle", 0)
	c.sample(2, false, Task{ID: taskA, State: "running"})
	c.sample(3, false)
	c.want(3, "cooldown", 63)
	c.p.Reset()
	c.want(3, "unknown", 0)
}

func TestIncompleteOrInvalidSnapshotCannotRenew(t *testing.T) {
	c := policyCheck{T: t, start: time.Now()}
	payload := []byte(`{"bootId":"c2204589-f95e-4f93-bbba-7c61c5cb3f21","tasks":[{"id":"8fa3478fa1c4b95db386fac0bf340014","state":"running"}]}`)
	var snap Snapshot
	if err := json.Unmarshal(payload, &snap); err != nil {
		t.Fatal(err)
	}
	if err := c.p.Observe(c.at(0), snap); err != nil {
		t.Fatal(err)
	}
	snap.Tasks = append(snap.Tasks, snap.Tasks[0])
	if err := c.p.Observe(c.at(80), snap); err == nil {
		t.Fatal("accepted conflicting snapshot")
	}
	c.want(89, "unknown", 90)
	c.want(90, "unknown", 0)
	snap.Tasks = nil
	if err := c.p.Observe(c.at(100), snap); err == nil {
		t.Fatal("treated missing tasks as idle")
	}
}
