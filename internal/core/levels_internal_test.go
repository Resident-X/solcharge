package core

import (
	"math"
	"testing"
)

// kindsUnderTest are the level sets of both kinds, the continuous one with and
// without a configured maximum.
func kindsUnderTest() []Levels {
	return []Levels{
		{Kind: KindContinuous, MaxW: 7400},
		{Kind: KindContinuous},
		{Kind: KindOnOff, OnW: 2300},
		{Kind: KindOnOff, OnW: 0},
		{Kind: Kind(9), OnW: 2300},
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: the one command check, over every kind, every
// instruction (built or hostile) and every level: its result is a command the
// kind can give, no higher than the ceiling, and a hold is never turned into a
// stop; one that cannot be lowered is off.
func TestSettleOverEveryKindInstructionAndLevel(t *testing.T) {
	nan, inf := math.NaN(), math.Inf(1)
	levelsUnder := []float64{0, 1, 1400, 2000, 2299, 2300, 2301, 7400, 9000, -5, nan, inf}
	ceilings := []float64{0, 1400, 2000, 2300, 5000, inf, nan, -1}
	for _, l := range kindsUnderTest() {
		for _, instr := range []instruction{instructLevel, instructHold, instructNone, instructOnOff, instruction(99)} {
			for _, w := range levelsUnder {
				for _, ceil := range ceilings {
					c := Command{instr: instr, w: w} // built by hand: a hostile caller inside the package
					got := l.Settle(c, ceil)
					if math.IsNaN(got.w) || got.w < 0 {
						t.Fatalf("%+v: %+v under %v gave level %v", l, c, ceil, got.w)
					}
					if got.instr == instructNone {
						if instr != instructNone {
							t.Fatalf("%+v: %+v under %v was turned into no command", l, c, ceil)
						}
						continue
					}
					if wantCeil := math.Max(ceil, 0); !math.IsNaN(ceil) && got.w > wantCeil {
						t.Fatalf("%+v: %+v under %v gave %v, over the ceiling", l, c, ceil, got.w)
					}
					if math.IsNaN(ceil) && got.w != 0 {
						t.Fatalf("%+v: %+v under a ceiling of NaN gave %v", l, c, got.w)
					}
					fits := (l.Kind == KindContinuous && (got.instr == instructLevel || got.instr == instructHold)) ||
						(l.Kind == KindOnOff && (got.instr == instructOnOff || got.instr == instructHold)) ||
						got.w == 0 && got == l.off()
					if !fits {
						t.Fatalf("%+v: %+v under %v gave %+v, which the kind cannot be given", l, c, ceil, got)
					}
					if l.Kind == KindOnOff && got.w != 0 && got.w != l.OnW {
						t.Fatalf("%+v: %+v under %v gave %v, a level between off and the on draw", l, c, ceil, got.w)
					}
					if instr == instructHold && got.instr != instructHold && l.Kind != Kind(9) && !(l.Kind == KindOnOff && !(l.OnW > 0)) {
						t.Fatalf("%+v: a hold %+v under %v became %+v, a stop", l, c, ceil, got)
					}
				}
			}
		}
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: a controller that returns a command its kind
// cannot give is refused to off at the one seam: a level above the limit, a
// level between off and the on draw, an instruction of the wrong kind, an
// unknown instruction.
func TestHostileControllerResultIsRefusedToOff(t *testing.T) {
	onOff := Levels{Kind: KindOnOff, OnW: 2300}
	cont := Levels{Kind: KindContinuous, MaxW: 7400}
	for _, c := range []struct {
		name string
		l    Levels
		cmd  Command
		ceil float64
		want Command
	}{
		{"on/off above the limit", onOff, onOff.OnOff(true), 2000, onOff.OnOff(false)},
		{"on/off between off and on", onOff, Command{instr: instructOnOff, w: 1400}, noCeiling, onOff.OnOff(false)},
		{"a level to an on/off load", onOff, Level(2300), noCeiling, onOff.OnOff(false)},
		{"a negative level to an on/off load", onOff, Level(-5), noCeiling, onOff.OnOff(false)},
		{"an unknown instruction", onOff, Command{instr: 77, w: 2300}, noCeiling, onOff.OnOff(false)},
		{"an unknown instruction to a continuous load", cont, Command{instr: 77, w: 2300}, noCeiling, Level(0)},
		{"an on/off instruction to a continuous load", cont, Command{instr: instructOnOff, w: 2300}, noCeiling, Level(0)},
		{"a continuous level above the limit", cont, Level(5000), 2000, Level(2000)},
		{"a continuous level above the maximum", cont, Level(9000), noCeiling, Level(7400)},
		{"a continuous level under a NaN ceiling", cont, Level(2000), math.NaN(), Level(0)},
		{"an on/off hold between off and on", onOff, Hold(1400), noCeiling, Hold(0)},
		{"an on/off hold above the limit", onOff, Hold(2300), 2000, Hold(0)},
	} {
		if got := c.l.Settle(c.cmd, c.ceil); got != c.want {
			t.Errorf("%s: settled to %+v, want %+v", c.name, got, c.want)
		}
	}
}

// DEC-CORE-PER-KIND-CONTROLLER, OBL-SAFETY-001.C15: through the real builders
// of shared code, the import limit of 2000 W on an on/off load of draw 2300 W
// gives off, never the 2300 W the controller's command returns; and a hold
// stays a hold under the limit.
func TestLimitBelowTheOnDrawGivesOffThroughTheBuilders(t *testing.T) {
	s := stubController{asKind: KindOnOff, onW: 2300}
	if got := commandAt(s, 2000, 2000); got != s.levels().OnOff(false) {
		t.Errorf("the limit of 2000 W on a 2300 W on/off load gave %+v, want off", got)
	}
	if got := commandAt(s, 2300, 2300); got != s.levels().OnOff(true) {
		t.Errorf("a limit at the on draw gave %+v, want on", got)
	}
	tk := &tick{cfg: testCfg(), k: s}
	if got := tk.retarget(Hold(2300), 2000, 2000); got != Hold(0) {
		t.Errorf("a hold under the limit gave %+v, want a hold at off", got)
	}
	if got := tk.retarget(s.levels().OnOff(true), 2000, 2000); got != s.levels().OnOff(false) {
		t.Errorf("an on/off command retargeted under the limit gave %+v, want off", got)
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: an on/off load's floor is its on draw, and one
// configured otherwise is refused at construction.
func TestOnOffFloorMustBeTheOnDraw(t *testing.T) {
	cfg := testCfg()
	cfg.Kind, cfg.Load.OnW, cfg.Load.FloorW = KindOnOff, 2300, 1400
	if cfg.CheckKind() == nil {
		t.Errorf("an on/off load with a floor under its on draw was accepted")
	}
	cfg.Load.FloorW = 2300
	if err := cfg.CheckKind(); err != nil {
		t.Errorf("an on/off load with its floor at its on draw was refused: %v", err)
	}
	cfg.Load.OnW, cfg.Load.FloorW = 0, 0
	if cfg.CheckKind() == nil {
		t.Errorf("an on/off load with no on draw was accepted")
	}
	cfg.Load.OnW, cfg.Load.FloorW = 2300, 1400
	defer func() {
		if recover() == nil {
			t.Errorf("a controller was built for an on/off load whose floor is not its on draw")
		}
	}()
	cfg.controllerFor(cfg.Control)
}

// DEC-CORE-PER-KIND-CONTROLLER: the controller's levels are the kind's from the
// configuration alone, so the gate and the core, each building them from it,
// agree; a lowering through them gives the command in force held, or off.
func TestAtLowersByTheKindsLevels(t *testing.T) {
	onOff := Levels{Kind: KindOnOff, OnW: 2300}
	cont := Levels{Kind: KindContinuous}
	for _, c := range []struct {
		name string
		l    Levels
		cmd  Command
		w    float64
		want Command
	}{
		{"an on/off command under its draw is off", onOff, onOff.OnOff(true), 1400, onOff.OnOff(false)},
		{"an on/off command at its draw stays on", onOff, onOff.OnOff(true), 2300, onOff.OnOff(true)},
		{"a hold under its draw stays a hold", onOff, Hold(2300), 1400, Hold(0)},
		{"a level lowers as it did", cont, Level(3000), 1900, Level(1900)},
		{"no command stays none", onOff, NoCommand(), 100, NoCommand()},
		{"a level handed to an on/off load is off", onOff, Level(2300), 2300, onOff.OnOff(false)},
	} {
		if got := c.l.At(c.cmd, c.w); got != c.want {
			t.Errorf("%s: gave %+v, want %+v", c.name, got, c.want)
		}
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: the one command check is a fixed point:
// settling a settled command changes nothing, for every instruction and kind.
func TestSettleTwiceChangesNothing(t *testing.T) {
	for _, l := range []Levels{{Kind: KindContinuous, MaxW: 7400}, {Kind: KindOnOff, OnW: 2300}} {
		for _, c := range []Command{Level(0), Level(1850), Level(9000), Hold(1400), Hold(9000), NoCommand(), l.OnOff(true),
			l.OnOff(false), {instr: instructOnOff, w: 1400}} {
			for _, ceil := range []float64{0, 1000, 2300, 7400, 1e9} {
				once := l.Settle(c, ceil)
				if twice := l.Settle(once, ceil); twice != once {
					t.Errorf("%v: settling %+v under %v gave %+v, then %+v", l.Kind, c, ceil, once, twice)
				}
			}
		}
	}
}
