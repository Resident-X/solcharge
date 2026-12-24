package commission_test

import (
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
)

// endedLog is what a finisher told its caller: how a load's kept check stood
// after each measurement that changed it.
type endedLog struct {
	mu   sync.Mutex
	list []string
}

func (e *endedLog) add(_, failure string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, failure)
}

func (e *endedLog) last(t *testing.T) string {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.list) == 0 {
		t.Fatal("the finisher told its caller nothing")
	}
	return e.list[len(e.list)-1]
}

// withEnded gives the rig a finisher that also tells its caller, and names the
// configuration file in the adopt command.
func (f *finishRig) withEnded() *endedLog {
	log := &endedLog{}
	f.fin = commission.NewFinisher(commission.FinisherOptions{Passes: f.cov, Path: f.paths.Control, Dir: f.t.TempDir(),
		Keep:       func(s commission.Section) error { f.kept = append(f.kept, s); return nil },
		ConfigPath: "site.yaml", Ended: log.add})
	return log
}

// REQ-COMMISSIONING-CHECK-001.C4, REQ-COMMISSIONING-CHECK-001.C11: a mismatch a
// later measurement of a held-back range reports, for a charger resolving
// more coarsely than stated, carries a proposal bound to the configuration, in
// the kept state record, and the reason the running system reports names it
// with the adopt command.
func TestDeferredCoarseResolutionCarriesProposalNamedInTheReason(t *testing.T) {
	f := newFinishRig(t)
	log := f.withEnded()
	f.cp.SetCoarserResolution(1.2)
	was := f.now()
	f.steady()
	f.hold(f.target(), 120*time.Second)
	got := f.now()
	if got.Passed || len(got.Findings) == 0 || got.Proposal == nil || len(got.Faults) != 0 {
		t.Fatalf("passed %v findings %v proposal %+v faults %+v", got.Passed, kinds(got), got.Proposal, got.Faults)
	}
	fd := got.Findings[len(got.Findings)-1]
	st := got.Steps[len(got.Steps)-1]
	wantA := math.Ceil(math.Abs(st.ExpectedW-fd.MeasuredW)/volts*100-1e-9) / 100
	var res *commission.Change
	for i, c := range got.Proposal.Changes {
		if c.Path == "resolution_a" {
			res = &got.Proposal.Changes[i]
		}
	}
	if res == nil || res.Class != commission.ClassCharacteristic {
		t.Fatalf("no resolution in the proposal: %+v", got.Proposal)
	}
	if math.Abs(num(t, res.Proposed)-wantA) > 1e-9 || num(t, res.Proposed) <= num(t, res.Current) {
		t.Errorf("the resolution proposed is %s, want the gap %.2f A rounded up, above %s", res.Proposed, wantA, res.Current)
	}
	for _, c := range got.Proposal.Changes {
		if c.Class == commission.ClassTightens && !(num(t, c.Proposed) > num(t, c.Current)) {
			t.Errorf("%s is marked as only tightening but is not raised: %+v", c.Path, c)
		}
	}
	if got.Proposal.Load != "charger" || got.Proposal.Fingerprint == "" || got.Proposal.Fingerprint != f.inst.Fingerprint() {
		t.Errorf("the proposal is not bound to the configuration: %+v, configuration %q", got.Proposal, f.inst.Fingerprint())
	}
	if n := len(f.kept); n == 0 || f.kept[n-1].Loads["charger"].Proposal == nil || f.kept[n-1].Loads["charger"].Proposal.ID != got.Proposal.ID {
		t.Error("the proposal was not kept in the state record")
	}
	reason := log.last(t)
	if !strings.Contains(reason, got.Proposal.ID) || !strings.Contains(reason, "solcharge adopt site.yaml "+got.Proposal.ID) {
		t.Errorf("the reason the load reports does not name the proposal and the adopt command: %q", reason)
	}
	if was.Proposal != nil {
		t.Error("the check's own record carried a proposal before the measurement")
	}
}

