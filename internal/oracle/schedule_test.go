package oracle

import (
	"strings"
	"testing"
	"time"
)

func at(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, sydney)
}

func TestActiveRule(t *testing.T) {
	night := Rule{ID: "night", Enabled: true, Days: []string{"fri"}, Start: "22:00", End: "06:00", Mode: ModeFast}
	day := Rule{ID: "day", Enabled: true, Days: []string{"mon", "tue"}, Start: "10:00", End: "15:00", Mode: ModeSolar}
	full := Rule{ID: "full", Enabled: true, Days: []string{"wed"}, Start: "07:00", End: "07:00", Mode: ModeMinSolar}
	off := Rule{ID: "disabled", Enabled: false, Days: []string{"mon"}, Start: "00:00", End: "23:59", Mode: ModeOff}
	rules := []Rule{off, night, day, full}
	// 2026-12-04 is a Friday, 12-07 a Monday, 12-09 a Wednesday.
	cases := []struct {
		name string
		now  time.Time
		want string
	}{
		{"fri before start", at(2026, 12, 4, 21, 59), ""},
		{"fri at start", at(2026, 12, 4, 22, 0), "night"},
		{"fri late", at(2026, 12, 4, 23, 30), "night"},
		{"sat after midnight (wrap, start day fri)", at(2026, 12, 5, 0, 0), "night"},
		{"sat 05:59", at(2026, 12, 5, 5, 59), "night"},
		{"sat end is exclusive", at(2026, 12, 5, 6, 0), ""},
		{"sat 23:00 not a start day", at(2026, 12, 5, 23, 0), ""},
		{"fri 02:00 needs thu start", at(2026, 12, 4, 2, 0), ""},
		{"mon in window", at(2026, 12, 7, 10, 0), "day"},
		{"mon end exclusive", at(2026, 12, 7, 15, 0), ""},
		{"wed day at 07:00 (24h rule)", at(2026, 12, 9, 7, 0), "full"},
		{"thu 06:59 still wed's 24h", at(2026, 12, 10, 6, 59), "full"},
		{"thu 07:00 over", at(2026, 12, 10, 7, 0), ""},
		{"wed 06:59 before start", at(2026, 12, 9, 6, 59), ""},
		{"UTC instant converted to Sydney", time.Date(2026, 12, 4, 11, 30, 0, 0, time.UTC), "night"}, // 22:30 AEDT
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parityActiveRule(t, rules, c.now, sydney)
			id := ""
			if got != nil {
				id = got.ID
			}
			if id != c.want {
				t.Fatalf("got %q want %q", id, c.want)
			}
		})
	}
}

func TestActiveRuleFirstMatchWins(t *testing.T) {
	a := Rule{ID: "a", Enabled: true, Days: []string{"mon"}, Start: "00:00", End: "00:00", Mode: ModeOff}
	b := Rule{ID: "b", Enabled: true, Days: []string{"mon"}, Start: "10:00", End: "11:00", Mode: ModeFast}
	if r := parityActiveRule(t, []Rule{a, b}, at(2026, 12, 7, 10, 30), sydney); r == nil || r.ID != "a" {
		t.Fatalf("want a, got %+v", r)
	}
	if r := parityActiveRule(t, []Rule{b, a}, at(2026, 12, 7, 10, 30), sydney); r == nil || r.ID != "b" {
		t.Fatalf("want b, got %+v", r)
	}
}

func TestActiveRuleDST(t *testing.T) {
	// Sydney DST starts Sun 2026-10-04 02:00 → 03:00, ends Sun 2026-04-05 03:00 → 02:00.
	r := []Rule{{ID: "early", Enabled: true, Days: []string{"sun"}, Start: "01:00", End: "04:00", Mode: ModeFast}}
	springStart := time.Date(2026, 10, 3, 15, 30, 0, 0, time.UTC) // Sun 01:30 AEST
	cases := []struct {
		name string
		now  time.Time
		want bool
	}{
		{"spring 01:30 AEST", springStart, true},
		{"spring 1h later is 03:30 AEDT", springStart.Add(time.Hour), true},
		{"spring 2.5h later is 05:00 AEDT", springStart.Add(150 * time.Minute), false},
		{"autumn 02:30 first (AEDT)", time.Date(2026, 4, 4, 15, 30, 0, 0, time.UTC), true},
		{"autumn 02:30 second (AEST)", time.Date(2026, 4, 4, 16, 30, 0, 0, time.UTC), true},
		{"autumn 04:00 AEST end", time.Date(2026, 4, 4, 18, 0, 0, 0, time.UTC), false},
	}
	for _, c := range cases {
		if got := parityActiveRule(t, r, c.now, sydney) != nil; got != c.want {
			t.Errorf("%s (%s): got %v want %v", c.name, c.now.In(sydney), got, c.want)
		}
	}
	// A wrapped rule across the spring-forward night: Sat 22:00 → Sun 06:00.
	w := []Rule{{ID: "w", Enabled: true, Days: []string{"sat"}, Start: "22:00", End: "06:00", Mode: ModeFast}}
	if parityActiveRule(t, w, springStart.Add(time.Hour), sydney) == nil { // Sun 03:30 AEDT
		t.Error("wrapped rule should cover the skipped hour's neighbour")
	}
	if parityActiveRule(t, w, time.Date(2026, 10, 3, 20, 0, 0, 0, time.UTC), sydney) != nil { // Sun 07:00 AEDT
		t.Error("wrapped rule should end at 06:00 local")
	}
}

