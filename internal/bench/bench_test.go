package bench_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/bench"
	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

func row(id string, unint, intended, solar, missed float64) bench.Row {
	c := bench.DefaultConfig()
	return bench.Row{ID: id, Digest: "d-" + id, Cond: bench.Conditions{FromS: 0, ToS: 86400, ImportValue: c.ImportValue, ExportValue: c.ExportValue}, Scores: map[string]float64{
		bench.Unintended: unint, bench.Intended: intended, bench.Solar: solar, bench.Missed: missed,
		bench.NetCost: unint/1000*c.ImportValue - solar/1000*c.ExportValue}}
}

func find(t *testing.T, r bench.Report, id, score string) bench.ReportRow {
	t.Helper()
	for _, x := range r.Rows {
		if x.ID == id && x.Score == score {
			return x
		}
	}
	t.Fatalf("no row %s %s in\n%s", id, score, r.Text())
	return bench.ReportRow{}
}

// REQ-BENCH-COMPARE-001.C1: every score is reported per scenario and in
// total, the difference being candidate less baseline.
func TestEveryScoreIsReportedPerScenarioAndInTotal(t *testing.T) {
	b := []bench.Row{row("a/1", 1000, 100, 5000, 50), row("b/1", 500, 0, 4000, 10)}
	k := []bench.Row{row("a/1", 1500, 120, 4000, 90), row("b/1", 500, 0, 4600, 10)}
	r := bench.Compare(b, k, bench.DefaultConfig())
	if len(r.Rows) != 3*len(bench.Names()) {
		t.Fatalf("%d rows, want %d (two scenarios and the total, each with every score)", len(r.Rows), 3*len(bench.Names()))
	}
	want := map[string]float64{bench.Unintended: 500, bench.Intended: 20, bench.Solar: -1000, bench.Missed: 40}
	for score, d := range want {
		if got := find(t, r, "a/1", score).Diff; got != d {
			t.Errorf("a/1 %s: difference %v, want %v", score, got, d)
		}
	}
	wantTotal := map[string]float64{bench.Unintended: 500, bench.Intended: 20, bench.Solar: -400, bench.Missed: 40}
	for score, d := range wantTotal {
		tot := find(t, r, "total", score)
		if tot.Diff != d || tot.Baseline == tot.Candidate {
			t.Errorf("total %s: %+v, want difference %v", score, tot, d)
		}
	}
}

// REQ-BENCH-COMPARE-001.C2: a difference within the tolerance is no change and
// one beyond it a change, at both sides of the tolerance; the tolerance is
// inclusive, and the total's is the tolerance times the scenario count.
func TestToleranceBoundary(t *testing.T) {
	c := bench.DefaultConfig() // 200 Wh
	for _, tc := range []struct {
		d       float64
		verdict string
	}{{199.5, bench.NoChange}, {200, bench.NoChange}, {200.5, bench.Change}, {-200, bench.NoChange}, {-200.5, bench.Change}, {0, bench.NoChange}} {
		r := bench.Compare([]bench.Row{row("a/1", 1000, 0, 5000, 0)}, []bench.Row{row("a/1", 1000+tc.d, 0, 5000, 0)}, c)
		if got := find(t, r, "a/1", bench.Unintended).Verdict; got != tc.verdict {
			t.Errorf("difference %v: verdict %q, want %q", tc.d, got, tc.verdict)
		}
	}
	// two scenarios, each 150 Wh off: each within 200, the total 300 within 400
	two := func(d float64) bench.Report {
		return bench.Compare([]bench.Row{row("a/1", 0, 0, 0, 0), row("b/1", 0, 0, 0, 0)},
			[]bench.Row{row("a/1", d, 0, 0, 0), row("b/1", d, 0, 0, 0)}, c)
	}
	if v := find(t, two(150), "total", bench.Unintended).Verdict; v != bench.NoChange {
		t.Errorf("total 300 against 2x200: %q", v)
	}
	if v := find(t, two(200.5), "total", bench.Unintended).Verdict; v != bench.Change {
		t.Errorf("total 401 against 2x200: %q", v)
	}
	// the tolerance is configuration: a tighter one turns the same difference into a change
	c.Tolerance[bench.Unintended] = 100
	if v := find(t, two(150), "a/1", bench.Unintended).Verdict; v != bench.Change {
		t.Errorf("150 against a configured 100: %q", v)
	}
}

