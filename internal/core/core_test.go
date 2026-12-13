package core_test

import (
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

var cfg = core.Config{
	Site: site.Config{Grid: site.Bounds{MaxAge: 60 * time.Second, Min: -30000, Max: 30000}, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second},
	Load: core.Load{FloorW: 1400, Draw: site.Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}},
	Control: continuous.Config{
		MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second,
		ExportMarginW: 100, HysteresisW: 50,
		StartTime:    60 * time.Second,
		EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: 60 * time.Second,
		ToleranceW: 300, UnderdrawTime: 45 * time.Second, HeadroomW: 400,
		FloorHoldTime: 5 * time.Minute,
	},
	StaleGrace: 2 * time.Minute,
	LossBound:  time.Minute,
}

func r(w float64, received time.Time) site.Reading { return site.Reading{Value: w, Received: received} }

// fresh is a tick's inputs with every measurement received at now, for an
// available load that reported at now and whose fail-safe is confirmed armed.
func fresh(now time.Time) core.Inputs {
	return core.Inputs{Site: site.Inputs{Grid: r(-3000, now), PV: r(4000, now)}, LoadDraw: r(0, now), Available: true,
		LastReport: now, FailSafeConfirmed: true}
}

// staleInputs are the ways a measurement the command relies on can be stale.
func staleInputs(now time.Time) map[string]core.Inputs {
	out := map[string]core.Inputs{}
	set := func(name string, f func(*core.Inputs)) {
		in := fresh(now)
		f(&in)
		out[name] = in
	}
	set("grid missing", func(in *core.Inputs) { in.Site.Grid = site.Reading{} })
	set("grid too old", func(in *core.Inputs) { in.Site.Grid.Received = now.Add(-time.Minute) })
	set("grid non-numeric", func(in *core.Inputs) { in.Site.Grid.Value = math.NaN() })
	set("grid implausible", func(in *core.Inputs) { in.Site.Grid.Value = -31000 })
	set("grid replayed", func(in *core.Inputs) { in.Site.Grid.Replayed = true })
	set("draw missing", func(in *core.Inputs) { in.LoadDraw = site.Reading{} })
	set("draw too old", func(in *core.Inputs) { in.LoadDraw.Received = now.Add(-30 * time.Second) })
	set("draw non-numeric", func(in *core.Inputs) { in.LoadDraw.Value = math.Inf(1) })
	set("draw implausible", func(in *core.Inputs) { in.LoadDraw.Value = 20000 })
	set("draw replayed", func(in *core.Inputs) { in.LoadDraw.Replayed = true })
	set("both missing", func(in *core.Inputs) { in.Site, in.LoadDraw = site.Inputs{}, site.Reading{} })
	return out
}

