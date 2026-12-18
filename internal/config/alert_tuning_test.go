package config

import (
	"testing"
	"time"
)

// REQ-HA-ALERTS-001.C3, REQ-HA-ALERTS-001.C1: the alert time and the length of
// the alert history are tuning values read strictly with defaults of 30 seconds
// and 20; the alert time is refused below the decision bound (the slowest route
// is one publisher tick) and accepted at it, one step either side judged as the
// reader counts, and a history length of zero is refused.
func TestAlertTimeAndHistoryLengthAreConfigured(t *testing.T) {
	tu := accepted(t, validFile).Tuning()
	if tu.AlertTime != 30*time.Second || tu.AlertHistoryLen != 20 {
		t.Fatalf("the defaults are %v and %d, want 30s and 20", tu.AlertTime, tu.AlertHistoryLen)
	}
	set := func(bound, alert string) string {
		return edit(t, "tuning:\n", "tuning:\n  decision_bound: "+bound+"\n  alert_time: "+alert+"\n")
	}
	if got := accepted(t, set("5s", "5s")).Tuning().AlertTime; got != 5*time.Second {
		t.Errorf("an alert time at the decision bound reads %v", got)
	}
	if got := accepted(t, set("5s", "5001ms")).Tuning().AlertTime; got != 5001*time.Millisecond {
		t.Errorf("an alert time a step over the bound reads %v", got)
	}
	refused(t, set("5s", "4999ms"), [2]string{"tuning.alert_time", "decision bound"})
	// a raised decision bound over the default alert time is refused too
	refused(t, edit(t, "tuning:\n", "tuning:\n  decision_bound: 31s\n"), [2]string{"tuning.decision_bound", "decision bound"})
	refused(t, edit(t, "tuning:\n", "tuning:\n  alert_history_len: 0\n"), [2]string{"tuning.alert_history_len", ""})
	refused(t, edit(t, "tuning:\n", "tuning:\n  alert_time: soon\n"), [2]string{"tuning.alert_time", ""})
	if got := accepted(t, edit(t, "tuning:\n", "tuning:\n  alert_history_len: 3\n")).Tuning().AlertHistoryLen; got != 3 {
		t.Errorf("a configured length reads %d", got)
	}
}

// REQ-HA-ALERTS-001.C1: the publisher's own tick, the slowest route to the view,
// is never over the configured alert time and is the decision bound when that is
// shorter; at the boundary (alert time equal to the bound) it is that value.
func TestThePublishIntervalNeverExceedsTheAlertTime(t *testing.T) {
	for _, c := range []struct{ bound, alert, want time.Duration }{
		{5 * time.Second, 30 * time.Second, 5 * time.Second},
		{5 * time.Second, 6 * time.Second, 5 * time.Second},
		{5 * time.Second, 5 * time.Second, 5 * time.Second},
		{10 * time.Second, 4 * time.Second, 4 * time.Second},
	} {
		tu := DefaultTuning()
		tu.DecisionBound, tu.AlertTime = c.bound, c.alert
		if got := tu.PublishInterval(); got != c.want || got > tu.AlertTime {
			t.Errorf("bound %v, alert %v: interval %v, want %v", c.bound, c.alert, got, c.want)
		}
	}
}
