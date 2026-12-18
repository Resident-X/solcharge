package simprofile_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
)

// slowest is the longest response any slow-response finding of the record
// measured.
func slowest(rec commission.Record) time.Duration {
	var m time.Duration
	for _, f := range rec.Findings {
		if f.Kind == commission.KindSlowResponse {
			m = max(m, time.Duration(f.ReachedAfter))
		}
	}
	return m
}

// REQ-COMMISSIONING-CHECK-001.C4: the proposed response time is the one the
// configuration's validation can hold. A device slow enough that its measured
// response plus the report interval just reaches the fail-safe time the
// installer set is a fault with no proposal (boundary); one second more room is
// one proposal stating the measured value with no margin (near-miss). The
// fail-safe time is tightened from the measured value, a valid configuration.
func TestSlowResponseReachingTheFailSafeTimeIsAFaultJustInsideIsAProposal(t *testing.T) {
	first := newRig(t)
	first.fleet.Device("wa").SetSlowResponse(20 * time.Second)
	measured := slowest(first.check("wa"))
	if measured <= 10*time.Second || measured%time.Second != 0 {
		t.Fatalf("the first check measured %s, want a whole number of seconds above the declared 10s", measured)
	}
	interval := first.inst.Tuning().ReportInterval
	edge := measured + interval // the fail-safe time the validation refuses for this response
	set := func(after time.Duration) [3]string {
		return [3]string{"site.yaml", "    profile: cont\n", "    profile: cont\n    fail_safe_after: " + after.String() + "\n"}
	}
	for _, c := range []struct {
		name      string
		after     time.Duration
		proposal  bool
		wantFault string
	}{
		{"at the bound", edge, false, "would be refused by validation"},
		{"one second inside it", edge + time.Second, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, set(c.after))
			r.fleet.Device("wa").SetSlowResponse(20 * time.Second)
			rec := r.check("wa")
			if got := slowest(rec); got != measured {
				t.Fatalf("measured %s, the first check measured %s", got, measured)
			}
			if !c.proposal {
				if rec.Proposal != nil || len(rec.Faults) != 1 || rec.Faults[0].Kind != commission.KindSlowResponse ||
					!strings.Contains(rec.Faults[0].Statement, c.wantFault) || !strings.Contains(rec.Faults[0].Statement, "no change") {
					t.Fatalf("at the bound: proposal %+v faults %+v", rec.Proposal, rec.Faults)
				}
				if out := commission.Report("wa", rec, "site.yaml"); strings.Contains(out, "solcharge adopt") {
					t.Errorf("a fault offers an adoption:\n%s", out)
				}
				return
			}
			ch, ok := changeNamed(rec.Proposal, "response_time")
			if !ok || len(rec.Proposal.Changes) != 1 || len(rec.Faults) != 0 || ch.Proposed != measured.String() {
				t.Fatalf("just inside: proposal %+v faults %+v, want a response time of %s", rec.Proposal, rec.Faults, measured)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: a mismatch no device characteristic resolves,
// a wiring fault (the site meter sees only part of the draw the device
// reports), is a fault with a statement and no proposal; a device wired as
// declared (near-miss) has neither.
func TestWiringFaultIsAFaultWithNoProposal(t *testing.T) {
	for _, name := range []string{"wa", "sw"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.fleet.Device(name).SetDrawAtSite(0.5)
			rec := r.check(name)
			if rec.Proposal != nil || !has(rec, commission.KindSiteDisagrees) || len(rec.Faults) == 0 || rec.Faults[0].Kind != commission.KindSiteDisagrees ||
				!strings.Contains(rec.Faults[0].Statement, "must be fixed") {
				t.Fatalf("proposal %+v faults %+v findings %v", rec.Proposal, rec.Faults, kinds(rec))
			}
			if out := commission.Report(name, rec, "site.yaml"); strings.Contains(out, "solcharge adopt") {
				t.Errorf("a fault offers an adoption:\n%s", out)
			}
			if clean := newRig(t).check(name); !clean.Passed || clean.Proposal != nil || len(clean.Faults) != 0 {
				t.Errorf("a device wired as declared: proposal %+v faults %+v", clean.Proposal, clean.Faults)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: against a response time the installer
// stated, the proposal goes beyond the stated value, to the measured one, and
// names the stated value as the current; a device whose measured response is
// exactly the stated one (boundary) passes with none.
func TestProposalAgainstAStatedResponseTimeGoesBeyondIt(t *testing.T) {
	check := func(stated string) commission.Record {
		r := newRig(t, [3]string{"site.yaml", "    profile: cont\n", "    profile: cont\n    response_time: " + stated + "\n"})
		r.fleet.Device("wa").SetSlowResponse(15 * time.Second)
		return r.check("wa")
	}
	rec := check("12s")
	ch, ok := changeNamed(rec.Proposal, "response_time")
	if !ok || ch.Current != "12s" || ch.Class != commission.ClassCharacteristic || len(rec.Faults) != 0 {
		t.Fatalf("proposal %+v faults %+v findings %v", rec.Proposal, rec.Faults, kinds(rec))
	}
	m := slowest(rec)
	if m <= 12*time.Second || ch.Proposed != m.String() {
		t.Errorf("the proposal is %s, the measured response %s: want it beyond the stated 12s, at the measured value", ch.Proposed, m)
	}
	if at := check(m.String()); !at.Passed || at.Proposal != nil || len(at.Faults) != 0 {
		t.Errorf("a device responding exactly at its stated %s: passed %v proposal %+v faults %+v findings %v", m, at.Passed, at.Proposal, at.Faults, kinds(at))
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: against a resolution the installer stated,
// the proposal goes beyond the stated value and names the stated value as the
// current; a device resolving exactly at the stated value (boundary) passes
// with none.
func TestProposalAgainstAStatedResolutionGoesBeyondIt(t *testing.T) {
	check := func(stated string, coarse float64) commission.Record {
		r := newRig(t, [3]string{"site.yaml", "    profile: cont\n", "    profile: cont\n    resolution_w: " + stated + "\n"})
		r.fleet.Device("wa").SetCoarserResolution(coarse)
		return r.check("wa")
	}
	rec := check("200", 300)
	res, ok := changeNamed(rec.Proposal, "resolution_w")
	if !ok || res.Current != "200" || res.Class != commission.ClassCharacteristic {
		t.Fatalf("proposal %+v faults %+v findings %v", rec.Proposal, rec.Faults, kinds(rec))
	}
	if proposed, err := strconv.ParseFloat(res.Proposed, 64); err != nil || proposed <= 200 {
		t.Errorf("the proposed resolution %s is not beyond the stated 200 W", res.Proposed)
	}
	if at := check("500", 500); !at.Passed || at.Proposal != nil || len(at.Faults) != 0 {
		t.Errorf("a device resolving exactly at its stated 500 W: passed %v proposal %+v findings %v", at.Passed, at.Proposal, kinds(at))
	}
}
