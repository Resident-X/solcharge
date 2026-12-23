package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// A forced run a limit holds below its power, at the decision boundary:
// readings, the room and the request in, the command, binding and reason out,
// in virtual time (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY). The load's
// floor is 1400 W, its step 100 W and its maximum 7400 W.

// forced is one tick of a forced run of powerW with room left for the load by
// the site's hard limit, the load drawing what it was last commanded.
func forced(now time.Time, prev core.State, powerW, roomW float64) core.Inputs {
	in := coretest.Fresh(now)
	in.LoadDraw = coretest.R(prev.Command.W(), now)
	in.Request = core.Request{Kind: core.RequestForced, W: powerW, Ends: "until 14:00"}
	in.SiteRoom = core.Room{Set: true, W: roomW}
	return in
}

type runTick struct {
	check *safetycheck.Check
	cfg   core.Config
	state core.State
	now   time.Time
	edit  func(*core.Inputs)
}

// settle runs ticks of the run with room until it has settled.
func (r *runTick) settle(powerW, roomW float64) core.Decision {
	var d core.Decision
	for i := 0; i < 12; i++ {
		r.now = r.now.Add(5 * time.Second)
		in := forced(r.now, r.state, powerW, roomW)
		if r.edit != nil {
			r.edit(&in)
		}
		d, r.state = r.check.Decide(r.cfg, in, r.state, r.now)
	}
	return d
}

func offAtSiteLimit() string {
	return "The forced run is not running. The site's hard limit leaves no room for it. It holds until 14:00."
}

// REQ-LIMITED-FORCED-RUN-001.C1, .C2, .C3, REQ-LIMITED-FORCED-RUN-002.C1, .C2:
// the room shrinking and returning under the site's hard limit, as when another
// load draws above its command, moves the run with no new request: its power
// with room exactly equal (boundary), the next step down one watt short
// (near-miss), its floor with room exactly the floor, off one watt under it,
// and its power again once the room returns.
func TestAForcedRunFollowsTheRoomTheSiteLimitLeaves(t *testing.T) {
	r := &runTick{check: safetycheck.New(t), cfg: coretest.Cfg, now: coretest.T0}
	for _, c := range []struct {
		room, w float64
		reason  string
	}{
		{3000, 3000, "A one-off request sets the load. It holds until 14:00."},
		{2999, 2900, "The forced run is limited to 2.9 kW by the site's hard limit. It holds until 14:00."},
		{1400, 1400, "The forced run is limited to 1.4 kW by the site's hard limit. It holds until 14:00."},
		{1399, 0, offAtSiteLimit()},
		{2500, 2500, "The forced run is limited to 2.5 kW by the site's hard limit. It holds until 14:00."},
		{3000, 3000, "A one-off request sets the load. It holds until 14:00."},
	} {
		d := r.settle(3000, c.room)
		limited := c.w < 3000
		if d.Command.W() != c.w || d.Reason != c.reason || d.Limit.Holds() != limited {
			t.Errorf("room %g W: %g W, %q, limited %v, want %g W, %q", c.room, d.Command.W(), d.Reason, d.Limit.Holds(), c.w, c.reason)
		}
		if limited && (d.Binding != core.BindingSiteHardLimit || d.Limit.LevelW != c.w) {
			t.Errorf("room %g W: named %s at %g W", c.room, d.Binding, d.Limit.LevelW)
		}
	}
}

// REQ-SURPLUS-PASSES-ON-001.C2: surplus sharing reserves for a forced run no
// more than the level its room lets it take: its power with room exactly equal,
// the step under one watt short, and nothing under its floor.
func TestSurplusReservesNoMoreThanTheRoomLetsAForcedRunTake(t *testing.T) {
	for _, c := range []struct{ room, want float64 }{{3000, 3000}, {2999, 2900}, {1400, 1400}, {1399, 0}} {
		in := forced(coretest.T0, core.State{}, 3000, c.room)
		if got := coretest.Cfg.GuaranteedLevelW(in, core.State{}, coretest.T0); got != c.want {
			t.Errorf("room %g W: %g W is reserved, want %g W", c.room, got, c.want)
		}
	}
	in := forced(coretest.T0, core.State{}, 3000, 100)
	in.Request, in.SiteRoom = core.Request{}, core.Room{Set: true, W: 100}
	in.AllowanceW = 3000
	if got := coretest.Cfg.GuaranteedLevelW(in, core.State{}, coretest.T0); got != 3000 {
		t.Errorf("a demand's guaranteed draw with no forced run is reserved %g W, want 3000 W", got)
	}
}

