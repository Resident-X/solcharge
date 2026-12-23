package ocpp_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// unbootedRunning is the rig with a charger that sends no boot by itself, its
// request for a boot answered as answer says (a status, or a reaction), its
// clock set by a heartbeat it sends, confirmed and running at 16 A.
func unbootedRunning(t *testing.T, answer func(cp *simcp.ChargePoint), ignored bool) (*rig, load.Passed) {
	t.Helper()
	r := newRig(t)
	r.use(r.newCP("wallbox", "", func(o *simcp.Options) { o.Unbooted = true }))
	answer(r.cp)
	if ignored {
		// The request is never answered: the establishment waits on it
		// until the call timeout, so the link settles only after it.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.cp.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the boot is asked for", func() bool { return slices.ContainsFunc(r.cp.Calls(), bootTrigger) })
		r.clk.Advance(r.inst.Tuning().CallTimeout)
		r.settle()
	} else {
		r.connect(r.cp)
	}
	r.advance(r.inst.Tuning().CallTimeout+5*time.Second, 5*time.Second)
	r.cp.Beat()
	r.settle()
	r.advance(10*time.Second, 5*time.Second)
	if rep := r.d.Report(); !rep.FailSafeConfirmed() {
		t.Fatalf("with its clock set by a heartbeat: %+v, want the fail-safe confirmed", rep)
	}
	p := r.pass(amps(16), core.BindingLatest)
	if p.Command().W != 16*volts {
		t.Fatalf("passed %+v (%s), want 16 A", p.Command(), p.Reason())
	}
	r.advance(5*time.Second, 5*time.Second)
	if a := r.cp.LimitA(); a != 16 {
		t.Fatalf("the charger runs at %v A, want 16", a)
	}
	return r, p
}

// REQ-LINK-ESTABLISHMENT-001.C3, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE:
// a boot the driver asked for, but whose request the charger refused, failed,
// never answered, or accepted without the boot arriving in time, is no longer
// waited on: a later boot the charger sends unasked is the charger
// restarting, a new establishment. Nothing above the floor is sent on the
// confirmation from before it, and the establishment runs again from the
// fail-safe.
func TestBootAfterUnansweredRequestIsNewEstablishment(t *testing.T) {
	for _, c := range []struct {
		name    string
		answer  func(cp *simcp.ChargePoint)
		ignored bool
	}{
		{"rejected", func(cp *simcp.ChargePoint) { cp.AnswerBootTrigger("Rejected") }, false},
		{"not implemented", func(cp *simcp.ChargePoint) { cp.AnswerBootTrigger("NotImplemented") }, false},
		{"call error", func(cp *simcp.ChargePoint) {
			cp.React(func(c simcp.Call) simcp.Reaction {
				if bootTrigger(c) {
					return simcp.Refuse
				}
				return simcp.Answer
			})
		}, false},
		{"never answered", func(cp *simcp.ChargePoint) {
			cp.React(func(c simcp.Call) simcp.Reaction {
				if bootTrigger(c) {
					return simcp.Ignore
				}
				return simcp.Answer
			})
		}, true},
		{"accepted, boot never sent", func(cp *simcp.ChargePoint) { cp.AnswerBootTrigger("Accepted") }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, p := unbootedRunning(t, c.answer, c.ignored)
			before := r.d.Report()
			k := len(r.cp.Calls())
			r.cp.RefuseProfiles(true) // the restarted charger refuses its fail-safe
			r.cp.Reboot()
			r.settle()
			after := r.d.Report()
			if !after.Link.After(before.Link) || after.FailSafeConfirmed() {
				t.Fatalf("after an unasked boot: %+v, before %+v; want a new, unconfirmed establishment", after, before)
			}
			if got := actions(r.cp, k); len(got) == 0 || got[0] != ocppj.SetChargingProfile {
				t.Errorf("the calls after the boot: %v, want the establishment again from the fail-safe", got)
			}
			if err := r.d.Send(p); !errors.Is(err, load.ErrStaleLink) {
				t.Errorf("the command passed before the boot is sent again: %v", err)
			}
			if q := r.pass(amps(16), core.BindingLatest); q.Command().W > floorA*volts {
				t.Errorf("after the boot: passed %+v (%s), want no more than the floor", q.Command(), q.Reason())
			}
			r.advance(r.inst.Tuning().CallTimeout+5*time.Second, 5*time.Second)
			noneAboveFloor(t, r, k, "after the unasked boot")
		})
	}
}

