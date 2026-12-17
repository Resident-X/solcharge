package reqscenario_test

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// passOnSetup is two continuous loads, the first ranked higher, under a site
// limit clear of both.
var passOnSetup = rs.Setup{SecondLoad: true, SiteHardLimitA: "60"}

// heldFirst is a rig whose first load runs on a surplus a few steps short of
// its maximum, so that, drawing what it is commanded, it keeps the whole
// surplus and the second is held off as serving the higher-ranked demand. It
// returns the rig, both loads' parameters, the surplus and the first's level.
func heldFirst(t *testing.T, s rs.Setup) (r *rs.Rig, p, q rs.Params, surplus, first float64) {
	t.Helper()
	r = rs.New(t, s)
	p, q = r.Params(), r.Second().Params()
	surplus = p.MaxW - 3*p.StepW
	r.SetSurplus(surplus)
	r.Run(8 * time.Minute)
	first = r.LevelW()
	if first < p.FloorW+4*p.StepW || r.Second().LevelW() != 0 || !strings.Contains(r.Second().Reason(), "higher-ranked demand") {
		t.Fatalf("the loads settled at %v W and %v W (%q), want the first running high and the second held for it", first, r.Second().LevelW(), r.Second().Reason())
	}
	return
}

// underdrawW is a draw well under the first's level, beyond the tolerance and
// leaving the second room above the headroom.
func underdrawW(p rs.Params) float64 { return p.FloorW + 2*p.StepW }

// cappedLevel is the level the first is offered once capped: its draw plus the
// headroom, down to a whole step.
func cappedLevel(p rs.Params, drawW float64) float64 {
	return math.Max(p.FloorW, p.FloorW+math.Floor((drawW+p.HeadroomW-p.FloorW)/p.StepW)*p.StepW)
}

// REQ-UNCOMMANDED-DRAW-001.C2, REQ-SURPLUS-PASSES-ON-001.C2: a first load
// that draws below its command by more than the tolerance, for the
// underdraw time, is reserved no more than its draw plus the headroom, so the
// surplus beyond that reaches the second, which starts on it under its own
// rules instead of being held as serving the first.
func TestAnUnderdrawingFirstLoadPassesItsUnusedSurplusToTheSecond(t *testing.T) {
	r, p, q, surplus, _ := heldFirst(t, passOnSetup)
	d := underdrawW(p)
	r.Cap(d)
	r.Run(2*p.UnderdrawTime + p.ResponseTime + q.StartTime + 2*time.Minute)
	reserved := cappedLevel(p, d)
	if got := r.LevelW(); got != reserved {
		t.Fatalf("the first is commanded %v W, want its draw plus the headroom %v W", got, reserved)
	}
	got := r.Second().LevelW()
	if got < q.FloorW {
		t.Fatalf("the second is at %v W (%q), want it started on the surplus the first does not draw", got, r.Second().Reason())
	}
	if got > surplus-reserved {
		t.Errorf("the second is at %v W, want no more than the surplus %v W beyond the first's reserved %v W", got, surplus, reserved)
	}
}

// REQ-UNCOMMANDED-DRAW-001.C2, REQ-SURPLUS-PASSES-ON-001.C2: a first load
// drawing within the tolerance of its command releases nothing and the second
// stays held as serving it (near-miss; exactly the tolerance below is the
// boundary). The same holds a watt beyond the tolerance while its draw plus the
// headroom still reaches its command: capping it takes nothing off its level,
// so nothing is left over to release.
func TestAFirstLoadDrawingNearItsCommandReleasesNothing(t *testing.T) {
	for _, c := range []struct {
		name   string
		belowW func(p rs.Params) float64 // how far below its command the first draws
	}{
		{"near-miss: drawing half the tolerance below", func(p rs.Params) float64 { return p.ToleranceW / 2 }},
		{"boundary: drawing exactly the tolerance below", func(p rs.Params) float64 { return p.ToleranceW }},
		{"boundary: drawing a watt beyond the tolerance below, under the headroom", func(p rs.Params) float64 { return p.ToleranceW + 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, p, q, _, first := heldFirst(t, passOnSetup)
			if c.belowW(p) >= p.HeadroomW {
				t.Fatalf("a shortfall of %v W is not under the headroom %v W", c.belowW(p), p.HeadroomW)
			}
			r.Cap(first - c.belowW(p))
			r.Run(2*p.UnderdrawTime + p.ResponseTime + q.StartTime + 2*time.Minute)
			if got := r.Second().LevelW(); got != 0 || !strings.Contains(r.Second().Reason(), "higher-ranked demand") {
				t.Errorf("the second is at %v W (%q), want it held as serving the higher-ranked demand", got, r.Second().Reason())
			}
		})
	}
}

