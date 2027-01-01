package reqscenario_test

import (
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// linkLostFor is a rig whose load has started and settled and whose link then
// goes away, run on for d; it returns the rig and the time, from its epoch, of
// the load's last report before the link went.
func linkLostFor(t *testing.T, d time.Duration) (*rs.Rig, time.Duration) {
	t.Helper()
	r := settled(t, rs.Setup{}, 3000)
	last := r.Elapsed()
	r.LoseLink(true)
	r.Run(d)
	return r, last
}

func isShown(d rs.Decided, condition string) bool { return slices.Contains(d.Shown, condition) }

// REQ-LOST-LOAD-001.C1: a load is treated as lost no later than the configured
// bound after its last report. Every decision a bound or more after the last
// report shows the load lost, and none before it does.
func TestALoadIsLostWithinTheBoundOfItsLastReport(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	r, last := linkLostFor(t, 3*p.LossBound)
	lastAt := r.Epoch().Add(last)
	t.Run("positive", func(t *testing.T) {
		// Long after the bound the load is lost, on every decision, and says so.
		n := 0
		for _, d := range r.Decisions() {
			if age := d.At.Sub(lastAt); age >= p.LossBound {
				n++
				if !isShown(d, "lost") || d.Binding != "lost-link" {
					t.Errorf("the decision %v after the last report shows %v, binding %q, want the load lost", age, d.Shown, d.Binding)
				}
			}
		}
		if n == 0 {
			t.Fatal("no decision was taken after the bound")
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// A load whose last report is not yet a bound old is not lost.
		n := 0
		for _, d := range r.Decisions() {
			if age := d.At.Sub(lastAt); age > 0 && age < p.LossBound {
				n++
				if isShown(d, "lost") {
					t.Errorf("the load is shown lost %v after its last report, inside the bound %v", age, p.LossBound)
				}
			}
		}
		if n == 0 {
			t.Fatal("no decision was taken inside the bound")
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// The decision exactly a bound after the last report shows it lost.
		found := false
		for _, d := range r.Decisions() {
			if d.At.Sub(lastAt) == p.LossBound {
				found = true
				if !isShown(d, "lost") {
					t.Errorf("the decision exactly %v after the last report shows %v, want the load lost", p.LossBound, d.Shown)
				}
			}
		}
		if !found {
			t.Errorf("no decision was taken exactly %v after the last report", p.LossBound)
		}
	})
}

// REQ-LOST-LOAD-001.C3: a load's session continues while the load is lost;
// losing the link to a load does not by itself make the load unavailable.
func TestLosingTheLinkDoesNotEndTheSession(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	t.Run("positive", func(t *testing.T) {
		// Lost for a long time, the session is the one it was, open, and it is
		// the same one when the link comes back.
		r := settled(t, rs.Setup{}, 3000)
		before := r.Accounts().Open
		if before == nil {
			t.Fatal("the load has no session before the link is lost")
		}
		r.LoseLink(true)
		r.Run(p.LossBound + 20*time.Minute)
		if len(r.Decisions()) == 0 || !isShown(r.Decisions()[len(r.Decisions())-1], "lost") {
			t.Fatalf("the load is not shown lost: %v", r.Shown())
		}
		during := r.Accounts()
		if during.Open == nil || !during.Open.Start.Equal(before.Start) || len(during.Ended) != 0 {
			t.Errorf("while lost the session is %v with %d ended, want the one that began at %v still open", during.Open, len(during.Ended), before.Start)
		}
		r.LoseLink(false)
		r.Run(10 * time.Minute)
		after := r.Accounts()
		if after.Open == nil || !after.Open.Start.Equal(before.Start) || len(after.Ended) != 0 {
			t.Errorf("once the link is back the session is %v with %d ended, want the one that began at %v", after.Open, len(after.Ended), before.Start)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// A load that really is unavailable does end its session: the same
		// stretch with the load unplugged is not the same session.
		r := settled(t, rs.Setup{}, 3000)
		r.Plug(false)
		r.Run(p.LossBound + 10*time.Minute)
		a := r.Accounts()
		if a.Open != nil || len(a.Ended) != 1 {
			t.Errorf("after the load was unplugged the open session is %v with %d ended, want it ended", a.Open, len(a.Ended))
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// At the first decision that shows the load lost, and one a decision
		// before it, the session is open and the load is not unavailable.
		r, last := linkLostFor(t, p.LossBound)
		lastAt := r.Epoch().Add(last)
		if a := r.Accounts(); a.Open == nil || len(a.Ended) != 0 {
			t.Errorf("the session is %v with %d ended as the bound passes", a.Open, len(a.Ended))
		}
		for _, d := range r.Decisions() {
			if age := d.At.Sub(lastAt); age >= p.LossBound-decisionEvery && age <= p.LossBound && slices.Contains(d.Shown, "idle") {
				t.Errorf("the load is shown idle %v after its last report", age)
			}
		}
	})
}

// REQ-LOST-LOAD-001.C4: each connected load is counted against the site's hard
// limit at the higher of its commanded and its measured draw. A load drawing
// above its command, within the tolerance, is counted at what it draws: a
// raise that its commanded level would leave under the site's limit is refused
// where the measured draw would put the load over it.
func TestALoadDrawingAboveItsCommandIsCountedAtItsDraw(t *testing.T) {
	// raised reports whether a load that settles at its commanded level, then
	// draws its tolerance above it, is raised one step on a surplus that
	// supports it, under a site hard limit of limitA amps; and the level, the
	// draw and the limit in watts.
	raised := func(t *testing.T, limitA float64) (ok bool, level, draw, limitW float64) {
		t.Helper()
		setup := rs.Setup{SiteHardLimitA: strconv.FormatFloat(limitA, 'f', -1, 64)}
		r := settled(t, setup, 2500)
		p := r.Params()
		level = r.LevelW()
		draw = level + p.ToleranceW
		r.Ignore(draw)
		r.SetSurplus(riseSurplus(level, p))
		r.Run(5 * time.Minute)
		return r.LevelW() > level, level, draw, p.SiteLimitW
	}
	for _, c := range []struct {
		name   string
		limitA float64
		want   bool
	}{
		// 2645 W is the commanded 2300 W and the tolerance, at 230 V: 11.5 A.
		{"positive: the draw is over the limit, the command is not", 11.4, false},
		{"near-miss: the limit well above the draw", 12, true},
		{"boundary: the draw is exactly the limit", 11.5, true},
		{"boundary: the draw a hundredth of a watt over the limit", 11.4999, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, level, draw, limitW := raised(t, c.limitA)
			if got != c.want {
				t.Errorf("raise from %v W with the load drawing %v W under a site limit of %v W: raised=%v, want %v", level, draw, limitW, got, c.want)
			}
		})
	}
	t.Run("near-miss: drawing less than commanded", func(t *testing.T) {
		// A load drawing less than its command is counted at the command: the
		// limit that stops a draw above it lets a draw below it raise.
		setup := rs.Setup{SiteHardLimitA: "11.4"}
		r := settled(t, setup, 2500)
		p := r.Params()
		level := r.LevelW()
		r.Cap(level - p.ToleranceW)
		r.SetSurplus(riseSurplus(level, p))
		r.Run(5 * time.Minute)
		if r.LevelW() > p.SiteLimitW {
			t.Errorf("commanded %v W over the site limit %v W", r.LevelW(), p.SiteLimitW)
		}
		if r.LevelW() != level+p.StepW {
			t.Errorf("level %v W after the raise, want one step up from %v W", r.LevelW(), level)
		}
	})
}

// REQ-LOST-LOAD-001.C4: a raise is judged against the site's hard limit with
// the limit inclusive, whether the load draws less than or exactly its command.
// The rig holds one load, whose own ceiling is the lower of its limit and the
// site's, so a raise is refused on that ceiling before the count of the load at
// the higher of its command and its draw is reached. These cases therefore do
// NOT tell counting at the command from counting at the measured draw (a
// mutation to the measured draw alone passes them). That half of the clause is
// proved with two loads, where the second's raise sees the first's counted
// current (TestASecondLoadsRaiseCountsTheFirstAtTheHigherOfItsCommandAndItsDraw).
func TestARaiseUnderTheSiteLimitWithALoadDrawingBelowItsCommand(t *testing.T) {
	// stepped reports whether a settled load is raised one step under a site
	// hard limit of limitA amps, its measured draw held at drawW below (or at)
	// its command; and the command it was raised from, the command a raise
	// would reach, the draw and the limit in watts.
	stepped := func(t *testing.T, limitA, below float64) (ok bool, from, to, draw, limitW float64) {
		t.Helper()
		r := settled(t, rs.Setup{SiteHardLimitA: strconv.FormatFloat(limitA, 'f', -1, 64)}, 2500)
		p := r.Params()
		from = r.LevelW()
		to = from + p.StepW
		draw = from - below*p.ToleranceW
		if below > 0 {
			r.Cap(draw)
		}
		r.SetSurplus(riseSurplus(from, p))
		r.Run(5 * time.Minute)
		return r.LevelW() > from, from, to, draw, p.SiteLimitW
	}
	// The command is 2300 W and a raise reaches 2415 W, which is 10.5 A at 230 V;
	// the measured draw below it is 1955 W, 8.5 A.
	for _, c := range []struct {
		name   string
		limitA float64
		below  float64 // the draw's shortfall from the command, in tolerances
		want   bool
	}{
		{"positive: the limit is between the draw and the raised command", 10.4, 1, false},
		{"near-miss: the same draw, the limit above the raised command", 11, 1, true},
		{"boundary: the limit exactly the raised command, drawing below", 10.5, 1, true},
		{"boundary: the limit a hair under the raised command, drawing below", 10.4999, 1, false},
		{"boundary: drawing exactly the command, the limit exactly the raised command", 10.5, 0, true},
		{"boundary: drawing exactly the command, the limit a hair under the raised command", 10.4999, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, from, to, draw, limitW := stepped(t, c.limitA, c.below)
			if got != c.want {
				t.Errorf("raise from %v W to %v W with the load drawing %v W under a site limit of %v W: raised=%v, want %v", from, to, draw, limitW, got, c.want)
			}
		})
	}
}

// REQ-LOST-LOAD-001.C4: with two loads on one site, a raise of the second load
// is judged against the site's hard limit with the first load counted at the
// higher of its command and its measured draw, the limit inclusive. The first
// load draws a little over its command (positive: the limit between the
// command and the draw, so the raise is refused where counting at the command
// alone would allow it) or a little under it (positive and near-miss: counted
// at its command, so the raise is refused where counting at its draw alone
// would allow it); with the limit clear the raise goes ahead; and a total
// exactly at the limit is within it, a hair over it is not (boundary).
func TestASecondLoadsRaiseCountsTheFirstAtTheHigherOfItsCommandAndItsDraw(t *testing.T) {
	const surplus = 7000
	// Both loads settle on the surplus under a site limit clear of them: the
	// first at its own maximum, the second at the level the rest carries,
	// which is the same under every limit the cases below set.
	const clearA = 35
	clear := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: strconv.Itoa(clearA)})
	p := clear.Params()
	volts := p.SiteLimitW / clearA
	clear.SetSurplus(surplus)
	clear.Run(5 * time.Minute)
	first, second := clear.LevelW(), clear.Second().LevelW()
	if first != p.MaxW || second < p.FloorW {
		t.Fatalf("the loads settled at %v W and %v W, want the first at its maximum %v W and the second running", first, second, p.MaxW)
	}
	// offBy is how far the first load's draw is from its command: under the
	// step, so the loads settle within every limit below.
	offBy := p.StepW / 2
	// reach is the level the second load ends at once the surplus allows it a
	// raise, the first load drawing drawW whatever it is commanded, under a
	// site limit of limitW watts.
	reach := func(t *testing.T, limitW, drawW float64) float64 {
		t.Helper()
		r := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: strconv.FormatFloat(limitW/volts, 'f', -1, 64)})
		r.SetSurplus(surplus)
		r.Run(5 * time.Minute)
		if r.LevelW() != first || r.Second().LevelW() != second {
			t.Fatalf("under a limit of %v W the loads settled at %v W and %v W, want %v W and %v W", limitW, r.LevelW(), r.Second().LevelW(), first, second)
		}
		if drawW > first {
			r.Ignore(drawW)
		} else if drawW < first {
			r.Cap(drawW)
		}
		r.SetSurplus(surplus + riseSurplus(0, p))
		r.Run(5 * time.Minute)
		return r.Second().LevelW()
	}
	// The raise the surplus carries the second load to is worked out under a
	// clear limit for each draw, so a refusal below is the limit's.
	over, under := first+offBy, first-offBy
	target := map[float64]float64{}
	for _, d := range []float64{over, first, under} {
		target[d] = reach(t, p.SiteLimitW, d)
		if target[d] <= second {
			t.Fatalf("the second load was not raised from %v W with the first drawing %v W under a clear limit", second, d)
		}
	}
	for _, c := range []struct {
		name  string
		drawW float64 // what the first load draws
		limit float64 // the site limit in watts
		want  bool
	}{
		// Counted at the higher of its command and its draw, the first load
		// and the raised second make a total of counted(d) + target[d].
		{"positive: drawing over its command, the limit between the command and the draw", over, first + target[over] + offBy/2, false},
		{"near-miss: drawing over its command, the limit clear of the draw", over, over + target[over] + p.StepW, true},
		{"boundary: drawing over its command, the total exactly the limit", over, over + target[over], true},
		{"boundary: drawing over its command, the total a hair over the limit", over, over + target[over] - 0.01, false},
		{"positive: drawing under its command, counted at the command, the limit under it", under, first + target[under] - offBy/2, false},
		{"near-miss: drawing under its command, the limit clear of the command", under, first + target[under] + p.StepW, true},
		{"boundary: drawing under its command, the total at the command exactly the limit", under, first + target[under], true},
		{"boundary: drawing under its command, the total at the command a hair over the limit", under, first + target[under] - 0.01, false},
		{"boundary: drawing exactly its command, the total exactly the limit", first, first + target[first], true},
		{"boundary: drawing exactly its command, the total a hair over the limit", first, first + target[first] - 0.01, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// Refused the raise, it runs at the highest level that fits beside
			// the first as counted.
			held := math.Max(second, math.Floor((c.limit-math.Max(c.drawW, first))/p.StepW+1e-9)*p.StepW)
			switch got := reach(t, c.limit, c.drawW); {
			case got == target[c.drawW]:
				if !c.want {
					t.Errorf("second load raised to %v W with the first commanded %v W and drawing %v W under a site limit of %v W, want it refused", got, first, c.drawW, c.limit)
				}
			case got == held:
				if c.want {
					t.Errorf("second load refused a raise to %v W with the first commanded %v W and drawing %v W under a site limit of %v W, want it raised", target[c.drawW], first, c.drawW, c.limit)
				}
			default:
				t.Errorf("under a site limit of %v W the second load ended at %v W, want %v W or the raise to %v W", c.limit, got, second, target[c.drawW])
			}
		})
	}
}

