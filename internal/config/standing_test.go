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
