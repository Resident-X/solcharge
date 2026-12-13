package load_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// REQ-RAISE-UNDER-CAP-001.C2: a load still moving toward an earlier command
// counts, for the headroom, at no more than it can draw: a load cut to its
// floor and still drawing its earlier 3000 W is counted at its floor.
func TestGateCountsMovingLoadAtItsCommand(t *testing.T) {
	m := loadtest.New(report(3000, t0))
	f := gate(t, installation(t, "ocpp-charger", "40", "5000"), m)
	want(t, passOne(t, f, m, load.Control, level(floorW), grid(-3000, t0), covered, t0), floorW, "")
	at := t0.Add(2 * time.Second)
	m.Set(func(r *load.Report) { *r = report(3000, at) })
	// 5000 W limit, 4500 W import: counted at 1380 W the load may draw 1880 W
	// in all; counted at the 3000 W it still draws it could draw 3500 W.
	want(t, passOne(t, f, m, load.Control, level(2300), grid(4500, at), covered, at), floorW, load.ReasonHeadroom)
	m.Set(func(r *load.Report) { *r = report(3000, at) })
	want(t, passOne(t, f, m, load.Control, level(1840), grid(4500, at), covered, at), 1840, "")
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the gate is built only from a
// configuration the validate command accepts, so a refused configuration
// commands no load.
func TestRefusedConfigurationBuildsNoGate(t *testing.T) {
	in, rep := config.Parse([]byte(`site: {hard_limit_a: 40}`), device.Compiled())
	if len(rep) == 0 {
		t.Fatal("the broken file was accepted")
	}
	m := loadtest.New(report(0, t0))
	f, err := load.New(in, map[string]load.Driver{"car": m})
	if err == nil || f != nil {
		t.Fatalf("a refused configuration built a load interface (%v)", err)
	}
	if len(m.Sent()) != 0 {
		t.Error("a load was commanded from a refused configuration")
	}
	// An accepted one with a driver missing, or one for a load it does not
	// describe, builds none either.
	ok := installation(t, "ocpp-charger", "40", "5000")
	if _, err := load.New(ok, map[string]load.Driver{}); err == nil {
		t.Error("a load with no driver was accepted")
	}
	if _, err := load.New(ok, map[string]load.Driver{"car": m, "boat": m}); err == nil {
		t.Error("a driver for a load the configuration does not describe was accepted")
	}
}

// REQ-LINK-ESTABLISHMENT-001.C2, REQ-RAISE-UNDER-CAP-001.C3,
// DEF-STALE-MEASUREMENT: a load whose fail-safe is not confirmed armed for its
// current link gets no more than its floor; while the site's import reading
// is stale nothing is started or raised and the command in force passes, so
// guaranteed draw already running continues; while the load's own draw
// reading is stale it gets no more than its floor. Each hold acts on a raise
// or start the core requests.
func TestGateHoldsUncertainLoadsBack(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	staleGrid := grid(-3000, t0.Add(-60*time.Second))

	t.Run("fail-safe not confirmed for the current link", func(t *testing.T) {
		r := report(0, t0)
		r.FailSafeArmed = r.Link.Add(-time.Hour) // armed on an earlier link only
		m := loadtest.New(r)
		f := gate(t, in, m)
		want(t, passOne(t, f, m, load.Control, level(3000), grid(-4000, t0), covered, t0), floorW, load.ReasonFailSafe)
	})
	t.Run("site reading stale: no start", func(t *testing.T) {
		m := loadtest.New(report(0, t0))
		f := gate(t, in, m)
		want(t, passOne(t, f, m, load.Control, level(floorW), staleGrid, covered, t0), 0, load.ReasonSiteStale)
	})
	t.Run("site reading stale: no raise, running draw continues", func(t *testing.T) {
		m := loadtest.New(report(3000, t0))
		f := gate(t, in, m)
		want(t, passOne(t, f, m, load.Control, level(3000), grid(-1000, t0), covered, t0), 3000, "")
		at := t0.Add(5 * time.Second)
		m.Set(func(r *load.Report) { *r = report(3000, at) })
		want(t, passOne(t, f, m, load.Control, level(3450), staleGrid, covered, at), 3000, load.ReasonSiteStale)
		m.Set(func(r *load.Report) { *r = report(3000, at) })
		want(t, passOne(t, f, m, load.Control, level(3000), staleGrid, covered, at), 3000, "")
	})
	t.Run("own draw reading stale", func(t *testing.T) {
		m := loadtest.New(report(0, t0.Add(-30*time.Second)))
		f := gate(t, in, m)
		want(t, passOne(t, f, m, load.Control, level(3000), grid(-4000, t0), covered, t0), floorW, load.ReasonDrawStale)
	})
}

// DEF-STALE-MEASUREMENT: freshness is judged by the core's own rule, which
// never reads a source's clock: a source whose clock is hours out gets the
// same verdict as one whose clock is right, fresh or stale.
func TestGateIgnoresSourceClocks(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	for _, age := range []time.Duration{0, 60 * time.Second} {
		var got []load.Passed
		for _, skew := range []time.Duration{0, -3 * time.Hour, 5 * time.Hour} {
			r := report(0, t0.Add(-age/2))
			r.Draw.SourceTime = r.Draw.Received.Add(skew)
			g := grid(-4000, t0.Add(-age))
			g.Grid.SourceTime = g.Grid.Received.Add(skew)
			m := loadtest.New(r)
			got = append(got, passOne(t, gate(t, in, m), m, load.Control, level(3000), g, covered, t0))
		}
		for _, p := range got[1:] {
			if p.Command() != got[0].Command() || p.Reason() != got[0].Reason() {
				t.Errorf("readings %s old: a skewed source clock gives %v (%q), a right one %v (%q)", age,
					p.Command(), p.Reason(), got[0].Command(), got[0].Reason())
			}
		}
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: for the control mode the gate
// neither starts nor raises a load with no covering commissioning pass; the
// commissioning check, which runs before a pass exists, is exempt from that
// hold only and still meets every other rule of the gate.
func TestCommissioningPassCoversControlOnly(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	run := func(by load.Caller, w float64, passes map[string]bool) load.Passed {
		m := loadtest.New(report(0, t0))
		return passOne(t, gate(t, in, m), m, by, level(w), grid(-4000, t0), passes, t0)
	}
	want(t, run(load.Control, 2300, nil), 0, load.ReasonNoPass)
	want(t, run(load.Control, 2300, map[string]bool{"car": false}), 0, load.ReasonNoPass)
	want(t, run(load.Control, 2300, covered), 2300, "")
	want(t, run(load.Commissioning, 2300, nil), 2300, "")
	want(t, run(load.Commissioning, maxW+stepW, nil), 0, load.ReasonHardLimit)
}

// DEC-LOAD-INTERFACE-SERVES-EVERY-LOAD-KIND: a driver accepts only a command
// the gate passed; a command made any other way is refused.
func TestDriverAcceptsOnlyPassedCommands(t *testing.T) {
	m := loadtest.New(report(0, t0))
	if err := m.Send(load.Passed{}); err == nil {
		t.Error("an in-memory load accepted a command the gate did not pass")
	}
	if len(m.Sent()) != 0 {
		t.Error("a command the gate did not pass reached the load")
	}
	p := passOne(t, gate(t, installation(t, "ocpp-charger", "40", "5000"), m), m, load.Commissioning, level(floorW),
		grid(-4000, t0), nil, t0)
	if !p.Valid() {
		t.Error("the gate's own command is not valid")
	}
}

// DEC-LOAD-INTERFACE-SERVES-EVERY-LOAD-KIND: the interface carries a command
// for every load kind, and the core's commands map onto it both ways.
func TestCommandKinds(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	for _, c := range []struct {
		cmd  load.Command
		want float64
	}{
		{load.Command{Kind: load.Level, W: 2300}, 2300},
		{load.Command{Kind: load.OnOff, W: 2300}, 2300},
		{load.Command{Kind: load.OnOff}, 0},
		{load.Command{Kind: load.Keep, W: floorW}, floorW},
		{load.Command{Kind: load.None}, 0},
	} {
		m := loadtest.New(report(0, t0))
		p := passOne(t, gate(t, in, m), m, load.Control, c.cmd, grid(-4000, t0), covered, t0)
		if p.Command().Kind != c.cmd.Kind || p.Command().W != c.want {
			t.Errorf("issued %+v: passed %+v", c.cmd, p.Command())
		}
		if c.cmd.Kind != load.OnOff {
			if back := load.FromCore(c.cmd.Core()); back != c.cmd {
				t.Errorf("%+v does not map onto the core's command and back: %+v", c.cmd, back)
			}
		}
	}
}
