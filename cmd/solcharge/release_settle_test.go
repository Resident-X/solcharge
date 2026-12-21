package main

import (
	"strings"
	"testing"
	"time"
)

// PER-MAINTAINER-001.C2: a read of a decision-dependent value is made only once
// the rig has settled, and the settle bites. Near-miss: while the artefact is
// holding a site measurement in hand, so its decision has not run, the rig is
// not quiet and names the count that is not, the measurement is not counted as
// handled. Boundary: the
// step at which the measurement is released it is handled, the decision has run
// and the rig is quiet at once, with nothing counted early.
func TestAReadWhileADecisionIsHeldIsRefusedAsNotSettled(t *testing.T) {
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		r := w.r
		r.pubOn = true
		r.advance(2 * r.step)
		if n := r.unquiet(); len(n) != 0 {
			t.Fatalf("the rig is not quiet before the measurement is held: %v", n)
		}
		before := r.tap.handledN()
		// A card command is handled too, and is not a measurement: counted as
		// one it would let the publish below return before its decision ran.
		c := newCard(w)
		c.previewOnly(policyTopic, `"policy":`+clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", everyDay), clauseDemand("hot", "heater", everyDay)))
		r.settle()
		if got := r.tap.handledN(); got != before {
			t.Fatalf("a card command was counted as a measurement handled: %d, want %d", got, before)
		}
		hold := make(chan struct{})
		r.hold.Store(&hold)
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.publish()
		}()
		for polls := 0; r.inflight.Load() == 0; polls++ {
			if polls > 200000 {
				t.Fatal("the artefact was never handed the measurement")
			}
			time.Sleep(50 * time.Microsecond)
		}
		if r.quiet() {
			t.Error("the rig is quiet while a measurement is held in hand, so its decision has not run")
		}
		if n := strings.Join(r.unquiet(), "; "); !strings.Contains(n, "handling") {
			t.Errorf("the rig's report does not name the message in hand: %q", n)
		}
		select {
		case <-done:
			t.Error("the publish returned before the held measurement was handled")
		default:
		}
		if got := r.tap.handledN(); got != before {
			t.Errorf("the held measurement is counted as handled: %d, want %d", got, before)
		}
		close(hold)
		r.hold.Store(nil)
		<-done
		r.settle()
		if got := r.tap.handledN(); got != before+1 {
			t.Errorf("the released measurement is counted %d times, want once", got-before)
		}
		if n := r.unquiet(); len(n) != 0 {
			t.Errorf("the rig is not quiet once the measurement is released and settled: %v", n)
		}
	})
}
