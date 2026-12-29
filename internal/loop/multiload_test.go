package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// van is a second charger on its own circuit, described in the installation
// file beside the car.
const van = `  - name: van
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    charge_point_id: cp-2
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
`

// daytime is a surplus-only demand of a load through the day (2026-06-01 is a
// Monday; t0 is 11:00 local).
func daytime(name, loadName string) string {
	return "    - name: " + name + "\n      load: " + loadName + "\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n"
}

// pair is two loads on the simulated site, the installation read from the
// file as the program reads it, and every decision of each recorded.
type pair struct {
	clock    *simsite.Virtual
	site     *simsite.Site
	car, van *loadtest.Memory
	rec      map[string]*recorder
	loop     *loop.Loop
	paths    load.Paths
	obs      []loop.Observation // every decision's observation, in order
}

// newPair reads the installation of the car and the van with the given
// standing policy (demands, forced runs, then the priority list) and builds the loop over it.
func newPair(t *testing.T, demands, forced, priority string) *pair {
	t.Helper()
	return newPairOn(t, fixture+van, demands, forced, priority)
}

// newPairOn is newPair on the installation text given for the site and both loads.
func newPairOn(t *testing.T, base, demands, forced, priority string) *pair {
	t.Helper()
	text := base + "standing_policy:\n  demands:\n" + demands + forced + "  priority:\n" + priority
	inst, rep := config.Parse([]byte(text), device.Compiled())
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	return newPairFor(t, inst)
}

// newPairFor is newPair on an installation already read, of loads car and van.
func newPairFor(t *testing.T, inst *config.Installation) *pair {
	t.Helper()
	return newPairAt(t, t0, inst)
}

// newPairIn is newPairOn, with no forced runs, on a clock started at start.
func newPairIn(t *testing.T, start time.Time, base, demands, priority string) *pair {
	t.Helper()
	inst, rep := config.Parse([]byte(base+"standing_policy:\n  demands:\n"+demands+"  priority:\n"+priority), device.Compiled())
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	return newPairAt(t, start, inst)
}

// newPairAt is newPairFor on a clock started at start.
func newPairAt(t *testing.T, start time.Time, inst *config.Installation) *pair {
	t.Helper()
	return newPairPassing(t, start, inst, load.Passes{"car": true, "van": true})
}

// newPairPassing is newPairAt with the commissioning passes given.
func newPairPassing(t *testing.T, start time.Time, inst *config.Installation, passes load.Passes) *pair {
	t.Helper()
	if n := len(inst.Loads()); n != 2 {
		t.Fatalf("the installation describes %d loads, want 2", n)
	}
	c := simsite.NewVirtual(start)
	s := simsite.New(c)
	s.SetBatteryThreshold(inst.Policy().Battery.Threshold())
	p := &pair{clock: c, site: s, rec: map[string]*recorder{}}
	p.car, p.van = loadtest.Following(c.Now, start.Add(-time.Hour)), loadtest.Following(c.Now, start.Add(-time.Hour))
	s.Register(p.car)
	s.Register(p.van)
	loads, err := load.New(inst, c, s, map[string]load.Driver{"car": p.car, "van": p.van})
	if err != nil {
		t.Fatal(err)
	}
	p.paths = loads
	for _, n := range []string{"car", "van"} {
		check := safetycheck.New(t)
		check.Gated()
		p.rec[n] = &recorder{check: check, clock: c}
	}
	p.loop = loop.New(loop.Options{Clock: c, Loads: loads.Control, Log: &strings.Builder{},
		Observe: func(o loop.Observation) { p.obs = append(p.obs, o) },
		Steps:   func(n string) loop.Step { return p.rec[n] }, Passes: passes})
	return p
}

// run drives the loop for d with the site meter reading every 5 s.
func (p *pair) run(d time.Duration) {
	p.loop.Start()
	stop := p.site.Meter(5*time.Second, func(_ site.Reading) { p.loop.Measured() })
	p.clock.Advance(d)
	stop()
	p.loop.Stop()
}

