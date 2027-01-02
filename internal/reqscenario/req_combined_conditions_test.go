package reqscenario_test

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// forbidden lists each limit, demand or event a combination names that cannot
// take effect while the others are in force, with the rule that forbids it.
// A listed case never counts as holding.
func forbidden(c combo, element string) string {
	onForced := c.forcedOn >= 0 && c.eventOn == c.forcedOn
	switch {
	case c.event == "unavailable" && element == "forced" && onForced,
		c.event == "unavailable" && element == "deadline" && c.deadlineOn == c.eventOn:
		return "an unavailable load draws nothing, so its forced run or deadline demand cannot draw while it is away (DEF-GUARANTEED-DRAW)"
	case c.event == "E6-link" && element == "forced" && onForced:
		return "a lost load is commanded nothing until it is regained, so its forced run cannot draw while it is lost (OBL-SAFETY-001.C7)"
	case c.event == "site-silent" && element == "limit" && c.limit == "H" && c.demand == "D1" && c.pairing == "P1":
		return "with the site measurement stale surplus counts as zero, so surplus-only loads are held at no more than their floors, which fit the hard limit (OBL-SAFETY-001.C12)"
	case c.event == "meter-silent" && element == "limit" && c.limit == "H" && c.pairing == "P2" && c.demand == "D6" && c.eventOn == 0:
		return "a silent load is counted at the last draw measured, which either leaves the on/off load its room, so the limit holds nothing, or leaves it none, so its demand cannot draw while the silence lasts (OBL-SAFETY-001.C8)"
	case c.event == "site-silent" && element == "limit" && c.limit == "I":
		return "with the site measurement stale the import is unknown, so the import limit can hold no load (REQ-RAISE-UNDER-CAP-001.C3, OBL-SAFETY-001.C12)"
	case c.event == "unavailable" && element == "limit" && c.limit == "H" && (c.pairing == "P1" || c.pairing == "P2" && c.eventOn == 0):
		return "with one load away the other at its most is within the site's hard limit, so the limit holds no load (OBL-SAFETY-001.C8)"
	}
	switch element + " " + c.full() {
	case "limit D/P1/I/D1",
		"limit D/P2/I/D1":
		return "surplus-only demands draw no grid under a steady house load, so no import reaches the limit (DEF-DEMAND)"
	}
	return ""
}

