package parity

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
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
		Oracle: oracle,
	}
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

// SOL-CORE-FOUNDATION.C3: a seeded difference in a compared test fails it,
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
		"run 1: ticks 3 to 4 (2 ticks): predecessor charge 10 A, new core off (binding constraint no-sustained-surplus)",
		"tick 3, at 2026-12-07 12:00:10 UTC (10s after the stream's first tick)",
		"tick 4, at 2026-12-07 12:00:15 UTC (15s after the stream's first tick)",
		"predecessor command: charge 10 A",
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

// SOL-CORE-FOUNDATION.C3: every differing tick falls in a reported run.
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

// SOL-CORE-FOUNDATION.C3: a difference in a test excluded on a listed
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

// SOL-CORE-FOUNDATION.C3: an exclusion citing a key the divergence decision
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

// SOL-CORE-FOUNDATION.C3: a pending test's differences are reported without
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

// SOL-CORE-FOUNDATION.C3: agreeing commands give no report; a test with no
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

// SOL-CORE-FOUNDATION.C3: each stream of ticks in a test is its own load,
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

// SOL-CORE-FOUNDATION.C3: the shim feeds the core the predecessor's inputs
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
		if got := InOracleTerms(core.Command{W: c.w}, k); got != c.want {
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

// SOL-CORE-FOUNDATION.C3: the listed divergence keys are read from the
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

// SOL-CORE-FOUNDATION.C3: a pending owner is checked against the graph's
// files.
func TestNodeExists(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{
		"SOL-CORE-RAISE-AND-START": true, "TSK-ENERGY-ACCOUNTING.C2": true, "TSK-MULTI-LOAD-CONTROL.C2": true,
		"SOL-CORE-RAISE-AND-STRAT": false, "TSK-ENERGY-ACCOUNTING.C9": false, "": false,
	} {
		if got, err := NodeExists(root, id); err != nil || got != want {
			t.Errorf("NodeExists(%q) = %v, %v; want %v", id, got, err, want)
		}
	}
}

// SOL-CORE-RAISE-AND-START.C5: an exclusion names every listed divergence its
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

// SOL-CORE-RAISE-AND-START.C5: the shim gives the core the predecessor's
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

// SOL-CORE-RAISE-AND-START.C5: the predecessor's fixed-step creep, RampUpA at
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

// SOL-CORE-CUTS-CAPS-HOLDS.C5: the shim gives the core the predecessor's cut,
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
		c.FloorHoldImportWh != 150 || c.CapTime != 30*time.Second || c.CapInterval != 30*time.Second || c.CycleCuts != 0 {
		t.Errorf("config %+v", got)
	}
	if in := CoreInputs(k); in.AllowanceW != 0 || in.PeakCapW != 0 {
		t.Errorf("solar: %+v", in)
	}
	k.Mode = "min_solar"
	if in := CoreInputs(k); in.AllowanceW != 6*240 || in.PeakCapW != 0 {
		t.Errorf("min_solar: guaranteed draw %v W, want the %v W floor", in.AllowanceW, 6*240)
	}
	k.LoadAware, k.ProvenWindow = true, 2*time.Minute
	got, err = CoreConfig(k)
	if err != nil {
		t.Fatal(err)
	}
	c = got.Control
	if c.CycleCuts != 3 || c.CycleInterval != 10*time.Minute || c.CycleTolerance != 0.35 || c.CycleSwingShare != 0.5 ||
		c.CycleWindow != 3*time.Minute {
		t.Errorf("cycling rule %+v", c)
	}
}

// SOL-CORE-CUTS-CAPS-HOLDS.C5: a test that hands the predecessor a running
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

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C5: the shim gives the core the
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
	if got := InOracleTerms(core.Command{W: 1440, Keep: true}, k); got != (OracleCommand{Kind: "none"}) {
		t.Errorf("a command that keeps whether the load runs: %+v, want none", got)
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C4: an entry keyed "Test/subtest"
// governs that subtest alone; the test's own entry governs its other
// subtests.
func TestHarnessKeysASubtest(t *testing.T) {
	h := &Harness{Registry: map[string]Entry{
		"TestSeeded":        compared,
		"TestSeeded/target": pending("TSK-ENERGY-ACCOUNTING.C2"),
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

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C4: the shim gives the core the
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
			r.core.Command.None != want.lost {
			t.Errorf("tick %d: last report %s, fail-safe confirmed %v, decision %+v; want %s, %v, lost %v", i,
				r.in.LastReport, r.in.FailSafeConfirmed, r.core, want.report, want.confirmed, want.lost)
		}
	}
	if got := InOracleTerms(core.Command{None: true}, k); got != none {
		t.Errorf("a lost decision: %+v, want none", got)
	}
}
