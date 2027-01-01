package core

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// drive runs the decision step every 5 s from the state st over [from, to],
// with mod setting each tick's inputs, and returns the last decision and
// state.
func drive(cfg Config, st State, from, to time.Duration, mod func(*Inputs, time.Duration)) (Decision, State) {
	var d Decision
	for at := from; at <= to; at += 5 * time.Second {
		now := t0.Add(at)
		in := freshAt(now, 0, 3000)
		in.RunState = protect.Running
		mod(&in, at)
		d, st = cfg.decideWith(nil, in, st, now, nil)
	}
	return d, st
}

// runningOnOff is the on/off load found running at the core's first decision,
// which takes it as just started.
func runningOnOff(cfg Config) (State, time.Duration) {
	_, st := drive(cfg, State{}, 0, 0, func(*Inputs, time.Duration) {})
	return st, 0
}

// hasAll reports whether s holds every word of ws.
func hasAll(s string, ws ...string) bool {
	for _, w := range ws {
		if !strings.Contains(s, w) {
			return false
		}
	}
	return true
}

// OBL-SAFETY-001.C6, DEF-BINDING-CONSTRAINT: while a declared protection holds
// an on/off load, the decision names that protection and when it ends, in
// plain words, the end checked just before the hold ends and just after it has
// ended; a restart's assumed hold is reported the same way, running from the
// restart (the core's first decision, which takes a load found running as just
// started and one found stopped as just stopped).
func TestOnOffDecisionNamesTheProtectionAndWhenItEnds(t *testing.T) {
	stop := func(in *Inputs, _ time.Duration) { in.Request = Request{Kind: RequestStop} }
	forced := func(in *Inputs, _ time.Duration) {
		in.Request = Request{Kind: RequestForced, W: 3000}
		in.RunState, in.LoadDraw.Value = protect.Stopped, 0
	}
	for _, c := range []struct {
		name  string
		decl  protect.Declared
		mod   func(*Inputs, time.Duration)
		what  string
		ends  time.Duration
		words []string
	}{
		{"minimum on time", protect.Declared{MinOn: 5 * time.Minute}, stop, protect.HoldMinOn, 5 * time.Minute,
			[]string{"minimum on time"}},
		{"minimum off time", protect.Declared{MinOff: 3 * time.Minute}, forced, protect.HoldMinOff, 3 * time.Minute,
			[]string{"minimum off time"}},
		{"limit on stops", protect.Declared{MaxStops: 2, StopPeriod: 10 * time.Minute}, stop, protect.HoldMaxStops, 10 * time.Minute,
			[]string{"limit on stops"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := testOnOffCfg()
			cfg.Load.Protections = c.decl
			st, _ := runningOnOff(cfg)
			if c.what == protect.HoldMinOff {
				// found stopped at the first decision: taken as just stopped
				_, st = drive(cfg, State{}, 0, 0, func(in *Inputs, _ time.Duration) { in.RunState, in.LoadDraw.Value = protect.Stopped, 0 })
			}
			end := t0.Add(c.ends)
			ends := end.Format("15:04:05")
			// Just before the end: held, naming the protection and when it ends.
			d, st2 := drive(cfg, st, 5*time.Second, c.ends-5*time.Second, c.mod)
			if d.Hold == nil || d.Hold.What != c.what || !d.Hold.Ends.Equal(end) || d.Binding != BindingProtection {
				t.Fatalf("just before the end: hold %+v, binding %q, want %q ending at %v by the protection", d.Hold, d.Binding, c.what, end)
			}
			if !hasAll(d.Reason, c.words[0], ends) {
				t.Errorf("just before the end the reason is %q, want it to name the %s and %s", d.Reason, c.name, ends)
			}
			// At the end: the protection no longer holds.
			d, _ = drive(cfg, st2, c.ends, c.ends, c.mod)
			if d.Hold != nil || d.Binding == BindingProtection {
				t.Errorf("at the end: hold %+v, binding %q, want it ended", d.Hold, d.Binding)
			}
			if strings.Contains(d.Reason, "protection holds") {
				t.Errorf("at the end the reason still names a hold: %q", d.Reason)
			}
		})
	}
}