// REQ-LIMITED-FORCED-RUN-002.C1: stale data, a fault, a protection and an
// unconfirmed fail-safe outrank the limit's words.
func TestWhatOutranksAForcedRunsLimit(t *testing.T) {
	minOn := coretest.Cfg
	minOn.Load.Protections = protect.Declared{MinOn: time.Hour}
	for _, c := range []struct {
		name    string
		cfg     core.Config
		room    float64
		edit    func(*core.Inputs)
		binding core.Binding
	}{
		{"stale site reading", coretest.Cfg, 2500, func(in *core.Inputs) { in.Site.Grid.Received = coretest.T0 }, core.BindingStale},
		{"fault", coretest.Cfg, 1000, func(in *core.Inputs) { in.Fault = true }, core.BindingFault},
		{"protection", minOn, 1000, nil, core.BindingProtection},
		{"unconfirmed fail-safe", coretest.Cfg, 1000, func(in *core.Inputs) { in.FailSafeConfirmed = false }, core.BindingFailSafe},
		{"unconfirmed fail-safe, room at the floor", coretest.Cfg, 1400, func(in *core.Inputs) { in.FailSafeConfirmed = false }, core.BindingFailSafe},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &runTick{check: safetycheck.New(t), cfg: c.cfg, now: coretest.T0}
			// Running with room for all of it first, past the stale bound.
			r.settle(3000, 8000)
			r.settle(3000, 8000)
			r.edit = c.edit
			d := r.settle(3000, c.room)
			if d.Binding != c.binding || d.Limit.Holds() {
				t.Errorf("%g W, %s, %q, limit %+v, want %s and no limit", d.Command.W(), d.Binding, d.Reason, d.Limit, c.binding)
			}
			if c.binding == core.BindingFailSafe {
				w, words := 0.0, "It is off."
				if c.room >= 1400 {
					w, words = 1400, "It is held at its lowest running level."
				}
				if d.Command.W() != w || !strings.HasPrefix(d.Reason, "The load's fail-safe is not confirmed. "+words) {
					t.Errorf("room %g W: %g W, %q, want %g W, %q", c.room, d.Command.W(), d.Reason, w, words)
				}
			}
		})
	}
}

// REQ-LIMITED-FORCED-RUN-002.C1: the load's own maximum is named for what sets
// it, and where the room gives the same level as the maximum a hard limit of
// the load's is named first. A scheduled run's limit is marked as scheduled,
// and takes no standing sentence after it.
func TestTheLoadsMaximumIsNamedForWhatSetsIt(t *testing.T) {
	for _, c := range []struct {
		name    string
		by      core.MaxSource
		room    float64
		want    string
		binding core.Binding
	}{
		{"the load's", core.MaxByLoadLimit, 9000, "the load's hard limit", core.BindingMaximum},
		{"the site's", core.MaxBySiteLimit, 9000, "the site's hard limit", core.BindingSiteHardLimit},
		{"the device's", core.MaxByDevice, 9000, "the device's maximum", core.BindingMaximum},
		{"the load's, tied with the room", core.MaxByLoadLimit, 7400, "the load's hard limit", core.BindingMaximum},
		{"the device's, tied with the room", core.MaxByDevice, 7400, "the site's hard limit", core.BindingSiteHardLimit},
		{"the room under the maximum", core.MaxByLoadLimit, 7399, "the site's hard limit", core.BindingSiteHardLimit},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := coretest.Cfg
			cfg.Load.MaxSetBy = c.by
			r := &runTick{check: safetycheck.New(t), cfg: cfg, now: coretest.T0}
			r.edit = func(in *core.Inputs) {
				in.Request = core.Request{}
				in.Standing = demand.Outcome{Governed: true, Entry: "free", Kind: demand.KindRun, RunW: 9000, Reason: "free: runs until 14:00."}
			}
			d := r.settle(9000, c.room)
			w := 7400.0
			if c.room < w {
				w = 7300
			}
			level := map[float64]string{7400: "7.4 kW", 7300: "7.3 kW"}[w]
			want := "The forced run is limited to " + level + " by " + c.want + "."
			if d.Command.W() != w || d.Binding != c.binding || d.Reason != want || !d.Limit.Scheduled {
				t.Errorf("%g W, %s, %q, %+v, want %g W, %s, %q", d.Command.W(), d.Binding, d.Reason, d.Limit, w, c.binding, want)
			}
		})
	}
}
