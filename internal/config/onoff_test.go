package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/device"
)

// discreteHeater is a discrete device type with a 2000 W on draw, commanded in
// watts, on the charger's other declarations.
func discreteHeater() device.Declaration {
	d := wattHeater()
	d.Type, d.Shape = "onoff-heater", device.Discrete
	d.Min, d.Max, d.Resolution = 2000, 2000, 1
	return d
}

// onOffFile is validFile for the discrete device with extra lines in the load's
// entry.
func onOffFile(t *testing.T, lines string, tuning ...string) string {
	t.Helper()
	extra := strings.Join(tuning, "")
	pairs := []string{"type: ocpp-charger", "type: onoff-heater", "variant: single-phase", "variant: fixed",
		"      freshness: 25s\n", "      topic: heater/power\n      unit: W\n      freshness: 25s\n",
		"    hard_limit_a: 20\n", "    hard_limit_a: 10\n" + lines, "tuning:\n", "tuning:\n" + extra}
	return edit(t, pairs...)
}

func parseOnOff(t *testing.T, file string) (*Installation, Report) {
	t.Helper()
	reg, err := device.NewRegistry(discreteHeater())
	if err != nil {
		t.Fatal(err)
	}
	return Parse([]byte(file), reg)
}

// DEC-CORE-PER-KIND-CONTROLLER, DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES:
// a load of a discrete device type is an on/off load, whose floor is its on
// draw: the one its device type declares, or the one the installation states,
// either way round, and the same at any voltage.
func TestADiscreteLoadIsAnOnOffLoadAtItsOnDraw(t *testing.T) {
	for _, c := range []struct {
		name, lines string
		onW         float64
	}{{"declared", "", 2000}, {"stated lower", "    on_draw_w: 1500\n", 1500}, {"stated at the declared draw", "    on_draw_w: 2000\n", 2000},
		{"stated at the limit", "    on_draw_w: 1900\n", 1900}} {
		t.Run(c.name, func(t *testing.T) {
			in, rep := parseOnOff(t, onOffFile(t, c.lines))
			if len(rep) > 0 {
				t.Fatalf("refused:\n%s", rep.Error())
			}
			cfg := in.CoreConfig(0, nominal, t0)
			if cfg.Kind != core.KindOnOff || cfg.Load.OnW != c.onW || cfg.Load.FloorW != c.onW || cfg.OnOff.DeclaredW != c.onW ||
				cfg.OnOff.OnW != c.onW || cfg.CheckKind() != nil {
				t.Errorf("kind %d, on draw %v, floor %v, declared %v: want an on/off load at %v W", cfg.Kind, cfg.Load.OnW, cfg.Load.FloorW,
					cfg.OnOff.DeclaredW, c.onW)
			}
			if cfg.Levels().OnW != c.onW {
				t.Errorf("its level set has on draw %v, want %v", cfg.Levels().OnW, c.onW)
			}
		})
	}
	// A continuous load is none of this.
	if cfg := accepted(t, validFile).CoreConfig(0, nominal, t0); cfg.Kind != core.KindContinuous || cfg.Load.OnW != 0 {
		t.Errorf("a continuous load came out as kind %d with on draw %v", cfg.Kind, cfg.Load.OnW)
	}
}

// JRN-CONFIGURE-SITE-001: what a discrete load may state is refused, naming
// the key: a draw its hard limit could never carry, a floor or resolution of
// its own (it has one level), and an on draw on a load that has none.
func TestADiscreteLoadStatesOnlyItsOnDraw(t *testing.T) {
	for _, c := range []struct{ lines, path string }{
		{"    on_draw_w: 2500\n", "loads[0].on_draw_w"},
		{"    floor_w: 1500\n", "loads[0].floor_w"},
		{"    resolution_w: 10\n", "loads[0].resolution_w"},
		{"    on_draw_w: 0\n", "loads[0].on_draw_w"},
	} {
		_, rep := parseOnOff(t, onOffFile(t, c.lines))
		if !slices.ContainsFunc(rep, func(p Problem) bool { return p.Path == c.path }) {
			t.Errorf("%q: not refused at %s:\n%s", c.lines, c.path, rep.Error())
		}
	}
	_, rep := Parse([]byte(loadKeysFile(t, "    on_draw_w: 1500\n")), device.Compiled())
	if !slices.ContainsFunc(rep, func(p Problem) bool {
		return p.Path == "loads[0].on_draw_w" && strings.Contains(p.Message, "no on draw")
	}) {
		t.Errorf("an on draw on a continuous load was not refused:\n%s", rep.Error())
	}
}

// REQ-DEVICE-DECLARATION-001.C1: a discrete device type declares its one level,
// commanded in watts; one that does not is incomplete.
func TestADiscreteDeclarationNeedsOneLevelInWatts(t *testing.T) {
	d := discreteHeater()
	d.Min = 1000
	if _, err := device.NewRegistry(d); err == nil {
		t.Errorf("a discrete device type with a range of draws was accepted")
	}
	d = discreteHeater()
	d.Unit = device.Amps
	if _, err := device.NewRegistry(d); err == nil {
		t.Errorf("a discrete device type commanded in amps was accepted")
	}
}

