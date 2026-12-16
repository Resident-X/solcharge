package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-REFUSED-REDUCTION-001.C1: a refused stop is followed within the
// configured time (the declared response time) by the device type's declared
// alternative reduction, and the load's measured draw falls. A device type that
// declares none is not given one: its draw does not fall.
func TestARefusedStopIsFollowedByTheDeclaredAlternative(t *testing.T) {
	t.Run("positive", func(t *testing.T) {
		r := runningOnSurplus(t, rs.Setup{Alternative: true})
		p := r.Params()
		ask := r.Elapsed()
		r.Refuse(true)
		r.RequestStop()
		r.Run(time.Minute)
		at, ok := firstBinding(r, ask, "alternative-reduction")
		if !ok || at > ask+p.ResponseTime {
			t.Errorf("the alternative reduction came at %v (%v), want within the response time %v of the refused stop at %v", at, ok, p.ResponseTime, ask)
		}
		if r.DrawW() != 0 {
			t.Errorf("the load draws %v W after the alternative reduction, want its draw fallen to nothing", r.DrawW())
		}
	})
	t.Run("near-miss: no alternative declared", func(t *testing.T) {
		r := runningOnSurplus(t, rs.Setup{})
		drawn := r.DrawW()
		ask := r.Elapsed()
		r.Refuse(true)
		r.RequestStop()
		r.Run(time.Minute)
		if at, ok := firstBinding(r, ask, "alternative-reduction"); ok {
			t.Errorf("an alternative reduction came at %v for a device type that declares none", at)
		}
		if r.DrawW() != drawn {
			t.Errorf("the draw moved from %v to %v W with no alternative declared and the stop refused", drawn, r.DrawW())
		}
	})
	t.Run("near-miss: the stop is followed in time", func(t *testing.T) {
		// A load that follows the stop within the response time has not
		// refused it: no alternative reduction is pursued.
		p := rs.New(t, rs.Setup{Alternative: true}).Params()
		r := runningOnSurplus(t, rs.Setup{Alternative: true, Load: rs.LoadModel{FollowLag: p.ResponseTime / 2}})
		ask := r.Elapsed()
		r.RequestStop()
		r.Run(time.Minute)
		if at, ok := firstBinding(r, ask, "alternative-reduction"); ok {
			t.Errorf("an alternative reduction came at %v for a stop the load followed", at)
		}
		if r.DrawW() != 0 {
			t.Errorf("the load draws %v W, want the stop followed", r.DrawW())
		}
	})
}

// REQ-REFUSED-REDUCTION-001.C1: a stop the load does not follow is pursued by
// the alternative once the declared response time has passed, and not before:
// the configured time is the declared response time, with the boundary at it.
func TestAStopNotFollowedIsPursuedOnlyAfterTheResponseTime(t *testing.T) {
	p := rs.New(t, rs.Setup{Alternative: true}).Params()
	for _, c := range []struct {
		name string
		lag  time.Duration
		want bool
	}{
		{"positive: followed after twice the response time", 2 * p.ResponseTime, true},
		// The stop is commanded a decision after it is asked for, and judged on
		// a measurement taken after the response time has passed from it.
		{"boundary: not followed by the first measurement past the response time", p.ResponseTime + 2*decisionEvery, true},
		{"boundary: followed by the first measurement past the response time", p.ResponseTime + decisionEvery, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			setup := rs.Setup{Alternative: true, Load: rs.LoadModel{FollowLag: c.lag}}
			r := runningOnSurplus(t, setup)
			ask := r.Elapsed()
			r.RequestStop()
			r.Run(time.Minute)
			at, ok := firstBinding(r, ask, "alternative-reduction")
			switch {
			case ok != c.want:
				t.Errorf("alternative reduction pursued = %v (at %v), want %v for a load that follows %v after the stop", ok, at, c.want, c.lag)
			case ok && at < ask+p.ResponseTime:
				t.Errorf("the alternative came at %v, before the response time %v had passed since the stop at %v", at, p.ResponseTime, ask)
			case ok && at > ask+p.ResponseTime+every:
				t.Errorf("the alternative came at %v, more than a measurement after the response time %v from the stop at %v", at, p.ResponseTime, ask)
			}
		})
	}
}

// REQ-REFUSED-REDUCTION-001.C2: once the load follows commands again, the
// alternative is released and does not hold later commands below what the
// system decides. The alternative holds the load to the reduction until the
// system decides a higher draw, so the release is judged where it does: on the
// decision to run the load again, against the same load whose stop was followed.
func TestTheAlternativeIsReleasedAfterwards(t *testing.T) {
	// The system's own hold on a start after a stop is not the subject.
	setup := rs.Setup{Alternative: true, Tuning: map[string]string{"min_off_hold": "0s"}}
	// engaged is a rig whose stop of a running load was refused and is
	// pursued by the alternative, the load then following commands again.
	engaged := func(t *testing.T) *rs.Rig {
		t.Helper()
		r := runningOnSurplus(t, setup)
		r.Refuse(true)
		r.RequestStop()
		r.Run(time.Minute)
		if r.Binding() != "alternative-reduction" || r.DrawW() != 0 {
			t.Fatalf("binding %q drawing %v W, want the alternative holding the load off", r.Binding(), r.DrawW())
		}
		r.Refuse(false)
		return r
	}
	// followed is the same load, whose stop was followed at once.
	followed := func(t *testing.T) *rs.Rig {
		t.Helper()
		r := runningOnSurplus(t, setup)
		r.RequestStop()
		r.Run(time.Minute)
		r.ClearRequest()
		r.Run(10 * time.Minute)
		return r
	}
	t.Run("positive", func(t *testing.T) {
		// The system decides to run the load: it runs at what the same load
		// is run at when its stop was followed, and the alternative holds it
		// below that no longer.
		r := engaged(t)
		r.ClearRequest()
		r.Run(10 * time.Minute)
		want := followed(t)
		if r.LevelW() <= 0 || r.LevelW() != want.LevelW() || r.DrawW() != want.DrawW() {
			t.Errorf("level %v W drawing %v W, want %v W drawing %v W as when the stop was followed", r.LevelW(), r.DrawW(), want.LevelW(), want.DrawW())
		}
		if r.Binding() == "alternative-reduction" {
			t.Errorf("the alternative is still named after the load was run again")
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// Until the system decides a higher draw the alternative holds: a load
		// that follows commands again, with the stop still asked for, stays held.
		r := engaged(t)
		r.Run(10 * time.Minute)
		if r.Binding() != "alternative-reduction" || r.LevelW() != 0 || r.DrawW() != 0 {
			t.Errorf("binding %q, level %v W, drawing %v W with the stop still asked for, want the alternative still holding the load off", r.Binding(), r.LevelW(), r.DrawW())
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// The decision that runs the load is the release: from the first
		// command above off, no decision names the alternative, and the draw
		// has followed the command by its response time.
		r := engaged(t)
		p := r.Params()
		from := r.Elapsed()
		r.ClearRequest()
		r.Run(10 * time.Minute)
		at, ok := firstChange(r, from, isOn)
		if !ok {
			t.Fatal("the load was never run again")
		}
		for _, d := range r.Decisions() {
			if when := d.At.Sub(r.Epoch()); when >= at && d.Binding == "alternative-reduction" {
				t.Errorf("the decision at %v, from the run at %v, names the alternative reduction", when, at)
			}
		}
		if r.DrawW() != r.LevelW() {
			t.Errorf("drawing %v W of the %v W commanded %v after the run began", r.DrawW(), r.LevelW(), r.Elapsed()-at-p.ResponseTime)
		}
	})
}