// REQ-UNCOMMANDED-DRAW-001.C2, REQ-UNDERDRAW-HEADROOM-001.C1: the release
// follows the cap, which comes once the shortfall has lasted the underdraw
// time. A shortfall that ends just short of it releases nothing and leaves the
// first's command; one that reaches it caps the command and releases.
func TestTheReleaseWaitsForTheUnderdrawTime(t *testing.T) {
	for _, c := range []struct {
		name    string
		held    func(p rs.Params) time.Duration
		release bool
	}{
		// The shortfall is counted from the first measurement showing it, a
		// control step after the draw falls, so it has lasted the underdraw time
		// one step past that time and not yet at it.
		{"boundary: a shortfall not yet counted as lasting the underdraw time", func(p rs.Params) time.Duration { return p.UnderdrawTime }, false},
		{"boundary: a shortfall counted as lasting the underdraw time", func(p rs.Params) time.Duration { return p.UnderdrawTime + every }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, p, q, _, first := heldFirst(t, passOnSetup)
			r.Cap(underdrawW(p))
			r.Run(c.held(p))
			// The cap is in force at the end of the held time exactly when the
			// shortfall has lasted the underdraw time, so a cap a step late or
			// a step early shows here.
			if capped := r.LevelW() == cappedLevel(p, underdrawW(p)); capped != c.release {
				t.Errorf("after a shortfall of %v the first is commanded %v W, capped %v, want %v", c.held(p), r.LevelW(), capped, c.release)
			}
			if !c.release {
				r.Cap(0) // the draw returns to its command
			}
			r.Run(p.UnderdrawTime + p.ResponseTime + q.StartTime + 5*time.Minute)
			if released := r.Second().LevelW() > 0; released != c.release {
				t.Errorf("after a shortfall of %v the second is at %v W (%q), released %v, want %v", c.held(p), r.Second().LevelW(), r.Second().Reason(), released, c.release)
			}
			if !c.release && r.LevelW() != first {
				t.Errorf("the first is commanded %v W, want it left at %v W", r.LevelW(), first)
			}
		})
	}
}

// REQ-UNCOMMANDED-DRAW-001.C2, REQ-SURPLUS-PASSES-ON-001.C2: where the first
// load's draw is stale or missing, nothing is released and the second is not
// started on it, for as long as the first still runs: the first is held at its
// floor on a missing draw and is stopped at the stale grace, which is another
// requirement's rule, so the case ends there.
func TestAFirstLoadsStaleDrawReleasesNothing(t *testing.T) {
	notStartedWhileFirstRuns := func(t *testing.T, r *rs.Rig) {
		t.Helper()
		for i := 0; i < 12 && r.LevelW() > 0; i++ {
			r.Run(15 * time.Second)
			if r.LevelW() > 0 && r.Second().LevelW() > 0 {
				t.Fatalf("at %v the second is at %v W (%q) while the first, drawing nothing known, runs at %v W", r.Elapsed(), r.Second().LevelW(), r.Second().Reason(), r.LevelW())
			}
		}
	}
	t.Run("the meter falls silent as the shortfall begins", func(t *testing.T) {
		r, p, _, _, _ := heldFirst(t, passOnSetup)
		r.Cap(underdrawW(p))
		r.SilenceLoadMeter()
		notStartedWhileFirstRuns(t, r)
	})
	t.Run("the meter falls silent after the cap is in force", func(t *testing.T) {
		r, p, _, _, _ := heldFirst(t, passOnSetup)
		r.Cap(underdrawW(p))
		r.Run(p.UnderdrawTime + p.ResponseTime + 2*every)
		if r.LevelW() != cappedLevel(p, underdrawW(p)) {
			t.Fatalf("the first is commanded %v W, want it capped before its meter falls silent", r.LevelW())
		}
		r.SilenceLoadMeter()
		notStartedWhileFirstRuns(t, r)
	})
}

