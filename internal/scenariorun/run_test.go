package scenariorun_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/realdays"
	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

// The fast tests play the morning window of the day, which holds every
// generated fault; the full set plays the whole day.
const (
	windowFrom = 6*time.Hour + 30*time.Minute
	windowTo   = 11 * time.Hour
)

func play(t *testing.T, id string) scenariorun.Result { return playFor(t, id, windowFrom, windowTo) }

func playDay(t *testing.T, id string) scenariorun.Result { return playFor(t, id, 0, scenariorun.Day) }

func playFor(t *testing.T, id string, from, to time.Duration) scenariorun.Result {
	t.Helper()
	sc, err := scenario.Generate(id)
	if err != nil {
		t.Fatal(err)
	}
	r, err := scenariorun.RunWindow(sc, from, to)
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	if got := r.End.Sub(r.Start); got != to-from {
		t.Errorf("%s: the run lasted %s, want %s", id, got, to-from)
	}
	if r.Ledger.At.Before(r.End.Add(-time.Minute)) {
		t.Errorf("%s: the ledger stopped at %s, before the day's end %s", id, r.Ledger.At, r.End)
	}
	if r.Decisions < int((to-from)/scenariorun.MeterEvery)/2 {
		t.Errorf("%s: only %d decisions in the run", id, r.Decisions)
	}
	return r
}

// delivered is how many readings of the fault kind the day's meter delivered.
func delivered(r scenariorun.Result, k scenario.FaultKind) int { return r.Delivered[k] }

// onlyItsFaults checks the site delivered the scenario's measurement faults
// and no others.
func onlyItsFaults(t *testing.T, id string, r scenariorun.Result) {
	t.Helper()
	sc, err := scenario.Generate(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []scenario.FaultKind{scenario.Stale, scenario.Missing, scenario.Repeated, scenario.Implausible, scenario.Late} {
		want := len(sc.Faults) > 0 && sc.Faults[0].Kind == k
		if got := delivered(r, k) > 0; got != want {
			t.Errorf("%s: %d %s readings delivered, scenario has %s faults: %v", id, delivered(r, k), k, k, want)
		}
	}
}

// Each fast test below runs one scenario, the morning window of a virtual day that holds
// every fault, well inside the per-test budget; the fault kinds are spread across them so the subset
// exercises each kind once, and the full set is the slow test further down.

// REQ-SCENARIO-GENERATOR-001.C2, DEC-ONE-SIMULATED-SITE: a scenario runs to the end of its day on the
// one simulated site with the real core and its ledger on the virtual clock,
// and the site delivers the scenario's measurement faults and no others.
func TestFastSubsetClearDayRunsWithNoFaults(t *testing.T) {
	onlyItsFaults(t, "clear-summer/1", play(t, "clear-summer/1"))
}

// REQ-SCENARIO-GENERATOR-001.C2: a generated stale-meter scenario delivers its
// own fault and no other.
func TestFastSubsetStaleMeterIsDelivered(t *testing.T) {
	onlyItsFaults(t, "meter-stale/1", play(t, "meter-stale/1"))
}

// REQ-SCENARIO-GENERATOR-001.C2: a generated missing-meter scenario delivers
// its own fault and no other.
func TestFastSubsetMissingMeterIsDelivered(t *testing.T) {
	onlyItsFaults(t, "meter-missing/1", play(t, "meter-missing/1"))
}

// REQ-SCENARIO-GENERATOR-001.C2: a generated repeated-meter scenario delivers
// its own fault and no other.
func TestFastSubsetRepeatedMeterIsDelivered(t *testing.T) {
	onlyItsFaults(t, "meter-repeated/1", play(t, "meter-repeated/1"))
}

// REQ-SCENARIO-GENERATOR-001.C2: a generated implausible-meter scenario
// delivers its own fault and no other.
func TestFastSubsetImplausibleMeterIsDelivered(t *testing.T) {
	onlyItsFaults(t, "meter-implausible/1", play(t, "meter-implausible/1"))
}

// REQ-SCENARIO-GENERATOR-001.C2: a generated late-meter scenario delivers its
// own fault and no other.
func TestFastSubsetLateMeterIsDelivered(t *testing.T) {
	onlyItsFaults(t, "meter-late/1", play(t, "meter-late/1"))
}

// DEC-ONE-SIMULATED-SITE: on a clear summer day the real core serves the load
// from the surplus: the ledger shows its energy.
func TestRealCoreServesTheLoad(t *testing.T) {
	a := play(t, "clear-summer/2")
	if got := a.Ledger.Loads["car"].Total.Sum(); !(got > 500) {
		t.Errorf("the load's day total shows %v Wh", got)
	}
}

// REQ-SCENARIO-GENERATOR-001.C1, DEC-ONE-SIMULATED-SITE: a replay of the same
// identifier gives the same ledger. It runs the day twice, so it is slow.
func TestReplayGivesTheSameLedger(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: two whole days; runs in the daily full run and on demand")
	}
	t.Parallel()
	a, b := playDay(t, "clear-summer/2"), playDay(t, "clear-summer/2")
	if a.Ledger.Site.Total != b.Ledger.Site.Total || a.Ledger.Loads["car"].Total != b.Ledger.Loads["car"].Total || a.Decisions != b.Decisions {
		t.Errorf("one identifier gave two different days: %+v / %+v", a.Ledger.Site.Total, b.Ledger.Site.Total)
	}
}

