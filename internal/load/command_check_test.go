package load_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// onW is the on draw of the on/off loads these tests shape the gate's loads
// into.
const onW = 2300.0

// onOffShape turns each load's configuration into an on/off load's, with the
// given floor: the installation configuration cannot yet describe one
// (DEC-CORE-PER-KIND-CONTROLLER).
func onOffShape(floor float64) func(core.Config) core.Config {
	return func(c core.Config) core.Config {
		c.Kind, c.Load.OnW, c.Load.FloorW, c.Control.FloorW = core.KindOnOff, onW, floor, floor
		return c
	}
}

// inSet reports whether the command is one an on/off load of draw onW can be
// given: off or on at its draw as an on/off instruction, or a hold at off or at
// its draw; never a level, and nothing between.
func inSet(c load.Command) bool {
	switch c.Kind {
	case load.OnOff, load.Keep:
		return c.W == 0 || c.W == onW
	case load.None:
		return true
	}
	return false
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a lowering of an on/off command
// gives off or its draw, never a level between, whatever lowered it, here an
// unconfirmed fail-safe lowering to the floor, which is the on draw.
func TestGateLoweringAnOnOffCommandNeverGivesALevelBetween(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	for _, c := range []struct {
		name  string
		floor float64
		arm   bool
	}{
		{"fail-safe unconfirmed, floor at the on draw", onW, false},
		{"fail-safe confirmed", onW, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := report(0, t0)
			if !c.arm {
				r.FailSafeArmed = time.Time{}
			}
			m := loadtest.New(r)
			f := gate(t, in, m)
			load.ShapeAs(f, onOffShape(c.floor))
			p := passOne(t, f, m, control, load.Command{Kind: load.OnOff, W: onW}, grid(-6000, t0), covered, t0)
			if !inSet(p.Command()) {
				t.Errorf("the gate passed %+v to an on/off load of draw %v W, which is no command it can be given", p.Command(), onW)
			}
		})
	}
}

// OBL-SAFETY-001.C6, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a pass to an
// on/off load that runs, with the grid reading stale, gives a command the kind
// can give, never a level and never a stop no protection judged.
func TestGateRefusedRaiseOnARunningOnOffLoadPassesAHoldNotALevel(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	m := loadtest.New(report(onW, t0))
	f := gate(t, in, m)
	load.ShapeAs(f, onOffShape(onW))
	passOne(t, f, m, control, load.Command{Kind: load.Keep, W: onW}, grid(-6000, t0), covered, t0)
	later := t0.Add(2 * time.Second)
	m.Set(func(r *load.Report) { *r = report(onW, later) })
	p := passOne(t, f, m, control, load.Command{Kind: load.OnOff, W: onW}, grid(-6000, t0.Add(-time.Hour)), covered, later)
	if !inSet(p.Command()) || p.Command().W != onW {
		t.Errorf("a stale-grid pass to a running on/off load gave %+v, want a command the kind can give, still running", p.Command())
	}
	// The gate's output is a fixed point of the one check the core applies to
	// the command it takes as in force.
	lv := onOffShape(onW)(in.CoreConfig(0, report(onW, later).Voltage, later)).Levels()
	if got := p.Command().Core(lv); lv.Settle(got, 1e9) != got {
		t.Errorf("the check changes the command %+v the gate passed", got)
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a configuration the kind cannot
// be commanded under, an on/off load whose floor is not its on draw, is
// refused where the gate builds its view.
func TestGateRefusesAnOnOffConfigurationWhoseFloorIsNotTheOnDraw(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	m := loadtest.New(report(0, t0))
	f := gate(t, in, m)
	load.ShapeAs(f, onOffShape(1380))
	defer func() {
		if recover() == nil {
			t.Errorf("the gate passed a command for an on/off load whose floor is under its on draw")
		}
	}()
	passOne(t, f, m, control, load.Command{Kind: load.OnOff, W: onW}, grid(-6000, t0), covered, t0)
}

// DEC-CORE-PER-KIND-CONTROLLER: a command round trips through the interface
// and back for every instruction, for both kinds, never gaining a level the
// kind cannot give.
func TestEveryInstructionRoundTripsThroughTheInterfaceForBothKinds(t *testing.T) {
	cont := core.Levels{Kind: core.KindContinuous, MaxW: 7400}
	onoff := core.Levels{Kind: core.KindOnOff, OnW: onW}
	for _, c := range []struct {
		name string
		l    core.Levels
		cmd  core.Command
	}{
		{"a level", cont, core.Level(1800)}, {"off", cont, core.Level(0)}, {"a hold", cont, core.Hold(1400)},
		{"none", cont, core.NoCommand()}, {"on/off on", onoff, onoff.OnOff(true)}, {"on/off off", onoff, onoff.OnOff(false)},
		{"on/off hold", onoff, core.Hold(onW)}, {"on/off none", onoff, core.NoCommand()},
	} {
		got := load.FromCore(c.cmd)
		if back := got.Core(c.l); back != c.cmd {
			t.Errorf("%s: comes back as %+v, want %+v", c.name, back, c.cmd)
		}
	}
	// An on/off command's level is the kind's: a load command carrying another
	// level comes back at the on draw or off.
	if back := (load.Command{Kind: load.OnOff, W: 1400}).Core(onoff); back != onoff.OnOff(true) {
		t.Errorf("an on/off command at 1400 W comes back as %+v, want on at its draw", back)
	}
}

// OBL-SAFETY-001.C6, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a refused
// raise of an on/off load that runs, whether or not its report names the run
// state, with the site reading stale, passes a hold at the on draw with a
// reason, never a level and never a stop, whatever kind of command was issued
// over its draw. The unknown-run-state branch is covered by the run-state tests.
func TestGateRefusedRaiseOfAnOnOffLoadPassesAHoldAtTheOnDrawNotALevel(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	for _, c := range []struct {
		name    string
		unknown bool
		cmd     load.Command
	}{
		{"running, on/off over the on draw", false, load.Command{Kind: load.OnOff, W: 3000}},
		{"running, level over the on draw", false, load.Command{Kind: load.Level, W: 3000}},
		{"running, run state unreported, on/off over the on draw", true, load.Command{Kind: load.OnOff, W: 3000}},
		{"running, run state unreported, level over the on draw", true, load.Command{Kind: load.Level, W: 3000}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := loadtest.New(report(onW, t0))
			f := gate(t, in, m)
			load.ShapeAs(f, onOffShape(onW))
			passOne(t, f, m, control, load.Command{Kind: load.Keep, W: onW}, grid(-6000, t0), covered, t0)
			later := t0.Add(2 * time.Second)
			m.Set(func(r *load.Report) {
				*r = report(onW, later)
				if c.unknown {
					r.RunState = protect.Unknown
				}
			})
			p := passOne(t, f, m, control, c.cmd, grid(-6000, t0.Add(-time.Hour)), covered, later)
			got := p.Command()
			if !inSet(got) || got.W != onW {
				t.Errorf("passed %+v, want a command the kind can give at the on draw", got)
			}
			if got.Kind == load.OnOff && got.W == 0 || got.Kind == load.None {
				t.Errorf("passed %+v, a stop or nothing, where the load may run", got)
			}
			if got.Kind != load.Keep && got.Kind != load.OnOff {
				t.Errorf("passed %+v, want a hold or on at the on draw", got)
			}
			if p.Reason() == "" {
				t.Errorf("a lowered command passed with no reason")
			}
		})
	}
}
