package loop_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// stateOf is the state the latest observation gives for the named load.
func (p *pair) stateOf(n string) string {
	for _, v := range p.obs[len(p.obs)-1].Loads {
		if v.Name == n {
			return v.State
		}
	}
	return "<no such load>"
}

// REQ-BATTERY-DRAW-001.C4: a load held back because the battery covers the
// site's draw names the battery in its shown reason and is held; the same load
// on a battery site whose battery is not discharging, held for want of
// surplus, does not name it; a demand that may draw from the battery does not
// name it either.
func TestLoadHeldForTheBatteryNamesIt(t *testing.T) {
	min := func(fromBattery string) string {
		return daytime("car min", "car") + "      minimum_power_w: 1380\n      from_battery: " + fromBattery + "\n"
	}
	run := func(fromBattery string, batteryW float64) *pair {
		p := newPairOn(t, batterySite+van, min(fromBattery), "", "    - {load: car, demand: car min}\n")
		p.site.SetHouse(simsite.Constant(600))
		p.site.SetBattery(simsite.Constant(batteryW))
		p.run(15 * time.Minute)
		return p
	}
	p := run("false", 600)
	if got := p.reasonOf("car"); !strings.Contains(got, "battery") {
		t.Errorf("a load kept off a discharging battery shows %q, want it to name the battery", got)
	}
	if got := p.stateOf("car"); got != "held" {
		t.Errorf("the load kept off the battery is %q, want held", got)
	}
	// Near-miss: the battery is not discharging, and there is no surplus.
	q := run("false", 0)
	if got := q.reasonOf("car"); strings.Contains(got, "battery") {
		t.Errorf("a load held with the battery idle shows %q, want no battery named", got)
	}
	if got := run("true", 600).reasonOf("car"); strings.Contains(got, "battery") {
		t.Errorf("a demand that may draw from the battery shows %q, want no battery named", got)
	}
}

// REQ-BATTERY-DRAW-001.C4: through one run, the battery is named from the first
// decision after it starts discharging that holds the load back, and is no
// longer named from the first decision after it stops; the state is held
// throughout and the reason is the decision's own at every tick.
func TestBatteryIsNamedFromWhenItDischargesToWhenItStops(t *testing.T) {
	min := daytime("car min", "car") + "      minimum_power_w: 1380\n      from_battery: false\n"
	p := newPairOn(t, batterySite+van, min, "", "    - {load: car, demand: car min}\n")
	p.site.SetHouse(simsite.Constant(600))
	from, to := t0.Add(10*time.Minute), t0.Add(20*time.Minute)
	p.site.SetBattery(func(at time.Time) float64 {
		if !at.Before(from) && at.Before(to) {
			return 600
		}
		return 0
	})
	p.run(30 * time.Minute)
	const lag = 15 * time.Second // the longest a reading may take to reach a decision
	var firstHeld, lastNamed time.Time
	var before, during, after int
	for _, o := range p.obs {
		v, has := p.viewAt(o, "car")
		if !has {
			continue
		}
		named := strings.Contains(v.Reason, "battery")
		switch {
		case o.At.Before(from):
			before++
			if named {
				t.Errorf("%s: before the battery discharges the reason names it: %q", o.At.Sub(t0), v.Reason)
			}
		case o.At.Before(to):
			// From the first decision at which the battery holds the load back, every
			// decision names it and the load is held.
			if firstHeld.IsZero() && v.State == "held" {
				firstHeld = o.At
			}
			if !firstHeld.IsZero() {
				during++
				if !named || v.State != "held" {
					t.Errorf("%s: while the battery holds the load back it is %q reading %q, want held naming it", o.At.Sub(t0), v.State, v.Reason)
				}
			}
		case o.At.Before(to.Add(lag)):
			// The decisions that may still see the last reading of the discharge.
		default:
			after++
			if named {
				t.Errorf("%s: after the battery stopped the reason still names it: %q", o.At.Sub(t0), v.Reason)
			}
		}
		if named {
			lastNamed = o.At
		}
	}
	if before == 0 || during == 0 || after == 0 || firstHeld.IsZero() {
		t.Fatalf("the run did not cross the transitions: before %d during %d after %d, first held %s", before, during, after, firstHeld)
	}
	if firstHeld.After(from.Add(time.Minute)) {
		t.Errorf("the battery first holds the load back at %s, want within a minute of the discharge starting at %s", firstHeld.Sub(t0), from.Sub(t0))
	}
	if lastNamed.Before(to.Add(-lag)) || lastNamed.After(to.Add(lag)) {
		t.Errorf("the battery is last named at %s, want within one reading of its stopping at %s", lastNamed.Sub(t0), to.Sub(t0))
	}
}