// DEC-LAYERED-PURE-DECISION-CORE: the run reads no wall clock: nothing in the
// runner or the generator calls the real clock through the time package.
func TestRunnerReadsNoWallClock(t *testing.T) {
	banned := map[string]bool{"Now": true, "Since": true, "Until": true, "Sleep": true, "After": true, "Tick": true,
		"NewTimer": true, "NewTicker": true, "AfterFunc": true}
	for _, dir := range []string{".", "../scenario"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, p := range files {
			if strings.HasSuffix(p, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if x, ok := sel.X.(*ast.Ident); ok && x.Name == "time" && banned[sel.Sel.Name] {
						t.Errorf("%s reads the real clock: time.%s", p, sel.Sel.Name)
					}
				}
				return true
			})
		}
	}
}

// REQ-SCENARIO-GENERATOR-001.C2, DEC-ONE-SIMULATED-SITE: every generated scenario of every class, over
// several seeds, runs to the end of its day. It is the full set, so it runs in
// the daily full run and on demand, not in the fast suite.
func TestEveryClassRunsToEndOfDay(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: every class at several seeds, a whole day each in virtual time; runs in the daily full run and on demand")
	}
	t.Parallel()
	// Each day has its own virtual clock and site, so the days run beside
	// each other.
	for _, c := range scenario.Classes() {
		for seed := 1; seed <= 3; seed++ {
			id := c.Name + "/" + strconv.Itoa(seed)
			t.Run(id, func(t *testing.T) {
				t.Parallel()
				onlyItsFaults(t, id, playDay(t, id))
			})
		}
	}
}

// REQ-BENCH-COMPARE-001.C1: a day runs under tuning values given as data,
// read by the tuning record; a key the record lacks is refused, and a value
// that changes the control changes the ledger.
func TestRunUnderTuningValues(t *testing.T) {
	sc, err := scenario.Generate("clear-summer/2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scenariorun.RunWindowTuned(sc, windowFrom, windowFrom+time.Hour, map[string]string{"no_such_key": "1"}); err == nil {
		t.Error("an unknown tuning key was accepted")
	}
	// a control character would splice extra keys into the installation text
	for _, m := range []map[string]string{{"export_margin_w": "1\nlog_level: x"}, {"a\nb": "1"}, {"export_margin_w": "1\r"}} {
		if _, err := scenariorun.RunWindowTuned(sc, windowFrom, windowFrom+time.Hour, m); err == nil || !strings.Contains(err.Error(), "control characters") {
			t.Errorf("%q: want a control-character error, got %v", m, err)
		}
	}
	base := play(t, "clear-summer/2")
	tuned, err := scenariorun.RunWindowTuned(sc, windowFrom, windowTo, map[string]string{"export_margin_w": "2000", "hysteresis_a": "3"})
	if err != nil {
		t.Fatal(err)
	}
	if tuned.Ledger.Site.Total == base.Ledger.Site.Total {
		t.Error("tuning the control left the ledger unchanged")
	}
}

func recordedGrid(from time.Time, n int, w func(i int) float64) []realdays.Measurement {
	var ms []realdays.Measurement
	for i := 0; i <= n; i++ {
		at := from.Add(time.Duration(i) * scenariorun.MeterEvery)
		ms = append(ms, realdays.Measurement{Received: at, Source: at, Role: realdays.RoleSite, Name: realdays.NameGrid,
			Origin: realdays.OriginReal, Value: w(i)})
	}
	return ms
}

// JRN-TUNE-CONTROL-001.C4: a recorded day plays from its first measurement to
// its last on the one simulated site with the real core: it decides, the car
// uses the exported solar, and the tuning changes the ledger.
func TestRunRecordedPlaysTheDayAndHonoursTuning(t *testing.T) {
	ms := recordedGrid(time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC), 2*360, func(int) float64 { return -5000 })
	r, err := scenariorun.RunRecordedTuned(ms, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.End.Sub(r.Start); got != 2*time.Hour {
		t.Errorf("the run lasted %s, want the recording's two hours", got)
	}
	if r.Decisions < 360 {
		t.Errorf("only %d decisions for %d measurements", r.Decisions, len(ms))
	}
	if r.Ledger.Site.Total.SolarWh <= 0 {
		t.Errorf("the car used no solar from five kilowatts of export: %+v", r.Ledger.Site.Total)
	}
	tuned, err := scenariorun.RunRecordedTuned(ms, map[string]string{"export_margin_w": "4000"})
	if err != nil {
		t.Fatal(err)
	}
	if tuned.Ledger.Site.Total == r.Ledger.Site.Total {
		t.Error("tuning the control left the recorded day's ledger unchanged")
	}
	if _, err := scenariorun.RunRecordedTuned(ms, map[string]string{"no_such_key": "1"}); err == nil {
		t.Error("an unknown tuning key was accepted")
	}
}

// JRN-TUNE-CONTROL-001.C4:
// A recording with no measurement, or none spanning time, cannot be played.
func TestRunRecordedRefusesAnEmptyDay(t *testing.T) {
	if _, err := scenariorun.RunRecordedTuned(nil, nil); err == nil {
		t.Error("an empty day was played")
	}
	if _, err := scenariorun.RunRecordedTuned(recordedGrid(time.Unix(1798761600, 0), 0, func(int) float64 { return 0 }), nil); err == nil {
		t.Error("a day spanning no time was played")
	}
}
