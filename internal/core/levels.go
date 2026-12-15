package core

import (
	"errors"
	"math"
)

// Levels is what a load's kind can be commanded at: the one place the kind's
// level set is held, so the decision core and the load gate answer "is this
// command one the load can be given, under this ceiling?" with the same
// function over the same inputs (DEC-CORE-PER-KIND-CONTROLLER,
// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). An on/off load's on draw is
// here, in its kind's configuration, never carried by a command.
type Levels struct {
	Kind Kind
	// OnW is an on/off load's on draw: the one level it runs at.
	OnW float64
	// MaxW is a continuous load's configured maximum; zero where none is set.
	MaxW float64
	// FloorW is the lowest non-zero level a load that runs is commanded at.
	FloorW float64
	// StepW is the resolution a continuous load is commanded in, and
	// AppliedStepW a coarser one it has been seen to apply, zero for none
	// (REQ-OBSERVED-ONLY-TIGHTENS-001.C1): the rounding a kind applies to a
	// level belongs to its level set.
	StepW, AppliedStepW float64
}

// Levels is the level set of the load the configuration describes, with the
// resolution the load has been seen to apply (observedStepW, zero for none
// coarser than configured).
func (cfg Config) Levels() Levels {
	l := Levels{Kind: cfg.Kind, OnW: cfg.Load.OnW, MaxW: cfg.CeilingW(), FloorW: cfg.Load.FloorW, StepW: cfg.StepW()}
	if cfg.Kind != KindOnOff {
		l.AppliedStepW = cfg.Control.AppliedStepW
	}
	return l
}

// Command is the kind's instruction to run at the level w, off at zero: the
// one place a kind's instruction at a level is built, which the decision
// step and the load gate both use (DEC-CORE-PER-KIND-CONTROLLER).
func (l Levels) Command(w float64) Command {
	if l.Kind == KindOnOff {
		return l.OnOff(w > 0)
	}
	return Level(w)
}

// Hold is the kind's instruction to leave whether the load runs unchanged, a
// running one drawing no more than w.
func (l Levels) Hold(w float64) Command { return Hold(w) }

// Lift is the level a command to run at w is lifted to for a load that runs
// (DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR): the floor where w is below it, w
// itself where it is not or w is no command to run; an on/off load runs at
// its on draw.
func (l Levels) Lift(w float64) float64 {
	switch {
	case !(w > 0):
		return w
	case l.Kind == KindOnOff:
		return l.OnW
	case w < l.FloorW:
		return l.FloorW
	}
	return w
}

// Quantize applies the resolution the load is commanded at to a level: a
// running level brought down to a whole number of a coarser resolution the
// load has been seen to apply, never below the floor; off, any level where
// none is coarser, and an on/off level, which has one resolution, unchanged.
func (l Levels) Quantize(w float64) float64 {
	if st := l.AppliedStepW; l.Kind == KindContinuous && w > 0 && st > l.StepW {
		return math.Max(l.FloorW, math.Floor(w/st+1e-9)*st)
	}
	return w
}

// CheckKind refuses a configuration whose kind cannot be commanded
// (DEC-CORE-PER-KIND-CONTROLLER): an on/off load has an on draw above zero,
// and its floor is its on draw.
func (cfg Config) CheckKind() error {
	switch cfg.Kind {
	case KindContinuous:
		return nil
	case KindOnOff:
		if !(cfg.Load.OnW > 0) || math.IsInf(cfg.Load.OnW, 0) {
			return errors.New("an on/off load needs an on draw above zero")
		}
		if cfg.Load.FloorW != cfg.Load.OnW {
			return errors.New("an on/off load's floor is its on draw")
		}
		return nil
	}
	return errors.New("the load's kind has no controller")
}

// off is the kind's command to off.
func (l Levels) off() Command {
	if l.Kind == KindOnOff {
		return Command{instr: instructOnOff}
	}
	return Command{}
}

// OnOff is an on/off load's instruction to run at its on draw, or, where on
// is false, to turn off: its level is the kind's on draw or zero and nothing
// between. For any other kind, or one with no on draw, it is off.
func (l Levels) OnOff(on bool) Command {
	if on && l.Kind == KindOnOff && l.OnW > 0 && !math.IsInf(l.OnW, 0) {
		return Command{instr: instructOnOff, w: l.OnW}
	}
	return l.off()
}

// snap is the highest level of the kind at or below w.
func (l Levels) snap(w float64) float64 {
	w = level(w)
	if l.Kind == KindOnOff {
		if w >= l.OnW && l.OnW > 0 {
			return l.OnW
		}
		return 0
	}
	if l.MaxW > 0 && w > l.MaxW {
		return l.MaxW
	}
	return w
}

// Settle is the one check every command passes on its way out, in shared code
// after each controller's command or hold and in the load gate whenever it
// lowers a command (DEC-CORE-PER-KIND-CONTROLLER): its instruction fits the
// kind; its level is one the kind can give (for an on/off load off or its on
// draw, nothing between); its level is no higher than ceilW, the limit or
// protection that applied to it; and a hold is never turned into a stop. A
// command that fails it is lowered, or off where it cannot be, never passed
// on. No command stays no command: nothing is sent.
func (l Levels) Settle(c Command, ceilW float64) Command {
	if c.instr == instructNone {
		return NoCommand()
	}
	if !(ceilW >= 0) {
		ceilW = 0
	}
	switch l.Kind {
	case KindContinuous:
		if c.instr != instructLevel && c.instr != instructHold {
			return l.off()
		}
		c.w = l.snap(math.Min(level(c.w), ceilW))
		return c
	case KindOnOff:
		if !(l.OnW > 0) || math.IsInf(l.OnW, 0) {
			return l.off()
		}
		switch c.instr {
		case instructOnOff:
			if (c.w != 0 && c.w != l.OnW) || c.w > ceilW {
				return l.off()
			}
			return c
		case instructHold:
			c.w = l.snap(math.Min(level(c.w), ceilW))
			return c
		}
	}
	return l.off()
}

// At is the command c's kind of instruction at the level w, settled under w:
// a hold stays a hold, a level or on/off instruction is the kind's level at or
// below w. It is how the load gate lowers a command.
func (l Levels) At(c Command, w float64) Command {
	switch c.instr {
	case instructNone:
		return c
	case instructHold:
		return l.Settle(Hold(w), w)
	case instructOnOff:
		return l.Settle(Command{instr: instructOnOff, w: l.snap(w)}, w)
	}
	return l.Settle(Level(w), w)
}
