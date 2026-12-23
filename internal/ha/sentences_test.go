package ha_test

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
)

// sentences collects every distinct message the program writes, keyed by the
// message, with where it came from.
type sentences map[string]string

func (s sentences) add(from, msg string) {
	if msg != "" {
		s[msg] = from
	}
}

// check runs every collected message through the plain-words guard.
func (s sentences) check(t *testing.T) {
	t.Helper()
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, m := range keys {
		for _, f := range plain.Faults(m) {
			t.Errorf("%s: %q has %s", s[m], m, f)
		}
	}
}

// OBL-USABILITY-001.C1, OBL-USABILITY-001.C2, REQ-HA-REQUEST-ANSWER-001.C1:
// every preview, refusal, plan sentence and load reason the program can write,
// enumerated by driving the code that writes it with representative inputs,
// is short sentences of one fact each: no semicolon, no year-first date, no
// sentence over the guard's length, a full stop at its end, and power in the
// card's unit, each figure exact. Boundary: 999 W reads in watts, 1000 W and
// 1001 W in kW, and a refusal one watt below a 1400 W floor reads two
// different figures.
func TestEveryProgramSentenceIsShortAndPlain(t *testing.T) {
	zone := time.FixedZone("site", 10*3600)
	at := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, zone) }
	now := at(19, 11, 0)
	all := sentences{}

	// Previews: every outcome a request preview can have.
	for name, p := range map[string]loop.RequestPreview{
		"no change, withdraw": {NoChange: true, Withdrawn: true, Kind: request.Stop},
		"no change":           {NoChange: true, Kind: request.Forced},
		"stop":                {Kind: request.Stop},
		"forced, timed":       {Kind: request.Forced, PowerW: 7400, Until: at(19, 11, 45)},
		"forced, long":        {Kind: request.Forced, PowerW: 7400, Until: at(20, 1, 30)},
		"forced, energy":      {Kind: request.Forced, PowerW: 2000, EnergyWh: 2000},
		"forced, both":        {Kind: request.Forced, PowerW: 3000, EnergyWh: 2500, Until: at(19, 12, 30)},
		"forced, limited": {Kind: request.Forced, PowerW: 3105, Until: at(19, 11, 45),
			Limit: core.ForcedLimit{By: "the site's import limit", LevelW: 2415}},
		"forced, own maximum": {Kind: request.Forced, PowerW: 7245, EnergyWh: 2000, OwnMaximum: true,
			Limit: core.ForcedLimit{By: "the load's hard limit", LevelW: 7200}},
		"forced, off":         {Kind: request.Forced, PowerW: 3105, Until: at(19, 11, 45), Limit: core.ForcedLimit{By: "the policy's peak-import cap"}},
		"forced, off, energy": {Kind: request.Forced, PowerW: 3105, EnergyWh: 2000, Limit: core.ForcedLimit{By: "the site's hard limit"}},
		"withdraw, forced limited": {Kind: request.Goal, Withdrawn: true, After: loop.After{Forced: true, ForcedW: 3000, ForcedEnds: "until 11:30",
			ForcedLimit: core.ForcedLimit{By: "the site's import limit", LevelW: 2415}}},
		"withdraw, forced off": {Kind: request.Goal, Withdrawn: true, After: loop.After{Forced: true, ForcedW: 3000, ForcedEnds: "until 11:30",
			ForcedLimit: core.ForcedLimit{By: "the site's import limit"}}},
		"forced, 999 W":        {Kind: request.Forced, PowerW: 999, Until: at(19, 12, 0)},
		"forced, 1000 W":       {Kind: request.Forced, PowerW: 1000, Until: at(19, 12, 0)},
		"forced, 1001 W":       {Kind: request.Forced, PowerW: 1001, Until: at(19, 12, 0)},
		"target reached":       {Kind: request.Goal, TargetWh: 3000, Reached: true},
		"target, nothing":      {Kind: request.Goal, TargetWh: 3000, CannotDeliver: true},
		"target, no deadline":  {Kind: request.Goal, TargetWh: 12000, Expected: at(19, 14, 20)},
		"deadline met":         {Kind: request.Goal, TargetWh: 8000, Deadline: at(20, 7, 0), Expected: at(20, 5, 30), Met: true, GridFrom: at(20, 5, 10)},
		"deadline met, now":    {Kind: request.Goal, TargetWh: 8000, Deadline: at(20, 7, 0), Expected: at(20, 5, 30), Met: true, NeedsGrid: true},
		"deadline missed, now": {Kind: request.Goal, TargetWh: 40000, Deadline: at(20, 7, 0), Expected: at(20, 19, 20), NeedsGrid: true},
		"deadline missed, later": {Kind: request.Goal, TargetWh: 40000, Deadline: at(20, 7, 0), Expected: at(20, 19, 20),
			GridFrom: at(19, 22, 0)},
		"deadline, not yet known": {Kind: request.Goal, TargetWh: 8000, Deadline: at(20, 7, 0), NotYetKnown: true, GridFrom: at(20, 5, 10)},
		"deadline, nothing":       {Kind: request.Goal, TargetWh: 8000, Deadline: at(19, 18, 0), CannotDeliver: true, NeedsGrid: true},
	} {
		p.Now = now
		w, _ := ha.PreviewWords(p)
		all.add("preview, "+name, w)
	}
	// A withdrawal, with what remains after it, in every combination.
	b := request.Book{}
	sess := request.Session{Start: now.Add(-time.Hour)}
	b, _ = b.Set(request.Request{Kind: request.Forced, W: 3000, Until: at(19, 12, 30)}, now, sess, true, request.Conversion{})
	b, _ = b.Set(request.Request{Kind: request.Goal, WantWh: 12000}, now, sess, true, request.Conversion{})
	_, v := b.At(now, nil, sess, false, request.Conversion{})
	for i, a := range []loop.After{
		{Stop: true, Standing: "overnight", Governed: true},
		{Forced: true, ForcedW: v.W, ForcedEnds: v.Ends, Governed: true},
		{Target: true, TargetText: v.Target.Text},
		{Target: true, TargetText: v.Target.Text, Standing: "overnight", Governed: true},
		{Target: true, TargetText: v.Target.Text, TargetReached: true, Governed: true},
		{Target: true, TargetText: v.Target.Text, TargetReached: true, Standing: "overnight", Governed: true},
		{AllReached: true, Governed: true},
		{Governed: true},
		{},
	} {
		p := loop.RequestPreview{Now: now, Kind: request.Forced, Withdrawn: true, After: a}
		w, _ := ha.PreviewWords(p)
		all.add(fmt.Sprint("preview, withdrawal ", i), w)
	}

	// The power rule at its boundary, through a preview's own sentence.
	for w, want := range map[float64]string{999: "Runs at 999 W ", 1000: "Runs at 1 kW ", 1001: "Runs at 1.001 kW "} {
		got, _ := ha.PreviewWords(loop.RequestPreview{Now: now, Kind: request.Forced, PowerW: w, Until: at(19, 12, 0)})
		if !strings.HasPrefix(got, want) {
			t.Errorf("a forced run at %v W previews %q, want it to open %q", w, got, want)
		}
	}

	// Today's plan: every state a demand can be in today.
	run := demand.Entry{Name: "free power", Kind: demand.KindRun, PowerW: 3000}
	runFor := demand.Entry{Name: "free power", Kind: demand.KindRun, PowerW: 3000, Bound: demand.BoundDuration, Duration: time.Hour}
	runWh := demand.Entry{Name: "free power", Kind: demand.KindRun, PowerW: 3000, Bound: demand.BoundEnergy, EnergyWh: 2000}
	dl := demand.Entry{Name: "by evening", Kind: demand.KindDemand, TargetWh: 8000, HasDeadline: true}
	min := demand.Entry{Name: "warm", Kind: demand.KindDemand, MinW: 1500}
	for name, td := range map[string]loop.TodayDemand{
		"not today":                              {Entry: dl},
		"run ended":                              {Entry: run, Applies: true, State: loop.TodayEnded, End: at(19, 10, 0)},
		"run active":                             {Entry: run, Applies: true, State: loop.TodayActive, End: at(19, 14, 0)},
		"bounded, window end earlier than bound": {Entry: runFor, Applies: true, State: loop.TodayActive, End: at(19, 14, 0), StopExpected: at(19, 14, 0)},
		"bounded, stop expected":                 {Entry: runFor, Applies: true, State: loop.TodayActive, End: at(19, 14, 0), StopExpected: at(19, 11, 30)},
		"bounded, stop expected, later":          {Entry: runFor, Applies: true, Start: at(19, 13, 0), End: at(19, 16, 0), StopExpected: at(19, 14, 0)},
		"bounded, met":                           {Entry: runFor, Applies: true, State: loop.TodayActive, End: at(19, 14, 0), BoundMet: true},
		"energy bounded, met":                    {Entry: runWh, Applies: true, State: loop.TodayActive, End: at(19, 14, 0), BoundMet: true},
		"energy bounded, time unknown":           {Entry: runWh, Applies: true, State: loop.TodayActive, End: at(19, 14, 0), StopUnknown: true},
		"bounded, ended":                         {Entry: runFor, Applies: true, State: loop.TodayEnded, Start: at(19, 9, 0), End: at(19, 10, 0)},
		"energy bounded, ended":                  {Entry: runWh, Applies: true, State: loop.TodayEnded, Start: at(19, 9, 0), End: at(19, 10, 0)},
		"run later":                              {Entry: run, Applies: true, Start: at(19, 13, 0), End: at(19, 14, 0)},
		"ended":                                  {Entry: min, Applies: true, State: loop.TodayEnded, End: at(19, 10, 30)},
		"reached":                                {Entry: dl, Applies: true, Reached: true, HasVerdict: true},
		"surplus":                                {Entry: demand.Entry{Name: "soak"}, Applies: true, Start: at(19, 9, 0), End: at(19, 16, 0), DependsOnSurplus: true},
		"at least":                               {Entry: min, Applies: true, Start: at(19, 9, 0), End: at(19, 16, 0), AtLeast: true},
		"met, grid now":                          {Entry: dl, Applies: true, HasVerdict: true, Met: true, Deadline: at(19, 18, 0), RunFrom: at(19, 11, 0), Expected: at(19, 16, 40), NeedsGrid: true},
		"met, later":                             {Entry: dl, Applies: true, HasVerdict: true, Met: true, Deadline: at(20, 7, 0), RunFrom: at(20, 3, 0), Expected: at(20, 6, 40), GridFrom: at(20, 3, 40)},
		"met, window":                            {Entry: min, Applies: true, HasVerdict: true, Met: true, End: at(19, 16, 0), RunFrom: at(19, 11, 0), Expected: at(19, 15, 0)},
		"not yet known":                          {Entry: dl, Applies: true, HasVerdict: true, NotYetKnown: true, Deadline: at(19, 18, 0), RunFrom: at(19, 11, 0), GridFrom: at(19, 15, 0)},
		"miss, none":                             {Entry: dl, Applies: true, HasVerdict: true, Deadline: at(19, 18, 0), NeedsGrid: true, RunFrom: at(19, 11, 0)},
		"miss":                                   {Entry: dl, Applies: true, HasVerdict: true, Deadline: at(19, 18, 0), Expected: at(19, 19, 20), NeedsGrid: true, RunFrom: at(19, 11, 0)},
	} {
		w, _ := ha.TodayWords(td, now)
		all.add("today, "+name, w)
	}
	for _, e := range []demand.Entry{run, dl, {HasDeadline: true, MinW: 1400}, min, {}} {
		all.add("grid", ha.GridWords(e))
	}
	all.add("if the deadline is missed", ha.MissedDeadlineWords)
	for name, today := range map[string][]loop.TodayDemand{
		"none judged":          nil,
		"none miss":            {{Entry: dl, Applies: true, HasVerdict: true, Met: true}},
		"one unknown":          {{Entry: dl, Applies: true, HasVerdict: true, NotYetKnown: true}},
		"one unknown, one met": {{Entry: dl, Applies: true, HasVerdict: true, NotYetKnown: true}, {Entry: dl, Applies: true, HasVerdict: true, Met: true}},
		"one misses":           {{Entry: dl, Applies: true, HasVerdict: true}, {Entry: dl, Applies: true, HasVerdict: true, Met: true}},
	} {
		w, _ := ha.PolicyPreview(today, now)
		all.add("policy preview, "+name, w)
	}

	// Refusals: every reason the intake names, through the intake itself,
	// and each as the answer's text.
	r := newIntakeRig(t)
	r.loop.closedS["car"] = false
	for _, c := range []struct{ load, fields string }{
		{"car", `"command":"forced_run","power_w":3001,"minutes":5`},
		{"car", `"command":"forced_run","power_w":1399,"minutes":5`},
		{"car", `"command":"forced_run","power_w":0,"minutes":5`},
		{"car", `"command":"stop"`},
		{"heater", `"command":"target","kwh":81`},
		{"heater", `"command":"forced_run","power_w":2000,"energy_kwh":81`},
		{"heater", `"command":"forced_run","power_w":2000,"minutes":99999`},
		{"heater", `"command":"forced_run","power_w":2000`},
		{"heater", `"command":"forced_run","minutes":5`},
		{"heater", `"command":"target","kwh":"x"`},
		{"heater", `"command":"target","kwh":3,"by":5`},
		{"heater", `"command":"stop","kwh":1`},
		{"heater", `"command":"boil"`},
		{"heater", `"kwh":1`},
		{"heater", `"command":"withdraw","request":"all"`},
		{"heater", `"command":"target","level_percent":80`},
		{"heater", `"command":"target","level_percent":10,"start_percent":80`},
		{"heater", `"command":"target","kwh":5,"start_percent":10`},
		{"heater", `"command":"target"`},
		{"heater", `"command":"target","kwh":5,"by":"soon"`},
		{"heater", `"command":"target","kwh":5,"by":"2000-01-01T00:00:00Z"`},
		{"heater", `"command":"target","kwh":5,"level_percent":80,"start_percent":10`},
		{"heater", `"command":"stop","preview":"yes"`},
		{"nobody", `"command":"stop"`},
	} {
		a := r.ask(t, c.load, c.fields)
		if a.Accepted {
			t.Errorf("%s %s was accepted", c.load, c.fields)
		}
		for _, x := range a.Reasons {
			all.add("refusal reason of "+c.fields, x)
		}
		all.add("refusal of "+c.fields, ha.RefusedWords(a.Reasons))
	}
	r.send("heater", `{"id":"press-x","command":"stop"}`)
	for _, x := range r.conn.answerTo(t, "press-x").Reasons {
		all.add("refusal of a reserved id", x)
	}
	// One watt below a 1400 W floor: both figures exact and different.
	if a := r.ask(t, "car", `"command":"forced_run","power_w":1399,"minutes":5`); !strings.Contains(joined(a.Reasons), "1.399 kW is below the car's lowest running power of 1.4 kW.") {
		t.Errorf("one watt below the floor is refused %q, want 1.399 kW against 1.4 kW", a.Reasons)
	}
	// The request rules' own refusals, all at once.
	if _, err := (request.Book{}).Set(request.Request{Kind: request.Forced, W: -1, EnergyWh: -1, By: now.Add(time.Hour), For: time.Minute, Until: now},
		now, request.Session{}, true, request.Conversion{}); err != nil {
		for _, x := range strings.Split(err.Error(), "\n") {
			all.add("request rule", plain.Sentence(x))
		}
	}
	for _, lv := range []request.Level{{Start: 80, Goal: 10}, {Start: 10, Goal: 80}} {
		lv := lv
		if _, err := (request.Book{}).Set(request.Request{Kind: request.Goal, WantLevel: &lv}, now, sess, true, request.Conversion{Efficiency: 2}); err != nil {
			all.add("request rule, level", plain.Sentence(err.Error()))
		}
	}

	// Load reasons: every binding's words, a protection holding the load, a
	// standing demand's and a one-off target's.
	for _, bd := range core.Bindings() {
		all.add("reason, "+string(bd), core.BindingWords(bd))
	}
	for _, what := range []string{protect.HoldMinOn, protect.HoldMinOff, protect.HoldMaxStops, "other"} {
		all.add("held by", "car "+core.HoldWords(core.ProtectionHold{What: what, Ends: now.Add(time.Minute)}, nil)+".")
	}
	day := now.Weekday()
	from, _ := demand.ParseClock("09:00")
	until, _ := demand.ParseClock("23:00")
	win := demand.Entry{Rank: 1, Schedule: calendar.Weekly{Days: []time.Weekday{day}, Window: calendar.Window{Start: from, End: until}}}
	with := func(e demand.Entry) demand.Entry { e.Rank, e.Schedule = win.Rank, win.Schedule; return e }
	for _, e := range []demand.Entry{
		with(demand.Entry{Name: "free power", Kind: demand.KindRun, PowerW: 3000}),
		with(demand.Entry{Name: "free power", Kind: demand.KindRun, PowerW: 3000, Bound: demand.BoundEnergy, EnergyWh: 2500}),
		with(demand.Entry{Name: "day", Kind: demand.KindDemand, MinW: 1500, TargetWh: 4000}),
		with(demand.Entry{Name: "day", Kind: demand.KindDemand}),
	} {
		all.add("standing reason", demand.Resolve(zone, []demand.Entry{e}, nil, now).Reason)
		for _, pl := range []deadline.Plan{{Deadline: at(19, 18, 0), LatestStart: at(19, 14, 0)}, {Urgent: true, Deadline: at(19, 18, 0)}, {Urgent: true, Passed: true, Deadline: at(19, 10, 0)}} {
			all.add("deadline reason", demand.ResolveWithPlans(zone, []demand.Entry{e}, nil, now, demand.Override{}, map[string]deadline.Plan{e.Name: pl}).Reason)
		}
		ov := demand.Override{TargetWh: v.Target.Wh, Text: v.Target.Text, Ends: v.TargetEnds}
		all.add("one-off reason", demand.ResolveWith(zone, []demand.Entry{e}, nil, now, ov).Reason)
		for _, pl := range []deadline.Plan{{Urgent: true, Deadline: at(19, 18, 0)}, {Urgent: true, Passed: true, Deadline: at(19, 10, 0)}} {
			all.add("one-off deadline reason", demand.ResolveWithPlans(zone, []demand.Entry{e}, nil, now, ov, map[string]deadline.Plan{e.Name: pl}).Reason)
		}
		ov.DeliveredWh = ov.TargetWh
		all.add("one-off reached", demand.ResolveWith(zone, []demand.Entry{e}, nil, now, ov).Reason)
	}
	ov := demand.Override{TargetWh: v.Target.Wh, Text: v.Target.Text, Ends: v.TargetEnds}
	all.add("one-off alone", demand.ResolveWith(zone, nil, nil, now, ov).Reason)
	for _, pl := range []deadline.Plan{{Urgent: true, Deadline: at(19, 18, 0)}, {Urgent: true, Passed: true, Deadline: at(19, 10, 0)}} {
		all.add("one-off alone, deadline reason", demand.ResolveWithPlans(zone, nil, nil, now, ov, map[string]deadline.Plan{demand.OwnEntry: pl}).Reason)
	}
	all.add("no demand", demand.Resolve(zone, nil, nil, now).Reason)

	if len(all) < 80 {
		t.Errorf("only %d distinct sentences were enumerated, want every family's", len(all))
	}
	all.check(t)
	if testing.Verbose() {
		for m, from := range all {
			t.Logf("%s\t%s", from, m)
		}
	}
}
