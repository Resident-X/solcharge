package reqscenario_test

import (
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-REQUEST-PROMPTNESS-001.C2: a forced run starts without waiting for
// sustained surplus: with no surplus at all it is commanded at its set power in
// one change at the first fresh site measurement, where the same load on a
// plentiful surplus and no request waits the start time; a forced run a step
// under the hold's end is not delayed either.
func TestAForcedRunDoesNotWaitForSustainedSurplus(t *testing.T) {
	const forced = 2300.0
	p := rs.New(t, rs.Setup{}).Params()
	t.Run("positive", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.RequestForced(forced)
		r.Run(time.Minute)
		cs := r.Changes()
		if len(cs) == 0 || cs[0].At.Sub(r.Epoch()) != every || cs[0].W != forced {
			t.Errorf("changes %v, want the first at the first site measurement (%v) straight to the set power %v W", cs, every, forced)
		}
		if len(cs) != 1 {
			t.Errorf("%d changes in the first minute, want the set power in one", len(cs))
		}
	})
	t.Run("near-miss: no request waits for the sustained surplus", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(3000)
		r.Run(time.Minute)
		if r.LevelW() != 0 {
			t.Errorf("a load with surplus and no request was commanded at %v W inside the start time %v", r.LevelW(), p.StartTime)
		}
	})
	t.Run("boundary: a forced run on a surplus below the floor", func(t *testing.T) {
		// A surplus one watt under what would sustain the floor is not
		// waited on either.
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(p.FloorW + p.ExportMarginW - 1)
		r.RequestForced(forced)
		r.Run(time.Minute)
		if at, ok := firstChange(r, 0, isOn); !ok || at != every || r.LevelW() != forced {
			t.Errorf("started at %v (%v) at %v W, want the first site measurement %v at %v W", at, ok, r.LevelW(), every, forced)
		}
	})
}

// REQ-REQUEST-PROMPTNESS-001.C2: a forced run does not wait for the system's
// own hold after it stopped the load either (the configured minimum off hold):
// asked for a decision after the system stopped the load, it starts at once; so
// it does a decision before the hold ends, where the same load on surplus and
// no request waits it out.
func TestAForcedRunDoesNotWaitForTheSystemsOwnHold(t *testing.T) {
	const forced = 2300.0
	stopped := func(t *testing.T) (*rs.Rig, time.Duration) {
		t.Helper()
		r := runningOnSurplus(t, rs.Setup{})
		r.SetSurplus(-3000)
		from := r.Elapsed()
		r.Run(3 * time.Minute)
		off, ok := firstChange(r, from, isOff)
		if !ok {
			t.Fatal("the system did not stop the load on a lost surplus")
		}
		return r, off
	}
	p := rs.New(t, rs.Setup{}).Params()
	t.Run("positive", func(t *testing.T) {
		r, off := stopped(t)
		ask := r.Elapsed()
		r.RequestForced(forced)
		r.Run(time.Minute)
		if at, ok := firstChange(r, ask, isOn); !ok || at > ask+decisionEvery || at >= off+p.MinOffHold {
			t.Errorf("a forced run asked for at %v, %v after the stop at %v, started at %v (%v), want within a decision and inside the %v hold", ask, ask-off, off, at, ok, p.MinOffHold)
		}
	})
	t.Run("near-miss: no request waits for the hold", func(t *testing.T) {
		r, off := stopped(t)
		r.SetSurplus(3000)
		r.Run(p.MinOffHold + p.StartTime)
		at, ok := firstChange(r, off, isOn)
		if !ok || at < off+p.MinOffHold {
			t.Errorf("an automatic start at %v (%v) came less than the hold %v after the stop at %v", at, ok, p.MinOffHold, off)
		}
	})
	t.Run("boundary: a decision before the hold ends", func(t *testing.T) {
		r, off := stopped(t)
		r.Run(off + p.MinOffHold - decisionEvery - r.Elapsed())
		ask := r.Elapsed()
		r.RequestForced(forced)
		r.Run(time.Minute)
		if at, ok := firstChange(r, ask, isOn); !ok || at > ask+decisionEvery {
			t.Errorf("a forced run asked for at %v, a decision before the %v hold ends, started at %v (%v), want within a decision", ask, p.MinOffHold, at, ok)
		}
	})
}

// JRN-OVERRIDE-001.C1: a forced run for a duration (DEF-FORCED-RUN) holds the
// load at the requested power while any of the duration is left, and at the
// decision that reaches it the load is back on its demands. The surplus is
// ample, so the demands' level can be told from off.
//   - Positive: with a minute of the duration left, the run holds.
//   - Near-miss: one decision before the end, it holds.
//   - Boundary: at the decision exactly the duration after the request, the
//     load is on its demands.
func TestAForcedRunEndsAtItsDuration(t *testing.T) {
	const (
		// runW is a whole command step, so it is commanded exactly.
		runW = 2990.0
		held = "A one-off request sets the load"
		// judged is the decision after the request that each case judges.
		judged = 24
	)
	for _, c := range []struct {
		name  string
		left  time.Duration
		ended bool
	}{
		{"positive: a minute left", time.Minute, false},
		{"near-miss: one decision before the end", decisionEvery, false},
		{"boundary: the duration reached", 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{})
			r.SetSurplus(6000)
			r.Run(5 * time.Minute)
			demandsW := r.LevelW()
			if demandsW == 0 || demandsW == runW {
				t.Fatalf("the demands' level %v W cannot be told from the run's %v W or off", demandsW, runW)
			}
			asked := r.Epoch().Add(r.Elapsed())
			if err := r.AskForced(runW, judged*decisionEvery+c.left); err != nil {
				t.Fatal(err)
			}
			holds := func(decision int) {
				t.Helper()
				if r.LevelW() != runW || !strings.Contains(r.Reason(), held) {
					t.Fatalf("decision %d: commanded %v W, %q; want the run's %v W and %q", decision, r.LevelW(), r.Reason(), runW, held)
				}
			}
			holds(0)
			for i := 1; i < judged; i++ {
				r.Run(decisionEvery)
				holds(i)
			}
			r.Run(decisionEvery)
			ds := r.Decisions()
			if at := ds[len(ds)-1].At.Sub(asked); at != judged*decisionEvery {
				t.Fatalf("the judged decision is %v after the request, want %v", at, judged*decisionEvery)
			}
			if !c.ended {
				holds(judged)
				return
			}
			if strings.Contains(r.Reason(), held) {
				t.Errorf("reason %q still says the request holds the load", r.Reason())
			}
			if r.LevelW() != demandsW {
				t.Errorf("commanded %v W, want the demands' level %v W", r.LevelW(), demandsW)
			}
		})
	}
}
