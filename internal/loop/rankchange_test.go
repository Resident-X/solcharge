package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// ranksOf is the rank of the load's demand at each of its decisions in [from, to).
func (p *pair) ranksOf(n string, from, to time.Time) map[int]bool {
	out := map[int]bool{}
	for _, d := range p.rec[n].decisions() {
		if !d.at.Before(from) && d.at.Before(to) && d.in.Alloc.Set {
			out[d.in.Alloc.Grant.Rank] = true
		}
	}
	return out
}

// REQ-DEMANDS-ON-ONE-LOAD-001.C1, .C2: a load with two demands is served at the
// rank of its first unmet demand, and continues for the next unmet demand at
// that demand's rank once the first reaches its target. The car's top-up
// (rank 1, 1 kWh) sits above the van's, which sits above the car's own solar
// demand (rank 3): before the target the allocator ranks the car 1, after it 3.
func TestLoadContinuesAtTheNextDemandsRankWhenItsFirstReachesItsTarget(t *testing.T) {
	topUp := "    - name: top up\n      load: car\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n      minimum_power_w: 1380\n      target_kwh: 1\n"
	p := newPair(t, topUp+daytime("van solar", "van")+daytime("car solar", "car"), "",
		"    - {load: car, demand: top up}\n    - {load: van, demand: van solar}\n    - {load: car, demand: car solar}\n")
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(3000))
	base := 5000.0
	register := func(wh float64) {
		now := p.clock.Now()
		p.car.Set(func(r *load.Report) { r.Energy = site.Reading{Value: base + wh, Received: now} })
	}
	register(0)
	p.loop.Start()
	stop := p.site.Meter(5*time.Second, func(_ site.Reading) { p.loop.Measured() })
	for i := 0; i < 10; i++ { // 5 minutes, the car's energy not yet near its target
		p.clock.Advance(30 * time.Second)
		register(100)
	}
	reached := p.clock.Now()
	for i := 0; i < 10; i++ { // its energy past the 1 kWh target
		p.clock.Advance(30 * time.Second)
		register(1100)
	}
	stop()
	p.loop.Stop()
	if r := p.ranksOf("car", t0, reached); !r[1] || r[3] {
		t.Errorf("before its first demand reaches its target the car is ranked %v, want 1", r)
	}
	if r := p.ranksOf("car", reached.Add(time.Minute), p.clock.Now()); !r[3] || r[1] {
		t.Errorf("after it the car is ranked %v, want 3", r)
	}
}
