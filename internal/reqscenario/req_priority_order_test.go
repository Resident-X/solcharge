package reqscenario_test

import (
	"math"
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// A higher-ranked on/off load (the first) beside a lower-ranked continuous
// charger (the second, surplus-only), on a site limit clear of both. The first
// is ranked above the second, so its start is judged first.
var priorityOrderSetup = rs.Setup{OnOff: true, SecondLoad: true, SiteHardLimitA: "60"}

// startNeedW is what surplus must cover before the off first load starts: its
// on draw and the export margin.
func startNeedW(p rs.Params) float64 { return p.DeclaredOnW + p.ExportMarginW }

// giveWayTime is how long surplus must persist before a load gives way: the
// longest start time among the site's loads.
func giveWayTime(p, q rs.Params) time.Duration { return max(p.StartTime, q.StartTime) }

// loweredBetween is when the second load was first commanded lower than it was
// in the window from after to before (before zero for no end), if it was.
func loweredBetween(r *rs.Rig, after, before time.Duration) (time.Duration, bool) {
	prev := 0.0
	for _, c := range r.Second().Changes() {
		at := c.At.Sub(r.Epoch())
		if at > after && (before == 0 || at <= before) && c.W < prev {
			return at, true
		}
		prev = c.W
	}
	return 0, false
}

// settledBesideNeed is a rig whose second load runs alone on surplus one watt
// short of the first's start need, long enough for it to have settled.
func settledBesideNeed(t *testing.T) (r *rs.Rig, p, q rs.Params) {
	t.Helper()
	r = rs.New(t, priorityOrderSetup)
	p, q = r.Params(), r.Second().Params()
	r.SetSurplus(startNeedW(p) - 1)
	r.Run(p.StartTime + q.StartTime + 5*time.Minute)
	if r.Second().LevelW() < q.FloorW || r.LevelW() != 0 {
		t.Fatalf("beside a surplus one watt short of the start need the loads are at %v W (first) and %v W (second), want the second drawing and the first off", r.LevelW(), r.Second().LevelW())
	}
	return r, p, q
}

// OBL-OBJECTIVE-001.C5, OBL-OBJECTIVE-001.C3, REQ-SURPLUS-PASSES-ON-001.C2,
// REQ-GIVE-WAY-001.C2: with the first, higher-ranked load off and the second
// drawing the surplus, a surplus that covers the first's start need and the
// second's floor does not lower the second until it has persisted for the
// give-way time (a transient waits out); then the second is lowered to what
// the surplus leaves beyond the need, naming the higher-ranked demand, and the
// first starts.
func TestLowerRankedLoadGivesWaySoAnOffHigherRankedLoadStartsOnItsStartNeed(t *testing.T) {
	r, p, q := settledBesideNeed(t)
	before := r.Second().LevelW()
	surplus := startNeedW(p) + q.FloorW + 3*q.StepW
	stepAt := r.Elapsed()
	r.SetSurplus(surplus)
	giveWay := giveWayTime(p, q)

	r.Run(giveWay - every)
	if at, ok := loweredBetween(r, stepAt, 0); ok {
		t.Fatalf("the second was lowered %v after the surplus appeared, before the give-way time %v", at-stepAt, giveWay)
	}
	if r.LevelW() != 0 {
		t.Errorf("the first was started %v after the surplus appeared, before its start time", giveWay-every)
	}

	// The decision at the give-way time itself still sees less than the give-way
	// time of persistence; the first tick after it lowers the second (observed:
	// the rig's persistence is counted from the tick after the step). The first
	// follows within minutes.
	r.Run(every)
	r.Run(every)
	at, ok := loweredBetween(r, stepAt, 0)
	if !ok {
		t.Fatalf("the second was not lowered by the give-way time %v (it stayed at %v W)", giveWay, r.Second().LevelW())
	}
	if at-stepAt < giveWay {
		t.Errorf("the second was lowered %v after the surplus appeared, before the give-way time %v", at-stepAt, giveWay)
	}
	r.Run(3 * time.Minute)
	if got := r.Second().LevelW(); got < q.FloorW || got > surplus-startNeedW(p) || got >= before {
		t.Errorf("the second is at %v W (was %v W), want it lowered to between its floor %v and what the surplus leaves beyond the start need %v", got, before, q.FloorW, surplus-startNeedW(p))
	}
	if r.LevelW() != p.DeclaredOnW {
		t.Errorf("the first is commanded %v W, want its on draw %v: the surplus covers its start need", r.LevelW(), p.DeclaredOnW)
	}
	// The second names the higher-ranked demand it gave way to.
	if !strings.Contains(r.Second().Reason(), "higher-ranked") {
		t.Errorf("the second's reason is %q, want it to say the surplus serves the higher-ranked demand", r.Second().Reason())
	}
}

// OBL-OBJECTIVE-001.C5, OBL-OBJECTIVE-001.C3, REQ-SURPLUS-PASSES-ON-001.C2:
// near-miss: surplus one watt short of the first's start need starts nothing
// and lowers nothing on its account, however long it lasts; the second keeps
// the whole surplus and does not name a higher-ranked demand. Boundary: surplus
// exactly at the need reserves it, so the first starts and the second, left
// less than its floor, is lowered off.
func TestSurplusAtTheStartNeedStartsTheHigherRankedLoadAndOneWattShortStartsNothing(t *testing.T) {
	for _, c := range []struct {
		name  string
		delta float64 // surplus relative to the start need
		start bool
	}{
		{"near-miss: one watt short of the start need", -1, false},
		{"boundary: exactly the start need", 0, true},
		{"positive: a watt over the start need", 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, p, q := settledBesideNeed(t)
			before := r.Second().LevelW()
			stepAt := r.Elapsed()
			r.SetSurplus(startNeedW(p) + c.delta)
			r.Run(2*giveWayTime(p, q) + p.MinOff + 10*time.Minute)
			if !c.start {
				if r.LevelW() != 0 {
					t.Errorf("the first is commanded %v W on surplus %v W short of its start need, want it off", r.LevelW(), -c.delta)
				}
				if at, ok := loweredBetween(r, stepAt, 0); ok {
					t.Errorf("the second was lowered at %v to %v W on its account, want it never lowered", at-stepAt, r.Second().LevelW())
				}
				if got := r.Second().LevelW(); got != before {
					t.Errorf("the second is at %v W, want %v W: the level it settled at on that surplus", got, before)
				}
				if got := r.Second().LevelW(); got < q.FloorW {
					t.Errorf("the second is at %v W, want it still drawing the surplus", got)
				}
				if strings.Contains(r.Second().Reason(), "higher-ranked") {
					t.Errorf("the second's reason is %q, want no higher-ranked demand named below its start need", r.Second().Reason())
				}
				return
			}
			if r.LevelW() != p.DeclaredOnW {
				t.Errorf("the first is commanded %v W with the surplus at its start need, want %v", r.LevelW(), p.DeclaredOnW)
			}
			if got := r.Second().LevelW(); got != 0 {
				t.Errorf("the second is at %v W, want it lowered off: the surplus beyond the need is under its floor", got)
			}
		})
	}
}

