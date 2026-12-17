package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// REQ-COMMISSIONING-CHECK-001.C4, REQ-COMMISSIONING-CHECK-001.C11: the reason
// the running system reports for a load whose kept check now carries a
// proposal (found by a later measurement) names the proposal's identity and the
// adopt command and offers no way to adopt it; the reason of the load beside it
// names none, and a later check that passes ends it.
func TestReasonOfALoadNamesItsPendingProposalAndTheAdoptCommand(t *testing.T) {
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

	rec := commission.Record{CheckedAt: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC),
		Entry:    commission.Entry{ResponseTime: commission.Duration(10 * time.Second)},
		Findings: []commission.Finding{{Kind: commission.KindSlowResponse, Step: 1, ReachedAfter: commission.Duration(25 * time.Second), Message: "slow"}}}
	rec.Proposal, _ = commission.Propose("van", rec, commission.Basis{Fingerprint: "sha256:aa", Watts: true, WPerUnit: 1, Ceiling: 1})
	if rec.Proposal == nil {
		t.Fatal("setup: no proposal")
	}
	p.loop.CheckEnded("van", rec.FailureWith("site.yaml"))
	p.clock.Advance(time.Minute)
	got := p.reasonOf("van")
	for _, want := range []string{rec.Proposal.ID, "solcharge adopt site.yaml " + rec.Proposal.ID, "slow-response"} {
		if !strings.Contains(got, want) {
			t.Errorf("the van's reason lacks %q: %q", want, got)
		}
	}
	if other := p.reasonOf("car"); strings.Contains(other, "proposal") || strings.Contains(other, "adopt") {
		t.Errorf("the car, which has no proposal, reports %q", other)
	}
	p.loop.CheckEnded("van", "")
	p.clock.Advance(time.Minute)
	if got := p.reasonOf("van"); strings.Contains(got, rec.Proposal.ID) {
		t.Errorf("after the proposal ended the reason still names it: %q", got)
	}
}