// JRN-TUNE-CONTROL-001.C6: the ranking is repeated over every ratio of the
// range, inclusive of both ends, and each ratio where it differs from the
// reference's is reported on the net-cost row.
func TestRankingIsRepeatedAcrossTheRatioRange(t *testing.T) {
	c := bench.DefaultConfig() // reference ratio 6, range 2..12 step 2, net-cost tolerance 0.05
	if got := c.Ratios(); len(got) != 6 || got[0] != 2 || got[5] != 12 {
		t.Fatalf("ratios %v, want 2,4,...,12", got)
	}
	// The candidate imports 400 Wh more unintended and uses 400 Wh more solar:
	// worse than the baseline at the reference ratio, a tie at ratio 2.
	b := []bench.Row{row("a/1", 0, 0, 1000, 0)}
	k := []bench.Row{row("a/1", 400, 0, 1400, 0)}
	r := bench.Compare(b, k, c)
	nc := find(t, r, "a/1", bench.NetCost)
	if nc.Verdict != bench.RankingFlips || len(nc.Flipped) != 1 || nc.Flipped[0].Ratio != 2 || nc.Flipped[0].Outcome != "tie" || nc.Flipped[0].AtRef != "worse" {
		t.Errorf("net cost row %+v: want ranking differs at ratio 2 only (tie against worse at the reference)", nc)
	}
	if find(t, r, "total", bench.NetCost).Verdict != bench.RankingFlips {
		t.Errorf("the total's ranking should differ too")
	}
	if v := find(t, r, "a/1", bench.Solar).Verdict; v != bench.Change {
		t.Errorf("a score other than net cost carries only change or no change, got %q", v)
	}
	if !strings.Contains(r.Text(), "ranking differs at ratio\ta/1\t2.000\ttie") {
		t.Errorf("the flipped ratio is not reported:\n%s", r.Text())
	}
	// near miss: a candidate that is better at every ratio flips nowhere
	k = []bench.Row{row("a/1", 0, 0, 3000, 0)}
	for _, x := range bench.Compare(b, k, c).Rows {
		if len(x.Flipped) > 0 || x.Verdict == bench.RankingFlips {
			t.Errorf("a day better at every ratio flipped: %+v", x)
		}
	}
	// the reference ranking is the one at the configured values, so a range
	// holding only the reference cannot differ from it
	c.RatioMin, c.RatioMax = 6, 6
	if x := find(t, bench.Compare(b, []bench.Row{row("a/1", 400, 0, 1400, 0)}, c), "a/1", bench.NetCost); len(x.Flipped) != 0 {
		t.Errorf("range of the reference alone flipped: %+v", x)
	}
}

// DEC-BENCHMARK-SEEDED-SCENARIOS-AND-STORED-BASELINES: a stored row whose
// digest differs, or that is missing, is reported as stale and never compared.
func TestStaleBaselineIsReportedNotCompared(t *testing.T) {
	b := []bench.Row{row("a/1", 0, 0, 0, 0)}
	b[0].Digest = "old"
	k := []bench.Row{row("a/1", 999, 0, 0, 0), row("c/1", 0, 0, 0, 0)}
	r := bench.Compare(b, k, bench.DefaultConfig())
	if len(r.Rows) != 0 || len(r.Stale) != 2 {
		t.Errorf("rows %d stale %v, want 0 compared and 2 stale", len(r.Rows), r.Stale)
	}
	if !strings.Contains(r.Text(), "stale baseline\ta/1") || !strings.Contains(r.Text(), "stale baseline\tc/1") {
		t.Errorf("stale rows not reported:\n%s", r.Text())
	}
}

// The score file keeps every score and is read strictly.
func TestScoreFileRoundTripAndStrictRead(t *testing.T) {
	rows := []bench.Row{row("a/1", 1, 2, 3, 4)}
	b, err := bench.Encode(rows)
	if err != nil {
		t.Fatal(err)
	}
	got, err := bench.Decode(b)
	if err != nil || len(got) != 1 || got[0].Digest != "d-a/1" || got[0].Scores[bench.Missed] != 4 {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	for name, bad := range map[string]string{"unknown key": `{"scenarios":[],"x":1}`, "missing score": `{"scenarios":[{"id":"a/1","digest":"d","scores":{"net-cost":1}}]}`,
		"no digest": `{"scenarios":[{"id":"a/1","scores":{}}]}`} {
		if _, err := bench.Decode([]byte(bad)); err == nil {
			t.Errorf("%s: read without error", name)
		}
	}
}

func TestConfigIsValidated(t *testing.T) {
	if err := bench.DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	c := bench.DefaultConfig()
	c.RatioStep = 0
	c.Tolerance["nonsense"] = 1
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "ratio range") || !strings.Contains(err.Error(), "nonsense") {
		t.Errorf("both problems should be named: %v", err)
	}
}

