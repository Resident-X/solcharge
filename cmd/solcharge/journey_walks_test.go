package main

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/simcp"
)

// The journey walks play a journey through the released program on the one
// release rig: the entry point its binary runs, over real links, in virtual
// time (DEC-ONE-SIMULATED-SITE). Each walk states its load's entry and its
// simulated device through relOpt.

// walkStated walks one installer's stated characteristics from commissioning
// into control: the load entry states stated, the simulated charger behaves as
// sim sets it, the commissioning check runs through the entry point, and the
// control mode then plays day. It gives the commissioning output and exit
// code, what the control mode sent and the simulated site's record of it.
func walkStated(t *testing.T, stated string, sim func(*simcp.ChargePoint), day []relSeg) (commOut string, commCode int, sent []relEvent, played []relSample) {
	t.Helper()
	r := newRelRig(t, shortDay().tuning, time.Time{}, relOpt{load: stated, sim: sim})
	r.pubOn = true
	r.solar = func(time.Time) float64 { return 9000 }
	r.step = time.Second
	var out, errOut bytes.Buffer
	commCode = run([]string{"commission", r.path}, &out, &errOut)
	commOut = out.String() + errOut.String()
	from := len(r.sample)
	code, log, tap := r.control(func() { r.play(day) })
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	return commOut, commCode, sendsOf(tap.events()), r.sample[from:]
}

func sendsOf(ev []relEvent) []relEvent {
	var out []relEvent
	for _, e := range ev {
		if e.kind == "send" {
			out = append(out, e)
		}
	}
	return out
}

// checkPaced asserts what control must keep to on the stated values: every
// level sent is a whole multiple of the stated resolution, and no raise
// follows a change sooner than the stated response time. It gives how many
// raises above the floor it saw.
func checkPaced(t *testing.T, sent []relEvent, resolution float64, response time.Duration) (raises int) {
	t.Helper()
	var level float64
	var lastChange time.Time
	for _, e := range sent {
		l := e.p.Level()
		if q := l / resolution; math.Abs(q-math.Round(q)) > 1e-9 {
			t.Errorf("at %s a level of %v A was sent, not a whole multiple of the stated %v A", e.at, l, resolution)
		}
		if l != level {
			if l > level && !lastChange.IsZero() && e.at.Sub(lastChange) < response {
				t.Errorf("at %s the level was raised to %v A only %s after the change at %s, inside the stated %s", e.at, l, e.at.Sub(lastChange), lastChange, response)
			}
			if l > level && l > 6 {
				raises++
			}
			level, lastChange = l, e.at
		}
	}
	return raises
}

// steps is a day whose surplus rises in steps, each lasting d, so a load that
// may be raised is raised more than once.
func steps(d time.Duration) []relSeg {
	var out []relSeg
	for _, w := range []float64{1500, 2500, 3500, 4500, 5500, 6500, 6500, 6500} {
		out = append(out, relSeg{d: d, solar: w})
	}
	return out
}

// climb is steps followed by a raise at a surplus above the earlier ones and a
// fall to the floor's worth just after it: the reduction that follows is a
// cut, which no response time holds back.
func climb(d time.Duration) []relSeg {
	return append(steps(d), relSeg{d: 0, solar: 9500, do: untilRaised}, relSeg{d: 30 * time.Second, solar: 1800})
}

// untilRaised plays on, in the rig's own steps, until the control mode has
// raised the load once more.
func untilRaised(r *relRig) {
	raises := func() (n int) {
		var last float64
		for _, e := range sendsOf(r.tap.events()) {
			if e.p.Level() > last {
				n++
			}
			last = e.p.Level()
		}
		return n
	}
	n := raises()
	for end := r.vclk.Now().Add(15 * time.Minute); r.vclk.Now().Before(end); {
		r.advance(time.Second)
		if raises() > n {
			return
		}
	}
	r.t.Error("the load was never raised again")
}

// cutAfterRaise is the time from the last raise to the first lower level sent
// after it, and whether there was one.
func cutAfterRaise(sent []relEvent) (time.Duration, bool) {
	var raiseAt, cutAt time.Time
	var level float64
	for _, e := range sent {
		l := e.p.Level()
		switch {
		case l > level:
			raiseAt, cutAt = e.at, time.Time{}
		case l < level && cutAt.IsZero():
			cutAt = e.at
		}
		level = l
	}
	if raiseAt.IsZero() || cutAt.IsZero() {
		return 0, false
	}
	return cutAt.Sub(raiseAt), true
}