// OBL-OBJECTIVE-001.C5: a running first load is reserved only its on draw,
// not its start need: beside it the second is offered the surplus less the on
// draw, a margin more than it would be offered if the start need were still
// held back. A surplus that leaves exactly the second's floor beyond the on
// draw and the margins keeps it at its floor; one that adds a whole number of
// steps puts it that many steps over.
func TestARunningHigherRankedLoadIsReservedOnlyWhatItDraws(t *testing.T) {
	p, q := rs.New(t, priorityOrderSetup).Params(), rs.New(t, priorityOrderSetup).Second().Params()
	for _, c := range []struct {
		name  string
		steps float64
	}{
		{"boundary: the surplus leaves exactly the second's floor", 0},
		{"positive: the surplus leaves five steps over its floor", 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, priorityOrderSetup)
			surplus := p.DeclaredOnW + q.FloorW + p.ExportMarginW + q.HysteresisW + c.steps*q.StepW
			if surplus < startNeedW(p) {
				t.Fatalf("surplus %v W is under the first's start need %v W", surplus, startNeedW(p))
			}
			r.SetSurplus(surplus)
			r.Run(giveWayTime(p, q) + p.StartTime + 20*time.Minute)
			if r.LevelW() != p.DeclaredOnW {
				t.Fatalf("the first is commanded %v W, want it running at %v", r.LevelW(), p.DeclaredOnW)
			}
			want := q.FloorW + c.steps*q.StepW
			if got := r.Second().LevelW(); math.Abs(got-want) > 0 {
				t.Errorf("beside the running first the second is at %v W, want %v W: the surplus less the first's on draw, not its start need", got, want)
			}
		})
	}
}

