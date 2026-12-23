package profiledev_test

import (
	"testing"

	"github.com/Resident-X/solcharge/internal/load"
)

// OBL-USABILITY-001.C1: what a person is told of a value that cannot be used
// names the reading in their words, never the profile's role, the topic or
// what arrived; the installer's cause keeps all of them.
func TestAPersonIsToldWhichReadingIsMissingInTheirOwnWords(t *testing.T) {
	for _, c := range []struct {
		topic, role, bad string
		kind             load.ConditionKind
		words            string
	}{
		{"dev/a/power", "draw", "abc", load.Unreadable, "Its power reading is missing or makes no sense"},
		{"dev/a/state", "run_state", "not json", load.Unreadable, "Its report of whether it is running is missing or makes no sense"},
		{"dev/a/avail", "availability", "maybe", load.Unreadable, "Its report of whether it is available is missing or makes no sense"},
		{"dev/a/fault", "fault", "2", load.Unreadable, "Its report of whether it has a fault is missing or makes no sense"},
		{"dev/a/volts", "voltage", "abc", load.MissingValue, "voltage reading is missing or makes no sense"},
		{"dev/a/energy", "energy", "abc", load.MissingValue, "energy reading is missing or makes no sense"},
	} {
		r := ready(t)
		r.msg(c.topic, c.bad)
		rep := r.report("wa")
		if !named(rep, c.kind, "wa", c.role, c.topic) {
			t.Errorf("%s: the cause does not name the load, role and topic: %+v", c.role, rep.Conditions)
		}
		for _, got := range rep.Conditions {
			if got.Kind == c.kind && got.Words != c.words {
				t.Errorf("%s: the person is told %q, want %q", c.role, got.Words, c.words)
			}
		}
	}
}
