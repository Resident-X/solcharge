package profiledev_test

import (
	"testing"

	"github.com/Resident-X/solcharge/internal/load"
)

// withProgress is the fixture whose widget also reports progress, as a
// percentage, for both its loads.
func withProgress(t *testing.T) *rig {
	t.Helper()
	rate := "    progress_rate:\n      min_per_hour: 1\n      max_per_hour: 50\n"
	r := newRig(t,
		edit{"widget.yaml", "  variants:\n", "  progress_unit: percent\n  variants:\n"},
		edit{"widget.yaml", "  command:\n    topic: set\n", "  progress:\n    topic: progress\n  command:\n    topic: set\n"},
		edit{"site.yaml", "    base_topic: dev/a/\n", "    base_topic: dev/a/\n" + rate},
		edit{"site.yaml", "    base_topic: dev/b/\n", "    base_topic: dev/b/\n" + rate})
	r.healthy()
	r.msg("dev/a/progress", "10")
	r.msg("dev/b/progress", "10")
	r.prime("wa")
	r.prime("sw")
	r.deliver("dev/a/", "0")
	r.deliver("dev/s/", "0")
	r.msg("dev/a/progress", "10")
	r.bus.forget()
	return r
}

// REQ-DEVICE-PROFILE-001.C5: a value only reported or accounted for (voltage,
// cumulative energy, progress) that is absent, of the wrong type or outside its
// plausible range is missing and reported naming the load, the role and the
// topic, and does not hold the load: it is still raised, with the command the
// load would have had with the value readable. An interpretable value at the
// edge of its range is not reported. A raise needs the readings the control
// relies on, which stay readable here.
func TestAMissingReportedOnlyValueIsReportedAndDoesNotHoldTheLoad(t *testing.T) {
	for _, tc := range []struct {
		name, topic, role string
		bad, edge         []string
		good              string
	}{
		{"voltage", "dev/a/volts", "voltage", []string{"255.5", "199.5", "abc", ""}, []string{"255", "200"}, "230"},
		{"energy", "dev/a/energy", "energy", []string{"abc", `{"e":1}`, ""}, []string{"0", "12.5"}, "1"},
		{"progress", "dev/a/progress", "progress", []string{"abc", `{"x":1}`, ""}, []string{"0", "100", "-1"}, "10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := withProgress(t)
			// the command the load is given with every value readable
			r.msg(tc.topic, tc.good)
			want := r.pass("wa", load.Command{Kind: load.Level, W: 3000}).Command().W
			if want <= 1000 {
				t.Fatalf("with every value readable the load is passed %v W, not a raise: the test cannot tell a hold", want)
			}
			for _, bad := range tc.bad {
				r.msg(tc.topic, bad)
				if rep := r.report("wa"); !named(rep, load.MissingValue, "wa", tc.role, tc.topic) {
					t.Errorf("%q on %s is not reported as missing, naming the load, role and topic: %+v", bad, tc.topic, rep.Conditions)
				}
				r.bus.forget()
				if got := r.pass("wa", load.Command{Kind: load.Level, W: 3000}).Command().W; got != want {
					t.Errorf("with %s %q the load is passed %v W, want the %v W it has with the value readable", tc.role, bad, got, want)
				}
				if got := r.bus.levels("dev/a/set"); len(got) != 0 && got[len(got)-1] != `{"level":3000}` {
					t.Errorf("with %s %q the load was sent %v, want a raise to 3000", tc.role, bad, got)
				}
			}
			for _, edge := range tc.edge {
				r.msg(tc.topic, edge)
				if rep := r.report("wa"); len(rep.Conditions) != 0 {
					t.Errorf("%q on %s, at the edge of what it can be, is reported: %+v", edge, tc.topic, rep.Conditions)
				}
				if got := r.pass("wa", load.Command{Kind: load.Level, W: 3000}).Command().W; got != want {
					t.Errorf("with %s %q at its edge the load is passed %v W, want %v W", tc.role, edge, got, want)
				}
			}
		})
	}
}

// REQ-DEVICE-PROFILE-001.C5: of the roles a profile locates, only run state,
// availability, fault and own draw hold a load at its floor while missing.
func TestOnlyTheRolesControlReliesOnHoldALoadAtItsFloor(t *testing.T) {
	for _, tc := range []struct{ topic, role, bad string }{
		{"dev/a/state", "run_state", `{"mode":"standby"}`},
		{"dev/a/avail", "availability", "maybe"},
		{"dev/a/fault", "fault", "?"},
		{"dev/a/power", "draw", `{"p":"abc"}`},
	} {
		t.Run(tc.role, func(t *testing.T) {
			r := withProgress(t)
			r.msg(tc.topic, tc.bad)
			if w := r.pass("wa", load.Command{Kind: load.Level, W: 3000}).Command().W; w > 1000 {
				t.Errorf("a load with its %s missing was passed %v W, want its floor", tc.role, w)
			}
		})
	}
}
