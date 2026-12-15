package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

const runW = 2300.0

// warmup is how many intervals a run's first command takes to show in the
// accounts: the load follows its command, and its draw and the site's import
// are read from then on.
const warmup = 3

// intervals are the steps between consecutive snapshots with the accounts as
// they stood at each end.
type interval struct {
	From, To rs.Accounts
	epoch    time.Time
}

// at is how far into the run the interval ends.
func (i interval) at() time.Duration { return i.To.At.Sub(i.epoch) }

func (i interval) hours() float64 { return i.To.At.Sub(i.From.At).Hours() }

// attributedWh is the import the ledger blamed on the load over the interval.
func (i interval) attributedWh() float64 { return attributedWh(i.To.Load) - attributedWh(i.From.Load) }

func intervalsOf(r *rs.Rig) []interval {
	s := r.Snapshots()
	var out []interval
	for k := 1; k < len(s); k++ {
		if s[k].At.After(s[k-1].At) {
			out = append(out, interval{s[k-1], s[k], r.Epoch()})
		}
	}
	return out
}

// runForced is a load held by a scheduled forced run of runW on a site
// whose surplus is surplusW, run for three minutes.
func runForced(t *testing.T, surplusW float64) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{ScheduledRuns: []rs.Window{forcedRunAllDay(runW)}})
	r.SetSurplus(surplusW)
	r.Run(3 * time.Minute)
	return r
}

// REQ-IMPORT-CONSERVATION-001.C1: while the load is the only consumer, the
// import attributed to it (intended plus unintended) matches the site meter's
// import, interval by interval and over the run: where surplus covers part of
// its draw the import is the part it does not cover, and where import equals
// its draw it is all of it.
func TestAttributedImportMatchesTheSiteMetersImport(t *testing.T) {
	for _, c := range []struct {
		name     string
		surplusW float64
	}{
		{"positive: surplus covers part of the draw", 1000},
		{"near-miss: surplus covers the draw but a watt", runW - 1},
		{"boundary: import equals the load's draw", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := runForced(t, c.surplusW)
			want := runW - c.surplusW
			var sumAttr, sumSite float64
			for k, iv := range intervalsOf(r) {
				if k < warmup {
					continue
				}
				if iv.To.SiteImportW != want {
					t.Fatalf("interval ending %v: the site meter reports %v W of import, want %v W: the scenario's own premise", iv.To.At.Sub(r.Epoch()), iv.To.SiteImportW, want)
				}
				if got, site := iv.attributedWh(), iv.To.SiteImportW*iv.hours(); !near(got, site, 1e-6) {
					t.Errorf("interval ending %v: %v Wh attributed to the load, the site meter's import is %v Wh", iv.To.At.Sub(r.Epoch()), got, site)
				}
				sumAttr += iv.attributedWh()
				sumSite += iv.To.SiteImportW * iv.hours()
			}
			if sumSite == 0 && want > 0 || !near(sumAttr, sumSite, 1e-6) {
				t.Errorf("over the run %v Wh attributed, the site meter's import is %v Wh", sumAttr, sumSite)
			}
		})
	}
}

// REQ-IMPORT-CONSERVATION-001.C1: import beyond the load's own consumption is
// not its: a house load's import is the site's and not attributed, so the
// attributed import then falls short of the site meter's, by exactly what the
// load did not draw.
func TestImportOfAnotherConsumerIsNotAttributedToTheLoad(t *testing.T) {
	const houseW = 1500.0
	r := runForced(t, -houseW)
	for k, iv := range intervalsOf(r) {
		if k < warmup {
			continue
		}
		if iv.To.SiteImportW != runW+houseW {
			t.Fatalf("the site meter reports %v W of import, want %v W", iv.To.SiteImportW, runW+houseW)
		}
		if got, want := iv.attributedWh(), runW*iv.hours(); !near(got, want, 1e-6) {
			t.Errorf("interval ending %v: %v Wh attributed, want the load's own %v Wh and no house import", iv.To.At.Sub(r.Epoch()), got, want)
		}
	}
}

// REQ-IMPORT-CONSERVATION-001.C2: no load is blamed beyond its own draw, at
// every interval and not only over the day: where the site imports more than
// the load draws (a house load), where the load draws nothing (so none of the
// import is its), and where import equals its draw (all of it, no more).
func TestNoLoadIsBlamedBeyondItsOwnDraw(t *testing.T) {
	const houseW = 3000.0
	check := func(t *testing.T, r *rs.Rig) []interval {
		t.Helper()
		ivs := intervalsOf(r)
		if len(ivs) == 0 {
			t.Fatal("no interval was taken")
		}
		for _, iv := range ivs {
			own := iv.To.Load.Total.Sum() - iv.From.Load.Total.Sum()
			if got := iv.attributedWh(); got > own+1e-9 {
				t.Errorf("interval ending %v: %v Wh of import attributed to a load that consumed %v Wh", iv.To.At.Sub(r.Epoch()), got, own)
			}
			if bound := max(iv.From.LoadDrawW, iv.To.LoadDrawW) * iv.hours(); iv.attributedWh() > bound+1e-9 {
				t.Errorf("interval ending %v: %v Wh attributed, the load draws at most %v Wh over it", iv.To.At.Sub(r.Epoch()), iv.attributedWh(), bound)
			}
		}
		return ivs
	}
	t.Run("positive: the site imports more than the load draws", func(t *testing.T) {
		r := runForced(t, -houseW)
		ivs := check(t, r)
		last := ivs[len(ivs)-1]
		if last.To.SiteImportW <= last.To.LoadDrawW {
			t.Fatalf("premise: site import %v W is not above the load's draw %v W", last.To.SiteImportW, last.To.LoadDrawW)
		}
		if got, want := last.attributedWh(), last.To.LoadDrawW*last.hours(); !near(got, want, 1e-6) {
			t.Errorf("%v Wh attributed, want the load's draw %v Wh", got, want)
		}
	})
	t.Run("near-miss: a load that draws nothing is blamed for nothing", func(t *testing.T) {
		r := rs.New(t, rs.Setup{Unplugged: true})
		r.SetSurplus(-houseW)
		r.Run(3 * time.Minute)
		check(t, r)
		last := r.Accounts()
		if last.SiteImportW != houseW || attributedWh(last.Load) != 0 {
			t.Errorf("site import %v W (want %v), %v Wh attributed to a load that draws nothing", last.SiteImportW, houseW, attributedWh(last.Load))
		}
	})
	t.Run("boundary: import equal to the draw is all the load's, and no more", func(t *testing.T) {
		r := runForced(t, 0)
		ivs := check(t, r)
		last := ivs[len(ivs)-1]
		if last.To.SiteImportW != last.To.LoadDrawW {
			t.Fatalf("premise: site import %v W, load draw %v W", last.To.SiteImportW, last.To.LoadDrawW)
		}
		if got, want := last.attributedWh(), last.To.LoadDrawW*last.hours(); !near(got, want, 1e-6) {
			t.Errorf("%v Wh attributed, want all of the load's %v Wh", got, want)
		}
	})
}
