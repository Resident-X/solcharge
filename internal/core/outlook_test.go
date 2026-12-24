package core_test

import (
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

// DEC-PREVIEW-START-PROMISE-FROM-EVERY-HOLD, OBL-USABILITY-001.C3: over every
// combination of the inputs that hold an off load's forced run, the outlook's
// not-before time is no earlier than any timed hold that applies, it says
// never where a hold with no end applies, and it carries every condition that
// has to clear.
func TestEveryCombinationOfHoldsGivesOneOutlook(t *testing.T) {
	now := coretest.T0
	cfg := coretest.Cfg
	cfg.Load.Protections.MinOff = time.Hour
	cfg.RetryCount = 3
	const (
		lost = 1 << iota
		fault
		away
		check
		noPass
		stale
		unconfirmed
		minOff
		selfStopped
		spent
		satisfied
		noRoom
		all
	)
	for _, interval := range []time.Duration{time.Minute, 3 * time.Hour} {
		cfg.RetryInterval = interval
		for n := range all {
			has := func(bit int) bool { return n&bit != 0 }
			prev := core.State{Protect: protect.State{Known: true}}
			if has(minOff) {
				prev.Protect.StoppedAt = now.Add(-10 * time.Minute)
			}
			if has(selfStopped) {
				prev.SelfStopped, prev.RetriedAt, prev.Retries = true, now, 1
				if has(spent) {
					prev.Retries = cfg.RetryCount
				}
			}
			room := 8000.0
			if has(noRoom) {
				room = 100
			}
			in := forced(now, prev, 3000, room)
			if has(lost) {
				in.LastReport = now.Add(-cfg.LossBound)
			}
			in.Fault, in.Available = has(fault), !has(away)
			in.UnderCheck, in.Uncommissioned, in.Satisfied = has(check), has(noPass), has(satisfied)
			if has(stale) {
				in.Site.Grid.Received = now.Add(-2 * time.Minute)
			}
			in.FailSafeConfirmed = !has(unconfirmed)
			run := cfg.ForcedRunNow(in, prev, now)
			o := run.Hold.Outlook()

			var latest time.Time
			later := func(at time.Time) {
				if at.After(latest) {
					latest = at
				}
			}
			if has(minOff) {
				later(prev.Protect.StoppedAt.Add(time.Hour))
			}
			waits := has(selfStopped) && !has(spent)
			if waits && now.Add(interval).After(now) {
				later(now.Add(interval))
			}
			// The load is off, so no wait or satisfied report leaves it a
			// level, whatever another hold would (an unconfirmed fail-safe).
			if (!latest.IsZero() || has(satisfied) && !has(lost)) && run.Hold.LevelW != 0 {
				t.Fatalf("interval %v, inputs %012b: an off load is held at %v W (%+v)", interval, n, run.Hold.LevelW, run.Hold)
			}
			if o.NotBefore.Before(latest) {
				t.Fatalf("interval %v, inputs %012b: not before %v, want %v or later (%+v)", interval, n, o.NotBefore, latest, run.Hold)
			}
			if never := has(selfStopped) && has(spent) || has(noPass) && !has(check); never && !o.Never {
				t.Fatalf("interval %v, inputs %012b: not never (%+v)", interval, n, run.Hold)
			}
			// Each cause is named before a later one that hides it, as the
			// load is then not judged for it: a lost load's readings, and a
			// fault's or an unavailability's behind the loss.
			want := map[core.Clearing]bool{
				core.ClearsOnReport:    has(lost),
				core.ClearsOnFaultGone: has(fault) && !has(lost),
				core.ClearsOnAvailable: has(away) && !has(lost) && !has(fault),
				core.ClearsOnCheckEnd:  has(check),
				core.ClearsOnPass:      has(noPass) && !has(check),
				// A lost load's readings are old because it is lost.
				core.ClearsOnMeasurement: has(stale) && !has(lost),
				core.ClearsOnRestart:     waits,
				core.ClearsOnNoRestart:   has(selfStopped) && has(spent),
				core.ClearsOnDemand:      has(satisfied) && !has(lost),
				core.ClearsOnRoom:        has(noRoom) && (run.Hold.Holds() || has(minOff)),
			}
			for c, applies := range want {
				if applies && !slices.Contains(o.Clears, c) {
					t.Fatalf("interval %v, inputs %012b: condition %d is not carried: %v (%+v)", interval, n, c, o.Clears, run.Hold)
				}
			}
			if has(unconfirmed) && !has(lost) && !has(noRoom) && !slices.Contains(o.Clears, core.ClearsOnFailSafe) {
				t.Fatalf("interval %v, inputs %012b: the fail-safe is not carried: %v (%+v)", interval, n, o.Clears, run.Hold)
			}
		}
	}
}

// DEC-PREVIEW-START-PROMISE-FROM-EVERY-HOLD, OBL-USABILITY-001.C3: a stop's
// time comes from the protection that delays it, a lost load's too, and a
// running load held for another reason keeps that protection.
func TestAStopTimeIsKeptUnderOtherHolds(t *testing.T) {
	now := coretest.T0
	cfg := coretest.Cfg
	cfg.Load.Protections.MinOn = time.Hour
	prev := core.State{Command: core.Level(2000), Protect: protect.State{Known: true, Running: true, StartedAt: now}}
	ends := now.Add(time.Hour)
	stop := forced(now, prev, 0, 8000)
	stop.Request = core.Request{Kind: core.RequestStop, EndsAt: now.Add(2 * time.Hour)}
	for _, lost := range []bool{false, true} {
		in := stop
		if lost {
			in.LastReport = now.Add(-cfg.LossBound)
		}
		if o := cfg.StopNow(in, prev, now).Outlook(); !o.NotBefore.Equal(ends) {
			t.Errorf("lost %t: a stop is not before %v, want %v", lost, o.NotBefore, ends)
		}
	}
	old := forced(now, prev, 3000, 100)
	old.Site.Grid.Received = now.Add(-2 * time.Minute)
	if h := cfg.ForcedRunNow(old, prev, now).Hold; !h.Stopping || !h.Outlook().NotBefore.Equal(ends) {
		t.Errorf("a stale reading with no room holds %+v, want the stop delayed until %v", h, ends)
	}
}
