package demand_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
)

func withDeadline(e demand.Entry, by string, target float64) demand.Entry {
	c, err := demand.ParseClock(by)
	if err != nil {
		panic(err)
	}
	e.HasDeadline, e.Deadline, e.TargetWh = true, c, target
	return e
}

// DEF-DEMAND, DEF-LATEST-START: a standing deadline with no target, or one
// outside its window, is refused: a deadline after the window's start and no
// later than its end is accepted (boundary both sides), in a window past
// midnight too.
func TestAStandingDeadlineNeedsATargetAndFallsInsideItsWindow(t *testing.T) {
	lim := demand.Limits{FloorW: 1000, MaxW: 5000}
	day := sched("09:00", "18:00", time.Monday)
	night := sched("22:00", "06:00", time.Monday)
	cases := []struct {
		name   string
		e      demand.Entry
		refuse string // text the refusal holds, empty to accept
	}{
		{"inside", withDeadline(solar("a", 1, day), "15:00", 1000), ""},
		{"at the end", withDeadline(solar("a", 1, day), "18:00", 1000), ""},
		{"a minute past the end", withDeadline(solar("a", 1, day), "18:01", 1000), "outside the window"},
		{"at the start", withDeadline(solar("a", 1, day), "09:00", 1000), "outside the window"},
		{"a minute after the start", withDeadline(solar("a", 1, day), "09:01", 1000), ""},
		{"before the start", withDeadline(solar("a", 1, day), "08:00", 1000), "outside the window"},
		{"night, before midnight", withDeadline(solar("a", 1, night), "23:30", 1000), ""},
		{"night, after midnight", withDeadline(solar("a", 1, night), "06:00", 1000), ""},
		{"night, past its end", withDeadline(solar("a", 1, night), "06:01", 1000), "outside the window"},
		{"night, at its start", withDeadline(solar("a", 1, night), "22:00", 1000), "outside the window"},
		{"no target", withDeadline(solar("a", 1, day), "15:00", 0), "needs a target"},
		{"a forced run", func() demand.Entry {
			e := withDeadline(run("a", 1, day, 2000), "15:00", 0)
			return e
		}(), "for a demand"},
	}
	for _, c := range cases {
		err := c.e.Check(lim)
		switch {
		case c.refuse == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.refuse != "" && (err == nil || !strings.Contains(err.Error(), c.refuse)):
			t.Errorf("%s: %v, want a refusal saying %q", c.name, err, c.refuse)
		}
	}
}

func allDayFri(name string, rank int) demand.Entry {
	return solar(name, rank, sched("00:00", "00:00", time.Friday))
}

func oneOffBy(by time.Time) demand.Override {
	return demand.Override{TargetWh: 5000, Text: "a one-off target of 5.00 kWh", Ends: "until the session ends", By: by,
		Since: at(2026, 12, 4, 9, 0, 0)}
}

