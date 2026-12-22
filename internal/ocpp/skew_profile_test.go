package ocpp_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
)

// skewOf is the clock skew the rig's charger driver tolerates, and the
// fail-safe time its commands lapse within.
func skewOf(r *rig) (skew, failSafe time.Duration) {
	ld := r.inst.Load(0)
	return time.Duration(float64(ld.FailSafeAfter) * r.inst.Tuning().ClockSkewShare), ld.FailSafeAfter
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM, DEC-CHARGER-ADMISSION-AND-PAUSE
// (positive, boundary): a command is in force on a charger the moment it is
// sent, whatever the offset of its clock within the tolerated skew, so a pause
// by a zero-amp limit stops the draw at once and a charger that is behind
// is not left at the fail-safe floor by the profile it replaced: behind by one
// second, and behind by the whole tolerated skew.
func TestACommandIsInForceAtOnceOnAChargerWhoseClockIsBehind(t *testing.T) {
	probe := newRig(t)
	skew, _ := skewOf(probe)
	for _, c := range []struct {
		name   string
		offset time.Duration
	}{
		{"positive: behind by one second", -time.Second},
		{"boundary: behind by the whole tolerated skew", -skew},
		{"ahead by the whole tolerated skew", skew},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.cp.SetClockSkew(c.offset)
			r.running(16) // fails at once if a 16 A command is not in force: the floor governs
			k := len(r.cp.Calls())
			r.pass(amps(0), core.BindingNoSustainedSurplus)
			if got := limits(t, r.cp, k); len(got) != 1 || got[0] != 0 {
				t.Fatalf("sent %v, want one zero limit", got)
			}
			if got := r.cp.DrawW(time.Time{}); got != 0 {
				t.Errorf("the charger draws %v W under a zero-amp command just sent, want none", got)
			}
		})
	}
}

// OBL-SAFETY-001.C4, DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM: a command
// lapses to the charger's fail-safe no later than the declared fail-safe time
// after it was sent, by the system's clock, for a charger whose clock is behind
// by the tolerated skew and for one ahead by it (boundary), and a second
// before the lapse the command is still in force (near-miss).
func TestACommandLapsesWithinTheFailSafeTimeWhateverTheChargersOffset(t *testing.T) {
	probe := newRig(t)
	skew, failSafe := skewOf(probe)
	lapse := failSafe - skew
	for _, c := range []struct {
		name   string
		offset time.Duration
		want   time.Duration // when it lapses after it was sent, by the system's clock
	}{
		{"behind by the tolerated skew", -skew, lapse + skew},
		{"ahead by the tolerated skew", skew, lapse - skew},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.cp.SetClockSkew(c.offset)
			r.running(16)
			if err := r.paths.Commissioning.StopRefresh("charger", true); err != nil {
				t.Fatal(err)
			}
			r.pass(amps(14), core.BindingLatest)
			sent := r.clk.Now()
			if c.want > failSafe {
				t.Fatalf("the test's own expectation %v is after the fail-safe time %v", c.want, failSafe)
			}
			var lapsedAt time.Duration
			for el := time.Second; el <= failSafe+time.Minute; el += time.Second {
				r.clk.Advance(time.Second)
				if r.cp.LimitA() <= floorA {
					lapsedAt = r.clk.Now().Sub(sent)
					break
				}
			}
			if lapsedAt == 0 || lapsedAt > failSafe {
				t.Fatalf("the command lapsed %v after it was sent, want within the fail-safe time %v", lapsedAt, failSafe)
			}
			if lapsedAt != c.want {
				t.Errorf("the command lapsed %v after it was sent, want %v", lapsedAt, c.want)
			}
		})
	}
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM (boundary, non-integral skew): where
// the tolerated skew is not a whole number of seconds (here 3.69 s), a charger
// behind by it, to the whole second, has the command in force at once, and the
// command still lapses within the fail-safe time for it and for one ahead by
// the skew, the instants the whole-second schedule allows.
func TestACommandOnANonIntegralSkewIsInForceAndLapsesInTime(t *testing.T) {
	setup := func(t *testing.T, offset time.Duration) (*rig, time.Duration, time.Duration) {
		r := newRig(t, "# tuning:\n", "tuning:\n  clock_skew_share: 0.0123\n#")
		skew, failSafe := skewOf(r)
		if skew%time.Second == 0 {
			t.Fatalf("the skew %v is whole seconds: the test has no non-integral case", skew)
		}
		return r, skew, failSafe
	}
	for _, behind := range []bool{true, false} {
		name := "ahead by the skew in whole seconds"
		if behind {
			name = "behind by the skew in whole seconds"
		}
		t.Run(name, func(t *testing.T) {
			r, skew, failSafe := setup(t, 0)
			// The largest whole-second offset within the skew: the
			// charger's own timestamps are in whole seconds, so none
			// finer is read.
			off := skew.Truncate(time.Second)
			if behind {
				off = -off
			}
			r.cp.SetClockSkew(off)
			r.running(16)
			r.pass(amps(0), core.BindingNoSustainedSurplus)
			if got := r.cp.DrawW(time.Time{}); got != 0 {
				t.Errorf("the charger draws %v W under a zero-amp command just sent", got)
			}
			if err := r.paths.Commissioning.StopRefresh("charger", true); err != nil {
				t.Fatal(err)
			}
			r.pass(amps(14), core.BindingLatest)
			sent := r.clk.Now()
			var lapsedAt time.Duration
			for el := time.Second; el <= failSafe+time.Minute; el += time.Second {
				r.clk.Advance(time.Second)
				if r.cp.LimitA() <= floorA {
					lapsedAt = r.clk.Now().Sub(sent)
					break
				}
			}
			if lapsedAt == 0 || lapsedAt > failSafe {
				t.Fatalf("the command lapsed %v after it was sent, want within the fail-safe time %v", lapsedAt, failSafe)
			}
		})
	}
}
