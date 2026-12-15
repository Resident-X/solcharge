package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// stopCause is one way a load comes to stop: what makes it, and what puts it
// back to where it can run again. stop returns a time no later than the one
// the stop is counted at, restore the load's way back.
type stopCause struct {
	name    string
	setup   rs.Setup
	stop    func(r *rs.Rig) time.Duration
	restore func(r *rs.Rig)
	// slack is how long after the stop it can be counted: the time to notice it.
	slack time.Duration
}

var limitOneStop = map[string]string{"max_stops": "1", "stop_period": "30m"}

func causes() []stopCause {
	withLimit := func(s rs.Setup) rs.Setup { s.Protections = limitOneStop; return s }
	return []stopCause{
		{name: "a stop the system commands on a lost surplus", setup: withLimit(rs.Setup{}),
			stop: func(r *rs.Rig) time.Duration {
				r.SetSurplus(-3000)
				from := r.Elapsed()
				r.Run(3 * time.Minute) // past what import the floor hold allows
				off, _ := firstChange(r, from, isOff)
				return off
			},
			restore: func(r *rs.Rig) { r.SetSurplus(3000) }, slack: every + decisionEvery},
		{name: "a stop request", setup: withLimit(rs.Setup{}),
			stop:    func(r *rs.Rig) time.Duration { at := r.Elapsed(); r.RequestStop(); return at },
			restore: func(r *rs.Rig) { r.ClearRequest() }, slack: 2 * every},
		{name: "a stop by the load itself", setup: withLimit(rs.Setup{}),
			stop:    func(r *rs.Rig) time.Duration { at := r.Elapsed(); r.StopByItself(); return at },
			restore: func(r *rs.Rig) {}, slack: 2 * every},
		{name: "the load unplugged", setup: withLimit(rs.Setup{}),
			stop:    func(r *rs.Rig) time.Duration { at := r.Elapsed(); r.Plug(false); return at },
			restore: func(r *rs.Rig) { r.Plug(true) }, slack: 2 * every},
		{name: "a refused stop pursued by the alternative reduction", setup: withLimit(rs.Setup{Alternative: true}),
			stop: func(r *rs.Rig) time.Duration { at := r.Elapsed(); r.Refuse(true); r.RequestStop(); return at },
			restore: func(r *rs.Rig) {
				r.Refuse(false)
				r.ClearRequest()
			}, slack: 3 * every},
	}
}

// running brings a rig with the setup to where it has run on surplus past
// the stop period, so the stops before the system began are no longer a
// reason to hold it, and is running now.
func running(t *testing.T, s rs.Setup) *rs.Rig {
	t.Helper()
	r := rs.New(t, s)
	r.SetSurplus(3000)
	r.Run(r.Params().StopPeriod + time.Minute)
	if r.DrawW() == 0 {
		t.Fatal("the load is not running")
	}
	return r
}

func stopCounts(t *testing.T, c stopCause) {
	t.Helper()
	r := running(t, c.setup)
	p := r.Params()
	first := c.stop(r)
	r.Run(2 * time.Minute)
	c.restore(r)
	r.Run(11 * time.Minute)
	if r.DrawW() == 0 || r.Elapsed() > first+p.StopPeriod-6*time.Minute {
		t.Fatalf("the load is drawing %v W at %v, the first stop at %v: not running again inside the period", r.DrawW(), r.Elapsed(), first)
	}
	ask := r.Elapsed()
	r.RequestStop()
	r.Run(first + p.StopPeriod + 2*time.Minute - ask)
	off, ok := firstChange(r, ask, isOff)
	if !ok || off < first+p.StopPeriod || off > first+p.StopPeriod+c.slack {
		t.Errorf("the stop asked for at %v after a stop at %v took effect at %v (%v): want held until the first stop left the %v period, at %v, and not long after",
			ask, first, off, ok, p.StopPeriod, first+p.StopPeriod)
	}
	if got := levelAt(r, first+p.StopPeriod-decisionEvery); got != p.FloorW {
		t.Errorf("held at %v W inside the period, want the floor %v W", got, p.FloorW)
	}
}

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: every stop of a load counts toward its
// declared limit on stops, whatever caused it. With the limit at one stop in
// the period, a stop request after a stop of each cause (positive) is held at
// the load's floor until the first stop has left the period, and not beyond
// it (boundary), and then stops it. This one: a stop the system commands.
func TestEveryStopCountsACommandedStop(t *testing.T) { stopCounts(t, causes()[0]) }

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: as above, the cause a stop request.
func TestEveryStopCountsAStopRequest(t *testing.T) { stopCounts(t, causes()[1]) }

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: as above, the cause the load stopping by itself.
func TestEveryStopCountsASelfStop(t *testing.T) { stopCounts(t, causes()[2]) }

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: as above, the cause the load unplugged.
func TestEveryStopCountsAnUnplug(t *testing.T) { stopCounts(t, causes()[3]) }

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: as above, the cause a refused stop
// pursued by the declared alternative reduction.
func TestEveryStopCountsARefusedStopPursuedByTheAlternative(t *testing.T) { stopCounts(t, causes()[4]) }

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: with no earlier stop in the period the
// same stop request takes effect at once (the near-miss of the limit being
// reached: one stop short of it). The boundary, a stop that has just left the
// period, is held in stopCounts.
func TestAStopThatIsNotCountedIsNotHeld(t *testing.T) {
	t.Run("near-miss: no earlier stop", func(t *testing.T) {
		r := running(t, rs.Setup{Protections: limitOneStop})
		ask := r.Elapsed()
		r.RequestStop()
		r.Run(time.Minute)
		if off, ok := firstChange(r, ask, isOff); !ok || off > ask+decisionEvery {
			t.Errorf("a stop requested at %v with no stop in the period took effect at %v (%v), want within one decision", ask, off, ok)
		}
	})
}
