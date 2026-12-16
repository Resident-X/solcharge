package profiledev_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/load"
)

// ready is a rig whose widget wa is idle, long enough stopped for a start to be
// judged on its merits, with every reading fresh.
func ready(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.healthy()
	r.prime("wa")
	r.prime("sw")
	r.deliver("dev/a/", "0")
	r.deliver("dev/s/", "0")
	r.bus.forget()
	return r
}

// kinds are the conditions of the report that name the load, the role and the
// topic.
func named(rep load.Report, kind load.ConditionKind, load, role, topic string) bool {
	for _, c := range rep.Conditions {
		if c.Kind == kind && strings.Contains(c.Cause, "load "+load) && strings.Contains(c.Cause, "role "+role) && strings.Contains(c.Cause, "topic "+topic) {
			return true
		}
	}
	return false
}

// SOL-ONBOARD-PROFILE-ADAPTER.C2, REQ-DEVICE-PROFILE-001.C5: a value the
// profile locates that is absent, of the wrong type, unmapped or outside its
// plausible range is missing, and reported naming the load, the role and the
// topic; an interpretable value at the edge of its range is not missing, and the
// condition ends when a fresh value that can be interpreted arrives.
func TestAValueThatCannotBeReadThroughItsProfileIsMissingAndReported(t *testing.T) {
	type c struct {
		name, topic, role string
		kind              load.ConditionKind
		bad, edge         []string
		good              string
	}
	cases := []c{
		{"draw absent, wrong type, above and below its range", "dev/a/power", "draw", load.Unreadable,
			[]string{`{"q":1}`, `{"p":"abc"}`, `{"p":5000.5}`, `{"p":-50.5}`, `{"p":null}`, `[1]`}, []string{`{"p":5000}`, `{"p":-50}`}, `{"p":10}`},
		{"run state unmapped or absent", "dev/a/state", "run_state", load.Unreadable,
			[]string{`{"mode":"standby"}`, `{"x":"on"}`, `{"mode":7}`, `not json`}, []string{`{"mode":"on"}`, `{"mode":"off"}`}, `{"mode":"off"}`},
		{"availability unmapped", "dev/a/avail", "availability", load.Unreadable,
			[]string{"maybe", "", "ONLINE"}, []string{"online", "offline"}, "online"},
		{"fault unmapped", "dev/a/fault", "fault", load.Unreadable,
			[]string{"2", "yes"}, []string{"0", "1"}, "0"},
		{"voltage outside its variant's range", "dev/a/volts", "voltage", load.MissingValue,
			[]string{"255.5", "199.5", "abc"}, []string{"255", "200"}, "230"},
		{"energy not a number", "dev/a/energy", "energy", load.MissingValue,
			[]string{"abc", `{"e":1}`}, []string{"0", "12.5"}, "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := ready(t)
			for _, bad := range tc.bad {
				r.msg(tc.topic, bad)
				if rep := r.report("wa"); !named(rep, tc.kind, "wa", tc.role, tc.topic) {
					t.Errorf("%q on %s is not reported as missing, naming the load, role and topic: %+v", bad, tc.topic, rep.Conditions)
				}
				if tc.role == "draw" {
					if v := r.report("wa").Draw.Value; v == v {
						t.Errorf("%q read as the number %v, want it missing", bad, v)
					}
				}
				// ends when an interpretable value arrives
				r.msg(tc.topic, tc.good)
				if rep := r.report("wa"); len(rep.Conditions) != 0 {
					t.Errorf("after %q a good value left the conditions %+v", bad, rep.Conditions)
				}
			}
			for _, edge := range tc.edge {
				r.msg(tc.topic, edge)
				if rep := r.report("wa"); len(rep.Conditions) != 0 {
					t.Errorf("%q on %s, at the edge of what it can be, is reported missing: %+v", edge, tc.topic, rep.Conditions)
				}
			}
			// Only the load whose topic it was is affected.
			r.msg(tc.topic, tc.bad[0])
			if rep := r.report("wb"); len(rep.Conditions) != 0 {
				t.Errorf("wb is reported %+v for wa's bad value", rep.Conditions)
			}
		})
	}
}