func TestValidateRules(t *testing.T) {
	good := Rule{Enabled: true, Days: []string{"mon"}, Start: "09:00", End: "17:00", Mode: ModeSolar}
	out, err := parityValidateRules(t, []Rule{good, good}, 32)
	if err != nil {
		t.Fatal(err)
	}
	if out[0].ID == "" || out[0].ID == out[1].ID {
		t.Fatalf("ids not assigned uniquely: %q %q", out[0].ID, out[1].ID)
	}
	bad := map[string]Rule{
		"no days":         {Days: nil, Start: "09:00", End: "10:00", Mode: ModeSolar},
		"bad day":         {Days: []string{"monday"}, Start: "09:00", End: "10:00", Mode: ModeSolar},
		"repeated day":    {Days: []string{"mon", "mon"}, Start: "09:00", End: "10:00", Mode: ModeSolar},
		"bad start":       {Days: []string{"mon"}, Start: "9:00", End: "10:00", Mode: ModeSolar},
		"hour 24":         {Days: []string{"mon"}, Start: "24:00", End: "10:00", Mode: ModeSolar},
		"minute 60":       {Days: []string{"mon"}, Start: "09:60", End: "10:00", Mode: ModeSolar},
		"junk":            {Days: []string{"mon"}, Start: "09:0x", End: "10:00", Mode: ModeSolar},
		"bad mode":        {Days: []string{"mon"}, Start: "09:00", End: "10:00", Mode: "boost"},
		"max over hard":   {Days: []string{"mon"}, Start: "09:00", End: "10:00", Mode: ModeFast, MaxCurrent: ptr(40.0)},
		"max under 6":     {Days: []string{"mon"}, Start: "09:00", End: "10:00", Mode: ModeFast, MaxCurrent: ptr(5.0)},
		"budget too big":  {Days: []string{"mon"}, Start: "09:00", End: "10:00", Mode: ModeSolar, GridBudgetW: ptr(6000.0)},
		"target zero":     {Days: []string{"mon"}, Start: "09:00", End: "10:00", Mode: ModeFast, TargetKWh: ptr(0.0)},
		"target too big":  {Days: []string{"mon"}, Start: "09:00", End: "10:00", Mode: ModeFast, TargetKWh: ptr(500.0)},
		"negative budget": {Days: []string{"mon"}, Start: "09:00", End: "10:00", Mode: ModeSolar, GridBudgetW: ptr(-1.0)},
	}
	for name, r := range bad {
		if _, err := parityValidateRules(t, []Rule{r}, 32); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Rule max above a lowered hard max is rejected.
	if _, err := parityValidateRules(t, []Rule{{Days: []string{"mon"}, Start: "09:00", End: "10:00", Mode: ModeFast, MaxCurrent: ptr(20.0)}}, 16); err == nil {
		t.Error("rule max_current above hard max accepted")
	}
	dup := []Rule{good, good}
	dup[0].ID, dup[1].ID = "x", "x"
	if _, err := parityValidateRules(t, dup, 32); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("duplicate ids: %v", err)
	}
	if _, err := parityValidateRules(t, make([]Rule, MaxRules+1), 32); err == nil {
		t.Error("too many rules accepted")
	}
}

func TestSanitize(t *testing.T) {
	s := Settings{Mode: "bogus", MinCurrent: 2, MaxCurrent: 40, GridBudgetW: -5, SessionTargetKWh: 500,
		Schedule: []Rule{{Days: []string{"xx"}}}, Boost: &Boost{}}
	got := s.Sanitize(16)
	if got.Mode != ModeOff || got.MinCurrent != 6 || got.MaxCurrent != 16 || got.GridBudgetW != 0 ||
		got.SessionTargetKWh != 100 || got.Schedule != nil || got.Boost != nil {
		t.Fatalf("not sanitized: %+v", got)
	}
	if got.FastCurrent != 16 {
		t.Fatalf("missing fast_current not defaulted to hard max: %v", got.FastCurrent)
	}
	s = Settings{Mode: ModeFast, MinCurrent: 6, MaxCurrent: 32, FastCurrent: 40, Boost: &Boost{KWhTarget: 1, Amps: 50}}
	if got := s.Sanitize(32); got.FastCurrent != 32 || got.Boost.Amps != 32 {
		t.Fatalf("fast/boost amps not clamped: %+v %+v", got, got.Boost)
	}
	s = Settings{Mode: ModeSolar, MinCurrent: 20, MaxCurrent: 10}
	if got := s.Sanitize(32); got.MinCurrent != 10 || got.MaxCurrent != 10 {
		t.Fatalf("min above max: %+v", got)
	}
}
