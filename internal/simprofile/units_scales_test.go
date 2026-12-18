package simprofile_test

import (
	"math"
	"testing"

	"github.com/Resident-X/solcharge/internal/commission"
)

// ampsKwProfile edits the continuous fixture into a device commanded in amps
// with a command scale other than one, whose draw is published in kilowatts
// in a nested field: 6 A to 25 A in whole amps.
var ampsKwProfile = [][3]string{
	{"cont.yaml", "  unit: W\n  min: 1000\n  max: 5000\n  resolution: 100\n", "  unit: A\n  min: 6\n  max: 25\n  resolution: 1\n"},
	{"cont.yaml", "    max_level: 1000\n", "    max_level: 6\n"},
	{"cont.yaml", "    topic: power\n    field: p\n    unit: W\n", "    topic: power\n    field: reading.kw\n    unit: kW\n"},
	{"cont.yaml", "    field: level\n    scale: 1\n", "    field: amps\n    scale: 0.1\n"},
}

// REQ-DEVICE-SIMULATOR-001.C3: a simulated device driven by a profile with
// commands in amps, a command scale other than one, a draw in kilowatts and a
// nested dotted field passes the real check, and the site's grid change at each
// step equals the commanded amps times nominal volts.
func TestADeviceInAmpsWithAScaleAndKilowattsPassesItsCheck(t *testing.T) {
	r := newRig(t, ampsKwProfile...)
	rec := r.check("wa")
	if !rec.Passed {
		t.Fatalf("a device behaving as its profile declares failed: %v\n%s", kinds(rec), commission.Report("wa", rec, "site.yaml"))
	}
	compared := 0
	for i, s := range rec.Steps {
		if s.CommandedW <= 0 {
			continue
		}
		if amps := s.CommandedW / 230; amps != math.Trunc(amps) {
			t.Errorf("step %d: %v W is not a whole number of amps at 230 V", i+1, s.CommandedW)
		}
		if !s.SiteCompared || !s.SiteAgrees {
			t.Errorf("step %d: the site's grid change %.0f W is not compared to, or does not agree with, the device's %.0f W", i+1, s.SiteChangeW, s.LoadChangeW)
		}
		// the grid change is whole amps at nominal volts, and the first step,
		// from nothing, is the commanded amps times nominal volts exactly
		if k := s.SiteChangeW / 230; math.Abs(k-math.Round(k)) > 1e-6 {
			t.Errorf("step %d: the site's grid change %.1f W is not a whole number of amps at 230 V", i+1, s.SiteChangeW)
		}
		if compared == 0 && math.Abs(s.SiteChangeW-s.CommandedW) > 1 {
			t.Errorf("step %d: from off, the site's grid change is %.0f W, want the commanded %v A times 230 V = %.0f W", i+1, s.SiteChangeW, s.CommandedW/230, s.CommandedW)
		}
		compared++
	}
	if compared == 0 {
		t.Fatal("the check commanded no step above zero: nothing was compared")
	}
}

// REQ-DEVICE-SIMULATOR-001.C3: near miss. The same system run against a
// simulated device whose command scale differs from the profile's declaration
// has the disagreement reported by the check, not passed. A simulator driven by
// the very profile the system uses cannot show it, so the fleet is started from
// a copy that differs only in command scale.
func TestADeviceWhoseCommandScaleDiffersFromTheProfileIsReported(t *testing.T) {
	r := newRigSimulated(t, nil, [][3]string{{"cont.yaml", "    scale: 1\n", "    scale: 0.1\n"}},
		append(append([][3]string(nil), ampsKwProfile...), [3]string{"cont.yaml", "    scale: 0.1\n", "    scale: 1\n"})...)
	rec := r.check("wa")
	if rec.Passed {
		t.Fatalf("a device whose command scale differs from its profile passed the check\n%s", commission.Report("wa", rec, "site.yaml"))
	}
	if len(rec.Findings) == 0 {
		t.Fatal("the check failed with no finding naming the disagreement")
	}
	if !has(rec, commission.KindCoarseResolution) && !has(rec, commission.KindNoReading) {
		t.Errorf("the disagreement is not reported as a load that does not follow its command: %v\n%s", kinds(rec), commission.Report("wa", rec, "site.yaml"))
	}
}
