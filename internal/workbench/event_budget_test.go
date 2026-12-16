package workbench

import (
	"testing"
	"time"
)

func TestEventBudgetAdmitsItsLimitInEachWindow(t *testing.T) {
	var budget eventBudget
	now := time.Unix(1_800_000_000, 0)
	for i := 1; i <= 3; i++ {
		if !budget.admit(3, time.Minute, now) {
			t.Fatalf("event %d of 3 was refused", i)
		}
	}
	if budget.admit(3, time.Minute, now) || budget.admit(3, time.Minute, now.Add(time.Minute)) {
		t.Fatal("a fourth event was admitted within the window")
	}
	// Refused events do not extend the window.
	if !budget.admit(3, time.Minute, now.Add(time.Minute+time.Nanosecond)) {
		t.Fatal("the next window did not start")
	}
}