// OBL-SAFETY-001, DEF-BINDING-CONSTRAINT: while a measurement the command relies on is
// stale, the decision names stale measurements and holds or lowers the
// command, to at most the lower of the previous command and the floor.
// OBL-SAFETY-001.C12: within the stale grace, for a load whose
// demand entitles no grid draw.
func TestStaleHoldsOrLowersToFloor(t *testing.T) {
	for _, prevW := range []float64{0, 700, 1400, 3000, 7400} {
		want := math.Min(prevW, cfg.Load.FloorW)
		for name, in := range staleInputs(at(time.Minute)) {
			c := safetycheck.New(t)
			var prev core.State
			if prevW > 0 {
				c.StartFrom(core.Command{W: prevW}, t0)
				prev.Command = core.Command{W: prevW}
			}
			d, next := c.Decide(cfg, in, prev, at(time.Minute))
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
	d, _ := safetycheck.New(t).Decide(cfg, core.Inputs{Available: true, LastReport: t0, FailSafeConfirmed: true},
		core.State{}, t0)
	if d.Command.W != 0 || d.Binding != core.BindingStale {
		t.Errorf("first tick with nothing received: %+v", d)
	}
	d, _ = safetycheck.New(t).Decide(cfg, fresh(t0), core.State{}, t0)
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
			c.StartFrom(prev.Command, t0)
		}
		for k := 1; k <= 2; k++ { // 10 s: under the evidence minimum and the start time
			now := at(time.Duration(k) * 5 * time.Second)
			in := fresh(now)
			in.LoadDraw.Value = prevW
			in.Site.Grid.Value = -9000 // ample export throughout
			if k%2 == 0 {
				in.Site.PV = site.Reading{} // PV absent half the time
			} else {
				in.Site.PV.Received = t0.Add(-time.Hour) // and stale the rest
			}
			d, next := c.Decide(cfg, in, prev, now)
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
	stale := staleInputs(t0)
	names := make([]string, 0, len(stale))
	for n := range stale {
		names = append(names, n)
	}
	slices.Sort(names)
	for k := range 200 {
		now := at(time.Duration(k) * 5 * time.Second)
		in := fresh(now)
		if k%3 == 0 {
			in = staleInputs(now)[names[k%len(names)]]
		}
		d, next := c.Decide(cfg, in, prev, now)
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
	in := fresh(at(time.Minute))
	prev := core.State{Command: core.Command{W: 2000}, Run: site.Run{Start: t0, Last: at(55 * time.Second)}}
	inCopy, prevCopy, cfgCopy := in, prev, cfg
	prev.Window = site.Window{Samples: []site.Sample{{At: at(50 * time.Second), W: 3000, Mean: 3000}}}
	prevCopy.Window = site.Window{Samples: append([]site.Sample(nil), prev.Window.Samples...)}
	var first core.Decision
	var firstNext core.State
	for i := range 3 {
		c := safetycheck.New(t)
		c.StartFrom(prev.Command, t0)
		d, next := c.Decide(cfg, in, prev, at(time.Minute))
		if i == 0 {
			first, firstNext = d, next
		} else if !reflect.DeepEqual(d, first) || !reflect.DeepEqual(next, firstNext) {
			t.Errorf("call %d: %+v %+v, first call %+v %+v", i, d, next, first, firstNext)
		}
		time.Sleep(time.Millisecond) // wall time passes between calls; the result must not change
	}
	if !reflect.DeepEqual(in, inCopy) || !reflect.DeepEqual(prev, prevCopy) || cfg != cfgCopy {
		t.Error("the decision step changed its arguments")
	}
}

// DEC-LAYERED-PURE-DECISION-CORE: the step decides one tick at a time: a reading that
// arrives between ticks is used at the next tick, and a reading stamped after
// the tick's time is not used until a tick at or after it.
func TestReadingBetweenTicksUsedAtNextTick(t *testing.T) {
	c := safetycheck.New(t)
	var prev core.State
	in := core.Inputs{LoadDraw: r(0, t0), Available: true, LastReport: t0, FailSafeConfirmed: true} // no grid reading yet
	d, prev := c.Decide(cfg, in, prev, t0)
	if d.Binding != core.BindingStale {
		t.Fatalf("tick 1: %+v", d)
	}
	in.Site.Grid = r(-2000, at(2*time.Second)) // arrives between ticks
	d, prev = c.Decide(cfg, in, prev, at(time.Second))
	if d.Binding != core.BindingStale {
		t.Errorf("a reading stamped after the tick was used: %+v", d)
	}
	d, next := c.Decide(cfg, in, prev, at(5*time.Second))
	if d.Binding != core.BindingNoSustainedSurplus || !next.Run.Active() || next.Run.Start != at(2*time.Second) {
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
		now := at(time.Duration(k) * 5 * time.Second)
		_, st = c.Decide(cfg, fresh(now), st, now)
	}
	if st.Run.Duration() != 55*time.Second {
		t.Fatalf("run after a minute of fresh data: %+v", st.Run)
	}
	in := fresh(at(time.Minute))
	in.Site.Grid.Value = math.NaN()
	_, st = c.Decide(cfg, in, st, at(time.Minute))
	if st.Run.Active() {
		t.Fatalf("run survived stale site data: %+v", st.Run)
	}
	_, st = c.Decide(cfg, fresh(at(65*time.Second)), st, at(65*time.Second))
	if st.Run.Start != at(65*time.Second) || st.Run.Duration() != 0 {
		t.Errorf("run after the staleness: %+v", st.Run)
	}
}
