package commission_test

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// stated is the edit that adds lines to the load's entry.
func stated(lines string) []string { return []string{pauseLine, pauseLine + lines} }

// JRN-CONFIGURE-SITE-001.C8, REQ-COMMISSIONING-VALIDITY-001.C2:
// the stated response time, resolution and floor are recorded in the entry; a
// change of response time or resolution, in either direction, or a lowered
// floor withdraws a pass, and a raised floor keeps it.
func TestStatedCharacteristicsWithdrawOrKeepAPass(t *testing.T) {
	const who = "Acme / Wallbox 7 / S-1"
	rec := func(edits []string) commission.Record {
		return commission.Record{Passed: true, DeviceType: "ocpp-charger", Identity: who,
			Entry: commission.EntryOf(parseEdited(t, edits...).Loads()[0]), CheckedAt: time.Now()}
	}
	entry := commission.EntryOf(parseEdited(t, stated("    response_time: 8s\n    resolution_a: 0.25\n    step_a: 0.5\n    floor_a: 8\n")...).Loads()[0])
	if entry.ResponseTime != commission.Duration(8*time.Second) || entry.Resolution != 0.25 || entry.Floor != 8 {
		t.Fatalf("the entry records response time %v, resolution %g, floor %g; want 8s, 0.25, 8",
			time.Duration(entry.ResponseTime), entry.Resolution, entry.Floor)
	}
	if e := commission.EntryOf(parseEdited(t).Loads()[0]); e.ResponseTime != commission.Duration(10*time.Second) || e.Resolution != 0.5 || e.Floor != 6 {
		t.Errorf("an unstated entry records %v, %g, %g; want the declared 10s, 0.5, 6", time.Duration(e.ResponseTime), e.Resolution, e.Floor)
	}
	const base = "    response_time: 8s\n    resolution_a: 0.25\n    step_a: 0.5\n    floor_a: 8\n"
	for _, c := range []struct {
		name    string
		now     string
		covered bool
		reason  string
	}{
		{"the same", base, true, ""},
		{"a faster response", "    response_time: 4s\n    resolution_a: 0.25\n    step_a: 0.5\n    floor_a: 8\n", false, "its response time"},
		{"a slower response", "    response_time: 20s\n    resolution_a: 0.25\n    step_a: 0.5\n    floor_a: 8\n", false, "its response time"},
		{"a finer resolution", "    response_time: 8s\n    resolution_a: 0.1\n    step_a: 0.5\n    floor_a: 8\n", false, "its resolution"},
		{"a coarser resolution", "    response_time: 8s\n    resolution_a: 0.5\n    step_a: 0.5\n    floor_a: 8\n", false, "its resolution"},
		{"a raised floor", "    response_time: 8s\n    resolution_a: 0.25\n    step_a: 0.5\n    floor_a: 10\n", true, ""},
		{"a lowered floor", "    response_time: 8s\n    resolution_a: 0.25\n    step_a: 0.5\n    floor_a: 7\n", false, "its floor"},
		{"the floor stated no longer", "    response_time: 8s\n    resolution_a: 0.25\n    step_a: 0.5\n", false, "its floor"},
	} {
		sec := commission.Section{Loads: map[string]commission.Record{"charger": rec(stated(base))}}
		cov := commission.NewCoverage(parseEdited(t, stated(c.now)...), sec)
		got, why := cov.Covers("charger", load.Report{Identity: who})
		if got != c.covered || !strings.Contains(why, c.reason) {
			t.Errorf("%s: covered %v (%q), want %v (%q)", c.name, got, why, c.covered, c.reason)
		}
	}
	// A pass that was earned before the entry recorded them, as the state file
	// of an earlier version holds it, is not taken for one of today's.
	old := rec(nil)
	old.Entry.ResponseTime, old.Entry.Resolution, old.Entry.Floor = 0, 0, 0
	cov := commission.NewCoverage(parseEdited(t), commission.Section{Loads: map[string]commission.Record{"charger": old}})
	if ok, _ := cov.Covers("charger", load.Report{Identity: who}); ok {
		t.Error("a pass with no recorded response time and resolution covers the load")
	}
}

var seconds = regexp.MustCompile(`at least (\d+)s with response_time`)

// JRN-CONFIGURE-SITE-001.C8, REQ-COMMISSIONING-CHECK-001.C1:
// the check judges a load against its stated response time and resolution: a
// charger that follows within the stated ones passes where it fails the
// declared ones, and the finding for one that does not follow names the
// measured value and the key to set.
func TestCheckJudgesAgainstStatedValues(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link for each case; runs in the daily full run and on demand")
	}
	run := func(t *testing.T, edits []string, set func(*simcp.ChargePoint)) commission.Record {
		r := newRig(t, edits...)
		set(r.cp)
		return r.check(context.Background(), nil)
	}
	t.Run("a slow charger passes its stated response time", func(t *testing.T) {
		rec := run(t, stated("    response_time: 40s\n"), func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second) })
		if !rec.Passed {
			t.Fatalf("a charger following within its stated 40s failed: %v", rec.Findings)
		}
		if rec.Entry.ResponseTime != commission.Duration(40*time.Second) {
			t.Errorf("the record's entry holds response time %v, want the stated 40s", time.Duration(rec.Entry.ResponseTime))
		}
	})
	t.Run("a coarse charger passes its stated resolution", func(t *testing.T) {
		rec := run(t, stated("    resolution_a: 2\n    step_a: 2\n"), func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(2) })
		if !rec.Passed {
			t.Fatalf("a charger resolving 2 A failed its stated 2 A resolution: %v", rec.Findings)
		}
	})
	t.Run("a slow charger fails the declared response time naming the key", func(t *testing.T) {
		rec := run(t, nil, func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second) })
		f := finding(t, rec, commission.KindSlowResponse)
		m := seconds.FindStringSubmatch(f.Message)
		if m == nil {
			t.Fatalf("the finding does not name a response time to state with response_time: %s", f.Message)
		}
		if n, _ := strconv.Atoi(m[1]); n < 25 || n > 35 {
			t.Errorf("the finding names %ss, want about the 25s the charger took", m[1])
		}
		if f.MeasuredW <= 0 || !strings.Contains(f.Message, "drew "+strconv.Itoa(int(f.MeasuredW+0.5))+" W") {
			t.Errorf("the finding names no measured draw (%g W): %s", f.MeasuredW, f.Message)
		}
	})
	t.Run("a coarse charger fails the declared resolution naming the key", func(t *testing.T) {
		rec := run(t, nil, func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(2) })
		f := finding(t, rec, commission.KindCoarseResolution)
		if !strings.Contains(f.Message, "resolution_a") || !strings.Contains(f.Message, "settled at "+strconv.Itoa(int(f.MeasuredW+0.5))+" W") || f.MeasuredW <= 0 {
			t.Errorf("the finding does not name the measured value and resolution_a: %s", f.Message)
		}
	})
}

func finding(t *testing.T, rec commission.Record, kind string) commission.Finding {
	t.Helper()
	i := slices.IndexFunc(rec.Findings, func(f commission.Finding) bool { return f.Kind == kind })
	if rec.Passed || i < 0 {
		t.Fatalf("passed %v with findings %v, want it failed naming %s", rec.Passed, kinds(rec), kind)
	}
	return rec.Findings[i]
}
