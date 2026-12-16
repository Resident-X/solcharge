package calendar_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/calendar"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// The changes in each direction: clocks go forward at 01:00 on 29 March 2026
// and back at 02:00 on 25 October 2026 in London, and back at 03:00 on 5
// April 2026 and forward at 02:00 on 4 October 2026 in Sydney.
var changes = []struct {
	zone      string
	day       time.Time // a local noon on the change day
	hours     float64   // the change day's length
	direction string
}{
	{"Europe/London", time.Date(2026, 3, 29, 12, 0, 0, 0, time.UTC), 23, "forward"},
	{"Europe/London", time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC), 25, "back"},
	{"Australia/Sydney", time.Date(2026, 4, 5, 2, 0, 0, 0, time.UTC), 25, "back"},
	{"Australia/Sydney", time.Date(2026, 10, 4, 2, 0, 0, 0, time.UTC), 23, "forward"},
}

// REQ-LOCAL-TIME-001.C2: a local day on a change day runs from local
// midnight to local midnight, 23 or 25 hours, and the days either side are 24.
func TestLocalDayAcrossClockChange(t *testing.T) {
	for _, c := range changes {
		loc := zone(t, c.zone)
		for _, d := range []struct {
			offset int
			hours  float64
		}{{-1, 24}, {0, c.hours}, {1, 24}} {
			at := c.day.AddDate(0, 0, d.offset)
			start, end := calendar.Day(loc, at)
			if got := end.Sub(start).Hours(); got != d.hours {
				t.Errorf("%s, clocks %s, day %+d: %v hours, want %v", c.zone, c.direction, d.offset, got, d.hours)
			}
			for _, b := range []time.Time{start, end} {
				if l := b.In(loc); l.Hour() != 0 || l.Minute() != 0 {
					t.Errorf("%s, clocks %s, day %+d: a bound at %s, not local midnight", c.zone, c.direction, d.offset, l)
				}
			}
			if at.Before(start) || !at.Before(end) {
				t.Errorf("%s day %+d [%s, %s) does not hold %s", c.zone, d.offset, start, end, at)
			}
		}
	}
}

// REQ-LOCAL-TIME-001.C1: a window stated in local times starts and ends at
// those local times on the days either side of a change and on the change
// day itself, in both directions; one spanning the change is an hour shorter
// or longer, and one running past midnight ends on the next local day.
func TestWindowKeepsWallClockAcrossClockChange(t *testing.T) {
	morning := calendar.Window{Start: calendar.Clock{Hour: 6}, End: calendar.Clock{Hour: 9, Minute: 30}}
	night := calendar.Window{Start: calendar.Clock{Hour: 22}, End: calendar.Clock{Hour: 7}}
	for _, c := range changes {
		loc := zone(t, c.zone)
		for _, offset := range []int{-1, 0, 1} {
			at := c.day.AddDate(0, 0, offset)
			for _, w := range []calendar.Window{morning, night} {
				start, end := w.On(loc, at)
				if s := start.In(loc); s.Hour() != w.Start.Hour || s.Minute() != w.Start.Minute {
					t.Errorf("%s day %+d: window %s-%s starts at %s", c.zone, offset, w.Start, w.End, s.Format("15:04"))
				}
				if e := end.In(loc); e.Hour() != w.End.Hour || e.Minute() != w.End.Minute {
					t.Errorf("%s day %+d: window %s-%s ends at %s", c.zone, offset, w.Start, w.End, e.Format("15:04"))
				}
				if !w.Contains(loc, start) || w.Contains(loc, end) || !w.Contains(loc, end.Add(-time.Minute)) ||
					w.Contains(loc, start.Add(-time.Minute)) {
					t.Errorf("%s day %+d: window %s-%s does not hold exactly [start, end)", c.zone, offset, w.Start, w.End)
				}
			}
		}
	}
	// Spanning the change itself: 00:30 to 04:00 local.
	span := calendar.Window{Start: calendar.Clock{Minute: 30}, End: calendar.Clock{Hour: 4}}
	for _, c := range changes[:2] {
		loc := zone(t, c.zone)
		start, end := span.On(loc, c.day)
		if got, want := end.Sub(start).Hours(), c.hours-24+3.5; got != want {
			t.Errorf("%s, clocks %s: 00:30-04:00 lasts %v hours, want %v", c.zone, c.direction, got, want)
		}
	}
}