// missing lists each condition the combination is named for that its recorded
// run does not hold: the readings, the limit, the shortage, the cap, the demand
// and the change of surplus or of policy. That a limit, a demand or an event
// then acts is judged apart ([trace.tookEffect]).
func (tr *trace) missing() []string {
	c := tr.c
	var out []string
	need := func(held bool, what string) {
		if !held {
			out = append(out, what)
		}
	}
	// some and every range over the samples from the first with one before it.
	some := func(holds func(k int) bool) bool {
		for k := 1; k < len(tr.s); k++ {
			if holds(k) {
				return true
			}
		}
		return false
	}
	every := func(holds func(k int) bool) bool { return !some(func(k int) bool { return !holds(k) }) }
	most := c.maxW(0) + c.maxW(1)
	surplusAt := func(k int) float64 { return tr.s[k].SurplusW }

	switch c.set {
	case "A", "C":
		// The first decisions precede the first readings.
		need(every(func(k int) bool {
			return tr.s[k].At <= settle || tr.s[k].GridFresh && tr.l(k, 0).MeterFresh && tr.l(k, 1).MeterFresh
		}), "fresh readings")
	case "D":
		need(every(func(k int) bool { return surplusAt(k) == surplusAt(0) }), "a steady house load")
		need(every(func(k int) bool { return surplusAt(k) < most }), "surplus below the two loads' sum")
	}
	switch c.limit {
	case "H":
		need(tr.siteLimitW < most, "a site hard limit below the two loads' sum")
	case "I":
		need(tr.importLimit > 0 && tr.importLimit < most, "a site import limit below the two loads' sum")
	case "":
		if c.set == "C" {
			bound := func(k, i int) bool {
				b := tr.l(k, i).Binding
				return b == "site-hard-limit" || b == "import-cap"
			}
			need(tr.siteLimitW >= most && every(func(k int) bool {
				return tr.limitW(k) == 0 && !bound(k, 0) && !bound(k, 1)
			}), "no limit")
		}
	}
	// A late deadline is the one demand an event adds to surplus-only ones.
	if c.demand == "D1" && c.event != "E7-late" {
		need(every(func(k int) bool {
			return !tr.forced(k, 0) && !tr.forced(k, 1) && !tr.l(k, 0).Urgent && !tr.l(k, 1).Urgent
		}),
			"surplus-only demands on both")
	}
	switch c.event {
	case "E1-cap":
		need(some(func(k int) bool {
			return tr.s[k].CapW > 0 && tr.s[k].CapW < tr.importLimit && surplusAt(k) < 0
		}), "a cap below the import limit with a house load")
	case "E2-surplus":
		fell := func(k int) bool { return surplusAt(k) < surplusAt(k-1) }
		need(some(fell) && some(func(k int) bool { return surplusAt(k) > surplusAt(k-1) }), "surplus falling and rising")
		start := int(tr.p[0].StartTime / time.Second)
		need(some(func(k int) bool {
			for j := k + 1; fell(k) && j < min(k+start, len(tr.s)); j++ {
				if surplusAt(j) >= surplusAt(k-1) {
					return true
				}
			}
			return false
		}), "a change shorter than the start time")
		need(some(func(k int) bool { return fell(k) && surplusAt(k) < tr.p[0].FloorW }), "a fall below the higher load's floor")
		need(some(func(k int) bool {
			left := surplusAt(k) - c.maxW(0)
			return left > 0 && left < tr.p[1].FloorW
		}), "room below a floor")
		need(some(func(k int) bool {
			export := surplusAt(k) - tr.l(k-1, 0).DrawW - tr.l(k-1, 1).DrawW
			return surplusAt(k) != surplusAt(k-1) && export > 0 && export <= tr.p[0].ExportMarginW
		}), "a change leaving export within the margin")
	case "E7-late":
		// After its latest start, as the run shows it when first seen.
		i, due := tr.occurrence()
		k := slices.IndexFunc(tr.s, func(s rs.Sample) bool { return s.Loads[i].HasTarget && s.Loads[i].Deadline == due })
		need(k >= 0 && tr.l(k, i).LatestStart != 0 && tr.l(k, i).LatestStart <= tr.s[k].At,
			"a deadline demand arriving after its latest start")
	case "E8-policy":
		if strings.HasSuffix(c.sub, "cap") && !c.withoutChange {
			need(every(func(k int) bool { return tr.s[k].At > 20*minute || tr.s[k].CapW == 0 }) &&
				some(func(k int) bool {
					return tr.s[k].CapW == c.capW() && (tr.importLimit == 0 || tr.s[k].CapW < tr.importLimit)
				}), "a cap set during the run")
		}
	}
	return out
}

// elements are the limit, demands and event the combination names.
func (c combo) elements() []string {
	var out []string
	if c.limit != "" || c.event == "E1-cap" {
		out = append(out, "limit")
	}
	if c.forcedOn >= 0 {
		out = append(out, "forced")
	}
	if c.deadlineOn >= 0 {
		out = append(out, "deadline")
	}
	// Only D1 names surplus-only demands.
	if c.demand == "D1" {
		out = append(out, "surplus-only")
	}
	if c.event != "" {
		out = append(out, "event")
	}
	return out
}

