// Package calendar reckons local days and local windows in the site's
// configured time zone, so each keeps its wall-clock bounds across a
// daylight-saving change (REQ-LOCAL-TIME-001). It is the one calendar every
// component that reckons local time reads; energy accounting reuses it rather
// than building its own.
//
// It is pure: the zone and the time are passed in. It reads no clock and no
// zone database; the zone is resolved where the installation configuration
// is read.
package calendar

import (
	"fmt"
	"time"
)

// Day is the local day in loc that holds t: from local midnight to the next
// local midnight, so a day with a daylight-saving change lasts 23 or 25 hours
// (REQ-LOCAL-TIME-001.C2).
func Day(loc *time.Location, t time.Time) (start, end time.Time) {
	l := t.In(loc)
	y, m, d := l.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc), time.Date(y, m, d+1, 0, 0, 0, 0, loc)
}

// Clock is a wall-clock time of day.
type Clock struct {
	Hour, Minute int
}

// String is the time of day as hh:mm.
func (c Clock) String() string { return fmt.Sprintf("%02d:%02d", c.Hour, c.Minute) }

// Edge is which end of a span a stated wall-clock time is.
type Edge int

const (
	// StartEdge is a window's start: at a repeated time it is the first
	// occurrence.
	StartEdge Edge = iota
	// EndEdge is a window's end or a deadline: at a repeated time it is the
	// last occurrence.
	EndEdge
)

// At is the instant the wall clock in loc shows c on the local day that
// starts with the given year, month and day, so a window is never shortened by
// a clock change (REQ-LOCAL-TIME-001.C1, DEC-WINDOW-EDGE-IN-CHANGED-HOUR): a
// time the clock repeats is its first occurrence for a start and its last for
// an end, and a time it skips is the first instant after the gap. It is
// reckoned from loc alone.
func (c Clock) At(loc *time.Location, y int, m time.Month, d int, edge Edge) time.Time {
	wall := time.Date(y, m, d, c.Hour, c.Minute, 0, 0, time.UTC)
	offset := func(t time.Time) int { _, o := t.In(loc).Zone(); return o }
	before, after := offset(wall.Add(-24*time.Hour)), offset(wall.Add(24*time.Hour))
	var found []time.Time
	for _, o := range []int{before, after} {
		t := wall.Add(-time.Duration(o) * time.Second)
		if offset(t) != o {
			continue
		}
		if len(found) == 0 || !found[0].Equal(t) {
			found = append(found, t)
		}
	}
	switch {
	case len(found) == 2 && edge == StartEdge:
		return minTime(found[0], found[1])
	case len(found) == 2:
		return maxTime(found[0], found[1])
	case len(found) == 1:
		return found[0]
	}
	// The clock skips this time: the instant it would be reached under the
	// offset after the gap lies before the change, and that zone period ends
	// at the change.
	_, end := wall.Add(-time.Duration(after) * time.Second).In(loc).ZoneBounds()
	return end
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// Window is a span of each local day between two wall-clock times. An end at
// or before the start ends on the next local day.
type Window struct {
	Start, End Clock
}

// On is the window's span that starts on the local day in loc holding t: from
// its start time to its end time by the local wall clock, so it keeps those
// times across a daylight-saving change (REQ-LOCAL-TIME-001.C1).
func (w Window) On(loc *time.Location, t time.Time) (start, end time.Time) {
	y, m, d := t.In(loc).Date()
	start = w.Start.At(loc, y, m, d, StartEdge)
	ed := d
	if w.End.Hour*60+w.End.Minute <= w.Start.Hour*60+w.Start.Minute {
		ed++
	}
	return start, w.End.At(loc, y, m, ed, EndEdge)
}

// Contains reports whether t falls in the window, its start included and its
// end not: in the span that starts on t's local day, or in one that started
// on the day before and runs past midnight.
func (w Window) Contains(loc *time.Location, t time.Time) bool {
	for _, day := range []time.Time{t, t.In(loc).AddDate(0, 0, -1)} {
		s, e := w.On(loc, day)
		if !t.Before(s) && t.Before(e) {
			return true
		}
	}
	return false
}

// Weekly is a [Window] that applies only on the listed days, each reckoned as
// the local day the span starts on, so a span past midnight belongs to the
// day it began (REQ-DEMAND-WINDOWS-001.C1).
type Weekly struct {
	Days []time.Weekday
	Window
}

func (w Weekly) listed(d time.Weekday) bool {
	for _, x := range w.Days {
		if x == d {
			return true
		}
	}
	return false
}

// Active is the span that holds t, if any: its start included and its end
// not. It is the span that starts on t's local day or on the day before, on a
// listed day, by the local wall clock.
func (w Weekly) Active(loc *time.Location, t time.Time) (start, end time.Time, ok bool) {
	l := t.In(loc)
	for _, day := range []time.Time{l, l.AddDate(0, 0, -1)} {
		if !w.listed(day.Weekday()) {
			continue
		}
		s, e := w.On(loc, day)
		if !t.Before(s) && t.Before(e) {
			return s, e, true
		}
	}
	return time.Time{}, time.Time{}, false
}