// REQ-COST-COMPONENTS-001.C1, OBL-OBJECTIVE-001.C1: the net cost the benchmark
// reprices from watt-hours is the ledger's own cost at the same values, so the
// ratio sweep (which reprices) is exact.
func TestNetCostEqualsTheLedgersAtTheReference(t *testing.T) {
	sc, err := scenario.Generate("clear-summer/2")
	if err != nil {
		t.Fatal(err)
	}
	res, err := scenariorun.RunWindow(sc, 6*time.Hour+30*time.Minute, 11*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c := bench.DefaultConfig() // the simulated site's own values
	got := bench.FromLedger(sc.ID(), sc.Digest(), res.Ledger, c)
	tc := res.Ledger.Site.TotalCost
	if want := tc.UnintendedImport - tc.Solar; math.Abs(got.Scores[bench.NetCost]-want) > 1e-9 || got.Scores[bench.Solar] < 500 {
		t.Errorf("net cost %v, the ledger's %v, solar %v Wh", got.Scores[bench.NetCost], want, got.Scores[bench.Solar])
	}
}

// DEC-BENCHMARK-SEEDED-SCENARIOS-AND-STORED-BASELINES: a baseline taken over
// another window or priced at other import or export values is stale on the
// same path as a digest mismatch; matching conditions are compared.
func TestConditionsMismatchIsStaleNotCompared(t *testing.T) {
	c := bench.DefaultConfig()
	for name, mod := range map[string]func(*bench.Row){
		"window start": func(r *bench.Row) { r.Cond.FromS = 60 },
		"window end":   func(r *bench.Row) { r.Cond.ToS = 3600 },
		"import value": func(r *bench.Row) { r.Cond.ImportValue = 0.40 },
		"export value": func(r *bench.Row) { r.Cond.ExportValue = 0.10 },
	} {
		b := []bench.Row{row("a/1", 100, 0, 100, 0)}
		mod(&b[0])
		r := bench.Compare(b, []bench.Row{row("a/1", 900, 0, 100, 0)}, c)
		if len(r.Rows) != 0 || len(r.Stale) != 1 || r.Stale[0].ID != "a/1" {
			t.Errorf("%s: rows %d stale %v, want stale and not compared", name, len(r.Rows), r.Stale)
		}
		// the same mismatch on the candidate side is stale too
		r = bench.Compare([]bench.Row{row("a/1", 100, 0, 100, 0)}, b, c)
		if len(r.Rows) != 0 || len(r.Stale) != 1 {
			t.Errorf("%s (candidate side): rows %d stale %v", name, len(r.Rows), r.Stale)
		}
	}
	// both sides priced alike but not as the configuration is: stale
	b, k := row("a/1", 100, 0, 100, 0), row("a/1", 200, 0, 100, 0)
	b.Cond.ImportValue, k.Cond.ImportValue = 0.40, 0.40
	if r := bench.Compare([]bench.Row{b}, []bench.Row{k}, c); len(r.Rows) != 0 || len(r.Stale) != 1 {
		t.Errorf("config mismatch: rows %d stale %v", len(r.Rows), r.Stale)
	}
	// near miss: matching conditions are compared
	if r := bench.Compare([]bench.Row{row("a/1", 100, 0, 100, 0)}, []bench.Row{row("a/1", 900, 0, 100, 0)}, c); len(r.Stale) != 0 || len(r.Rows) == 0 {
		t.Errorf("matching conditions: rows %d stale %v", len(r.Rows), r.Stale)
	}
}

// A scenario listed twice on either side is refused in process, never doubled
// or resolved to the last row; a baseline day the candidate lacks is reported.
func TestDuplicatesAndMissingCandidateDaysAreStale(t *testing.T) {
	c := bench.DefaultConfig()
	one := []bench.Row{row("a/1", 100, 0, 100, 0), row("b/1", 100, 0, 100, 0)}
	dup := append(append([]bench.Row{}, one...), row("a/1", 500, 0, 100, 0))
	for name, rep := range map[string]bench.Report{
		"baseline": bench.Compare(dup, one, c), "candidate": bench.Compare(one, dup, c)} {
		if len(rep.Stale) != 1 || rep.Stale[0].ID != "a/1" || !strings.Contains(rep.Stale[0].Reason, "more than once") {
			t.Errorf("duplicate in %s: stale %v", name, rep.Stale)
		}
		for _, x := range rep.Rows {
			if x.ID == "a/1" {
				t.Errorf("duplicate in %s: a/1 was compared", name)
			}
		}
		if len(rep.Rows) == 0 {
			t.Errorf("duplicate in %s: b/1 should still be compared", name)
		}
	}
	r := bench.Compare(one, one[:1], c)
	if len(r.Stale) != 1 || r.Stale[0].ID != "b/1" || !strings.Contains(r.Text(), "stale baseline\tb/1\tthe candidate holds no such scenario") {
		t.Errorf("a baseline day missing from the candidate: %v", r.Stale)
	}
}

// The score file keeps the conditions and refuses a duplicate id, or a row
// without its conditions.
func TestScoreFileConditionsAndDuplicates(t *testing.T) {
	rows := []bench.Row{row("a/1", 1, 2, 3, 4)}
	b, _ := bench.Encode(rows)
	got, err := bench.Decode(b)
	if err != nil || got[0].Cond != rows[0].Cond {
		t.Fatalf("conditions did not round trip: %+v %v", got, err)
	}
	if _, err := bench.Encode(append(rows, row("a/1", 9, 9, 9, 9))); err != nil {
		t.Fatal(err)
	}
	d, _ := bench.Encode(append(rows, row("a/1", 9, 9, 9, 9)))
	if _, err := bench.Decode(d); err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Errorf("duplicate id read: %v", err)
	}
	nocond := strings.Replace(string(b), `"import_value": 0.3`, `"import_value": 0`, 1)
	if _, err := bench.Decode([]byte(nocond)); err == nil {
		t.Error("a row without its reference values was read")
	}
}