// JRN-CONFIGURE-SITE-001.C8: a device slower and coarser than its type
// declares, stated as such, passes commissioning and is then controlled on the
// stated values: every level a whole multiple of the stated resolution, no
// raise sooner than the stated response time after a change, and a cut not
// held back by it.
func TestWalkStatedSlowerAndCoarserDeviceIsControlledOnStatedValues(t *testing.T) {
	out, code, sent, _ := walkStated(t, "    response_time: 40s\n    resolution_a: 2\n    step_a: 2\n",
		func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second); cp.SetCoarserResolution(2) }, climb(90*time.Second))
	if code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("a device within its stated values failed commissioning: exit %d\n%s", code, out)
	}
	if n := checkPaced(t, sent, 2, 40*time.Second); n < 2 {
		t.Errorf("the load was raised %d times above its floor, want at least 2 for the pacing to be shown", n)
	}
	if d, ok := cutAfterRaise(sent); !ok || d >= 40*time.Second {
		t.Errorf("the cut after the last raise came %v later (found %v), want it sooner than the stated 40s: a cut is not held back", d, ok)
	}
}

// JRN-CONFIGURE-SITE-001.C8: a device quicker and finer than its type
// declares, stated as such, is controlled on the stated values: levels in
// whole multiples of the finer resolution, raises paced by the shorter time.
func TestWalkStatedQuickerAndFinerDeviceIsControlledOnStatedValues(t *testing.T) {
	out, code, sent, _ := walkStated(t, "    response_time: 4s\n    resolution_a: 0.25\n    step_a: 0.25\n",
		nil, climb(30*time.Second))
	if code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("a device within its stated values failed commissioning: exit %d\n%s", code, out)
	}
	if n := checkPaced(t, sent, 0.25, 4*time.Second); n < 2 {
		t.Errorf("the load was raised %d times above its floor, want at least 2", n)
	}
	if d, ok := cutAfterRaise(sent); !ok || d > 10*time.Second {
		t.Errorf("the cut after the last raise came %v later (found %v), want it within a site measurement or two", d, ok)
	}
	// the finer resolution is used: some level is not a multiple of the
	// device type's 0.5 A
	fine := false
	for _, e := range sent {
		fine = fine || math.Mod(e.p.Level()*2, 1) != 0
	}
	if !fine {
		t.Error("no level finer than the device type's 0.5 A was sent")
	}
}

// JRN-CONFIGURE-SITE-001.C8: a device slower than its stated response time
// fails the commissioning check naming the key to state, and the load is not
// controlled on the stated values: it is never raised above its floor.
func TestWalkDeviceSlowerThanStatedFailsAndIsNeverRaised(t *testing.T) {
	out, code, sent, played := walkStated(t, "    response_time: 20s\n",
		func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second) }, steps(90*time.Second))
	if code != exitRefused || !strings.Contains(out, "load charger: commissioning check FAILED") || !strings.Contains(out, "response_time") {
		t.Fatalf("a device slower than its stated 20s: exit %d\n%s", code, out)
	}
	if len(sent) == 0 {
		t.Fatal("the control mode never decided")
	}
	for _, e := range sent {
		if e.p.Level() > 6 {
			t.Errorf("at %s the uncommissioned load was sent %v A, above its floor", e.at, e.p.Level())
		}
	}
	for _, s := range played {
		if s.drawW > relFloorW+1 {
			t.Errorf("at %s the simulated charger drew %v W, above the floor", s.at, s.drawW)
		}
	}
}

// JRN-CONFIGURE-SITE-001.C8: a device that responds exactly at the stated
// response time passes the check and is controlled on the stated values.
func TestWalkDeviceRespondingExactlyAtStatedTimePassesAndIsControlled(t *testing.T) {
	out, code, sent, _ := walkStated(t, "    response_time: 40s\n    resolution_a: 2\n    step_a: 2\n",
		func(cp *simcp.ChargePoint) { cp.SetSlowResponse(40 * time.Second); cp.SetCoarserResolution(2) }, climb(90*time.Second))
	if code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("a device responding exactly at its stated 40s: exit %d\n%s", code, out)
	}
	if n := checkPaced(t, sent, 2, 40*time.Second); n < 2 {
		t.Errorf("the load was raised %d times above its floor, want at least 2", n)
	}
}
