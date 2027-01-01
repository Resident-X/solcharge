package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// quietPair is the car and the van running on the surplus (car ranked first),
// the draw readings outliving the loss bound, until the van's reports stop;
// it returns when they did and has the loop stopped after run more.
func quietPair(t *testing.T, silence func(*pair), run time.Duration) (*pair, time.Time) {
	t.Helper()
	text := strings.ReplaceAll(fixture+van, "freshness: 25s", "freshness: 90s")
	p := newPairOn(t, text, daytime("car solar", "car")+daytime("van solar", "van"), "",
		"    - {load: car, demand: car solar}\n    - {load: van, demand: van solar}\n")
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(9800)) // 9300 W of surplus, 9200 W past the export margin: both load at their ceilings
	p.loop.Start()
	stop := p.site.Meter(5*time.Second, func(_ site.Reading) { p.loop.Measured() })
	p.clock.Advance(15 * time.Minute)
	if c, v := p.car.Report().Draw.Value, p.van.Report().Draw.Value; c < 4500 || v < 4500 {
		t.Fatalf("both loads should draw their ceilings, car %v W, van %v W", c, v)
	}
	silence(p)
	from := p.clock.Now()
	p.clock.Advance(run)
	stop()
	p.loop.Stop()
	return p, from
}

// REQ-CAP-REDUCTION-001.C3, REQ-CAP-REDUCTION-001.C2,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a reduction waits for the
// lowest-ranked load only while that load can be lowered. With the lowest-ranked
// van lost at a nonzero command, the car, ranked above, is left able to reduce,
// at every decision from the one the van is lost on; while the van reports and
// draws, the car is not (near-miss).
func TestReductionDoesNotWaitForALostLowestRankedLoad(t *testing.T) {
	p, from := quietPair(t, func(p *pair) { p.van.Silence() }, 4*time.Minute)
	lostAfter := from.Add(time.Minute) // the loss bound
	var before, after int
	for _, d := range p.rec["car"].decisions() {
		if !d.in.Alloc.Set || d.at.Before(from) {
			continue
		}
		if d.at.Before(lostAfter) {
			before++
			if len(d.in.Shed.Others) != 1 {
				t.Errorf("at %v the car counts on %d loads, want the van, still connected", d.at.Sub(from), len(d.in.Shed.Others))
			}
			continue
		}
		after++
		if len(d.in.Shed.Others) != 0 || d.in.Shed.GivenW != 0 {
			t.Errorf("at %v the car counts on the lost van", d.at.Sub(from))
		}
	}
	if before == 0 || after == 0 {
		t.Fatalf("no decisions before (%d) or after (%d) the van is lost", before, after)
	}
}

// REQ-NO-OVERSTATED-SURPLUS-001.C1, REQ-NO-OVERSTATED-SURPLUS-001.C4: the
// freshness bound of a load's draw reading, driven through the loop's pairing.
// A reading fresh by the load's bound yet older than the site reading holds the
// pool unpaired (nothing started or raised); once its age reaches the bound it
// no longer counts as fresh and is skipped by the pairing, and the pool is
// paired at that very decision. A load that never gave a draw reading is
// skipped as well.
func TestFreshnessBoundOfADrawReadingDecidesThePairingAtItsBoundary(t *testing.T) {
	p, from := quietPair(t, func(p *pair) { p.van.Silence() }, 3*time.Minute)
	var near, atBound, past, unpaired int
	for _, d := range p.rec["van"].decisions() {
		if !d.in.Alloc.Set || d.at.Before(from) {
			continue
		}
		age := d.at.Sub(d.in.LoadDraw.Received)
		fresh := d.cfg.DrawFresh(d.in.LoadDraw, d.at)
		awaiting := d.in.Alloc.Grant.Wait == allocate.WaitAwaiting
		older := d.in.LoadDraw.Received.Before(d.in.Site.Grid.Received)
		bound := d.cfg.Load.Draw.MaxAge
		switch {
		case age < bound:
			near++
			if !fresh || awaiting != older {
				t.Errorf("a reading %v old (bound %v): fresh %v, pool unpaired %v; want fresh, and the pool unpaired just when the reading is older than the site's", age, bound, fresh, awaiting)
			}
			if older && awaiting {
				unpaired++
			}
		case age == bound:
			atBound++
			fallthrough
		default:
			past++
			if fresh || awaiting {
				t.Errorf("a reading %v old (bound %v): fresh %v, pool unpaired %v; want stale and the pool paired", age, bound, fresh, awaiting)
			}
		}
	}
	if near == 0 || atBound == 0 || past == 0 || unpaired == 0 {
		t.Errorf("decisions inside the bound %d, exactly at it %d, past it %d, unpaired inside it %d: each is wanted", near, atBound, past, unpaired)
	}
}
