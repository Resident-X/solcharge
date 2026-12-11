package oracle

import (
	"fmt"
	"math"
	"time"
)

// MaxRules bounds the schedule size.
const MaxRules = 50

var dayIndex = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// parseHHMM returns minutes after midnight for "HH:MM" (00:00..23:59).
func parseHHMM(s string) (int, error) {
	bad := fmt.Errorf("time %q: want HH:MM between 00:00 and 23:59", s)
	if len(s) != 5 || s[2] != ':' {
		return 0, bad
	}
	for _, i := range []int{0, 1, 3, 4} {
		if s[i] < '0' || s[i] > '9' {
			return 0, bad
		}
	}
	h := int(s[0]-'0')*10 + int(s[1]-'0')
	m := int(s[3]-'0')*10 + int(s[4]-'0')
	if h > 23 || m > 59 {
		return 0, bad
	}
	return h*60 + m, nil
}

// ValidateRules checks a full schedule. hardMax bounds rule max_current.
// Missing ids are assigned ("r1", "r2", ...) on the returned copy.
func ValidateRules(rules []Rule, hardMax float64) ([]Rule, error) {
	if len(rules) > MaxRules {
		return nil, fmt.Errorf("schedule: %d rules, at most %d allowed", len(rules), MaxRules)
	}
	out := make([]Rule, len(rules))
	seen := map[string]bool{}
	for i, r := range rules {
		n := i + 1
		if r.ID == "" {
			r.ID = fmt.Sprintf("r%d", n)
			for seen[r.ID] {
				r.ID += "x"
			}
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("rule %d: duplicate id %q", n, r.ID)
		}
		seen[r.ID] = true
		if len(r.Name) > 64 {
			return nil, fmt.Errorf("rule %d: name longer than 64 characters", n)
		}
		if len(r.Days) == 0 {
			return nil, fmt.Errorf("rule %d: no days", n)
		}
		days := map[string]bool{}
		for _, d := range r.Days {
			if _, ok := dayIndex[d]; !ok {
				return nil, fmt.Errorf("rule %d: day %q, want mon..sun", n, d)
			}
			if days[d] {
				return nil, fmt.Errorf("rule %d: day %q repeated", n, d)
			}
			days[d] = true
		}
		if _, err := parseHHMM(r.Start); err != nil {
			return nil, fmt.Errorf("rule %d: start: %w", n, err)
		}
		if _, err := parseHHMM(r.End); err != nil {
			return nil, fmt.Errorf("rule %d: end: %w", n, err)
		}
		if !r.Mode.Valid() {
			return nil, fmt.Errorf("rule %d: mode %q, want off|solar|min_solar|fast", n, r.Mode)
		}
		if r.MaxCurrent != nil {
			v := *r.MaxCurrent
			if math.IsNaN(v) || v < MinSafeCurrent || v > hardMax {
				return nil, fmt.Errorf("rule %d: max_current %v outside %v..%v", n, v, MinSafeCurrent, hardMax)
			}
		}
		if r.GridBudgetW != nil {
			v := *r.GridBudgetW
			if math.IsNaN(v) || v < 0 || v > MaxGridBudgetW {
				return nil, fmt.Errorf("rule %d: grid_budget_w %v outside 0..%v", n, v, MaxGridBudgetW)
			}
		}
		if r.TargetKWh != nil {
			v := *r.TargetKWh
			if math.IsNaN(v) || v <= 0 || v > MaxSessionTargetKWh {
				return nil, fmt.Errorf("rule %d: target_kwh %v outside 0..%v", n, v, MaxSessionTargetKWh)
			}
		}
		r.Days = append([]string(nil), r.Days...)
		out[i] = r
	}
	return out, nil
}

// ActiveRule returns the first enabled rule matching now in loc, or nil.
// Matching uses local wall-clock time, so DST shifts move rules with the
// clock; a wrapped rule's days refer to the day it starts.
func ActiveRule(rules []Rule, now time.Time, loc *time.Location) *Rule {
	r, _ := ActiveWindow(rules, now, loc)
	return r
}

// ActiveWindow is ActiveRule plus the start of the matching window (local
// start day at the rule's start time), which identifies the window: a rule
// that runs every day gets a new window each day.
func ActiveWindow(rules []Rule, now time.Time, loc *time.Location) (*Rule, time.Time) {
	if loc == nil {
		loc = time.UTC
	}
	t := now.In(loc)
	mod := t.Hour()*60 + t.Minute()
	today := t.Weekday()
	yesterday := (today + 6) % 7
	at := func(dayOffset, minutes int) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day()+dayOffset, minutes/60, minutes%60, 0, 0, loc)
	}
	for i := range rules {
		r := &rules[i]
		if !r.Enabled {
			continue
		}
		start, err1 := parseHHMM(r.Start)
		end, err2 := parseHHMM(r.End)
		if err1 != nil || err2 != nil {
			continue // invalid rules never match
		}
		if end > start {
			if hasDay(r.Days, today) && mod >= start && mod < end {
				return r, at(0, start)
			}
			continue
		}
		// Wraps past midnight (end == start: a full 24 h from start).
		if hasDay(r.Days, today) && mod >= start {
			return r, at(0, start)
		}
		if hasDay(r.Days, yesterday) && mod < end {
			return r, at(-1, start)
		}
	}
	return nil, time.Time{}
}

func hasDay(days []string, d time.Weekday) bool {
	for _, s := range days {
		if w, ok := dayIndex[s]; ok && w == d {
			return true
		}
	}
	return false
}
