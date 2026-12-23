// Package plain writes quantities as a person reads them in the program's
// answers, alerts, plans and reasons: the same unit the card shows, and each
// number exact, so a person reads back the figure they asked for
// (OBL-USABILITY-001.C1, OBL-USABILITY-001.C2).
package plain

import (
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Power is a power in kW from 1000 W up and in watts below it, as the card
// shows power, each written exactly: 1399 W reads "1.399 kW", never "1.4 kW",
// so a refusal never reads the same figure on both sides of its comparison
// (REQ-HA-REQUEST-ANSWER-001.C1).
func Power(w float64) string {
	if math.Abs(w) >= 1000 {
		return strconv.FormatFloat(w/1000, 'f', -1, 64) + " kW"
	}
	return strconv.FormatFloat(w, 'f', -1, 64) + " W"
}

// Energy is an amount of energy in kWh, written exactly.
func Energy(wh float64) string { return strconv.FormatFloat(wh/1000, 'f', -1, 64) + " kWh" }

// Stop is s ended with a full stop where it has no closing mark. It never
// changes a letter, so a load's or a demand's name that opens it keeps the one
// spelling it has everywhere (OBL-USABILITY-001.C2).
func Stop(s string) string {
	s = strings.TrimSpace(s)
	if s != "" && !strings.HasSuffix(s, ".") && !strings.HasSuffix(s, "?") && !strings.HasSuffix(s, "!") {
		s += "."
	}
	return s
}

// Sentence is fixed text as a sentence on its own: its first letter
// capitalised and a full stop at its end (OBL-USABILITY-001.C1). A part
// that opens with a name is given to [Stop] instead.
func Sentence(s string) string {
	s = Stop(s)
	if s == "" {
		return ""
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// Sentences are the parts, each ended as a sentence by [Stop], joined by a
// space.
func Sentences(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = Stop(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

// In is t as it is said in zone, the site's local time: for words only, never
// a time that is judged or kept, since converting drops the monotonic reading.
// With no zone, t is said in its own.
func In(t time.Time, zone *time.Location) time.Time {
	if zone == nil {
		return t
	}
	return t.In(zone)
}

// Day is the day of t as a person says it beside a time, against now in
// now's zone: "today", "tomorrow", "yesterday" or "on Sun 20 Dec", never a
// year or an ISO date (OBL-USABILITY-001.C1).
func Day(t, now time.Time) string {
	t = t.In(now.Location())
	day := func(x time.Time) time.Time { y, m, d := x.Date(); return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	switch day(t).Sub(day(now)) / (24 * time.Hour) {
	case 0:
		return "today"
	case 1:
		return "tomorrow"
	case -1:
		return "yesterday"
	}
	return t.Format("on Mon 2 Jan")
}

// Duration is a length of time as a person says it: whole minutes as
// "5 minutes", otherwise seconds, never a Go duration like "5m0s"
// (OBL-USABILITY-001.C1).
func Duration(d time.Duration) string {
	unit := func(n float64, one string) string {
		s := strconv.FormatFloat(n, 'f', -1, 64) + " " + one
		if n != 1 {
			s += "s"
		}
		return s
	}
	if d > 0 && d%time.Minute == 0 {
		return unit(float64(d/time.Minute), "minute")
	}
	return unit(d.Seconds(), "second")
}