// tookEffect is whether the recorded run shows the element taking effect
// while every other limit, demand and event named for it is in force.
func (tr *trace) tookEffect(element string) bool {
	need := 1
	// A change of surplus takes effect where decisions change twice.
	if element == "event" && tr.c.event == "E2-surplus" && tr.c.demand != "D6" {
		need = 2
	}
	// An element listed as forbidden cannot be in force beside the others.
	var others []string
	for _, o := range tr.c.elements() {
		if forbidden(tr.c, o) == "" {
			others = append(others, o)
		}
	}
	// A change of surplus is answered over the following decisions, so the
	// others may be in force at any of them.
	window := 0
	if element == "event" && tr.c.event == "E2-surplus" {
		window = 180
	}
	all := func(k int) bool {
		if !tr.inForce(k, element) {
			return false
		}
		for _, o := range others {
			if !tr.inForce(k, o) {
				return false
			}
		}
		return true
	}
	n := 0
	for k := 1; k < len(tr.s) && n < need; k++ {
		if !tr.effect(k, element) {
			continue
		}
		for j := k; j <= min(k+window, len(tr.s)-1); j++ {
			if all(j) {
				n++
				break
			}
		}
	}
	return n >= need && (element != "event" || tr.returned())
}

// returned is whether, for an event that takes a load away, the load is seen
// commanded again after it was away.
func (tr *trace) returned() bool {
	if tr.c.event != "unavailable" && tr.c.event != "E6-link" {
		return true
	}
	away := false
	for k := range tr.s {
		l := tr.l(k, tr.c.eventOn)
		switch {
		case l.Lost || !l.Available:
			away = true
		// Commanded again, or, where the site's hard limit leaves it no
		// room, told so: the decisions have it back.
		case away && (l.LevelW > 0 || l.Binding == "site-hard-limit"):
			return true
		}
	}
	return false
}

// heldByLimit is whether the limit the combination names binds load i at k.
func (tr *trace) heldByLimit(k, i int) bool {
	switch tr.l(k, i).Binding {
	case "site-hard-limit":
		return tr.c.limit == "H"
	case "import-cap":
		return tr.c.limit == "I" || tr.c.event == "E1-cap"
	}
	return false
}

// inForce is whether the element holds at k, whether or not it is acting.
func (tr *trace) inForce(k int, element string) bool {
	c := tr.c
	switch element {
	case "forced":
		return tr.forced(k, c.forcedOn) && tr.l(k, c.forcedOn).Available
	case "deadline":
		return tr.urgent(k, c.deadlineOn) && tr.l(k, c.deadlineOn).Available
	case "surplus-only":
		return tr.surplusOnly(k, 0) || tr.surplusOnly(k, 1)
	case "limit":
		// A configured limit is always in force; its effect, holding a load,
		// has to come while the others are.
		return c.event != "E1-cap" || tr.s[k].CapW > 0
	}
	at, i := tr.s[k].At, c.eventOn
	switch c.event {
	case "site-silent":
		return !tr.s[k].GridFresh
	case "meter-silent":
		return at > 20*minute && !tr.l(k, i).MeterFresh
	case "unavailable":
		// Away, and what it was counted at let go: a response time on.
		return !tr.l(k, i).Available && k >= 30 && !tr.l(k-30, i).Available
	case "E1-cap":
		return tr.s[k].CapW > 0
	case "E2-surplus":
		return at > 12*minute
	case "E3-own-choice":
		return at > 20*minute && tr.l(k, i).DrawW > tr.l(k, i).LevelW+tr.p[i].ToleranceW
	case "E4-less":
		// Under-drawing within the last response time: a cut to below what
		// the load can take leaves it drawing as asked.
		return at > 8*minute && at < 45*minute && tr.drewLess(k, i)
	case "E5-register":
		return at > 10*minute
	case "E6-link":
		return tr.l(k, i).Lost
	case "E7-late":
		return at > 20*minute && tr.l(k, i).Urgent
	case "E8-policy":
		return at > 20*minute
	}
	return false
}

