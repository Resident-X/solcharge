package config

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/demand"
)

const standingFile = `standing_policy:
  demands:
    - name: daytime solar
      load: car
      days: [mon, tue, wed, thu, fri]
      from: "10:00"
      until: "15:00"
    - name: overnight minimum
      load: car
      days: [fri]
      from: "22:00"
      until: "06:00"
      minimum_power_w: 1500
      target_kwh: 2
  forced_runs:
    - name: free power
      load: car
      days: [sat, sun]
      from: "11:00"
      until: "14:00"
      power_w: 3000
      bound: duration
      duration: 1h
  priority:
    - {load: car, demand: overnight minimum}
    - {load: car, demand: daytime solar}
    - {load: car, demand: free power}
`

// REQ-DEMAND-WINDOWS-001.C1: the standing
// policy carries each demand's windows, rank and allowance and each scheduled
// forced run with its power and bound, read in the order the file lists them.
func TestStandingPolicyReadsDemandsAndForcedRuns(t *testing.T) {
	in := accepted(t, validFile+standingFile)
	got := in.Policy().DemandsOf("car")
	if len(got) != 3 {
		t.Fatalf("read %d entries, want 3: %+v", len(got), got)
	}
	d := got[1]
	if d.Name != "overnight minimum" || d.Kind != demand.KindDemand || d.Rank != 1 || d.MinW != 1500 || d.TargetWh != 2000 ||
		len(d.Schedule.Days) != 1 || d.Schedule.Days[0] != time.Friday || d.Schedule.Start.String() != "22:00" || d.Schedule.End.String() != "06:00" {
		t.Errorf("a demand read as %+v", d)
	}
	r := got[2]
	if r.Kind != demand.KindRun || r.PowerW != 3000 || r.Bound != demand.BoundDuration || r.Duration != time.Hour || r.Rank != 3 {
		t.Errorf("a forced run read as %+v", r)
	}
	if got[0].MinW != 0 || got[0].TargetWh != 0 {
		t.Errorf("a surplus-only demand read as %+v", got[0])
	}
	if n := len(accepted(t, validFile).Policy().DemandsOf("car")); n != 0 {
		t.Errorf("a file with no standing policy has %d entries", n)
	}
}

