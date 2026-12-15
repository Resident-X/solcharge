package load_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// lostCountCase is one path to a lost load: how it came to be lost, and what
// its last known command and measured draw are.
type lostCountCase struct {
	name string
	// commanded: the load was commanded by a real decision and a real gate pass
	// at t0, at this watts, before it fell silent. restart: the gate and the core
	// are new (state lost) when it is first seen lost.
	commandedW float64
	restart    bool
	// drawW is the draw its last report carried; noDraw says it carried none.
	drawW  float64
	noDraw bool
}

// REQ-LOST-LOAD-001.C2, REQ-LOST-LOAD-001.C4, OBL-SAFETY-001.C8: the decision
// step and the gate count a lost load by the one rule, on every path to it
// (lost after a command, found lost on the first tick, restart with the load
// lost, lost with no draw reading), at a fail-safe time minus a moment,
// exactly at it and past it, and a re-tick on the same readings changes
// nothing.
func TestLostLoadCountedAlikeByCoreAndGateOnEveryPath(t *testing.T) {
	const failSafe = 5 * time.Minute
	for _, c := range []lostCountCase{
		{name: "lost after a command, measured above it", commandedW: 3000, drawW: 3400},
		{name: "lost after a command, measured below it", commandedW: 3000, drawW: 1500},
		{name: "found lost on the first tick, before any command", drawW: 1000},
		{name: "restart with the load lost", commandedW: 3000, drawW: 1500, restart: true},
		{name: "lost before any command, no draw reading", noDraw: true},
		{name: "restart with the load lost, no draw reading", commandedW: 3000, noDraw: true, restart: true},
	} {
		t.Run(c.name, func(t *testing.T) { checkLostCount(t, c, failSafe) })
	}
}

func checkLostCount(t *testing.T, c lostCountCase, failSafe time.Duration) {
	inst := installation(t, "ocpp-charger", "30", "0").WithLoadAs(0, "van")
	car, van := loadtest.New(report(0, t0)), loadtest.New(report(0, t0))
	f := gate(t, inst, car, van)
	check := safetycheck.New(t)
	last := report(c.drawW, t0)
	if c.noDraw {
		last.Draw = site.Reading{}
	}
	cfg := func(now time.Time) core.Config { return inst.CoreConfig(0, last.Voltage, now) }
	if cfg(t0).Load.FailSafeTime != failSafe {
		t.Fatalf("the charger's fail-safe time is %v, test written for %v", cfg(t0).Load.FailSafeTime, failSafe)
	}
	var st core.State
	anchor, cmdW := t0, 0.0
	if c.commandedW > 0 {
		// Real commands: the core decides each, the gate passes it, until the
		// load runs at the level; its last report is that of the last decision.
		for k := 0; k < 40 && !(st.Command.W() >= 2000); k++ {
			now := t0.Add(time.Duration(k) * 10 * time.Second)
			r := report(st.Command.W(), now) // it follows its last command
			cin := r.Inputs(site.Reading{Value: -10000, Received: now}, 0)
			cin.Request = core.Request{Kind: core.RequestForced, W: c.commandedW}
			d, next := check.Decide(cfg(now), cin, st, now)
			car.Set(func(x *load.Report) { *x = r })
			van.Set(func(x *load.Report) { *x = report(0, now) })
			ps := passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: load.FromCore(d.Command)}, {Load: "van", Command: level(0)}},
				grid(-10000, now), covered, now)
			st = core.Received(cfg(now), cin, next, now, ps[0].Command().Core(cfg(now).Levels()))
			anchor, last = now, r
		}
		if st.Command.W() < 2000 {
			t.Fatalf("the load was commanded only %v W", st.Command.W())
		}
		cmdW = st.Command.W()
		last = report(c.drawW, anchor) // the draw its last report carries
		if c.noDraw {
			last.Draw = site.Reading{}
		}
		if c.restart {
			check = safetycheck.New(t) // the core's own memory is gone too
			car, van = loadtest.New(last), loadtest.New(report(0, last.LastReport))
			f = gate(t, inst, car, van) // a new gate over new drivers: its record is gone
			st = core.State{}
			anchor = time.Time{}
		}
	} else {
		anchor = time.Time{}
	}
	car.Set(func(x *load.Report) { *x = last })

	// first is when the load is first seen lost; its fail-safe time runs from
	// the command where one is known, from first sight where not.
	first := last.LastReport.Add(10 * time.Minute)
	if c.commandedW > 0 && !c.restart {
		first = last.LastReport.Add(time.Minute) // lost within its fail-safe time of the command
	}
	if anchor.IsZero() {
		anchor = first
	}
	known := c.commandedW > 0 && !c.restart
	if !known {
		cmdW = 0
	}
	ceiling := cfg(t0).CeilingW()
	failSafeW := cfg(t0).Load.FailSafeW
	wantAt := func(now time.Time) float64 {
		switch {
		case !(now.Sub(anchor) < failSafe):
			return failSafeW
		case !known && (c.noDraw || !cfg(now).DrawFresh(last.Draw, now)):
			return ceiling // no command known: a reading that is not fresh does not lower the count
		case c.noDraw:
			return cmdW
		default:
			return math.Max(cmdW, c.drawW)
		}
	}
	probes := []time.Time{first, anchor.Add(failSafe - time.Millisecond), anchor.Add(failSafe), anchor.Add(failSafe + time.Millisecond),
		anchor.Add(failSafe + time.Minute)}
	for _, now := range probes {
		if now.Before(first) {
			continue
		}
		for rep := 0; rep < 2; rep++ { // the second tick is on the same readings: a fixed point
			van.Set(func(x *load.Report) { *x = report(0, now) })
			passAt(t, f, f.Control, []load.Issued{{Load: "van", Command: level(0)}}, grid(-10000, now), covered, now)
			cin := last.Inputs(site.Reading{Value: -10000, Received: now}, 0)
			d, next := check.Decide(cfg(now), cin, st, now)
			st = next
			want := wantAt(now)
			if !d.Conditions.Lost {
				t.Fatalf("at %v the core does not see the load lost", now.Sub(t0))
			}
			if d.CountedW != want {
				t.Errorf("at %v (repeat %d) the core counts it at %v W, want %v W", now.Sub(anchor), rep, d.CountedW, want)
			}
			if got := load.CountedWOf(f, "car"); got != want {
				t.Errorf("at %v (repeat %d) the gate counts it at %v W, want %v W", now.Sub(anchor), rep, got, want)
			}
		}
	}
}