// OBL-OBJECTIVE-001.C5, REQ-GIVE-WAY-001.C1, REQ-GIVE-WAY-001.C2,
// REQ-SURPLUS-PASSES-ON-001.C2: a first load held off by its declared minimum
// off time reserves nothing: the second keeps the whole surplus, is never
// lowered and is not told it gives way, for the whole hold. Once the hold ends
// the first, now able to start, reserves its need: the second is lowered no
// sooner than the give-way time after the hold ends and the first starts.
func TestAHigherRankedLoadHeldByAProtectionReservesNothing(t *testing.T) {
	const hold = "15m"
	setup := priorityOrderSetup
	setup.Protections = map[string]string{"min_off": hold}
	setup.Tuning = map[string]string{"min_off_hold": "0s"}
	r := rs.New(t, setup)
	p, q := r.Params(), r.Second().Params()
	surplus := startNeedW(p) + q.FloorW + 3*q.StepW
	giveWay := giveWayTime(p, q)

	// Run the first, then stop it by request, and lift the request so only the
	// protection holds it off.
	r.SetSurplus(surplus)
	r.Run(p.MinOff + giveWay + p.StartTime + 10*time.Minute)
	started, ok := onAfter(r, -1)
	if !ok {
		t.Fatalf("the first load did not start on a surplus over its start need")
	}
	r.Run(started + p.MinOn + time.Minute - r.Elapsed())
	r.RequestStop()
	r.Run(2 * every)
	stopped, ok := offAfter(r, started)
	if !ok {
		t.Fatalf("the first load was not stopped")
	}
	r.ClearRequest()
	holdEnd := stopped + p.MinOff

	// Let the second take the surplus the stopped first no longer uses.
	r.Run(holdEnd - time.Minute - r.Elapsed() - 2*every)
	settled := r.Elapsed()
	held := r.Second().LevelW()
	if held <= surplus-startNeedW(p) {
		t.Fatalf("held by its protection the first reserved %v W: the second is at %v W, want it above what the surplus leaves beyond the start need (%v)", startNeedW(p), held, surplus-startNeedW(p))
	}
	if r.LevelW() != 0 {
		t.Fatalf("the first is commanded %v W inside its minimum off time", r.LevelW())
	}
	if strings.Contains(r.Second().Reason(), "higher-ranked") {
		t.Errorf("the second's reason is %q inside the hold, want no demand named it gives way to", r.Second().Reason())
	}

	r.Run(holdEnd - r.Elapsed() - every)
	if at, ok := loweredBetween(r, settled, 0); ok {
		t.Errorf("the second was lowered at %v, inside the first's hold ending at %v", at, holdEnd)
	}
	if r.LevelW() != 0 {
		t.Errorf("the first is commanded %v W inside its minimum off time", r.LevelW())
	}

	r.Run(giveWay)
	if at, ok := loweredBetween(r, settled, 0); ok {
		t.Errorf("the second was lowered at %v, %v after the hold ended, before the give-way time %v", at, at-holdEnd, giveWay)
	}

	// The tick at the give-way time after the hold ended lowers the second; the
	// first follows within minutes.
	r.Run(every)
	at, ok := loweredBetween(r, settled, 0)
	if !ok || at-holdEnd < giveWay {
		t.Errorf("the second was lowered at %v (found %v), want it lowered no sooner than the give-way time %v after the hold ended at %v", at, ok, giveWay, holdEnd)
	}
	r.Run(3 * time.Minute)
	if r.LevelW() != p.DeclaredOnW {
		t.Errorf("after the hold the first is commanded %v W, want %v: it starts once able", r.LevelW(), p.DeclaredOnW)
	}
	if got := r.Second().LevelW(); got > surplus-startNeedW(p) {
		t.Errorf("the second is at %v W after the first started, want at most %v", got, surplus-startNeedW(p))
	}
}

