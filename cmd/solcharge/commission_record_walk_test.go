package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/simcp"
)

// JRN-CONFIGURE-SITE-001.C6, REQ-COMMISSIONING-CHECK-001.C5: a check of a slow
// charger through the program leaves, in the state file as raw JSON, findings
// (each with its kind and the draw measured) and a proposal (path, current,
// proposed value and identity); every field of the load's record is one the
// state documentation describes; and each finding and change in the record is in
// the report the installer reads, with the identity its adopt command names.
// Near-miss: a check that passes leaves findings empty, no proposal and no
// faults.
func TestWalkFailedCheckLeavesFindingsAndProposalInTheStructuredRecord(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, time.Time{}, relOpt{load: "    response_time: 20s\n",
		sim: func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second) }})
	r.pubOn = true
	r.step = time.Second
	r.solar = func(time.Time) float64 { return 9000 }
	code, report := r.commission()
	if code != exitRefused {
		t.Fatalf("the check exit %d, want it failed:\n%s", code, report)
	}
	rec := recordOf(t, r.dir, "charger")
	if rec == nil {
		t.Fatal("the state file holds no record of the load's check")
	}
	if rec["passed"] != false {
		t.Errorf("the record says the failed check passed: %v", rec["passed"])
	}

	findings, _ := rec["findings"].([]any)
	if len(findings) == 0 {
		t.Fatalf("the record holds no findings: %v", rec)
	}
	for _, f := range findings {
		m := f.(map[string]any)
		kind, _ := m["kind"].(string)
		msg, _ := m["message"].(string)
		if kind != "slow-response" || msg == "" {
			t.Errorf("finding %v, want a slow-response finding with its message", m)
		}
		if _, ok := m["measured_w"].(float64); !ok {
			t.Errorf("finding %v names no measured draw", m)
		}
		if reached, ok := m["reached_after"].(string); !ok || reached == "" {
			t.Errorf("finding %v names no time the load reached the level after", m)
		}
		if !strings.Contains(report, "finding [slow-response]: "+msg) {
			t.Errorf("the report does not carry the finding the record holds: %q\n%s", msg, report)
		}
	}

	prop, _ := rec["proposal"].(map[string]any)
	if prop == nil {
		t.Fatalf("the record holds no proposal: %v", rec)
	}
	id, _ := prop["id"].(string)
	if id == "" || prop["load"] != "charger" || prop["fingerprint"] == "" || id != proposalNamed(t, report) {
		t.Errorf("the proposal %v is not the one the report names (%s)", prop, proposalNamed(t, report))
	}
	changes, _ := prop["changes"].([]any)
	if len(changes) != 1 {
		t.Fatalf("the proposal holds %d changes, want the one response time", len(changes))
	}
	c := changes[0].(map[string]any)
	if c["path"] != "response_time" || c["current"] != "20s" || c["class"] != "characteristic" || c["proposed"] == "" {
		t.Errorf("the change %v, want a response time from the stated 20s", c)
	}
	if want := fmt.Sprintf("response_time: %s -> %s", c["current"], c["proposed"]); !strings.Contains(report, want) {
		t.Errorf("the report does not carry the change %q the record holds:\n%s", want, report)
	}

	// Every field the load's record holds is one the documentation describes.
	var got []string
	recordPaths(rec, "sections.commissioning.loads.<load>", &got)
	doc := documentedPaths(t)
	for _, p := range got {
		if !slices.Contains(doc, p) {
			t.Errorf("the record holds %s, which docs/STATE.md does not describe", p)
		}
	}
	if len(got) < 20 {
		t.Errorf("only %d fields found in the record", len(got))
	}
}

// JRN-CONFIGURE-SITE-001.C6, REQ-COMMISSIONING-CHECK-001.C5 near-miss: a check
// that passes, the charger behaving as stated, leaves findings empty, and no
// proposal and no faults, in the same structured record.
func TestWalkPassingCheckLeavesNoFindingsAndNoProposalInTheRecord(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, time.Time{})
	r.pubOn = true
	r.step = time.Second
	r.solar = func(time.Time) float64 { return 9000 }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("the check of a charger as stated: exit %d\n%s", code, out)
	}
	clean := recordOf(t, r.dir, "charger")
	if clean == nil || clean["passed"] != true {
		t.Fatalf("the passing check's record: %v", clean)
	}
	if f, ok := clean["findings"].([]any); !ok || len(f) != 0 {
		t.Errorf("a passing check left findings %v, want an empty list", clean["findings"])
	}
	for _, k := range []string{"proposal", "faults"} {
		if _, ok := clean[k]; ok {
			t.Errorf("a passing check left %s: %v", k, clean[k])
		}
	}
}

// JRN-CONFIGURE-SITE-001.C6, REQ-COMMISSIONING-CHECK-001.C5: a fault no
// configuration change resolves (the charger's fail-safe is never seen to
// engage) leaves its statement in the record's faults, in the report, and no
// proposal.
func TestWalkFaultIsInTheStructuredRecordWithNoProposal(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, time.Time{}, relOpt{sim: func(cp *simcp.ChargePoint) { cp.IgnoreFailSafe(true) }})
	r.pubOn = true
	r.step = time.Second
	r.solar = func(time.Time) float64 { return 9000 }
	code, report := r.commission()
	if code != exitRefused {
		t.Fatalf("the check exit %d, want it failed:\n%s", code, report)
	}
	rec := recordOf(t, r.dir, "charger")
	faults, _ := rec["faults"].([]any)
	if len(faults) == 0 || rec["proposal"] != nil {
		t.Fatalf("faults %v, proposal %v: want a fault and no proposal", faults, rec["proposal"])
	}
	for _, f := range faults {
		m := f.(map[string]any)
		st, _ := m["statement"].(string)
		if m["kind"] != "fail-safe-not-engaged" || !strings.Contains(st, "must be fixed") || !strings.Contains(report, "fault [fail-safe-not-engaged]: "+st) {
			t.Errorf("fault %v is not in the report:\n%s", m, report)
		}
	}
	if strings.Contains(report, "solcharge adopt") {
		t.Errorf("the report offers an adoption of a fault:\n%s", report)
	}
}