// A message the broker marked retained is never taken for a value that arrived:
// it does not end a missing condition, and does not set a state.
func TestARetainedValueDoesNotEndAMissingCondition(t *testing.T) {
	r := ready(t)
	r.msg("dev/a/power", `{"p":"abc"}`)
	r.replay("dev/a/power", `{"p":10}`)
	if !named(r.report("wa"), load.Unreadable, "wa", "draw", "dev/a/power") {
		t.Error("a retained value ended the missing condition")
	}
	r.msg("dev/a/state", `{"mode":"standby"}`)
	r.replay("dev/a/state", `{"mode":"off"}`)
	if !named(r.report("wa"), load.Unreadable, "wa", "run_state", "dev/a/state") {
		t.Error("a retained state ended the missing condition")
	}
}

// SOL-ONBOARD-PROFILE-ADAPTER.C2: a load with a value missing is not started or
// raised on it, and falls to its floor while it stays missing: through the
// gate, with the load running, never a level above the floor reaches the
// device; a command to stop still does.
func TestAMissingValueHoldsALoadAtItsFloor(t *testing.T) {
	for _, tc := range []struct{ name, topic, bad string }{
		{"draw", "dev/a/power", `{"p":"abc"}`},
		{"draw out of range", "dev/a/power", `{"p":5001}`},
		{"state", "dev/a/state", `{"mode":"standby"}`},
		{"availability", "dev/a/avail", "maybe"},
		{"fault", "dev/a/fault", "?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ready(t)
			// not started: from off, a command above the floor is not sent
			r.msg(tc.topic, tc.bad)
			if p := r.pass("wa", load.Command{Kind: load.Level, W: 3000}); p.Command().W > 1000 {
				t.Errorf("a load with its %s missing was passed %+v", tc.name, p.Command())
			}
			for _, s := range r.bus.on("dev/a/set") {
				if s.Payload != `{"level":1000}` && s.Payload != `{"level":0}` {
					t.Errorf("a load with its %s missing was sent %s", tc.name, s.Payload)
				}
			}
		})
	}

	t.Run("a running load falls to its floor", func(t *testing.T) {
		r := ready(t)
		r.pass("wa", load.Command{Kind: load.Level, W: 3000})
		r.msg("dev/a/state", `{"mode":"on"}`)
		r.msg("dev/a/power", `{"p":3000}`)
		r.advance(15 * time.Second)
		r.msg("dev/a/power", `{"p":3000}`)
		r.msg("dev/a/state", `{"mode":"on"}`)
		r.msg("dev/a/power", `{"p":"abc"}`)
		p := r.pass("wa", load.Command{Kind: load.Level, W: 3000})
		got := r.bus.levels("dev/a/set")
		if p.Command().W != 1000 || got[len(got)-1] != `{"level":1000}` {
			t.Errorf("a running load with its draw missing was passed %+v and sent %v, want its floor, 1000 W", p.Command(), got)
		}
		// and a raise is not sent on a state that cannot be read either
		r.msg("dev/a/power", `{"p":1000}`)
		r.msg("dev/a/state", `{"mode":"?"}`)
		r.pass("wa", load.Command{Kind: load.Level, W: 3000})
		got = r.bus.levels("dev/a/set")
		for _, l := range got[1:] {
			if l != `{"level":1000}` {
				t.Errorf("sent %s with the run state missing", l)
			}
		}
	})

	t.Run("an on/off load is never started on a missing value, and is still stopped", func(t *testing.T) {
		r := ready(t)
		r.msg("dev/s/power", "abc")
		r.pass("sw", load.Command{Kind: load.OnOff, W: 2000})
		for _, s := range r.bus.on("dev/s/set") {
			if s.Payload == "ON" {
				t.Error("an on/off load with its draw missing was started")
			}
		}
		r.pass("sw", load.Command{Kind: load.OnOff})
		if got := r.bus.levels("dev/s/set"); len(got) == 0 || got[len(got)-1] != "OFF" {
			t.Errorf("a stop was not sent to an on/off load with a value missing: %v", got)
		}
	})
}

// SOL-ONBOARD-PROFILE-ADAPTER.C2: a decision judges the one snapshot of readings
// taken for it, so a value arriving mid-decision counts from the next.
func TestAValueArrivingMidDecisionCountsFromTheNext(t *testing.T) {
	r := ready(t)
	snap := r.paths.Control.Snapshot()
	r.msg("dev/a/power", `{"p":"abc"}`)
	if rep, _ := snap.Report("wa"); len(rep.Conditions) != 0 || rep.Draw.Value != 0 {
		t.Errorf("the snapshot taken before the value arrived changed: %+v", rep)
	}
	if rep, _ := r.paths.Control.Snapshot().Report("wa"); !named(rep, load.Unreadable, "wa", "draw", "dev/a/power") {
		t.Errorf("the next snapshot does not hold the missing value: %+v", rep.Conditions)
	}
}
