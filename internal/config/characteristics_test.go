package config

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/device"
)

// loadKeysFile is validFile with extra lines in the load's entry.
func loadKeysFile(t *testing.T, lines string, more ...string) string {
	t.Helper()
	pairs := append([]string{"tuning:\n", lines + "tuning:\n"}, more...)
	return edit(t, pairs...)
}

// heaterFile is validFile for the watts-commanded device with extra lines in
// the load's entry.
func heaterFile(t *testing.T, lines string) string {
	t.Helper()
	return edit(t, "type: ocpp-charger", "type: water-heater", "variant: single-phase", "variant: fixed",
		"      freshness: 25s\n", "      topic: heater/power\n      unit: W\n      freshness: 25s\n",
		"    hard_limit_a: 20\n", "    hard_limit_a: 18\n", "tuning:\n", lines+"tuning:\n")
}

func parseHeater(t *testing.T, file string) (*Installation, Report) {
	t.Helper()
	reg, err := device.NewRegistry(wattHeater())
	if err != nil {
		t.Fatal(err)
	}
	return Parse([]byte(file), reg)
}

// JRN-CONFIGURE-SITE-001.C8, REQ-CHANGE-CONFIRMATION-001.C1: a
// load's stated response time and resolution, slower or faster and coarser or
// finer than declared, replace the declared ones in the decision core's
// configuration; a load that states neither keeps the declared ones.
func TestStatedResponseTimeAndResolutionReachCore(t *testing.T) {
	declared := accepted(t, validFile).CoreConfig(0, nominal, t0).Control
	if declared.ResponseTime != device.Charger.ResponseTime || declared.StepW != 0.5*230 {
		t.Fatalf("an unstated load: response time %v, step %g W; want the declared %v and %g W",
			declared.ResponseTime, declared.StepW, device.Charger.ResponseTime, 0.5*230)
	}
	for _, c := range []struct {
		name, lines string
		resp        time.Duration
		stepW       float64
	}{
		{"faster and finer", "    response_time: 3s\n    resolution_a: 0.1\n", 3 * time.Second, 0.1 * 230},
		{"slower and coarser", "    response_time: 25s\n    resolution_a: 1\n", 25 * time.Second, 230},
		{"response time alone", "    response_time: 4s\n", 4 * time.Second, 0.5 * 230},
		{"resolution alone", "    resolution_a: 0.25\n", device.Charger.ResponseTime, 0.25 * 230},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := accepted(t, loadKeysFile(t, c.lines))
			got := in.CoreConfig(0, nominal, t0).Control
			if got.ResponseTime != c.resp || got.StepW != c.stepW {
				t.Errorf("response time %v, step %g W; want %v and %g W", got.ResponseTime, got.StepW, c.resp, c.stepW)
			}
			if l := in.Load(0); l.Declaration.ResponseTime != device.Charger.ResponseTime || l.Declaration.Resolution != 0.5 {
				t.Errorf("the declaration was changed: %v, %v", l.Declaration.ResponseTime, l.Declaration.Resolution)
			}
		})
	}
}

// JRN-CONFIGURE-SITE-001.C8: commands are rounded down in
// the stated resolution, and a step is a multiple of it.
func TestStatedResolutionRoundsCommandsAndBoundsStep(t *testing.T) {
	in := accepted(t, loadKeysFile(t, "    resolution_a: 1\n"))
	if got := in.DeviceLevel(0, 7.6*230, 0, nominal, t0); got != 7 {
		t.Errorf("7.6 A rounded to %g A in a 1 A resolution, want 7", got)
	}
	if got := accepted(t, loadKeysFile(t, "    resolution_a: 1\n    step_a: 2\n")).CoreConfig(0, nominal, t0).Control.StepW; got != 2*230 {
		t.Errorf("step %g W, want a 2 A step", got)
	}
	// 1.5 A is a multiple of the declared 0.5 A resolution but not of the
	// stated 1 A.
	refused(t, loadKeysFile(t, "    resolution_a: 1\n    step_a: 1.5\n"), [2]string{"loads[0].step_a", "whole multiple of the load's resolution, 1 A"})
	// A step finer than the declared resolution is a multiple of a finer stated one.
	accepted(t, loadKeysFile(t, "    resolution_a: 0.1\n    step_a: 0.3\n"))

	h, rep := parseHeater(t, heaterFile(t, "    resolution_w: 50\n"))
	if len(rep) > 0 {
		t.Fatalf("refused:\n%s", rep.Error())
	}
	if got := h.DeviceLevel(0, 1275, 0, nominal, t0); got != 1250 {
		t.Errorf("1275 W rounded to %g W in a 50 W resolution, want 1250", got)
	}
}

