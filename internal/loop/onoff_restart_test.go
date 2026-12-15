package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/onoff"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
	"strings"
)

// heater is a discrete device type with a 2000 W on draw, read through the real
// parse; the installation below states 1500 W for the one it has.
func heater() device.Declaration {
	return device.Declaration{
		Type: "onoff-heater", Source: device.CompiledDriver, Shape: device.Discrete, Unit: device.Watts,
		Min: 2000, Max: 2000, Resolution: 1, ResponseTime: 10 * time.Second, Protections: &protect.Declared{},
		FailSafe: &device.FailSafe{After: 5 * time.Minute},
		States: []device.Report{{Name: "run state", Reported: true}, {Name: "availability", Reported: true},
			{Name: "fault", Reported: true}, {Name: "fail-safe armed", Reported: true}},
		Measurements: []device.Report{{Name: device.MeasureDraw, Reported: true}, {Name: device.MeasureVoltage, Reported: true},
			{Name: device.MeasureEnergy, Reported: true}},
		Variants: []device.Variant{{Name: "mains", NominalV: 230, MinV: 200, MaxV: 260}},
	}
}

// REQ-DISCRETE-ON-DRAW-001.C2: the learned draw is the same immediately after
// a restart. With a saved learned draw above the declared one, the very first
// decision after the restart is taken on the levels that draw gives, not the
// declared ones, and every command the gate then passes is the learned level
// (never a declared-level command the gate lowers to off).
func TestFirstDecisionAfterARestartJudgesTheSavedLearnedDraw(t *testing.T) {
	const declaredW, learnedW = 1500.0, 1800.0
	dir := t.TempDir()
	f, err := state.Empty().With(loop.OnOffSection, map[string]onoff.Saved{"car": {Learned: learnedW, Runs: []float64{learnedW, learnedW, learnedW}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(fixture, "type: ocpp-charger", "type: onoff-heater", 1)
	text = strings.Replace(text, "    variant: single-phase\n", "    variant: mains\n", 1)
	text = strings.Replace(text, "    hard_limit_a: 20\n", "    hard_limit_a: 10\n    on_draw_w: 1500\n", 1)
	text = strings.Replace(text, "    charge_point_id: cp-1\n", "", 1)
	text = strings.Replace(text, "plausible: {min_w: -40, max_w: 9000}", "plausible: {min_w: -40, max_w: 4000}", 1)
	reg, err := device.NewRegistry(heater())
	if err != nil {
		t.Fatal(err)
	}
	r := newRigIn(t, t0, reg, text, load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.StateDir, o.WriteInterval = dir, time.Minute
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(6000))
	r.loop.Start()
	stop := r.meter(10 * time.Second)
	r.clock.Advance(10 * time.Minute)
	stop()
	r.lines()

	seen := r.rec.decisions()
	if len(seen) == 0 {
		t.Fatal("no decision was taken")
	}
	if got := seen[0].cfg.Levels().OnW; got != learnedW {
		t.Errorf("the first decision after the restart judged an on draw of %v W, want the saved learned %v W (declared %v W)", got, learnedW, declaredW)
	}
	started := false
	for _, p := range r.car.Sent() {
		if w := p.Command().W; w != 0 && w != learnedW {
			t.Errorf("a command of %v W was passed, want only the learned level %v W or off", w, learnedW)
		}
		started = started || p.Command().W == learnedW
	}
	if !started {
		t.Error("with surplus lasting over the learned draw and the margin the load was never started at the learned draw")
	}
}
