package commission_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// wantStep is the loop's decision step with what control wants of the load
// replaced by a schedule: the decision boundary a scenario drives, so that
// the one command gate, not the test, decides what is passed.
type wantStep struct {
	loop.Core
	want func(now time.Time) core.Command
}

func (s wantStep) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	d, st := s.Core.Decide(cfg, in, prev, now)
	d.Command = s.want(now)
	return d, st
}

// runWanting runs the loop, with the real gate and the finisher behind it, for
// d in virtual time, one decision a second, control wanting what want says.
func (f *finishRig) runWanting(d time.Duration, want func(now time.Time) core.Command) {
	f.t.Helper()
	l := loop.New(loop.Options{Clock: f.clk, Loads: f.paths.Control, Log: &logBuf{}, Passes: f.cov, Passed: f.fin.Passed,
		Steps: func(string) loop.Step { return wantStep{want: want} }})
	for done := time.Duration(0); done < d; done += time.Second {
		f.sleep(time.Second)
		l.Measured()
	}
}

// REQ-COMMISSIONING-CHECK-001.C11: the finisher measures what the one command
// gate passes, not what control wants. The site's import limit is 3000 W and
// the house draws h, so the gate lets a load draw no more than 3000 W less h
// (no solar): control wants the step above the level reached for ever, and
// the gate passes it only where the headroom allows it. Just short of the step
// above the level reached nothing is passed into the unreached part and
// nothing is measured; with headroom exactly for it, one step is; a load
// control stops, or holds at its floor, is not run into the range at all.
func TestOnlyWhatTheGatePassesIsMeasured(t *testing.T) {
	const importW = 3000.0
	for _, c := range []struct {
		name   string
		houseW func(step float64) float64 // from the step above the level reached
		off    string                     // what control wants instead, if not the step
		steps  int
	}{
		{"headroom a whole step short of the step above the level reached", func(s float64) float64 { return importW - s + volts/2 }, "", 0},
		{"headroom a watt short of the step above the level reached", func(s float64) float64 { return importW - s + 1 }, "", 0},
		{"headroom exactly the step above the level reached", func(s float64) float64 { return importW - s }, "", 1},
		{"control turns the load off", func(s float64) float64 { return importW - s }, "off", 0},
		{"control holds the load at its floor, its need met", func(s float64) float64 { return importW - s }, "floor", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFinishRig(t)
			was := f.now()
			step := was.Unreached.FromW + volts/2
			f.site.SetSolar(simsite0)
			f.site.SetHouse(simsite.Constant(c.houseW(step)))
			start := f.clk.Now()
			f.runWanting(150*time.Second, func(now time.Time) core.Command {
				switch {
				case now.Sub(start) < 60*time.Second:
					return core.Level(floorA * volts)
				case c.off == "off":
					return core.Level(0)
				case c.off == "floor":
					return core.Hold(floorA * volts)
				}
				return core.Level(step)
			})
			if got := len(f.now().Steps) - len(was.Steps); got != c.steps {
				t.Errorf("%d steps measured, want %d (the load drew %.0f W, the charger's limit %.1f A)", got, c.steps, mustReport(t, f.rig).Draw.Value, f.cp.LimitA())
			}
			if rep := mustReport(t, f.rig); c.off == "" && c.steps == 0 && (rep.Draw.Value < floorA*volts-1 || rep.Draw.Value > was.Unreached.FromW+1) {
				t.Errorf("the gate did not hold the load at the level reached: it drew %.0f W, not between %.0f and %.0f W", rep.Draw.Value, floorA*volts, was.Unreached.FromW)
			}
			if c.steps == 0 {
				if u := f.now().Unreached; u == nil || u.FromW != was.Unreached.FromW {
					t.Errorf("the unreached range moved without a step: %+v", u)
				}
			}
		})
	}
}
