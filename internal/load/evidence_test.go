package load_test

import (
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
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
// configuration the validate command accepted; one built by hand, empty or
// whole, builds no interface and commands no load.
func TestHandBuiltConfigurationBuildsNoGate(t *testing.T) {
	m := loadtest.New(report(0, t0))
	for _, hand := range []*config.Installation{nil, {}, new(config.Installation)} {
		f, err := load.New(hand, simsite.NewVirtual(t0), &meter{}, map[string]load.Driver{"car": m})
		if err == nil || f.Control != nil || f.Commissioning != nil {
			t.Fatalf("a configuration built by hand built a load interface (%v)", err)
		}
	}
	if len(m.Sent()) != 0 {
		t.Error("a load was commanded from a configuration built by hand")
	}
}

// startOverSite passes a 3000 W start of the car, 13 A at 230 V, through a
// gate whose configuration sets a 10 A site hard limit and a 20 A load hard
// limit, and wants it cut for the site's hard limit, nothing sent but off.
func startOverSite(t *testing.T, f load.Paths, m *loadtest.Memory) {
	t.Helper()
	want(t, passOne(t, f, m, control, level(3000), grid(-8000, t0), covered, t0), 0, load.ReasonSiteHardLimit)
}

// loosen edits every value a caller holds of an accepted configuration, as
// far as it can reach: the copies its accessors give, the declaration's
// records inside them, and the device declaration the registry was given.
func loosen(in *config.Installation, decl *device.Declaration) {
	s := in.Site()
	s.HardLimitA, s.Grid.Freshness = 1000, time.Hour
	tu := in.Tuning()
	tu.DecisionBound = time.Hour
	for _, l := range in.Loads() {
		l.HardLimitA, l.Draw.Freshness = 1000, time.Hour
		l.Declaration.Max = 1000
		l.Declaration.Protections.MinOff = 0
		l.Declaration.FailSafe.MaxLevel = 1000
		l.Declaration.Variants[0].MinV = 1
	}
	decl.Max = 1000
	decl.Protections.MinOn, decl.Protections.MinOff = 0, 0
	decl.FailSafe.MaxLevel = 1000
	decl.Variants[0].MinV = 1
}

// tenAmpSite is the fixture accepted with a 10 A site hard limit and no
// import limit, read against a registry given a declaration of its own that
// the test may edit, which it returns.
func tenAmpSite(t *testing.T) (*config.Installation, device.Declaration) {
	t.Helper()
	decl := protectedCharger()
	decl.Variants = slices.Clone(decl.Variants)
	decl.FailSafe = &device.FailSafe{After: decl.FailSafe.After, MaxLevel: decl.FailSafe.MaxLevel}
	reg, err := device.NewRegistry(decl)
	if err != nil {
		t.Fatal(err)
	}
	f := strings.NewReplacer("TYPE", decl.Type, "SITE_A", "10", "LIMIT_W", "0").Replace(fixture)
	in, rep := config.Parse([]byte(f), reg)
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	return in, decl
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, OBL-SAFETY-001.C8: no caller
// can make the gate judge by values the validate command did not accept. A
// copy of an accepted configuration carries only the values it was accepted
// with, and what its accessors hand out are copies, so a copy edited as far
// as a caller can reach builds a gate that judges the accepted values: the
// 3000 W start on the 10 A site stays cut for the site's hard limit.
func TestCopiedConfigurationCannotBeLoosened(t *testing.T) {
	ok, decl := tenAmpSite(t)
	before := ok.Load(0)
	cp := *ok
	loosen(&cp, &decl)
	if !reflect.DeepEqual(cp.Load(0), before) || cp.Site().HardLimitA != 10 || cp.Tuning().DecisionBound != 5*time.Second {
		t.Fatalf("an edit a caller made reached the configuration: %+v", cp.Load(0))
	}
	m := loadtest.New(report(0, t0))
	startOverSite(t, gate(t, &cp, m), m)
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, OBL-SAFETY-001.C8: the gate
// keeps its own copy of the configuration it was built from, so nothing its
// caller holds afterwards changes what it judges by: after every value the
// caller can reach is edited, the 3000 W start on the 10 A site stays cut for
// the site's hard limit, and its deadline is still the configured bound.
func TestConfigurationEditedAfterTheGateChangesNothing(t *testing.T) {
	in, decl := tenAmpSite(t)
	before := in.Load(0)
	m := loadtest.New(report(0, t0))
	f := gate(t, in, m)
	loosen(in, &decl)
	if !reflect.DeepEqual(in.Load(0), before) {
		t.Fatalf("an edit the caller made reached the configuration: %+v", in.Load(0))
	}
	startOverSite(t, f, m)
	measure(t, f, grid(-8000, t0))
	snap := f.Control.Snapshot()
	if p := f.Control.Pass([]load.Issued{{Load: "car", Command: level(floorW)}}, snap, covered)[0]; !p.Deadline().Equal(t0.Add(5 * time.Second)) {
		t.Errorf("the deadline is %v, want the snapshot's time plus the configured 5 s bound", p.Deadline())
	}
}

// REQ-DECISION-TIMING-001, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the
// control loop and the gate decide by one decision bound, the configured one:
// the loop takes it from the load interface, and the gate's deadline is the
// snapshot's time plus the same value.
func TestLoopAndGateShareOneBound(t *testing.T) {
	in := installationOf(t, strings.NewReplacer("TYPE", "ocpp-charger", "SITE_A", "40", "LIMIT_W", "5000").Replace(fixture)+
		"tuning:\n  decision_bound: 2s\n")
	m := loadtest.New(report(0, t0))
	f := gate(t, in, m)
	l := loop.New(loop.Options{Clock: load.ClockOf(f), Loads: f.Control, Log: io.Discard})
	if l.Bound() != 2*time.Second || f.Control.DecisionBound() != 2*time.Second {
		t.Fatalf("the loop decides within %s and the gate within %s, want both the configured 2s", l.Bound(), f.Control.DecisionBound())
	}
	p := passOne(t, f, m, control, level(floorW), grid(-4000, t0), covered, t0)
	if dl := t0.Add(l.Bound()); !p.Deadline().Equal(dl) {
		t.Errorf("the deadline is %v, want the snapshot's time plus the loop's bound, %v", p.Deadline(), dl)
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
	in := installation(t, "ocpp-charger", "25", "0").WithLoadAs(0, "van")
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
