package commission_test

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/state"
)

// a continuous load commanded in watts: resolution 100 W, floor 1000 W, a
// response time of 10 s, and a ceiling of 4000 W under its hard limit.
var wattsBasis = commission.Basis{Fingerprint: "sha256:aa", Watts: true, WPerUnit: 1, Ceiling: 4000}

func wattsRecord(fs ...commission.Finding) commission.Record {
	return commission.Record{
		CheckedAt: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC),
		Entry:     commission.Entry{ResponseTime: commission.Duration(10 * time.Second), Resolution: 100, Floor: 1000},
		Steps:     []commission.Step{{ExpectedW: 1000}, {ExpectedW: 2000}, {ExpectedW: 3000}},
		Findings:  fs,
	}
}

func slow(step int, after time.Duration) commission.Finding {
	return commission.Finding{Kind: commission.KindSlowResponse, Step: step, ReachedAfter: commission.Duration(after)}
}

func coarse(step int, settledW float64) commission.Finding {
	return commission.Finding{Kind: commission.KindCoarseResolution, Step: step, MeasuredW: settledW}
}

func changeOf(p *commission.Proposal, path string) (commission.Change, bool) {
	if p != nil {
		for _, c := range p.Changes {
			if c.Path == path {
				return c, true
			}
		}
	}
	return commission.Change{}, false
}

