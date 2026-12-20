package simprofile_test

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/simprofile"
)

func changeNamed(p *commission.Proposal, path string) (commission.Change, bool) {
	if p != nil {
		for _, c := range p.Changes {
			if c.Path == path {
				return c, true
			}
		}
	}
	return commission.Change{}, false
}

// REQ-COMMISSIONING-CHECK-001.C4: a
// continuous device slower than declared comes with one proposal of a response
// time, the longest measured rounded up to the second, bound to the
// configuration it ran against, and the report names the adopt command.
func TestSlowDeviceIsProposedItsMeasuredResponseTime(t *testing.T) {
	r := newRig(t)
	r.fleet.Device("wa").SetSlowResponse(20 * time.Second)
	rec := r.check("wa")
	p := rec.Proposal
	c, ok := changeNamed(p, "response_time")
	if !ok || len(p.Changes) != 1 || len(rec.Faults) != 0 {
		t.Fatalf("proposal %+v faults %+v findings %v", p, rec.Faults, kinds(rec))
	}
	var longest time.Duration
	for _, f := range rec.Findings {
		if f.Kind == commission.KindSlowResponse {
			longest = max(longest, time.Duration(f.ReachedAfter))
		}
	}
	if c.Current != "10s" || c.Proposed != longest.String() || longest <= 10*time.Second || longest%time.Second != 0 || c.Class != commission.ClassCharacteristic {
		t.Errorf("the change is %+v, the longest measured %s", c, longest)
	}
	if p.Load != "wa" || p.Fingerprint != r.inst.Fingerprint() || p.Fingerprint == "" {
		t.Errorf("the proposal is not bound to the configuration: %+v", p)
	}
	out := commission.Report("wa", rec, "site.yaml")
	if !strings.Contains(out, p.ID) || !strings.Contains(out, "solcharge adopt site.yaml "+p.ID) {
		t.Errorf("the report does not name the proposal and the adopt command:\n%s", out)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: a continuous device that resolves more
// coarsely than declared comes with a proposal of a resolution, the largest
// gap between commanded and settled rounded up, and its floor raised to the
// next whole multiple as a limit that only tightens.
func TestCoarseDeviceIsProposedItsResolutionAndARaisedFloor(t *testing.T) {
	r := newRig(t)
	r.fleet.Device("wa").SetCoarserResolution(300)
	rec := r.check("wa")
	res, ok := changeNamed(rec.Proposal, "resolution_w")
	if !ok || res.Class != commission.ClassCharacteristic || res.Current != "100" {
		t.Fatalf("proposal %+v findings %v", rec.Proposal, kinds(rec))
	}
	var gap float64
	for _, f := range rec.Findings {
		if f.Kind == commission.KindCoarseResolution {
			if g := rec.Steps[f.Step-1].ExpectedW - f.MeasuredW; g > gap {
				gap = g
			}
		}
	}
	if res.Proposed != num(math.Ceil(gap-1e-9)) {
		t.Errorf("the resolution proposed is %s W, want the largest gap %.1f W rounded up", res.Proposed, gap)
	}
	fl, ok := changeNamed(rec.Proposal, "floor_w")
	if !ok || fl.Class != commission.ClassTightens || fl.Current != "1000" {
		t.Errorf("the floor is not carried raised as a tightening: %+v", rec.Proposal.Changes)
	}
}

func num(x float64) string { return strconv.FormatFloat(x, 'f', -1, 64) }

// REQ-COMMISSIONING-CHECK-001.C4: an on/off device that draws other than its
// configured on draw comes with a proposal of the on draw, in whole watts, and
// its finding names on_draw_w, never the resolution key the configuration
// refuses for such a load; one that draws what is configured (boundary) comes
// with none.
func TestOnOffDeviceDrawingOtherThanDeclaredIsProposedItsOnDraw(t *testing.T) {
	r := newRig(t, [3]string{"site.yaml", "    profile: sw\n", "    profile: sw\n    on_draw_w: 1500\n"})
	rec := r.check("sw")
	c, ok := changeNamed(rec.Proposal, "on_draw_w")
	if !ok || c.Current != "1500" || c.Proposed != "2000" || c.Class != commission.ClassCharacteristic || len(rec.Proposal.Changes) != 1 || len(rec.Faults) != 0 {
		t.Fatalf("proposal %+v faults %+v findings %v", rec.Proposal, rec.Faults, kinds(rec))
	}
	for _, f := range rec.Findings {
		if f.Kind == commission.KindCoarseResolution && (!strings.Contains(f.Message, "on_draw_w") || strings.Contains(f.Message, "resolution_w")) {
			t.Errorf("the finding names the wrong key: %s", f.Message)
		}
	}
	exact := newRig(t, [3]string{"site.yaml", "    profile: sw\n", "    profile: sw\n    on_draw_w: 2000\n"}).check("sw")
	if !exact.Passed || exact.Proposal != nil || len(exact.Faults) != 0 {
		t.Errorf("a device drawing its configured on draw: passed %v proposal %+v faults %+v", exact.Passed, exact.Proposal, exact.Faults)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: a slow and a coarse mismatch of one load
// join one proposal, each value the most demanding measured.
func TestSlowAndCoarseMismatchesOfOneLoadJoinOneProposal(t *testing.T) {
	r := newRig(t)
	d := r.fleet.Device("wa")
	d.SetSlowResponse(20 * time.Second)
	d.SetCoarserResolution(300)
	rec := r.check("wa")
	if rec.Proposal == nil {
		t.Fatalf("no proposal: %v", kinds(rec))
	}
	for _, path := range []string{"response_time", "resolution_w"} {
		if _, ok := changeNamed(rec.Proposal, path); !ok {
			t.Errorf("the one proposal lacks %s: %+v", path, rec.Proposal.Changes)
		}
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: a resolution that leaves no whole step above
// the floor within the hard limit is a fault with a statement and no proposal.
func TestResolutionNoConfigurationCanHoldIsAFaultNotAProposal(t *testing.T) {
	r := newRig(t)
	r.fleet.Device("wa").SetCoarserResolution(3500)
	rec := r.check("wa")
	if rec.Proposal != nil || len(rec.Faults) != 1 || !strings.Contains(rec.Faults[0].Statement, "no change to the installation configuration") {
		t.Fatalf("proposal %+v faults %+v findings %v", rec.Proposal, rec.Faults, kinds(rec))
	}
	if out := commission.Report("wa", rec, "site.yaml"); !strings.Contains(out, "fault [coarse-resolution]") || strings.Contains(out, "solcharge adopt") {
		t.Errorf("the report:\n%s", out)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: a failure to engage the fail-safe is a fault
// with a statement and no proposal, for both control shapes; a device within
// its declaration (near-miss: one slower than nothing the check judges) gets
// neither.
func TestAFaultOfTheDeviceCarriesAStatementAndNoProposal(t *testing.T) {
	for _, name := range []string{"wa", "sw"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.fleet.Device(name).IgnoreFailSafe(true)
			rec := r.check(name)
			if rec.Proposal != nil || len(rec.Faults) == 0 || rec.Faults[0].Kind != commission.KindFailSafe ||
				!strings.Contains(rec.Faults[0].Statement, "must be fixed") {
				t.Fatalf("proposal %+v faults %+v findings %v", rec.Proposal, rec.Faults, kinds(rec))
			}
			clean := newRig(t).check(name)
			if !clean.Passed || clean.Proposal != nil || len(clean.Faults) != 0 {
				t.Errorf("a device as declared carries a proposal %+v or faults %+v", clean.Proposal, clean.Faults)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: near-misses: a device that follows a command
// within its declared response time, though later than the check first looked,
// and one resolving exactly as declared, get no proposal.
func TestDeviceWithinItsDeclarationGetsNoProposal(t *testing.T) {
	r := newRig(t)
	r.fleet.Device("wa").SetSlowResponse(5 * time.Second)
	if rec := r.check("wa"); !rec.Passed || rec.Proposal != nil || len(rec.Faults) != 0 {
		t.Errorf("a device 5 s slower inside its declared 10 s: passed %v proposal %+v faults %+v findings %v", rec.Passed, rec.Proposal, rec.Faults, kinds(rec))
	}
	r2 := newRig(t)
	r2.fleet.Device("wa").SetCoarserResolution(250)
	if rec := r2.check("wa"); !rec.Passed || rec.Proposal != nil {
		t.Errorf("a device settling on whole 250 W steps: passed %v proposal %+v findings %v", rec.Passed, rec.Proposal, kinds(rec))
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: a check that did not complete (a device not
// ready, or one interrupted) carries neither a proposal nor a fault, for both
// control shapes.
func TestAnIncompleteCheckCarriesNeitherAProposalNorAFault(t *testing.T) {
	cases := []struct {
		name     string
		set      func(d *simprofile.Device)
		load     string
		cutAfter int // where above 0, the load's link is lost at this many sleeps into the check
	}{
		{"a silent continuous device", func(d *simprofile.Device) { d.Silence(true) }, "wa", 0},
		{"an unavailable on/off device", func(d *simprofile.Device) { d.SetUnavailable(true) }, "sw", 0},
		{"an on/off device whose link is lost mid-check", func(d *simprofile.Device) {}, "sw", 6},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			c.set(r.fleet.Device(c.load))
			r.sleep(12 * time.Second) // a report interval, so the device's next report carries it
			var rec commission.Record
			if c.cutAfter == 0 {
				rec = r.check(c.load)
			} else {
				n := 0
				rec = commission.Run(context.Background(), commission.Env{Path: r.paths.Commissioning, Load: c.load, Sleep: func(d time.Duration) {
					if n++; n == c.cutAfter {
						r.fleet.Cut()
					}
					r.sleep(d)
				}})
			}
			if !has(rec, commission.KindNotReady) && !has(rec, commission.KindInterrupted) {
				t.Fatalf("the check was not incomplete: %v", kinds(rec))
			}
			if c.cutAfter > 0 && !has(rec, commission.KindInterrupted) {
				t.Errorf("a link lost mid-check did not interrupt it: %v", kinds(rec))
			}
			if rec.Proposal != nil || len(rec.Faults) != 0 {
				t.Errorf("an incomplete check carries proposal %+v faults %+v", rec.Proposal, rec.Faults)
			}
		})
	}
}