// REQ-LOST-LOAD-001.C2: with the first of two loads lost at a high last
// command, a raise of the second keeps the commanded draws plus the lost
// load's possible draw within the site's hard limit, the limit inclusive. Every
// case is judged inside the lost load's fail-safe window (counting it after
// the fail-safe time is another clause). The lost load's possible draw is its
// last command, or, where its meter has gone silent after its real draw was
// pushed above its command, that stale draw, which is the higher: so the same
// limit that allows a raise with the load lost at its command refuses it with
// the stale draw counted. The limit between the counted total and the raised
// total refuses the raise (positive), a limit clear of it allows it
// (near-miss), and the total exactly at the limit is raised and a hair over it
// is not (boundary).
func TestASecondLoadsRaiseKeepsALostFirstsPossibleDrawWithinTheSiteLimit(t *testing.T) {
	const surplus = 7000
	// The loads settle under a site limit clear of them.
	const clearA = 35
	clear := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: strconv.Itoa(clearA)})
	p := clear.Params()
	volts := p.SiteLimitW / clearA
	// over is how far the first load's real draw is pushed above its command:
	// under the step, so the loads settle within every limit below.
	over := p.StepW / 2
	// reach is the level the second load ends at once the first is lost and the
	// surplus allows a raise, under a site limit of limitW watts; stale has the
	// first load's meter fall silent with its draw over its command.
	reach := func(t *testing.T, limitW float64, stale bool) (first, second float64) {
		t.Helper()
		r := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: strconv.FormatFloat(limitW/volts, 'f', -1, 64)})
		r.SetSurplus(surplus)
		r.Run(5 * time.Minute)
		first, second = r.LevelW(), r.Second().LevelW()
		if first != p.MaxW || second < p.FloorW {
			t.Fatalf("under a limit of %v W the loads settled at %v W and %v W, want the first at its maximum %v W and the second running", limitW, first, second, p.MaxW)
		}
		if stale {
			r.Ignore(first + over)
			r.Run(p.LoadFreshness / 2) // the draw is measured at least once
			r.SilenceLoadMeter()
		}
		r.LoseLink(true)
		r.SetSurplus(surplus + riseSurplus(0, p))
		// Inside the fail-safe window, which runs from the loss being seen.
		r.Run(p.LossBound + p.FailSafeTime/2)
		return first, r.Second().LevelW()
	}
	for _, v := range []struct {
		name  string
		stale bool
	}{{"lost", false}, {"lost with its meter silent", true}} {
		t.Run(v.name, func(t *testing.T) {
			first, target := reach(t, p.SiteLimitW, v.stale)
			counted := first // the lost load's possible draw
			if v.stale {
				counted = first + over
			}
			// What the second held before the loss, to tell a refusal from a raise.
			held := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: strconv.Itoa(clearA)})
			held.SetSurplus(surplus)
			held.Run(5 * time.Minute)
			before := held.Second().LevelW()
			if target <= before {
				t.Fatalf("the second load was not raised from %v W with the first lost under a clear limit", before)
			}
			for _, c := range []struct {
				name  string
				limit float64
				want  bool
			}{
				{"positive: the limit between the counted total and the raised total", counted + target - over/2, false},
				{"near-miss: the limit clear of the raised total", counted + target + p.StepW, true},
				{"boundary: the total exactly the limit", counted + target, true},
				{"boundary: the total a hair over the limit", counted + target - 0.01, false},
			} {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					_, got := reach(t, c.limit, v.stale)
					switch {
					case got == target:
						if !c.want {
							t.Errorf("second raised to %v W with the first lost at %v W under a site limit of %v W, want it refused", got, counted, c.limit)
						}
					case got == before:
						if c.want {
							t.Errorf("second refused a raise to %v W with the first lost at %v W under a site limit of %v W, want it raised", target, counted, c.limit)
						}
					default:
						t.Errorf("under a site limit of %v W the second load ended at %v W, want %v W or the raise to %v W", c.limit, got, before, target)
					}
				})
			}
		})
	}
}