// JRN-CONFIGURE-SITE-001.C8: a zero, negative or malformed
// value, or one in the wrong unit, is refused with the key named.
func TestStatedCharacteristicsRefusedNamingKey(t *testing.T) {
	for _, c := range []struct{ lines, path string }{
		{"    response_time: 0s\n", "loads[0].response_time"},
		{"    response_time: -3s\n", "loads[0].response_time"},
		{"    response_time: soon\n", "loads[0].response_time"},
		{"    response_time: 5\n", "loads[0].response_time"},
		{"    resolution_a: 0\n", "loads[0].resolution_a"},
		{"    resolution_a: -0.5\n", "loads[0].resolution_a"},
		{"    resolution_a: fine\n", "loads[0].resolution_a"},
		{"    resolution_w: 50\n", "loads[0].resolution_w"},
	} {
		refused(t, loadKeysFile(t, c.lines), [2]string{c.path, ""})
	}
	rep := refused(t, loadKeysFile(t, "    resolution_w: 50\n"), [2]string{"loads[0].resolution_w", "state the resolution as resolution_a"})
	if len(rep) != 1 {
		t.Errorf("a resolution of the wrong unit gave %d problems, want one:\n%s", len(rep), Report(rep).Error())
	}
	_, rep = parseHeater(t, heaterFile(t, "    resolution_a: 0.5\n"))
	if len(rep) != 1 || rep[0].Path != "loads[0].resolution_a" || !strings.Contains(rep[0].Message, "resolution_w") {
		t.Errorf("an amp resolution on a watts load: want one problem naming loads[0].resolution_a and resolution_w:\n%s", Report(rep).Error())
	}
}

// JRN-CONFIGURE-SITE-001.C8: the fail-safe time is judged
// against the stated response time plus the report interval.
func TestFailSafeTimeJudgedAgainstStatedResponseTime(t *testing.T) {
	// The declared 10 s plus the 10 s report interval refuses 15 s; a stated 2 s
	// accepts it, and a stated 30 s refuses a fail-safe time up to 40 s.
	refused(t, loadKeysFile(t, "    fail_safe_after: 15s\n"), [2]string{"loads[0].fail_safe_after", "response time 10s"})
	accepted(t, loadKeysFile(t, "    fail_safe_after: 15s\n    response_time: 2s\n"))
	refused(t, loadKeysFile(t, "    fail_safe_after: 35s\n    response_time: 30s\n"), [2]string{"loads[0].fail_safe_after", "response time 30s"})
	refused(t, loadKeysFile(t, "    fail_safe_after: 40s\n    response_time: 30s\n"), [2]string{"loads[0].fail_safe_after", "response time 30s"})
	accepted(t, loadKeysFile(t, "    fail_safe_after: 41s\n    response_time: 30s\n"))
}

// JRN-CONFIGURE-SITE-001.C8, DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES: a floor above the declared
// minimum, within the hard limit and on the step, is the floor control uses; one
// below the declared minimum, above the hard limit or off the step is refused.
func TestRaisedFloor(t *testing.T) {
	in := accepted(t, loadKeysFile(t, "    floor_a: 8\n"))
	c := in.CoreConfig(0, nominal, t0)
	if c.Load.FloorW != 8*230 {
		t.Errorf("floor %g W, want 8 A at 230 V", c.Load.FloorW)
	}
	if c.Control.MaxW != 20*230 {
		t.Errorf("a raised floor moved the most to %g W", c.Control.MaxW)
	}
	if got := accepted(t, validFile).CoreConfig(0, nominal, t0).Load.FloorW; got != 6*230 {
		t.Errorf("an unstated floor is %g W, want the declared 6 A", got)
	}
	// The floor is on the load's step: 8 is on a 2 A step, 7 is not.
	accepted(t, loadKeysFile(t, "    resolution_a: 1\n    step_a: 2\n    floor_a: 8\n"))
	refused(t, loadKeysFile(t, "    resolution_a: 1\n    step_a: 2\n    floor_a: 7\n"), [2]string{"loads[0].floor_a", "off the load's step"})
	refused(t, loadKeysFile(t, "    floor_a: 5.5\n"), [2]string{"loads[0].floor_a", "below the lowest"})
	refused(t, loadKeysFile(t, "    floor_a: 21\n"), [2]string{"loads[0].floor_a", "above the load's hard limit"})
	refused(t, loadKeysFile(t, "    floor_a: 6.25\n"), [2]string{"loads[0].floor_a", "off the load's step"})
	refused(t, loadKeysFile(t, "    floor_a: 0\n"), [2]string{"loads[0].floor_a", "out of range"})
	refused(t, loadKeysFile(t, "    floor_w: 1500\n"), [2]string{"loads[0].floor_w", "state the floor as floor_a"})
	accepted(t, loadKeysFile(t, "    floor_a: 20\n"))

	h, rep := parseHeater(t, heaterFile(t, "    floor_w: 1500\n"))
	if len(rep) > 0 {
		t.Fatalf("refused:\n%s", rep.Error())
	}
	if got := h.CoreConfig(0, nominal, t0).Load.FloorW; got != 1500 {
		t.Errorf("a watts load's floor %g W, want 1500", got)
	}
	for _, f := range []struct{ lines, why string }{
		{"    floor_w: 900\n", "below the lowest"},
		{"    floor_w: 1550\n", "off the load's step"},
		{"    floor_w: 4300\n", "above the load's hard limit"},
		{"    floor_a: 8\n", "state the floor as floor_w"},
	} {
		_, rep := parseHeater(t, heaterFile(t, f.lines))
		if len(rep) == 0 || !strings.Contains(rep.Error(), f.why) {
			t.Errorf("%q: want a problem saying %q, got:\n%s", f.lines, f.why, rep.Error())
		}
	}
}