// REQ-DEMAND-WINDOWS-001.C1: a configuration with an unknown or
// out-of-range entry is refused with the entry named; the power limits are the
// load's (a 20 A load at 230 V runs from 1380 W to 4600 W), the target is above
// zero and within the bound, and names are unique.
func TestStandingPolicyRefusals(t *testing.T) {
	one := func(extra string) string {
		return validFile + "standing_policy:\n  demands:\n    - name: a\n      load: car\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n" + extra
	}
	run := func(extra string) string {
		return validFile + "standing_policy:\n  forced_runs:\n    - name: r\n      load: car\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n" + extra
	}
	cases := []struct {
		name, file, path, want string
	}{
		{"unknown key", one("      colour: red\n"), "standing_policy.demands[0].colour", "unknown item"},
		{"unknown load", validFile + "standing_policy:\n  demands:\n    - name: a\n      load: boiler\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n", "standing_policy.demands[0].load", `"boiler" is not a load`},
		{"no days", one("")[:0] + validFile + "standing_policy:\n  demands:\n    - name: a\n      load: car\n      from: \"09:00\"\n      until: \"17:00\"\n", "standing_policy.demands[0].days", "missing"},
		{"bad day", one("")[:0] + validFile + "standing_policy:\n  demands:\n    - name: a\n      load: car\n      days: [monday]\n      from: \"09:00\"\n      until: \"17:00\"\n", "standing_policy.demands[0].days", `day "monday"`},
		{"bad time", one("")[:0] + validFile + "standing_policy:\n  demands:\n    - name: a\n      load: car\n      days: [mon]\n      from: \"9:00\"\n      until: \"17:00\"\n", "standing_policy.demands[0].from", "want hh:mm"},
		{"hour 24", one("")[:0] + validFile + "standing_policy:\n  demands:\n    - name: a\n      load: car\n      days: [mon]\n      from: \"24:00\"\n      until: \"17:00\"\n", "standing_policy.demands[0].from", "want hh:mm"},
		{"target zero", one("      target_kwh: 0\n"), "standing_policy.demands[0].target_kwh", "out of range"},
		{"target over the bound", one("      target_kwh: 101\n"), "standing_policy.demands[0]", "target"},
		{"minimum below the floor", one("      minimum_power_w: 1000\n"), "standing_policy.demands[0]", "outside the load's limits"},
		{"minimum above the load", one("      minimum_power_w: 5000\n"), "standing_policy.demands[0]", "outside the load's limits"},
		{"run power below the floor", run("      power_w: 1000\n"), "standing_policy.forced_runs[0]", "outside the load's limits"},
		{"run power above the load", run("      power_w: 4700\n"), "standing_policy.forced_runs[0]", "outside the load's limits"},
		{"run with no power", run(""), "standing_policy.forced_runs[0].power_w", "missing"},
		{"duration bound with no duration", run("      power_w: 3000\n      bound: duration\n"), "standing_policy.forced_runs[0].duration", "missing"},
		{"energy bound with no energy", run("      power_w: 3000\n      bound: energy\n"), "standing_policy.forced_runs[0].energy_kwh", "missing"},
		{"duration without its bound", run("      power_w: 3000\n      duration: 1h\n"), "standing_policy.forced_runs[0].duration", "only a run bounded by duration"},
		{"unknown bound", run("      power_w: 3000\n      bound: forever\n"), "standing_policy.forced_runs[0].bound", "not allowed"},
		{"demand missing from the list", one("") + "  priority: []\n", "standing_policy.priority", `"a" of "car" is not listed`},
		{"duplicate name", one("") + "    - name: a\n      load: car\n      days: [tue]\n      from: \"09:00\"\n      until: \"17:00\"\n", "standing_policy.demands", "used twice"},
		{"unlisted demand", one("") + "  priority:\n    - {load: car, demand: other}\n", "standing_policy.priority[0]", `no demand or forced run called "other"`},
		{"listed twice", one("") + "  priority:\n    - {load: car, demand: a}\n    - {load: car, demand: a}\n", "standing_policy.priority[1]", "listed twice"},
		{"weight outside a group", one("") + "  priority:\n    - {load: car, demand: a, weight: 2}\n", "standing_policy.priority[0].weight", "member of a share group"},
		{"weight zero", one("") + "  priority:\n    - group:\n        - {load: car, demand: a, weight: 0}\n        - {load: car, demand: b}\n", "standing_policy.priority[0].group[0].weight", "out of range"},
		{"group of one", one("") + "  priority:\n    - group:\n        - {load: car, demand: a}\n", "standing_policy.priority[0].group", "at least two"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { refused(t, c.file, [2]string{c.path, c.want}) })
	}
	// The boundaries are accepted: the load's floor and its most, and a
	// target at the bound.
	accepted(t, one("      minimum_power_w: 1380\n      target_kwh: 100\n"))
	accepted(t, run("      power_w: 4600\n"))
}

// REQ-DEMAND-WINDOWS-001.C1, DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET:
// the most energy a target or an energy bound may be is the configured
// max_target_kwh, and 100 kWh where it is unset; the bound itself is accepted,
// anything above it is refused, and a bound that is not above zero or not a
// number is refused naming the key.
func TestStandingPolicyMaxTargetKWh(t *testing.T) {
	file := func(bound, target string) string {
		head := "standing_policy:\n"
		if bound != "" {
			head += "  max_target_kwh: " + bound + "\n"
		}
		s := strings.Replace(standingFile, "standing_policy:\n", head, 1)
		return validFile + strings.Replace(s, "target_kwh: 2", "target_kwh: "+target, 1)
	}
	energyRun := func(bound, energy string) string {
		head := "standing_policy:\n"
		if bound != "" {
			head += "  max_target_kwh: " + bound + "\n"
		}
		return validFile + head + "  forced_runs:\n    - name: e\n      load: car\n      days: [sat]\n      from: \"11:00\"\n      until: \"14:00\"\n      power_w: 3000\n      bound: energy\n      energy_kwh: " + energy + "\n"
	}
	// Unset: the default of 100 kWh.
	accepted(t, file("", "100"))
	refused(t, file("", "100.5"), [2]string{"standing_policy.demands[1]", "outside 0 to 100 kWh"})
	// Set: the configured bound, in both a target and an energy bound.
	if got := accepted(t, file("30", "30")).Policy().MaxTargetKWh; got != 30 {
		t.Errorf("the bound read as %v, want 30", got)
	}
	accepted(t, file("30", "29.9"))
	refused(t, file("30", "30.1"), [2]string{"standing_policy.demands[1]", "outside 0 to 30 kWh"})
	accepted(t, file("250", "200"))
	accepted(t, energyRun("30", "30"))
	refused(t, energyRun("30", "30.1"), [2]string{"standing_policy.forced_runs[0]", "outside 0 to 30 kWh"})
	refused(t, energyRun("", "100.5"), [2]string{"standing_policy.forced_runs[0]", "outside 0 to 100 kWh"})
	// A bound that is zero, negative or not a number is refused.
	for _, bad := range []string{"0", "-5", "lots", `"30"`} {
		refused(t, file(bad, "2"), [2]string{"standing_policy.max_target_kwh", ""})
	}
}

