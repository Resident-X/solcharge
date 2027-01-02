package reqscenario_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The combined-conditions matrix: two loads, a site limit, demands and one
// event together, each run through the decision boundary in virtual time and
// recorded a second at a time
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).
//
// The higher-ranked load is always the rig's first and the lower the second;
// in the share group the higher is the first-listed member.

// The site limits: H a site hard limit sized so the load at its most leaves
// the other part-way (30 A for two continuous loads, 19 A where one is on/off,
// whose floor is its most), I a site import limit that a house load takes
// import over.
const (
	combContA    = "30"
	combOnOffA   = "19"
	combImportW  = 1000.0
	combCapW     = 2000.0
	combCapIW    = "5000" // the import limit above the peak-import cap of E1
	combContMaxW = 4600.0
	combOnOffW   = 2000.0
)

// The deadlines: 13:30, 90 minutes in, with a target that surplus-drawn power
// does not meet by the latest start.
const (
	combDeadline  = "13:30"
	combContKWh   = 3.5
	combOnOffKWh  = 2.0
	combContRateW = "4000"
	combSteadyKWh = 5.0
)

type combo struct {
	set, pairing, limit, demand, event string
	// sub names the mirror or variant of a combination.
	sub string
	// forcedOn and deadlineOn name the load (0 higher, 1 lower) carrying the
	// forced run and the deadline demand, -1 for neither; eventOn the load the
	// event acts on.
	forcedOn, deadlineOn, eventOn int
	// withoutChange runs E8 with the policy left as it was, for comparison.
	withoutChange bool
}

// name is the combination's name without its sub-case.
func (c combo) name() string {
	n := c.set + "/" + c.pairing
	if c.limit != "" {
		n += "/" + c.limit
	}
	n += "/" + c.demand
	if c.event != "" {
		n += "/" + c.event
	}
	return n
}

func (c combo) full() string {
	if c.sub == "" {
		return c.name()
	}
	return c.name() + "/" + c.sub
}

func (c combo) onoff(i int) bool {
	return c.pairing == "P2" && i == 1 || c.pairing == "P3" && i == 0
}

func (c combo) maxW(i int) float64 {
	if c.onoff(i) {
		return combOnOffW
	}
	return combContMaxW
}

// mirrors gives each sub-case of a demand: D6 puts the forced run on the
// higher and the deadline on the lower, and the other way round.
func mirrors(c combo) []combo {
	c.forcedOn, c.deadlineOn = -1, -1
	switch c.demand {
	case "D2":
		c.forcedOn = 0
	case "D3":
		c.forcedOn = 1
	case "D4":
		c.deadlineOn = 0
	case "D5":
		c.deadlineOn = 1
	case "D6":
		a, b := c, c
		a.forcedOn, a.deadlineOn, a.sub = 0, 1, join(c.sub, "forced-higher")
		b.forcedOn, b.deadlineOn, b.sub = 1, 0, join(c.sub, "forced-lower")
		return []combo{a, b}
	}
	return []combo{c}
}

func join(a, b string) string {
	if a == "" {
		return b
	}
	return a + "," + b
}

// onEach gives the two mirrors of an event that acts on one load.
func onEach(c combo) []combo {
	a, b := c, c
	a.eventOn, a.sub = 0, join(c.sub, "on-higher")
	b.eventOn, b.sub = 1, join(c.sub, "on-lower")
	return []combo{a, b}
}