// raises is, for each decision time, the loads whose passed command rose.
func (p *pair) raises() map[time.Time][]string {
	out := map[time.Time][]string{}
	for n, r := range p.rec {
		for _, d := range r.decisions() {
			if d.sent && d.cmd.W() > d.prev.Command.W() {
				out[d.at] = append(out[d.at], n)
			}
		}
	}
	return out
}

// firstOn is when the load was first passed a command above off, zero if never.
func (p *pair) firstOn(n string) time.Time {
	for _, d := range p.rec[n].decisions() {
		if d.sent && d.cmd.W() > 0 {
			return d.at
		}
	}
	return time.Time{}
}

// stoppedAfterStart is whether the load was started and later passed off.
func (p *pair) stoppedAfterStart(n string) bool {
	on := false
	for _, d := range p.rec[n].decisions() {
		if !d.sent {
			continue
		}
		if d.cmd.W() > 0 {
			on = true
		} else if on {
			return true
		}
	}
	return false
}

// The installation of two loads is read from a file, and both loads are
// decided on.
//
// REQ-START-SUSTAINED-001.C3, REQ-GUARANTEED-DRAW-FIRST-001.C2: with two
// surplus-only demands and surplus for both, at most one load is started or
// raised in any step, the higher-ranked first, and together they draw no more
// than the surplus the site measures.
func TestSeveralLoadsAreRaisedOneAtATimeInRankOrder(t *testing.T) {
	p := newPair(t, daytime("car solar", "car")+daytime("van solar", "van"), "",
		"    - {load: car, demand: car solar}\n    - {load: van, demand: van solar}\n")
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(7500)) // 7000 W of surplus: 4600 W for the car, the rest for the van
	p.run(20 * time.Minute)
	for at, ns := range p.raises() {
		if len(ns) > 1 {
			t.Errorf("at %s %v were raised or started in one step", at, ns)
		}
	}
	car, van := p.firstOn("car"), p.firstOn("van")
	if car.IsZero() || van.IsZero() {
		t.Fatalf("with surplus for both, car first on at %v, van at %v", car, van)
	}
	if van.Before(car) {
		t.Errorf("the lower-ranked van started at %s, before the car at %s", van, car)
	}
	if sum := p.car.Report().Draw.Value + p.van.Report().Draw.Value; sum > 7000+1 {
		t.Errorf("the loads draw %v W together out of 7000 W of surplus", sum)
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C1, REQ-SURPLUS-PASSES-ON-001.C1: a forced run
// of the van is fed from the surplus before the higher-ranked car's
// surplus-only demand, which waits for what is left; the car is not started on
// a part of its floor, and starts once the left-over covers it.
func TestForcedRunTakesSurplusBeforeAHigherRankedSurplusOnlyDemand(t *testing.T) {
	forced := "    - name: free power\n      load: van\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n      power_w: 3000\n"
	text := func() *pair {
		p := newPair(t, daytime("car solar", "car"), "  forced_runs:\n"+forced, "    - {load: car, demand: car solar}\n    - {load: van, demand: free power}\n")
		return p
	}
	// 3500 W of surplus: the forced 3000 W first, 500 W left, below the car's floor.
	p := text()
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(4000))
	p.run(10 * time.Minute)
	if w := p.van.Report().Draw.Value; !atLevel(w, 3000) {
		t.Errorf("the forced run draws %v W, want its 3000 W", w)
	}
	if !p.firstOn("car").IsZero() {
		t.Errorf("the car was started at %s on a surplus below its floor", p.firstOn("car"))
	}
	// Near-miss: surplus that leaves the car its floor and more starts it.
	p = text()
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(5500))
	p.run(10 * time.Minute)
	if p.firstOn("car").IsZero() || !atLevel(p.van.Report().Draw.Value, 3000) {
		t.Errorf("with 2500 W left for the car, it first on at %v, van drawing %v W", p.firstOn("car"), p.van.Report().Draw.Value)
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4, REQ-START-SUSTAINED-001.C3: two demands
// holding one rank share spare surplus by their weights, and neither load is
// stopped and started in turn to do it. Positive: surplus covering both floors
// runs both, the heavier the larger. Near-miss: surplus covering one floor and
// less than the other's runs one load and leaves it running.
func TestShareGroupSplitsSpareSurplusByWeightWithoutRotation(t *testing.T) {
	group := "    - group:\n        - {load: car, demand: car solar, weight: 3}\n        - {load: van, demand: van solar, weight: 1}\n"
	newP := func(solarW float64) *pair {
		p := newPair(t, daytime("car solar", "car")+daytime("van solar", "van"), "", group)
		p.site.SetHouse(simsite.Constant(500))
		p.site.SetSolar(simsite.Constant(solarW))
		return p
	}
	p := newP(6500) // 6000 W of surplus, both floors (2760 W) covered
	p.run(30 * time.Minute)
	car, vn := p.car.Report().Draw.Value, p.van.Report().Draw.Value
	if car <= 1380 || vn < 1380 || car <= vn {
		t.Errorf("car %v W, van %v W: want both running and the 3:1 car above the van", car, vn)
	}
	if car+vn > 6000+1 {
		t.Errorf("the loads draw %v W of 6000 W of surplus", car+vn)
	}
	for _, n := range []string{"car", "van"} {
		if p.stoppedAfterStart(n) {
			t.Errorf("%s was stopped after it started", n)
		}
	}
	// Near-miss: 2000 W of surplus covers one floor, not both.
	p = newP(2500)
	p.run(30 * time.Minute)
	on := 0
	for _, n := range []string{"car", "van"} {
		if !p.firstOn(n).IsZero() {
			on++
		}
		if p.stoppedAfterStart(n) {
			t.Errorf("%s was started and stopped in turn on a surplus covering one floor", n)
		}
	}
	if on != 1 {
		t.Errorf("%d loads started on a surplus covering one floor, want 1", on)
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4, REQ-START-SUSTAINED-001.C3: a member of a
// share group running alone on its own gives way, once the surplus has lasted,
// for a group-mate that is off when the surplus grows to cover both: the
// group-mate starts and the two settle at their weights, neither stopped after
// it started, and the draw stays within the surplus.
func TestRunningGroupMemberGivesWayForAnOffGroupMateAndSettlesAtTheWeights(t *testing.T) {
	group := "    - group:\n        - {load: car, demand: car solar, weight: 3}\n        - {load: van, demand: van solar, weight: 1}\n"
	p := newPair(t, daytime("car solar", "car")+daytime("van solar", "van"), "", group)
	p.site.SetHouse(simsite.Constant(500))
	// One floor of surplus: the car runs alone; 20 minutes in, 6000 W: both
	// floors, the van's quarter over its floor.
	p.site.SetSolar(func(at time.Time) float64 {
		if at.Before(t0.Add(20 * time.Minute)) {
			return 2500
		}
		return 6500
	})
	p.run(70 * time.Minute)
	if on := p.firstOn("car"); on.IsZero() || !on.Before(t0.Add(20*time.Minute)) {
		t.Fatalf("the car first on at %v, want it running alone before the surplus grows", on)
	}
	if on := p.firstOn("van"); on.IsZero() || on.Before(t0.Add(20*time.Minute)) {
		t.Fatalf("the van first on at %v, want it started once the surplus covers both", on)
	}
	car, vn := p.car.Report().Draw.Value, p.van.Report().Draw.Value
	if vn < 1380 || car <= vn || car+vn > 6000+1 {
		t.Errorf("car %v W, van %v W: want the van started and the car above it within 6000 W", car, vn)
	}
	// Fixed point: once settled, unchanged readings send no command.
	for n, r := range p.rec {
		for _, d := range r.decisions() {
			if d.sent && d.cmd.W() != d.prev.Command.W() && d.at.After(t0.Add(60*time.Minute)) {
				t.Errorf("%s changed to %v at %v on unchanged readings", n, d.cmd.W(), d.at)
			}
		}
	}
	for _, n := range []string{"car", "van"} {
		if p.stoppedAfterStart(n) {
			t.Errorf("%s was stopped after it started", n)
		}
	}
}

// REQ-START-SUSTAINED-001.C3, REQ-NO-OVERSTATED-SURPLUS-001.C4: two equal
// members of one share group on a surplus covering one floor start one load,
// and the load that started is never stopped nor the other started in turn:
// the draw of the load that started is counted in the pool as it was when the
// site measurement was taken, so the surplus is never counted twice.
func TestEqualShareGroupMembersOnOneFloorOfSurplusStartOnlyOneAndNeverRotate(t *testing.T) {
	group := "    - group:\n        - {load: car, demand: car solar}\n        - {load: van, demand: van solar}\n"
	p := newPair(t, daytime("car solar", "car")+daytime("van solar", "van"), "", group)
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(2500)) // 2000 W of surplus: one floor (1380 W) with margin, not two
	p.run(30 * time.Minute)
	on := 0
	for _, n := range []string{"car", "van"} {
		if !p.firstOn(n).IsZero() {
			on++
		}
		if p.stoppedAfterStart(n) {
			t.Errorf("%s was started and stopped in turn", n)
		}
	}
	if on != 1 {
		t.Errorf("%d loads started on a surplus covering one floor, want 1", on)
	}
}

// REQ-INTENDED-IMPORT-001.C5, REQ-GUARANTEED-DRAW-FIRST-001.C4: the loop hands
// the energy ledger each load's rank and share group from the allocator:
// guaranteed draws claim surplus in the priority list's order, and a group
// shares its import.
func TestLedgerIsHandedTheAllocatorsRankAndGroup(t *testing.T) {
	both := daytime("car min", "car") + "      minimum_power_w: 1380\n" + daytime("van min", "van") + "      minimum_power_w: 1380\n"
	run := func(priority string) *pair {
		p := newPair(t, both, "", priority)
		p.site.SetHouse(simsite.Constant(500))
		p.site.SetSolar(simsite.Constant(2000)) // 1500 W of surplus for 2760 W of guaranteed draw
		p.run(10 * time.Minute)
		return p
	}
	solar := func(p *pair, n string) float64 { return p.loop.Ledger().Loads[n].Total.SolarWh }
	intended := func(p *pair, n string) float64 { return p.loop.Ledger().Loads[n].Total.IntendedWh }
	// The car listed first claims the surplus; the van is the one that imports.
	p := run("    - {load: car, demand: car min}\n    - {load: van, demand: van min}\n")
	if solar(p, "car") <= solar(p, "van") || intended(p, "van") <= intended(p, "car") {
		t.Errorf("car first: solar car %v van %v, intended car %v van %v", solar(p, "car"), solar(p, "van"), intended(p, "car"), intended(p, "van"))
	}
	// Reversed, the van claims it.
	p = run("    - {load: van, demand: van min}\n    - {load: car, demand: car min}\n")
	if solar(p, "van") <= solar(p, "car") || intended(p, "car") <= intended(p, "van") {
		t.Errorf("van first: solar car %v van %v, intended car %v van %v", solar(p, "car"), solar(p, "van"), intended(p, "car"), intended(p, "van"))
	}
	// One rank, one group: they share by their guaranteed draws, equal here.
	p = run("    - group:\n        - {load: car, demand: car min}\n        - {load: van, demand: van min}\n")
	if a, b := solar(p, "car"), solar(p, "van"); a == 0 || a < b*0.9 || b < a*0.9 {
		t.Errorf("a share group's solar car %v van %v, want about equal", a, b)
	}
}

// reasonOf is the reason the latest observation gives for the named load.
func (p *pair) reasonOf(n string) string {
	for _, v := range p.obs[len(p.obs)-1].Loads {
		if v.Name == n {
			return v.Reason
		}
	}
	return "<no such load>"
}
