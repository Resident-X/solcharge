package demand_test

import (
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/request"
)

// OBL-USABILITY-001.C1, REQ-LATE-DEADLINE-001.C1, REQ-LATE-DEADLINE-001.C2: the
// reason of a one-off target that is urgent or past its deadline says it holds
// until the target is reached once, and names the session's end where there is
// a session, over a standing demand and alone. The ending words are those a real
// request gives.
func TestAOneOffTargetsDeadlineReasonSaysItsEndingOnce(t *testing.T) {
	now := at(2026, 12, 4, 10, 0, 0)
	by := at(2026, 12, 4, 16, 0, 0)
	standing := allDayFri("day", 1)
	standing.TargetWh = 4000
	sessions := []struct {
		name        string
		s           request.Session
		hasSessions bool
		ends        string
	}{
		{"with a session", request.Session{Start: now}, true, "the target is reached or the session ends"},
		{"with no session", request.Session{}, false, "the target is reached"},
	}
	for _, sc := range sessions {
		book, err := (request.Book{}).Set(request.Request{Kind: request.Goal, WantWh: 5000, By: by}, now, sc.s, sc.hasSessions, request.Conversion{})
		if err != nil {
			t.Fatalf("%s: %v", sc.name, err)
		}
		_, v := book.At(now, sydney, sc.s, false, request.Conversion{})
		ov := demand.Override{TargetWh: v.Target.Wh, Text: v.Target.Text, Ends: v.TargetEnds, By: v.Target.By, Since: v.Target.Since}
		for _, over := range []struct {
			name, key string
			entries   []demand.Entry
		}{
			{"over a standing demand", "day", []demand.Entry{standing}},
			{"alone", demand.OwnEntry, nil},
		} {
			const draws = " The load draws as much as it may, surplus first, then the grid. This holds until "
			for _, state := range []struct {
				name string
				plan deadline.Plan
				want string
			}{
				{"urgent", deadline.Plan{Urgent: true, Deadline: by}, over.key + ": urgent, or it would miss its 16:00 on 4 Dec deadline." + draws + sc.ends + "."},
				{"passed", deadline.Plan{Urgent: true, Passed: true, Deadline: by}, over.key + ": its 16:00 on 4 Dec deadline has passed with its 5 kWh target not reached. It stays urgent." + draws + sc.ends + "."},
			} {
				got := demand.ResolveWithPlans(sydney, over.entries, nil, now, ov, map[string]deadline.Plan{over.key: state.plan}).Reason
				name := state.name + ", " + sc.name + ", " + over.name
				if got != state.want {
					t.Errorf("%s: reason\n %q, want\n %q", name, got, state.want)
				}
				if n := strings.Count(got, "is reached"); n != 1 {
					t.Errorf("%s: %q says \"is reached\" %d times, want once", name, got, n)
				}
			}
		}
	}
}

// OBL-USABILITY-001.C1, REQ-LATE-DEADLINE-001.C1, REQ-LATE-DEADLINE-001.C2: a
// standing demand's urgent reason names its target's amount and the window end,
// and once its deadline has passed it says the amount first, then the target
// and the window as what ends it.
func TestAStandingDemandsDeadlineReasonNamesItsTargetAndWindowEnd(t *testing.T) {
	now := at(2026, 12, 4, 10, 0, 0)
	by := at(2026, 12, 4, 16, 0, 0)
	e := solar("day", 1, sched("09:00", "18:00", now.Weekday()))
	e.TargetWh = 4000
	const draws = " The load draws as much as it may, surplus first, then the grid. This holds until "
	for _, c := range []struct {
		plan deadline.Plan
		want string
	}{
		{deadline.Plan{Urgent: true, Deadline: by}, "day: urgent, or it would miss its 16:00 on 4 Dec deadline." + draws + "its 4 kWh target is reached or the window ends at 18:00."},
		{deadline.Plan{Urgent: true, Passed: true, Deadline: by}, "day: its 16:00 on 4 Dec deadline has passed with its 4 kWh target not reached. It stays urgent." + draws + "the target is reached or the window ends at 18:00."},
	} {
		got := demand.ResolveWithPlans(sydney, []demand.Entry{e}, nil, now, demand.Override{}, map[string]deadline.Plan{"day": c.plan}).Reason
		if got != c.want {
			t.Errorf("reason\n %q, want\n %q", got, c.want)
		}
	}
}
