package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// REQ-LOST-LOAD-001.C2, OBL-SAFETY-001.C8: with the car lost at its high
// command (20 A, 4600 W) on a 30 A site, the van is raised through the
// allocator and the gate only while the two stay inside the site's hard limit
// with the car counted at that command, until its fail-safe time has passed.
// The van's surplus leaves it a level just under the 2300 W the car leaves
// (1955 W), exactly at it (2300 W) and just over it (2415 W): the first two
// are passed inside the fail-safe time, the third is held at the highest level
// that fits until it has passed and passed once the car counts at its
// fail-safe draw.
func TestLostLoadAtItsHighCommandBoundsTheOtherLoadsGrants(t *testing.T) {
	for _, c := range []struct {
		name          string
		surplusW      float64 // the surplus the site exports for the van
		inside, after float64 // what the van is passed inside and past the car's fail-safe time
	}{
		{"just under the limit", 2200, 1955, 1955},
		{"exactly at the limit", 2500, 2300, 2300},
		{"just over the limit", 2700, 2300, 2415},
	} {
		t.Run(c.name, func(t *testing.T) {
			text := strings.Replace(fixture, "hard_limit_a: 40", "hard_limit_a: 30", 1)
			// The car's draw reading outlasts the loss bound, so it is lost
			// at the high command it was given, not first held at its floor for
			// a stale reading.
			text = strings.Replace(text, "freshness: 25s", "freshness: 90s", 1)
			p := newPairOn(t, text+van, daytime("car solar", "car")+daytime("van solar", "van"), "",
				"    - {load: car, demand: car solar}\n    - {load: van, demand: van solar}\n")
			p.site.SetHouse(simsite.Constant(500))
			p.site.SetSolar(simsite.Constant(5300)) // 4800 W: the car alone, at its 4600 W ceiling
			p.loop.Start()
			stop := p.site.Meter(5*time.Second, func(_ site.Reading) { p.loop.Measured() })
			p.clock.Advance(10 * time.Minute)
			if w := p.car.Report().Draw.Value; w < 4500 {
				t.Fatalf("before it is lost the car draws %v W, want its ceiling", w)
			}
			p.car.Silence() // the car's reports stop: lost after the loss bound
			// Its draw (4600 W) is no longer measured, so the van's surplus is
			// what the site then exports.
			p.site.SetSolar(simsite.Constant(500 + 4600 + c.surplusW))
			from := p.clock.Now()
			cfg := p.rec["car"].decisions()[0].cfg
			vanTop := func(since time.Time) (top float64) {
				for _, d := range p.rec["van"].decisions() {
					if d.sent && d.at.After(since) {
						top = max(top, d.cmd.W())
					}
				}
				return top
			}
			// Inside the car's fail-safe time of its last command, the last
			// decision before the loss bound ran out.
			p.clock.Advance(cfg.LossBound + cfg.Load.FailSafeTime - 10*time.Second)
			inside := vanTop(from)
			if inside != c.inside {
				t.Errorf("inside the car's fail-safe time the van is passed %v W, want %v W", inside, c.inside)
			}
			p.clock.Advance(40 * time.Second)
			stop()
			p.loop.Stop()
			if after := vanTop(from); after != c.after {
				t.Errorf("past the car's fail-safe time the van is passed %v W, want %v W", after, c.after)
			}
		})
	}
}