// effect is whether the element is seen acting at k, from the readings and
// decisions of the run.
func (tr *trace) effect(k int, element string) bool {
	c := tr.c
	drawing := func(i int) bool { return tr.l(k, i).LevelW > 0 }
	switch element {
	case "forced":
		return tr.forced(k, c.forcedOn) && drawing(c.forcedOn)
	case "deadline":
		return tr.urgent(k, c.deadlineOn) && drawing(c.deadlineOn)
	case "surplus-only":
		for i := range 2 {
			// Drawing, or just turned off.
			if tr.surplusOnly(k, i) && (drawing(i) || tr.l(k-1, i).LevelW > 0) {
				return true
			}
		}
		return false
	case "limit":
		// A stale site reading names itself as what holds the loads; levels
		// kept up to the hard limit, one below its most, show it holding.
		if c.limit == "H" && c.event == "site-silent" && !tr.s[k].GridFresh {
			j := k
			for j > 0 && !tr.s[j].GridFresh {
				j--
			}
			for i := range 2 {
				if tr.heldByLimit(j, i) && tr.l(k, i).LevelW == tr.l(j, i).LevelW && tr.l(k, i).LevelW < c.maxW(i) {
					return true
				}
			}
		}
		return tr.heldByLimit(k, 0) || tr.heldByLimit(k, 1)
	}
	i := c.eventOn
	switch c.event {
	case "site-silent":
		return !tr.s[k].GridFresh && tr.sumLevels(k-1) > 0
	case "E2-surplus":
		// With both loads on guaranteed draw, taken whatever the surplus
		// (DEF-GUARANTEED-DRAW), a change of surplus is meant to alter little:
		// it takes effect by reaching the decisions.
		if c.demand == "D6" {
			return tr.s[k].At > 12*minute && tr.s[k].GridW != tr.s[k-1].GridW
		}
		if tr.s[k].SurplusW == tr.s[k-1].SurplusW {
			return false
		}
		for j := k; j < min(k+180, len(tr.s)-1); j++ {
			if tr.l(j, 0).LevelW != tr.l(k-1, 0).LevelW || tr.l(j, 1).LevelW != tr.l(k-1, 1).LevelW {
				return true
			}
		}
		return false
	case "E1-cap":
		return tr.s[k].CapW > 0 && tr.s[k].GridNowW-tr.l(k, 0).DrawW-tr.l(k, 1).DrawW > 0
	case "E5-register":
		// The slower register yields less than the load draws, which is what
		// the decisions count towards the target; where the latest start has
		// passed or the load has not run, it cannot move earlier.
		d := c.deadlineOn
		const w = 300
		if k < w || tr.s[k-w].At < 10*minute {
			return false
		}
		drawn := 0.0
		for j := k - w + 1; j <= k; j++ {
			drawn += tr.l(j, d).DrawW / 3600
		}
		counted := tr.l(k, d).DeliveredWh - tr.l(k-w, d).DeliveredWh
		return drawn > 100 && counted > 0 && counted < 0.7*drawn
	case "E7-late":
		return tr.inForce(k, element) && drawing(i)
	case "E8-policy":
		// The change reached the decisions: they differ from those of the same
		// run without it. A change of order beside a forced run is meant to
		// alter nothing while it lasts, as a forced run takes room before any
		// rank (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME): that the
		// decisions differ once it has ended shows the change reached them.
		if tr.s[k].At <= 20*minute {
			return false
		}
		if c.demand == "D2" && strings.HasSuffix(c.sub, "order") {
			for j := k; j < len(tr.s); j++ {
				if tr.differs(j) {
					return true
				}
			}
			return false
		}
		return tr.differs(k)
	}
	return tr.inForce(k, element)
}

// differs is whether a load's level or binding at k differs from the run
// without the change of policy.
func (tr *trace) differs(k int) bool {
	for i := range 2 {
		a, b := tr.l(k, i), tr.unchanged.l(k, i)
		if a.LevelW != b.LevelW || a.Binding != b.Binding {
			return true
		}
	}
	return false
}