// OBL-OBJECTIVE-001.C5, REQ-GIVE-WAY-001.C2: a surplus that covers the first's
// start need but is withdrawn before the give-way time is a transient: the
// second takes the rise and comes back down once it is gone
// (DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS), never below where it was, the first
// does not start and the second names no higher-ranked demand.
func TestASurplusWithdrawnBeforeTheGiveWayTimeLowersNothing(t *testing.T) {
	r, p, q := settledBesideNeed(t)
	before := r.Second().LevelW()
	stepAt := r.Elapsed()
	giveWay := giveWayTime(p, q)
	r.SetSurplus(startNeedW(p) + q.FloorW + 3*q.StepW)
	r.Run(giveWay - 2*every)
	r.SetSurplus(startNeedW(p) - 1)
	r.Run(2*giveWay + p.MinOff + 10*time.Minute)
	for _, c := range r.Second().Changes() {
		if at := c.At.Sub(r.Epoch()); at > stepAt && c.W < before {
			t.Errorf("the second was lowered to %v W at %v, below the %v W it was at before a surplus withdrawn before the give-way time %v", c.W, at-stepAt, before, giveWay)
		}
	}
	if r.LevelW() != 0 {
		t.Errorf("the first is commanded %v W after a transient surplus, want it off", r.LevelW())
	}
	// Having absorbed the rise, the second comes back down to what the
	// withdrawn surplus leaves above the export margin: never below where it
	// was, never above the surplus less the margin (no import).
	if got, most := r.Second().LevelW(), startNeedW(p)-1-q.ExportMarginW; got < before || got > most {
		t.Errorf("the second is at %v W, want it between the %v W it was at before the transient and the %v W the withdrawn surplus leaves above the export margin", got, before, most)
	}
	if strings.Contains(r.Second().Reason(), "higher-ranked") {
		t.Errorf("the second's reason is %q, want no higher-ranked demand named after the surplus was withdrawn", r.Second().Reason())
	}
}

// twoDemandSetup is two continuous chargers on the two-load rig, each carrying
// a surplus-only standing demand all day, the second's ranked ahead of the
// first's when secondFirst.
func twoDemandSetup(secondFirst bool) rs.Setup {
	return rs.Setup{SecondLoad: true, SiteHardLimitA: "60", SecondFirst: secondFirst,
		StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}}
}

// OBL-OBJECTIVE-001.C5: with surplus that cannot serve both continuous loads
// for a sustained period, the load whose demand comes first in the standing
// policy's priority order is served and the other is held for it; exchanging
// the two demands' places, and nothing else, exchanges which is served
// (positive); running the same day with the order unchanged does not (near-miss).
func TestTheLoadServedIsTheOneTheStandingPolicyRanksFirst(t *testing.T) {
	// served is which of the two loads is drawing after the same sustained day,
	// 1 the first, 2 the second, 0 neither or both.
	served := func(t *testing.T, secondFirst bool) int {
		r := rs.New(t, twoDemandSetup(secondFirst))
		p, q := r.Params(), r.Second().Params()
		r.SetSurplus(p.MaxW - 3*p.StepW)
		r.Run(giveWayTime(p, q) + p.StartTime + q.StartTime + 20*time.Minute)
		first, second := r.LevelW() >= p.FloorW, r.Second().LevelW() >= q.FloorW
		switch {
		case first && !second:
			if !strings.Contains(r.Second().Reason(), "higher-ranked demand") {
				t.Errorf("the second is held with reason %q, want it to name the higher-ranked demand", r.Second().Reason())
			}
			return 1
		case second && !first:
			if !strings.Contains(r.Reason(), "higher-ranked demand") {
				t.Errorf("the first is held with reason %q, want it to name the higher-ranked demand", r.Reason())
			}
			return 2
		}
		t.Fatalf("the loads are at %v W (first) and %v W (second), want exactly one served", r.LevelW(), r.Second().LevelW())
		return 0
	}
	t.Run("positive: the order exchanged exchanges the served load", func(t *testing.T) {
		t.Parallel()
		a := served(t, false)
		b := served(t, true)
		if a != 1 || b != 2 {
			t.Errorf("served load is %d with the first ranked first and %d with the second ranked first, want 1 and 2", a, b)
		}
	})
	t.Run("near-miss: the order unchanged serves the same load", func(t *testing.T) {
		t.Parallel()
		a := served(t, false)
		b := served(t, false)
		if a != b || a != 1 {
			t.Errorf("served load is %d then %d with the order unchanged, want the first both times", a, b)
		}
	})
}