// REQ-DISCRETE-ON-DRAW-001.C2: the learning run count and tolerance are tuning
// values beside the floor-hold ones, with defaults, reaching the on/off
// controller's configuration; a count of zero is refused.
func TestLearningTuningReachesTheOnOffConfiguration(t *testing.T) {
	in, rep := parseOnOff(t, onOffFile(t, ""))
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	oc := in.CoreConfig(0, nominal, t0).OnOff
	if oc.LearnRuns != 3 || oc.LearnTolerance != 0.1 || oc.StartTime != 2*time.Minute || oc.FloorHoldTime != 10*time.Minute {
		t.Errorf("default on/off tuning %+v", oc)
	}
	in, rep = parseOnOff(t, onOffFile(t, "", "  learn_runs: 5\n  learn_tolerance: 0.25\n"))
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	if oc = in.CoreConfig(0, nominal, t0).OnOff; oc.LearnRuns != 5 || oc.LearnTolerance != 0.25 {
		t.Errorf("stated learning tuning %+v", oc)
	}
	_, rep = parseOnOff(t, onOffFile(t, "", "  learn_runs: 0\n"))
	if !slices.ContainsFunc(rep, func(p Problem) bool { return p.Path == "tuning.learn_runs" }) {
		t.Errorf("a learn count of zero was not refused:\n%s", rep.Error())
	}
}

// DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH, REQ-CONFIG-REFUSED-001.C4:
// the judge of a proposed change to an entry is the strict validation's own: an
// on draw above the site's hard limit (below the load's) is refused just over
// it and accepted at it, and one above the load's plausible draw ceiling is
// refused just over it and accepted at it.
func TestRefusalOfJudgesAnEntryPatchByStrictValidation(t *testing.T) {
	base := onOffFile(t, "    on_draw_w: 1000\n")
	siteLimited := strings.Replace(base, "  hard_limit_a: 40", "  hard_limit_a: 6", 1)
	drawLimited := strings.Replace(base, "max_w: 9000", "max_w: 1500", 1)
	minV := 0.0
	for _, c := range []struct {
		name, file string
		w          float64
		refused    bool
	}{
		{"site limit: well under", siteLimited, 1000, false},
		{"site limit: at it", siteLimited, 1200, false}, // 6 A at the lowest plausible 200 V
		{"site limit: just over it", siteLimited, 1201, true},
		{"draw ceiling: at it", drawLimited, 1500, false},
		{"draw ceiling: just over it", drawLimited, 1501, true},
	} {
		in, rep := parseOnOff(t, c.file)
		if len(rep) > 0 {
			t.Fatalf("%s: refused:\n%s", c.name, rep.Error())
		}
		minV = in.Loads()[0].Variant.MinV
		if why := in.RefusalOf(0, func(l *Load) { l.Floor = c.w }); (why != "") != c.refused {
			t.Errorf("%s: an on draw of %v W (lowest voltage %v): refusal %q, want refused=%v", c.name, c.w, minV, why, c.refused)
		}
	}
}

// DEF-FLOOR, JRN-SET-POLICY-001.C2: an on/off load's one level is its on draw, so
// a policy entry's power is judged against that alone: accepted at the on draw
// (the boundary), refused with the entry named one watt above it, at twice it
// (a step above) and one watt below it. A forced run's set power is judged the
// same way. A continuous load keeps its own range (TestStandingPolicyRefusals).
func TestOnOffPolicyPowerIsJudgedAtTheOnDraw(t *testing.T) {
	policy := "standing_policy:\n  %s:\n    - name: a\n      load: car\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n      %s: %s\n  priority:\n    - {load: car, demand: a}\n"
	for _, k := range []struct{ list, key, path string }{
		{"demands", "minimum_power_w", "standing_policy.demands[0]"},
		{"forced_runs", "power_w", "standing_policy.forced_runs[0]"},
	} {
		file := func(w string) string {
			return onOffFile(t, "") + fmt.Sprintf(policy, k.list, k.key, w)
		}
		t.Run(k.key, func(t *testing.T) {
			in, rep := parseOnOff(t, file("2000"))
			if in == nil || len(rep) > 0 {
				t.Fatalf("the on draw was refused:\n%s", rep.Error())
			}
			for _, w := range []string{"2001", "4000", "1999"} {
				in, rep := parseOnOff(t, file(w))
				if in != nil || !slices.ContainsFunc(rep, func(p Problem) bool {
					return p.Path == k.path && strings.Contains(p.Message, "outside the load's limits")
				}) {
					t.Errorf("%s W was not refused naming %s; report:\n%s", w, k.path, rep.Error())
				}
			}
		})
	}
}
