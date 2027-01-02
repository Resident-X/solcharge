package reqscenario_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

// forbidden lists each limit, demand or event a combination names that cannot
// take effect while the others are in force, with the rule that forbids it.
// A listed case never counts as holding.
func forbidden(c combo, element string) string {
	switch element + " " + c.full() {
	case "limit D/P1/I/D1",
		"limit D/P2/I/D1":
		return "surplus-only demands draw no grid under a steady house load, so no import reaches the limit (DEF-DEMAND)"
	case "limit B/P1/I/D1/site-silent",
		"limit B/P1/I/D1/meter-silent/on-higher",
		"limit E/P1/I/D1/E3-own-choice/on-higher",
		"limit E/P1/I/D1/E3-own-choice/on-lower",
		"limit E/P1/I/D1/E4-less/on-higher":
		return "surplus-only demands have no guaranteed draw, so no load here draws the import the limit would hold (DEF-DEMAND, DEF-GUARANTEED-DRAW)"
	case "event E/P2/H/D1/E4-less/on-lower",
		"event E/P2/H/D2/E4-less/on-lower":
		return "the higher load is given the room under the site's hard limit first, by its rank or as a forced run, so the lower on/off load is never on while it would draw less (OBL-SAFETY-001.C8, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME)"
	}
	return ""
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
	out = append(out, "surplus-only")
	if c.event != "" {
		out = append(out, "event")
	}
	return out
}