// REQ-UNCOMMANDED-DRAW-001.C2, REQ-UNDERDRAW-HEADROOM-001.C2,
// REQ-GIVE-WAY-001.C1: once the first's draw returns to its command and its
// cap clears, its room returns and the second gives way, no sooner than the
// give-way time after it.
func TestTheSecondGivesWayWhenTheFirstsDrawRecovers(t *testing.T) {
	r, p, q, _, _ := heldFirst(t, passOnSetup)
	r.Cap(underdrawW(p))
	r.Run(2*p.UnderdrawTime + p.ResponseTime + q.StartTime + 2*time.Minute)
	started := r.Second().LevelW()
	if started < q.FloorW {
		t.Fatalf("the second is at %v W, want it started on the released surplus", started)
	}
	r.Cap(0)
	recovered := r.Elapsed()
	r.Run(giveWayTime(p, q) + 10*time.Minute)
	at, lowered := loweredBetween(r, recovered, 0)
	if !lowered {
		t.Fatalf("the second was never lowered (at %v W) after the first's draw recovered", r.Second().LevelW())
	}
	if at < recovered+giveWayTime(p, q) {
		t.Errorf("the second was lowered %v after the first's draw recovered, want no sooner than the give-way time %v", at-recovered, giveWayTime(p, q))
	}
	if at > recovered+giveWayTime(p, q)+p.UnderdrawTime+3*every {
		t.Errorf("the second was lowered %v after the first's draw recovered, want soon after the give-way time %v", at-recovered, giveWayTime(p, q))
	}
}

// REQ-UNCOMMANDED-DRAW-001.C2, REQ-LOST-LOAD-001.C4: the release bounds the
// first's share of surplus only; against the site's hard limit the first still
// counts at the higher of its command and its draw. The surplus is the same
// under every limit, so the second is offered the same released level each
// time; the first draws well under its capped command, so under a limit one
// step short of the command plus that level the second is refused (counting
// the first at its draw would admit it), and at the limit it runs.
func TestTheHardLimitStillCountsTheFirstAtTheHigherOfCommandAndDraw(t *testing.T) {
	var surplusW float64
	reach := func(t *testing.T, limitW, volts float64) (first, second float64) {
		t.Helper()
		r := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: strconv.FormatFloat(limitW/volts, 'f', -1, 64)})
		p, q := r.Params(), r.Second().Params()
		r.SetSurplus(surplusW)
		r.Run(8 * time.Minute)
		r.Cap(underdrawW(p))
		r.Run(2*p.UnderdrawTime + p.ResponseTime + q.StartTime + 4*time.Minute)
		return r.LevelW(), r.Second().LevelW()
	}
	clear := rs.New(t, passOnSetup).Params()
	surplusW = clear.MaxW - 3*clear.StepW
	volts := clear.SiteLimitW / 60
	draw := underdrawW(clear)
	first, second := reach(t, surplusW, volts)
	if second < clear.FloorW || first != cappedLevel(clear, draw) || !(draw < first) {
		t.Fatalf("under a limit at the surplus the loads are at %v W and %v W (first drawing %v W), want the first capped above its draw and the second started", first, second, draw)
	}
	// The limit one step short of the command plus the released level: counting
	// the first at its draw would admit the second, at its command it does not.
	shortW := first + second - clear.StepW
	if draw+second > shortW || first+second <= shortW {
		t.Fatalf("the limit %v W cannot tell the counts apart (first %v W, draw %v W, second %v W)", shortW, first, draw, second)
	}
	if f, s := reach(t, shortW, volts); s != 0 {
		t.Errorf("under a limit %v W short of the first's command %v W and the second's %v W the second is at %v W (first %v W), want it refused: the first counts at its command, not its draw %v W", clear.StepW, first, second, s, f, draw)
	}
}
