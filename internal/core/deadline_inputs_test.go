package core

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

// REQ-LATEST-START-001.C3, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: an on/off
// load that has just stopped has the remaining declared minimum off time as the
// time that can delay its start, counting down to nothing, and the deadline
// model brings its latest start forward by exactly that; the system's own wait
// is not counted. A load that runs, or was never seen stopped, has none.
func TestOffLeftIsTheRemainingDeclaredMinimumOffTimeOfALoadThatJustStopped(t *testing.T) {
	cfg := testOnOffCfg()
	cfg.Load.Protections = protect.Declared{MinOff: 10 * time.Minute}
	cfg.MinOffHold = 20 * time.Minute // the system's own wait, which is tuning
	st, _ := runningOnOff(cfg)
	if got := cfg.OffLeft(st, t0.Add(time.Minute)); got != 0 {
		t.Errorf("a load that runs has %v of minimum off time to wait", got)
	}
	// Stopped by the core's request, taken effect at the first stop seen.
	stop := func(in *Inputs, _ time.Duration) {
		in.Request = Request{Kind: RequestStop}
		in.RunState, in.LoadDraw.Value = protect.Stopped, 0
	}
	_, st = drive(cfg, st, 5*time.Second, 5*time.Minute, stop)
	stoppedAt := st.Protect.StoppedAt
	if stoppedAt.IsZero() || st.Protect.Running {
		t.Fatalf("setup: the load was not stopped: %+v", st.Protect)
	}
	lat := deadline.LatestStart(t0.Add(8*time.Hour), time.Hour, 0, 15*time.Minute)
	for _, c := range []struct {
		at   time.Duration
		left time.Duration
	}{
		{0, 10 * time.Minute},
		{4 * time.Minute, 6 * time.Minute},
		{10*time.Minute - time.Second, time.Second},
		{10 * time.Minute, 0},
		{time.Hour, 0},
	} {
		now := stoppedAt.Add(c.at)
		got := cfg.OffLeft(st, now)
		if got != c.left {
			t.Errorf("%v after the stop %v of minimum off time are left, want %v", c.at, got, c.left)
		}
		if shifted := deadline.LatestStart(t0.Add(8*time.Hour), time.Hour, got, 15*time.Minute); lat.Sub(shifted) != c.left {
			t.Errorf("%v after the stop the latest start moved %v earlier, want %v", c.at, lat.Sub(shifted), c.left)
		}
	}
	// A load never seen stopped has nothing to wait for.
	if got := cfg.OffLeft(State{}, t0); got != 0 {
		t.Errorf("a load never seen has %v to wait", got)
	}
}

// REQ-LATEST-START-001.C3: what a load can draw is its ceiling within its hard
// limits, and no more than the lowest import cap in force, whichever the
// site's import limit or the peak-import cap is.
func TestAchievableDrawIsTheCeilingWithinTheLowestImportCap(t *testing.T) {
	cfg := testOnOffCfg()
	ceiling := cfg.CeilingW()
	if got := cfg.AchievableW(Inputs{}); got != ceiling {
		t.Errorf("with no cap %v W, want the ceiling %v W", got, ceiling)
	}
	if got := cfg.AchievableW(Inputs{PeakCapW: ceiling + 1}); got != ceiling {
		t.Errorf("a cap just above the ceiling gives %v W, want %v W", got, ceiling)
	}
	if got := cfg.AchievableW(Inputs{PeakCapW: ceiling - 1}); got != ceiling-1 {
		t.Errorf("a cap just below the ceiling gives %v W, want %v W", got, ceiling-1)
	}
	cfg.ImportLimitW = 700
	if got := cfg.AchievableW(Inputs{PeakCapW: 900}); got != 700 {
		t.Errorf("the lower of the import limit and the peak cap gives %v W, want 700 W", got)
	}
}
