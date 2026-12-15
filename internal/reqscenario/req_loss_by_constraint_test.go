package reqscenario_test

import (
	"os"
	"regexp"
	"slices"
	"sort"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// documented is the binding names the state documentation's energy section
// lists: its bullet list of backticked names.
func documented(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../../docs/STATE.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	start := regexp.MustCompile(`(?m)^## The energy section$`).FindStringIndex(text)
	if start == nil {
		t.Fatal("docs/STATE.md has no energy section")
	}
	body := text[start[1]:]
	if end := regexp.MustCompile(`(?m)^## `).FindStringIndex(body); end != nil {
		body = body[:end[0]]
	}
	var out []string
	for _, m := range regexp.MustCompile("(?m)^- `([a-z-]+)`$").FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

// lossRun is a load taken through a varied stretch of the day: it starts on
// plentiful surplus, a house load then takes the surplus and more (import
// while it is cut), surplus comes back and the site meter then goes silent.
func lossRun(t *testing.T) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{})
	for _, s := range []struct {
		surplusW float64
		silent   bool
		d        time.Duration
	}{{6000, false, 4 * time.Minute}, {-3000, false, 4 * time.Minute}, {6000, false, 4 * time.Minute}, {6000, true, 4 * time.Minute}} {
		r.SetSurplus(s.surplusW)
		r.SiteSilent(s.silent)
		r.Run(s.d)
	}
	return r
}

// sum adds a by-binding map.
func sum(m map[string]float64) float64 {
	t := 0.0
	for _, w := range m {
		t += w
	}
	return t
}

// nonzero is the bindings a by-binding map holds energy under.
func nonzero(m map[string]float64) []string {
	var out []string
	for b, w := range m {
		if w > 1e-9 {
			out = append(out, b)
		}
	}
	sort.Strings(out)
	return out
}

// REQ-LOSS-BY-CONSTRAINT-001.C1: every decision names one binding from the
// documented list, and the list the state documentation gives is the set the
// program reports, no more and no fewer; every binding a loss is filed under
// is on it.
func TestEveryDecisionNamesABindingFromTheDocumentedList(t *testing.T) {
	list := documented(t)
	t.Run("positive: a varied stretch of the day names only listed bindings", func(t *testing.T) {
		r := lossRun(t)
		seen := map[string]bool{}
		for _, d := range r.Decisions() {
			if !slices.Contains(list, d.Binding) {
				t.Fatalf("the decision at %v names %q, which the state documentation does not list", d.At.Sub(r.Epoch()), d.Binding)
			}
			seen[d.Binding] = true
		}
		if len(seen) < 4 {
			t.Errorf("the scenario's decisions named only %d bindings (%v); it should vary them", len(seen), seen)
		}
	})
	t.Run("near-miss: the documented list is the reported set, none more and none fewer", func(t *testing.T) {
		got := rs.ReportedBindings()
		a, b := slices.Clone(list), slices.Clone(got)
		sort.Strings(a)
		sort.Strings(b)
		if !slices.Equal(a, b) {
			t.Errorf("the state documentation lists %v, the program reports %v", a, b)
		}
	})
	t.Run("boundary: a loss is filed under a listed binding only, at every interval", func(t *testing.T) {
		r := lossRun(t)
		for _, s := range r.Snapshots() {
			for _, m := range []map[string]float64{s.Load.TotalUnintendedBy, s.Load.TotalMissedBy, s.Site.TotalUnintendedBy, s.Site.TotalMissedBy} {
				for b := range m {
					if !slices.Contains(list, b) {
						t.Fatalf("at %v a loss is filed under %q, which is not a listed binding", s.At.Sub(r.Epoch()), b)
					}
				}
			}
		}
	})
}

