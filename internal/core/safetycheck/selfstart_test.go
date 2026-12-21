package safetycheck_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	. "github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, OBL-SAFETY-001.C2: a load seen
// running again after it stopped by itself is taken over at no more than its
// floor, so a command to its floor on stale data is no raise; one that stopped
// at the system's own stop and runs again is a start from off, still refused
// on stale data.
func TestCheckTakesOverASelfStartedLoadAtItsFloorOnly(t *testing.T) {
	floor := coretest.Cfg.Load.FloorW
	step := func(c *Check, at time.Duration, state protect.Found, drawW, cmdW float64, stale bool) {
		now := coretest.At(at)
		in := coretest.Fresh(now)
		in.RunState, in.LoadDraw.Value = state, drawW
		if stale {
			in.Site.Grid = site.Reading{}
		}
		c.Judge(coretest.Cfg, in, now, core.Level(cmdW))
	}
	run := func(systemStop bool) []string {
		rec := &recorder{}
		c := New(rec)
		step(c, 0, protect.Running, floor, floor, false) // found running at the first decision
		if systemStop {
			step(c, 5*time.Second, protect.Running, floor, 0, false) // the system stops it
		}
		step(c, 10*time.Second, protect.Stopped, 0, 0, false)        // it is seen stopped
		step(c, 15*time.Second, protect.Stopped, 0, 0, false)        // and stays so
		step(c, 20*time.Second, protect.Running, floor, floor, true) // running again, grid missing
		return rec.errs
	}
	if errs := run(false); len(errs) != 0 {
		t.Errorf("a self-stop then self-start taken over at its floor: %v, want no failure", errs)
	}
	if errs := run(true); len(errs) == 0 {
		t.Error("a start from off after the system's own stop on a missing grid measurement passed, want it flagged")
	}
}

// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, OBL-SAFETY-001.C2: a takeover is
// judged from the one transition that caused it, never from a flag latched
// across later events. A load that stopped by itself, was then started and
// stopped by the system, and is later seen running on stale data is a start
// from off, so a command to its floor is flagged; the self-stop must not
// outlive the system's own start and stop.
func TestCheckSelfStopIsNotLatchedAcrossTheSystemsOwnStartAndStop(t *testing.T) {
	floor := coretest.Cfg.Load.FloorW
	step := func(c *Check, at time.Duration, state protect.Found, drawW, cmdW float64, stale bool) {
		now := coretest.At(at)
		in := coretest.Fresh(now)
		in.RunState, in.LoadDraw.Value = state, drawW
		if stale {
			in.Site.Grid = site.Reading{}
		}
		c.Judge(coretest.Cfg, in, now, core.Level(cmdW))
	}
	m := time.Minute
	rec := &recorder{}
	c := New(rec)
	step(c, 0, protect.Running, floor, floor, false)    // found running
	step(c, 10*m, protect.Stopped, 0, 0, false)         // stops by itself
	step(c, 20*m, protect.Stopped, 0, floor, false)     // the system starts it, fresh
	step(c, 30*m, protect.Running, floor, floor, false) // it runs
	step(c, 40*m, protect.Running, floor, 0, false)     // the system stops it
	step(c, 50*m, protect.Stopped, 0, 0, false)         // stopped
	if len(rec.errs) != 0 {
		t.Fatalf("the clean part of the sequence failed: %v", rec.errs)
	}
	step(c, 60*m, protect.Running, floor, floor, true) // running, grid missing, at the floor
	if len(rec.errs) == 0 {
		t.Error("a start from off on a missing grid measurement, after a self-stop the system has since started and stopped over, passed, want it flagged")
	}
}