// OBL-SAFETY-001.C1, OBL-SAFETY-001.C15: where stale data and a declared
// protection both hold the load, the reason names the protection and when it
// ends as well as the stale data.
func TestOnOffReasonNamesTheProtectionBesideStaleData(t *testing.T) {
	cfg := testOnOffCfg()
	cfg.Load.Protections = protect.Declared{MinOn: 5 * time.Minute}
	st, _ := runningOnOff(cfg)
	d, _ := drive(cfg, st, 5*time.Second, 60*time.Second, func(in *Inputs, at time.Duration) {
		in.Request = Request{Kind: RequestStop}
		in.Site.Grid.Received, in.Site.PV.Received = t0, t0 // the site's measurements go stale
		in.AllowanceW = 0
	})
	if d.Binding != BindingStale || d.Hold == nil {
		t.Fatalf("binding %q, hold %+v, want stale data with the protection holding", d.Binding, d.Hold)
	}
	if !hasAll(d.Reason, "out of date", "minimum on time", t0.Add(5*time.Minute).Format("15:04:05")) {
		t.Errorf("the reason %q names the stale data but not the protection and when it ends", d.Reason)
	}
}

// DEF-BINDING-CONSTRAINT: every binding has its plain words in the one table,
// kind-independent, and none holds an identifier of the code or the graph.
func TestEveryBindingHasPlainWordsFreeOfIdentifiers(t *testing.T) {
	for _, b := range Bindings() {
		w := reasons[b]
		if w == "" {
			t.Errorf("binding %q has no reason in the table", b)
		}
		if strings.Contains(string(b), "-") && strings.Contains(w, string(b)) || strings.ContainsAny(w, "_[]{}()") || strings.Contains(w, "DEC-") || strings.Contains(w, "REQ-") {
			t.Errorf("the reason for %q, %q, holds an identifier", b, w)
		}
	}
	for what, w := range holdWords {
		if w == "" || strings.ContainsAny(w, "_[]{}()") {
			t.Errorf("the words for protection %q, %q, are not plain", what, w)
		}
	}
	if len(reasons) != len(Bindings()) {
		t.Errorf("the table has %d reasons for %d bindings", len(reasons), len(Bindings()))
	}
}

// REQ-GIVE-WAY-001.C1, OBL-SAFETY-001.C6, OBL-SAFETY-001.C15: giving way
// respects the device protections of an on/off load: a stop request inside the
// minimum on time is held and a forced run inside the minimum off time is
// held, while a fault, and a reduction for import above the site's import
// limit, stop it at once, protections or not.
func TestOnOffGivesWayOnlyWhereTheProtectionsAllow(t *testing.T) {
	decl := protect.Declared{MinOn: 30 * time.Minute, MinOff: 30 * time.Minute}
	cfg := testOnOffCfg()
	cfg.Load.Protections = decl
	st, _ := runningOnOff(cfg)
	inside := 5 * time.Minute
	t.Run("a stop request is held inside the minimum on time", func(t *testing.T) {
		d, _ := drive(cfg, st, 5*time.Second, inside, func(in *Inputs, _ time.Duration) { in.Request = Request{Kind: RequestStop} })
		if d.Command.W() != cfg.Load.OnW || d.Binding != BindingProtection {
			t.Errorf("a stop request decided %v by %q, want the load held on by the protection", d.Command, d.Binding)
		}
	})
	t.Run("a fault stops it at once", func(t *testing.T) {
		d, _ := drive(cfg, st, 5*time.Second, inside, func(in *Inputs, _ time.Duration) { in.Fault = true })
		if d.Command.W() != 0 || d.Binding != BindingFault {
			t.Errorf("a fault decided %v by %q, want it stopped", d.Command, d.Binding)
		}
	})
	t.Run("import above the site's import limit stops it at once", func(t *testing.T) {
		var stopped, after Decision
		next := st
		for at := 5 * time.Second; at <= 2*time.Minute; at += 5 * time.Second {
			var d Decision
			d, next = drive(cfg, next, at, at, func(in *Inputs, _ time.Duration) {
				in.Site.Grid.Value = 9000
				in.AllowanceW = 3000
			})
			if d.Command.W() == 0 && stopped.Binding == "" {
				stopped = d
			}
			after = d
		}
		if stopped.Binding != BindingImportCap {
			t.Errorf("import over the limit stopped it by %q, want the limit", stopped.Binding)
		}
		// Stopped, its minimum off time bars it, and it is told that ahead of
		// the limit (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
		if after.Command.W() != 0 || after.Binding != BindingProtection {
			t.Errorf("then decided %v by %q, want it off under its minimum off time", after.Command, after.Binding)
		}
	})
	t.Run("a forced run is held inside the minimum off time", func(t *testing.T) {
		_, off := drive(cfg, State{}, 0, 0, func(in *Inputs, _ time.Duration) { in.RunState, in.LoadDraw.Value = protect.Stopped, 0 })
		d, _ := drive(cfg, off, 5*time.Second, inside, func(in *Inputs, _ time.Duration) {
			in.Request = Request{Kind: RequestForced, W: 3000}
			in.RunState, in.LoadDraw.Value = protect.Stopped, 0
		})
		if d.Command.W() != 0 || d.Binding != BindingProtection {
			t.Errorf("a forced run decided %v by %q, want it held off by the protection", d.Command, d.Binding)
		}
	})
}

