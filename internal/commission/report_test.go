package commission_test

import (
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/commission"
)

// REQ-COMMISSIONING-CHECK-001.C7, REQ-COMMISSIONING-CHECK-001.C10: the record
// never claims a disagreement that was not found: a step with nothing to
// compare against the site, and an energy the declaration says is not
// reported, print no "do not agree"; a comparison that did disagree still does.
func TestReportClaimsNoDisagreementWhereNothingWasCompared(t *testing.T) {
	off := commission.Step{CommandedW: 0, ExpectedW: 0, Followed: true}
	on := commission.Step{CommandedW: 2000, ExpectedW: 2000, MeasuredW: 2000, Followed: true,
		LoadChangeW: 2000, SiteChangeW: 2000, SiteCompared: true, SiteAgrees: true}
	clean := commission.Record{Passed: true, Steps: []commission.Step{off, on}}
	out := commission.Report("onoff", clean, "site.yaml")
	if strings.Contains(out, "do not agree") {
		t.Errorf("an on/off record with nothing compared and no energy claims a disagreement:\n%s", out)
	}
	if !strings.Contains(out, "energy: not compared") || !strings.Contains(out, "(agree)") {
		t.Errorf("the record should say energy was not compared and the compared step agreed:\n%s", out)
	}

	bad := on
	bad.SiteChangeW, bad.SiteAgrees = 0, false
	rec := commission.Record{Steps: []commission.Step{bad},
		Energy: commission.Energy{ReportedWh: 10, IntegratedWh: 50, Compared: true}}
	out = commission.Report("charger", rec, "site.yaml")
	if strings.Count(out, "do not agree") != 2 {
		t.Errorf("a real site and energy disagreement must still be printed:\n%s", out)
	}
}