// DEF-DEMAND, DEF-LATEST-START: a standing demand carries a deadline, a time of
// day after its window's start and no later than its end, and needs a target;
// one with no target or outside its window is refused with the entry named.
func TestStandingDeadlineIsReadAndRefusedOutsideItsWindowOrWithNoTarget(t *testing.T) {
	one := func(extra string) string {
		return validFile + "standing_policy:\n  demands:\n    - name: a\n      load: car\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n" + extra
	}
	in := accepted(t, one("      target_kwh: 5\n      deadline: \"16:30\"\n"))
	d := in.Policy().DemandsOf("car")[0]
	if !d.HasDeadline || d.Deadline.String() != "16:30" || d.TargetWh != 5000 {
		t.Errorf("a deadline read as %+v", d)
	}
	if got := accepted(t, one("      target_kwh: 5\n")).Policy().DemandsOf("car")[0]; got.HasDeadline {
		t.Errorf("a demand with no deadline reads %+v", got)
	}
	accepted(t, one("      target_kwh: 5\n      deadline: \"17:00\"\n")) // the window's end
	accepted(t, one("      target_kwh: 5\n      deadline: \"09:01\"\n")) // a minute after its start
	cases := []struct {
		name, file, path, want string
	}{
		{"no target", one("      deadline: \"16:00\"\n"), "standing_policy.demands[0]", "needs a target"},
		{"after the end", one("      target_kwh: 5\n      deadline: \"17:01\"\n"), "standing_policy.demands[0]", "outside the window"},
		{"at the start", one("      target_kwh: 5\n      deadline: \"09:00\"\n"), "standing_policy.demands[0]", "outside the window"},
		{"before the start", one("      target_kwh: 5\n      deadline: \"08:00\"\n"), "standing_policy.demands[0]", "outside the window"},
		{"not a time", one("      target_kwh: 5\n      deadline: \"tea\"\n"), "standing_policy.demands[0].deadline", "want hh:mm"},
		{"on a forced run", validFile + "standing_policy:\n  forced_runs:\n    - name: r\n      load: car\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n      power_w: 3000\n      deadline: \"12:00\"\n", "standing_policy.forced_runs[0].deadline", "unknown item"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { refused(t, c.file, [2]string{c.path, c.want}) })
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, REQ-TIME-TO-TARGET-001.C1: the margin, the runs a load needs before its own
// rate is used, the shortest run that counts and each load's cautious rate are
// configured values read strictly: a refused value names its place, and the
// cautious rate left out is the load's lowest running power.
func TestDeadlineTuningAndCautiousRateAreConfigured(t *testing.T) {
	in := accepted(t, validFile)
	tu := in.Tuning()
	if tu.DeadlineMargin != 15*time.Minute || tu.DeadlineRuns != 3 || tu.DeadlineMinRun != 5*time.Minute || tu.DeadlineRecordLen != 20 {
		t.Errorf("the defaults are %+v", tu)
	}
	got := accepted(t, edit(t, "tuning:\n", "tuning:\n  deadline_margin: 0s\n  deadline_runs: 5\n")).Tuning()
	if got.DeadlineMargin != 0 || got.DeadlineRuns != 5 {
		t.Errorf("configured values read as %+v, want no margin and 5 runs", got)
	}
	refused(t, edit(t, "tuning:\n", "tuning:\n  deadline_runs: 0\n"), [2]string{"tuning.deadline_runs", ""})
	refused(t, edit(t, "tuning:\n", "tuning:\n  deadline_margin: -5m\n"), [2]string{"tuning.deadline_margin", ""})
	cfg := in.CoreConfig(0, nominal, t0)
	if cfg.Deadline.DefaultRateW != cfg.Load.FloorW || cfg.Deadline.Margin != 15*time.Minute || cfg.Deadline.Runs != 3 {
		t.Errorf("a load's deadline configuration %+v, want the cautious rate at its floor %v W", cfg.Deadline, cfg.Load.FloorW)
	}
	set := accepted(t, edit(t, "    charge_point_id:", "    cautious_rate_w: 3200\n    charge_point_id:")).CoreConfig(0, nominal, t0)
	if set.Deadline.DefaultRateW != 3200 {
		t.Errorf("a cautious rate set reads %v W, want 3200", set.Deadline.DefaultRateW)
	}
	refused(t, edit(t, "    charge_point_id:", "    cautious_rate_w: -1\n    charge_point_id:"), [2]string{"loads[0].cautious_rate_w", ""})
}

// REQ-HA-REQUEST-ANSWER-001.C1, JRN-OVERRIDE-001.C4: the standing policy's
// bounds on one-off requests are read as written, so a stop or a forced run
// that is switched off is read as off and one left out as unconstrained; a
// load listed twice, or one the file does not have, is refused naming it.
func TestOneOffBoundsReadFalseAndRefuseDuplicateAndUnknownLoads(t *testing.T) {
	file := func(entries string) string {
		return validFile + "standing_policy:\n  one_off_requests:\n" + entries
	}
	p := accepted(t, file("    - load: car\n      forced_runs_allowed: false\n      stops_allowed: false\n      forced_run_max_w: 3000\n")).Policy().OneOffOf("car")
	if p.ForcedRunsAllowed() || p.StopsAllowed() || !p.ForcedRunsSet || !p.StopsSet || p.MaxForcedRunW != 3000 {
		t.Errorf("false values read as %+v, want neither forced runs nor stops allowed", p)
	}
	p = accepted(t, file("    - load: car\n      forced_runs_allowed: true\n      stops_allowed: true\n")).Policy().OneOffOf("car")
	if !p.ForcedRunsAllowed() || !p.StopsAllowed() {
		t.Errorf("true values read as %+v, want both allowed", p)
	}
	p = accepted(t, file("    - load: car\n      forced_run_max_w: 3000\n")).Policy().OneOffOf("car")
	if !p.ForcedRunsAllowed() || !p.StopsAllowed() || p.ForcedRunsSet || p.StopsSet {
		t.Errorf("left-out settings read as %+v, want both allowed and unset", p)
	}
	refused(t, file("    - load: car\n    - load: car\n"), [2]string{"standing_policy.one_off_requests[1].load", "listed more than once"})
	refused(t, file("    - load: boiler\n"), [2]string{"standing_policy.one_off_requests[0].load", `"boiler" is not a load`})
}

// REQ-HA-REQUEST-ANSWER-001.C1, REQ-CONFIG-REFUSED-001.C4: a one-off bound on a
// forced run's power must be above zero: zero, a negative and a value that is
// not a number are refused naming the key; a value just above zero and a
// whole value are accepted as written.
func TestOneOffForcedRunMaxMustBeAboveZero(t *testing.T) {
	file := func(w string) string {
		return validFile + "standing_policy:\n  one_off_requests:\n    - load: car\n      forced_run_max_w: " + w + "\n"
	}
	for _, c := range []struct {
		w    string
		want float64
	}{{"0.5", 0.5}, {"3000", 3000}} {
		if got := accepted(t, file(c.w)).Policy().OneOffOf("car").MaxForcedRunW; got != c.want {
			t.Errorf("forced_run_max_w %s read as %v", c.w, got)
		}
	}
	for _, bad := range []string{"0", "-1", "-0.5", "fast", `"3000"`} {
		refused(t, file(bad), [2]string{"standing_policy.one_off_requests[0].forced_run_max_w", ""})
	}
}

// JRN-SET-POLICY-001.C2: a configuration file with a fault elsewhere and a
// valid demand names that fault alone: the demand is judged against its load's
// limits and refused by none of it.
func TestAFaultElsewhereInTheFileAddsNoFalseStandingProblem(t *testing.T) {
	valid := `standing_policy:
  max_target_kwh: 200
  demands:
    - name: charge
      load: car
      days: [mon]
      from: "00:00"
      until: "00:00"
      minimum_power_w: 2000
      target_kwh: 150
`
	if _, rep := parse(t, validFile+valid); len(rep) > 0 {
		t.Fatalf("the fixture is refused:\n%s", rep.Error())
	}
	for _, c := range []struct{ name, file, path string }{
		{"the listen address", edit(t, `listen: ":8887"`, `listen: 5`) + valid, "ocpp.listen"},
		{"the site's hard limit", edit(t, "  hard_limit_a: 40\n", "  hard_limit_a: -1\n") + valid, "site.hard_limit_a"},
		{"the load's hard limit", edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: x\n") + valid, "loads[0].hard_limit_a"},
		{"a floor above the hard limit", edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 20\n    floor_a: 30\n") + valid, "loads[0].floor_a"},
		{"the largest target", validFile + strings.Replace(valid, "max_target_kwh: 200", "max_target_kwh: x", 1), "standing_policy.max_target_kwh"},
	} {
		_, rep := parse(t, c.file)
		if len(rep) != 1 || rep[0].Path != c.path {
			t.Errorf("%s: want the one problem at %s, got:\n%s", c.name, c.path, rep.Error())
		}
	}
}
