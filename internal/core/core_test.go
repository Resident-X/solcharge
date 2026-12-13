package core_test

import (
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// OBL-SAFETY-001, DEF-BINDING-CONSTRAINT: while a measurement the command relies on is
// stale, the decision names stale measurements and holds or lowers the
// command, to at most the lower of the previous command and the floor.
// OBL-SAFETY-001.C12: within the stale grace, for a load whose
// demand entitles no grid draw.
func TestStaleHoldsOrLowersToFloor(t *testing.T) {
	for _, prevW := range []float64{0, 700, 1400, 3000, 7400} {
		want := math.Min(prevW, coretest.Cfg.Load.FloorW)
		for name, in := range coretest.StaleInputs(coretest.At(time.Minute)) {
			c := safetycheck.New(t)
			var prev core.State
			if prevW > 0 {
				c.StartFrom(core.Command{W: prevW}, coretest.T0)
				prev.Command = core.Command{W: prevW}
			}
			d, next := c.Decide(coretest.Cfg, in, prev, coretest.At(time.Minute))
			if d.Binding != core.BindingStale || d.Command.W != want || next.Command != d.Command {
				t.Errorf("previous %v W, %s: decision %+v next %+v, want %v W naming %s", prevW, name, d, next.Command, want, core.BindingStale)
			}
		}
	}
}

// OBL-SAFETY-001, DEF-BINDING-CONSTRAINT: on the first tick, with no previous state, the
// previous command is off: a stale first tick stays off, and a fresh one
// holds off naming a lack of sustained surplus.
func TestFirstTickPreviousCommandIsOff(t *testing.T) {
	d, _ := safetycheck.New(t).Decide(coretest.Cfg, core.Inputs{Available: true, LastReport: coretest.T0, FailSafeConfirmed: true},
		core.State{}, coretest.T0)
	if d.Command.W != 0 || d.Binding != core.BindingStale {
		t.Errorf("first tick with nothing received: %+v", d)
	}
	d, _ = safetycheck.New(t).Decide(coretest.Cfg, coretest.Fresh(coretest.T0), core.State{}, coretest.T0)
	if d.Command.W != 0 || d.Binding != core.BindingNoSustainedSurplus {
		t.Errorf("first tick with fresh measurements: %+v", d)
	}
}

// DEF-BINDING-CONSTRAINT: when every measurement the command relies on is
// fresh but surplus has not yet been sustained long enough for any start or
// rise, the decision holds the previous command and names a lack of sustained
// surplus, however much surplus there is. A stale PV reading is not one the
// command relies on.
// REQ-RAISE-BOUND-001, REQ-START-SUSTAINED-001: the hold lasts until the evidence a
// rise or start needs has persisted.
func TestFreshHoldsNamingNoSustainedSurplus(t *testing.T) {
	for _, prevW := range []float64{0, 1400, 4600} {
		c := safetycheck.New(t)
		prev := core.State{Command: core.Command{W: prevW}}
		if prevW > 0 {
			c.StartFrom(prev.Command, coretest.T0)
		}
		for k := 1; k <= 2; k++ { // 10 s: under the evidence minimum and the start time
			now := coretest.At(time.Duration(k) * 5 * time.Second)
			in := coretest.Fresh(now)
			in.LoadDraw.Value = prevW
			in.Site.Grid.Value = -9000 // ample export throughout
			if k%2 == 0 {
				in.Site.PV = site.Reading{} // PV absent half the time
			} else {
				in.Site.PV.Received = coretest.T0.Add(-time.Hour) // and stale the rest
			}
			d, next := c.Decide(coretest.Cfg, in, prev, now)
			if d.Command.W != prevW || d.Binding != core.BindingNoSustainedSurplus {
				t.Fatalf("previous %v W, tick %d: %+v", prevW, k, d)
			}
			prev = next
		}
	}
}

// DEF-BINDING-CONSTRAINT: every decision names exactly one binding constraint
// from the documented set, across fresh, stale and mixed inputs.
func TestEveryDecisionNamesOneDocumentedBinding(t *testing.T) {
	set := core.Bindings()
	if !slices.Contains(set, core.BindingStale) || !slices.Contains(set, core.BindingNoSustainedSurplus) {
		t.Fatalf("documented set %v", set)
	}
	if u := slices.Compact(slices.Sorted(slices.Values(set))); len(u) != len(set) {
		t.Fatalf("documented set %v names a value twice", set)
	}
	c := safetycheck.New(t)
	var prev core.State
	stale := coretest.StaleInputs(coretest.T0)
	names := make([]string, 0, len(stale))
	for n := range stale {
		names = append(names, n)
	}
	slices.Sort(names)
	for k := range 200 {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		in := coretest.Fresh(now)
		if k%3 == 0 {
			in = coretest.StaleInputs(now)[names[k%len(names)]]
		}
		d, next := c.Decide(coretest.Cfg, in, prev, now)
		if d.Binding == "" || !slices.Contains(set, d.Binding) {
			t.Fatalf("tick %d: binding %q is not one of %v", k, d.Binding, set)
		}
		prev = next
	}
}

// DEC-LAYERED-PURE-DECISION-CORE: the decision step is a function of its arguments
// alone: the same configuration, inputs, state and time give the same
// decision and next state, whenever and however often it is called, and it
// does not change what it is given.
func TestDecideIsDeterministic(t *testing.T) {
	in := coretest.Fresh(coretest.At(time.Minute))
	prev := core.State{Command: core.Command{W: 2000}, Run: site.Run{Start: coretest.T0, Last: coretest.At(55 * time.Second)}}
	inCopy, prevCopy, cfgCopy := in, prev, coretest.Cfg
	prev.Window = site.Window{Samples: []site.Sample{{At: coretest.At(50 * time.Second), W: 3000, Mean: 3000}}}
	prevCopy.Window = site.Window{Samples: append([]site.Sample(nil), prev.Window.Samples...)}
	var first core.Decision
	var firstNext core.State
	for i := range 3 {
		c := safetycheck.New(t)
		c.StartFrom(prev.Command, coretest.T0)
		d, next := c.Decide(coretest.Cfg, in, prev, coretest.At(time.Minute))
		if i == 0 {
			first, firstNext = d, next
		} else if !reflect.DeepEqual(d, first) || !reflect.DeepEqual(next, firstNext) {
			t.Errorf("call %d: %+v %+v, first call %+v %+v", i, d, next, first, firstNext)
		}
		time.Sleep(time.Millisecond) // wall time passes between calls; the result must not change
	}
	if !reflect.DeepEqual(in, inCopy) || !reflect.DeepEqual(prev, prevCopy) || coretest.Cfg != cfgCopy {
		t.Error("the decision step changed its arguments")
	}
}

// DEC-LAYERED-PURE-DECISION-CORE: the step decides one tick at a time: a reading that
// arrives between ticks is used at the next tick, and a reading stamped after
// the tick's time is not used until a tick at or after it.
func TestReadingBetweenTicksUsedAtNextTick(t *testing.T) {
	c := safetycheck.New(t)
	var prev core.State
	in := core.Inputs{LoadDraw: coretest.R(0, coretest.T0), Available: true, LastReport: coretest.T0, FailSafeConfirmed: true} // no grid reading yet
	d, prev := c.Decide(coretest.Cfg, in, prev, coretest.T0)
	if d.Binding != core.BindingStale {
		t.Fatalf("tick 1: %+v", d)
	}
	in.Site.Grid = coretest.R(-2000, coretest.At(2*time.Second)) // arrives between ticks
	d, prev = c.Decide(coretest.Cfg, in, prev, coretest.At(time.Second))
	if d.Binding != core.BindingStale {
		t.Errorf("a reading stamped after the tick was used: %+v", d)
	}
	d, next := c.Decide(coretest.Cfg, in, prev, coretest.At(5*time.Second))
	if d.Binding != core.BindingNoSustainedSurplus || !next.Run.Active() || next.Run.Start != coretest.At(2*time.Second) {
		t.Errorf("the reading was not used at the next tick: %+v, run %+v", d, next.Run)
	}
}

// REQ-SUSTAINED-SURPLUS-001: the decision step carries the run of fresh site
// measurements in its state: stale site data ends it, and it restarts with
// the first fresh measurement after.
// REQ-SUSTAINED-SURPLUS-001.C1
func TestDecisionStateCarriesTheRun(t *testing.T) {
	c := safetycheck.New(t)
	var st core.State
	for k := range 12 {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		_, st = c.Decide(coretest.Cfg, coretest.Fresh(now), st, now)
	}
	if st.Run.Duration() != 55*time.Second {
		t.Fatalf("run after a minute of fresh data: %+v", st.Run)
	}
	in := coretest.Fresh(coretest.At(time.Minute))
	in.Site.Grid.Value = math.NaN()
	_, st = c.Decide(coretest.Cfg, in, st, coretest.At(time.Minute))
	if st.Run.Active() {
		t.Fatalf("run survived stale site data: %+v", st.Run)
	}
	_, st = c.Decide(coretest.Cfg, coretest.Fresh(coretest.At(65*time.Second)), st, coretest.At(65*time.Second))
	if st.Run.Start != coretest.At(65*time.Second) || st.Run.Duration() != 0 {
		t.Errorf("run after the staleness: %+v", st.Run)
	}
}
