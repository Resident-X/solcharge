package core_test

import (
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
	}
	for _, c := range cases {
		if c.cmd.W() != c.w || c.cmd.Keep() != c.keep || c.cmd.None() != c.none {
			t.Errorf("%s: level %v keep %v none %v, want %v %v %v", c.name, c.cmd.W(), c.cmd.Keep(), c.cmd.None(), c.w, c.keep, c.none)
		}
	}
	if core.Level(0) != (core.Command{}) {
		t.Errorf("the zero command is not off")
	}
	if core.Hold(0) == core.Level(0) || core.NoCommand() == core.Level(0) || core.Hold(0) == core.NoCommand() {
		t.Errorf("kinds of instruction at no level are not distinct")
	}
}
