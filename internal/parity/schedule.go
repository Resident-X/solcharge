package parity

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/request"
)

// Rule is a predecessor schedule rule as the harness sees it: its days and
// times as the predecessor wrote them, its mode, and the values of it that
// are optional.
type Rule struct {
	ID         string
	Enabled    bool
	Days       []string
	Start, End string
	// Mode is the predecessor's mode: "off", "solar", "min_solar" or "fast".
	Mode string
	// MaxA, GridBudgetW and TargetKWh are the rule's optional values; nil for
	// unset.
	MaxA, GridBudgetW, TargetKWh *float64
}

// minRunA is the predecessor's lowest charging current.
const minRunA = 6.0

// schedTest is what a test observed of the predecessor's schedules, judged
// against the demand model when the test ends.
type schedTest struct {
	differences []string
	calls       int
}

func (h *Harness) schedOf(tb testing.TB) *schedTest {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sched == nil {
		h.sched = map[testing.TB]*schedTest{}
	}
	s := h.sched[tb]
	if s == nil {
		s = &schedTest{}
		h.sched[tb] = s
		tb.Cleanup(func() { h.finishSchedule(tb) })
	}
	return s
}

// entriesOf are the demand entries the predecessor's rules map to, each
// ranked by its place in the list, the first highest: a fast rule is a
// scheduled forced run, a solar or minimum-plus-solar rule a demand
// (DEC-DEMAND-ALLOWANCE-MINIMUM-POWER). A disabled rule never matches in the
// predecessor, and an off rule is dropped: the load is off whenever no demand
// covers the time ("schedule-off-rule-dropped"). A rule the demand model
// cannot read is not an entry. Entries are named by the rule's place.
func entriesOf(rules []Rule) []demand.Entry {
	var out []demand.Entry
	for i, r := range rules {
		if !r.Enabled || r.Mode == "off" {
			continue
		}
		e, err := entryOf(i, r)
		if err != nil {
			continue
		}
		out = append(out, e)
	}
	return out
}

func entryOf(i int, r Rule) (demand.Entry, error) {
	days, err := demand.ParseDays(r.Days)
	if err != nil {
		return demand.Entry{}, err
	}
	from, err := demand.ParseClock(r.Start)
	if err != nil {
		return demand.Entry{}, err
	}
	until, err := demand.ParseClock(r.End)
	if err != nil {
		return demand.Entry{}, err
	}
	e := demand.Entry{Name: strconv.Itoa(i), Rank: i + 1}
	e.Schedule.Days = days
	e.Schedule.Start, e.Schedule.End = from, until
	if r.Mode == "fast" {
		e.Kind = demand.KindRun
	}
	return e, nil
}

// ObserveRules records one call of the predecessor's active-rule lookup with
// the default harness.
func ObserveRules(tb testing.TB, rules []Rule, now time.Time, loc *time.Location, active int) {
	tb.Helper()
	Default.ObserveRules(tb, rules, now, loc, active)
}

// ObserveRules records one call of the predecessor's active-rule lookup: the
// index of the rule it gave, -1 for none. The demand model is asked the same
// instant of the same rules, and the demand that governs it is judged against
// the predecessor's rule (REQ-DEMAND-WINDOWS-001.C1).
func (h *Harness) ObserveRules(tb testing.TB, rules []Rule, now time.Time, loc *time.Location, active int) {
	tb.Helper()
	s := h.schedOf(tb)
	got := -1
	if o := demand.Resolve(loc, entriesOf(rules), nil, now); o.Entry != "" {
		got, _ = strconv.Atoi(o.Entry)
	}
	h.mu.Lock()
	s.calls++
	if got != active {
		s.differences = append(s.differences, fmt.Sprintf("at %s the predecessor's active rule is %s, the demand model's is %s",
			now.In(loc).Format(time.RFC3339), place(active), place(got)))
	}
	h.mu.Unlock()
}

