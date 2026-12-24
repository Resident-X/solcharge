package ocpp_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM, REQ-LINK-ESTABLISHMENT-001.C2: a
// charger whose clock is set but which sends no timestamp that can be read,
// and ignores the time it is given, never proves its clock is within the
// tolerated skew: its fail-safe stays unconfirmed, naming the clock, and it
// is held at no more than its floor.
func TestUnreadableTimestampsLeaveFailSafeUnconfirmed(t *testing.T) {
	for _, c := range []struct {
		name string
		text func(time.Time) string
	}{
		{"unparseable", func(time.Time) string { return "not a time" }},
		{"missing", func(time.Time) string { return "" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.cp.SetClockSkew(-3 * time.Minute) // it ignores the time it is given
			r.cp.ReplaceTimestamps(c.text)
			r.connect(r.cp)
			r.advance(r.inst.Loads()[0].FailSafeConfirmTime+5*time.Second, 5*time.Second)
			rep := r.d.Report()
			if rep.FailSafeConfirmed() || !has(rep, load.FailSafeUnconfirmed) {
				t.Fatalf("with no timestamp that can be read: %+v, want the fail-safe unconfirmed", rep)
			}
			for _, cd := range rep.Conditions {
				if cd.Kind == load.FailSafeUnconfirmed && !strings.Contains(cd.Cause, "timestamp") {
					t.Errorf("the cause %q does not name the timestamps", cd.Cause)
				}
				// OBL-USABILITY-001.C1: no mismatch was observed, so the person
				// is told of no clock.
				if cd.Kind == load.FailSafeUnconfirmed && (cd.Words != "" || cd.Since.IsZero()) {
					t.Errorf("the person is told %q, since %v", cd.Words, cd.Since)
				}
			}
			k := len(r.cp.Calls())
			if p := r.pass(amps(16), core.BindingLatest); p.Command().W > floorA*volts {
				t.Errorf("passed %+v (%s), want no more than the floor", p.Command(), p.Reason())
			}
			noneAboveFloor(t, r, k, "with no timestamp that can be read")
			// Readable timestamps within the skew, once its clock keeps the
			// time it is given, confirm it.
			r.cp.SetClockSkew(0)
			r.cp.ReplaceTimestamps(nil)
			r.cp.Beat()
			r.settle()
			r.advance(15*time.Second, 5*time.Second)
			if rep := r.d.Report(); !rep.FailSafeConfirmed() {
				t.Errorf("with readable timestamps within the skew: %+v, want the fail-safe confirmed", rep)
			}
		})
	}
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM: a charger that samples its draw
// per phase is counted at the sum over its phases, never at one phase's draw;
// where it gives an unphased total as well, the total is taken.
func TestPerPhaseMeterValuesSummed(t *testing.T) {
	for _, c := range []struct {
		name   string
		phases int
		totals bool
	}{
		{"three phases", 3, false},
		{"two phases", 2, false},
		{"three phases with totals", 3, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.use(r.newCP("wallbox", "", func(o *simcp.Options) { o.PhaseSamples, o.PhaseTotals = c.phases, c.totals }))
			r.running(16)
			rep := r.d.Report()
			if want := 16 * volts; math.Abs(rep.Draw.Value-want) > 1e-6 {
				t.Errorf("the draw is %v W, want %v W summed over its phases", rep.Draw.Value, want)
			}
			if math.Abs(rep.Voltage.Value-volts) > 1e-9 {
				t.Errorf("the voltage is %v V, want %v V", rep.Voltage.Value, volts)
			}
		})
	}
}
