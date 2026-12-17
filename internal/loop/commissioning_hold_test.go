package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/loop"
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

// REQ-COMMISSIONING-CHECK-001.C6, REQ-COMMISSIONING-CHECK-001.C3: a claimed
// load's report gives the reason under commissioning for as long as the claim
// lasts, not the core's own decision; the reason ends when the check ends, and
// a check that failed leaves its failure in the load's report until a check
// passes. Near-miss: the load no check holds never carries the reason.
func TestClaimedLoadsReportCarriesTheCommissioningReasonAndAFailedChecksFailure(t *testing.T) {
	both := daytime("car solar", "car") + daytime("van solar", "van")
	prio := "    - {load: car, demand: car solar}\n    - {load: van, demand: van solar}\n"
	p := newPair(t, both, "", prio)
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(12000))
	p.loop.Start()
	stop := p.site.Meter(5*time.Second, func(_ site.Reading) { p.loop.Measured() })
	defer stop()
	defer p.loop.Stop()
	p.clock.Advance(5 * time.Minute)
	if got := p.reasonOf("van"); strings.Contains(got, "commissioning") {
		t.Fatalf("before any check the van's reason is %q", got)
	}
	release, err := p.paths.Commissioning.Claim("van")
	if err != nil {
		t.Fatal(err)
	}
	p.clock.Advance(time.Minute)
	if got := p.reasonOf("van"); got != loop.ReasonUnderCommissioning {
		t.Errorf("the claimed van's reason is %q, want %q", got, loop.ReasonUnderCommissioning)
	}
	if got := p.reasonOf("car"); strings.Contains(got, "commissioning") {
		t.Errorf("the car, which no check holds, reports %q", got)
	}
	// The check ends failed: the reason of the claim ends, and the failure is
	// in the load's report.
	p.loop.CheckEnded("van", "interrupted: the check was ended before it finished")
	release()
	p.clock.Advance(time.Minute)
	got := p.reasonOf("van")
	if got == loop.ReasonUnderCommissioning || !strings.Contains(got, "the check was ended before it finished") {
		t.Errorf("after a failed check the van's reason is %q", got)
	}
	// A later check that passes clears the failure.
	p.loop.CheckEnded("van", "")
	p.clock.Advance(time.Minute)
	if got := p.reasonOf("van"); strings.Contains(got, "commissioning") {
		t.Errorf("after a passing check the van's reason is still %q", got)
	}
}