// REQ-COMMISSIONING-CHECK-001.C4: a response
// time the device does not meet is proposed at the most demanding measurement,
// carrying the load, the fingerprint it is bound to and its own identity; a
// load within its declared response time gets none, and a value at the declared
// one (the boundary) or below it is never proposed but a fault.
func TestSlowResponseIsProposedAtTheMostDemandingMeasurement(t *testing.T) {
	p, faults := commission.Propose("heater", wattsRecord(slow(1, 12*time.Second), slow(3, 30*time.Second), slow(2, 21*time.Second)), wattsBasis)
	if p == nil || len(faults) != 0 {
		t.Fatalf("proposal %+v, faults %v", p, faults)
	}
	c, ok := changeOf(p, "response_time")
	if !ok || len(p.Changes) != 1 || c.Current != "10s" || c.Proposed != "30s" || c.Class != commission.ClassCharacteristic || c.Measurement == "" {
		t.Errorf("the change is %+v of %+v", c, p.Changes)
	}
	if p.Load != "heater" || p.Fingerprint != wattsBasis.Fingerprint || !strings.HasPrefix(p.ID, "p-") || len(p.ID) < 8 {
		t.Errorf("the proposal does not carry its load, fingerprint and identity: %+v", p)
	}
	for _, c := range []struct {
		name  string
		after time.Duration
	}{
		{"boundary: a measurement exactly at the declared value", 10 * time.Second},
		{"near-miss: a measurement under the declared value", 9 * time.Second},
		{"no measurement of how long it took", 0},
	} {
		if p, faults := commission.Propose("heater", wattsRecord(slow(1, c.after)), wattsBasis); p != nil || len(faults) != 1 {
			t.Errorf("%s: proposal %+v faults %v", c.name, p, faults)
		}
	}
	if p, _ := commission.Propose("heater", wattsRecord(slow(1, 11*time.Second)), wattsBasis); p == nil || p.Changes[0].Proposed != "11s" {
		t.Errorf("one second over the declared value is not proposed at 11s: %+v", p)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: a coarser resolution is proposed at the
// largest gap between the commanded and the settled level, with the floor
// raised to the next whole multiple of it as a limit that only tightens; a
// floor already a whole multiple is not carried (boundary), and a gap no
// larger than the resolution in force proposes nothing.
func TestCoarseResolutionIsProposedAtTheLargestGapWithTheFloorRaised(t *testing.T) {
	p, faults := commission.Propose("heater", wattsRecord(coarse(1, 800), coarse(2, 1700), coarse(3, 2900)), wattsBasis)
	if p == nil || len(faults) != 0 {
		t.Fatalf("proposal %+v, faults %v", p, faults)
	}
	r, ok := changeOf(p, "resolution_w")
	if !ok || r.Current != "100" || r.Proposed != "300" || r.Class != commission.ClassCharacteristic {
		t.Errorf("the resolution change is %+v", r)
	}
	f, ok := changeOf(p, "floor_w")
	if !ok || f.Current != "1000" || f.Proposed != "1200" || f.Class != commission.ClassTightens || len(p.Changes) != 2 {
		t.Errorf("the floor change is %+v of %+v", f, p.Changes)
	}
	// boundary: the gap is a whole multiple of a floor already
	p, _ = commission.Propose("heater", wattsRecord(coarse(1, 800)), wattsBasis)
	if _, raised := changeOf(p, "floor_w"); p == nil || raised || p.Changes[0].Proposed != "200" {
		t.Errorf("a floor of 1000 W is a whole multiple of 200 W, yet %+v", p)
	}
	// a rounding up: a gap of 150.4 W is proposed at 151 W
	p, _ = commission.Propose("heater", wattsRecord(coarse(1, 849.6)), wattsBasis)
	if c, _ := changeOf(p, "resolution_w"); c.Proposed != "151" {
		t.Errorf("a gap of 150.4 W is proposed at %s W, want 151", c.Proposed)
	}
}

// DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH, REQ-COMMISSIONING-CHECK-001.C4:
// a coarse finding the proposal rules cannot resolve (the check's own judge never
// yields one, so this is the fallback asserted on a hand-made record) is a fault,
// never silence: a gap within the resolution in force, and an on draw equal to
// the one stated.
func TestACoarseFindingNoChangeResolvesIsAFaultNotSilence(t *testing.T) {
	p, faults := commission.Propose("heater", wattsRecord(coarse(1, 900)), wattsBasis)
	if p != nil || len(faults) != 1 || faults[0].Kind != commission.KindCoarseResolution || faults[0].Statement == "" {
		t.Errorf("a gap at the resolution in force: %+v %v", p, faults)
	}
	p, faults = commission.Propose("kettle", onOffRecord(coarse(2, 1500)), onOffBasis)
	if p != nil || len(faults) != 1 || faults[0].Kind != commission.KindCoarseResolution {
		t.Errorf("an on draw equal to the stated one: %+v %v", p, faults)
	}
}

// DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH, REQ-COMMISSIONING-CHECK-001.C4:
// a response time is proposed only where it and the reporting interval fall
// short of the load's fail-safe time (the strict-validation rule), else it is a
// fault; just inside (near-miss) is proposed, exactly at (boundary) is a fault,
// and a load with no fail-safe time is unbounded.
func TestResponseTimeIsProposedOnlyWhereItLeavesRoomUnderTheFailSafe(t *testing.T) {
	b := wattsBasis
	b.Refusal = func(c commission.Candidate) string { // the strict-validation rule: response time + report interval < fail-safe
		if c.ResponseTime+10*time.Second >= 60*time.Second {
			return "the fail-safe would engage before the load can be seen to follow a command"
		}
		return ""
	}
	for _, c := range []struct {
		name     string
		after    time.Duration
		proposed bool
	}{
		{"positive: well inside", 30 * time.Second, true},
		{"near-miss: just inside the bound", 50*time.Second - time.Nanosecond, true},
		{"boundary: exactly at the bound", 50 * time.Second, false},
		{"beyond the bound", 55 * time.Second, false},
	} {
		p, faults := commission.Propose("heater", wattsRecord(slow(2, c.after)), b)
		if c.proposed && (p == nil || len(faults) != 0) {
			t.Errorf("%s: proposal %+v faults %v", c.name, p, faults)
		}
		if !c.proposed && (p != nil || len(faults) != 1 || faults[0].Kind != commission.KindSlowResponse || faults[0].Step != 2 || faults[0].Statement == "") {
			t.Errorf("%s: proposal %+v faults %v", c.name, p, faults)
		}
	}
	b.Refusal = nil
	if p, faults := commission.Propose("heater", wattsRecord(slow(1, 10*time.Minute)), b); p == nil || len(faults) != 0 {
		t.Errorf("no fail-safe time: proposal %+v faults %v", p, faults)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: a load commanded in amps is proposed a
// resolution in amps, and a step off a whole multiple of it is raised to the
// next one before the floor is, each only tightening.
func TestCoarseAmpLoadCarriesItsStepAndFloorRaised(t *testing.T) {
	b := commission.Basis{Fingerprint: "sha256:bb", WPerUnit: 230, Ceiling: 32}
	rec := commission.Record{CheckedAt: time.Now(), Entry: commission.Entry{StepA: 0.5, Resolution: 0.25, Floor: 6},
		Steps:    []commission.Step{{ExpectedW: 2300}},
		Findings: []commission.Finding{coarse(1, 2300-230*1.2)}}
	p, faults := commission.Propose("car", rec, b)
	if p == nil || len(faults) != 0 {
		t.Fatalf("proposal %+v faults %v", p, faults)
	}
	want := map[string][2]string{"resolution_a": {"0.25", "1.2"}, "step_a": {"0.5", "1.2"}, "floor_a": {"6", "6"}}
	for path, w := range want {
		c, ok := changeOf(p, path)
		if path == "floor_a" {
			// 6 is not a whole multiple of 1.2? it is: 5 * 1.2
			if ok {
				t.Errorf("floor_a carried though 6 A is a whole multiple of 1.2 A: %+v", c)
			}
			continue
		}
		if !ok || c.Current != w[0] || c.Proposed != w[1] {
			t.Errorf("%s: %+v, want %v", path, c, w)
		}
	}
	if c, _ := changeOf(p, "step_a"); c.Class != commission.ClassTightens {
		t.Errorf("the step is not marked as only tightening: %+v", c)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: a resolution that leaves no whole step above
// the floor within the hard limit is a fault with no proposal, and a resolution
// that leaves exactly one step (the boundary) is proposed.
func TestResolutionNoValidConfigurationHoldsIsAFault(t *testing.T) {
	// ceiling 4000, floor 1000: a resolution of 3000 puts the floor at 3000
	// and the next step at 6000
	rec := wattsRecord(coarse(1, 0))
	rec.Steps[0].ExpectedW = 3000
	p, faults := commission.Propose("heater", rec, wattsBasis)
	if p != nil || len(faults) != 1 || faults[0].Kind != commission.KindCoarseResolution || !strings.Contains(faults[0].Statement, "no change to the installation configuration") {
		t.Fatalf("proposal %+v, faults %+v", p, faults)
	}
	// boundary: a resolution of 1500 W puts the floor at 1500 and a step at
	// 3000 within the 4000 W ceiling
	rec.Steps[0].ExpectedW = 1500
	if p, faults = commission.Propose("heater", rec, wattsBasis); p == nil || len(faults) != 0 {
		t.Errorf("a resolution leaving a whole step above the floor was not proposed: %+v %v", p, faults)
	}
	// boundary: one that leaves exactly one step above the floor (floor 2000,
	// step 2000, top 4000)
	rec.Steps[0].ExpectedW = 2000
	if p, faults = commission.Propose("heater", rec, wattsBasis); p == nil || len(faults) != 0 {
		t.Errorf("a resolution leaving exactly one step above the floor was refused: %+v %v", p, faults)
	}
	// near-miss: a hair over it leaves none (floor 2001, step 2001, top 4002 > 4000)
	rec.Steps[0].ExpectedW = 2001
	if p, faults = commission.Propose("heater", rec, wattsBasis); p != nil || len(faults) != 1 {
		t.Errorf("a resolution leaving no step above the floor was proposed: %+v %v", p, faults)
	}
}

var onOffBasis = commission.Basis{Fingerprint: "sha256:cc", Watts: true, OnOff: true, WPerUnit: 1, Ceiling: 0,
	Refusal: func(c commission.Candidate) string {
		if c.Floor > 2300 {
			return "the on draw is above the load's hard limit"
		}
		return ""
	}}

func onOffRecord(fs ...commission.Finding) commission.Record {
	return commission.Record{CheckedAt: time.Now(), Entry: commission.Entry{ResponseTime: commission.Duration(20 * time.Second), Floor: 1500},
		Steps: []commission.Step{{ExpectedW: 0}, {ExpectedW: 1500}}, Findings: fs}
}

// REQ-COMMISSIONING-CHECK-001.C4: an on/off load drawing other than declared is
// proposed an on draw in whole watts, rounded up; one that draws more than its
// hard limit allows is a fault, as is one that drew nothing; one at the limit
// (boundary) is proposed.
func TestOnDrawIsProposedInWholeWattsAndOneAboveTheHardLimitIsAFault(t *testing.T) {
	p, faults := commission.Propose("kettle", onOffRecord(coarse(2, 1999.2)), onOffBasis)
	c, ok := changeOf(p, "on_draw_w")
	if !ok || len(faults) != 0 || c.Current != "1500" || c.Proposed != "2000" || c.Class != commission.ClassCharacteristic || len(p.Changes) != 1 {
		t.Fatalf("on draw proposal %+v faults %v", p, faults)
	}
	if p, _ := commission.Propose("kettle", onOffRecord(coarse(2, 2300)), onOffBasis); p == nil {
		t.Error("an on draw exactly at the hard limit was not proposed")
	}
	for name, w := range map[string]float64{"above the hard limit": 2300.4, "no draw": 0} {
		if p, faults := commission.Propose("kettle", onOffRecord(coarse(2, w)), onOffBasis); p != nil || len(faults) != 1 {
			t.Errorf("%s: proposal %+v faults %v", name, p, faults)
		}
	}
	if p, _ := commission.Propose("kettle", onOffRecord(coarse(2, 1500)), onOffBasis); p != nil {
		t.Errorf("a draw at the declared on draw was proposed: %+v", p)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: several mismatches of one load join one
// proposal, each value the most demanding measured; every other kind of
// finding is a fault with a statement and no proposal; a check that did not
// complete carries neither.
func TestSeveralMismatchesJoinOneProposalAndEveryOtherKindIsAFault(t *testing.T) {
	rec := wattsRecord(slow(1, 25*time.Second), coarse(2, 1700), slow(3, 40*time.Second), coarse(3, 2800))
	p, faults := commission.Propose("heater", rec, wattsBasis)
	if p == nil || len(faults) != 0 {
		t.Fatalf("%+v %v", p, faults)
	}
	if r, _ := changeOf(p, "response_time"); r.Proposed != "40s" {
		t.Errorf("the response time is %s, want the most demanding, 40s", r.Proposed)
	}
	if r, _ := changeOf(p, "resolution_w"); r.Proposed != "300" {
		t.Errorf("the resolution is %s, want the largest gap, 300", r.Proposed)
	}
	faultKinds := []string{commission.KindNoReading, commission.KindSiteDisagrees, commission.KindEnergyDisagrees, commission.KindFailSafe,
		commission.KindNoStep, commission.KindNotStopped, commission.KindRunState, commission.KindProgress, commission.KindProgressStuck}
	for _, k := range faultKinds {
		p, faults := commission.Propose("heater", wattsRecord(commission.Finding{Kind: k, Step: 1}), wattsBasis)
		if p != nil || len(faults) != 1 || faults[0].Kind != k || faults[0].Step != 1 ||
			!strings.Contains(faults[0].Statement, "no change to the installation configuration resolves it") || !strings.Contains(faults[0].Statement, "must be fixed") {
			t.Errorf("%s: proposal %+v faults %+v", k, p, faults)
		}
	}
	// a fault beside a characteristic mismatch: both, the proposal for the one
	p, faults = commission.Propose("heater", wattsRecord(slow(1, 25*time.Second), commission.Finding{Kind: commission.KindFailSafe}), wattsBasis)
	if p == nil || len(faults) != 1 || faults[0].Kind != commission.KindFailSafe {
		t.Errorf("a fault beside a slow response: %+v %v", p, faults)
	}
	for _, k := range []string{commission.KindNotReady, commission.KindInterrupted} {
		p, faults := commission.Propose("heater", wattsRecord(slow(1, 25*time.Second), commission.Finding{Kind: commission.KindFailSafe}, commission.Finding{Kind: k}), wattsBasis)
		if p != nil || len(faults) != 0 {
			t.Errorf("an incomplete check (%s) carries proposal %+v faults %v", k, p, faults)
		}
	}
	if p, faults := commission.Propose("heater", wattsRecord(), wattsBasis); p != nil || len(faults) != 0 {
		t.Errorf("a clean check carries %+v %v", p, faults)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: a proposal never loosens a limit or
// protection: whatever the findings, no change it carries lowers a floor or
// raises anything but a step or floor, and the only limits it carries are
// marked as tightening.
func TestAProposalNeverLoosensALimit(t *testing.T) {
	for _, rec := range []commission.Record{
		wattsRecord(coarse(1, 800), slow(1, 99*time.Second)),
		wattsRecord(coarse(1, 100)),
		wattsRecord(coarse(3, 0), coarse(2, 1000)),
	} {
		p, _ := commission.Propose("heater", rec, wattsBasis)
		if p == nil {
			continue
		}
		for _, c := range p.Changes {
			switch c.Path {
			case "response_time", "resolution_w", "on_draw_w":
				if c.Class != commission.ClassCharacteristic {
					t.Errorf("%s is not a characteristic: %+v", c.Path, c)
				}
			case "floor_w", "step_a":
				if c.Class != commission.ClassTightens || !(num(t, c.Proposed) > num(t, c.Current)) {
					t.Errorf("%s does not only tighten: %+v", c.Path, c)
				}
			default:
				t.Errorf("a proposal changes %s, which is neither a characteristic nor a limit it tightens", c.Path)
			}
		}
	}
}

func num(t *testing.T, s string) float64 {
	t.Helper()
	x, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// REQ-COMMISSIONING-CHECK-001.C4: the proposal is kept in the state record,
// with its fingerprint and changes, and read back unchanged; a later check of
// the load replaces its pending proposal, and a later clean check ends it.
func TestProposalIsKeptInTheStateRecordAndReplacedByALaterCheck(t *testing.T) {
	first := wattsRecord(slow(1, 25*time.Second))
	p1, _ := commission.Propose("heater", first, wattsBasis)
	first.Proposal = p1
	cov := commission.NewCoverage(parseEdited(t), commission.Section{})
	cov.Record("heater", first)
	dir := t.TempDir()
	keep := func(sec commission.Section) {
		f, err := state.Empty().With(commission.SectionName, sec)
		if err != nil {
			t.Fatal(err)
		}
		w := state.NewWriter(dir)
		w.Put(f)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	sec, _ := cov.Get("heater")
	keep(commission.Section{Loads: map[string]commission.Record{"heater": sec}})
	got, _, err := commission.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	k := got.Loads["heater"].Proposal
	if k == nil || k.ID != p1.ID || k.Fingerprint != p1.Fingerprint || len(k.Changes) != 1 || k.Changes[0] != p1.Changes[0] {
		t.Fatalf("the kept proposal %+v is not the one made, %+v", k, p1)
	}
	// a later check, slower still, replaces it
	second := wattsRecord(slow(1, 41*time.Second))
	second.CheckedAt = first.CheckedAt.Add(time.Hour)
	second.Proposal, _ = commission.Propose("heater", second, wattsBasis)
	out := cov.Record("heater", second)
	if r := out.Loads["heater"].Proposal; r == nil || r.ID == p1.ID || r.Changes[0].Proposed != "41s" {
		t.Errorf("the later check did not replace the pending proposal: %+v", r)
	}
	// a later clean check ends it
	clean := wattsRecord()
	clean.CheckedAt = second.CheckedAt.Add(time.Hour)
	clean.Passed = true
	if out := cov.Record("heater", clean); out.Loads["heater"].Proposal != nil {
		t.Error("a clean check left a pending proposal")
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: the proposal's identity differs for a
// replacement built from other findings or another check, so the adopt command
// can name one unambiguously, and is the same for the same findings.
func TestProposalIdentityIsTypeableAndUniqueAcrossReplacements(t *testing.T) {
	a, _ := commission.Propose("heater", wattsRecord(slow(1, 25*time.Second)), wattsBasis)
	b, _ := commission.Propose("heater", wattsRecord(slow(1, 25*time.Second)), wattsBasis)
	c, _ := commission.Propose("heater", wattsRecord(slow(1, 26*time.Second)), wattsBasis)
	other := wattsRecord(slow(1, 25*time.Second))
	other.CheckedAt = other.CheckedAt.Add(time.Second)
	d, _ := commission.Propose("heater", other, wattsBasis)
	moved := wattsBasis
	moved.Fingerprint = "sha256:other"
	e, _ := commission.Propose("heater", wattsRecord(slow(1, 25*time.Second)), moved)
	if a.ID != b.ID {
		t.Error("the same findings give another identity")
	}
	seen := map[string]bool{a.ID: true}
	for _, p := range []*commission.Proposal{c, d, e} {
		if seen[p.ID] {
			t.Errorf("identity %s repeats across replacements", p.ID)
		}
		seen[p.ID] = true
	}
	if strings.ContainsAny(a.ID, " \t/:") || len(a.ID) > 16 {
		t.Errorf("the identity %q is not one a person can type", a.ID)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: the report prints each proposal's identity
// and values and names the adopt command, and each fault with its statement;
// a clean check prints neither.
func TestReportPrintsEachProposalAndFaultWithTheAdoptCommand(t *testing.T) {
	rec := wattsRecord(slow(1, 25*time.Second), commission.Finding{Kind: commission.KindFailSafe, Message: "no fail-safe"})
	rec.Proposal, rec.Faults = commission.Propose("heater", rec, wattsBasis)
	out := commission.Report("heater", rec, "/etc/site.yaml")
	for _, want := range []string{rec.Proposal.ID, "response_time: 10s -> 25s", "characteristic", "solcharge adopt /etc/site.yaml " + rec.Proposal.ID,
		"fault [fail-safe-not-engaged]", "the device or its wiring must be fixed"} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks %q:\n%s", want, out)
		}
	}
	clean := commission.Report("heater", wattsRecord(), "/etc/site.yaml")
	if strings.Contains(clean, "proposal") || strings.Contains(clean, "fault") || strings.Contains(clean, "adopt") {
		t.Errorf("a clean report mentions a proposal or fault:\n%s", clean)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: the reason a load carries names its
// pending proposal, with its identity and the adopt command; a record with no
// proposal names none, and a pass has no failure.
func TestFailureNamesThePendingProposalAndTheAdoptCommand(t *testing.T) {
	rec := wattsRecord(slow(1, 25*time.Second))
	rec.Proposal, _ = commission.Propose("heater", rec, wattsBasis)
	got := rec.FailureWith("site.yaml")
	if !strings.Contains(got, rec.Proposal.ID) || !strings.Contains(got, "solcharge adopt site.yaml "+rec.Proposal.ID) || !strings.Contains(got, "slow-response") {
		t.Errorf("the failure is %q", got)
	}
	rec.Proposal = nil
	if got := rec.FailureWith("site.yaml"); strings.Contains(got, "adopt") {
		t.Errorf("a record with no proposal names one: %q", got)
	}
	rec.Findings, rec.Passed = nil, true
	if got := rec.FailureWith("site.yaml"); got != "" {
		t.Errorf("a pass has the failure %q", got)
	}
}

// exampleBasis is the basis of the shipped example's charger, its proposals
// judged by the configuration's own strict validation of an entry with the
// site's hard limit and the load's plausible draw ceiling edited.
func exampleBasis(t *testing.T, edits ...string) (commission.Basis, commission.Entry, *config.Installation) {
	t.Helper()
	b, err := os.ReadFile("../../examples/ocpp-charger.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := string(b)
	for i := 0; i+1 < len(edits); i += 2 {
		if !strings.Contains(f, edits[i]) {
			t.Fatalf("the example has no %q", edits[i])
		}
		f = strings.Replace(f, edits[i], edits[i+1], 1)
	}
	inst, rep := config.Parse([]byte(f), device.Compiled())
	if len(rep) > 0 {
		t.Fatalf("the configuration is refused:\n%s", rep.Error())
	}
	judge := func(_ string, edit func(*config.Load)) string { return inst.RefusalOf(0, edit) }
	return commission.Basis{Fingerprint: "sha256:ee", WPerUnit: 230, Ceiling: 32, Refusal: commission.RefusalFrom(judge, "charger")},
		commission.EntryOf(inst.Loads()[0]), inst
}

func ampRecord(e commission.Entry, gapA float64) commission.Record {
	e.Floor, e.StepA, e.Resolution = 8, 0.5, 0.5
	return commission.Record{CheckedAt: time.Now(), Entry: e,
		Steps: []commission.Step{{ExpectedW: 2300}}, Findings: []commission.Finding{coarse(1, 2300-230*gapA)}}
}

// DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH, REQ-COMMISSIONING-CHECK-001.C4:
// a floor a coarser resolution raises is proposed only where strict validation
// of the entry accepts it: at the plausible draw ceiling at the variant's
// highest voltage (boundary) it is proposed, a watt under it (near-miss) it is
// a fault, and well under it (positive) it is proposed.
func TestARaisedFloorAbovePlausibleDrawIsAFaultNotAProposal(t *testing.T) {
	_, e, inst := exampleBasis(t)
	maxV := inst.Loads()[0].Variant.MaxV
	// a gap of 0.6 A: resolution 0.6, step 1.2, floor 8 raised to 8.4
	const raised = 8.4
	for _, c := range []struct {
		name     string
		maxW     float64
		proposed bool
	}{
		{"positive: ceiling far above", 10800, true},
		{"boundary: ceiling exactly the raised floor's draw", raised * maxV, true},
		{"near-miss: a watt under", raised*maxV - 1, false},
	} {
		b, _, _ := exampleBasis(t, "max_w: 10800", "max_w: "+strconv.FormatFloat(c.maxW, 'f', -1, 64))
		p, faults := commission.Propose("charger", ampRecord(e, 0.6), b)
		if c.proposed && (p == nil || len(faults) != 0) {
			t.Errorf("%s: proposal %+v faults %v", c.name, p, faults)
		}
		if !c.proposed && (p != nil || len(faults) != 1 || faults[0].Kind != commission.KindCoarseResolution || !strings.Contains(faults[0].Statement, "refused by validation")) {
			t.Errorf("%s: proposal %+v faults %v", c.name, p, faults)
		}
	}
}

// DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH, REQ-COMMISSIONING-CHECK-001.C4:
// a floor or on draw above the SITE's hard limit (below the load's own) is
// refused by the shared judge: at the limit it passes, just over it does not.
func TestAFloorAboveTheSiteHardLimitIsRefusedByTheSharedJudge(t *testing.T) {
	b, _, _ := exampleBasis(t, "  hard_limit_a: 63", "  hard_limit_a: 20")
	for _, c := range []struct {
		floorA  float64
		refused bool
	}{{10, false}, {20, false}, {20.5, true}} {
		if why := b.Refusal(commission.Candidate{Floor: c.floorA}); (why != "") != c.refused {
			t.Errorf("floor %v A under a 20 A site limit: refusal %q, want refused=%v", c.floorA, why, c.refused)
		}
	}
}

// REQ-COMMISSIONING-CHECK-001.C4:
// the on draw is asked of the shared judge as the entry's floor, and a refusal
// is a fault whose statement carries the judge's reason.
func TestAnOnDrawTheSharedJudgeRefusesIsAFaultCarryingItsReason(t *testing.T) {
	var asked []commission.Candidate
	b := onOffBasis
	b.Refusal = func(c commission.Candidate) string {
		asked = append(asked, c)
		if c.Floor > 1999 {
			return "the site hard limit would be exceeded"
		}
		return ""
	}
	p, faults := commission.Propose("kettle", onOffRecord(coarse(2, 2000)), b)
	if p != nil || len(faults) != 1 || !strings.Contains(faults[0].Statement, "the site hard limit would be exceeded") || len(asked) == 0 || asked[0].Floor != 2000 {
		t.Errorf("proposal %+v faults %v asked %+v", p, faults, asked)
	}
	if p, faults := commission.Propose("kettle", onOffRecord(coarse(2, 1999)), b); p == nil || len(faults) != 0 {
		t.Errorf("an on draw the judge accepts: %+v %v", p, faults)
	}
}

// REQ-COMMISSIONING-CHECK-001.C4: the response-time rule reaches a proposal
// through the configuration's own validation: just under the fail-safe time
// less the reporting interval it is proposed, exactly at it, a fault.
func TestResponseTimeIsJudgedByTheConfigurationsOwnValidation(t *testing.T) {
	b, e, inst := exampleBasis(t)
	limit := inst.Loads()[0].FailSafeAfter - inst.Tuning().ReportInterval
	rec := func(after time.Duration) commission.Record {
		r := ampRecord(e, 0)
		r.Findings = []commission.Finding{slow(1, after)}
		return r
	}
	if p, faults := commission.Propose("charger", rec(limit-time.Nanosecond), b); p == nil || len(faults) != 0 {
		t.Errorf("just inside: %+v %v", p, faults)
	}
	if p, faults := commission.Propose("charger", rec(limit), b); p != nil || len(faults) != 1 || faults[0].Kind != commission.KindSlowResponse {
		t.Errorf("exactly at the bound: %+v %v", p, faults)
	}
}

// DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH, REQ-COMMISSIONING-CHECK-001.C4:
// a slow-response finding no longer than the entry's response time (or with no
// time recorded) has no change that resolves it, so it is a fault, never
// silence; one just over it (near-miss) is proposed.
func TestASlowResponseNotAboveTheEntrysResponseTimeIsAFault(t *testing.T) {
	rec := wattsRecord(slow(2, 0))
	for name, after := range map[string]time.Duration{"no time recorded": 0, "at the entry's": time.Duration(rec.Entry.ResponseTime), "below": time.Duration(rec.Entry.ResponseTime) / 2} {
		r := wattsRecord(slow(2, after))
		if p, faults := commission.Propose("heater", r, wattsBasis); p != nil || len(faults) != 1 || faults[0].Kind != commission.KindSlowResponse {
			t.Errorf("%s: proposal %+v faults %v", name, p, faults)
		}
	}
	if p, faults := commission.Propose("heater", wattsRecord(slow(2, time.Duration(rec.Entry.ResponseTime)+time.Second)), wattsBasis); p == nil || len(faults) != 0 {
		t.Errorf("just over the entry's response time: %+v %v", p, faults)
	}
}

// DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH, REQ-COMMISSIONING-CHECK-001.C4:
// values that pass the judge one at a time but are refused together are
// faults carrying the reason, with no proposal; either alone is proposed.
func TestValuesRefusedOnlyTogetherAreFaultsNotAProposal(t *testing.T) {
	b := wattsBasis
	b.Refusal = func(c commission.Candidate) string {
		if c.ResponseTime > 0 && c.Floor > 0 {
			return "the response time and the floor may not both change"
		}
		return ""
	}
	rec := wattsRecord(slow(2, time.Hour), coarse(2, 2150))
	p, faults := commission.Propose("heater", rec, b)
	if p != nil || len(faults) != 2 {
		t.Fatalf("proposal %+v faults %v", p, faults)
	}
	for _, f := range faults {
		if !strings.Contains(f.Statement, "may not both change") {
			t.Errorf("fault without the refusal reason: %+v", f)
		}
	}
	if p, faults := commission.Propose("heater", wattsRecord(slow(2, time.Hour)), b); p == nil || len(faults) != 0 {
		t.Errorf("the response time alone: %+v %v", p, faults)
	}
}