// REQ-ONE-OFF-LIFETIME-001.C4, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a one-off deadline
// makes the highest-priority active demand a deadline demand (positive: with
// two active the higher carries it; near-miss: the lower does not; boundary: a
// single active demand carries it); with none given the demand keeps the
// deadline it had; a one-off target with no standing demand active is served
// by its deadline if one was given.
func TestAOneOffDeadlineIsCarriedByTheHighestPriorityActiveDemand(t *testing.T) {
	now := at(2026, 12, 4, 10, 0, 0)
	by := at(2026, 12, 4, 16, 0, 0)
	keys := func(ds []deadline.Demand) []string {
		var out []string
		for _, d := range ds {
			out = append(out, d.Key)
		}
		return out
	}
	hi, lo := allDayFri("high", 1), allDayFri("low", 2)
	// Listed in the other order: it is the rank that decides.
	ds := demand.Deadlines(sydney, []demand.Entry{lo, hi}, nil, now, oneOffBy(by))
	if got := keys(ds); len(got) != 1 || got[0] != "high" || !ds[0].Deadline.Equal(by) || ds[0].TargetWh != 5000 {
		t.Errorf("a one-off deadline with two demands active: %+v, want only the higher-priority carrying it", ds)
	}
	// A demand not active does not take it: the highest-priority active one does.
	other := solar("other", 1, sched("00:00", "00:00", time.Monday))
	ds = demand.Deadlines(sydney, []demand.Entry{other, lo, hi}, nil, now, oneOffBy(by))
	if got := keys(ds); len(got) != 1 || got[0] != "high" {
		t.Errorf("with the top-ranked demand not active: %v, want the highest-priority active one", got)
	}
	if ds := demand.Deadlines(sydney, []demand.Entry{lo}, nil, now, oneOffBy(by)); len(ds) != 1 || ds[0].Key != "low" {
		t.Errorf("a single active demand: %+v, want it carrying the deadline", ds)
	}
	// With no deadline given the demand keeps its own, and the other keeps its.
	own := withDeadline(allDayFri("own", 1), "14:00", 3000)
	ds = demand.Deadlines(sydney, []demand.Entry{own, lo}, nil, now, oneOffBy(time.Time{}))
	if len(ds) != 1 || ds[0].Key != "own" || !ds[0].Deadline.Equal(at(2026, 12, 4, 14, 0, 0)) || ds[0].TargetWh != 5000 {
		t.Errorf("no one-off deadline: %+v, want the demand's own deadline, with the one-off target", ds)
	}
	// A one-off deadline replaces the deadline the demand had.
	ds = demand.Deadlines(sydney, []demand.Entry{own, lo}, nil, now, oneOffBy(by))
	if len(ds) != 1 || !ds[0].Deadline.Equal(by) {
		t.Errorf("a one-off deadline over a standing one: %+v, want %v", ds, by)
	}
	// With no standing demand active the target is a demand of its own, served
	// by its deadline if one was given and not otherwise.
	away := solar("away", 1, sched("00:00", "00:00", time.Monday))
	ds = demand.Deadlines(sydney, []demand.Entry{away}, nil, now, oneOffBy(by))
	if len(ds) != 1 || ds[0].Key != demand.OwnEntry || !ds[0].Deadline.Equal(by) {
		t.Errorf("a one-off target with no standing demand active: %+v, want its own demand by its deadline", ds)
	}
	if ds := demand.Deadlines(sydney, []demand.Entry{away}, nil, now, oneOffBy(time.Time{})); len(ds) != 0 {
		t.Errorf("with no deadline given the one-off target has none: %+v", ds)
	}
}

// DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST: an urgent demand governs ahead of a
// higher-ranked one that is not, and says in plain words that it is urgent and
// what ends it; once its deadline has passed it says that too.
func TestAnUrgentDemandGovernsAheadOfAHigherRankedOne(t *testing.T) {
	now := at(2026, 12, 4, 17, 0, 0)

	high := allDayFri("high", 1)
	dl := withDeadline(allDayFri("by evening", 2), "18:00", 4000)
	by := at(2026, 12, 4, 18, 0, 0)
	entries := []demand.Entry{high, dl}
	if o := demand.Resolve(sydney, entries, nil, now); o.Entry != "high" {
		t.Fatalf("setup: with no plan the higher rank governs: %+v", o)
	}
	notYet := map[string]deadline.Plan{"by evening": {LatestStart: at(2026, 12, 4, 17, 30, 0), Deadline: by}}
	if o := demand.ResolveWithPlans(sydney, entries, nil, now, demand.Override{}, notYet); o.Entry != "high" || o.Urgent {
		t.Errorf("a deadline demand before its latest start: %+v, want the higher rank to govern", o)
	}
	urgent := map[string]deadline.Plan{"by evening": {Urgent: true, LatestStart: at(2026, 12, 4, 16, 30, 0), Deadline: by}}
	o := demand.ResolveWithPlans(sydney, entries, nil, now, demand.Override{}, urgent)
	if o.Entry != "by evening" || !o.Urgent || !o.Deadline.Equal(by) {
		t.Fatalf("an urgent demand: %+v, want it to govern ahead of the higher rank", o)
	}
	for _, want := range []string{"urgent", "18:00", "4.00 kWh", "the window ends at 00:00"} {
		if !strings.Contains(o.Reason, want) {
			t.Errorf("the reason %q does not say %q", o.Reason, want)
		}
	}
	passed := map[string]deadline.Plan{"by evening": {Urgent: true, Passed: true, Deadline: by}}
	o = demand.ResolveWithPlans(sydney, entries, nil, at(2026, 12, 4, 18, 30, 0), demand.Override{}, passed)
	if !strings.Contains(o.Reason, "has passed") || !strings.Contains(o.Reason, "stays urgent") {
		t.Errorf("a missed deadline: %q, want it to say it passed and stays urgent", o.Reason)
	}
	// Plain words: no identifier of the code or the graph.
	for _, w := range []string{o.Reason} {
		if strings.Contains(w, "DEC-") || strings.Contains(w, "REQ-") || strings.Contains(w, "-first") {
			t.Errorf("the reason %q holds an internal identifier", w)
		}
	}
}
