package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// dipped runs a site with surplus from the start, with one measurement
// taken at the given surplus at the given moment.
func dipped(t *testing.T, at time.Duration, w float64) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{})
	r.SetSurplus(3000)
	r.Run(at)
	r.SetSurplus(w)
	r.Run(every)
	r.SetSurplus(3000)
	r.Run(400 * time.Second)
	return r
}

// REQ-START-SUSTAINED-001.C1: a load is not started when the surplus has
// fallen below its floor at any time within the configured time (one load:
// the surplus left after higher-ranked demands is the whole surplus).
func TestLoadIsNotStartedOnADipProneSurplus(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	// supports is the least surplus that sustains the floor with the export
	// margin left unused: a measurement under it is a dip.
	supports := p.FloorW + p.ExportMarginW
	at := p.StartTime - 30*time.Second
	t.Run("positive", func(t *testing.T) {
		// One measurement far below the floor inside the start time: the
		// load starts a whole start time after surplus returned, not before.
		r := dipped(t, at, 0)
		returned := at + 2*every
		got, ok := startedAt(r)
		if !ok || got != returned+p.StartTime {
			t.Errorf("started at %v (%v), want exactly %v: a start time after the dip ended", got, ok, returned+p.StartTime)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// A dip that stays at what sustains the floor is no dip.
		r := dipped(t, at, supports)
		got, ok := startedAt(r)
		if want := every + p.StartTime; !ok || got != want {
			t.Errorf("started at %v (%v), want exactly %v, the first decision the surplus has sustained the floor for the start time", got, ok, want)
		}
	})
	t.Run("floor", func(t *testing.T) {
		// A dip to the load's floor itself, with the export margin unused
		// above it, is below what sustains it: the floor is judged with the
		// margin left unused (DEC-CONTINUOUS-RAISE-ON-PROPORTIONAL-EVIDENCE),
		// so a surplus at the floor alone ends the run.
		r := dipped(t, at, p.FloorW)
		returned := at + 2*every
		if got, ok := startedAt(r); !ok || got != returned+p.StartTime {
			t.Errorf("started at %v (%v), want exactly %v: a surplus at the floor alone, without the export margin, is a dip", got, ok, returned+p.StartTime)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// One watt under what sustains the floor ends the run.
		r := dipped(t, at, supports-1)
		returned := at + 2*every
		if got, ok := startedAt(r); !ok || got != returned+p.StartTime {
			t.Errorf("started at %v (%v), want exactly %v: one watt short of the floor is a dip", got, ok, returned+p.StartTime)
		}
	})
}

// REQ-START-SUSTAINED-001.C1: the surplus that sustains the floor is the
// floor with the export margin and the hysteresis left unused, as a rise is
// judged (REQ-RAISE-BOUND-001.C1). A surplus held at exactly that starts the
// load at the first decision a whole start time has passed, and one watt less
// never does.
func TestStartSurplusEdgeIsJudgedWithMarginAndHysteresis(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	edge := p.FloorW + p.ExportMarginW + p.HysteresisW
	t.Run("boundary", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(edge)
		r.Run(10 * time.Minute)
		if got, ok := startedAt(r); !ok || got != every+p.StartTime {
			t.Errorf("on a surplus of %v W started at %v (%v), want exactly %v", edge, got, ok, every+p.StartTime)
		}
		r = rs.New(t, rs.Setup{})
		r.SetSurplus(edge - 1)
		r.Run(10 * time.Minute)
		if got, ok := startedAt(r); ok {
			t.Errorf("on a surplus of %v W, one watt short of the floor with the margin and hysteresis, started at %v", edge-1, got)
		}
	})
}

// pluggedIn runs a site with surplus from the start, the load unavailable
// until the given moment.
func pluggedIn(t *testing.T, at time.Duration) (*rs.Rig, time.Duration) {
	t.Helper()
	r := rs.New(t, rs.Setup{Unplugged: true})
	r.SetSurplus(3000)
	r.Run(at)
	if _, ok := startedAt(r); ok {
		t.Fatalf("started before it was available")
	}
	r.Plug(true)
	r.Run(300 * time.Second)
	got, ok := startedAt(r)
	if !ok {
		t.Fatalf("never started")
	}
	return r, got
}

// nextDecision is the first decision after the given time from the rig's
// epoch (the one at that time itself was taken before the load was
// available): where a load that may start at once is started.
func nextDecision(r *rs.Rig, at time.Duration) time.Duration {
	for _, d := range r.Decisions() {
		if d.At.After(r.Epoch().Add(at)) {
			return d.At.Sub(r.Epoch())
		}
	}
	return -1
}

// REQ-START-SUSTAINED-001.C2, JRN-SESSION-TARGET-001.C6: surplus that
// sustained the floor before the load became available counts, so a load that
// becomes available after surplus has persisted starts at once.
func TestSurplusBeforeAvailabilityCounts(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	sustained := every + p.StartTime // the first measurement and a whole start time on
	t.Run("positive", func(t *testing.T) {
		at := sustained + 60*time.Second
		r, got := pluggedIn(t, at)
		if want := nextDecision(r, at); got != want {
			t.Errorf("started at %v, want at the first decision after plugging in at %v (%v)", got, at, want)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// Plugged in with the start time not yet sustained: no start at once;
		// it starts when the surplus has sustained the floor.
		at := sustained - 2*every
		_, got := pluggedIn(t, at)
		if got != sustained {
			t.Errorf("started at %v, want when the surplus has sustained the floor, at %v", got, sustained)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// Plugged in as the surplus has sustained the floor for exactly the
		// start time: at once; one measurement earlier it is not.
		r, got := pluggedIn(t, sustained)
		if want := nextDecision(r, sustained); got != want {
			t.Errorf("started at %v, want at the first decision after plugging in at %v (%v)", got, sustained, want)
		}
		_, got = pluggedIn(t, sustained-every)
		if got != sustained {
			t.Errorf("started at %v, want when surplus has sustained the floor for the start time (%v), not at plugging in", got, sustained)
		}
	})
}

// REQ-START-SUSTAINED-001.C2, JRN-SESSION-TARGET-001.C6: surplus of just what
// a start needs, held while the load is unavailable, starts it at the first
// decision after it becomes available; surplus one watt short of that does not.
func TestOnlySurplusOfWhatAStartNeedsCountsBeforeAvailability(t *testing.T) {
	t.Parallel()
	p := rs.New(t, rs.Setup{}).Params()
	needs := p.FloorW + p.ExportMarginW + p.HysteresisW
	at := every + p.StartTime + time.Minute // the start time well sustained
	held := func(t *testing.T, surplusW float64) (*rs.Rig, time.Duration, bool) {
		r := rs.New(t, rs.Setup{Unplugged: true})
		r.SetSurplus(surplusW)
		r.Run(at)
		if _, ok := startedAt(r); ok {
			t.Fatal("started before it was available")
		}
		r.Plug(true)
		r.Run(5 * time.Minute)
		got, ok := startedAt(r)
		return r, got, ok
	}
	t.Run("just what a start needs", func(t *testing.T) {
		r, got, ok := held(t, needs)
		if want := nextDecision(r, at); !ok || got != want {
			t.Errorf("with %v W surplus the load started at %v (%v), want at the first decision after plugging in, %v", needs, got, ok, want)
		}
	})
	t.Run("one watt short", func(t *testing.T) {
		if _, got, ok := held(t, needs-1); ok {
			t.Errorf("with %v W surplus, a watt short of %v W, the load started at %v, want no start", needs-1, needs, got)
		}
	})
}