// OBL-USABILITY-001.C1: a charger whose clock has not been set, and whose
// timestamps agree with the system's, is unconfirmed with no mismatch observed,
// so the person is told of no clock; the log keeps the cause.
func TestAClockNotYetSetIsNotCalledMismatched(t *testing.T) {
	r := newRig(t)
	r.use(r.newCP("wallbox", "", func(o *simcp.Options) { o.Unbooted = true }))
	r.cp.AnswerBootTrigger("Rejected")
	r.connect(r.cp)
	r.advance(r.inst.Loads()[0].FailSafeConfirmTime+5*time.Second, 5*time.Second)
	told := false
	for _, c := range r.d.Report().Conditions {
		if c.Kind != load.FailSafeUnconfirmed {
			continue
		}
		told = true
		if !strings.Contains(c.Cause, "clock has not been set") || c.Words != "" {
			t.Errorf("the condition is %+v", c)
		}
	}
	if !told {
		t.Errorf("not reported unconfirmed: %+v", r.d.Report())
	}
}

// REQ-LINK-ESTABLISHMENT-001.C3: the boot the driver asked for, arriving
// while it waits on it, answers the request: it is no new establishment.
func TestAskedBootIsNoNewEstablishment(t *testing.T) {
	r := newRig(t)
	r.use(r.newCP("wallbox", "", func(o *simcp.Options) { o.Unbooted = true }))
	r.connect(r.cp)
	r.advance(10*time.Second, 5*time.Second)
	rep := r.d.Report()
	if !rep.FailSafeConfirmed() {
		t.Fatalf("with the boot it asked for answered: %+v, want the fail-safe confirmed", rep)
	}
	n := 0
	for _, a := range actions(r.cp, 0) {
		if a == ocppj.GetConfiguration {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the establishment ran %d times, want once: %v", n, actions(r.cp, 0))
	}
}

// bootTrigger reports whether c asks the charger for a boot notification.
func bootTrigger(c simcp.Call) bool {
	return c.Action == ocppj.TriggerMessage && strings.Contains(string(c.Payload), ocppj.BootNotification)
}

// REQ-LINK-ESTABLISHMENT-001.C3, OBL-SAFETY-001.C7: a charger that boots as
// the first frame on a fresh link has restarted as far as the driver can tell,
// whichever of the two ends is scheduled first: the link has a new
// establishment (its time renewed once, the clock not having moved), its
// fail-safe is unconfirmed until the charger accepts it, and until then the
// command gate passes no more than the floor.
func TestBootAsFirstFrameIsNewEstablishment(t *testing.T) {
	r := newRig(t)
	r.use(r.newCP("wallbox", ""))
	r.cp.RefuseProfiles(true) // the charger will not take its fail-safe
	start := r.clk.Now()
	r.connect(r.cp)
	rep := r.d.Report()
	if want := start.Add(time.Nanosecond); !rep.Link.Equal(want) {
		t.Errorf("the link's establishment time is %v, want %v: the boot that was the first frame renewed it", rep.Link, want)
	}
	if rep.FailSafeConfirmed() {
		t.Errorf("with the fail-safe refused: %+v, want it unconfirmed", rep)
	}
	if q := r.pass(amps(16), core.BindingLatest); q.Command().W > floorA*volts {
		t.Errorf("passed %+v (%s) before the fail-safe was confirmed, want no more than the floor", q.Command(), q.Reason())
	}
	r.cp.RefuseProfiles(false)
	r.advance(r.inst.Tuning().CallTimeout+30*time.Second, 5*time.Second)
	if rep := r.d.Report(); !rep.FailSafeConfirmed() {
		t.Fatalf("once the charger accepts it: %+v, want the fail-safe confirmed", rep)
	}
	if q := r.pass(amps(16), core.BindingLatest); q.Command().W != 16*volts {
		t.Errorf("once confirmed: passed %+v (%s), want 16 A", q.Command(), q.Reason())
	}
}