// OBL-OBJECTIVE-001.C5, REQ-GIVE-WAY-001.C2, DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS:
// with the higher-ranked first load off and the second drawing the surplus, a
// rise that covers the first's start need but has not lasted the give-way time
// is taken by the second: it rises above its level before the rise and is never
// lowered in that window, the first is not started on a transient, and the
// second's reason never names the higher-ranked demand.
func TestALowerRankedContinuousLoadRisesToTakeATransientRise(t *testing.T) {
	r, p, q := settledBesideNeed(t)
	before := r.Second().LevelW()
	giveWay := giveWayTime(p, q)
	stepAt := r.Elapsed()
	r.SetSurplus(startNeedW(p) + q.FloorW + 3*q.StepW)
	for r.Elapsed()-stepAt < giveWay-2*every {
		r.Run(every)
		if strings.Contains(r.Second().Reason(), "higher-ranked") {
			t.Fatalf("the second's reason is %q %v into the rise, want no higher-ranked demand named", r.Second().Reason(), r.Elapsed()-stepAt)
		}
	}
	if got := r.Second().LevelW(); got <= before {
		t.Errorf("the second is at %v W %v into a rise shorter than the give-way time %v, want it risen above %v W", got, r.Elapsed()-stepAt, giveWay, before)
	}
	if at, ok := loweredBetween(r, stepAt, 0); ok {
		t.Errorf("the second was lowered at %v into the transient rise, want it only to rise", at-stepAt)
	}
	if got := r.LevelW(); got != 0 {
		t.Errorf("the first is commanded %v W %v into a rise shorter than the give-way time, want it not started on a transient", got, r.Elapsed()-stepAt)
	}
}

// unpairedCadenceSetup is the priority-order pair with every load measured at
// twice the site's cadence, five seconds out of step, so that decisions
// alternate between those with a site measurement every load has been measured
// after and those without.
var unpairedCadenceSetup = func() rs.Setup {
	s := priorityOrderSetup
	s.Load = rs.LoadModel{MeterEvery: 2 * every, MeterOffset: every / 2}
	return s
}()

func settledBesideNeedUnpaired(t *testing.T) (r *rs.Rig, p, q rs.Params) {
	t.Helper()
	r = rs.New(t, unpairedCadenceSetup)
	p, q = r.Params(), r.Second().Params()
	r.SetSurplus(startNeedW(p) - 1)
	r.Run(p.StartTime + q.StartTime + 5*time.Minute)
	if r.Second().LevelW() < q.FloorW || r.LevelW() != 0 {
		t.Fatalf("beside a surplus one watt short of the start need the loads are at %v W (first) and %v W (second), want the second drawing and the first off", r.LevelW(), r.Second().LevelW())
	}
	return r, p, q
}

