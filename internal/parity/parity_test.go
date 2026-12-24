package parity

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// fakeTest stands in for an oracle test so the harness's verdicts can be
// observed.
type fakeTest struct {
	testing.TB
	name     string
	cleanups []func()
	errs     []string
	logs     []string
}

func (f *fakeTest) Name() string      { return f.name }
func (f *fakeTest) Helper()           {}
func (f *fakeTest) Cleanup(fn func()) { f.cleanups = append(f.cleanups, fn) }
func (f *fakeTest) Error(args ...any) { f.errs = append(f.errs, fmt.Sprint(args...)) }
func (f *fakeTest) Errorf(format string, args ...any) {
	f.errs = append(f.errs, fmt.Sprintf(format, args...))
}
func (f *fakeTest) Fatalf(format string, args ...any) { f.Errorf(format, args...) }
func (f *fakeTest) Log(args ...any)                   { f.logs = append(f.logs, fmt.Sprint(args...)) }

// end runs the test's cleanups, as the testing package does when it ends.
func (f *fakeTest) end() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
}

var t0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// tick is a fresh tick with 3 kW export and the charger drawing draw watts.
func tick(i int, oracle OracleCommand, drawW float64) Tick {
	now := t0.Add(time.Duration(i) * 5 * time.Second)
	return Tick{
		Now: now, GridW: -3000, GridAt: now, PVW: 4000, PVAt: now, VoltageV: 230,
		Connected: true, Plugged: true, ChargerW: drawW, MeterAt: now,
		StaleAfter: 60 * time.Second, MeterInterval: 10 * time.Second, FloorA: 6, MaxA: 32, StepA: 1,
		StartDelay:     time.Hour,                    // never long enough: the core holds off
		AdjustInterval: 15 * time.Second, RampUpA: 2, // the predecessor's default creep
		Oracle: oracle, Fixed: testFixed,
	}
}

// testFixed are the fixed values the shim's own tests hand it in place of the
// predecessor's, which only the oracle's hook passes in.
var testFixed = Fixed{
	CarLimitedMarginA: 1.5, CarLimitedAfter: 45 * time.Second, CarHeadroomA: 2,
	ResumeWatchdog: 5 * time.Minute, Wakes: 1, UnplugConfirm: 30 * time.Second,
	CeilingHold: 30 * time.Second,
	CycleCuts:   3, CycleWindow: 10 * time.Minute, CycleTolerance: 0.35, CycleSwingShare: 0.5, SwingSpan: 4 * time.Minute,
	MeterFreshIntervals: 3,
	MaxGridW:            30000, MinDrawW: -50, MaxDrawW: 40 * 270,
	MinV: 180, MaxV: 270, DefaultV: 230,
	FloorStep: func(x, step float64) float64 { return math.Floor(x/step+1e-9) * step },
}

var (
	charge10 = OracleCommand{Kind: "charge", Amps: 10}
	pause    = OracleCommand{Kind: "pause"}
)

func listed() (map[string]bool, error) { return map[string]bool{"grid-budget-dropped": true}, nil }

// run feeds the ticks to a harness whose registry holds only TestSeeded with
// the given entry, and ends the test.
func run(entry Entry, ticks ...Tick) *fakeTest {
	h := &Harness{Registry: map[string]Entry{"TestSeeded": entry}, Listed: listed}
	ft := &fakeTest{name: "TestSeeded"}
	for _, k := range ticks {
		h.Observe(ft, "site", k)
	}
	ft.end()
	return ft
}

