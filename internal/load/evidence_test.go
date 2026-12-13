package load_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the gate takes from its caller
// nothing a guard judges. A snapshot older than the decision bound by the
// gate's own clock, one another interface read, or one made by hand passes
// nothing: every command is held back unsent, the command in force as it was.
func TestGateHoldsASnapshotNotItsOwnOrTooOld(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	issue := []load.Issued{{Load: "car", Command: level(2300)}}
	for _, c := range []struct {
		name   string
		snap   func(f, other load.Paths) load.Snapshot
		reason load.Reason
	}{
		{"older than the bound", func(f, _ load.Paths) load.Snapshot {
			s := f.Control.Snapshot()
			clockAt(t, f, t0.Add(6*time.Second)) // the bound is 5 s
			return s
		}, load.ReasonLate},
		{"another interface's", func(_, other load.Paths) load.Snapshot { return other.Control.Snapshot() }, load.ReasonForeign},
		{"made by hand", func(load.Paths, load.Paths) load.Snapshot { return load.Snapshot{} }, load.ReasonForeign},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := loadtest.New(report(0, t0))
			f := gate(t, in, m)
			other := gate(t, installation(t, "ocpp-charger", "40", "5000"), loadtest.New(report(0, t0)))
			measure(t, f, grid(-4000, t0))
			measure(t, other, grid(-4000, t0))
			snap := c.snap(f, other)
			for _, by := range []caller{control, commissioning} {
				ps := by(f).Pass(issue, snap, covered)
				if len(ps) != 1 || !ps[0].Held() || ps[0].Reason() != c.reason || ps[0].Command().W != 0 {
					t.Errorf("passed %+v, want held back at the command in force, off (%q)", ps, c.reason)
				}
			}
			if len(m.Sent()) != 0 {
				t.Errorf("a snapshot %s sent %v to the load", c.name, m.Sent())
			}
		})
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, OBL-SAFETY-001.C4: a passed
// command carries the deadline the gate worked out, the snapshot's time plus
// the configured decision bound, and its driver refuses it once that has
// passed by the gate's clock, so an old command is never replayed.
func TestDriverRefusesAnExpiredCommand(t *testing.T) {
	m := loadtest.New(report(0, t0))
	f := gate(t, installation(t, "ocpp-charger", "40", "5000"), m)
	p := passOne(t, f, m, control, level(floorW), grid(-4000, t0), covered, t0)
	want(t, p, floorW, "")
	if dl := t0.Add(5 * time.Second); !p.Deadline().Equal(dl) {
		t.Errorf("the deadline is %v, want the snapshot's time plus the 5 s bound, %v", p.Deadline(), dl)
	}
	clockAt(t, f, t0.Add(5*time.Second))
	if err := m.Send(p); err != nil {
		t.Errorf("a command at its deadline was refused: %v", err)
	}
	clockAt(t, f, t0.Add(5*time.Second+time.Millisecond))
	if err := m.Send(p); !errors.Is(err, load.ErrExpired) {
		t.Errorf("a command past its deadline was replayed (%v)", err)
	}
	if got := len(m.Sent()); got != 2 {
		t.Errorf("the load received %d commands, want the pass's and the one at its deadline", got)
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the gate is built only from a
// configuration the validate command marked accepted; an installation built
// by hand, however complete, builds no interface and commands no load.
func TestHandBuiltConfigurationBuildsNoGate(t *testing.T) {
	ok := installation(t, "ocpp-charger", "40", "5000")
	hand := &config.Installation{Site: ok.Site, Loads: ok.Loads, Tuning: ok.Tuning}
	m := loadtest.New(report(0, t0))
	f, err := load.New(hand, simsite.NewVirtual(t0), &meter{}, map[string]load.Driver{"car": m})
	if err == nil || f.Control != nil || f.Commissioning != nil {
		t.Fatalf("a hand-built configuration built a load interface (%v)", err)
	}
	if len(m.Sent()) != 0 {
		t.Error("a load was commanded from a hand-built configuration")
	}
	if _, err := load.New(nil, simsite.NewVirtual(t0), &meter{}, map[string]load.Driver{"car": m}); err == nil {
		t.Error("no configuration built a load interface")
	}
}

// OBL-SAFETY-001.C8, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the site's
// hard limit applies to every command the gate passes. A lift to a risen floor
// is not a raise, so import headroom does not hold it, but one that would
// break the site's hard limit is lowered to the command in force; so is a
// kept command above it.
func TestFloorLiftHeldToSiteHardLimit(t *testing.T) {
	// A 25 A site; at 230 V the car runs at its floor, 1380 W (6 A), and the
	// van at 4370 W (19 A), 25 A between them.
	in := installation(t, "ocpp-charger", "25", "0")
	van := in.Loads[0]
	van.Name = "van"
	in.Loads = append(in.Loads, van)
	for _, kind := range []load.Kind{load.Level, load.Keep} {
		car, vm := loadtest.New(report(floorW, t0)), loadtest.New(report(4370, t0))
		f := gate(t, in, car, vm)
		ps := passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: level(floorW)}, {Load: "van", Command: level(4370)}},
			grid(-10000, t0), covered, t0)
		want(t, ps[0], floorW, "")
		want(t, ps[1], 4370, "")
		// At 240 V the car's floor is 1440 W (6 A), and the van draws 4600 W
		// (19.17 A): the car is counted at 1380 W (5.75 A), 24.92 A between
		// them, and its lift to the risen floor would take the site to 25.17 A.
		now := t0.Add(5 * time.Second)
		cr, vr := report(floorW, now), report(4600, now)
		cr.Voltage.Value, vr.Voltage.Value = 240, 240
		car.Set(func(x *load.Report) { *x = cr })
		vm.Set(func(x *load.Report) { *x = vr })
		ps = passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: load.Command{Kind: kind, W: 1440}}},
			grid(-10000, now), covered, now)
		if ps[0].Command() != (load.Command{Kind: kind, W: floorW}) || ps[0].Reason() != load.ReasonSiteHardLimit {
			t.Errorf("a %v lift to the risen floor passed %+v (%q), want the command in force, %v W (%q)", kind,
				ps[0].Command(), ps[0].Reason(), floorW, load.ReasonSiteHardLimit)
		}
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, REQ-RAISE-UNDER-CAP-001.C3: a
// path cannot make the gate judge a site reading it chose. The gate reads the
// site's grid reading, with the time it arrived, from the site source the
// interface was built with, here the simulated site's meter, and a pass takes
// no site reading from its caller. A reading in the source gone stale holds a
// start, though the site shows ample surplus now; once the meter delivers a
// fresh one, the same start passes.
func TestGateReadsTheSiteFromItsOwnSource(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	clk := simsite.NewVirtual(t0)
	s := simsite.New(clk)
	s.SetSolar(simsite.Constant(6000))
	s.Measure()
	m := loadtest.New(report(0, t0))
	f, err := load.New(in, clk, s, map[string]load.Driver{"car": m})
	if err != nil {
		t.Fatal(err)
	}
	now := t0.Add(time.Minute) // the site reading's freshness is 50 s
	clk.Skip(now.Sub(t0))
	m.Set(func(x *load.Report) { *x = report(0, now) })
	start := []load.Issued{{Load: "car", Command: level(floorW)}}
	want(t, f.Control.Pass(start, f.Control.Snapshot(), covered)[0], 0, load.ReasonSiteStale)
	s.Measure()
	want(t, f.Control.Pass(start, f.Control.Snapshot(), covered)[0], floorW, "")
	if sent := m.Sent(); len(sent) != 2 || sent[0].Command().W != 0 || sent[1].Command().W != floorW {
		t.Errorf("the load received %v, want off and then its floor", sent)
	}
}