// OBL-SAFETY-001.C8, REQ-LOST-LOAD-001.C2: a lost load of no known command is
// counted at its ceiling unless its draw reading is fresh by the configured
// bound; a retained old 0 W reading never lowers the count. Positive (fresh),
// near-miss (just inside the bound), boundary (exactly at it) and past it, the
// core and the gate alike, and a re-tick on the same readings changes nothing.
func TestLostLoadOfUnknownCommandNeedsAFreshDrawToCountBelowItsCeiling(t *testing.T) {
	inst := installation(t, "ocpp-charger", "30", "0").WithLoadAs(0, "van")
	probeCfg := inst.CoreConfig(0, report(0, t0).Voltage, t0)
	maxAge, ceiling := probeCfg.Load.Draw.MaxAge, probeCfg.CeilingW()
	if !(maxAge > 0 && maxAge < probeCfg.Load.FailSafeTime) {
		t.Fatalf("draw freshness bound %v is not inside the fail-safe time %v", maxAge, probeCfg.Load.FailSafeTime)
	}
	for _, c := range []struct {
		name  string
		drawW float64
		age   time.Duration // of the reading when the load is first seen lost
		want  float64
	}{
		{"fresh reading counts at itself", 1200, time.Second, 1200},
		{"fresh zero reading counts at zero", 0, time.Second, 0},
		{"just inside the bound", 1200, maxAge - time.Millisecond, 1200},
		{"exactly at the bound", 1200, maxAge, ceiling},
		{"retained old zero reading", 0, maxAge + time.Minute, ceiling},
		{"retained old reading", 1200, maxAge + time.Minute, ceiling},
	} {
		t.Run(c.name, func(t *testing.T) {
			car, van := loadtest.New(report(0, t0)), loadtest.New(report(0, t0))
			f := gate(t, inst, car, van)
			check := safetycheck.New(t)
			now := t0.Add(time.Hour)
			last := report(c.drawW, now.Add(-10*time.Minute)) // the link fell silent
			last.Draw.Received = now.Add(-c.age)              // the draw reading kept its own age
			car.Set(func(x *load.Report) { *x = last })
			var st core.State
			for rep := 0; rep < 2; rep++ { // the second tick is on the same readings
				van.Set(func(x *load.Report) { *x = report(0, now) })
				passAt(t, f, f.Control, []load.Issued{{Load: "van", Command: level(0)}}, grid(-10000, now), covered, now)
				cin := last.Inputs(site.Reading{Value: -10000, Received: now}, 0)
				d, next := check.Decide(inst.CoreConfig(0, last.Voltage, now), cin, st, now)
				st = next
				if !d.Conditions.Lost {
					t.Fatalf("the core does not see the load lost")
				}
				if d.CountedW != c.want {
					t.Errorf("repeat %d: the core counts it at %v W, want %v W", rep, d.CountedW, c.want)
				}
				if got := load.CountedWOf(f, "car"); got != c.want {
					t.Errorf("repeat %d: the gate counts it at %v W, want %v W", rep, got, c.want)
				}
			}
		})
	}
}
