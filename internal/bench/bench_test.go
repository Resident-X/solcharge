package bench_test

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/bench"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

func row(id string, unint, intended, solar, missed float64) bench.Row {
	c := bench.DefaultConfig()
	r := bench.Row{ID: id, Digest: "d-" + id, Cond: bench.Conditions{FromS: 0, ToS: 86400, ImportValue: c.ImportValue, ExportValue: c.ExportValue}, Scores: map[string]float64{
		bench.Unintended: unint, bench.Intended: intended, bench.Solar: solar, bench.Missed: missed,
		bench.NetCost: unint/1000*c.ImportValue - solar/1000*c.ExportValue}}
	// every binding scored, the whole class under the first one
	for _, class := range bench.BindingClasses() {
		for i, n := range bench.BindingNames(class) {
			r.Scores[n] = 0
			if i == 0 {
				r.Scores[n] = r.Scores[class]
			}
		}
	}
	return r
}

// bound is a row whose class energy sits under the named bindings.
func bound(id string, unint map[core.Binding]float64, missed map[core.Binding]float64) bench.Row {
	r := row(id, 0, 0, 0, 0)
	for _, b := range core.Bindings() {
		r.Scores[bench.BindingName(bench.Unintended, b)] = unint[b]
		r.Scores[bench.BindingName(bench.Missed, b)] = missed[b]
	}
	for _, w := range unint {
		r.Scores[bench.Unintended] += w
	}
	for _, w := range missed {
		r.Scores[bench.Missed] += w
	}
	return r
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
	if len(r.Rows) != 3*(len(bench.Names())+len(bench.BindingClasses())*len(core.Bindings())) {
		t.Fatalf("%d rows, want %d (two scenarios and the total, each with every score and binding score)", len(r.Rows), 3*(len(bench.Names())+len(bench.BindingClasses())*len(core.Bindings())))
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
// inclusive, and a total with no solar is held to one day's.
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
	// the total with no solar is held to one day's tolerance (the floor), however
	// many days it holds: two days of 100 Wh make 200 (within), of 100.25 make 200.5
	two := func(d float64) bench.Report {
		return bench.Compare([]bench.Row{row("a/1", 0, 0, 0, 0), row("b/1", 0, 0, 0, 0)},
			[]bench.Row{row("a/1", d, 0, 0, 0), row("b/1", d, 0, 0, 0)}, c)
	}
	if v := find(t, two(100), "total", bench.Unintended).Verdict; v != bench.NoChange {
		t.Errorf("total 200 against one day's 200: %q", v)
	}
	if v := find(t, two(100.25), "total", bench.Unintended).Verdict; v != bench.Change {
		t.Errorf("total 200.5 against one day's 200: %q", v)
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

// DEC-BENCHMARK-SEEDED-SCENARIOS-AND-STORED-BASELINES:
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

// DEC-BENCHMARK-SEEDED-SCENARIOS-AND-STORED-BASELINES: a benchmark
// configuration that would judge nothing sensibly is refused.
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

// DEC-BENCHMARK-SEEDED-SCENARIOS-AND-STORED-BASELINES:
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

// DEC-BENCHMARK-SEEDED-SCENARIOS-AND-STORED-BASELINES:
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

// JRN-TUNE-CONTROL-001.C4:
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

// JRN-TUNE-CONTROL-001.C3, REQ-LOSS-BY-CONSTRAINT-001.C1: a generated day's
// row scores every binding of the documented set for both classes, and the
// per-binding scores of a class sum to the class score, per scenario and in
// total.
func TestPerBindingScoresCloseToTheClassScores(t *testing.T) {
	c := bench.DefaultConfig()
	var rows []bench.Row
	for _, id := range []string{"clear-summer/2", "overcast-winter/1"} {
		sc, err := scenario.Generate(id)
		if err != nil {
			t.Fatal(err)
		}
		res, err := scenariorun.RunWindow(sc, 6*time.Hour+30*time.Minute, 11*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, bench.FromLedger(sc.ID(), sc.Digest(), res.Ledger, c))
	}
	sum := func(r bench.Row, class string) float64 {
		var s float64
		for _, n := range bench.BindingNames(class) {
			v, ok := r.Scores[n]
			if !ok {
				t.Fatalf("%s: no score %s", r.ID, n)
			}
			s += v
		}
		return s
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-6+1e-9*math.Abs(b) }
	tot := map[string]float64{}
	for _, r := range rows {
		for _, class := range bench.BindingClasses() {
			if !near(sum(r, class), r.Scores[class]) {
				t.Errorf("%s %s: bindings sum %v, class %v", r.ID, class, sum(r, class), r.Scores[class])
			}
			tot[class] += r.Scores[class]
		}
	}
	if tot[bench.Unintended]+tot[bench.Missed] <= 0 {
		t.Fatal("the generated days hold no loss to break down: the check proves nothing")
	}
	rep := bench.Compare(rows, rows, c)
	for _, class := range bench.BindingClasses() {
		var s float64
		for _, n := range bench.BindingNames(class) {
			s += find(t, rep, "total", n).Baseline
		}
		if !near(s, find(t, rep, "total", class).Baseline) || !near(s, tot[class]) {
			t.Errorf("total %s: bindings sum %v, class %v", class, s, tot[class])
		}
	}
	// near miss: a row whose bindings do not add up to its class is not closed
	bad := rows[0]
	bad.Scores = map[string]float64{}
	for k, v := range rows[0].Scores {
		bad.Scores[k] = v
	}
	bad.Scores[bench.Unintended] += 5
	if near(sum(bad, bench.Unintended), bad.Scores[bench.Unintended]) {
		t.Error("the closure check cannot tell an open row from a closed one")
	}
}

// JRN-TUNE-CONTROL-001.C3: energy moved between two bindings without changing
// the class total is reported against those bindings, beside the class, and
// not as a class change.
func TestEnergyMovedBetweenBindingsIsReportedAgainstThem(t *testing.T) {
	a, b := core.BindingImportCap, core.BindingHysteresis
	base := bound("a/1", map[core.Binding]float64{a: 1000, b: 100}, nil)
	cand := bound("a/1", map[core.Binding]float64{a: 100, b: 1000}, nil)
	r := bench.Compare([]bench.Row{base}, []bench.Row{cand}, bench.DefaultConfig())
	if v := find(t, r, "a/1", bench.Unintended).Verdict; v != bench.NoChange {
		t.Errorf("the class total did not move, verdict %q", v)
	}
	for _, x := range []core.Binding{a, b} {
		if v := find(t, r, "a/1", bench.BindingName(bench.Unintended, x)).Verdict; v != bench.Change {
			t.Errorf("binding %s moved 900 Wh, verdict %q", x, v)
		}
	}
	// each binding row follows its class and carries only change or no change
	var order []string
	for _, x := range r.Rows {
		if x.ID != "a/1" {
			continue
		}
		order = append(order, x.Score)
		if x.Verdict == bench.RankingFlips && x.Score != bench.NetCost {
			t.Errorf("%s carries the ranking verdict", x.Score)
		}
	}
	i := -1
	for j, n := range order {
		if n == bench.Unintended {
			i = j
		}
	}
	if i < 0 || order[i+1] != bench.BindingNames(bench.Unintended)[0] || order[i+len(core.Bindings())] != bench.BindingNames(bench.Unintended)[len(core.Bindings())-1] {
		t.Errorf("binding rows do not follow their class: %v", order)
	}
	if v := find(t, r, "a/1", bench.BindingName(bench.Unintended, core.BindingStale)).Verdict; v != bench.NoChange {
		t.Errorf("an untouched binding: %q", v)
	}
}

// JRN-TUNE-CONTROL-001.C3: a row without the current per-binding scores, on
// either side, is stale with one reason, never compared and never refused as
// malformed when read.
func TestRowWithoutBindingScoresIsStale(t *testing.T) {
	c := bench.DefaultConfig()
	old := row("a/1", 100, 0, 100, 0)
	for k := range old.Scores {
		if _, ok := bench.ParentClass(k); ok {
			delete(old.Scores, k)
		}
	}
	enc, err := bench.Encode([]bench.Row{old})
	if err != nil {
		t.Fatal(err)
	}
	got, err := bench.Decode(enc)
	if err != nil {
		t.Fatalf("a row from before the per-binding scores was refused as malformed: %v", err)
	}
	cur := []bench.Row{row("a/1", 100, 0, 100, 0)}
	for name, rep := range map[string]bench.Report{"baseline": bench.Compare(got, cur, c), "candidate": bench.Compare(cur, got, c)} {
		if len(rep.Rows) != 0 || len(rep.Stale) != 1 || !strings.Contains(rep.Stale[0].Reason, "per-binding scores") {
			t.Errorf("%s lacking them: rows %d stale %v", name, len(rep.Rows), rep.Stale)
		}
	}
	// a binding since removed leaves a score no current binding has: stale too
	extra := row("a/1", 100, 0, 100, 0)
	extra.Scores[bench.Unintended+"/retired-binding"] = 0
	enc, _ = bench.Encode([]bench.Row{extra})
	got, err = bench.Decode(enc)
	if err != nil {
		t.Fatal(err)
	}
	if rep := bench.Compare(got, cur, c); len(rep.Rows) != 0 || len(rep.Stale) != 1 {
		t.Errorf("a retired binding: rows %d stale %v", len(rep.Rows), rep.Stale)
	}
	// near miss: a score that is neither a class nor a per-binding one is malformed
	bad := row("a/1", 1, 0, 1, 0)
	bad.Scores["nonsense"] = 1
	enc, _ = bench.Encode([]bench.Row{bad})
	if _, err := bench.Decode(enc); err == nil {
		t.Error("an unknown score was read")
	}
	// near miss: a complete row is compared
	if rep := bench.Compare(cur, cur, c); len(rep.Stale) != 0 || len(rep.Rows) == 0 {
		t.Errorf("complete rows: %v", rep.Stale)
	}
}

// JRN-TUNE-CONTROL-001.C3: a per-binding difference is judged at its class's
// tolerance, inclusive, scaled by the changed days' solar in total; a tolerance
// named for a per-binding score in the configuration is refused.
func TestBindingDifferenceIsJudgedAtItsClassTolerance(t *testing.T) {
	c := bench.DefaultConfig() // 200 Wh for both classes
	x := core.BindingImportCap
	for _, class := range bench.BindingClasses() {
		for _, tc := range []struct {
			d       float64
			verdict string
		}{{199.5, bench.NoChange}, {200, bench.NoChange}, {200.5, bench.Change}, {-200, bench.NoChange}, {-200.5, bench.Change}} {
			mk := func(w float64) bench.Row {
				if class == bench.Unintended {
					return bound("a/1", map[core.Binding]float64{x: w}, nil)
				}
				return bound("a/1", nil, map[core.Binding]float64{x: w})
			}
			r := bench.Compare([]bench.Row{mk(1000)}, []bench.Row{mk(1000 + tc.d)}, c)
			if got := find(t, r, "a/1", bench.BindingName(class, x)).Verdict; got != tc.verdict {
				t.Errorf("%s difference %v: %q, want %q", class, tc.d, got, tc.verdict)
			}
		}
	}
	// the total's tolerance is the class's, scaled by the solar of the changed days
	// (here none, so one day's)
	two := func(d float64) bench.Report {
		mk := func(id string, w float64) bench.Row { return bound(id, map[core.Binding]float64{x: w}, nil) }
		return bench.Compare([]bench.Row{mk("a/1", 0), mk("b/1", 0)}, []bench.Row{mk("a/1", d), mk("b/1", d)}, c)
	}
	n := bench.BindingName(bench.Unintended, x)
	if v := find(t, two(100), "total", n).Verdict; v != bench.NoChange {
		t.Errorf("total 200 against one day's 200: %q", v)
	}
	if v := find(t, two(100.25), "total", n).Verdict; v != bench.Change {
		t.Errorf("total 200.5 against one day's 200: %q", v)
	}
	// the class tolerance is the one that moves it
	c.Tolerance[bench.Unintended] = 100
	if v := find(t, two(150), "a/1", n).Verdict; v != bench.Change {
		t.Errorf("150 against a configured class tolerance of 100: %q", v)
	}
	// no per-binding tolerance enters the configuration
	c = bench.DefaultConfig()
	c.Tolerance[n] = 5
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "names no score") {
		t.Errorf("a per-binding tolerance was accepted: %v", err)
	}
}

// solarRow is a recorded-style day: unintended import and the baseline's solar used.
func solarRow(id string, unint, solar float64) bench.Row { return row(id, unint, 0, solar, 0) }

// REQ-BENCH-COMPARE-001.C2, JRN-TUNE-CONTROL-001.C4: the total's allowance is
// the tolerance scaled by the baseline's solar used on the days the candidate
// changes, relative to the configured reference, for plain scores and for net
// cost at every ratio of the sweep (DEC-BENCH-TOTAL-NOISE-FOLLOWS-SHARED-SOLAR).
// Days it cannot change add nothing, so one changed day among sixty reads as it
// does alone; 2 changed days of 20 kWh give a 2x allowance (400 Wh), which a
// difference of 400 meets and 400.5 exceeds; below the reference it is floored
// at one day; a smaller configured reference turns the same difference into a change.
func TestTotalAllowanceFollowsSolarOfChangedDays(t *testing.T) {
	c := bench.DefaultConfig() // tolerance 200 Wh, reference 20000 Wh
	set := func(days int, each, solar float64, c bench.Config) bench.Report {
		var b, k []bench.Row
		for i := 0; i < days; i++ {
			id := fmt.Sprintf("recorded/%d", i)
			b = append(b, solarRow(id, 0, solar))
			if i < 2 {
				k = append(k, solarRow(id, each, solar))
			} else {
				k = append(k, solarRow(id, 0, solar))
			}
		}
		return bench.CompareTotal(b, k, c, "recorded total")
	}
	verdict := func(r bench.Report) string { return find(t, r, "recorded total", bench.Unintended).Verdict }
	for _, days := range []int{2, 60} {
		if v := verdict(set(days, 200, 20000, c)); v != bench.NoChange { // total 400 within 2 x 200
			t.Errorf("%d days, total at the allowance: %q", days, v)
		}
		if v := verdict(set(days, 200.25, 20000, c)); v != bench.Change { // 400.5 beyond it
			t.Errorf("%d days, total just over the allowance: %q", days, v)
		}
		// more solar than the reference widens it, less is floored at one day
		if v := verdict(set(days, 300, 40000, c)); v != bench.NoChange { // 600 within 4 x 200
			t.Errorf("%d days of 40 kWh: %q", days, v)
		}
		if v := verdict(set(days, 100.25, 5000, c)); v != bench.Change { // 200.5 beyond the floor of 200
			t.Errorf("%d days of 5 kWh: %q", days, v)
		}
	}
	// net cost reads the same way, by its ranking outcome at the reference ratio:
	// 2 changed days of 20 kWh allow 0.05 x 2; 50 Wh a day of import is 0.03 in all
	// (a tie), 400 Wh a day is 0.24 (worse), however many days the set holds
	nc := func(r bench.Report) bench.ReportRow { return find(t, r, "recorded total", bench.NetCost) }
	for _, days := range []int{2, 60} {
		if o := nc(set(days, 50, 20000, c)).Outcome; o != "tie" {
			t.Errorf("%d days, net cost within the allowance: %q", days, o)
		}
		if o := nc(set(days, 400, 20000, c)).Outcome; o != "worse" {
			t.Errorf("%d days, net cost beyond the allowance: %q", days, o)
		}
	}
	// a candidate that changes no day reads no change, whatever the set
	if v := verdict(set(8, 0, 20000, c)); v != bench.NoChange {
		t.Errorf("no changed day: %q", v)
	}
	// the reference is configuration: a larger one turns the same difference into a change
	large := bench.DefaultConfig()
	large.ReferenceSolarWh = 40000
	if v := verdict(set(2, 300, 40000, c)); v != bench.NoChange { // 600 within 4 x 200
		t.Errorf("600 against 800: %q", v)
	}
	if v := verdict(set(2, 300, 40000, large)); v != bench.Change { // 600 beyond 2 x 200
		t.Errorf("600 against 400 at a larger reference: %q", v)
	}
}

// REQ-BENCH-COMPARE-001.C2: a reference solar that is not above zero is refused.
func TestReferenceSolarMustBeAboveZero(t *testing.T) {
	for _, v := range []float64{0, -1} {
		c := bench.DefaultConfig()
		c.ReferenceSolarWh = v
		if err := c.Validate(); err == nil {
			t.Errorf("reference solar %v was accepted", v)
		}
	}
	if err := bench.DefaultConfig().Validate(); err != nil {
		t.Errorf("default refused: %v", err)
	}
}

// OBL-OBJECTIVE-001.C1: two behaviours (one synthetic day run under two tunings)
// are priced at the import and export values the site's configuration states,
// the bench's own values equal to them, and the one with the lower net cost
// ranks higher. With the configured values changed so that the net costs
// cross, the ranking reverses, better to worse, and exactly at the crossing the
// two tie; just either side of it each ranks as its net cost says.
func TestRankingOfTwoBehavioursFollowsTheConfiguredValuesAndReverses(t *testing.T) {
	sc, err := scenario.Generate("broken-summer/2")
	if err != nil {
		t.Fatal(err)
	}
	run := func(tuning map[string]string) core.Ledger {
		res, err := scenariorun.RunWindowTuned(sc, 6*time.Hour+30*time.Minute, 11*time.Hour, tuning)
		if err != nil {
			t.Fatal(err)
		}
		return res.Ledger
	}
	a, b := run(nil), run(map[string]string{"export_margin_w": "2000"})
	ta, tb := a.Site.Total, b.Site.Total
	// The second behaviour imports less and uses less solar.
	dU, dS := ta.UnintendedWh-tb.UnintendedWh, ta.SolarWh-tb.SolarWh
	if dU <= 0 || dS <= 0 {
		t.Fatalf("the two behaviours differ by %v Wh of unintended import and %v Wh of solar; want both lower in the second", dU, dS)
	}
	// The site's configured values, as the ledger priced the day.
	siteImport := a.Site.TotalCost.UnintendedImport / (ta.UnintendedWh / 1000)
	siteExport := a.Site.TotalCost.Solar / (ta.SolarWh / 1000)
	if c := bench.DefaultConfig(); math.Abs(c.ImportValue-siteImport) > 1e-9 || math.Abs(c.ExportValue-siteExport) > 1e-9 {
		t.Fatalf("the bench prices at %v and %v, the site's configuration states %v and %v", c.ImportValue, c.ExportValue, siteImport, siteExport)
	}
	rank := func(importValue, exportValue float64) string {
		c := bench.DefaultConfig()
		c.ImportValue, c.ExportValue = importValue, exportValue
		c.Tolerance[bench.NetCost] = 1e-9
		rep := bench.Compare([]bench.Row{bench.FromLedger(sc.ID(), sc.Digest(), a, c)}, []bench.Row{bench.FromLedger(sc.ID(), sc.Digest(), b, c)}, c)
		for _, r := range rep.Rows {
			if r.ID == sc.ID() && r.Score == bench.NetCost {
				return r.Outcome
			}
		}
		t.Fatalf("no net cost row: %+v stale %v", rep.Rows, rep.Stale)
		return ""
	}
	// At the site's values the first behaviour has the lower net cost, so the
	// second ranks worse.
	if got := rank(siteImport, siteExport); got != "worse" {
		t.Errorf("at the site's values the second behaviour ranks %q, want worse", got)
	}
	// The values at which the two net costs are equal, import dearer by the
	// ratio of the solar given up to the import avoided.
	cross := siteExport * dS / dU
	if got := rank(cross, siteExport); got != "tie" {
		t.Errorf("at the crossing the behaviours rank %q, want tie", got)
	}
	if got := rank(cross*0.99, siteExport); got != "worse" {
		t.Errorf("just below the crossing the second behaviour ranks %q, want worse", got)
	}
	if got := rank(cross*1.01, siteExport); got != "better" {
		t.Errorf("just above the crossing the second behaviour ranks %q, want better", got)
	}
	if got := rank(cross*3, siteExport); got != "better" {
		t.Errorf("with the import value changed to cross the net costs the second behaviour ranks %q, want better", got)
	}
	// The export value alone crosses them too: below the value at which the
	// solar given up is worth the import avoided the second ranks better,
	// above it worse.
	exportCross := siteImport * dU / dS
	for _, x := range []struct {
		name   string
		export float64
		want   string
	}{
		{"well below the crossing", exportCross / 2, "better"},
		{"just below it", exportCross * 0.99, "better"},
		{"at it", exportCross, "tie"},
		{"just above it", exportCross * 1.01, "worse"},
		{"well above it", exportCross * 2, "worse"},
	} {
		if got := rank(siteImport, x.export); got != x.want {
			t.Errorf("with only the export value changed, %s, the second behaviour ranks %q, want %q", x.name, got, x.want)
		}
	}
}
