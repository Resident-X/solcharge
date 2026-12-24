package reqscenario_test

import (
	"fmt"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// sourceOffsets are clocks wrong by the smallest amounts a scenario can tell
// apart (a millisecond, a second, a meter tick), by just under the freshness
// bound, by an hour, and by a day, each either way: the nearest to a correct
// clock is where a producer trusting a source's stamp inside a plausibility
// window would first differ.
func sourceOffsets(p rs.Params) []time.Duration {
	var out []time.Duration
	for _, d := range []time.Duration{time.Millisecond, time.Second, every, p.SiteFreshness - time.Millisecond, time.Hour, 24 * time.Hour} {
		out = append(out, d, -d)
	}
	return out
}

// run drives a rig for a site that has had surplus for a while and then goes
// quiet at the given moment (zero: never) for the given silence.
func quietAfter(t *testing.T, offset, at, silence time.Duration) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{})
	r.SourceClockOffset(offset)
	r.SetSurplus(3000)
	r.Run(at)
	r.SiteSilent(true)
	r.Run(silence)
	return r
}

// REQ-FRESHNESS-001.C1: a source whose clock is wrong by any amount yields the
// same fresh or stale verdict at the same moments as one whose clock is correct.
func TestSourceClockOffsetNeverChangesTheFreshnessVerdict(t *testing.T) {
	t.Parallel()
	p := rs.New(t, rs.Setup{}).Params()
	t.Run("positive", func(t *testing.T) {
		// A wrong clock, by a millisecond up to a day, leaves every decision, binding and command as
		// they are with a correct clock, through a silence and its end.
		run := func(off time.Duration) *rs.Rig {
			r := quietAfter(t, off, 200*time.Second, 2*p.SiteFreshness)
			r.SiteSilent(false)
			r.Run(300 * time.Second)
			return r
		}
		want := run(0)
		for _, off := range sourceOffsets(p) {
			got := run(off)
			if fmt.Sprint(got.Decisions()) != fmt.Sprint(want.Decisions()) || fmt.Sprint(got.Changes()) != fmt.Sprint(want.Changes()) {
				t.Errorf("a source clock %s out gave other decisions or commands than a correct clock", off)
			}
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// A wrong clock does not make a fresh reading stale: a silence that
		// stops one measurement short of the freshness bound never does.
		for _, off := range sourceOffsets(p) {
			r := quietAfter(t, off, 200*time.Second, p.SiteFreshness-every)
			r.SiteSilent(false)
			r.Run(300 * time.Second)
			if decidedStale(r) {
				t.Errorf("a source clock %s out: measurements judged stale though none was older than the freshness bound", off)
			}
			if _, ok := startedAt(r); !ok {
				t.Errorf("a source clock %s out: the load never started on its fresh surplus", off)
			}
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// A reading is stale once it is as old as the freshness bound, with a
		// correct clock or a wrong one alike.
		for _, off := range append([]time.Duration{0}, sourceOffsets(p)...) {
			r := quietAfter(t, off, 200*time.Second, 2*p.SiteFreshness)
			last := r.Epoch().Add(200 * time.Second)
			at, ok := firstStaleAfter(r, last)
			if !ok || at != last.Add(p.SiteFreshness) {
				t.Errorf("a source clock %s out: first stale decision at %v, want when the last reading was %s old (%v)", off, at.Sub(last), p.SiteFreshness, ok)
			}
		}
	})
}

// REQ-FRESHNESS-001.C3: a source that reports itself available but sends no
// readings is stale once the configured freshness bound has passed since its
// last reading.
func TestSilentSourceIsStaleOnceTheFreshnessBoundHasPassed(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	t.Run("positive", func(t *testing.T) {
		// Long silent, the measurements are stale, and the load, started on
		// the surplus before, is never raised.
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(3000)
		r.Run(200 * time.Second)
		before := r.LevelW()
		if before <= p.FloorW {
			t.Fatalf("the load runs at %v W, not above its floor, before the silence", before)
		}
		r.SiteSilent(true)
		r.Run(3 * p.SiteFreshness)
		if got := r.Binding(); got != "stale-measurements" {
			t.Errorf("binding after a long silence = %q, want stale-measurements", got)
		}
		for _, c := range r.Changes() {
			if c.At.After(r.Epoch().Add(200*time.Second)) && c.W > before {
				t.Errorf("raised to %v W on stale measurements", c.W)
			}
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// Silent for one measurement short of the bound: still fresh.
		r := quietAfter(t, 0, 200*time.Second, p.SiteFreshness-every)
		if decidedStale(r) {
			t.Errorf("measurements judged stale while the last reading was younger than %s", p.SiteFreshness)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// Fresh on every decision before the reading is as old as the bound,
		// stale on the first at or after it.
		r := quietAfter(t, 0, 200*time.Second, 2*p.SiteFreshness)
		last := r.Epoch().Add(200 * time.Second)
		for _, d := range r.Decisions() {
			if d.At.After(last) && d.At.Before(last.Add(p.SiteFreshness)) && d.Binding == "stale-measurements" {
				t.Errorf("stale at %v, before the last reading was %s old", d.At.Sub(last), p.SiteFreshness)
			}
		}
		if at, ok := firstStaleAfter(r, last); !ok || at != last.Add(p.SiteFreshness) {
			t.Errorf("first stale decision at %v, want %s after the last reading", at.Sub(last), p.SiteFreshness)
		}
	})
}

// replaying runs a rig whose site meter's readings arrive marked by the
// transport as buffered, retained or replayed, for the given time from the
// start, on a surplus that would start the load, and then unmarked.
func replaying(t *testing.T, marked time.Duration) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{})
	r.SiteReplayed(true)
	r.SetSurplus(3000)
	r.Run(marked)
	return r
}

// REQ-FRESHNESS-001.C2: a reading its source or the transport marks as
// buffered, retained or replayed is never counted as fresh, whenever it
// arrives. Only the site's readings reach the decision with such a mark on the
// shipped path (a broker's retained or replayed message), so they carry the
// clause here.
func TestReplayedReadingIsNeverFresh(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	t.Run("positive", func(t *testing.T) {
		// Every reading marked, for far longer than a start needs: the
		// measurements are stale throughout and the load is never started.
		r := replaying(t, p.StartTime+p.SiteFreshness)
		if got := r.Binding(); got != "stale-measurements" {
			t.Errorf("binding with only marked readings = %q, want stale-measurements", got)
		}
		if _, ok := startedAt(r); ok || maxLevel(r) != 0 {
			t.Errorf("the load was commanded up to %v W on readings marked replayed", maxLevel(r))
		}
		// Marked readings that arrive amid fresh ones count for no raise: a
		// surplus only they show leaves the running load where it was.
		on := settled(t, rs.Setup{}, 2500)
		level := on.LevelW()
		on.SiteReplayed(true)
		on.SetSurplus(6000)
		on.Run(p.SiteFreshness + 2*every)
		if on.Binding() != "stale-measurements" {
			t.Errorf("binding amid marked readings = %q, want stale-measurements", on.Binding())
		}
		if maxLevel(on) > level {
			t.Errorf("the load was raised from %v to %v W on marked readings", level, maxLevel(on))
		}
	})
	t.Run("battery reading alone", func(t *testing.T) {
		// A battery reading marked replayed while the grid's is clean is not
		// fresh either: the surplus is zero, and the load never starts.
		r := rs.New(t, rs.Setup{Battery: true})
		r.BatteryReplayed(true)
		r.SetSurplus(3000)
		r.Run(p.StartTime + p.SiteFreshness)
		if _, ok := startedAt(r); ok || maxLevel(r) != 0 {
			t.Errorf("the load was commanded up to %v W on a battery reading marked replayed", maxLevel(r))
		}
		// Unmarked again, the same site starts the load.
		r.BatteryReplayed(false)
		r.Run(10 * time.Minute)
		if _, ok := startedAt(r); !ok {
			t.Errorf("the load never started once the battery reading was unmarked")
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// The same readings, unmarked, are fresh: the load starts when a
		// start time has passed since the first.
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(3000)
		r.Run(10 * time.Minute)
		got, ok := startedAt(r)
		if !ok || got != every+p.StartTime {
			t.Errorf("started at %v (%v) on unmarked readings, want %v", got, ok, every+p.StartTime)
		}
		if decidedStale(r) {
			t.Errorf("unmarked readings were judged stale")
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// Marked readings carrying surplus for longer than a start needs
		// count toward nothing: the first unmarked one is fresh at once, and
		// a start time from it the load starts, no sooner.
		marked := p.StartTime + time.Minute
		r := replaying(t, marked)
		r.SiteReplayed(false)
		r.Run(10 * time.Minute)
		fresh := marked + every
		got, ok := startedAt(r)
		if !ok || got != fresh+p.StartTime {
			t.Errorf("started at %v (%v), want a start time after the first unmarked reading at %v (%v)", got, ok, fresh, fresh+p.StartTime)
		}
		for _, d := range r.Decisions() {
			if at := d.At.Sub(r.Epoch()); at >= fresh && d.Binding == "stale-measurements" {
				t.Errorf("stale at %v, after the first unmarked reading at %v", at, fresh)
			}
		}
	})
}
