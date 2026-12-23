package loop

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
)

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: nothing counts as sent to a
// load while its link is lost or being established again, a link a
// commissioning check's commands already took into the held state included.
// Near-miss: the same link, and the decision after, count the command in force.
func TestNothingIsSentAcrossALostOrNewLink(t *testing.T) {
	at := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	l := &Loop{links: map[string]time.Time{}, most: map[string]commandable{}, offers: map[string]offer{}}
	held := func(link, lost time.Time) core.State {
		return core.State{Command: core.Level(1400), Link: link, LostSince: lost}
	}
	later := at.Add(time.Minute)
	for _, c := range []struct {
		name string
		link time.Time
		prev core.State
		want float64
	}{
		{"the first link", at, held(at, time.Time{}), 1400},
		{"a lost load", at, held(at, at), 0},
		{"a new link taken into the held state", later, held(later, time.Time{}), 0},
		{"the decision after", later, held(later, time.Time{}), 1400},
		{"a new link not yet taken in", later.Add(time.Minute), held(later, time.Time{}), 0},
		{"no link", time.Time{}, held(later, time.Time{}), 1400},
		// The held state took the newer link before this judged it, so only
		// the link last seen here shows it, across the decision with none.
		{"a new link after none", later.Add(2 * time.Minute), held(later.Add(2*time.Minute), time.Time{}), 0},
	} {
		if got := l.sentTo("car", core.Config{}, core.Inputs{Link: c.link}, c.prev, 1400).W; got != c.want {
			t.Errorf("%s: sent %v W, want %v", c.name, got, c.want)
		}
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a link the held state knew
// and the loop has not seen, as after a restart, is still seen to be new.
func TestANewLinkAgainstTheHeldStateSendsNothing(t *testing.T) {
	l := &Loop{links: map[string]time.Time{}, most: map[string]commandable{}, offers: map[string]offer{}}
	at := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	prev := core.State{Command: core.Level(1400), Link: at}
	if got := l.sentTo("car", core.Config{}, core.Inputs{Link: at.Add(time.Minute)}, prev, 1400).W; got != 0 {
		t.Errorf("sent %v W, want nothing", got)
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: the most the load could be
// commanded to is the one in force when the command was sent, not the one the
// measured voltage gives at the decision that judges it.
func TestTheMostCommandableIsTheSendingDecisions(t *testing.T) {
	l := &Loop{links: map[string]time.Time{}, most: map[string]commandable{}, offers: map[string]offer{}}
	at := func(maxW float64) core.Config {
		var c core.Config
		c.Control.MaxW = maxW
		return c
	}
	for i, c := range []struct{ now, want float64 }{{3680, 3680}, {3700, 3680}, {3660, 3700}} {
		if got := l.sentTo("car", at(c.now), core.Inputs{}, core.State{}, 0).MostW; got != c.want {
			t.Errorf("decision %d: the most was %v W, want %v", i, got, c.want)
		}
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: the step a command is judged
// by is the sending decision's, the coarser of the one configured then and the
// one observed by then, what that decision saw included. The held state given
// to each decision is the one the sending decision left.
func TestTheStepIsTheSendingDecisions(t *testing.T) {
	at := func(stepW float64) core.Config {
		var c core.Config
		c.Control.StepW = stepW
		return c
	}
	type decision struct{ cfg, observed, want float64 }
	for name, seq := range map[string][]decision{
		"observed coarser than configured, from the decision that first saw it": {{230, 0, 230}, {230, 500, 500}},
		"observed a watt coarser":                   {{230, 0, 230}, {230, 231, 231}},
		"observed as configured":                    {{230, 0, 230}, {230, 230, 230}},
		"observed finer than configured":            {{230, 0, 230}, {230, 100, 230}},
		"the configured step falls between two":     {{230, 0, 230}, {115, 0, 230}, {115, 0, 115}},
		"the configured step rises between two":     {{115, 0, 115}, {230, 0, 115}, {230, 0, 230}},
		"the first decision has only its own step":  {{230, 0, 230}},
		"the first decision, a coarser one is held": {{230, 500, 500}},
	} {
		l := &Loop{links: map[string]time.Time{}, most: map[string]commandable{}, offers: map[string]offer{}}
		for i, d := range seq {
			got := l.sentTo("car", at(d.cfg), core.Inputs{}, core.State{StepW: d.observed}, 0).StepW
			if got != d.want {
				t.Errorf("%s: decision %d judged by a step of %v W, want %v", name, i, got, d.want)
			}
		}
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: an offer counts as brought
// down by the underdraw headroom alone only from within a step of the most:
// any other limit that lowers it ends that until it is again commanded within a
// step of the most. Boundary: a change of half a step, as a moving voltage
// makes, is no lowering. A restart starts it unset.
func TestAnOfferBroughtDownByTheHeadroomAloneIsKeptFromDecisionToDecision(t *testing.T) {
	const stepW, mostW = 230.0, 3680.0
	cfg := core.Config{}
	cfg.Control.MaxW, cfg.Control.StepW, cfg.Control.ToleranceW = mostW, stepW, 345
	newLoop := func() *Loop {
		return &Loop{links: map[string]time.Time{}, most: map[string]commandable{}, offers: map[string]offer{}, lastD: map[string]core.Decision{}}
	}
	l := newLoop()
	sent := func(cmdW float64, b core.Binding) bool {
		l.lastD["car"] = core.Decision{Binding: b}
		s := l.sentTo("car", cfg, core.Inputs{}, core.State{Command: core.Level(cmdW)}, cmdW)
		if s.IdleW != 345 {
			t.Fatalf("the draw that counts as none is %v", s.IdleW)
		}
		return s.HeadroomOnly
	}
	for i, c := range []struct {
		name string
		cmdW float64
		b    core.Binding
		want bool
	}{
		{"never at the most", 2300, core.BindingHeadroom, false},
		{"at the most", mostW, core.BindingMaximum, true},
		{"brought down by the headroom", 2990, core.BindingHeadroom, true},
		{"further down by it", 2300, core.BindingHeadroom, true},
		{"held there by another", 2300, core.BindingUnconfirmed, true},
		{"moved by half a step", 2300 - stepW/2, core.BindingUnconfirmed, true},
		{"moved by more than half a step", 2300 - stepW - 1, core.BindingUnconfirmed, false},
		{"lowered by another limit", 1380, core.BindingImportCap, false},
		{"the headroom naming it since", 1380, core.BindingHeadroom, false},
		{"raised again, short of the most", 2300, core.BindingLatest, false},
		{"a step short of the most", mostW - stepW, core.BindingLatest, false},
		{"within a step of the most", mostW - stepW + 1, core.BindingLatest, true},
		{"raised by another, short of the most", 3000, core.BindingLatest, false},
	} {
		if got := sent(c.cmdW, c.b); got != c.want {
			t.Errorf("%d %s: by the headroom alone %v, want %v", i, c.name, got, c.want)
		}
	}
	sent(mostW, core.BindingMaximum)
	l = newLoop()
	if sent(2990, core.BindingHeadroom) {
		t.Error("a restart kept the offer's history")
	}
}
