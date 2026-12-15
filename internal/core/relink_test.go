package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// on is fresh inputs at now reported on the link established at link.
func on(in core.Inputs, link time.Time) core.Inputs {
	in.Link = link
	return in
}

// REQ-LINK-ESTABLISHMENT-001.C4: surplus sustained on one link is not used
// after the link is established anew, however brief the break and though the
// load never reported for as long as the loss bound: the start waits for
// surplus sustained over site measurements taken since. Without the break the
// same surplus starts the load as soon as it has lasted the start time.
func TestRelinkDropsSurplusEvidence(t *testing.T) {
	floor := coretest.Cfg.Load.FloorW
	start := func(relinkAt time.Duration) time.Duration {
		c := safetycheck.New(t)
		var st core.State
		link := coretest.T0
		for k := 0; k <= 60; k++ {
			at := time.Duration(k) * 5 * time.Second
			now := coretest.At(at)
			if relinkAt > 0 && at == relinkAt {
				link = now // a brief break: a new link, reporting at once
			}
			d, next := c.Decide(coretest.Cfg, on(drawing(now, st.Command.W()), link), st, now)
			if relinkAt > 0 && at == relinkAt && (!d.Command.None() || d.Binding != core.BindingLost) {
				t.Errorf("the decision on the new link: %+v, want it fed to the loss rule", d)
			}
			st = next
			if d.Command.W() > 0 {
				if relinkAt > 0 && d.Command.W() > floor {
					t.Errorf("started at %v W, above the %v W floor", d.Command.W(), floor)
				}
				return at
			}
		}
		t.Fatal("never started")
		return 0
	}
	plain := start(0)
	if plain > coretest.Cfg.Control.StartTime+5*time.Second {
		t.Fatalf("with no break the load started at %s, want once surplus lasted %s", plain, coretest.Cfg.Control.StartTime)
	}
	relinkAt := plain - 5*time.Second
	if got := start(relinkAt); got < relinkAt+coretest.Cfg.Control.StartTime {
		t.Errorf("after a new link at %s the load started at %s, resting on surplus from before the break", relinkAt, got)
	}
}

// REQ-LINK-ESTABLISHMENT-001.C3: a running load whose link is established
// anew is not commanded on that decision, and resumes at no more than its
// floor however much surplus there is; the same link reported again, or no
// link at all, is no new establishment.
func TestRelinkResumesAtNoMoreThanFloor(t *testing.T) {
	floor := coretest.Cfg.Load.FloorW
	c, st := running(t, 5000)
	link := coretest.T0
	now := coretest.At(15 * time.Second)
	d, st := c.Decide(coretest.Cfg, on(drawing(now, 5000), link), st, now)
	if d.Command.None() || d.Command.W() < floor {
		t.Fatalf("on its first link: %+v", d)
	}
	now = coretest.At(20 * time.Second)
	in := drawing(now, 5000)
	in.Link = time.Time{} // no link reported: not a new establishment
	if d, st = c.Decide(coretest.Cfg, in, st, now); d.Command.None() {
		t.Errorf("with no link reported: %+v, want it commanded as before", d)
	}
	now = coretest.At(25 * time.Second)
	if d, st = c.Decide(coretest.Cfg, on(drawing(now, 5000), link), st, now); d.Command.None() {
		t.Errorf("on the same link again: %+v, want it commanded as before", d)
	}
	link2 := coretest.At(28 * time.Second)
	now = coretest.At(30 * time.Second)
	run := on(drawing(now, 5000), link2)
	run.RunState = protect.Running
	run.Site.Grid = coretest.R(-9000, now)
	if d, st = c.Decide(coretest.Cfg, run, st, now); !d.Command.None() || !d.Conditions.Lost {
		t.Fatalf("on a new link: %+v, want a lost decision", d)
	}
	for k := 1; k <= 3; k++ {
		now = now.Add(5 * time.Second)
		run = on(drawing(now, st.Command.W()), link2)
		run.RunState = protect.Running
		run.Site.Grid = coretest.R(-9000, now)
		d, st = c.Decide(coretest.Cfg, run, st, now)
		if k == 1 && (d.Command.None() || d.Command.W() > floor) {
			t.Errorf("its return on the new link: %+v, want it at no more than its %v W floor", d, floor)
		}
	}
}

// REQ-LINK-ESTABLISHMENT-001.C3: the record a holder keeps of whether the
// load runs takes a new link as a lost stretch, once, and the load returns on
// the next decision not held running.
func TestRelinkTrackedAsLost(t *testing.T) {
	cfg := coretest.Cfg
	link := coretest.T0
	now := coretest.At(5 * time.Second)
	in := on(drawing(now, 3000), link)
	in.RunState = protect.Running
	rec := cfg.Track(core.Record{}, in, core.Level(3000), now)
	if !rec.Held() {
		t.Fatalf("running on its first link: %+v, want it held running", rec)
	}
	now = coretest.At(10 * time.Second)
	in = on(drawing(now, 3000), now)
	in.RunState = protect.Running
	rec = cfg.Track(rec, in, core.Level(3000), now)
	if !rec.Lost || rec.Held() {
		t.Errorf("on a new link: %+v, want a lost stretch", rec)
	}
	if again := cfg.Track(rec, in, core.Level(3000), now); again.Lost {
		t.Errorf("the new link tracked again: %+v, want it returned", again)
	}
	if !core.Relinked(coretest.T0, now) || core.Relinked(time.Time{}, now) || core.Relinked(now, time.Time{}) ||
		core.Relinked(now, now) {
		t.Error("Relinked judges a link wrongly")
	}
}