// matrixRun is what the runs of the matrix showed.
type matrixRun struct {
	mu        sync.Mutex
	exercised map[string]map[string]bool
	arose     map[string]int
}

// judgeCombo records one sub-case and judges every check over it.
func (m *matrixRun) judgeCombo(t *testing.T, c combo, all []check) {
	t.Helper()
	tr := record(t, c)
	for _, what := range tr.missing() {
		t.Errorf("the run does not hold %s, which the combination is named for", what)
	}
	listed := false
	for _, e := range c.elements() {
		listed = listed || forbidden(c, e) != ""
		took, why := tr.tookEffect(e), forbidden(c, e)
		switch {
		case !took && why == "":
			t.Errorf("the %s the combination names never takes effect and no rule that forbids it is listed", e)
		case took && why != "":
			t.Errorf("the %s takes effect though listed as forbidden: %s", e, why)
		case why != "":
			t.Logf("forbidden: %s: %s", e, why)
		}
	}
	for _, ch := range all {
		f := ch.judge(tr)
		for _, b := range f.bad {
			t.Errorf("%s: %s", ch.id, b)
		}
		// A case with a part listed as forbidden counts towards nothing.
		if len(f.arose) > 0 && !listed {
			m.mu.Lock()
			if m.exercised[ch.id] == nil {
				m.exercised[ch.id] = map[string]bool{}
			}
			m.exercised[ch.id][c.name()] = true
			m.arose[ch.id] += len(f.arose)
			m.mu.Unlock()
		}
	}
}

// OBL-OBJECTIVE-001.C5, OBL-SAFETY-001.C8, OBL-SAFETY-001.C9,
// OBL-SAFETY-001.C15, REQ-CAP-REDUCTION-001.C2, REQ-LIMITED-FORCED-RUN-001.C1,
// JRN-OVERRIDE-001.C1 and the other criteria of the checks: two loads under a
// site limit, with their demands and one event together, judged at every
// second of every named combination. Each criterion must arise in at least one
// combination, or it is not exercised and the test fails.
func TestCombinedConditions(t *testing.T) {
	if testing.Short() {
		t.Skip("the whole matrix is slow (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY)")
	}
	all := checks()
	m := &matrixRun{exercised: map[string]map[string]bool{}, arose: map[string]int{}}
	cases := matrix()
	names := map[string]bool{}
	for _, c := range cases {
		names[c.name()] = true
	}
	if len(names) != 148 {
		t.Fatalf("the matrix holds %d combinations, want 148", len(names))
	}
	for _, c := range cases {
		t.Run(c.full(), func(t *testing.T) { m.judgeCombo(t, c, all) })
	}
	said := map[string]bool{}
	for _, ch := range all {
		if said[ch.id] {
			continue
		}
		said[ch.id] = true
		var where []string
		for n := range m.exercised[ch.id] {
			where = append(where, n)
		}
		slices.Sort(where)
		if len(where) == 0 {
			t.Errorf("%s: not exercised", ch.id)
			continue
		}
		un := ch.unproduced
		if un == "" {
			un = "none"
		}
		t.Logf("%s: arose in %d samples of %d combinations: %s; not produced: %s", ch.id, m.arose[ch.id], len(where), strings.Join(where, " "), un)
	}
}

// fastCombos are the sub-cases that stay in the build's run: between them the
// condition of every check arises. The surplus passing on to a smaller load
// arises only where the higher load is on/off, in E/P3/H/D1/E2-surplus.
func fastCombos() []string {
	return []string{
		"B/P1/H/D6/site-silent/forced-higher", "E/P1/H/D1/E3-own-choice/on-higher", "A/P4/H/D2",
		"B/P2/H/D6/meter-silent/forced-lower,on-higher", "E/P1/D2/E1-cap", "E/P1/D3/E1-cap", "E/P1/D4/E1-cap", "E/P1/H/D4/E5-register",
		"E/P1/H/D1/E6-link/on-higher", "E/P1/H/D1/E7-late/on-higher", "E/P3/H/D1/E2-surplus", "E/P1/H/D1/E8-policy/order",
		"E/P2/I/D1/E2-surplus", "E/P1/I/D2/E4-less/on-higher", "A/P1/H/D4",
		// A deadline missed.
		"E/P1/I/D1/E7-late/on-higher",
	}
}