// matrix is every sub-case of the 148 named combinations.
func matrix() []combo {
	var out []combo
	add := func(set, event string, pairs, limits, demands []string, perLoad bool, variants ...string) {
		for _, p := range pairs {
			for _, l := range limits {
				for _, d := range demands {
					for _, c := range mirrors(combo{set: set, pairing: p, limit: l, demand: d, event: event}) {
						cs := []combo{c}
						if perLoad {
							cs = onEach(c)
						}
						if len(variants) > 0 {
							var vs []combo
							for _, x := range cs {
								for _, v := range variants {
									y := x
									y.sub = join(x.sub, v)
									vs = append(vs, y)
								}
							}
							cs = vs
						}
						out = append(out, cs...)
					}
				}
			}
		}
	}
	all, two, hi := []string{"P1", "P2", "P3", "P4"}, []string{"P1", "P2"}, []string{"H", "I"}
	demands := []string{"D1", "D2", "D3", "D4", "D5", "D6"}
	add("A", "", all, hi, demands, false)
	add("B", "site-silent", two, hi, []string{"D1", "D6"}, false)
	add("B", "meter-silent", two, hi, []string{"D1", "D6"}, true)
	add("B", "unavailable", two, hi, []string{"D1", "D6"}, true)
	add("C", "", []string{"P1"}, []string{""}, demands, false)
	add("D", "", two, hi, []string{"D1", "D4"}, false)
	add("E", "E1-cap", two, []string{""}, []string{"D2", "D3", "D4"}, false)
	add("E", "E2-surplus", all, hi, []string{"D1", "D6"}, false)
	add("E", "E3-own-choice", two, hi, []string{"D1"}, true)
	add("E", "E4-less", two, hi, []string{"D1", "D2"}, true)
	add("E", "E5-register", two, hi, []string{"D4", "D5"}, false)
	add("E", "E6-link", two, hi, []string{"D1", "D3"}, true)
	add("E", "E7-late", two, hi, []string{"D1"}, true)
	add("E", "E8-policy", two, hi, []string{"D1", "D2"}, false, "order", "cap")
	return out
}

func (c combo) setup() rs.Setup {
	s := rs.Setup{SecondLoad: true, Load: rs.LoadModel{EnergyMeter: true, RegisterStepWh: 10}}
	switch c.pairing {
	case "P2":
		s.SecondOnOff = true
	case "P3":
		s.OnOff = true
	}
	switch c.limit {
	case "H":
		s.SiteHardLimitA = combContA
		if c.onoff(0) || c.onoff(1) {
			s.SiteHardLimitA = combOnOffA
		}
	case "I":
		s.SiteHardLimitA, s.ImportLimitW = "60", fmt.Sprint(combImportW)
	default:
		s.SiteHardLimitA = "60"
	}
	if c.event == "E1-cap" {
		s.ImportLimitW = combCapIW
	}
	window := func(i int) rs.Window {
		w := allowanceAllDay(0, 0)
		if c.deadlineOn == i {
			w.Deadline, w.TargetKWh = combDeadline, combContKWh
			// Under a steady plenty a larger target is not met by surplus
			// before the latest start.
			// Beside a forced run under an event, urgent while it lasts.
			if c.set == "D" || c.set == "B" && c.demand == "D6" {
				w.TargetKWh = combSteadyKWh
			}
			// A forced load that goes silent is counted at what it last drew,
			// so the deadline turns urgent after it has gone.
			if c.set == "B" && c.demand == "D6" && c.limit == "H" {
				switch {
				case c.event == "meter-silent" && c.eventOn == c.forcedOn && c.pairing == "P1":
					w.TargetKWh = combContKWh
				case c.pairing == "P2" && c.onoff(c.forcedOn):
					// The on/off forced run is running before the deadline
					// turns urgent.
					w.TargetKWh = combSteadyKWh - 0.5
				}
			}
			if c.onoff(i) {
				w.TargetKWh = combOnOffKWh
				// Urgent while the forced run beside it is still in force.
				if c.demand == "D6" {
					w.TargetKWh += 0.5
				}
				// Under the hard limit the on/off load is urgent from the
				// start, and running before the run beside it is asked: a
				// forced run lowers no guaranteed draw.
				if c.onoffBesideForced() {
					w.TargetKWh = combOnOffKWh + 1
				}
			}
		}
		return w
	}
	s.StandingDemands = []rs.Window{window(0)}
	s.SecondDemands = []rs.Window{window(1)}
	if c.deadlineOn == 0 && !c.onoff(0) {
		s.CautiousRateW = combContRateW
	}
	if c.deadlineOn == 1 && !c.onoff(1) {
		s.SecondCautiousRateW = combContRateW
	}
	if c.pairing == "P4" {
		// Equal weights under H, unequal under I.
		s.Share = &rs.Share{}
		if c.limit == "I" {
			s.Share = &rs.Share{FirstWeight: 3, SecondWeight: 1}
		}
	}
	return s
}

