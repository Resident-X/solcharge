package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY, REQ-GIVE-WAY-001.C2: the
// car is lowered by a give-way to what the surplus leaves, and no decision rests
// on a site reading received at or before the car's last change or before its
// response time has passed: those keep the car at its level (near-miss), and
// the first reading after the response time is judged (boundary), so the car is
// never stopped by a pairing that reads the surplus as collapsed.
func TestAGiveWayDropIsJudgedOnlyOnAReadingAfterTheResponseTime(t *testing.T) {
	van := "    - name: van-sun\n      load: van\n      days: [mon]\n      from: \"11:10\"\n      until: \"17:00\"\n"
	p := newPair(t, van+daytime("sun", "car"), "", "    - {load: van, demand: van-sun}\n    - {load: car, demand: sun}\n")
	p.site.SetHouse(simsite.Constant(0))
	p.site.SetSolar(func(at time.Time) float64 {
		if at.Before(t0.Add(10 * time.Minute)) {
			return 1900
		}
		return 3110
	})
	p.loop.Start()
	t.Cleanup(p.loop.Stop)
	stop := p.site.Meter(5*time.Second, func(site.Reading) { p.loop.Measured() })
	p.clock.Advance(14 * time.Minute)
	stop()
	kept, judged := 0, 0
	for _, x := range p.rec["car"].decisions() {
		g := x.in.Alloc.Grant
		if !x.in.Alloc.Set || x.at.Before(t0.Add(12*time.Minute)) || x.prev.Command.W() == 0 {
			continue
		}
		if x.cfg.MidChange(x.prev, x.in.Site.Grid.Received) {
			kept++
			if g.CeilW != x.prev.Command.W() {
				t.Errorf("at %v the reading is mid-change but the car's ceiling is %v W, want its level %v W", x.at.Sub(t0), g.CeilW, x.prev.Command.W())
			}
		} else {
			judged++
			if g.CeilW == 0 {
				t.Errorf("at %v the car is stopped by a give-way though the surplus covers the van's need and the car's floor", x.at.Sub(t0))
			}
		}
	}
	if kept == 0 || judged == 0 {
		t.Errorf("decisions kept mid-change: %d, judged on a clean reading: %d, want both", kept, judged)
	}
	if car := p.car.Report().Draw.Value; car < 1380 || car >= 1610 {
		t.Errorf("the car draws %v W, want it lowered to between its floor and 1610 W", car)
	}
}