func pick(names []string) []combo {
	var out []combo
	for _, c := range matrix() {
		if slices.Contains(names, c.full()) {
			out = append(out, c)
		}
	}
	return out
}

// Each check, fed a run altered to break its criterion, fails; and the
// combinations kept in the build pass every check
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).
func TestCombinedConditionsChecksFailABrokenRun(t *testing.T) {
	runs := map[string]*trace{}
	var traces []*trace
	for _, c := range pick(fastCombos()) {
		tr := record(t, c)
		for _, what := range tr.missing() {
			t.Errorf("%s: the run does not hold %s", c.full(), what)
		}
		runs[c.full()] = tr
		traces = append(traces, tr)
	}
	if len(traces) != len(fastCombos()) {
		t.Fatalf("%d of the %d combinations kept in the build are in the matrix", len(traces), len(fastCombos()))
	}
	for _, ch := range checks() {
		t.Run(ch.id, func(t *testing.T) {
			tried := 0
			for _, tr := range traces {
				f := ch.judge(tr)
				for _, b := range f.bad {
					t.Errorf("%s: %s", tr.c.full(), b)
				}
				if len(f.arose) == 0 {
					continue
				}
				tried++
				for n, spoil := range append([]func(*trace, int){ch.spoil}, ch.also...) {
					caught := false
					for _, at := range []int{len(f.arose) / 2, 0, len(f.arose) - 1, len(f.arose) / 4} {
						broken := tr.clone()
						spoil(broken, f.arose[at])
						if caught = len(ch.judge(broken).bad) > 0; caught {
							break
						}
					}
					if !caught {
						t.Errorf("%s: the check passes a run altered to break the criterion in way %d", tr.c.full(), n)
					}
				}
			}
			if tried == 0 {
				t.Fatalf("the condition arises in no combination kept in the build")
			}
		})
	}
}

// A forced run drawing less than it is offered is excused only what its draw
// and the headroom account for (DEC-PREDECESSOR-DIVERGENCES,
// underdraw-headroom-in-forced-run), and an event that takes a load away has
// taken effect only once the load is commanded again.
func TestCombinedConditionsExcusesAreAmounts(t *testing.T) {
	c := pick([]string{"A/P4/H/D2"})[0]
	tr := record(t, c)
	short := func(level, fit float64) string { return "short" }
	p := tr.p[c.forcedOn]
	// Just under the whole steps in the draw and the headroom, and on them.
	for _, x := range []struct {
		level float64
		fail  bool
	}{{19*p.StepW - 5, true}, {19 * p.StepW, false}} {
		broken := tr.clone()
		for k := range broken.s {
			l := &broken.s[k].Loads[c.forcedOn]
			if broken.forced(k, c.forcedOn) {
				l.LevelW, l.DrawW = x.level, 19*p.StepW-p.HeadroomW
			}
		}
		if got := len(broken.forcedFits(short).bad) > 0; got != x.fail {
			t.Errorf("offered %v W: failed %v, want %v", x.level, got, x.fail)
		}
	}

	away := pick([]string{"E/P1/H/D1/E6-link/on-higher"})[0]
	run := record(t, away)
	if !run.returned() {
		t.Error("the run's restored link is not seen")
	}
	lost := false
	for k := range run.s {
		l := &run.s[k].Loads[away.eventOn]
		if lost = lost || l.Lost; lost {
			l.Lost = true
		}
	}
	if run.returned() {
		t.Error("a link never restored passes as returned")
	}
}
