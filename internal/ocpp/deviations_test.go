package ocpp_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// loopRunning is the rig with the control loop running the charger on ample
// surplus.
func loopRunning(t *testing.T) (*rig, *decisions) {
	t.Helper()
	r := newRig(t)
	l, ds := r.newLoop()
	l.Start()
	t.Cleanup(l.Stop)
	r.connect(r.cp)
	r.advance(4*time.Minute, 2500*time.Millisecond)
	if r.cp.DrawW(time.Time{}) <= 0 {
		t.Fatalf("the loop did not start the charger: %+v", ds.last())
	}
	return r, ds
}

// DEC-SIMULATORS-SPEAK-DEVICE-INTERFACE, DEC-ONE-SIMULATED-SITE: the
// simulated charge point runs on the injected clock and its draw is part of
// the simulated site's grid reading, which the loop decides on.
func TestSimulatedChargerDrawsFromTheSite(t *testing.T) {
	r, _ := loopRunning(t)
	draw := r.cp.DrawW(time.Time{})
	if got, want := r.site.GridW(), 500-9000+draw; got != want {
		t.Errorf("the site's grid reading is %v W, want house less solar plus the charger's %v W: %v", got, draw, want)
	}
	if rep := r.d.Report(); rep.Draw.Value != draw || !rep.LastReport.Equal(r.clk.Now()) {
		t.Errorf("the charger reports %v W at %s; it draws %v W, now %s", rep.Draw.Value, rep.LastReport, draw, r.clk.Now())
	}
}

// REQ-DEVICE-SIMULATOR-001.C2: a simulated charger that loses its link is
// reported unreadable at once, and lost once the loss bound has passed, when
// nothing is sent to it.
func TestDeviationLinkLoss(t *testing.T) {
	r, ds := loopRunning(t)
	r.cp.DropLink()
	eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
	if rep := r.d.Report(); !has(rep, load.Unreadable) {
		t.Errorf("with its link lost: %+v, want it reported unreadable", rep.Conditions)
	}
	r.clk.Advance(r.inst.Tuning().LossBound + 5*time.Second)
	if d := ds.last(); !d.Command.None() || d.Binding != core.BindingLost || !d.Conditions.Lost {
		t.Errorf("after the loss bound: %+v, want it lost and not commanded", d)
	}
}

// REQ-DEVICE-SIMULATOR-001.C2: implausible reports of its draw fall back to
// no more than the floor, and nothing above it is sent.
func TestDeviationImplausibleReports(t *testing.T) {
	for _, c := range []struct {
		name string
		how  simcp.Implausible
	}{{"out of range", simcp.OutOfRange}, {"not a number", simcp.NonNumeric}} {
		t.Run(c.name, func(t *testing.T) {
			r, ds := loopRunning(t)
			r.cp.SetImplausible(c.how)
			k := len(r.cp.Calls())
			r.advance(time.Minute, 2500*time.Millisecond)
			if d := ds.last(); d.Command.W() > floorA*volts || d.Binding != core.BindingStale {
				t.Errorf("on implausible reports: %+v, want the stale hold at no more than the floor", d)
			}
			for _, a := range limits(t, r.cp, k) {
				if a > floorA {
					t.Errorf("sent %v A on implausible reports", a)
				}
			}
		})
	}
}

// REQ-DEVICE-SIMULATOR-001.C2: a charger that refuses its commands is
// reported as refusing them to the decision core.
func TestDeviationRefusedCommands(t *testing.T) {
	r := newRig(t)
	r.running(16)
	r.cp.RefuseProfiles(true)
	r.pass(amps(10), core.BindingLatest)
	rep := r.d.Report()
	if !rep.Refused || !rep.Inputs(r.site.Grid(), 0).Refused {
		t.Errorf("after a refused command: %+v, want it reported refused", rep)
	}
	r.cp.RefuseProfiles(false)
	r.pass(amps(12), core.BindingLatest)
	if rep := r.d.Report(); rep.Refused {
		t.Error("still reported refused after a command it accepted")
	}
}

// REQ-DEVICE-SIMULATOR-001.C2: state changes the charger makes by itself
// are reported, and the system falls back: an unplugged vehicle is
// unavailable and commanded off; a vehicle that stops by itself is seen
// stopped.
func TestDeviationSelfMadeStateChanges(t *testing.T) {
	r, ds := loopRunning(t)
	r.cp.Suspend(true)
	r.advance(15*time.Second, 2500*time.Millisecond)
	if rep := r.d.Report(); rep.RunState != protect.Stopped || !rep.Available {
		t.Errorf("after the vehicle stopped by itself: %+v", rep)
	}
	r.cp.Suspend(false)
	r.cp.Plug(false)
	r.advance(10*time.Second, 2500*time.Millisecond)
	if rep := r.d.Report(); rep.Available {
		t.Errorf("after the vehicle was unplugged: %+v, want it unavailable", rep)
	}
	if d := ds.last(); d.Command.W() != 0 || d.Binding != core.BindingUnavailable {
		t.Errorf("unplugged: %+v, want it off as unavailable", d)
	}
}

// REQ-DEVICE-SIMULATOR-001.C2: a fault the charger reports stops it.
func TestDeviationFault(t *testing.T) {
	r, ds := loopRunning(t)
	k := len(r.cp.Calls())
	r.cp.SetFault(true)
	r.advance(10*time.Second, 2500*time.Millisecond)
	if rep := r.d.Report(); !rep.Fault {
		t.Errorf("with a fault: %+v, want it reported", rep)
	}
	if d := ds.last(); d.Command.W() != 0 || d.Binding != core.BindingFault {
		t.Errorf("with a fault: %+v, want it stopped for the fault", d)
	}
	if got := limits(t, r.cp, k); len(got) == 0 || got[len(got)-1] != 0 {
		t.Errorf("the faulted charger was sent %v, want a zero limit", got)
	}
}
