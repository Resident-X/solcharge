package oracle

import "time"

// record logs one contactor opening at now.
func (l RelayLog) record(now time.Time, loc *time.Location) RelayLog {
	l.Pauses = append(append([]time.Time(nil), l.Pauses...), now)
	l.Total++
	return l.prune(now, loc)
}

// prune drops entries outside both the rolling hour and the local day.
func (l RelayLog) prune(now time.Time, loc *time.Location) RelayLog {
	cutoff := startOfDay(now, loc)
	if h := now.Add(-time.Hour); h.Before(cutoff) {
		cutoff = h
	}
	i := 0
	for i < len(l.Pauses) && l.Pauses[i].Before(cutoff) {
		i++
	}
	l.Pauses = l.Pauses[i:]
	return l
}

// counts returns openings in the last hour and since local midnight.
func (l RelayLog) counts(now time.Time, loc *time.Location) (hour, day int) {
	h, d := now.Add(-time.Hour), startOfDay(now, loc)
	for _, t := range l.Pauses {
		if t.After(h) {
			hour++
		}
		if !t.Before(d) {
			day++
		}
	}
	return hour, day
}

func startOfDay(now time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	t := now.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}