func place(i int) string {
	if i < 0 {
		return "none"
	}
	return "rule " + strconv.Itoa(i+1)
}

// ObserveValidation records one call of the predecessor's schedule validation
// with the default harness.
func ObserveValidation(tb testing.TB, rules []Rule, hardMaxA float64, refused bool) {
	tb.Helper()
	Default.ObserveValidation(tb, rules, hardMaxA, refused)
}

// ObserveValidation records one call of the predecessor's schedule validation
// of rules on a load whose hard maximum is hardMaxA amps, and whether it
// refused them. The demand model judges the same rules, a current taken as a
// power at one volt, and its accept or reject is judged against the
// predecessor's.
func (h *Harness) ObserveValidation(tb testing.TB, rules []Rule, hardMaxA float64, refused bool) {
	tb.Helper()
	s := h.schedOf(tb)
	err := coreValidate(rules, hardMaxA)
	h.mu.Lock()
	s.calls++
	if (err != nil) != refused {
		s.differences = append(s.differences, fmt.Sprintf("the predecessor %s %d rules, the demand model %s them (%v)",
			verdict(refused), len(rules), verdict(err != nil), err))
	}
	h.mu.Unlock()
}

func verdict(refused bool) string {
	if refused {
		return "refused"
	}
	return "accepted"
}

// coreValidate is how the demand model judges the predecessor's rules: each
// off rule is dropped, a fast rule's current is a forced run's power within the
// load's limits, a target is above zero and within the bound, and names are
// written and unique. A grid budget and a solar rule's current cap have no
// place in a demand ("grid-budget-dropped", "demand-cap-dropped"), a missing
// name is refused ("rule-ids-explicit") and there is no cap on the number of
// rules ("rule-count-cap-dropped").
func coreValidate(rules []Rule, hardMaxA float64) error {
	var entries []demand.Entry
	for i, r := range rules {
		e, err := entryOf(i, r)
		if err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
		// A rule with no identifier is given the name its place makes, so each
		// rule is judged on its values; a demand with no name written is
		// refused ("rule-ids-explicit"), where the predecessor assigned one.
		if e.Name = r.ID; e.Name == "" {
			e.Name = "rule " + strconv.Itoa(i+1)
		}
		switch r.Mode {
		case "off", "solar", "min_solar", "fast":
		default:
			return fmt.Errorf("rule %d: mode %q", i+1, r.Mode)
		}
		if r.TargetKWh != nil {
			e.TargetWh = *r.TargetKWh * 1000
		}
		if r.Mode == "fast" {
			e.PowerW = minRunA
			if r.MaxA != nil {
				e.PowerW = *r.MaxA
			}
			if r.TargetKWh != nil {
				e.Bound, e.EnergyWh, e.TargetWh = demand.BoundEnergy, *r.TargetKWh*1000, 0
			}
		}
		if r.Mode == "off" {
			continue
		}
		entries = append(entries, e)
	}
	return demand.CheckSet(entries, demand.Limits{FloorW: minRunA, MaxW: hardMaxA})
}

// finishSchedule gives the verdict on a test's schedule calls from its registry
// entry, as the verdict of a decision-step test is given: a compared test fails
// on any difference, an excluded one reports them against the divergences it
// cites, and a pending one reports them.
func (h *Harness) finishSchedule(tb testing.TB) {
	tb.Helper()
	h.mu.Lock()
	s := h.sched[tb]
	delete(h.sched, tb)
	h.mu.Unlock()
	if s == nil {
		return
	}
	name, entry, ok := h.lookup(tb)
	refusal, divergence := "", "none; this difference rests on no listed divergence"
	switch {
	case !ok:
		refusal = fmt.Sprintf("parity: oracle test %s observes schedules but has no parity registry entry", name)
	case entry.Status == Excluded:
		refusal, divergence = h.listed(name, entry)
	case entry.Status == NotCommand || entry.Status == Attributed:
		refusal = fmt.Sprintf("parity: oracle test %s observes schedules but its registry entry is %s", name, entry.describe())
	}
	if refusal != "" {
		tb.Error(refusal)
	}
	if len(s.differences) == 0 {
		return
	}
	rep := fmt.Sprintf("parity: %s: %d of %d schedule calls differ (%s); the first:\n\t%s", name, len(s.differences), s.calls, divergence, s.differences[0])
	if ok && entry.Status == Compared || refusal != "" {
		tb.Error(rep)
		return
	}
	tb.Log(rep)
}