// REQ-LOSS-BY-CONSTRAINT-001.C2: per-binding unintended import and missed
// surplus add up to their class totals, for the load and the site, for today
// and in total, at every interval, in scenarios that vary the binding.
func TestPerBindingTotalsCloseOnTheClassTotals(t *testing.T) {
	closes := func(t *testing.T, r *rs.Rig) {
		t.Helper()
		for _, s := range r.Snapshots() {
			for _, c := range []struct {
				name                   string
				unintended, missed     float64
				unintendedBy, missedBy map[string]float64
			}{
				{"load today", s.Load.Today.UnintendedWh, s.Load.TodayMissedWh, s.Load.TodayUnintendedBy, s.Load.TodayMissedBy},
				{"load total", s.Load.Total.UnintendedWh, s.Load.TotalMissedWh, s.Load.TotalUnintendedBy, s.Load.TotalMissedBy},
				{"site today", s.Site.Today.UnintendedWh, s.Site.TodayMissedWh, s.Site.TodayUnintendedBy, s.Site.TodayMissedBy},
				{"site total", s.Site.Total.UnintendedWh, s.Site.TotalMissedWh, s.Site.TotalUnintendedBy, s.Site.TotalMissedBy},
			} {
				if !near(sum(c.unintendedBy), c.unintended, 1e-6) {
					t.Fatalf("at %v, %s: unintended import by binding adds to %v Wh, the class total is %v Wh", s.At.Sub(r.Epoch()), c.name, sum(c.unintendedBy), c.unintended)
				}
				if !near(sum(c.missedBy), c.missed, 1e-6) {
					t.Fatalf("at %v, %s: missed surplus by binding adds to %v Wh, the total is %v Wh", s.At.Sub(r.Epoch()), c.name, sum(c.missedBy), c.missed)
				}
			}
		}
	}
	t.Run("positive: losses under several bindings close on the totals", func(t *testing.T) {
		r := lossRun(t)
		closes(t, r)
		last := r.Accounts()
		if by := nonzero(last.Load.TotalUnintendedBy); len(by) < 3 {
			t.Errorf("unintended import was filed under %v; the scenario should vary the binding", by)
		}
		if last.Load.Total.UnintendedWh <= 0 || last.Load.TotalMissedWh <= 0 {
			t.Errorf("unintended %v Wh, missed %v Wh: the scenario should have both", last.Load.Total.UnintendedWh, last.Load.TotalMissedWh)
		}
	})
	t.Run("near-miss: a day with no losses closes on zero", func(t *testing.T) {
		r := rs.New(t, rs.Setup{ScheduledRuns: []rs.Window{forcedRunAllDay(runW)}})
		r.SetSurplus(runW)
		r.Run(5 * time.Minute)
		closes(t, r)
		last := r.Accounts()
		if last.Load.Total.UnintendedWh > 1e-6 || last.Load.TotalMissedWh > 1e-6 {
			t.Errorf("unintended %v Wh, missed %v Wh: a forced run on exactly its power has no losses", last.Load.Total.UnintendedWh, last.Load.TotalMissedWh)
		}
	})
	t.Run("boundary: all of a loss under one binding is the whole total", func(t *testing.T) {
		// A load running on surplus whose site meter then falls silent draws
		// on import whole: once the silence is in force, every watt-hour of
		// the growth is filed under stale data, and the totals close on it.
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(6000)
		r.Run(4 * time.Minute)
		r.SiteSilent(true)
		r.Run(time.Minute)
		from := r.Accounts()
		r.Run(2 * time.Minute)
		closes(t, r)
		last := r.Accounts()
		grew := last.Load.Total.UnintendedWh - from.Load.Total.UnintendedWh
		stale := last.Load.TotalUnintendedBy["stale-measurements"] - from.Load.TotalUnintendedBy["stale-measurements"]
		if grew <= 0 || !near(stale, grew, 1e-6) {
			t.Errorf("unintended import grew %v Wh over two minutes of silence, %v Wh of it under stale-measurements: want all of it", grew, stale)
		}
	})
}
