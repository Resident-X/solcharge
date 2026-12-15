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
}

// Levels is the level set of the load the configuration describes.
func (cfg Config) Levels() Levels {
	return Levels{Kind: cfg.Kind, OnW: cfg.Load.OnW, MaxW: cfg.Control.MaxW}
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