// DEC-PREDECESSOR-DIVERGENCES: a seeded difference in a compared test fails it,
// and the report names the oracle test, the tick, the predecessor's command
// in its own terms beside the core's, the inputs, and that no listed
// divergence covers it.
func TestHarnessReportsSeededDifference(t *testing.T) {
	ft := run(Entry{Status: Compared}, tick(0, pause, 0), tick(1, pause, 0), tick(2, charge10, 0), tick(3, charge10, 0))
	if len(ft.errs) != 1 {
		t.Fatalf("want one failure, got %v", ft.errs)
	}
	rep := ft.errs[0]
	for _, want := range []string{
		"oracle test TestSeeded",
		"2 of 4 ticks differ, in 1 run(s)",
		"run 1: ticks 3 to 4 (2 ticks): predecessor charge 10 A, new core off (binding constraint no-sustained-surplus; predecessor's hold reason none)",
		"tick 3, at 2026-12-07 12:00:10 UTC (10s after the stream's first tick)",
		"tick 4, at 2026-12-07 12:00:15 UTC (15s after the stream's first tick)",
		"predecessor command: charge 10 A (hold reason none)",
		"new core command:    off in the predecessor's terms (0 W; binding constraint no-sustained-surplus)",
		"grid -3000 W received 0s ago",
		"PV 4000 W received 0s ago",
		"load draw 0 W received 0s ago",
		"floor 6 A (1380 W)",
		"rests on no listed divergence",
	} {
		if !strings.Contains(rep, want) {
			t.Errorf("report lacks %q:\n%s", want, rep)
		}
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: every differing tick falls in a reported run.
// Differences far apart, or differing in another way, are separate runs, each
// named with its first and last tick in full; an agreeing tick ends a run.
func TestHarnessReportsEveryDifferingRun(t *testing.T) {
	charge8 := OracleCommand{Kind: "charge", Amps: 8}
	var ticks []Tick
	for i := 0; i < 40; i++ {
		cmd := pause
		switch {
		case i == 2, i == 3, i == 5: // two runs of the same difference, split by an agreeing tick
			cmd = charge10
		case i >= 30 && i <= 32: // far apart, and a different difference
			cmd = charge8
		case i == 33:
			cmd = charge10
		}
		ticks = append(ticks, tick(i, cmd, 0))
	}
	ft := run(Entry{Status: Compared}, ticks...)
	if len(ft.errs) != 1 {
		t.Fatalf("want one failure, got %v", ft.errs)
	}
	rep := ft.errs[0]
	for _, want := range []string{
		"7 of 40 ticks differ, in 4 run(s)",
		"run 1: ticks 3 to 4 (2 ticks): predecessor charge 10 A",
		"run 2: tick 6 (1 tick): predecessor charge 10 A",
		"run 3: ticks 31 to 33 (3 ticks): predecessor charge 8 A, new core off",
		"run 4: tick 34 (1 tick): predecessor charge 10 A",
		"tick 31, at 2026-12-07 12:02:30 UTC (2m30s after the stream's first tick)",
		"tick 33, at 2026-12-07 12:02:40 UTC (2m40s after the stream's first tick)",
		"tick 34, at 2026-12-07 12:02:45 UTC",
	} {
		if !strings.Contains(rep, want) {
			t.Errorf("report lacks %q:\n%s", want, rep)
		}
	}
	if strings.Contains(rep, "tick 32, at") {
		t.Errorf("a run's middle tick is reported in full:\n%s", rep)
	}
}

// DEC-PREDECESSOR-DIVERGENCES: a difference in a test excluded on a listed
// divergence is reported, naming the key, without failing.
func TestHarnessPassesListedDivergence(t *testing.T) {
	ft := run(Entry{Status: Excluded, Keys: []string{"grid-budget-dropped"}}, tick(0, charge10, 0))
	if len(ft.errs) != 0 {
		t.Fatalf("excluded test failed: %v", ft.errs)
	}
	if len(ft.logs) != 1 || !strings.Contains(ft.logs[0], `rests on the listed divergence "grid-budget-dropped"`) {
		t.Errorf("report: %v", ft.logs)
	}
}

// DEC-PREDECESSOR-DIVERGENCES: an exclusion citing a key the divergence decision
// does not list is refused, whether or not the test differs, and a refused
// test still reports its differences.
func TestHarnessRefusesUnlistedKey(t *testing.T) {
	const refused = `"made-up-divergence", which DEC-PREDECESSOR-DIVERGENCES does not list`
	ft := run(Entry{Status: Excluded, Keys: []string{"made-up-divergence"}}, tick(0, pause, 0))
	if len(ft.errs) != 1 || !strings.Contains(ft.errs[0], refused) {
		t.Errorf("unlisted key, no difference: %v", ft.errs)
	}
	ft = run(Entry{Status: Excluded, Keys: []string{"made-up-divergence"}}, tick(0, pause, 0), tick(1, charge10, 0))
	if len(ft.errs) != 2 || !strings.Contains(ft.errs[1], refused) {
		t.Fatalf("unlisted key with a difference: %v", ft.errs)
	}
	for _, want := range []string{"run 1: tick 2 (1 tick): predecessor charge 10 A", "tick 2, at", "inputs: grid -3000 W",
		`divergence: cites "made-up-divergence", which DEC-PREDECESSOR-DIVERGENCES does not list`} {
		if !strings.Contains(ft.errs[0], want) {
			t.Errorf("refused test's report lacks %q:\n%s", want, ft.errs[0])
		}
	}
	h := &Harness{Registry: map[string]Entry{"TestSeeded": {Status: Excluded, Keys: []string{"x"}}},
		Listed: func() (map[string]bool, error) { return nil, fmt.Errorf("no file") }}
	ft = &fakeTest{name: "TestSeeded"}
	h.Observe(ft, 1, tick(0, charge10, 0))
	ft.end()
	if len(ft.errs) != 2 || !strings.Contains(ft.errs[0], "run 1: tick 1") || !strings.Contains(ft.errs[1], "cannot read the listed divergences") {
		t.Errorf("an unreadable divergence list: %v", ft.errs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: a pending test's differences are reported without
// failing, and its commands are recorded at every tick.
func TestHarnessPendingReportsWithoutFailing(t *testing.T) {
	ft := run(Entry{Status: Pending, Owner: "SOL-CORE-RAISE-AND-START"}, tick(0, pause, 0), tick(1, charge10, 0))
	if len(ft.errs) != 0 {
		t.Fatalf("pending test failed: %v", ft.errs)
	}
	if len(ft.logs) != 1 || !strings.Contains(ft.logs[0], "pending: SOL-CORE-RAISE-AND-START will compare it") ||
		!strings.Contains(ft.logs[0], "1 of 2 ticks differ, in 1 run(s)") {
		t.Errorf("report: %v", ft.logs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: agreeing commands give no report; a test with no
// registry entry, or registered as not a command test, fails when it calls
// the decision step.
func TestHarnessVerdicts(t *testing.T) {
	ft := run(Entry{Status: Compared}, tick(0, pause, 0), tick(1, OracleCommand{Kind: "stop"}, 0), tick(2, OracleCommand{Kind: "none"}, 0))
	if len(ft.errs)+len(ft.logs) != 0 {
		t.Errorf("agreeing commands reported: %v %v", ft.errs, ft.logs)
	}
	h := &Harness{Registry: map[string]Entry{}, Listed: listed}
	ft = &fakeTest{name: "TestUnregistered/sub"}
	h.Observe(ft, 1, tick(0, pause, 0))
	ft.end()
	if len(ft.errs) != 1 || !strings.Contains(ft.errs[0], "TestUnregistered calls the decision step but has no parity registry entry") {
		t.Errorf("unregistered test: %v", ft.errs)
	}
	ft = run(Entry{Status: NotCommand}, tick(0, pause, 0))
	if len(ft.errs) != 1 || !strings.Contains(ft.errs[0], "not a command test") {
		t.Errorf("not-a-command test calling the step: %v", ft.errs)
	}
	ft = run(Entry{}, tick(0, pause, 0), tick(1, charge10, 0))
	if len(ft.errs) != 2 || !strings.Contains(ft.errs[0], "run 1: tick 2") || !strings.Contains(ft.errs[1], "unknown parity status") {
		t.Errorf("an entry with no status must fail and still report: %v", ft.errs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: each stream of ticks in a test is its own load,
// with its own core state and safety check, and reported by number.
func TestHarnessKeepsStreamsApart(t *testing.T) {
	h := &Harness{Registry: map[string]Entry{"TestSeeded": {Status: Compared}}, Listed: listed}
	ft := &fakeTest{name: "TestSeeded"}
	for i := range 3 {
		h.Observe(ft, "a", tick(i, pause, 0))
		h.Observe(ft, "b", tick(i, pause, 0)) // restarts at t0: a second load, not time running back
	}
	h.Observe(ft, "b", tick(3, charge10, 0))
	ft.end()
	if len(ft.errs) != 1 || !strings.Contains(ft.errs[0], "stream 2") || !strings.Contains(ft.errs[0], "1 of 4 ticks differ") {
		t.Errorf("streams: %v", ft.errs)
	}
	if len(h.tests) != 0 {
		t.Error("the harness kept a finished test's streams")
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the shim feeds the core the predecessor's inputs
// for one continuous load and expresses the core's command in the
// predecessor's terms.
func TestShim(t *testing.T) {
	k := tick(0, pause, 1380)
	k.VoltageV = 0 // unknown: the predecessor assumes 230 V
	cfg, err := CoreConfig(k)
	in := CoreInputs(k)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Load.FloorW != 6*230 || cfg.Site.Grid.MaxAge != time.Minute || cfg.Load.Draw.MaxAge != 30*time.Second {
		t.Errorf("config %+v", cfg)
	}
	if in.Site.Grid.Value != -3000 || in.Site.Grid.Received != k.GridAt || in.LoadDraw.Value != 1380 || in.Site.PV.Value != 4000 {
		t.Errorf("inputs %+v", in)
	}
	k.Connected = false
	if CoreInputs(k).LoadDraw != (CoreInputs(Tick{}).LoadDraw) {
		t.Error("a disconnected charger still gives a draw measurement")
	}
	k.VoltageV, k.StepA = 240, 0.5
	for _, c := range []struct {
		w    float64
		want OracleCommand
	}{
		{0, OracleCommand{Kind: "off"}},
		{-5, OracleCommand{Kind: "off"}},
		{1440, OracleCommand{Kind: "charge", Amps: 6}},
		{1559, OracleCommand{Kind: "charge", Amps: 6}},
		{1560, OracleCommand{Kind: "charge", Amps: 6.5}},
	} {
		if got := InOracleTerms(core.Level(c.w), k); got != c.want {
			t.Errorf("%v W: %+v, want %+v", c.w, got, c.want)
		}
	}
	for _, c := range []struct {
		oracle, core OracleCommand
		same         bool
	}{
		{pause, OracleCommand{Kind: "off"}, true},
		{OracleCommand{Kind: "stop"}, OracleCommand{Kind: "off"}, true},
		{OracleCommand{Kind: "none"}, OracleCommand{Kind: "off"}, true},
		{charge10, OracleCommand{Kind: "off"}, false},
		{pause, OracleCommand{Kind: "charge", Amps: 6}, false},
		{charge10, OracleCommand{Kind: "charge", Amps: 10}, true},
		{charge10, OracleCommand{Kind: "charge", Amps: 9.5}, false},
	} {
		if got := Same(c.oracle, c.core); got != c.same {
			t.Errorf("Same(%s, %s) = %v", c.oracle, c.core, got)
		}
	}
}

// DEC-PREDECESSOR-DIVERGENCES: the listed divergence keys are read from the
// decision's file in the graph, without the graph tool, and only list items
// in the decision's text that open with a key count.
func TestListedDivergencesReadFromGraph(t *testing.T) {
	keys, err := ListedDivergences()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"grid-budget-dropped", "import-limit-cuts-to-off", "calibration-proposed-not-applied"} {
		if !keys[k] {
			t.Errorf("key %q not read from %s (got %v)", k, DivergencesFile, keys)
		}
	}
	got := ParseDivergences("id: X\n- `z-key`: before\ntext: |\n  - `a-key`: why\n  - `b2`: why\n  - not a key\nrationale: |\n  - `r-key`: a key under rationale is not listed\noptions_considered:\n  - option: `c-key`\n  mentions `d-key`: inline\n  - `e-key`: in the options\n")
	if len(got) != 2 || !got["a-key"] || !got["b2"] {
		t.Errorf("parsed %v", got)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: a pending owner is checked against the graph's
// files.
func TestNodeExists(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{
		"SOL-CORE-RAISE-AND-START": true, OwnerEnergy: true, OwnerSchedule: true,
		"SOL-CORE-RAISE-AND-STRAT": false, "TSK-ENERGY-ACCOUNTING.C9": false, "": false,
	} {
		if got, err := NodeExists(root, id); err != nil || got != want {
			t.Errorf("NodeExists(%q) = %v, %v; want %v", id, got, err, want)
		}
	}
}

// DEC-PREDECESSOR-DIVERGENCES: an exclusion names every listed divergence its
// differences rest on; it passes only when each is listed, and the report
// names them all.
func TestHarnessExclusionNamesEachDivergence(t *testing.T) {
	two := func() (map[string]bool, error) {
		return map[string]bool{"rise-on-proportional-evidence": true, "unmeasured-load-floor-or-off": true}, nil
	}
	h := &Harness{Registry: map[string]Entry{
		"TestSeeded": excluded("unmeasured-load-floor-or-off", "rise-on-proportional-evidence"),
	}, Listed: two}
	ft := &fakeTest{name: "TestSeeded"}
	h.Observe(ft, 1, tick(0, charge10, 0))
	ft.end()
	if len(ft.errs) != 0 || len(ft.logs) != 1 || !strings.Contains(ft.logs[0],
		`rests on the listed divergences "unmeasured-load-floor-or-off" and "rise-on-proportional-evidence"`) {
		t.Errorf("two listed keys: errors %v, report %v", ft.errs, ft.logs)
	}
	h.Registry["TestSeeded"] = excluded("unmeasured-load-floor-or-off", "made-up-divergence")
	ft = &fakeTest{name: "TestSeeded"}
	h.Observe(ft, 1, tick(0, charge10, 0))
	ft.end()
	if len(ft.errs) != 2 || !strings.Contains(ft.errs[1], `"made-up-divergence", which DEC-PREDECESSOR-DIVERGENCES does not list`) {
		t.Errorf("one unlisted key of two: %v", ft.errs)
	}
	h.Registry["TestSeeded"] = Entry{Status: Excluded}
	ft = &fakeTest{name: "TestSeeded"}
	h.Observe(ft, 1, tick(0, pause, 0))
	ft.end()
	if len(ft.errs) != 1 || !strings.Contains(ft.errs[0], "citing no divergence key") {
		t.Errorf("no key: %v", ft.errs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the shim gives the core the predecessor's
// raise and start parameters in watts at the tick's voltage, the declared
// response time as the predecessor's settle allowance, and availability as
// its plug-in state.
func TestShimCarriesRaiseAndStartParameters(t *testing.T) {
	k := tick(0, pause, 1380)
	k.VoltageV, k.MaxA, k.StepA, k.HysteresisA = 240, 16, 0.5, 0.3
	k.ExportMarginW, k.SmoothWindow, k.StartDelay = 100, 30*time.Second, 2*time.Minute
	k.EvidenceSPerA, k.EvidenceMin, k.ProvenWindow = 5, 10*time.Second, 2*time.Minute
	k.ApplyAllowance = 10 * time.Second
	got, err := CoreConfig(k)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Control
	for _, f := range []struct {
		name      string
		got, want float64
	}{
		{"floor", got.Load.FloorW, 6 * 240},
		{"maximum", c.MaxW, 16 * 240},
		{"step", c.StepW, 0.5 * 240},
		{"hysteresis", c.HysteresisW, 0.3 * 240},
		{"export margin", c.ExportMarginW, 100},
		{"tolerance", c.ToleranceW, 1.5 * 240},
		{"headroom", c.HeadroomW, 2 * 240},
		{"evidence per A", float64(c.EvidencePerW) * 240, float64(5 * time.Second)},
	} {
		if math.Abs(f.got-f.want) > 1e-6*math.Max(1, math.Abs(f.want)) {
			t.Errorf("%s: %v, want %v", f.name, f.got, f.want)
		}
	}
	if got.Site.Smooth != 30*time.Second || c.StartTime != 2*time.Minute || c.EvidenceMin != 10*time.Second ||
		c.EvidenceFull != 2*time.Minute || c.ResponseTime != 10*time.Second ||
		c.UnderdrawTime != 45*time.Second {
		t.Errorf("times %+v, smoothing %s", c, got.Site.Smooth)
	}
	if !CoreInputs(k).Available || CoreInputs(k).AllowanceW != 0 {
		t.Errorf("plugged in: %+v", CoreInputs(k))
	}
	k.Plugged = false
	if CoreInputs(k).Available {
		t.Error("an unplugged charger is available")
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the predecessor's fixed-step creep, RampUpA at
// most once per AdjustInterval, reaches the core as the same rate of
// proportional evidence: a rise of RampUpA needs AdjustInterval, no rise
// needs less, and the full period is the creep's time from floor to maximum.
// Settings that map to no evidence time fail the harness, never handing the
// core a zero evidence time that would let it rise on a single reading.
// REQ-RAISE-BOUND-001.C2
func TestShimMapsCreepToProportionalEvidence(t *testing.T) {
	k := tick(0, pause, 1380)
	k.VoltageV, k.FloorA, k.MaxA = 240, 6, 32
	got, err := CoreConfig(k)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Control
	if perA := time.Duration(float64(c.EvidencePerW) * 2 * 240); perA < 15*time.Second-time.Millisecond || perA > 15*time.Second+time.Millisecond {
		t.Errorf("a 2 A rise needs %s, want the creep's 15 s", perA)
	}
	if c.EvidenceMin != 15*time.Second || c.EvidenceFull != 13*15*time.Second {
		t.Errorf("minimum %s, full %s; want 15 s and 13 creep steps of 15 s", c.EvidenceMin, c.EvidenceFull)
	}
	for _, z := range []struct {
		name string
		set  func(*Tick)
	}{
		{"no creep interval", func(k *Tick) { k.AdjustInterval = 0 }},
		{"no creep step", func(k *Tick) { k.RampUpA = 0 }},
		{"proportional with no evidence time", func(k *Tick) { k.EvidenceSPerA, k.EvidenceMin, k.ProvenWindow = 5, 0, 0 }},
	} {
		k := tick(0, pause, 1380)
		z.set(&k)
		if _, err := CoreConfig(k); err == nil {
			t.Errorf("%s: no error", z.name)
		}
		h := &Harness{Registry: map[string]Entry{"TestSeeded": compared}, Listed: listed}
		ft := &fakeTest{name: "TestSeeded"}
		h.Observe(ft, "site", k)
		ft.end()
		if len(ft.errs) != 1 || !strings.Contains(ft.errs[0], "evidence time") {
			t.Errorf("%s: the harness reported %v, want it to fail on the evidence time", z.name, ft.errs)
		}
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the shim gives the core the predecessor's cut,
// cap and hold parameters: its import ceiling as the site's import limit,
// reduced after its fixed 30 s and again 30 s after each reduction; its stop
// delay and import at the floor as the floor hold's bounds; its stale grace;
// its cycling-load rule, when on, as the cycling hold. Its minimum-plus-solar
// mode is a guaranteed draw of the floor, its solar mode none, and no
// peak-import cap is in force.
func TestShimCarriesCutCapAndHoldParameters(t *testing.T) {
	k := tick(0, pause, 1380)
	k.VoltageV, k.Mode = 240, "solar"
	k.StopDelay, k.StopImportWh, k.StaleGrace, k.ImportCeilingW = 5*time.Minute, 150, 2*time.Minute, 7000
	got, err := CoreConfig(k)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Control
	if got.ImportLimitW != 7000 || got.StaleGrace != 2*time.Minute || c.FloorHoldTime != 5*time.Minute ||
		c.FloorHoldImportWh != 150 || got.CapTime != 30*time.Second || got.CapInterval != 30*time.Second || c.CycleCuts != 0 {
		t.Errorf("config %+v", got)
	}
	if in := CoreInputs(k); in.AllowanceW != 0 || in.PeakCapW != 0 {
		t.Errorf("solar: %+v", in)
	}
	k.Mode = "min_solar"
	if in := CoreInputs(k); in.AllowanceW != 6*240 || in.PeakCapW != 0 {
		t.Errorf("min_solar: guaranteed draw %v W, want the %v W floor", in.AllowanceW, 6*240)
	}
	// The swing window is the retention span passed in, not one the shim
	// derives from the proven window and freshness bound (3 minutes here).
	k.LoadAware, k.ProvenWindow = true, 2*time.Minute
	got, err = CoreConfig(k)
	if err != nil {
		t.Fatal(err)
	}
	c = got.Control
	if c.CycleCuts != 3 || c.CycleInterval != 10*time.Minute || c.CycleTolerance != 0.35 || c.CycleSwingShare != 0.5 ||
		c.CycleWindow != 4*time.Minute {
		t.Errorf("cycling rule %+v", c)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: a test that hands the predecessor a running
// state starts the core's stream at the same command, changed when the
// predecessor's last was, so the first ticks compare like with like; a
// stream whose first tick finds the predecessor stopped starts off.
func TestHarnessStartsAStreamWhereThePredecessorRuns(t *testing.T) {
	k := tick(0, charge10, 2300)
	k.PrevA, k.PrevChange = 10, k.Now.Add(-time.Minute)
	if ft := run(compared, k); len(ft.errs) != 0 {
		t.Errorf("a stream started running at 10 A: %v", ft.errs)
	}
	k.PrevA = 0
	if ft := run(compared, k); len(ft.errs) != 1 || !strings.Contains(ft.errs[0], "new core off") {
		t.Errorf("a stream started stopped: %v", ft.errs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the shim gives the core the
// predecessor's requests and device state. Its fast mode, boosts included, is
// a forced run at its effective maximum and a calibration a forced run at the
// calibration current, ahead of the mode; its off mode is a stop request. Its
// solar mode with the pause method none is a guaranteed draw of the floor
// while it charges and surplus only while it does not; its other pause
// methods leave the solar mode surplus only. Its minimum off dwell is the
// core's minimum off hold, and the charger declares no protection: the
// minimum on dwell and budgets are tuning. A connected charger reports its run
// state and any fault; a disconnected one reports neither. A command that
// leaves whether the load runs unchanged is no command in the predecessor's
// terms.
func TestShimCarriesRequestsAndDeviceState(t *testing.T) {
	k := tick(0, pause, 1380)
	k.VoltageV, k.MaxA, k.MinOff = 240, 16, 5*time.Minute
	cfg, err := CoreConfig(k)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MinOffHold != 5*time.Minute || cfg.Load.Protections.Any() {
		t.Errorf("config: minimum off hold %s, protections %+v; want 5m0s and none declared", cfg.MinOffHold, cfg.Load.Protections)
	}
	for _, c := range []struct {
		name       string
		set        func(*Tick)
		req        core.Request
		allowanceW float64
	}{
		{"solar", func(k *Tick) { k.Mode = "solar" }, core.Request{}, 0},
		{"fast", func(k *Tick) { k.Mode = "fast" }, core.Request{Kind: core.RequestForced, W: 16 * 240}, 0},
		{"off", func(k *Tick) { k.Mode = "off" }, core.Request{Kind: core.RequestStop}, 0},
		{"calibrating in solar", func(k *Tick) { k.Mode, k.CalibrationA = "solar", 20 },
			core.Request{Kind: core.RequestForced, W: 20 * 240}, 0},
		{"calibrating in off", func(k *Tick) { k.Mode, k.CalibrationA = "off", 6.5 },
			core.Request{Kind: core.RequestForced, W: 6.5 * 240}, 0},
		{"solar, pause method none, charging", func(k *Tick) { k.Mode, k.PauseMethod, k.Charging = "solar", "none", true },
			core.Request{}, 6 * 240},
		{"solar, pause method none, not charging", func(k *Tick) { k.Mode, k.PauseMethod = "solar", "none" }, core.Request{}, 0},
		{"solar, pause method remote stop, charging", func(k *Tick) { k.Mode, k.PauseMethod, k.Charging = "solar", "remote_stop", true },
			core.Request{}, 0},
	} {
		k := k
		c.set(&k)
		in := CoreInputs(k)
		if in.Request != c.req || in.AllowanceW != c.allowanceW {
			t.Errorf("%s: request %+v, guaranteed draw %v W; want %+v and %v W", c.name, in.Request, in.AllowanceW, c.req, c.allowanceW)
		}
	}
	for _, c := range []struct {
		status    string
		connected bool
		run       protect.Found
		fault     bool
	}{
		{"Charging", true, protect.Running, false},
		{"SuspendedEV", true, protect.Running, false},
		{"SuspendedEVSE", true, protect.Stopped, false},
		{"Preparing", true, protect.Stopped, false},
		{"Faulted", true, protect.Stopped, true},
		{"Charging", false, protect.Unknown, false},
	} {
		k := k
		k.Status, k.Connected = c.status, c.connected
		if in := CoreInputs(k); in.RunState != c.run || in.Fault != c.fault {
			t.Errorf("%s, connected %v: run state %v, fault %v; want %v, %v", c.status, c.connected, in.RunState, in.Fault, c.run, c.fault)
		}
	}
	if got := InOracleTerms(core.Hold(1440), k); got != (OracleCommand{Kind: "none"}) {
		t.Errorf("a command that keeps whether the load runs: %+v, want none", got)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: an entry keyed "Test/subtest"
// governs that subtest alone; the test's own entry governs its other
// subtests.
func TestHarnessKeysASubtest(t *testing.T) {
	h := &Harness{Registry: map[string]Entry{
		"TestSeeded":        compared,
		"TestSeeded/target": pending(OwnerEnergy),
	}, Listed: listed}
	differ := []Tick{tick(0, pause, 0), tick(1, charge10, 0)}
	for _, c := range []struct {
		name  string
		fails bool
	}{{"TestSeeded/target", false}, {"TestSeeded/offline", true}} {
		ft := &fakeTest{name: c.name}
		for _, k := range differ {
			h.Observe(ft, "site", k)
		}
		ft.end()
		if failed := len(ft.errs) > 0; failed != c.fails {
			t.Errorf("%s: errors %v, logs %v; want failing %v", c.name, ft.errs, ft.logs, c.fails)
		}
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the shim gives the core the
// predecessor's link to the charger. A connected charger reports at the tick;
// a disconnected one last reported at the stream's last connected tick, so
// with a loss bound under one tick the core finds it lost on the first tick
// the predecessor sees it offline. Its fail-safe is confirmed except on the
// tick the predecessor sees a new connection: its identity changed, or it
// reconnected after being offline. It never reports itself satisfied. The
// charger's fail-safe draws its floor, it has sessions, and it is resumed once
// a resume watchdog apart. A lost decision is the predecessor's no action.
func TestShimMapsTheLinkAndFailSafe(t *testing.T) {
	k := tick(0, pause, 0)
	cfg, err := CoreConfig(k)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LossBound <= 0 || cfg.LossBound >= 5*time.Second || cfg.Load.FailSafeW != cfg.Load.FloorW ||
		cfg.Load.AlwaysAvailable || cfg.RetryCount != 1 || cfg.RetryInterval != 5*time.Minute {
		t.Errorf("config %+v", cfg)
	}
	if in := CoreInputs(k); in.LastReport != k.Now || !in.FailSafeConfirmed || in.Satisfied {
		t.Errorf("connected: %+v", in)
	}
	for _, c := range []struct {
		name      string
		set       func(*Tick)
		confirmed bool
	}{
		{"same connection", func(k *Tick) { k.Connection, k.PrevConnection = 2, 2 }, true},
		{"first connection", func(k *Tick) { k.Connection, k.PrevConnection = 1, 0 }, true},
		{"new identity", func(k *Tick) { k.Connection, k.PrevConnection = 2, 1 }, false},
		{"after offline", func(k *Tick) { k.AfterOffline = true }, false},
	} {
		k := k
		c.set(&k)
		if got := CoreInputs(k).FailSafeConfirmed; got != c.confirmed {
			t.Errorf("%s: fail-safe confirmed %v, want %v", c.name, got, c.confirmed)
		}
	}

	h := &Harness{Registry: map[string]Entry{"TestSeeded": compared}, Listed: listed}
	ft := &fakeTest{name: "TestSeeded"}
	none := OracleCommand{Kind: "none"}
	ticks := []Tick{tick(0, pause, 0), tick(1, none, 0), tick(2, none, 0), tick(3, pause, 0)}
	ticks[1].Connected, ticks[2].Connected = false, false
	for _, k := range ticks {
		h.Observe(ft, "site", k)
	}
	recs := h.tests[ft].order[0].ticks
	ft.end()
	if len(ft.errs) != 0 {
		t.Errorf("a lost charger against the predecessor's no action: %v", ft.errs)
	}
	for i, want := range []struct {
		report    time.Time
		confirmed bool
		lost      bool
	}{{ticks[0].Now, true, false}, {ticks[0].Now, true, true}, {ticks[0].Now, true, true}, {ticks[3].Now, false, false}} {
		r := recs[i]
		if r.in.LastReport != want.report || r.in.FailSafeConfirmed != want.confirmed ||
			r.core.Command.None() != want.lost {
			t.Errorf("tick %d: last report %s, fail-safe confirmed %v, decision %+v; want %s, %v, lost %v", i,
				r.in.LastReport, r.in.FailSafeConfirmed, r.core, want.report, want.confirmed, want.lost)
		}
	}
	if got := InOracleTerms(core.NoCommand(), k); got != none {
		t.Errorf("a lost decision: %+v, want none", got)
	}
}

// attributed feeds the ticks to a harness whose registry holds TestSeeded,
// judged tick by tick through the given map, and ends the test.
func attributed(m map[Difference]string, follow bool, ticks ...Tick) (*fakeTest, *Harness) {
	h := &Harness{Registry: map[string]Entry{"TestSeeded": {Status: Attributed}}, Listed: listed, Attribution: m, Follow: follow}
	ft := &fakeTest{name: "TestSeeded/2026-12-07/feed.csv"}
	for _, k := range ticks {
		h.Observe(ft, "day", k)
	}
	ft.end()
	return ft, h
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the direction of a difference is the sign
// of the core's current minus the predecessor's, not charging counting as
// zero current.
func TestDifferenceDirection(t *testing.T) {
	charge6, charge8 := OracleCommand{Kind: "charge", Amps: 6}, OracleCommand{Kind: "charge", Amps: 8}
	for _, c := range []struct {
		oracle, core OracleCommand
		want         Direction
	}{
		{charge10, charge8, Below},
		{charge8, charge10, Above},
		{pause, charge6, Above},
		{OracleCommand{Kind: "stop"}, charge6, Above},
		{charge6, OracleCommand{Kind: "off"}, Below},
		{charge6, OracleCommand{Kind: "none"}, Below},
	} {
		sig := signature{oracle: c.oracle, core: c.core, binding: core.BindingLatest}
		if got := sig.difference(); got != (Difference{Binding: core.BindingLatest, Direction: c.want}) {
			t.Errorf("predecessor %s, core %s: %v, want %v", c.oracle, c.core, got, c.want)
		}
	}
}

// DEC-PREDECESSOR-DIVERGENCES: a test judged tick by tick passes when the
// attribution map attributes every differing tick, by the core's binding
// constraint, the direction, the predecessor's hold reason and whether the
// predecessor's run of surplus evidence spans its own latest change, to a
// listed divergence, and reports each run with its attribution and the ticks
// attributed to each divergence; a differing tick the map does not attribute
// fails, however many others it attributes, and is reported on its own with
// the day, its time, both commands and all five parts of its key; a map
// citing a divergence the decision does not list is refused; and agreeing
// ticks need no attribution.
func TestHarnessJudgesEachDifferingTickThroughTheAttributionMap(t *testing.T) {
	// The predecessor charges 10 A at ticks 3-4 where the core, its start
	// delay an hour, stays off: two ticks below, bound by no sustained
	// surplus, the predecessor giving "start" and then "gap" as its reasons,
	// its evidence at the second spanning its own latest change.
	ticks := []Tick{tick(0, pause, 0), tick(1, pause, 0), tick(2, charge10, 0), tick(3, charge10, 0), tick(4, pause, 0)}
	ticks[2].Hold, ticks[3].Hold = "start", "gap"
	ticks[3].SpansChange = true
	ticks[2].Measured, ticks[3].Measured = RunDidNotRise, RunFellShort
	start := Difference{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "start"}
	gap := Difference{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "gap", SpansChange: true, Measured: RunFellShort}

	ft, _ := attributed(map[Difference]string{start: "grid-budget-dropped", gap: "grid-budget-dropped"}, false, ticks...)
	if len(ft.errs) != 0 {
		t.Fatalf("every differing tick attributed: %v", ft.errs)
	}
	if len(ft.logs) != 1 {
		t.Fatalf("want one report, got %v", ft.logs)
	}
	for _, want := range []string{
		"oracle test TestSeeded/2026-12-07/feed.csv (stream 1; judged tick by tick through the attribution map)",
		"2 of 5 ticks differ, in 2 run(s)",
		"run 1: tick 3 (1 tick): predecessor charge 10 A, new core off (binding constraint no-sustained-surplus; predecessor's hold reason start; predecessor's evidence within its change; predecessor did not rise)",
		"run 2: tick 4 (1 tick): predecessor charge 10 A, new core off (binding constraint no-sustained-surplus; predecessor's hold reason gap; predecessor's evidence spans its change; predecessor's measured run short of its need)",
		`core below the predecessor, attributed to "grid-budget-dropped"`,
		`divergence: 2 tick(s) attributed to "grid-budget-dropped"`,
	} {
		if !strings.Contains(ft.logs[0], want) {
			t.Errorf("report lacks %q:\n%s", want, ft.logs[0])
		}
	}
	if strings.Contains(ft.logs[0], "ticks attributed to no divergence") {
		t.Errorf("a report with every tick attributed lists unattributed ticks:\n%s", ft.logs[0])
	}

	// The same binding and direction under another hold reason of the
	// predecessor's is another mechanism, not attributed; the unattributed
	// tick is reported on its own.
	ft, _ = attributed(map[Difference]string{start: "grid-budget-dropped"}, false, ticks...)
	if len(ft.errs) != 1 {
		t.Fatalf("a hold reason the map does not attribute: %v", ft.errs)
	}
	for _, want := range []string{
		`divergence: 1 tick(s) attributed to "grid-budget-dropped"; 1 tick(s) attributed to no divergence: they rest on no listed divergence`,
		"ticks attributed to no divergence:\n    TestSeeded/2026-12-07/feed.csv tick 4 at " + ticks[3].Now.Format("2006-01-02 15:04:05 MST") +
			": predecessor charge 10 A, new core off; binding constraint no-sustained-surplus; core below the predecessor; predecessor's hold reason gap; predecessor's evidence spans its change; predecessor's measured run short of its need\n",
	} {
		if !strings.Contains(ft.errs[0], want) {
			t.Errorf("report lacks %q:\n%s", want, ft.errs[0])
		}
	}
	if strings.Contains(ft.errs[0], "tick 3 at") {
		t.Errorf("an attributed tick is listed as unattributed:\n%s", ft.errs[0])
	}

	// The same binding, direction and hold reason, the predecessor's evidence
	// not spanning its change, is another mechanism, not attributed.
	within := gap
	within.SpansChange = false
	ft, _ = attributed(map[Difference]string{start: "grid-budget-dropped", within: "grid-budget-dropped"}, false, ticks...)
	if len(ft.errs) != 1 || !strings.Contains(ft.errs[0], "tick 4 at "+ticks[3].Now.Format("2006-01-02 15:04:05 MST")) ||
		!strings.Contains(ft.errs[0], "1 tick(s) attributed to no divergence") {
		t.Errorf("evidence spanning the change where the map attributes it within: %v", ft.errs)
	}

	// The same binding, direction, hold reason and spans, the predecessor's
	// measured run having met its need, is another mechanism, not attributed;
	// the report names it.
	metTicks := slices.Clone(ticks)
	metTicks[3].Measured = RunMetNeed
	ft, _ = attributed(map[Difference]string{start: "grid-budget-dropped", gap: "grid-budget-dropped"}, false, metTicks...)
	if len(ft.errs) != 1 || !strings.Contains(ft.errs[0], "predecessor's measured run met its need") ||
		!strings.Contains(ft.errs[0], "1 tick(s) attributed to no divergence") {
		t.Errorf("a measured run that met its need where the map attributes it short: %v", ft.errs)
	}
	met := gap
	met.Measured = RunMetNeed
	ft, _ = attributed(map[Difference]string{start: "grid-budget-dropped", met: "grid-budget-dropped"}, false, metTicks...)
	if len(ft.errs) != 0 {
		t.Errorf("a measured run that met its need where the map attributes it so: %v", ft.errs)
	}

	// The same difference in the other direction is not attributed.
	ft, _ = attributed(map[Difference]string{
		{Binding: core.BindingNoSustainedSurplus, Direction: Above, Hold: "start"}:                  "grid-budget-dropped",
		{Binding: core.BindingNoSustainedSurplus, Direction: Above, Hold: "gap", SpansChange: true}: "grid-budget-dropped",
	}, false, ticks...)
	if len(ft.errs) != 1 || !strings.Contains(ft.errs[0], "core below the predecessor, attributed to no divergence") ||
		!strings.Contains(ft.errs[0], "divergence: 2 tick(s) attributed to no divergence: they rest on no listed divergence") {
		t.Errorf("a difference in a direction the map does not attribute: %v", ft.errs)
	}

	// A binding constraint the map does not attribute fails.
	ft, _ = attributed(map[Difference]string{
		{Binding: core.BindingLatest, Direction: Below, Hold: "start"}:                  "grid-budget-dropped",
		{Binding: core.BindingLatest, Direction: Below, Hold: "gap", SpansChange: true}: "grid-budget-dropped",
	}, false, ticks...)
	if len(ft.errs) != 1 || !strings.Contains(ft.errs[0], "attributed to no divergence") {
		t.Errorf("a binding constraint the map does not attribute: %v", ft.errs)
	}

	// A map citing an unlisted divergence is refused, whether or not any tick differs.
	unlisted := map[Difference]string{start: "made-up-divergence", gap: "grid-budget-dropped"}
	for _, ks := range [][]Tick{ticks[:2], ticks} {
		ft, _ = attributed(unlisted, false, ks...)
		last := ft.errs[len(ft.errs)-1]
		if !strings.Contains(last, `the attribution map cites divergence key "made-up-divergence", which DEC-PREDECESSOR-DIVERGENCES does not list`) {
			t.Errorf("a map citing an unlisted divergence (%d ticks): %v", len(ks), ft.errs)
		}
	}

	// Agreeing ticks need no attribution, and an empty map attributes nothing.
	if ft, _ = attributed(nil, false, ticks[:2]...); len(ft.errs)+len(ft.logs) != 0 {
		t.Errorf("agreeing ticks: %v %v", ft.errs, ft.logs)
	}
	if ft, _ = attributed(nil, false, ticks...); len(ft.errs) != 1 {
		t.Errorf("an empty map: %v", ft.errs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY, OBL-SAFETY-001: on a replay whose load follows the
// predecessor, the core is judged at every tick from the command the load
// follows: where its last command differs from it, its command, when that was
// sent, its record of the load's commands and its safety check's previous
// command are re-anchored to it. Where they agree the core's state is its own. A
// harness without Follow keeps the core's own commands, as the command tests
// do.
func TestHarnessReanchorsTheCoreToTheFollowedCommand(t *testing.T) {
	ticks := []Tick{tick(0, pause, 0), tick(1, charge10, 0), tick(2, charge10, 0), tick(3, charge10, 2300), tick(4, charge10, 2300)}
	prev := func(h *Harness, ft *fakeTest) []float64 {
		var out []float64
		for _, k := range ticks {
			h.Observe(ft, "day", k)
		}
		s := h.tests[ft].byKey["day"]
		for _, o := range s.check.Seen() {
			out = append(out, o.Prev.W())
		}
		ft.end()
		return out
	}
	entry := map[string]Entry{"TestSeeded": {Status: Attributed}}
	attrib := map[Difference]string{{Binding: core.BindingNoSustainedSurplus, Direction: Below}: "grid-budget-dropped"}

	ft := &fakeTest{name: "TestSeeded"}
	got := prev(&Harness{Registry: entry, Listed: listed, Attribution: attrib, Follow: true}, ft)
	// Tick 2 is judged from off; from tick 3 on, from the 10 A the load follows.
	if want := []float64{0, 0, 2300, 2300, 2300}; !slices.Equal(got, want) {
		t.Errorf("previous commands judged against %v, want %v", got, want)
	}
	if len(ft.errs) != 0 {
		t.Errorf("re-anchored replay: %v", ft.errs)
	}

	ft = &fakeTest{name: "TestSeeded"}
	got = prev(&Harness{Registry: entry, Listed: listed, Attribution: attrib}, ft)
	if want := []float64{0, 0, 0, 0, 0}; !slices.Equal(got, want) {
		t.Errorf("without Follow, previous commands %v, want the core's own %v", got, want)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: re-anchoring sets the core's command, when
// it was sent and its record of the load's commands to the load's, at every
// tick, a "none" sending nothing so the load keeps the command before it; the
// command and every entry of the record are the current the load was sent at
// the tick's voltage, so a core holding its own power at a voltage that has
// since risen is set to that current, not judged a step below it.
func TestReanchorSetsTheLoadsCommand(t *testing.T) {
	s := &stream{check: safetycheck.New(&fakeTest{name: "TestSeeded"}), followed: OracleCommand{Kind: "off"}}
	k0 := tick(0, pause, 0)
	k0.ApplyAllowance = 10 * time.Second
	cfg, err := CoreConfig(k0)
	if err != nil {
		t.Fatal(err)
	}
	in := CoreInputs(k0)
	k := tick(1, charge10, 0)
	s.follow(cfg, in, k)
	s.follow(cfg, in, tick(2, OracleCommand{Kind: "none"}, 0)) // sends nothing: the load keeps 10 A
	s.reanchor(tick(3, charge10, 0))
	want := []continuous.Commanded{{W: 0}, {At: k.Now, W: 2300}}
	if s.state.Command != (core.Level(2300)) || !s.state.SentAt.Equal(k.Now) || !slices.Equal(s.state.Control.Commands, want) {
		t.Errorf("re-anchored to %+v sent %v, record %v; want 2300 W sent at %v, record %v",
			s.state.Command, s.state.SentAt, s.state.Control.Commands, k.Now, want)
	}
	// The core holds 2300 W, 10 A at 230 V; at 236 V that is 9.75 A, a step
	// below. The load still follows 10 A: 2360 W at 236 V.
	s.state = core.State{Command: core.Level(2300)}
	k4 := tick(4, charge10, 0)
	k4.VoltageV = 236
	if got := InOracleTerms(s.state.Command, k4); got.Amps != 9 {
		t.Fatalf("2300 W at 236 V with 1 A steps is %v", got)
	}
	s.reanchor(k4)
	want = []continuous.Commanded{{W: 0}, {At: k.Now, W: 2360}}
	if s.state.Command.W() != 2360 || !slices.Equal(s.state.Control.Commands, want) || !Same(charge10, InOracleTerms(s.state.Command, k4)) {
		t.Errorf("at 236 V re-anchored to %+v, record %v; want 2360 W, record %v", s.state.Command, s.state.Control.Commands, want)
	}
	// A cut to 6 A sent at 236 V: within the response time the record holds
	// both commands, each at the voltage of the tick it is re-anchored at,
	// not at the voltage it was sent at.
	k5 := tick(5, OracleCommand{Kind: "charge", Amps: 6}, 0)
	k5.VoltageV = 236
	s.follow(cfg, in, k5)
	k6 := tick(6, OracleCommand{Kind: "charge", Amps: 6}, 0)
	k6.VoltageV = 240
	s.reanchor(k6)
	want = []continuous.Commanded{{At: k.Now, W: 2400}, {At: k5.Now, W: 1440}}
	if s.state.Command.W() != 1440 || !slices.Equal(s.state.Control.Commands, want) {
		t.Errorf("at 240 V re-anchored to %+v, record %v; want 1440 W, record %v", s.state.Command, s.state.Control.Commands, want)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: a stop the load follows starts the core's
// minimum off hold, whether or not the core made it, as the core's own
// automatic stops do; a requested stop, or one of a load not available, does
// not, and neither does a load that keeps running or was already off.
func TestFollowedStopStartsTheMinimumOffHold(t *testing.T) {
	k0 := tick(0, pause, 0)
	cfg, err := CoreConfig(k0)
	if err != nil {
		t.Fatal(err)
	}
	stopAt := tick(3, pause, 0)
	for _, c := range []struct {
		name string
		in   func(core.Inputs) core.Inputs
		cmds []Tick
		want time.Time
	}{
		{"stop of a running load", nil, []Tick{tick(1, charge10, 0), tick(2, OracleCommand{Kind: "none"}, 0), stopAt}, stopAt.Now},
		{"stop as a request", func(in core.Inputs) core.Inputs { in.Request = core.Request{Kind: core.RequestStop}; return in },
			[]Tick{tick(1, charge10, 0), stopAt}, time.Time{}},
		{"load not available", func(in core.Inputs) core.Inputs { in.Available = false; return in },
			[]Tick{tick(1, charge10, 0), stopAt}, time.Time{}},
		{"load faulted", func(in core.Inputs) core.Inputs { in.Fault = true; return in },
			[]Tick{tick(1, charge10, 0), stopAt}, time.Time{}},
		{"load keeps running", nil, []Tick{tick(1, charge10, 0), tick(3, OracleCommand{Kind: "charge", Amps: 6}, 0)}, time.Time{}},
		{"load already off", nil, []Tick{tick(1, pause, 0), stopAt}, time.Time{}},
	} {
		s := &stream{check: safetycheck.New(&fakeTest{name: "TestSeeded"}), followed: OracleCommand{Kind: "off"}}
		for i, k := range c.cmds {
			in := CoreInputs(k)
			if c.in != nil && i == len(c.cmds)-1 {
				in = c.in(in)
			}
			s.follow(cfg, in, k)
		}
		if !s.state.AutoStoppedAt.Equal(c.want) {
			t.Errorf("%s: stopped on its own at %v, want %v", c.name, s.state.AutoStoppedAt, c.want)
		}
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY:
// A tick on which the predecessor did not rise does not take an entry that
// requires a short or a met run, and a don't-care entry takes any state.
func TestLookupMeasuredRun(t *testing.T) {
	key := Difference{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "evidence"}
	m := map[Difference]string{}
	short := key
	short.Measured = RunFellShort
	m[short] = "a"
	for _, c := range []struct {
		state MeasuredRun
		want  bool
	}{{RunDidNotRise, false}, {RunFellShort, true}, {RunMetNeed, false}} {
		d := key
		d.Measured = c.state
		if _, ok := lookup(m, d); ok != c.want {
			t.Errorf("state %d against a short-run entry: %v, want %v", c.state, ok, c.want)
		}
	}
	m = map[Difference]string{key: "b"}
	for _, s := range []MeasuredRun{RunDidNotRise, RunFellShort, RunMetNeed} {
		d := key
		d.Measured = s
		if _, ok := lookup(m, d); !ok {
			t.Errorf("state %d against a don't-care entry is not attributed", s)
		}
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the shim refuses a Fixed that is not
// fully passed in. Each field left out in turn, every other one set, is
// refused by name, so no fixed value can be mapped across as a silent zero.
func TestCoreConfigRefusesPartialFixed(t *testing.T) {
	if _, err := CoreConfig(tick(0, charge10, 6*230)); err != nil {
		t.Fatalf("seed: a fully passed-in Fixed is refused: %v", err)
	}
	ft := reflect.TypeOf(testFixed)
	for i := range ft.NumField() {
		name := ft.Field(i).Name
		t.Run(name, func(t *testing.T) {
			k := tick(0, charge10, 6*230)
			reflect.ValueOf(&k.Fixed).Elem().Field(i).SetZero()
			_, err := CoreConfig(k)
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("Fixed without %s: got %v, want a refusal naming it", name, err)
			}
		})
	}
}

// PER-MAINTAINER-001.C2, DEC-PREDECESSOR-DIVERGENCES
// (DEC-PREDECESSOR-DIVERGENCES): after a replay, an attribution
// entry that matched no differing tick fails the check, one error for each,
// naming its binding constraint, direction, hold reason, spans, measured-run
// state and divergence; an entry matched exactly, or through its don't-care
// measured-run state, is used and passes.
func TestHarnessFailsAnUnusedAttributionEntry(t *testing.T) {
	// The predecessor charges 10 A at ticks 3-4 where the core stays off:
	// "start" matched exactly, "gap" (a short measured run) matched through
	// an entry that declares the measured-run state a don't-care.
	ticks := []Tick{tick(0, pause, 0), tick(1, pause, 0), tick(2, charge10, 0), tick(3, charge10, 0), tick(4, pause, 0)}
	ticks[2].Hold, ticks[3].Hold = "start", "gap"
	ticks[3].SpansChange = true
	ticks[2].Measured, ticks[3].Measured = RunDidNotRise, RunFellShort
	start := Difference{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "start", Measured: RunDidNotRise}
	gapAny := Difference{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "gap", SpansChange: true, Measured: RunAny}
	unused := Difference{Binding: core.BindingCycling, Direction: Above, Hold: "cycle_load", Measured: RunAny}
	unusedMet := Difference{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "gap", SpansChange: true, Measured: RunMetNeed}

	// Every entry matched: the check passes.
	ft, h := attributed(map[Difference]string{start: "grid-budget-dropped", gapAny: "grid-budget-dropped"}, false, ticks...)
	if len(ft.errs) != 0 {
		t.Fatalf("every differing tick attributed: %v", ft.errs)
	}
	check := &fakeTest{name: "TestSeeded"}
	h.CheckAttributionUsed(check)
	if len(check.errs) != 0 {
		t.Errorf("every entry matched a difference, yet the check fails: %v", check.errs)
	}

	// Two entries no tick matched, one beside an entry its tick did match
	// through the don't-care: each fails by name, and no used entry is named.
	ft, h = attributed(map[Difference]string{
		start: "grid-budget-dropped", gapAny: "grid-budget-dropped",
		unused: "grid-budget-dropped", unusedMet: "grid-budget-dropped",
	}, false, ticks...)
	if len(ft.errs) != 0 {
		t.Fatalf("every differing tick attributed: %v", ft.errs)
	}
	check = &fakeTest{name: "TestSeeded"}
	h.CheckAttributionUsed(check)
	if len(check.errs) != 2 {
		t.Fatalf("two unused entries: want two failures, got %v", check.errs)
	}
	for i, want := range []string{
		`parity: attribution entry (binding constraint cycling-house-load; core above the predecessor; predecessor's hold reason cycle_load; ` +
			`predecessor's evidence within its change; any measured-run state) citing divergence "grid-budget-dropped" matched no difference in the full replay`,
		`parity: attribution entry (binding constraint no-sustained-surplus; core below the predecessor; predecessor's hold reason gap; ` +
			`predecessor's evidence spans its change; predecessor's measured run met its need) citing divergence "grid-budget-dropped" matched no difference in the full replay`,
	} {
		if !strings.Contains(check.errs[i], want) {
			t.Errorf("failure %d lacks %q:\n%s", i, want, check.errs[i])
		}
	}
	for _, e := range check.errs {
		if strings.Contains(e, "hold reason start") || strings.Contains(e, "hold reason gap; predecessor's evidence spans its change; any measured-run state") {
			t.Errorf("a used entry is named unused: %s", e)
		}
	}

	// A replay with no differing tick uses no entry: every entry fails.
	_, h = attributed(map[Difference]string{start: "grid-budget-dropped"}, false, ticks[:2]...)
	check = &fakeTest{name: "TestSeeded"}
	h.CheckAttributionUsed(check)
	if len(check.errs) != 1 || !strings.Contains(check.errs[0], "hold reason start") {
		t.Errorf("an entry with nothing to match: %v", check.errs)
	}
}
