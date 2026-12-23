package load_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// fixtureOf is the fixture for a charger of device type typ, with each old
// string replaced by the new one that follows it.
func fixtureOf(typ string, edits ...string) string {
	f := strings.NewReplacer("TYPE", typ, "SITE_A", "40", "LIMIT_W", "0").Replace(fixture)
	for i := 0; i+1 < len(edits); i += 2 {
		f = strings.Replace(f, edits[i], edits[i+1], 1)
	}
	return f
}

// REQ-DEVICE-DECLARATION-001.C2: a state a device type declares it cannot
// report is taken as unconfirmed whatever its driver says: its run state as
// unknown and its fail-safe as not confirmed armed, so the gate holds it at
// no more than its floor. The same report from a device type that declares
// both reported passes as issued.
func TestUnreportedStatesTakenAsUnconfirmed(t *testing.T) {
	blind := device.Charger
	blind.Type = "blind-charger"
	blind.States = []device.Report{{Name: "run state"}, {Name: "availability", Reported: true},
		{Name: "fault", Reported: true}, {Name: "fail-safe armed"}}
	reg, err := device.NewRegistry(device.Charger, blind)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		typ   string
		blind bool
	}{{"ocpp-charger", false}, {"blind-charger", true}} {
		inst, rep := config.Parse([]byte(fixtureOf(c.typ)), reg)
		if len(rep) > 0 {
			t.Fatal(rep.Error())
		}
		m := loadtest.New(report(3000, t0))
		f := gate(t, inst, m)
		clockAt(t, f, t0)
		snap := f.Control.Snapshot()
		got, _ := snap.Report("car")
		in := snap.Inputs("car")
		if c.blind != (got.RunState == protect.Unknown) || c.blind != !got.FailSafeConfirmed() || c.blind != !in.FailSafeConfirmed ||
			c.blind != (in.RunState == protect.Unknown) {
			t.Errorf("%s: the snapshot reads run state %v, fail-safe confirmed %v", c.typ, got.RunState, got.FailSafeConfirmed())
		}
		p := passOne(t, f, m, control, level(3450), grid(-4000, t0), covered, t0)
		switch {
		case c.blind && (p.Command().W > floorW || p.Reason() != load.ReasonFailSafe):
			t.Errorf("%s: passed %+v (%s), want no more than the floor", c.typ, p.Command(), p.Reason())
		case !c.blind && p.Command().W != 3450:
			t.Errorf("%s: passed %+v (%s), want it as issued", c.typ, p.Command(), p.Reason())
		}
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a passed command carries the
// binding its path named and its level in the device's own unit, rounded down
// to a whole step, so a driver never rounds it upward.
func TestPassedCarriesBindingAndDeviceLevel(t *testing.T) {
	inst := installation(t, "ocpp-charger", "40", "0")
	m := loadtest.New(report(3000, t0))
	f := gate(t, inst, m)
	for _, c := range []struct {
		w, level float64
	}{{3680, 16}, {3700, 16}, {3795, 16.5}, {floorW, 6}, {0, 0}} {
		ps := passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: level(c.w), Binding: core.BindingLatest}},
			grid(-6000, t0), covered, t0)
		if ps[0].Binding() != core.BindingLatest || ps[0].Level() != c.level || ps[0].Command().W != c.w {
			t.Errorf("%v W: passed %+v, binding %q, level %v; want level %v A", c.w, ps[0].Command(), ps[0].Binding(),
				ps[0].Level(), c.level)
		}
		if ps[0].Level()*230 > ps[0].Command().W+1e-6 {
			t.Errorf("%v W: level %v A is above the command", c.w, ps[0].Level())
		}
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE: only a zero passed as issued under the
// core's no-sustained-surplus binding, to a running load configured to hold
// at its floor, on a confirmed fail-safe and a fresh draw, is marked to hold
// at the floor; once sent, the floor is the command in force the gate
// reports. Any other stop, or the same stop to a load configured to pause by a
// zero limit or not running, is a stop.
func TestHoldAtFloorOnlyWhereItApplies(t *testing.T) {
	hold := fixtureOf("ocpp-charger", "    charge_point_id: cp-1\n", "    charge_point_id: cp-1\n    pause_method: hold-floor\n")
	for _, c := range []struct {
		name    string
		file    string
		drawW   float64
		binding core.Binding
		stale   bool
		held    bool
	}{
		{"surplus fade, hold-floor", hold, 3000, core.BindingNoSustainedSurplus, false, true},
		{"surplus fade, zero-limit", fixtureOf("ocpp-charger"), 3000, core.BindingNoSustainedSurplus, false, false},
		{"import cut, hold-floor", hold, 3000, core.BindingImportCut, false, false},
		{"fault, hold-floor", hold, 3000, core.BindingFault, false, false},
		{"stale draw, hold-floor", hold, 3000, core.BindingNoSustainedSurplus, true, false},
		{"not running, hold-floor", hold, 0, core.BindingNoSustainedSurplus, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			inst := installationOf(t, c.file)
			m := loadtest.New(report(c.drawW, t0))
			f := gate(t, inst, m)
			passOne(t, f, m, control, level(c.drawW), grid(-4000, t0), covered, t0)
			now := t0.Add(5 * time.Second)
			r := report(c.drawW, now)
			if c.stale {
				r.Draw.Received = now.Add(-time.Hour)
			}
			m.Set(func(x *load.Report) { *x = r })
			ps := passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: level(0), Binding: c.binding}}, grid(-4000, now),
				covered, now)
			floor, held := ps[0].HoldAtFloor()
			if held != c.held {
				t.Fatalf("held at the floor %v, want %v: %+v (%s)", held, c.held, ps[0].Command(), ps[0].Reason())
			}
			if held && (floor != 6 || ps[0].Command().W != floorW || ps[0].Reason() != load.ReasonHeldAtFloor || ps[0].Level() != 6) {
				t.Errorf("held: floor %v A, passed %+v (%s) at level %v", floor, ps[0].Command(), ps[0].Reason(), ps[0].Level())
			}
			// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a hold at the
			// floor is sent the floor.
			if w := f.Control.Snapshot().SentW("car"); held && w != floorW {
				t.Errorf("held: %v W sent, want the floor %v W", w, floorW)
			}
			if !held && ps[0].Command().W != 0 && !c.stale {
				t.Errorf("a stop passed as %+v (%s)", ps[0].Command(), ps[0].Reason())
			}
		})
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE, REQ-LINK-ESTABLISHMENT-001.C2: a passed
// command carries the link establishment the gate judged it against, and a
// driver whose load has since linked anew refuses it, so a raise judged on one
// link's confirmed fail-safe never reaches another link. The gate reports it
// not delivered and leaves the command in force as it was.
func TestPassedCarriesItsLinkAndIsRefusedOnAnother(t *testing.T) {
	inst := installation(t, "ocpp-charger", "40", "0")
	m := loadtest.New(report(3000, t0))
	f := gate(t, inst, m)
	p := passOne(t, f, m, control, level(3450), grid(-6000, t0), covered, t0)
	if r, _ := f.Control.Snapshot().Report("car"); !p.Link().Equal(r.Link) || p.Link().IsZero() {
		t.Fatalf("the passed command carries link %v, want the snapshot's %v", p.Link(), r.Link)
	}
	if err := m.AcceptsOn(p, p.Link().Add(time.Second)); err != load.ErrStaleLink {
		t.Errorf("a command judged on one link is accepted on another: %v", err)
	}
	// The load links anew between the snapshot and the send: the new link's
	// fail-safe is not confirmed.
	at := t0.Add(time.Second)
	clockAt(t, f, at)
	measure(t, f, grid(-6000, at))
	snap := f.Control.Snapshot()
	m.Set(func(r *load.Report) { r.Link, r.FailSafeArmed = at, time.Time{} })
	before := len(m.Sent())
	ps := f.Control.Pass([]load.Issued{{Load: "car", Command: level(3680)}}, snap, covered)
	if len(m.Sent()) != before {
		t.Fatalf("a command judged on the earlier link reached the new one: %+v", m.Sent()[before:])
	}
	if ps[0].Reason() != load.ReasonNotDelivered || ps[0].Command() != p.Command() {
		t.Errorf("passed %+v (%s), want the command in force %+v, not delivered", ps[0].Command(), ps[0].Reason(), p.Command())
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a copy of an earlier passed
// command replayed after a later one for the same load (a cut) is refused as
// superseded, within its deadline and on the same link, and nothing reaches
// the load; the later command itself may still be re-sent.
func TestOlderPassedRefusedAfterNewer(t *testing.T) {
	inst := installation(t, "ocpp-charger", "40", "0")
	m := loadtest.New(report(3000, t0))
	f := gate(t, inst, m)
	raise := passOne(t, f, m, control, level(3450), grid(-6000, t0), covered, t0)
	at := t0.Add(time.Second)
	cut := passOne(t, f, m, control, level(0), grid(-6000, at), covered, at)
	if cut.Command().W != 0 || !cut.Link().Equal(raise.Link()) || at.After(raise.Deadline()) {
		t.Fatalf("the cut passed %+v (%s), want 0 on the raise's link within its deadline", cut.Command(), cut.Reason())
	}
	before := len(m.Sent())
	if err := m.Send(raise); !errors.Is(err, load.ErrSuperseded) {
		t.Errorf("the earlier raise replayed after the cut: %v, want it refused as superseded", err)
	}
	if sent := m.Sent(); len(sent) != before || sent[len(sent)-1].Command() != cut.Command() {
		t.Errorf("after the replay the load received %+v, want the cut in force", sent[before-1:])
	}
	if err := m.Send(cut); err != nil {
		t.Errorf("a re-send of the newest command was refused: %v", err)
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a command the gate passed for
// one load is refused by another load's driver on the same interface, even
// where the two loads' links were established at the same instant of the
// virtual clock, so the link check alone would not tell them apart.
func TestPassedForAnotherLoadRefused(t *testing.T) {
	inst := installation(t, "ocpp-charger", "40", "0")
	car := loadtest.New(report(3000, t0))
	van := loadtest.New(report(3000, t0))
	f := gate(t, inst, car)
	if !load.BindAnother(f, "van", van) {
		t.Fatal("the second driver could not be bound")
	}
	p := passOne(t, f, car, control, level(3450), grid(-6000, t0), covered, t0)
	if vr := van.Report(); !vr.Link.Equal(p.Link()) {
		t.Fatalf("the van's link %v does not coincide with the car's command's %v", vr.Link, p.Link())
	}
	if err := van.Send(p); !errors.Is(err, load.ErrNotPassed) {
		t.Errorf("the car's command was accepted by the van's driver: %v", err)
	}
	if got := van.Sent(); len(got) != 0 {
		t.Errorf("the van received %+v", got)
	}
}