// REQ-COMMISSIONING-CHECK-001.C4, REQ-COMMISSIONING-CHECK-001.C11: a slow
// charger found by a later measurement is proposed a response time, and a step
// the charger follows leaves no proposal and a reason that names none (near-miss).
func TestDeferredSlowResponseIsProposedAndACleanStepProposesNothing(t *testing.T) {
	f := newFinishRig(t)
	log := f.withEnded()
	f.steady()
	f.hold(f.now().Unreached.FromW+2*volts, 90*time.Second)
	if got := f.now(); got.Proposal != nil || len(got.Faults) != 0 || !got.Passed {
		t.Fatalf("a followed step left a proposal %+v faults %+v passed %v", got.Proposal, got.Faults, got.Passed)
	}
	if r := log.last(t); r != "" {
		t.Errorf("a followed step left the reason %q", r)
	}
	f2 := newFinishRig(t)
	log = f2.withEnded()
	f2.cp.SetSlowResponse(25 * time.Second)
	f2.steady()
	// A charger this slow offers other than it was sent for longer than its
	// response time, so it is commanded in whole amps: hold a whole one.
	// DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS.
	f2.hold(f2.now().Unreached.FromW+2.5*volts, 120*time.Second)
	got := f2.now()
	if got.Proposal == nil {
		t.Fatalf("a slow charger found later has no proposal: findings %v faults %+v", kinds(got), got.Faults)
	}
	c := got.Proposal.Changes[0]
	if c.Path != "response_time" || c.Class != commission.ClassCharacteristic {
		t.Fatalf("the change is %+v", c)
	}
	var longest time.Duration
	for _, fd := range got.Findings {
		if fd.Kind == commission.KindSlowResponse {
			longest = max(longest, time.Duration(fd.ReachedAfter))
		}
	}
	if longest == 0 || c.Proposed != longest.String() {
		t.Errorf("the response time proposed is %s, want the longest measured, %s", c.Proposed, longest)
	}
	if !strings.Contains(log.last(t), got.Proposal.ID) {
		t.Errorf("the reason does not name the proposal: %q", log.last(t))
	}
}

// REQ-COMMISSIONING-CHECK-001.C4, REQ-COMMISSIONING-CHECK-001.C11: a later
// measurement replaces the pending proposal with one built from all of the
// load's recorded findings, so a response time the check measured is kept
// beside the resolution the measurement found.
func TestDeferredMeasurementKeepsTheChecksOwnResponseTimeInTheReplacement(t *testing.T) {
	f := newFinishRig(t)
	// The check's own record: passed cut short, with a slow finding the check
	// recorded before (its pass was earned on a stated response time).
	own := f.now()
	own.Findings = nil
	f.cov.Update("charger", func(r commission.Record) (commission.Record, bool) {
		r.Findings = []commission.Finding{{Kind: commission.KindSlowResponse, Step: 1, ReachedAfter: commission.Duration(90 * time.Second), Message: "own"}}
		r.Proposal, r.Faults = commission.Propose("charger", r, commission.Basis{Fingerprint: f.inst.Fingerprint(), WPerUnit: volts, Ceiling: 32})
		r.Passed = true // the record is kept as the check kept it, to be finished
		return r, true
	})
	before := f.now().Proposal
	if before == nil || before.Changes[0].Path != "response_time" {
		t.Fatalf("setup: the check's own proposal is %+v", before)
	}
	f.withEnded()
	f.cp.SetCoarserResolution(1.2)
	f.steady()
	f.hold(f.target(), 120*time.Second)
	got := f.now()
	paths := map[string]string{}
	if got.Proposal != nil {
		for _, c := range got.Proposal.Changes {
			paths[c.Path] = c.Proposed
		}
	}
	if paths["response_time"] != "1m30s" || paths["resolution_a"] == "" {
		t.Errorf("the replacement is %+v, want the check's response time kept beside a resolution", got.Proposal)
	}
	if got.Proposal != nil && got.Proposal.ID == before.ID {
		t.Error("the replacement kept the identity of the proposal it replaced")
	}
}
