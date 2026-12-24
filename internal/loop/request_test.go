package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// runRequesting drives the loop for d with the site meter reading every 5 s;
// at the reading at offset at, the named load's one-off request is accepted
// instead, and the loop decides on that reading and the request together.
func (p *pair) runRequesting(d, at time.Duration, name string, q request.Request) (refused error) {
	p.loop.Start()
	stop := p.site.Meter(5*time.Second, func(_ site.Reading) {
		if p.clock.Now().Equal(t0.Add(at)) {
			refused = p.loop.Request(name, q)
			return
		}
		p.loop.Measured()
	})
	p.clock.Advance(d)
	stop()
	p.loop.Stop()
	return refused
}

// carStart is when the car's surplus-only demand has sustained its start time
// on the surplus below, and the car is first started.
const carStart = 125 * time.Second

func requestPair(t *testing.T, base string) *pair {
	t.Helper()
	// The van's own demand is off today, so only a request runs it.
	other := "    - name: van other day\n      load: van\n      days: [tue]\n      from: \"09:00\"\n      until: \"17:00\"\n"
	p := newPairOn(t, base, daytime("car solar", "car")+other, "", "    - {load: car, demand: car solar}\n    - {load: van, demand: van other day}\n")
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(12000))
	return p
}

// REQ-REQUEST-PROMPTNESS-001.C2, REQ-GUARANTEED-DRAW-FIRST-001.C1: a forced run
// the system has accepted starts in the very step another load's surplus start
// is due, neither waiting for the other, and the site's hard limit holds.
func TestAcceptedForcedRunIsNotHeldByAnotherLoadsRaiseThatStep(t *testing.T) {
	p := requestPair(t, fixture+van)
	if err := p.runRequesting(carStart+time.Minute, carStart, "van", request.Request{Kind: request.Forced, W: 3000, EnergyWh: 1e6}); err != nil {
		t.Fatalf("the forced run was refused: %v", err)
	}
	if got := p.raises()[t0.Add(carStart)]; len(got) != 2 {
		t.Fatalf("at the step the car's start is due and the van's forced run is accepted, %v were raised, want both", got)
	}
	if w := p.van.Report().Draw.Value; !atLevel(w, 3000) {
		t.Errorf("the forced run draws %v W, want its 3000 W", w)
	}
	if amps := (p.car.Report().Draw.Value + p.van.Report().Draw.Value) / 230; amps > 40 {
		t.Errorf("the loads draw %v A together, over the site's 40 A hard limit", amps)
	}
}

// REQ-REQUEST-PROMPTNESS-001.C2:
// Near-miss: with no request the same surplus starts one load a step.
func TestSurplusRaisesWithoutARequestAreHeldToOneChangeAStep(t *testing.T) {
	// A van demand in force now, so it also takes surplus, and no request.
	q := newPair(t, daytime("car solar", "car")+daytime("van solar", "van"), "",
		"    - {load: car, demand: car solar}\n    - {load: van, demand: van solar}\n")
	q.site.SetHouse(simsite.Constant(500))
	q.site.SetSolar(simsite.Constant(12000))
	q.run(carStart + time.Minute)
	if q.firstOn("car").IsZero() || q.firstOn("van").IsZero() {
		t.Fatalf("car first on at %v, van at %v", q.firstOn("car"), q.firstOn("van"))
	}
	for at, ns := range q.raises() {
		if len(ns) > 1 {
			t.Errorf("at %s %v were raised in one step with no request", at, ns)
		}
	}
	held := false
	for _, d := range q.rec["van"].decisions() {
		held = held || (d.at.Equal(q.firstOn("car")) && d.cmd.W() == d.prev.Command.W())
	}
	if !held {
		t.Errorf("the van was not held back in the step the car started")
	}
}

// REQ-LIMITED-FORCED-RUN-001.C1: a forced run at exactly what the site's hard
// limit leaves is commanded at it; one watt over it (rounded up to the next
// level) runs at the level that fits, which the one-change rule never bypasses.
func TestAcceptedForcedRunStillMeetsTheSiteHardLimit(t *testing.T) {
	limited := strings.Replace(fixture, "hard_limit_a: 40", "hard_limit_a: 39", 1) + van
	for _, w := range []float64{4370, 4371} {
		p := requestPair(t, limited)
		if err := p.runRequesting(4*time.Minute, 3*time.Minute, "van", request.Request{Kind: request.Forced, W: w, EnergyWh: 1e6}); err != nil {
			t.Fatalf("the forced run was refused: %v", err)
		}
		if got := p.van.Report().Draw.Value; !atLevel(got, 4370) {
			t.Errorf("a forced run of %v W beside the car at 20 A under a 39 A limit draws %v W, want 4370 W", w, got)
		}
		if amps := (p.car.Report().Draw.Value + p.van.Report().Draw.Value) / 230; amps > 39+0.01 {
			t.Errorf("%v W: the loads draw %v A, over the 39 A hard limit", w, amps)
		}
	}
}