// REQ-GIVE-WAY-001.C2, OBL-OBJECTIVE-001.C5: when the loads' own meters report
// on a different cadence from the site's, so that some decisions have no site
// and load measurement paired, surplus that lasts the give-way time still lowers
// the lower-ranked load for the waiting higher-ranked one (positive), and not
// before the give-way time (boundary).
func TestGiveWayHappensWhenSomeDecisionsHaveNoPairedMeasurement(t *testing.T) {
	r, p, q := settledBesideNeedUnpaired(t)
	before := r.Second().LevelW()
	stepAt := r.Elapsed()
	r.SetSurplus(startNeedW(p) + q.FloorW + 3*q.StepW)
	giveWay := giveWayTime(p, q)
	r.Run(giveWay - every)
	if at, ok := loweredBetween(r, stepAt, 0); ok {
		t.Fatalf("the second was lowered %v after the surplus appeared, before the give-way time %v", at-stepAt, giveWay)
	}
	r.Run(5 * time.Minute)
	at, ok := loweredBetween(r, stepAt, 0)
	if !ok {
		t.Fatalf("the second was never lowered for the waiting higher-ranked load (it stayed at %v W, was %v W)", r.Second().LevelW(), before)
	}
	if at-stepAt < giveWay {
		t.Errorf("the second was lowered %v after the surplus appeared, before the give-way time %v", at-stepAt, giveWay)
	}
	if r.LevelW() != p.DeclaredOnW {
		t.Errorf("the first is commanded %v W, want its on draw %v", r.LevelW(), p.DeclaredOnW)
	}
}

// REQ-GIVE-WAY-001.C2: near-miss on the same cadences: a surplus withdrawn
// before the give-way time lowers nothing below where the second was.
func TestAWithdrawnSurplusGivesNoWayWhenSomeDecisionsHaveNoPairedMeasurement(t *testing.T) {
	r, p, q := settledBesideNeedUnpaired(t)
	before := r.Second().LevelW()
	stepAt := r.Elapsed()
	giveWay := giveWayTime(p, q)
	r.SetSurplus(startNeedW(p) + q.FloorW + 3*q.StepW)
	r.Run(giveWay - 2*every)
	r.SetSurplus(startNeedW(p) - 1)
	r.Run(2*giveWay + p.MinOff + 10*time.Minute)
	for _, c := range r.Second().Changes() {
		if at := c.At.Sub(r.Epoch()); at > stepAt && c.W < before {
			t.Errorf("the second was lowered to %v W at %v, below the %v W it was at before a surplus withdrawn before the give-way time %v", c.W, at-stepAt, before, giveWay)
		}
	}
	if r.LevelW() != 0 {
		t.Errorf("the first is commanded %v W after a transient surplus, want it off", r.LevelW())
	}
}

// REQ-GIVE-WAY-001.C2: near-miss on the unequal cadences. A surplus that dips
// below the waiting higher-ranked load's need for one site reading restarts the
// give-way time wherever the dip falls against the load meters, including on a
// decision with no paired measurement: the second is not lowered before the
// give-way time has passed since the dip ended. Boundary: it is lowered once
// the surplus has then lasted the give-way time.
func TestADipSeenOnAnUnpairedDecisionRestartsTheGiveWayTime(t *testing.T) {
	t.Parallel()
	for off := time.Duration(0); off < 2*every; off += time.Second {
		r, p, q := settledBesideNeedUnpaired(t)
		giveWay := giveWayTime(p, q)
		high := startNeedW(p) + q.FloorW + 3*q.StepW
		r.SetSurplus(high)
		r.Run(giveWay/2 + off)
		r.SetSurplus(startNeedW(p) - 1)
		r.Run(every)
		dipEnd := r.Elapsed()
		r.SetSurplus(high)
		r.Run(giveWay - every)
		if at, ok := loweredBetween(r, dipEnd, 0); ok {
			t.Fatalf("dip offset %v: the second was lowered at %v, before the give-way time %v had passed since the dip ended at %v", off, at, giveWay, dipEnd)
		}
		r.Run(giveWay + 3*every)
		if _, ok := loweredBetween(r, dipEnd, 0); !ok {
			t.Fatalf("dip offset %v: the second was never lowered after the surplus lasted the give-way time %v from the dip's end", off, giveWay)
		}
	}
}
