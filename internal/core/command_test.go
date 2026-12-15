package core_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/Resident-X/solcharge/internal/core"
)

// DEC-CORE-PER-KIND-CONTROLLER: a command states its instruction kind and its
// level, and a combination that cannot be meant cannot be constructed: the
// kind and the level are not exported fields, each constructor gives one kind,
// and the zero command is off.
func TestCommandStatesItsKindAndLevelAndCannotBeBuiltContradictory(t *testing.T) {
	typ := reflect.TypeOf(core.Command{})
	for i := range typ.NumField() {
		if typ.Field(i).IsExported() {
			t.Errorf("Command exports field %s, so a contradictory command can be built", typ.Field(i).Name)
		}
	}
	onOff := core.Levels{Kind: core.KindOnOff, OnW: 2300}
	cases := []struct {
		name       string
		cmd        core.Command
		w          float64
		keep, none bool
	}{
		{"a level", core.Level(1800), 1800, false, false},
		{"off", core.Level(0), 0, false, false},
		{"a hold of the run state", core.Hold(1400), 1400, true, false},
		{"no command", core.NoCommand(), 0, false, true},
		{"an on/off load on at its draw", onOff.OnOff(true), 2300, false, false},
		{"an on/off load off", onOff.OnOff(false), 0, false, false},
	}
	for _, c := range cases {
		if c.cmd.W() != c.w || c.cmd.Keep() != c.keep || c.cmd.None() != c.none {
			t.Errorf("%s: level %v keep %v none %v, want %v %v %v", c.name, c.cmd.W(), c.cmd.Keep(), c.cmd.None(), c.w, c.keep, c.none)
		}
	}
	if !onOff.OnOff(true).IsOnOff() || !onOff.OnOff(false).IsOnOff() || core.Level(2300).IsOnOff() {
		t.Errorf("an on/off instruction is not told from a level")
	}
	if onOff.OnOff(false) != onOff.OnOff(false) {
		t.Errorf("an on/off command off carries a level")
	}
	if onOff.OnOff(false) == core.Level(0) {
		t.Errorf("an on/off command off is the same as a level of none")
	}
	// A level is never negative or non-numeric, and an on/off command has no
	// level between off and the on draw.
	for _, w := range []float64{-5, math.NaN(), math.Inf(-1)} {
		if core.Level(w) != core.Level(0) || core.Hold(w) != core.Hold(0) || (core.Levels{Kind: core.KindOnOff, OnW: w}).OnOff(true) != onOff.OnOff(false) {
			t.Errorf("a level of %v was built as one", w)
		}
	}
	if core.Level(0) != (core.Command{}) {
		t.Errorf("the zero command is not off")
	}
	if core.Hold(0) == core.Level(0) || core.NoCommand() == core.Level(0) || core.Hold(0) == core.NoCommand() {
		t.Errorf("kinds of instruction at no level are not distinct")
	}
}
