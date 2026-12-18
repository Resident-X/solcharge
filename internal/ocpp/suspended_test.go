package ocpp_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// suspendedAt is the rig with the charger running at a amps, offered offerA
// amps, then suspended by the vehicle drawing leakA amps, settled.
func suspendedAt(t *testing.T, offerA, leakA float64) *rig {
	t.Helper()
	r := newRig(t)
	r.running(10)
	r.pass(amps(offerA), core.BindingLatest)
	r.cp.SetSuspendedDraw(leakA)
	r.cp.Suspend(true)
	r.advance(10*time.Second, 5*time.Second)
	if got := r.cp.Status(); got != "SuspendedEV" {
		t.Fatalf("the charger reports %q, want SuspendedEV", got)
	}
	return r
}

// toleranceA is the configured tolerance in amps, the tuning record's default.
const toleranceA = 1.5

// REQ-SELF-STOPPED-LOAD-001.C1: a vehicle the charger reports suspended whose
// fresh draw is at or below the configured tolerance, with power on offer, is
// reported satisfied; the tolerance edge counts as no draw and one step above
// it as drawing, by the one drawing rule.
func TestSuspendedVehicleIsSatisfiedByTheConfiguredTolerance(t *testing.T) {
	for _, c := range []struct {
		name   string
		leakA  float64
		wantOK bool
	}{
		{"positive: no draw", 0, true},
		{"boundary: a step below the tolerance", toleranceA - 0.1, true},
		{"boundary: exactly the tolerance", toleranceA, true},
		{"boundary: a step above the tolerance", toleranceA + 0.1, false},
		{"near-miss: well above the tolerance", 6, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := suspendedAt(t, 10, c.leakA)
			if got := r.d.Report().Satisfied; got != c.wantOK {
				t.Errorf("a suspended vehicle drawing %v A: satisfied %v, want %v (%+v)", c.leakA, got, c.wantOK, r.d.Report())
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1: satisfied only while power is on offer: the
// limit last sent at or above the floor. At the floor it is satisfied; a pause
// (no offer) is not, so a charger suspended while offered nothing is never
// stuck out of the allocation.
func TestSuspendedVehicleIsSatisfiedOnlyWhilePowerIsOnOffer(t *testing.T) {
	for _, c := range []struct {
		name   string
		offerA float64
		want   bool
	}{
		{"boundary: offered exactly the floor", floorA, true},
		{"near-miss: offered nothing", 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := suspendedAt(t, c.offerA, 0)
			if got := r.d.Report().Satisfied; got != c.want {
				t.Errorf("offered %v A: satisfied %v, want %v", c.offerA, got, c.want)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1, DEF-STALE-MEASUREMENT: a missing, non-numeric or
// out-of-range draw, an unplugged vehicle, a fault and a vehicle that reports
// charging at no draw are never satisfied.
func TestSuspendedVehicleIsNotSatisfiedOnUnreliableOrOtherStates(t *testing.T) {
	t.Run("a draw outside the plausible range", func(t *testing.T) {
		r := suspendedAt(t, 10, 0)
		r.cp.SetImplausible(simcp.OutOfRange)
		r.advance(10*time.Second, 5*time.Second)
		if r.d.Report().Satisfied {
			t.Error("an implausible draw was taken as satisfied")
		}
	})
	t.Run("a draw that is no number, once its last reading has aged out", func(t *testing.T) {
		r := suspendedAt(t, 10, 0)
		r.cp.SetImplausible(simcp.NonNumeric)
		r.advance(40*time.Second, 5*time.Second)
		if r.d.Report().Satisfied {
			t.Error("a stale draw was taken as satisfied")
		}
	})
	t.Run("unplugged", func(t *testing.T) {
		r := suspendedAt(t, 10, 0)
		r.cp.Plug(false)
		r.advance(10*time.Second, 5*time.Second)
		if rep := r.d.Report(); rep.Satisfied || rep.Available {
			t.Errorf("an unplugged vehicle: %+v, want unavailable and not satisfied", rep)
		}
	})
	t.Run("faulted", func(t *testing.T) {
		r := suspendedAt(t, 10, 0)
		r.cp.SetFault(true)
		r.advance(10*time.Second, 5*time.Second)
		if rep := r.d.Report(); rep.Satisfied || !rep.Fault {
			t.Errorf("a faulted charger: %+v, want a fault and not satisfied", rep)
		}
	})
	t.Run("no report before the link has one", func(t *testing.T) {
		r := newRig(t)
		if r.d.Report().Satisfied {
			t.Error("a charger that has not connected was taken as satisfied")
		}
	})
	t.Run("charging at no draw is not suspended", func(t *testing.T) {
		r := newRig(t)
		r.running(10)
		r.pass(amps(10), core.BindingLatest)
		if rep := r.d.Report(); rep.Satisfied {
			t.Errorf("a vehicle charging at its offer: %+v, want not satisfied", rep)
		}
	})
}

// REQ-SELF-STOPPED-LOAD-001.C1: a suspended vehicle that resumes by itself is
// no longer satisfied at the first report with its draw above the tolerance or
// a status that is no longer suspended; the system never states it is full.
func TestSuspendedVehicleThatResumesIsNoLongerSatisfied(t *testing.T) {
	r := suspendedAt(t, 10, 0)
	if !r.d.Report().Satisfied {
		t.Fatal("not satisfied while suspended at no draw")
	}
	r.cp.Suspend(false)
	r.advance(10*time.Second, 5*time.Second)
	rep := r.d.Report()
	if rep.Satisfied || rep.Draw.Value <= toleranceA*volts {
		t.Errorf("after the vehicle resumed: %+v, want it drawing and not satisfied", rep)
	}
	for _, c := range rep.Conditions {
		if strings.Contains(strings.ToLower(c.Cause), "full") {
			t.Errorf("a condition says full: %+v", c)
		}
	}
}

// resumesAndAlerts counts, over the decisions from k on, the resumes sent, the
// decisions that show the load not responding or faulted, and those that show
// it idle.
func resumesAndAlerts(ds *decisions, k int) (resumes, notResponding, faulted, idle int) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	for _, d := range ds.all[k:] {
		if d.Resume {
			resumes++
		}
		if d.Conditions.NotResponding {
			notResponding++
		}
		if d.Conditions.Fault {
			faulted++
		}
		if d.Conditions.Idle {
			idle++
		}
	}
	return
}

// REQ-SELF-STOPPED-LOAD-001.C1: through the whole control loop on the shipped
// charger path, a vehicle that suspends by itself at no draw is shown idle for
// longer than several retry intervals and is never sent a resume, never shown
// as not responding and never faulted; the near-miss, a suspended vehicle still
// drawing above the tolerance, is not idle.
func TestSuspendedVehicleIsIdleNotNotResponding(t *testing.T) {
	t.Run("positive: suspended at no draw", func(t *testing.T) {
		r, ds := loopRunning(t)
		k := len(ds.all)
		r.cp.Suspend(true)
		r.advance(16*time.Minute, 5*time.Second)
		resumes, notResponding, faulted, idle := resumesAndAlerts(ds, k)
		if resumes != 0 || notResponding != 0 || faulted != 0 {
			t.Errorf("a suspended vehicle at no draw: %d resumes, %d not responding, %d faulted decisions, want none", resumes, notResponding, faulted)
		}
		if idle == 0 || !ds.last().Conditions.Idle {
			t.Errorf("a suspended vehicle was never shown idle (%d decisions): %+v", idle, ds.last())
		}
		if strings.Contains(strings.ToLower(ds.last().Reason), "full") {
			t.Errorf("the reason says the vehicle is full: %q", ds.last().Reason)
		}
	})
	t.Run("near-miss: suspended but still drawing above the tolerance", func(t *testing.T) {
		r, ds := loopRunning(t)
		k := len(ds.all)
		r.cp.SetSuspendedDraw(toleranceA + 0.1)
		r.cp.Suspend(true)
		r.advance(2*time.Minute, 5*time.Second)
		if _, _, _, idle := resumesAndAlerts(ds, k); idle != 0 {
			t.Errorf("a vehicle drawing above the tolerance was shown idle in %d decisions", idle)
		}
	})
}

// REQ-SELF-STOPPED-LOAD-001.C1: a suspended vehicle that picks up by itself is
// running again without any action: it is no longer idle at the next decision,
// never shown as not responding.
func TestSuspendedVehicleThatPicksUpIsNotIdle(t *testing.T) {
	r, ds := loopRunning(t)
	r.cp.Suspend(true)
	r.advance(6*time.Minute, 5*time.Second)
	if !ds.last().Conditions.Idle {
		t.Fatalf("the suspended vehicle is not idle: %+v", ds.last())
	}
	k := len(ds.all)
	r.cp.Suspend(false)
	r.advance(30*time.Second, 5*time.Second)
	_, notResponding, _, _ := resumesAndAlerts(ds, k)
	if ds.last().Conditions.Idle || r.cp.DrawW(time.Time{}) <= toleranceA*volts {
		t.Errorf("after it picked up: idle %v, draw %v W", ds.last().Conditions.Idle, r.cp.DrawW(time.Time{}))
	}
	if notResponding != 0 {
		t.Errorf("a vehicle that picked up by itself was shown not responding in %d decisions", notResponding)
	}
}

// responseTime is the charger's declared response time, the device type's own.
const responseTime = 10 * time.Second

// REQ-SELF-STOPPED-LOAD-001.C1: the response-time wait is the core's, so a
// suspended vehicle at no draw is satisfied from the first fresh report
// whenever it arrives against the response time of the command in force: one
// step before it, exactly at it, and one step after it. At each the load is
// shown idle at every decision, never sent a resume and never shown not
// responding.
func TestSuspendedVehicleIsSatisfiedAtTheResponseTimeBoundary(t *testing.T) {
	for _, c := range []struct {
		name  string
		delay time.Duration // the charger's connection, after the loop begins, which sets its report phase
		want  time.Duration // the first suspended report, relative to the response time of the command in force
	}{
		{"boundary: a step before the response time", 4 * time.Second, -time.Second},
		{"boundary: exactly the response time", 5 * time.Second, 0},
		{"boundary: a step after the response time", 6 * time.Second, time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			l, ds := r.newLoop()
			l.Start()
			t.Cleanup(l.Stop)
			r.advance(c.delay, time.Second)
			r.connect(r.cp)
			r.advance(4*time.Minute-c.delay, time.Second)
			r.site.SetSolar(simsite.Constant(4000)) // the loop sends a new limit at its next decision
			k := len(r.cp.Calls())
			var sentAt time.Time
			for i := 0; i < 60 && sentAt.IsZero(); i++ {
				r.advance(time.Second, time.Second)
				for _, call := range r.cp.Calls()[k:] {
					if call.Action == "SetChargingProfile" && strings.Contains(string(call.Payload), `"chargingProfileId":2`) {
						sentAt = call.At
					}
				}
			}
			if sentAt.IsZero() {
				t.Fatal("the loop never sent a new limit")
			}
			// suspended just before the report that is to be the first of it
			for r.clk.Now().Before(sentAt.Add(responseTime + c.want - 3*time.Second)) {
				r.advance(time.Second, time.Second)
			}
			r.cp.SetSuspendedDraw(0)
			r.cp.Suspend(true)
			from := len(ds.all)
			var first time.Time
			for i := 0; i < 40 && first.IsZero(); i++ {
				r.advance(time.Second, time.Second)
				if rep := r.d.Report(); rep.Draw.Value <= toleranceA*volts && rep.Draw.Received.After(sentAt) {
					first = rep.Draw.Received
				}
			}
			if first.IsZero() {
				t.Fatal("no fresh report of the suspended vehicle arrived")
			}
			if got := first.Sub(sentAt) - responseTime; got != c.want {
				t.Fatalf("the first suspended report arrived %v from the response time, want %v: the rig's phases moved", got, c.want)
			}
			seen := len(ds.all)
			r.advance(30*time.Second, time.Second) // the decisions that follow it
			if !r.d.Report().Satisfied {
				t.Errorf("not satisfied on a fresh suspended report at no draw: %+v", r.d.Report())
			}
			resumes, notResponding, faulted, _ := resumesAndAlerts(ds, from)
			if resumes != 0 || notResponding != 0 || faulted != 0 {
				t.Errorf("%d resumes, %d not responding, %d faulted decisions, want none", resumes, notResponding, faulted)
			}
			ds.mu.Lock()
			defer ds.mu.Unlock()
			if len(ds.all) == seen {
				t.Fatal("no decision followed the report")
			}
			for i, d := range ds.all[seen:] {
				if !d.Conditions.Idle {
					t.Errorf("decision %d after the report is not idle: %+v", i, d)
				}
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1, DEF-STALE-MEASUREMENT: the suspended vehicle's
// draw counts while it is fresh: a step before its configured freshness it is
// satisfied, and at the freshness, which is stale, and a step past it, it is
// not.
func TestSuspendedVehicleIsSatisfiedOnlyWhileItsDrawIsFresh(t *testing.T) {
	const freshness = 30 * time.Second
	for _, c := range []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"positive: a fresh draw", time.Second, true},
		{"boundary: a step before the freshness", freshness - time.Second, true},
		{"boundary: exactly the freshness", freshness, false},
		{"boundary: a step past the freshness", freshness + time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := suspendedAt(t, 10, 0)
			// the draw stops arriving: its last reading is the one it is aged from
			r.cp.SetImplausible(simcp.NonNumeric)
			last := r.d.Report().Draw.Received
			if !r.d.Report().Satisfied {
				t.Fatal("not satisfied before the draw stopped arriving")
			}
			for r.clk.Now().Sub(last) < c.age {
				r.advance(time.Second, time.Second)
			}
			if got := r.clk.Now().Sub(last); got != c.age {
				t.Fatalf("the draw is %v old, want %v", got, c.age)
			}
			if got := r.d.Report().Satisfied; got != c.want {
				t.Errorf("a suspended vehicle whose draw is %v old: satisfied %v, want %v", c.age, got, c.want)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1: satisfied rests on the whole of what the
// charger reported on this link and was sent on it: a link that has been sent
// no limit, a limit sent below the floor, a draw above the tolerance and a new
// link that has not yet been offered power are never satisfied.
func TestSuspendedVehicleIsNotSatisfiedWithoutWhatItRestsOn(t *testing.T) {
	t.Run("a link that has seen it suspended at no draw but been sent no limit", func(t *testing.T) {
		r := newRig(t)
		r.connect(r.cp)
		r.cp.Suspend(true)
		r.advance(20*time.Second, 5*time.Second)
		if got := r.cp.Status(); got != "SuspendedEV" {
			t.Fatalf("the charger reports %q, want SuspendedEV", got)
		}
		if rep := r.d.Report(); rep.Satisfied || rep.Draw.Value > toleranceA*volts {
			t.Errorf("%+v, want a fresh draw at or below the tolerance and not satisfied, no power having been offered", rep)
		}
	})
	t.Run("a limit sent a step below the floor", func(t *testing.T) {
		r := newRig(t)
		r.running(10)
		r.pass(amps(floorA-0.5), core.BindingLatest)
		r.cp.SetSuspendedDraw(0)
		r.cp.Suspend(true)
		r.advance(10*time.Second, 5*time.Second)
		if got := r.cp.Status(); got != "SuspendedEV" {
			t.Fatalf("the charger reports %q, want SuspendedEV", got)
		}
		if r.d.Report().Satisfied {
			t.Errorf("satisfied with the last limit sent below the %v A floor (%v A)", floorA, r.cp.LimitA())
		}
	})
	t.Run("a new link before power is offered on it", func(t *testing.T) {
		r := suspendedAt(t, 10, 0)
		if !r.d.Report().Satisfied {
			t.Fatal("not satisfied before the link dropped")
		}
		r.cp.DropLink()
		eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
		if r.d.Report().Satisfied {
			t.Error("satisfied with no link")
		}
		r.connect(r.cp)
		r.advance(10*time.Second, 5*time.Second)
		if rep := r.d.Report(); rep.Satisfied {
			t.Errorf("satisfied on a new link on which no limit has been sent: %+v", rep)
		}
	})
}