// netRows is a report of one day and a total whose net cost moves by diff.
func netReport(totalID string, diffs ...float64) bench.Report {
	var b, k []bench.Row
	for i, d := range diffs {
		id := string(rune('a'+i)) + "/1"
		b = append(b, row(id, 1000, 0, 5000, 0))
		k = append(k, row(id, 1000+d/0.30*1000, 0, 5000, 0))
	}
	return bench.CompareTotal(b, k, bench.DefaultConfig(), totalID)
}

// JRN-TUNE-CONTROL-001.C4: generated and recorded totals ranking the change
// the same way agree; opposite rankings differ and name both outcomes, and each
// recorded day that ranks otherwise than the generated total is listed.
func TestJudgeAgreesOnTheSameRankingAndNamesADifference(t *testing.T) {
	better := netReport("total", -1, -1)
	worse := netReport("recorded total", 1, 1)
	tie := netReport("recorded total", 0.01)

	a := bench.Judge(better, netReport("recorded total", -2))
	if !a.Judged || !a.Agree || a.Generated != "better" || len(a.Differing) != 0 {
		t.Errorf("same ranking: %+v", a)
	}
	if got := a.Text(); got != "real and generated days\tagree\tnet cost: better\n" {
		t.Errorf("agree text %q", got)
	}
	a = bench.Judge(better, worse)
	if a.Agree || a.Generated != "better" || a.Recorded != "worse" || len(a.Differing) != 2 {
		t.Errorf("opposite ranking: %+v", a)
	}
	if got := a.Text(); !strings.HasPrefix(got, "real and generated days\tranking differs\tgenerated: better\trecorded: worse\n") ||
		!strings.Contains(got, "recorded day differs\ta/1\tworse\t(generated total: better)\n") {
		t.Errorf("differs text %q", got)
	}
	// near miss: a tie within tolerance is not agreement with better
	if a := bench.Judge(better, tie); a.Agree || a.Recorded != "tie" {
		t.Errorf("tie against better: %+v", a)
	}
	// a total missing on either side is not judged
	if a := bench.Judge(bench.Report{}, worse); a.Judged || !strings.Contains(a.Text(), "not judged") {
		t.Errorf("no generated total: %+v", a)
	}
}

// The recorded total never mixes with the generated one: it carries its own
// identifier.
func TestCompareTotalKeepsItsOwnTotalIdentifier(t *testing.T) {
	r := netReport("recorded total", 1)
	if find(t, r, "recorded total", bench.NetCost).Outcome != "worse" {
		t.Error("the recorded total's outcome is missing")
	}
	for _, x := range r.Rows {
		if x.ID == "total" {
			t.Errorf("a row under the generated total's identifier: %+v", x)
		}
	}
}