// REQ-GIVE-WAY-001.C2, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: the system's
// own holds (the sustained-surplus start time, the minimum off hold) give way
// at once to a one-off request: a forced run starts an off on/off load on no
// surplus and inside both holds, where a start from surplus alone waits for
// them.
func TestOnOffOwnHoldsGiveWayToARequest(t *testing.T) {
	cfg := testOnOffCfg()
	cfg.MinOffHold = time.Hour
	off := func(in *Inputs, _ time.Duration) {
		in.RunState, in.LoadDraw.Value = protect.Stopped, 0
		in.Site.Grid.Value = -4000 // surplus: the start time has not passed
	}
	st := State{AutoStoppedAt: t0, Command: cfg.Levels().OnOff(false)}
	d, _ := drive(cfg, st, 5*time.Second, 5*time.Second, off)
	if d.Command.W() != 0 {
		t.Fatalf("a start from surplus alone decided %v inside the start time and the minimum off hold", d.Command)
	}
	d, _ = drive(cfg, st, 5*time.Second, 5*time.Second, func(in *Inputs, at time.Duration) {
		off(in, at)
		in.Request = Request{Kind: RequestForced, W: 3000}
	})
	if d.Command.W() != cfg.Load.OnW || d.Binding != BindingRequest {
		t.Errorf("a forced run decided %v by %q, want the load started at once by the request", d.Command, d.Binding)
	}
}