// JRN-CONFIGURE-SITE-001.C8, DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES: a raised floor is judged where
// a load could never run: a floor above the site's hard limit is refused.
func TestRaisedFloorAboveSiteLimitRefused(t *testing.T) {
	refused(t, loadKeysFile(t, "    floor_a: 20\n", "  hard_limit_a: 40\n", "  hard_limit_a: 12\n"),
		[2]string{"site.hard_limit_a", "below the device type's lowest running current, 20 A"})
}

// REQ-DEVICE-DECLARATION-001.C3: a single-phase load with a
// hard limit above the old 32 A ceiling is accepted and commanded up to its limit;
// one above the standard's ceiling is refused naming it.
func TestLargeSinglePhaseLoadAccepted(t *testing.T) {
	file := edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 63\n", "  hard_limit_a: 40\n", "  hard_limit_a: 80\n")
	if got := accepted(t, file).CoreConfig(0, nominal, t0).Control.MaxW; got != 63*230 {
		t.Errorf("most %g W, want 63 A at 230 V", got)
	}
	refused(t, edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 81\n", "  hard_limit_a: 40\n", "  hard_limit_a: 90\n"),
		[2]string{"loads[0].hard_limit_a", "can draw at most 80 A"})
}

// REQ-DEVICE-DECLARATION-001.C3: a load whose hard limit is exactly the
// standard's own ceiling of 80 A is accepted and commanded up to it, the one
// amp above is refused naming the ceiling, and a floor exactly at the
// standard's lowest current of 6 A is accepted where one under it is refused
// naming the lowest: no installation's device is refused a range the standard
// allows.
func TestStandardsRangeEdgesThroughTheConfiguration(t *testing.T) {
	const site = "  hard_limit_a: 40\n"
	const load = "    hard_limit_a: 20\n"
	at := accepted(t, edit(t, load, "    hard_limit_a: 80\n", site, "  hard_limit_a: 90\n"))
	if got := at.CoreConfig(0, nominal, t0).Control.MaxW; got != 80*230 {
		t.Errorf("most %g W, want 80 A at 230 V", got)
	}
	refused(t, edit(t, load, "    hard_limit_a: 80.5\n", site, "  hard_limit_a: 90\n"),
		[2]string{"loads[0].hard_limit_a", "can draw at most 80 A"})
	if l := accepted(t, loadKeysFile(t, "    floor_a: 6\n")).Load(0); l.Floor != 6 {
		t.Errorf("a floor stated at the standard's 6 A is read as %g A", l.Floor)
	}
	refused(t, loadKeysFile(t, "    floor_a: 5.5\n"), [2]string{"loads[0].floor_a", "below the lowest"})
}

// JRN-CONFIGURE-SITE-001.C8: a stated response time, resolution or floor is
// read once into the load; the installation's copies carry the effective values.
func TestEffectiveCharacteristicsOnLoad(t *testing.T) {
	l := accepted(t, loadKeysFile(t, "    response_time: 4s\n    resolution_a: 0.25\n    floor_a: 7\n")).Load(0)
	if l.ResponseTime != 4*time.Second || l.Resolution != 0.25 || l.Floor != 7 {
		t.Errorf("effective %v, %g, %g; want 4s, 0.25, 7", l.ResponseTime, l.Resolution, l.Floor)
	}
	l = accepted(t, validFile).Load(0)
	if l.ResponseTime != device.Charger.ResponseTime || l.Resolution != device.Charger.Resolution || l.Floor != device.Charger.Min {
		t.Errorf("unstated effective %v, %g, %g; want the declared ones", l.ResponseTime, l.Resolution, l.Floor)
	}
}

