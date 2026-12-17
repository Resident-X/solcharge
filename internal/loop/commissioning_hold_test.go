package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// REQ-COMMISSIONING-CHECK-001.C6, JRN-CONFIGURE-SITE-001.C7: while a check holds
// the van, the loop commands only the car, the van's draw is still counted, and
// the van is reported under commissioning; when the check ends the loop
// commands the van again. Near-miss: with no check held, the van is commanded.
func TestLoopLeavesAClaimedLoadToTheCheckAndControlsTheRest(t *testing.T) {
	both := daytime("car solar", "car") + daytime("van solar", "van")
	prio := "    - {load: car, demand: car solar}\n    - {load: van, demand: van solar}\n"
	newP := func() *pair {
		p := newPair(t, both, "", prio)
		p.site.SetHouse(simsite.Constant(500))
		p.site.SetSolar(simsite.Constant(12000))
		return p
	}
	// Near-miss: unclaimed, both loads are commanded.
	free := newP()
	free.run(20 * time.Minute)
	if free.firstOn("van").IsZero() {
		t.Fatal("with no check held, the van was never commanded")
	}
	// Positive: the van held for the whole run is never commanded by the loop,
	// while the car still is.
	p := newP()
	release, err := p.paths.Commissioning.Claim("van")
	if err != nil {
		t.Fatal(err)
	}
	p.loop.Start()
	stop := p.site.Meter(5*time.Second, func(_ site.Reading) { p.loop.Measured() })
	p.clock.Advance(20 * time.Minute)
	if !p.firstOn("van").IsZero() {
		t.Errorf("the loop commanded the van at %s while a check held it", p.firstOn("van"))
	}
	if p.firstOn("car").IsZero() {
		t.Error("the car, which no check holds, was not controlled")
	}
	if len(p.van.Sent()) != 0 {
		t.Errorf("the van was sent %d commands while a check held it", len(p.van.Sent()))
	}
	// Boundary: the release returns the van to control.
	release()
	p.clock.Advance(20 * time.Minute)
	stop()
	p.loop.Stop()
	if p.firstOn("van").IsZero() {
		t.Error("the van was not controlled again after the check ended")
	}
}
