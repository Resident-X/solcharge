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
		if !ok || got < returned+p.StartTime {
			t.Errorf("started at %v (%v), want not before %v: a start time after the dip ended", got, ok, returned+p.StartTime)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// A dip that stays at what sustains the floor is no dip.
		r := dipped(t, at, supports)
		got, ok := startedAt(r)
		if want := every + p.StartTime; !ok || got < want || got > want+every {
			t.Errorf("started at %v (%v), want about %v", got, ok, want)
		}
	})
	t.Run("floor", func(t *testing.T) {
		// A dip to the load's floor itself, with the export margin unused
		// above it, is below what sustains it: the floor is judged with the
		// margin left unused (DEC-CONTINUOUS-RAISE-ON-PROPORTIONAL-EVIDENCE),
		// so a surplus at the floor alone ends the run.
		r := dipped(t, at, p.FloorW)
		returned := at + 2*every
		if got, ok := startedAt(r); !ok || got < returned+p.StartTime {
			t.Errorf("started at %v (%v), want not before %v: a surplus at the floor alone, without the export margin, is a dip", got, ok, returned+p.StartTime)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// One watt under what sustains the floor ends the run.
		r := dipped(t, at, supports-1)
		returned := at + 2*every
		if got, ok := startedAt(r); !ok || got < returned+p.StartTime {
			t.Errorf("started at %v (%v), want not before %v: one watt short of the floor is a dip", got, ok, returned+p.StartTime)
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

// REQ-START-SUSTAINED-001.C2: surplus that sustained the floor before the
// load became available counts, so a load that becomes available after
// surplus has persisted starts at once.
func TestSurplusBeforeAvailabilityCounts(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	sustained := every + p.StartTime // the first measurement and a whole start time on
	t.Run("positive", func(t *testing.T) {
		at := sustained + 60*time.Second
		_, got := pluggedIn(t, at)
		if got < at || got > at+every {
			t.Errorf("started at %v, want at once on plugging in at %v", got, at)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// Plugged in with the start time not yet sustained: no start at once;
		// it starts when the surplus has sustained the floor.
		at := sustained - 2*every
		_, got := pluggedIn(t, at)
		if got < sustained || got > sustained+every {
			t.Errorf("started at %v, want when the surplus has sustained the floor, at %v", got, sustained)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// Plugged in as the surplus has sustained the floor for exactly the
		// start time: at once; one measurement earlier it is not.
		_, got := pluggedIn(t, sustained)
		if got > sustained+every {
			t.Errorf("started at %v, want at once on plugging in at %v", got, sustained)
		}
		_, got = pluggedIn(t, sustained-every)
		if got < sustained {
			t.Errorf("started at %v, before surplus had sustained the floor for the start time (%v)", got, sustained)
		}
	})
}
