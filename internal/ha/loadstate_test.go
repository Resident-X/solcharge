package ha_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
)

// seenWhole waits for a topic published in the same round as the one a test has
// just waited for, and returns its payload; reading it unwaited races the publisher.
func seenWhole(t *testing.T, r *rig, topic string) string {
	t.Helper()
	eventually(t, topic+" never published", func() bool { return r.w.get(topic) != "" })
	return r.w.get(topic)
}

func withState(name, state, reason string) loop.LoadView {
	l := up(name)
	l.State, l.Reason = state, reason
	return l
}

// JRN-REVIEW-ENERGY-001.C1: a load's device carries a state and a reason entity, announced
// on its device, showing the latest decision's words; the reason changes at the
// decision where it does.
func TestLoadShowsStateAndReasonAndTheyFollowTheDecision(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, withState("car", "held", "Surplus has not lasted long enough."))
	r.w.expect(t, "solcharge/load/car/state", "held")
	r.w.expect(t, "solcharge/load/car/reason", "Surplus has not lasted long enough.")
	cfg := seenWhole(t, r, "homeassistant/sensor/solcharge_car/state/config")
	for _, want := range []string{`"device_class":"enum"`, "solcharge/load/car/decision/freshness", "solcharge/load/car/availability", `"identifiers":["solcharge_car"]`} {
		if !strings.Contains(cfg, want) {
			t.Errorf("the state announcement lacks %s: %s", want, cfg)
		}
	}
	if c := seenWhole(t, r, "homeassistant/sensor/solcharge_car/reason/config"); !strings.Contains(c, "solcharge/load/car/reason/attributes") {
		t.Errorf("the reason announcement lacks its attributes topic: %s", c)
	}
	r.observe(-3000, 4500, withState("car", "running", "The load is at its full draw."))
	r.w.expect(t, "solcharge/load/car/state", "running")
	r.w.expect(t, "solcharge/load/car/reason", "The load is at its full draw.")
}

// JRN-REVIEW-ENERGY-001.C1: 255 characters are published whole, 256 are cut
// at a word boundary to at most 255 ending with an ellipsis, and the attribute
// always holds the whole reason.
func TestLongReasonIsCutForTheStateAndWholeInTheAttribute(t *testing.T) {
	word := "word "
	build := func(n int) string { return strings.TrimRight(strings.Repeat(word, n/len(word)+1)[:n], "") }
	whole := build(255)
	if got := ha.StateWords(whole); got != whole {
		t.Errorf("255 characters were cut: %q", got)
	}
	long := build(256)
	cut := ha.StateWords(long)
	if n := utf8.RuneCountInString(cut); n > 255 || !strings.HasSuffix(cut, "…") {
		t.Errorf("256 characters came out as %d characters %q", n, cut)
	}
	if strings.Contains(strings.TrimSuffix(cut, "…"), "wor…") || !strings.HasPrefix(long, strings.TrimSuffix(cut, "…")) {
		t.Errorf("the cut is not a prefix at a word boundary: %q", cut)
	}
	if !strings.HasSuffix(strings.TrimSuffix(cut, "…"), "word") {
		t.Errorf("the cut broke a word: %q", cut[len(cut)-12:])
	}
	r := newRig(t)
	r.observe(-3000, 4500, withState("car", "held", long))
	r.w.expect(t, "solcharge/load/car/reason", cut)
	var a map[string]string
	if err := json.Unmarshal([]byte(seenWhole(t, r, "solcharge/load/car/reason/attributes")), &a); err != nil || a["reason"] != long {
		t.Errorf("the attribute does not hold the whole reason: %v %v", err, a)
	}
}

// REQ-HA-UNAVAILABLE-001: state and reason show unavailable for a lost
// load and for a decision older than the bound; one exactly at the bound is fresh.
func TestStateAndReasonUnavailableWhenLostOrDecisionTooOld(t *testing.T) {
	r := newRig(t)
	fresh := "solcharge/load/car/decision/freshness"
	obsAt := func(age time.Duration) {
		in := r.reading(0)
		l := withState("car", "held", "why")
		l.Draw = r.reading(0)
		r.pub.Observe(loop.Observation{At: r.clk.Now().Add(-age), Cfg: siteCfg, Real: siteIn(in), Control: siteIn(in), Loads: []loop.LoadView{l}})
	}
	obsAt(interval)
	r.w.expect(t, fresh, "online")
	obsAt(interval + time.Nanosecond)
	r.w.expect(t, fresh, "offline")
	obsAt(0)
	r.w.expect(t, fresh, "online")
	lost := withState("car", "held", "why")
	lost.Lost = true
	r.observe(0, 0, lost)
	r.w.expect(t, "solcharge/load/car/availability", "offline")
	if c := seenWhole(t, r, "homeassistant/sensor/solcharge_car/reason/config"); !strings.Contains(c, "solcharge/load/car/availability") {
		t.Errorf("the reason does not list the load's availability: %s", c)
	}
}

func siteIn(g site.Reading) site.Inputs { return site.Inputs{Grid: g, PV: g} }

// REQ-HA-UNAVAILABLE-001: with no decision arriving at all, the state and the
// reason go unavailable on the publisher's own clock, by the same timer round
// as every other entity, no later than one tick after the decision passes its
// bound, and come back with the next fresh decision.
func TestStateAndReasonGoUnavailableWithNoFurtherDecision(t *testing.T) {
	r := newRig(t)
	fresh := "solcharge/load/car/decision/freshness"
	r.observe(0, 0, withState("car", "held", "why"))
	r.w.expect(t, fresh, "online")
	r.w.expect(t, "solcharge/load/car/state", "held")
	// A tick at exactly the bound still shows the decision.
	r.clk.Advance(interval)
	r.w.expect(t, fresh, "online")
	// The next tick is past it, with no Observe call: it goes unavailable, on the
	// tick the site's own measurements are judged on.
	r.clk.Advance(interval)
	r.w.expect(t, fresh, "offline")
	r.w.expect(t, siteTopic("real_grid_w")+"/freshness", "online") // inside its own 50 s bound
	if c := seenWhole(t, r, "homeassistant/sensor/solcharge_car/state/config"); !strings.Contains(c, fresh) {
		t.Errorf("the state does not list the decision freshness as its availability: %s", c)
	}
	r.observe(0, 0, withState("car", "running", "go"))
	r.w.expect(t, fresh, "online")
	r.w.expect(t, "solcharge/load/car/state", "running")
}