// act is one scripted action at a time into the run.
type act struct {
	at   time.Duration
	what func(r *rs.Rig, t *testing.T)
}

const minute = time.Minute

func surplus(at time.Duration, w float64) act {
	return act{at, func(r *rs.Rig, _ *testing.T) { r.SetSurplus(w) }}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// standardSurplus is the surplus of the run every combination drives: plenty,
// a shortage, a house load, little, plenty again, a second shortage and plenty.
func standardSurplus() []struct {
	at time.Duration
	w  float64
} {
	return []struct {
		at time.Duration
		w  float64
	}{
		{0, 9000}, {15 * minute, 3000}, {25 * minute, 1500}, {32 * minute, -1500},
		{40 * minute, 500}, {50 * minute, 9000}, {65 * minute, 2000}, {75 * minute, 9000},
	}
}

func standard() []act {
	var out []act
	for _, a := range standardSurplus() {
		out = append(out, surplus(a.at, a.w))
	}
	return out
}

// pulseAt is when the plenty and the house load fall within the event.
func (c combo) pulseAt() (time.Duration, bool) {
	switch c.event {
	case "meter-silent", "unavailable", "E3-own-choice", "E6-link", "E7-late", "E8-policy":
		return 21 * minute, true
	case "E4-less":
		return 10 * minute, true
	}
	return 0, false
}

// askForced asks a one-off forced run of the load, at a minute in, before
// surplus has started any load.
func (c combo) askForced(at time.Duration) act {
	return act{at, func(r *rs.Rig, t *testing.T) {
		w := c.maxW(c.forcedOn)
		if c.forcedOn == 0 {
			must(t, r.AskForced(w, c.forcedFor()))
		} else {
			must(t, r.Second().AskForced(w, c.forcedFor()))
		}
	}}
}

// onoffBesideForced is an on/off deadline load beside a continuous forced run
// under the hard limit, whose room does not hold both at their most.
func (c combo) onoffBesideForced() bool {
	return c.limit == "H" && c.demand == "D6" && c.onoff(c.deadlineOn)
}

// lateHigher is the run where the higher load's forced run is asked for once
// the lower on/off load is running and drawing less, inside its minimum on time.
func (c combo) lateHigher() bool {
	return c.limit == "H" && c.pairing == "P2" && c.demand == "D2" && c.event == "E4-less" && c.eventOn == 1
}

// lateHigherAt is when the higher load of [combo.lateHigher] comes.
const lateHigherAt = 10*minute + 30*time.Second

// forcedAt is when the forced run is asked for: before surplus has started any
// load, or, where the other load goes silent or is lost under the hard limit,
// once it has, so that the run is limited by what that load is counted at.
func (c combo) forcedAt() time.Duration {
	if c.onoffBesideForced() {
		return 15 * minute
	}
	if c.lateHigher() {
		return lateHigherAt
	}
	// An on/off forced run beside a lost load draws once the lost load's
	// fail-safe has taken over; beside a silent one it never fits.
	if c.limit == "H" && (c.event == "E6-link" || c.event == "meter-silent" && c.pairing == "P1") && c.eventOn != c.forcedOn {
		return 21 * minute
	}
	return time.Minute
}

// forcedFor is how long the forced run is asked for: beside a deadline demand,
// long enough to be in force when that demand turns urgent.
func (c combo) forcedFor() time.Duration {
	if c.demand == "D6" {
		return 75 * minute
	}
	return 50 * minute
}

// capW is the peak-import cap E8 sets: below the site's import limit where
// there is one, so that it alters what is allowed.
func (c combo) capW() float64 {
	if c.limit == "I" {
		return combImportW / 2
	}
	return combCapW
}

// script is the combination's actions and how long it runs.
func (c combo) script() ([]act, time.Duration) {
	acts, long := standard(), 95*time.Minute
	switch {
	case c.set == "D":
		// Steady, and below what the two loads can take together, which for
		// an on/off load beside a continuous one is less.
		w := 8000.0
		switch {
		case c.limit == "I":
			w = 3000
		case c.pairing == "P2":
			w = 6000
		}
		acts = []act{surplus(0, w)}
	case c.event == "E1-cap":
		acts = []act{
			{0, func(r *rs.Rig, t *testing.T) { must(t, r.SetPolicyCap(combCapW)) }},
			surplus(0, 6000), surplus(15*minute, -500), surplus(35*minute, 6000), surplus(55*minute, 1500),
			surplus(65*minute, -500), surplus(75*minute, 9000),
		}
	case c.event == "E2-surplus":
		hiFloor, loMax, loFloor := 1380.0, combContMaxW, 1380.0
		if c.onoff(0) {
			hiFloor = combOnOffW
		}
		if c.onoff(1) {
			loMax, loFloor = combOnOffW, combOnOffW
		}
		_ = loMax
		acts = []act{
			surplus(0, 9000),
			// Below the higher load's floor, for long enough that the floor
			// holds of both end, one import stopping one load, and the surplus
			// then stays to be passed on.
			surplus(12*minute, hiFloor-200),
			surplus(24*minute, 9000),
			surplus(29*minute, 500), surplus(29*minute+30*time.Second, 9000), // a change shorter than the start time
			surplus(34*minute, c.maxW(0)+loFloor-200), // room below a floor
			surplus(41*minute, 9000),
			{48 * minute, func(r *rs.Rig, _ *testing.T) {
				r.SetSurplus(r.DrawW() + r.Second().DrawW() + 50) // export within the margin
			}},
			surplus(54*minute, 9000), surplus(61*minute, -1500), surplus(68*minute, 3000), surplus(81*minute, 9000),
		}
		long += 6 * time.Minute
	}
	// While these events last, plenty and then a sudden house load, so that
	// either limit holds a load during the event.
	dip := -1500.0
	// A cap below the import limit differs from it only for an import between
	// the two.
	if c.event == "E8-policy" && strings.HasSuffix(c.sub, "cap") && c.limit == "I" {
		dip = 800
	}
	if from, ok := c.pulseAt(); ok {
		back := 0.0
		for _, a := range standardSurplus() {
			if a.at <= from+5*minute {
				back = a.w
			}
		}
		acts = slices.DeleteFunc(acts, func(a act) bool { return a.at >= from && a.at <= from+5*minute })
		acts = append(acts, surplus(from, 9000), surplus(from+3*minute, dip), surplus(from+5*minute, back))
	}
	if c.forcedOn >= 0 {
		acts = append(acts, c.askForced(c.forcedAt()))
	}
	// A silent or lost load is counted at what it last drew or was asked, so
	// under the hard limit it has to be high as it goes for the limit to hold
	// the other: plenty before, and where it is the lower, the higher away
	// until after.
	if c.event == "meter-silent" || c.event == "E6-link" || c.event == "site-silent" {
		acts = append(acts, surplus(16*minute, 9000))
		if c.limit == "H" && c.event != "site-silent" && c.eventOn == 1 && c.demand == "D1" {
			acts = append(acts,
				act{16 * minute, func(r *rs.Rig, _ *testing.T) { r.Plug(false) }},
				act{19*minute + 40*time.Second, func(r *rs.Rig, _ *testing.T) { r.Plug(true) }})
		}
	}
	// The on/off load runs beside a continuous one of higher rank only where
	// it was running before that one came: the higher is away until its own
	// choice or its request.
	if c.limit == "H" && c.pairing == "P2" && c.demand == "D1" && c.eventOn == 0 && (c.event == "E3-own-choice" || c.event == "E7-late") {
		acts = append(acts, surplus(16*minute, 9000),
			act{16 * minute, func(r *rs.Rig, _ *testing.T) { r.Plug(false) }},
			act{19*minute + 40*time.Second, func(r *rs.Rig, _ *testing.T) { r.Plug(true) }})
	}
	// The lower on/off load runs and draws less only where it was running
	// before the higher came.
	if c.limit == "H" && c.pairing == "P2" && c.demand == "D1" && c.eventOn == 1 && c.event == "E4-less" {
		acts = append(acts,
			act{0, func(r *rs.Rig, _ *testing.T) { r.Plug(false) }},
			act{11 * minute, func(r *rs.Rig, _ *testing.T) { r.Plug(true) }})
	}
	if c.lateHigher() {
		acts = slices.DeleteFunc(acts, func(a act) bool { return a.at < 8*minute })
		acts = append(acts, surplus(0, 0), surplus(8*minute, 9000),
			act{0, func(r *rs.Rig, _ *testing.T) { r.Plug(false) }},
			act{lateHigherAt - time.Second, func(r *rs.Rig, _ *testing.T) { r.Plug(true) }})
	}
	// A lost on/off load's room comes back once its fail-safe has taken over.
	if c.event == "E6-link" {
		acts = append(acts, surplus(29*minute, 9000), surplus(34*minute, 1500))
	}
	on := func(r *rs.Rig) (drop, restore func(), choose func(w float64), capped func(w float64), plug func(bool), silence, unsilence func(), yield func(float64)) {
		if c.eventOn == 0 {
			return r.DropLink, r.RestoreLink, r.Ignore, r.Cap, r.Plug, r.SilenceLoadMeter, r.RestoreLoadMeter, r.SetYield
		}
		l := r.Second()
		return l.DropLink, l.RestoreLink, l.Ignore, l.Cap, l.Plug, l.SilenceMeter, l.RestoreMeter, l.SetYield
	}
	at := func(d time.Duration, f func(r *rs.Rig, t *testing.T)) { acts = append(acts, act{d, f}) }
	between := func(from, to time.Duration, start, end func(r *rs.Rig)) {
		at(from, func(r *rs.Rig, _ *testing.T) { start(r) })
		at(to, func(r *rs.Rig, _ *testing.T) { end(r) })
	}
	switch c.event {
	case "site-silent":
		between(20*minute, 30*minute, func(r *rs.Rig) { r.SiteSilent(true) }, func(r *rs.Rig) { r.SiteSilent(false) })
	case "meter-silent":
		between(20*minute, 45*minute, func(r *rs.Rig) { _, _, _, _, _, s, _, _ := on(r); s() },
			func(r *rs.Rig) { _, _, _, _, _, _, u, _ := on(r); u() })
	case "unavailable":
		between(20*minute, 30*minute, func(r *rs.Rig) { _, _, _, _, p, _, _, _ := on(r); p(false) },
			func(r *rs.Rig) { _, _, _, _, p, _, _, _ := on(r); p(true) })
	case "E3-own-choice":
		// Under the hard limit the higher load takes its most of its own
		// choice, which leaves the lower part of its own.
		w := 1800.0
		if c.limit == "H" && c.eventOn == 0 {
			// Beside an on/off load, enough that it no longer fits.
			w = combContMaxW
			if c.pairing == "P2" {
				w = 3000
			}
		}
		if c.onoff(c.eventOn) {
			w = combOnOffW
		}
		between(20*minute, 45*minute, func(r *rs.Rig) { _, _, f, _, _, _, _, _ := on(r); f(w) },
			func(r *rs.Rig) { _, _, f, _, _, _, _, _ := on(r); f(0) })
	case "E4-less":
		w := 1000.0
		between(8*minute, 45*minute, func(r *rs.Rig) { _, _, _, f, _, _, _, _ := on(r); f(w) },
			func(r *rs.Rig) { _, _, _, f, _, _, _, _ := on(r); f(0) })
	case "E5-register":
		at(10*minute, func(r *rs.Rig, _ *testing.T) {
			if c.deadlineOn == 0 {
				r.SetYield(0.4)
			} else {
				r.Second().SetYield(0.4)
			}
		})
	case "E6-link":
		between(20*minute, 35*minute, func(r *rs.Rig) { d, _, _, _, _, _, _, _ := on(r); d() },
			func(r *rs.Rig) { _, e, _, _, _, _, _, _ := on(r); e() })
	case "E7-late":
		at(20*minute, func(r *rs.Rig, t *testing.T) {
			by := r.Epoch().Add(45 * minute)
			if c.eventOn == 0 {
				must(t, r.RequestTarget(3000, by))
			} else {
				must(t, r.Second().RequestTarget(3000, by))
			}
		})
	case "E8-policy":
		if c.withoutChange {
			break
		}
		at(20*minute, func(r *rs.Rig, t *testing.T) {
			if strings.HasSuffix(c.sub, "order") {
				must(t, r.ReverseOrder())
			} else {
				must(t, r.SetPolicyCap(c.capW()))
			}
		})
	}
	slices.SortStableFunc(acts, func(a, b act) int { return int(a.at - b.at) })
	return acts, long
}

// trace is one recorded run and what it was built from.
type trace struct {
	c           combo
	p           [2]rs.Params
	s           []rs.Sample
	siteLimitW  float64
	importLimit float64
	// unchanged is the same run without E8's change of policy.
	unchanged *trace
}

// record runs the combination and records a sample every second.
func record(t *testing.T, c combo) *trace {
	t.Helper()
	setup := c.setup()
	r := rs.New(t, setup)
	tr := &trace{c: c, p: [2]rs.Params{r.Params(), r.Second().Params()}}
	tr.siteLimitW, tr.importLimit = tr.p[0].SiteLimitW, tr.p[0].ImportLimitW
	acts, long := c.script()
	var now time.Duration
	tr.s = make([]rs.Sample, 0, int(long/time.Second)+1)
	next := 0
	for now <= long {
		for next < len(acts) && acts[next].at <= now {
			acts[next].what(r, t)
			next++
		}
		r.Run(time.Second)
		now += time.Second
		tr.s = append(tr.s, r.Sample())
	}
	if c.event == "E8-policy" && !c.withoutChange {
		d := c
		d.withoutChange = true
		tr.unchanged = record(t, d)
	}
	return tr
}

// clone is a copy of the run that a test may alter.
func (tr *trace) clone() *trace {
	out := *tr
	out.s = slices.Clone(tr.s)
	for i := range out.s {
		out.s[i].Loads = slices.Clone(out.s[i].Loads)
		for j := range out.s[i].Loads {
			out.s[i].Loads[j].Outcomes = slices.Clone(out.s[i].Loads[j].Outcomes)
		}
	}
	return &out
}

// l is load i at sample k.
func (tr *trace) l(k, i int) rs.LoadSample { return tr.s[k].Loads[i] }

// forced is whether load i is in a forced run at k.
func (tr *trace) forced(k, i int) bool { return tr.l(k, i).ForcedHeld }

// urgent is whether load i draws for an urgent deadline demand at k.
func (tr *trace) urgent(k, i int) bool { return tr.l(k, i).Urgent && !tr.forced(k, i) }

// guaranteed is the draw load i takes whatever the surplus at k
// (DEF-GUARANTEED-DRAW).
func (tr *trace) guaranteed(k, i int) float64 {
	switch {
	case !tr.l(k, i).Available || tr.l(k, i).Lost:
		return 0
	case tr.forced(k, i):
		return tr.c.maxW(i)
	case tr.urgent(k, i):
		return tr.p[i].MaxW
	}
	return 0
}

// surplusOnly is whether load i draws at k on surplus alone.
func (tr *trace) surplusOnly(k, i int) bool {
	l := tr.l(k, i)
	return !l.ForcedHeld && !l.Urgent && l.Available && !l.Lost
}

// rank is load i's position in the priority order in force at k, 0 the
// highest; the two hold one rank in a share group. E8's change of order
// reverses them.
func (tr *trace) higher(k int) int {
	if tr.c.event == "E8-policy" && strings.HasSuffix(tr.c.sub, "order") && tr.s[k].At > 20*minute {
		return 1
	}
	return 0
}

func (tr *trace) shared() bool { return tr.c.pairing == "P4" }

// quiet is whether nothing in the inputs has changed in the n seconds to k:
// surplus, availability, requests, cap and the loads' link and meters.
func (tr *trace) quiet(k, n int) bool {
	if k < n {
		return false
	}
	a := tr.s[k]
	for _, b := range tr.s[k-n : k] {
		if b.SurplusW != a.SurplusW || b.CapW != a.CapW || b.GridFresh != a.GridFresh {
			return false
		}
		for i := range a.Loads {
			x, y := a.Loads[i], b.Loads[i]
			if x.Available != y.Available || x.ForcedHeld != y.ForcedHeld || x.Lost != y.Lost || x.MeterFresh != y.MeterFresh || x.Urgent != y.Urgent {
				return false
			}
		}
	}
	return true
}

// steady is quiet with the levels unchanged too.
func (tr *trace) steady(k, n int) bool {
	if !tr.quiet(k, n) {
		return false
	}
	for _, b := range tr.s[k-n : k] {
		for i := range b.Loads {
			if b.Loads[i].LevelW != tr.l(k, i).LevelW {
				return false
			}
		}
	}
	return true
}

// limitW is the lowest limit on import in force at k, zero for none.
func (tr *trace) limitW(k int) float64 {
	lim := tr.importLimit
	if c := tr.s[k].CapW; c > 0 && (lim == 0 || c < lim) {
		lim = c
	}
	return lim
}

func (tr *trace) sumLevels(k int) float64 { return tr.l(k, 0).LevelW + tr.l(k, 1).LevelW }

// held is whether a limit holds load i at k, by its binding or its words.
func (tr *trace) limitBound(k, i int) bool {
	switch tr.l(k, i).Binding {
	case "import-cap", "import-cut", "site-hard-limit", "device-protection", "lost-link", "unavailable", "not-commissioned":
		return true
	}
	return false
}

// protected is whether load i is an on/off load inside a minimum on or off time
// at k, judged from the record. A load off since the run began is held its
// minimum off time from when it was first seen stopped
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
func (tr *trace) protected(k, i int) bool {
	if !tr.c.onoff(i) {
		return false
	}
	on := tr.l(k, i).LevelW > 0
	if on && !tr.c.onoff(i) {
		return false
	}
	want := tr.p[i].MinOff
	if on {
		want = tr.p[i].MinOn
	}
	for j := k - 1; j >= 0 && tr.s[k].At-tr.s[j].At < want; j-- {
		if (tr.l(j, i).LevelW > 0) != on {
			return true
		}
	}
	// Off in every sample back to the start of the record.
	return !on && tr.s[k].At <= want+settle && !slices.ContainsFunc(tr.s[:k], func(x rs.Sample) bool { return x.Loads[i].LevelW > 0 })
}

// found is what a check saw of one run: the samples where its condition arose
// and the departures.
type found struct {
	arose []int
	bad   []string
}

// each judges every sample where applies holds.
func (tr *trace) each(judge func(k int) (applies bool, bad string)) found {
	var f found
	for k := range tr.s {
		ok, bad := judge(k)
		if !ok {
			continue
		}
		f.arose = append(f.arose, k)
		if bad != "" && len(f.bad) < 3 {
			f.bad = append(f.bad, fmt.Sprintf("at %v: %s (%s)", tr.s[k].At, bad, tr.describe(k)))
		}
	}
	return f
}

// persists judges a departure that is one only once it has held for grace:
// judge says whether the condition applies and whether the run departs.
func (tr *trace) persists(grace time.Duration, judge func(k int) (applies bool, bad string)) found {
	var f found
	run, said := 0, false
	for k := range tr.s {
		ok, bad := judge(k)
		if ok {
			f.arose = append(f.arose, k)
		}
		if !ok || bad == "" {
			run, said = 0, false
			continue
		}
		run++
		if time.Duration(run)*time.Second > grace && !said && len(f.bad) < 3 {
			said = true
			f.bad = append(f.bad, fmt.Sprintf("at %v, for over %v: %s (%s)", tr.s[k].At, grace, bad, tr.describe(k)))
		}
	}
	return f
}

// describe is the sample in words, for a failure.
func (tr *trace) describe(k int) string {
	s := tr.s[k]
	out := fmt.Sprintf("surplus %.0f grid %.0f/%.0f cap %.0f", s.SurplusW, s.GridNowW, s.GridW, s.CapW)
	for i, l := range s.Loads {
		out += fmt.Sprintf("; load%d level %.0f draw %.0f %s forced %v urgent %v avail %v", i, l.LevelW, l.DrawW, l.Binding, l.ForcedHeld, l.Urgent, l.Available)
	}
	return out
}