// DEC-ONE-SIMULATED-SITE: the simulated site's meter read
// interval is set by the file's simulation section, 5 s where it is not, and a
// value that is not positive is refused naming it.
func TestSimulationMeterInterval(t *testing.T) {
	if got := accepted(t, validFile).Simulation().MeterInterval; got != 5*time.Second {
		t.Errorf("default interval %v, want 5s", got)
	}
	if got := accepted(t, validFile+"simulation:\n  meter_interval: 750ms\n").Simulation().MeterInterval; got != 750*time.Millisecond {
		t.Errorf("interval %v, want 750ms", got)
	}
	for _, v := range []string{"0s", "-2s", "often", "5"} {
		refused(t, validFile+"simulation:\n  meter_interval: "+v+"\n", [2]string{"simulation.meter_interval", ""})
	}
	refused(t, validFile+"simulation:\n  meter: 1s\n", [2]string{"simulation.meter", "unknown item"})
}

// JRN-CONFIGURE-SITE-001.C8, DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES: control never commands a load
// below its raised floor: on surplus that would sustain the declared floor but
// not the raised one the load stays off, and once it runs no command is between
// off and the raised floor.
func TestControlNeverCommandsBelowRaisedFloor(t *testing.T) {
	run := func(t *testing.T, in *Installation, surplus []float64) (commands []float64) {
		l := coretest.NewLoop(t, in.CoreConfig(0, nominal, t0))
		for _, w := range surplus {
			l.SurplusW = w
			for range int(8 * time.Minute / (5 * time.Second)) {
				commands = append(commands, l.Tick().Command.W())
			}
		}
		return commands
	}
	// 1700 W of surplus sustains the declared 6 A floor (1380 W) but not 8 A (1840 W).
	declared := run(t, accepted(t, validFile), []float64{1700})
	if slices.Max(declared) != 1380 {
		t.Fatalf("setup: with the declared floor the load never ran at it: highest command %g W", slices.Max(declared))
	}
	raised := run(t, accepted(t, loadKeysFile(t, "    floor_a: 8\n")), []float64{1700, 4000, 1700, 0})
	started := false
	for i, w := range raised {
		if w > 0 && w < 8*230 {
			t.Fatalf("tick %d commanded %g W, below the raised floor of 1840 W", i, w)
		}
		started = started || w >= 8*230
	}
	if !started {
		t.Error("on 4000 W of surplus the load never started")
	}
	if slices.Max(raised[:96]) != 0 {
		t.Errorf("on 1700 W of surplus the load with a raised floor ran at %g W", slices.Max(raised[:96]))
	}
}

// REQ-CHARGE-LEVEL-TARGET-001.C1, REQ-ONE-OFF-LIFETIME-001.C1: a load's
// capacity and efficiency and the session absence reach the decision core's
// configuration; unset, the efficiency counts as one and the absence is the
// predecessor's 30 seconds; a capacity or efficiency out of range is refused.
func TestCapacityEfficiencyAndSessionAbsenceReachTheCore(t *testing.T) {
	c := accepted(t, validFile).CoreConfig(0, nominal, t0)
	if c.Load.CapacityWh != 0 || c.Load.Efficiency != 0 || c.SessionAbsence != 30*time.Second {
		t.Errorf("unset: capacity %v, efficiency %v, absence %v", c.Load.CapacityWh, c.Load.Efficiency, c.SessionAbsence)
	}
	in := accepted(t, loadKeysFile(t, "    capacity_kwh: 60\n    efficiency: 0.9\n"))
	c = in.CoreConfig(0, nominal, t0)
	if c.Load.CapacityWh != 60000 || c.Load.Efficiency != 0.9 {
		t.Errorf("capacity %v Wh, efficiency %v", c.Load.CapacityWh, c.Load.Efficiency)
	}
	if wh, err := (request.Level{Start: 0, Goal: 90}).NeededWh(c.Load.Conversion()); err != nil || wh < 59999.9 || wh > 60000.1 {
		t.Errorf("a level converted at the configured values: %v Wh, %v", wh, err)
	}
	for _, c := range []struct{ lines, path string }{
		{"    capacity_kwh: 0\n", "loads[0].capacity_kwh"},
		{"    capacity_kwh: -5\n", "loads[0].capacity_kwh"},
		{"    capacity_kwh: big\n", "loads[0].capacity_kwh"},
		{"    efficiency: 0\n", "loads[0].efficiency"},
		{"    efficiency: 1.01\n", "loads[0].efficiency"},
	} {
		refused(t, loadKeysFile(t, c.lines), [2]string{c.path, ""})
	}
	accepted(t, loadKeysFile(t, "    efficiency: 1\n"))
	abs := accepted(t, edit(t, "tuning:\n", "tuning:\n  session_absence: 45s\n"))
	if got := abs.CoreConfig(0, nominal, t0).SessionAbsence; got != 45*time.Second {
		t.Errorf("a configured absence: %v", got)
	}
	accepted(t, edit(t, "tuning:\n", "tuning:\n  session_absence: 0s\n")) // zero ends a session at once
}