// lookup is the registry entry for the test, or for the test it is a subtest of.
func (h *Harness) lookup(tb testing.TB) (name string, entry Entry, ok bool) {
	name = tb.Name()
	if entry, ok = h.Registry[name]; ok {
		return name, entry, true
	}
	for i := 0; i < len(name); i++ {
		if name[i] == '/' {
			name = name[:i]
			break
		}
	}
	entry, ok = h.Registry[name]
	return name, entry, ok
}

// standing gives the core's inputs what the demand model says of the
// predecessor's schedule at the tick: its rules as demands and scheduled forced
// runs, the energy of the session as the load's register, so a rule's window
// counts energy across sessions, and a fast rule ended by its target as the
// demand model ends it (REQ-WINDOW-ENERGY-001).
func (s *stream) standing(k Tick, in *core.Inputs) {
	v := k.volts()
	var entries []demand.Entry
	for i, r := range k.Schedule {
		if !r.Enabled || r.Mode == "off" {
			continue
		}
		e, err := entryOf(i, r)
		if err != nil {
			continue
		}
		switch r.Mode {
		case "fast":
			a := k.MaxA
			if r.MaxA != nil {
				a = *r.MaxA
			}
			e.PowerW = a * v
			if r.TargetKWh != nil {
				e.Bound, e.EnergyWh = demand.BoundEnergy, *r.TargetKWh*1000
			}
		case "min_solar":
			e.MinW = k.FloorA * v
		}
		if r.Mode != "fast" && r.TargetKWh != nil {
			e.TargetWh = *r.TargetKWh * 1000
		}
		entries = append(entries, e)
	}
	s.windows.Observe(k.Zone, entries, k.Now, k.SessionWh, true, k.ChargerW > 0, time.Hour)
	in.Standing = demand.Resolve(k.Zone, entries, s.windows.Occ, k.Now)
	in.AllowanceW = in.Standing.AllowanceW
}

// oneOffTarget gives the core the predecessor's session target as a one-off
// target (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION): it replaces the target of
// the demand the effective mode is, and is met by the energy of the session
// as the predecessor counts it. The predecessor's fast mode is the demand at
// its maximum power, grid first, so that the target ends it; a forced run
// ignores a target, so a calibration that sets one is not ended by it. A
// session target the predecessor applied under a schedule rule is not mapped.
func oneOffTarget(k Tick, in *core.Inputs) {
	v := k.volts()
	e := demand.Entry{Name: "mode", Rank: 1, MinW: in.AllowanceW}
	e.Schedule.Days = []time.Weekday{time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday}
	if k.Mode == "fast" && k.CalibrationA == 0 {
		e.MinW, in.Request = k.MaxA*v, core.Request{}
	}
	zone := k.Zone
	if zone == nil {
		zone = time.UTC
	}
	tgt := request.Target{Wh: k.SessionTargetKWh * 1000, Text: fmt.Sprintf("a one-off target of %.2f kWh", k.SessionTargetKWh)}
	in.OneOff = tgt
	in.Standing = demand.ResolveWith(zone, []demand.Entry{e}, nil, k.Now, demand.Override{
		TargetWh: tgt.Wh, DeliveredWh: k.SessionWh, Text: tgt.Text, Ends: "until the session ends"})
	in.AllowanceW = in.Standing.AllowanceW
}
