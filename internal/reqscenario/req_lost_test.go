package reqscenario_test

import (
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

// REQ-LOST-LOAD-001.C4: a load is counted at its commanded level even where it
// draws less. A raise whose new command would take the site over its hard limit
// is refused although the load's measured draw sits well under the limit; the
// limit alone decides it. The rig holds one load, whose own ceiling is the
// lower of its limit and the site's, so this pins the commanded side of the
// count (a load drawing under its command is not counted at the draw alone,
// and the limit is inclusive); the other-loads side, a load counted at a
// command above its draw against a second load's raise, needs a second load
// the rig does not have.
func TestALoadDrawingBelowItsCommandIsCountedAtTheCommand(t *testing.T) {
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