// viewAt is the named load's view in the observation.
func (p *pair) viewAt(o loop.Observation, n string) (loop.LoadView, bool) {
	for _, v := range o.Loads {
		if v.Name == n {
			return v, true
		}
	}
	return loop.LoadView{}, false
}

// REQ-HA-LOAD-PROGRESS-001.C3: through the decisions, a load with a target is
// running while it is just short, is shown reached from the first decision at
// which its target is met and stays reached over it, and is shown off from the
// decision at which the demand's window ends.
func TestStateFollowsATargetThroughItsDecisions(t *testing.T) {
	var obs []loop.Observation
	r := newRigAt(t, t0.Add(35*time.Minute), windowText(targeted), load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.Observe = func(ob loop.Observation) { obs = append(obs, ob) }
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	stop := r.meter(time.Second)
	defer stop()
	defer r.loop.Stop()
	latest := func() (string, time.Time) {
		l := obs[len(obs)-1]
		for _, v := range l.Loads {
			if v.Name == "car" {
				return v.State, l.At
			}
		}
		return "<none>", l.At
	}
	step := func(wh float64, want string) {
		t.Helper()
		registerAt(r, wh)
		r.clock.Advance(15 * time.Second) // more than one decision after the reading
		if got, _ := latest(); got != want {
			t.Errorf("at %.1f Wh the load is %q, want %q", wh, got, want)
		}
	}
	registerAt(r, 0)
	r.clock.Advance(15 * time.Second)
	if got, _ := latest(); got != "running" {
		t.Fatalf("a load under its demand with no energy yet is %q, want running", got)
	}
	step(999.9, "running")  // just short of the 1000 Wh target
	step(1000, "reached")   // at it
	step(1000.1, "reached") // over it
	step(1500, "reached")
	// The window ends at 15:00 local, 4 h after t0: the load is off from the
	// first decision after it, and was reached at the last before it.
	r.clock.Advance(3*time.Hour + 25*time.Minute - 5*15*time.Second - time.Minute) // a minute before it ends
	if got, _ := latest(); got != "reached" {
		t.Errorf("before the window ends the load is %q, want reached", got)
	}
	r.clock.Advance(10 * time.Minute)
	if got, _ := latest(); got != "off" {
		t.Errorf("after the window ends the load is %q, want off", got)
	}
}

// stateRig is a rig at 11:35 local on the targeted demand (window 11:30 to
// 15:00, target 1 kWh) whose observations are kept, its meter delivering a
// reading every second. A one-off request reaches the loop through
// loop.Request, the entry the scenario rig and the parity harness use.
func stateRig(t *testing.T, obs *[]loop.Observation) (*rig, func()) {
	t.Helper()
	r := newRigAt(t, t0.Add(35*time.Minute), windowText(targeted), load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.Observe = func(ob loop.Observation) { *obs = append(*obs, ob) }
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	stop := r.meter(time.Second)
	return r, func() { stop(); r.loop.Stop() }
}

func lastState(obs []loop.Observation) string {
	for _, v := range obs[len(obs)-1].Loads {
		if v.Name == "car" {
			return v.State
		}
	}
	return "<none>"
}

// REQ-HA-LOAD-PROGRESS-001.C3: a reached load leaves reached at the first
// decision after each exit: a forced run starts (running, never reached, and
// back to reached when it is withdrawn), a stop request is accepted (off), and
// the demand's window ends (off, at the first decision at or after its end).
func TestStateLeavesReachedAtTheFirstDecisionOfEachExit(t *testing.T) {
	var obs []loop.Observation
	r, done := stateRig(t, &obs)
	defer done()
	registerAt(r, 0)
	r.clock.Advance(15 * time.Second)
	registerAt(r, 1500)
	r.clock.Advance(15 * time.Second)
	if got := lastState(obs); got != "reached" {
		t.Fatalf("over its target the load is %q, want reached", got)
	}
	// Forced run accepted: running at that very decision.
	if err := r.loop.Request("car", request.Request{Kind: request.Forced, W: 3000, For: 2 * time.Hour}); err != nil {
		t.Fatalf("forced run refused: %v", err)
	}
	if got := lastState(obs); got != "running" {
		t.Errorf("at the decision accepting a forced run the load is %q, want running", got)
	}
	r.clock.Advance(15 * time.Second)
	if got := lastState(obs); got != "running" {
		t.Errorf("during the forced run the load is %q, want running", got)
	}
	if err := r.loop.Withdraw("car", request.Forced); err != nil {
		t.Fatalf("withdrawing the forced run: %v", err)
	}
	if got := lastState(obs); got != "reached" {
		t.Errorf("at the decision withdrawing the forced run the load is %q, want reached", got)
	}
	// A stop request on a reached load: off.
	if err := r.loop.Request("car", request.Request{Kind: request.Stop}); err != nil {
		t.Fatalf("stop refused: %v", err)
	}
	if got := lastState(obs); got != "off" {
		t.Errorf("at the decision accepting a stop the load is %q, want off", got)
	}
	if err := r.loop.Withdraw("car", request.Stop); err != nil {
		t.Fatalf("withdrawing the stop: %v", err)
	}
	r.clock.Advance(15 * time.Second)
	if got := lastState(obs); got != "reached" {
		t.Fatalf("with the requests withdrawn the load is %q, want reached", got)
	}
	// The window ends at 15:00 local (t0+4h): reached at the last decision
	// before it, off at the first at or after it.
	end := t0.Add(4 * time.Hour)
	r.clock.Advance(end.Sub(r.clock.Now()) + 5*time.Second)
	var before, first string
	var firstAt time.Time
	for _, o := range obs {
		for _, v := range o.Loads {
			if v.Name != "car" {
				continue
			}
			if o.At.Before(end) {
				before = v.State
			} else if firstAt.IsZero() {
				first, firstAt = v.State, o.At
			}
		}
	}
	if before != "reached" {
		t.Errorf("at the last decision before the window ends the load is %q, want reached", before)
	}
	if firstAt.IsZero() || first != "off" || firstAt.Sub(end) > 2*time.Second {
		t.Errorf("at the first decision at or after the window end (%s after it) the load is %q, want off", firstAt.Sub(end), first)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C3: a forced run that a stale reading floors at 0 W
// is held, not running, reached or off.
func TestForcedRunFlooredAtZeroByAStaleReadingIsHeld(t *testing.T) {
	var obs []loop.Observation
	r := newRigAt(t, t0.Add(35*time.Minute), windowText(targeted), load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.Observe = func(ob loop.Observation) { obs = append(obs, ob) }
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	defer r.loop.Stop()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(15 * time.Second)
	registerAt(r, 1500)
	r.clock.Advance(15 * time.Second)
	stop() // the readings stop: the next ones are stale
	r.clock.Advance(10 * time.Minute)
	if err := r.loop.Request("car", request.Request{Kind: request.Forced, W: 3000, For: 2 * time.Hour}); err != nil {
		t.Fatalf("forced run refused: %v", err)
	}
	v, _ := (&pair{obs: obs}).viewAt(obs[len(obs)-1], "car")
	if v.State != "held" {
		t.Errorf("a forced run on stale readings is %q (%q), want held", v.State, v.Reason)
	}
}

// secondWindow is a second standing demand on the car whose window opens at
// the given local time, with a target the car's energy cannot reach.
func secondWindow(from string) string {
	return targeted + `    - name: evening
      load: car
      days: [mon]
      from: "` + from + `"
      until: "15:00"
      minimum_power_w: 1500
      target_kwh: 50
`
}

// REQ-HA-LOAD-PROGRESS-001.C2: a reached load leaves reached when its demand
// changes: with a second standing demand whose window opens later, the state is
// reached at the last decision before that window opens and running or held,
// whatever the decision commands, from the first decision at or after it. A
// second window not yet open leaves it reached.
func TestStateLeavesReachedWhenASecondDemandWindowOpens(t *testing.T) {
	open := t0.Add(90 * time.Minute) // 12:30 local (t0 is 11:00)
	var obs []loop.Observation
	r := newRigAt(t, t0.Add(35*time.Minute), windowText(secondWindow("12:30")), load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.Observe = func(ob loop.Observation) { obs = append(obs, ob) }
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	stop := r.meter(time.Second)
	defer func() { stop(); r.loop.Stop() }()
	registerAt(r, 0)
	r.clock.Advance(15 * time.Second)
	registerAt(r, 1500) // the first demand's target is met
	r.clock.Advance(15 * time.Second)
	if got := lastState(obs); got != "reached" {
		t.Fatalf("with the first target met and the second window not open the load is %q, want reached", got)
	}
	// Near-miss: just short of the opening, still reached at every decision.
	r.clock.Advance(open.Add(-10 * time.Second).Sub(r.clock.Now()))
	if got := lastState(obs); got != "reached" {
		t.Errorf("just before the second window opens the load is %q, want reached", got)
	}
	r.clock.Advance(open.Add(10 * time.Second).Sub(r.clock.Now()))
	var before, first string
	var firstAt time.Time
	for _, o := range obs {
		v, ok := (&pair{}).viewAt(o, "car")
		if !ok {
			continue
		}
		switch {
		case o.At.Before(open):
			before = v.State
			if v.State != "reached" && !o.At.Before(t0.Add(35*time.Minute+30*time.Second)) {
				t.Errorf("%s before the second window opens the load is %q, want reached", open.Sub(o.At), v.State)
			}
		case firstAt.IsZero():
			first, firstAt = v.State, o.At
		}
	}
	if before != "reached" {
		t.Errorf("at the last decision before the second window opens the load is %q, want reached", before)
	}
	if firstAt.IsZero() || firstAt.Sub(open) > 2*time.Second || (first != "running" && first != "held") {
		t.Errorf("at the first decision at or after the opening (%s after it) the load is %q, want running or held", firstAt.Sub(open), first)
	}
}

// stopRun runs the pair with a stop made at t0+10m, with the end given (zero:
// none), and withdrawn at withdraw after t0 when that is set; the reason the
// load shows at each decision is read from the published observations.
func stopRun(t *testing.T, until time.Time, withdraw time.Duration) map[time.Time]string {
	t.Helper()
	p := newPairOn(t, fixture+van, daytime("car solar", "car"), "", "    - {load: car, demand: car solar}\n")
	p.site.SetHouse(simsite.Constant(300))
	p.site.SetSolar(simsite.Constant(5000))
	p.loop.Start()
	stop := p.site.Meter(5*time.Second, func(_ site.Reading) {
		switch now := p.clock.Now(); {
		case now.Equal(t0.Add(10 * time.Minute)):
			if err := p.loop.Request("car", request.Request{Kind: request.Stop, Until: until}); err != nil {
				t.Errorf("the stop was refused: %v", err)
			}
		case withdraw > 0 && now.Equal(t0.Add(withdraw)):
			if err := p.loop.Withdraw("car", request.Stop); err != nil {
				t.Error(err)
			}
		}
		p.loop.Measured()
	})
	p.clock.Advance(30 * time.Minute)
	stop()
	p.loop.Stop()
	out := map[time.Time]string{}
	for _, o := range p.obs {
		if v, ok := p.viewAt(o, "car"); ok {
			out[o.At] = v.Reason
		}
	}
	return out
}

// stopNamedAt is whether the reason is the stop's name.
func stopNamedAt(r string) bool { return strings.HasPrefix(r, "Stopped at the household's request") }

// decisionEvery is the loop's cadence of decisions on the simulated site.
const decisionEvery = 2500 * time.Millisecond

// namedSpan is the first and the last decision at which the stop is named, and
// whether every decision between them names it.
func namedSpan(got map[time.Time]string) (first, last time.Time, unbroken bool) {
	unbroken = true
	for at, r := range got {
		if !stopNamedAt(r) {
			continue
		}
		if first.IsZero() || at.Before(first) {
			first = at
		}
		if at.After(last) {
			last = at
		}
	}
	for at := first; !first.IsZero() && at.Before(last); at = at.Add(decisionEvery) {
		if !stopNamedAt(got[at]) {
			unbroken = false
		}
	}
	return first, last, unbroken
}

// REQ-HA-LOAD-PROGRESS-001.C5: through the loop and its published view, a stop
// with an end is named as stopped with that end from the very decision it takes
// effect up to the decision just before its end, and is not named at the end
// instant; a stop with no end says it lasts until its session ends or it is
// withdrawn and names no clock end, and is named up to the decision just before
// it is withdrawn and not at that decision.
func TestAStopIsShownInTheReasonUntilItLapsesOrIsWithdrawn(t *testing.T) {
	stopAt := t0.Add(10 * time.Minute)
	end := t0.Add(20 * time.Minute)
	got := stopRun(t, end, 0)
	first, last, unbroken := namedSpan(got)
	if !first.Equal(stopAt) || !last.Equal(end.Add(-decisionEvery)) || !unbroken {
		t.Errorf("a stop with an end is named from %s to %s (unbroken %v), want %s to %s", first, last, unbroken, stopAt, end.Add(-decisionEvery))
	}
	for at, r := range got {
		if stopNamedAt(r) && !strings.Contains(r, "until 11:20 today") {
			t.Errorf("at %s the stop says %q, want its stated end", at, r)
		}
	}
	if r, ok := got[end]; !ok || stopNamedAt(r) {
		t.Errorf("at its end the reason is %q (decided %v), want the stop not named", r, ok)
	}
	// No end, withdrawn at 10:20: named to the decision before, gone at it.
	w := stopRun(t, time.Time{}, 20*time.Minute)
	wd := t0.Add(20 * time.Minute)
	first, last, unbroken = namedSpan(w)
	if !first.Equal(stopAt) || !last.Equal(wd.Add(-decisionEvery)) || !unbroken {
		t.Errorf("a withdrawn stop is named from %s to %s (unbroken %v), want %s to %s", first, last, unbroken, stopAt, wd.Add(-decisionEvery))
	}
	for at, r := range w {
		if stopNamedAt(r) && r != "Stopped at the household's request. It holds until its session ends or it is withdrawn." {
			t.Errorf("at %s a stop with no end says %q", at, r)
		}
	}
	if r, ok := w[wd]; !ok || stopNamedAt(r) {
		t.Errorf("at the withdrawal the reason is %q (decided %v), want the stop not named", r, ok)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C5: through the loop, a stop on a load without
// sessions says it lasts until withdrawn, naming no session and no clock end,
// from the decision it takes effect to the decision just before it is
// withdrawn, and the name is gone at the withdrawal.
func TestAStopOnALoadWithoutSessionsSaysUntilWithdrawnThroughTheLoop(t *testing.T) {
	d := newDuoWith(t, t0, daytime("water", "heater")+daytime("sun", "car"), heaterFirst, protect.Declared{}, t.TempDir(),
		func(hd *device.Declaration) { hd.AlwaysAvailable = true })
	stopAt, wd := t0.Add(10*time.Minute), t0.Add(20*time.Minute)
	d.site.SetHouse(simsite.Constant(300))
	d.site.SetSolar(simsite.Constant(5000))
	d.loop.Start()
	t.Cleanup(d.loop.Stop)
	stop := d.site.Meter(5*time.Second, func(site.Reading) {
		switch now := d.clock.Now(); {
		case now.Equal(stopAt):
			if err := d.loop.Request("heater", request.Request{Kind: request.Stop}); err != nil {
				t.Errorf("the stop was refused: %v", err)
			}
		case now.Equal(wd):
			if err := d.loop.Withdraw("heater", request.Stop); err != nil {
				t.Error(err)
			}
		}
		d.loop.Measured()
	})
	d.clock.Advance(30 * time.Minute)
	stop()
	d.heaterObs.mu.Lock()
	defer d.heaterObs.mu.Unlock()
	first, last, unbroken := namedSpan(d.heaterObs.by)
	if !first.Equal(stopAt) || !last.Equal(wd.Add(-decisionEvery)) || !unbroken {
		t.Errorf("the stop is named from %s to %s (unbroken %v), want %s to %s", first, last, unbroken, stopAt, wd.Add(-decisionEvery))
	}
	for at, r := range d.heaterObs.by {
		if stopNamedAt(r) && r != "Stopped at the household's request. It holds until withdrawn." {
			t.Errorf("at %s a stop on a load without sessions says %q", at, r)
		}
	}
	if r, ok := d.heaterObs.by[wd]; !ok || stopNamedAt(r) {
		t.Errorf("at the withdrawal the reason is %q (decided %v), want the stop not named", r, ok)
	}
}

// heaterStopRun runs the heater (an on/off load with no sessions) under a
// declared minimum on time of ten minutes, with a stop made at t0+stopAfter
// that states the end given (zero: none), and returns the reason it shows at
// each decision.
func heaterStopRun(t *testing.T, stopAfter time.Duration, until time.Time) map[time.Time]string {
	t.Helper()
	return heaterStopRunFrom(t, t0, stopAfter, until)
}

// heaterStopRunFrom is heaterStopRun on a clock started at start, which is t0
// as the host's own zone reads it.
func heaterStopRunFrom(t *testing.T, start time.Time, stopAfter time.Duration, until time.Time) map[time.Time]string {
	t.Helper()
	d := newDuoWith(t, start, daytime("water", "heater")+daytime("sun", "car"), heaterFirst, protect.Declared{MinOn: 10 * time.Minute}, t.TempDir(),
		func(hd *device.Declaration) { hd.AlwaysAvailable = true })
	d.site.SetHouse(simsite.Constant(300))
	d.site.SetSolar(simsite.Constant(5000))
	d.loop.Start()
	t.Cleanup(d.loop.Stop)
	stop := d.site.Meter(5*time.Second, func(site.Reading) {
		if d.clock.Now().Equal(t0.Add(stopAfter)) {
			if err := d.loop.Request("heater", request.Request{Kind: request.Stop, Until: until}); err != nil {
				t.Errorf("the stop was refused: %v", err)
			}
		}
		d.loop.Measured()
	})
	d.clock.Advance(40 * time.Minute)
	stop()
	d.heaterObs.mu.Lock()
	defer d.heaterObs.mu.Unlock()
	out := map[time.Time]string{}
	for at, r := range d.heaterObs.by {
		out[at] = r
	}
	return out
}

// pendingAt is whether the reason says a stop is waiting on a protection.
func pendingAt(r string) bool { return strings.Contains(r, "The stop asked for takes effect") }

// REQ-HA-LOAD-PROGRESS-001.C5, DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN:
// through the loop and its published view, a stop made under a load's minimum
// on time shows the protection's words with the stop pending at every decision
// of the hold, and is named stopped from the first decision at or after the
// protection ends. A stop that states an end at or before the protection's end
// never takes effect, so it shows the protection's words alone; one ending a
// decision after it is pending, then named. The pending reason fits the
// published state or is cut at a word.
func TestAStopUnderAMinimumOnTimeIsPendingThenNamedThroughThePublishedView(t *testing.T) {
	t.Parallel()
	holdEnd := t0.Add(12*time.Minute + 5*time.Second)
	stopAt := t0.Add(8 * time.Minute)
	got := heaterStopRun(t, 8*time.Minute, time.Time{})
	pending := 0
	for at, r := range got {
		switch {
		case at.Before(stopAt):
		case at.Before(holdEnd):
			if !pendingAt(r) || !strings.Contains(r, "minimum on time") || stopNamedAt(r) {
				t.Errorf("at %s in the hold the reason is %q, want the protection's words with the stop pending", at.Sub(t0), r)
			}
			pending++
			if cut := ha.StateWords(r); utf8.RuneCountInString(cut) > ha.MaxStateChars ||
				(cut != r && (!strings.HasSuffix(cut, "…") || strings.HasSuffix(strings.TrimSuffix(cut, "…"), " "))) {
				t.Errorf("the published state %q is not a clean cut of %q", cut, r)
			}
		case at.Before(holdEnd.Add(time.Minute)):
			if !stopNamedAt(r) || pendingAt(r) {
				t.Errorf("at %s after the hold the reason is %q, want the stop named", at.Sub(t0), r)
			}
		}
	}
	if pending == 0 {
		t.Fatal("no decision showed the stop pending")
	}
	if r := got[holdEnd]; !stopNamedAt(r) {
		t.Errorf("at the protection's end the reason is %q, want the stop named", r)
	}
	if r := got[holdEnd.Add(-decisionEvery)]; !pendingAt(r) {
		t.Errorf("at the decision before the protection's end the reason is %q, want pending", r)
	}

	// Near-misses: an end before the protection's, and exactly at it.
	for name, until := range map[string]time.Time{"before": holdEnd.Add(-time.Minute), "at": holdEnd} {
		for at, r := range heaterStopRun(t, 8*time.Minute, until) {
			if pendingAt(r) {
				t.Errorf("a stop ending %s the protection's end shows %q at %s, want the protection's words alone", name, r, at.Sub(t0))
			}
			if at.After(stopAt) && at.Before(until) && !strings.Contains(r, "minimum on time") {
				t.Errorf("a stop ending %s the protection's end shows %q at %s, want the protection's words", name, r, at.Sub(t0))
			}
		}
	}
	// Boundary: an end a decision after the protection's is pending, then named.
	b := heaterStopRun(t, 8*time.Minute, holdEnd.Add(5*time.Second))
	if r := b[holdEnd.Add(-decisionEvery)]; !pendingAt(r) {
		t.Errorf("a stop ending a decision after the protection shows %q at the decision before its end, want pending", r)
	}
	if r := b[holdEnd]; !stopNamedAt(r) || !strings.Contains(r, "11:12 today") {
		t.Errorf("a stop ending a decision after the protection shows %q at its end, want it named with its end", r)
	}
}