// tookEffect is whether the recorded run shows the element taking effect.
func (tr *trace) tookEffect(element string) bool {
	c := tr.c
	seen := func(at func(k int) bool) bool {
		for k := 1; k < len(tr.s); k++ {
			if at(k) {
				return true
			}
		}
		return false
	}
	drawing := func(k, i int) bool { return tr.l(k, i).LevelW > 0 }
	switch element {
	case "forced":
		return seen(func(k int) bool { return tr.forced(k, c.forcedOn) && drawing(k, c.forcedOn) })
	case "deadline":
		return seen(func(k int) bool { return tr.urgent(k, c.deadlineOn) && drawing(k, c.deadlineOn) })
	case "surplus-only":
		return seen(func(k int) bool {
			return tr.surplusOnly(k, 0) && drawing(k, 0) || tr.surplusOnly(k, 1) && drawing(k, 1)
		})
	case "limit":
		return seen(func(k int) bool {
			for i := range 2 {
				switch b := tr.l(k, i).Binding; {
				case c.limit == "H" && b == "site-hard-limit":
					return true
				case (c.limit == "I" || c.event == "E1-cap") && b == "import-cap":
					return true
				}
			}
			return false
		})
	}
	from := func(at func(k int) bool) bool {
		return seen(func(k int) bool { return tr.s[k].At > 0 && at(k) })
	}
	i := c.eventOn
	switch c.event {
	case "site-silent":
		return from(func(k int) bool { return !tr.s[k].GridFresh && tr.sumLevels(k-1) > 0 })
	case "meter-silent":
		return from(func(k int) bool { return tr.s[k].At > 20*minute && !tr.l(k, i).MeterFresh })
	case "unavailable":
		return from(func(k int) bool { return !tr.l(k, i).Available })
	case "E1-cap":
		return from(func(k int) bool { return tr.s[k].CapW > 0 && tr.s[k].GridNowW-tr.l(k, 0).DrawW-tr.l(k, 1).DrawW > 0 })
	case "E2-surplus":
		// With both loads on guaranteed draw, taken whatever the surplus
		// (DEF-GUARANTEED-DRAW), a change of surplus is meant to alter little:
		// it takes effect by reaching the decisions.
		if c.demand == "D6" {
			return from(func(k int) bool {
				return tr.s[k].At > 12*minute && tr.s[k].GridW != tr.s[k-1].GridW
			})
		}
		changed := 0
		for k := 1; k < len(tr.s); k++ {
			if tr.s[k].SurplusW != tr.s[k-1].SurplusW {
				for j := k; j < min(k+180, len(tr.s)-1); j++ {
					if tr.l(j, 0).LevelW != tr.l(k-1, 0).LevelW || tr.l(j, 1).LevelW != tr.l(k-1, 1).LevelW {
						changed++
						break
					}
				}
			}
		}
		return changed >= 2
	case "E3-own-choice":
		return from(func(k int) bool {
			return tr.l(k, i).DrawW > tr.l(k, i).LevelW+tr.p[i].ToleranceW && tr.s[k].At > 21*minute
		})
	case "E4-less":
		return from(func(k int) bool {
			return tr.l(k, i).DrawW < tr.l(k, i).LevelW-tr.p[i].ToleranceW && tr.s[k].At > 9*minute && tr.s[k].At < 45*minute
		})
	case "E5-register":
		// The slower register yields less than the load draws, which is what
		// the decisions count towards the target; where the latest start has
		// passed or the load has not run, it cannot move earlier.
		d := c.deadlineOn
		const w = 300
		return from(func(k int) bool {
			if k < w || tr.s[k-w].At < 10*minute {
				return false
			}
			drawn := 0.0
			for j := k - w + 1; j <= k; j++ {
				drawn += tr.l(j, d).DrawW / 3600
			}
			counted := tr.l(k, d).DeliveredWh - tr.l(k-w, d).DeliveredWh
			return drawn > 100 && counted > 0 && counted < 0.7*drawn
		})
	case "E6-link":
		return from(func(k int) bool { return tr.l(k, i).Lost })
	case "E7-late":
		return from(func(k int) bool { return tr.s[k].At > 20*minute && tr.l(k, i).Urgent && drawing(k, i) })
	case "E8-policy":
		if strings.HasSuffix(c.sub, "cap") {
			return from(func(k int) bool { return tr.s[k].CapW > 0 })
		}
		// The change of order reached the decisions: the run is judged in the
		// new order, shown by a level differing after it.
		return from(func(k int) bool {
			return tr.s[k].At > 20*minute && (tr.l(k, 0).LevelW != tr.l(20*60-1, 0).LevelW || tr.l(k, 1).LevelW != tr.l(20*60-1, 1).LevelW)
		})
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
	for _, e := range c.elements() {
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
		if len(f.arose) > 0 {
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
	for _, ch := range all {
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
		t.Log(fmt.Sprintf("%s: arose in %d samples of %d combinations: %s; not produced: %s", ch.id, m.arose[ch.id], len(where), strings.Join(where, " "), un))
	}
}

// fastCombos are the sub-cases that stay in the build's run: between them the
// condition of every check arises. The surplus passing on to a smaller load
// arises only where the higher load is on/off, in E/P3/H/D1/E2-surplus.
func fastCombos() []string {
	return []string{
		"B/P1/H/D6/site-silent/forced-higher", "E/P1/H/D1/E3-own-choice/on-higher", "A/P4/H/D2",
		"B/P2/H/D6/meter-silent/forced-lower,on-higher", "E/P1/D2/E1-cap", "E/P1/D3/E1-cap", "E/P1/D4/E1-cap", "E/P1/H/D4/E5-register",
		"E/P1/H/D1/E6-link/on-higher", "E/P1/H/D1/E7-late/on-higher", "E/P3/H/D1/E2-surplus",
		"E/P2/I/D1/E2-surplus", "E/P1/I/D2/E4-less/on-higher", "A/P1/H/D4",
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
				caught := false
				for _, at := range []int{len(f.arose) / 2, 0, len(f.arose) - 1, len(f.arose) / 4} {
					broken := tr.clone()
					ch.spoil(broken, f.arose[at])
					if caught = len(ch.judge(broken).bad) > 0; caught {
						break
					}
				}
				if !caught {
					t.Errorf("%s: the check passes a run altered to break the criterion", tr.c.full())
				}
			}
			if tried == 0 {
				t.Fatalf("the condition arises in no combination kept in the build")
			}
		})
	}
}
