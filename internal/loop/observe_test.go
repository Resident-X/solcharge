package loop_test

import (
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// stuckBroker is a home-automation link that never answers: every publish waits
// until the test ends.
type stuckBroker struct {
	mu      sync.Mutex
	release chan struct{}
	calls   int
}

func (b *stuckBroker) Publish(string, []byte, bool, time.Duration) error {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	<-b.release
	return nil
}

func (b *stuckBroker) called() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

// OBL-SAFETY-001.C11, REQ-DECISION-TIMING-001.C1: with the home-automation link
// blocked, the control loop decides on each measurement at once and on its timer
// as before: the same decisions, at the same times, as with no home-automation
// view at all, and no stall is reported, however long the publisher is stuck.
func TestBlockedHomeAutomationLinkNeverHoldsUpADecision(t *testing.T) {
	run := func(withView bool) (times []time.Time, lines []string, stuck int) {
		var stuckLink *stuckBroker
		var pub *ha.Publisher
		r := newRigAt(t, t0, fixture, load.Passes{"car": true}, nil, func(o *loop.Options) {
			if !withView {
				return
			}
			stuckLink = &stuckBroker{release: make(chan struct{})}
			pub = ha.New(ha.Options{Clock: o.Clock, Names: config.HomeAutomation{BaseTopic: "solcharge", DiscoveryPrefix: "homeassistant", NodeID: "solcharge"},
				Interval: bound, Wait: time.Second})
			pub.Attach(stuckLink)
			o.Observe = pub.Observe
		})
		if withView {
			t.Cleanup(func() { close(stuckLink.release); pub.Close() })
		}
		r.site.SetHouse(simsite.Constant(500))
		r.site.SetSolar(simsite.Constant(4000))
		r.loop.Start()
		for i := 0; i < 60; i++ {
			r.clock.Advance(10 * time.Second)
			r.measure()
		}
		for _, d := range r.rec.decisions() {
			times = append(times, d.at)
		}
		if withView {
			deadline := time.Now().Add(5 * time.Second)
			for stuckLink.called() == 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			stuck = stuckLink.called()
		}
		return times, r.lines(), stuck
	}
	want, _, _ := run(false)
	got, lines, stuck := run(true)
	if stuck == 0 {
		t.Fatal("the publisher never tried the blocked link, so nothing was proved")
	}
	if len(lines) != 0 {
		t.Errorf("a stall was reported with the home-automation link blocked: %q", lines)
	}
	if len(got) != len(want) {
		t.Fatalf("%d decisions with the link blocked, %d without", len(got), len(want))
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Fatalf("decision %d was taken at %s with the link blocked, %s without", i, got[i].Sub(t0), want[i].Sub(t0))
		}
	}
}

// REQ-HA-SITE-VIEW-001.C1, REQ-HA-UNAVAILABLE-001.C2: every decision is handed
// to the observer with its time, the site's measurements as the site source gave
// them and as the decision used them, and each load's draw, link and lost
// condition: a load that stops reporting is observed lost once the loss bound
// has passed, from the decision's own condition.
func TestEveryDecisionIsObserved(t *testing.T) {
	var mu sync.Mutex
	var seen []loop.Observation
	r := newRigAt(t, t0, fixture, load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.Observe = func(ob loop.Observation) {
			mu.Lock()
			defer mu.Unlock()
			seen = append(seen, ob)
		}
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	r.car.Report()
	r.clock.Advance(10 * time.Second)
	r.measure()
	r.clock.Advance(time.Second)
	mu.Lock()
	defer mu.Unlock()
	ds := r.rec.decisions()
	if len(seen) != len(ds) || len(seen) < 3 {
		t.Fatalf("%d observations for %d decisions", len(seen), len(ds))
	}
	last, d := seen[len(seen)-1], ds[len(ds)-1]
	if !last.At.Equal(d.at) || last.Control.Grid != d.in.Site.Grid || last.Real.Grid != d.in.Site.Grid || last.Cfg.Grid.MaxAge != 50*time.Second {
		t.Errorf("the observation %+v does not carry the decision %+v", last, d)
	}
	if len(last.Loads) != 1 || last.Loads[0].Name != "car" || last.Loads[0].Lost || !last.Loads[0].Linked || last.Loads[0].Bounds.MaxAge != 25*time.Second {
		t.Errorf("the observed load is %+v", last.Loads)
	}
	// Silence: the loss bound passes with no report.
	mu.Unlock()
	r.car.Silence()
	r.clock.Advance(3 * time.Minute)
	mu.Lock()
	if l := seen[len(seen)-1].Loads[0]; !l.Lost {
		t.Errorf("a load silent for 3 minutes is observed %+v, want lost", l)
	}
}