// REQ-DEMAND-WINDOWS-001.C1: a weekly window holds an instant on a listed day,
// its start included and its end not, a span past midnight belonging to the day
// it starts on, and a whole-day span running to the same time the next day.
func TestWeeklyWindowBelongsToTheDayItStartsOn(t *testing.T) {
	loc := zone(t, "Europe/London")
	night := calendar.Weekly{Days: []time.Weekday{time.Friday},
		Window: calendar.Window{Start: calendar.Clock{Hour: 22}, End: calendar.Clock{Hour: 6}}}
	at := func(d, h, m, s int) time.Time { return time.Date(2026, 12, d, h, m, s, 0, loc) } // 4 Dec 2026 is a Friday
	for _, c := range []struct {
		name string
		t    time.Time
		want bool
	}{
		{"one second before the start", at(4, 21, 59, 59), false},
		{"the start", at(4, 22, 0, 0), true},
		{"after midnight, on the day after", at(5, 0, 0, 0), true},
		{"one second before the end", at(5, 5, 59, 59), true},
		{"the end", at(5, 6, 0, 0), false},
		{"the morning of the listed day, which began on the day before", at(4, 2, 0, 0), false},
		{"the next evening, which is not listed", at(5, 23, 0, 0), false},
	} {
		if _, _, got := night.Active(loc, c.t); got != c.want {
			t.Errorf("%s: active %v, want %v", c.name, got, c.want)
		}
	}
	whole := calendar.Weekly{Days: []time.Weekday{time.Wednesday}, Window: calendar.Window{Start: calendar.Clock{Hour: 7}, End: calendar.Clock{Hour: 7}}}
	if s, e, ok := whole.Active(loc, time.Date(2026, 12, 10, 6, 59, 59, 0, loc)); !ok || e.Sub(s) != 24*time.Hour {
		t.Errorf("a whole-day window on the day after its start: %v %v %v", s, e, ok)
	}
	if _, _, ok := whole.Active(loc, time.Date(2026, 12, 10, 7, 0, 0, 0, loc)); ok {
		t.Error("a whole-day window is over at the same time the next day")
	}
}

// REQ-LOCAL-TIME-001.C1 (DEC-WINDOW-EDGE-IN-CHANGED-HOUR): the resolver gives a
// repeated time its first occurrence for a start and its last for an end, and a
// skipped time the first instant after the gap, in both directions, for hour and
// half-hour changes, a change at midnight and a zone with no change.
func TestAtResolvesChangedHourTimes(t *testing.T) {
	utc := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, time.UTC) }
	cases := []struct {
		name       string
		zone       string
		y, d       int
		m          time.Month
		c          calendar.Clock
		start, end time.Time
	}{
		{"London skipped", "Europe/London", 2027, 28, 3, calendar.Clock{Hour: 1, Minute: 30}, utc(2027, 3, 28, 1, 0), utc(2027, 3, 28, 1, 0)},
		{"London repeated", "Europe/London", 2027, 31, 10, calendar.Clock{Hour: 1, Minute: 30}, utc(2027, 10, 31, 0, 30), utc(2027, 10, 31, 1, 30)},
		{"London plain", "Europe/London", 2027, 31, 10, calendar.Clock{Hour: 3, Minute: 0}, utc(2027, 10, 31, 3, 0), utc(2027, 10, 31, 3, 0)},
		{"Sydney repeated", "Australia/Sydney", 2027, 4, 4, calendar.Clock{Hour: 2, Minute: 30}, utc(2027, 4, 3, 15, 30), utc(2027, 4, 3, 16, 30)},
		{"Sydney skipped", "Australia/Sydney", 2027, 3, 10, calendar.Clock{Hour: 2, Minute: 30}, utc(2027, 10, 2, 16, 0), utc(2027, 10, 2, 16, 0)},
		// A 30-minute change: Lord Howe goes 02:00 -> 02:30 (+10:30 to +11) on 2027-10-03
		// and 02:00 +11 -> 01:30 +10:30 on 2027-04-04.
		{"Lord Howe skipped", "Australia/Lord_Howe", 2027, 3, 10, calendar.Clock{Hour: 2, Minute: 15}, utc(2027, 10, 2, 15, 30), utc(2027, 10, 2, 15, 30)},
		{"Lord Howe repeated", "Australia/Lord_Howe", 2027, 4, 4, calendar.Clock{Hour: 1, Minute: 45}, utc(2027, 4, 3, 14, 45), utc(2027, 4, 3, 15, 15)},
		// A change at midnight: Havana repeats 00:00-01:00 on 2027-11-07 and skips it on 2028-03-12.
		{"Havana midnight repeated", "America/Havana", 2027, 7, 11, calendar.Clock{Hour: 0, Minute: 30}, utc(2027, 11, 7, 4, 30), utc(2027, 11, 7, 5, 30)},
		{"Havana midnight skipped", "America/Havana", 2028, 12, 3, calendar.Clock{Hour: 0, Minute: 30}, utc(2028, 3, 12, 5, 0), utc(2028, 3, 12, 5, 0)},
		// No change: one instant for both edges.
		{"Kolkata no change", "Asia/Kolkata", 2027, 31, 10, calendar.Clock{Hour: 1, Minute: 30}, utc(2027, 10, 30, 20, 0), utc(2027, 10, 30, 20, 0)},
	}
	for _, c := range cases {
		loc := zone(t, c.zone)
		if got := c.c.At(loc, c.y, c.m, c.d, calendar.StartEdge); !got.Equal(c.start) {
			t.Errorf("%s: start = %s, want %s", c.name, got.UTC(), c.start)
		}
		if got := c.c.At(loc, c.y, c.m, c.d, calendar.EndEdge); !got.Equal(c.end) {
			t.Errorf("%s: end = %s, want %s", c.name, got.UTC(), c.end)
		}
	}
}