// OBL-SAFETY-001.C6, REQ-PROTECTION-STATE-UNKNOWN-001.C3: the first command to
// run after a lost stretch, to a load not seen running, is a start its
// protections hold: judged from when it was seen stopped.
func TestOnOffStartAfterALostStretchIsHeldByTheMinimumOffTime(t *testing.T) {
	cfg := testOnOffCfg()
	cfg.Load.Protections = protect.Declared{MinOff: 10 * time.Minute}
	st, _ := runningOnOff(cfg)
	// The load has not reported for the loss bound and more.
	_, st = drive(cfg, st, 5*time.Second, 5*time.Second, func(in *Inputs, _ time.Duration) { in.LastReport = t0 })
	if st.LostSince.IsZero() {
		_, st = drive(cfg, st, 10*time.Second, 3*time.Minute, func(in *Inputs, _ time.Duration) { in.LastReport = t0 })
	}
	back := 4 * time.Minute
	returned := func(in *Inputs, _ time.Duration) {
		in.RunState, in.LoadDraw.Value = protect.Stopped, 0 // seen stopped on its return
		in.Site.Grid.Value = -4000
		in.AllowanceW = 3000 // a guaranteed draw: no start time to wait for
	}
	d, st := drive(cfg, st, back, back, returned)
	if d.Command.W() != 0 || d.Binding != BindingProtection {
		t.Fatalf("the first command after the lost stretch decided %v by %q, want the start held", d.Command, d.Binding)
	}
	if d.Hold == nil || !d.Hold.Ends.Equal(t0.Add(back).Add(10*time.Minute)) {
		t.Errorf("hold %+v, want it ending the minimum off time after the load was seen stopped", d.Hold)
	}
	d, _ = drive(cfg, st, back+5*time.Second, back+10*time.Minute-5*time.Second, returned)
	if d.Command.W() != 0 {
		t.Errorf("one step before the minimum off time ended it decided %v", d.Command)
	}
	d, _ = drive(cfg, st, back+10*time.Minute, back+10*time.Minute, returned)
	if d.Command.W() != cfg.Load.OnW {
		t.Errorf("at the end of the minimum off time it decided %v, want the start", d.Command)
	}
}

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: every stop of an on/off load counts
// toward the declared limit, a stop it makes by itself included: the stop the
// system then asks for is held until that stop has left the period.
func TestOnOffSelfStopCountsTowardsTheLimitOnStops(t *testing.T) {
	cfg := testOnOffCfg()
	cfg.Load.Protections = protect.Declared{MaxStops: 1, StopPeriod: 30 * time.Minute}
	st, _ := runningOnOff(cfg)
	// Past the period before the core began, the load runs on.
	_, st = drive(cfg, st, 5*time.Second, 31*time.Minute, func(*Inputs, time.Duration) {})
	stopAt := 31*time.Minute + 5*time.Second
	// It stops by itself, and starts again by itself.
	_, st = drive(cfg, st, stopAt, stopAt, func(in *Inputs, _ time.Duration) { in.RunState, in.LoadDraw.Value = protect.Stopped, 0 })
	_, st = drive(cfg, st, stopAt+5*time.Second, stopAt+time.Minute, func(*Inputs, time.Duration) {})
	ask := stopAt + 2*time.Minute
	stop := func(in *Inputs, _ time.Duration) { in.Request = Request{Kind: RequestStop} }
	d, st2 := drive(cfg, st, ask, ask, stop)
	if d.Hold == nil || d.Hold.What != protect.HoldMaxStops || !d.Hold.Ends.Equal(t0.Add(stopAt).Add(30*time.Minute)) {
		t.Fatalf("a stop asked for after a self-stop is held by %+v, want the limit on stops until the self-stop leaves the period", d.Hold)
	}
	end := stopAt + 30*time.Minute
	d, _ = drive(cfg, st2, end-5*time.Second, end-5*time.Second, stop)
	if d.Command.W() == 0 {
		t.Errorf("one step before the stop left the period the load was stopped")
	}
	d, _ = drive(cfg, st2, end, end, stop)
	if d.Command.W() != 0 {
		t.Errorf("at the end of the period the stop asked for decided %v", d.Command)
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: a controller writes only its own state: the
// on/off controller leaves the continuous controller's state as it was and
// the continuous one the on/off's, through every step a controller takes.
func TestAControllerWritesOnlyItsOwnState(t *testing.T) {
	mk := func() State {
		var s State
		s.Control.CutW, s.Control.SpellImportWh, s.Control.ExcessW = 111, 2.5, 7
		s.OnOff.Learned, s.OnOff.Runs = 1800, []float64{1790}
		return s
	}
	for kind, cfg := range supportedKinds() {
		k := cfg.controllerFor(cfg.Control)
		prev, next := mk(), mk()
		ctx := observeCtx{in: freshAt(t0, 0, 3000), prev: prev, cmdW: cfg.Load.FloorW, drawFresh: true, now: t0, next: &next,
			advance: func(func(time.Time) site.Commands, time.Duration) site.Window { return site.Window{} }}
		k.observe(ctx)
		kp := k.propose(proposeCtx{in: freshAt(t0, 0, 3000), cmdW: cfg.Load.FloorW, next: &next, siteFresh: true, drawFresh: true, now: t0})
		if kp.finish != nil {
			kp.finish(&next, cfg.Load.FloorW)
		}
		k.record(recordCtx{d: Decision{Command: Level(0)}, cmdW: cfg.Load.FloorW, changed: true, now: t0, next: &next})
		k.lost(&next)
		other := mk()
		switch kind {
		case KindOnOff:
			if next.Control.CutW != other.Control.CutW || next.Control.SpellImportWh != other.Control.SpellImportWh ||
				next.Control.ExcessW != other.Control.ExcessW {
				t.Errorf("the on/off controller wrote the continuous controller's state: %+v", next.Control)
			}
		default:
			if next.OnOff.Learned != other.OnOff.Learned || len(next.OnOff.Runs) != len(other.OnOff.Runs) {
				t.Errorf("the continuous controller wrote the on/off controller's state: %+v", next.OnOff)
			}
		}
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: each row of the precedence table's hard-limits
// phase carries what applies it, and each phase that makes a proposal has
// something that runs it, so no switch over a rule and no panic keeps them in
// step.
func TestEveryTableRowAndProposalPhaseCarriesWhatAppliesIt(t *testing.T) {
	for _, e := range precedence {
		if e.phase == phaseLimits && e.apply == nil {
			t.Errorf("rule %d of the hard-limits phase has nothing that applies it", e.rule)
		}
		if e.phase != phaseLimits && e.apply != nil {
			t.Errorf("rule %d outside the hard-limits phase carries an applier", e.rule)
		}
	}
	for _, p := range pipeline {
		if proposalPhases[p] == nil {
			t.Errorf("the %s phase of the pipeline has nothing that runs it", p)
		}
	}
}

// OBL-SAFETY-001: a configuration no controller can serve gives the refusing
// controller, never a silently continuous load: the load is stopped and the
// decision names a fault.
func TestAConfigurationNoControllerServesIsRefusedToOff(t *testing.T) {
	cfg := testCfg()
	cfg.Kind = Kind(9)
	d, _ := cfg.decideWith(nil, freshAt(t0, -3000, 0), State{}, t0, nil)
	if d.Command.W() != 0 || d.Binding != BindingFault {
		t.Errorf("a load of a kind with no controller decided %v by %q, want it off by a fault", d.Command, d.Binding)
	}
	on := testOnOffCfg()
	on.Load.FloorW = 1400 // not its on draw
	if d, _ = on.decideWith(nil, freshAt(t0, -3000, 0), State{}, t0, nil); d.Command.W() != 0 || d.Binding != BindingFault {
		t.Errorf("an on/off load whose floor is not its on draw decided %v by %q", d.Command, d.Binding)
	}
}

// OBL-SAFETY-001.C1, OBL-SAFETY-001.C12, DEC-CORE-PER-KIND-CONTROLLER: with the
// site's reading stale and the load's own draw fresh, a load that runs is
// held at its guaranteed level, and the level is a value the shared code
// bounds: a controller that offers more than the command in force, or a kind
// that offers less than the guaranteed draw, cannot move it.
func TestAStaleSiteReadingHoldsTheLoadAtItsGuaranteedLevel(t *testing.T) {
	for kind, cfg := range supportedKinds() {
		k := cfg.controllerFor(cfg.Control)
		runW := cfg.Load.FloorW * 2
		if kind == KindOnOff {
			runW = cfg.Load.OnW
		}
		st := State{Command: cfg.Levels().Command(runW), SentAt: t0}
		staleSite := func(in *Inputs) {
			in.Site.Grid.Received, in.Site.PV.Received = t0, t0
			in.RunState = protect.Running
			in.AllowanceW = runW
		}
		for at := time.Duration(0); at <= 30*time.Second; at += 5 * time.Second {
			now := t0.Add(2*time.Minute + at)
			in := freshAt(now, 0, runW)
			staleSite(&in)
			var d Decision
			d, st = cfg.decideWith(nil, in, st, now, nil)
			if d.Command.W() != runW || d.Binding != BindingStale {
				t.Fatalf("kind %d: stale site data decided %v by %q, want the guaranteed %v W held, by stale data", kind, d.Command, d.Binding, runW)
			}
		}
		// The shared code bounds what the controller says the level is.
		const wild = 1e9
		greedy := wildController{controller: k, level: wild}
		now := t0.Add(3 * time.Minute)
		in := freshAt(now, 0, runW)
		staleSite(&in)
		d, _ := cfg.decideWith(greedy, in, State{Command: cfg.Levels().Command(runW), SentAt: t0}, now, nil)
		if d.Command.W() > runW {
			t.Errorf("kind %d: a controller giving a guaranteed level of %v W raised the command to %v", kind, wild, d.Command)
		}
	}
}

// wildController is a controller whose guaranteed level is whatever it says.
type wildController struct {
	controller
	level float64
}

func (w wildController) requestLevel(float64) float64 { return w.level }
