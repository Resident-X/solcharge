package main

import (
	"strings"
	"testing"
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
		entered := r.entered
		r.hold.Store(&hold)
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.publish()
		}()
		// The hold signals its entry: the wait is on the event, not on time.
		<-entered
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

// PER-MAINTAINER-001.C2: a message published to the artefact and not yet
// handed to it leaves the rig not quiet, and the settle returns once it
// arrives. Near-miss: a message the artefact's links take, counted as published
// and not arrived, names the count. Boundary: the arrival makes the rig quiet at
// once. A topic no link takes counts nothing and cannot hold the rig.
func TestAMessagePublishedButNotYetArrivedIsRefusedAsNotSettled(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		r := w.r
		r.pubOn = true
		r.advance(2 * r.step)
		if n := r.unquiet(); len(n) != 0 {
			t.Fatalf("the rig is not quiet at the start: %v", n)
		}
		if r.subs.copies("site/grid") == 0 || r.subs.copies("no/such/topic") != 0 {
			t.Fatalf("the subscribed filters do not take site/grid only: %d, %d", r.subs.copies("site/grid"), r.subs.copies("no/such/topic"))
		}
		// An unsubscribed topic counts nothing.
		r.send("no/such/topic", []byte("x"))
		if n := r.unquiet(); len(n) != 0 {
			t.Fatalf("a message no link takes left the rig not quiet: %v", n)
		}
		// A message counted as published whose arrival is still to come.
		hold := make(chan struct{})
		entered := r.entered
		r.hold.Store(&hold)
		r.subs.owe("site/grid", []byte(`{"power": 0}`), 1)
		if n := strings.Join(r.unquiet(), "; "); !strings.Contains(n, "have not been handed") {
			t.Errorf("the rig is quiet while a published message has not arrived: %q", n)
		}
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			r.settle()
		}()
		// Arrival: the artefact is handed a copy of what was counted, and the
		// settle waits for it to be handled too.
		r.b.Publish(t, "site/grid", []byte(`{"power": 0}`), false)
		<-entered
		select {
		case <-settled:
			t.Error("the settle returned while the arrived message was still held in hand")
		default:
		}
		close(hold)
		r.hold.Store(nil)
		<-settled
		if n := r.unquiet(); len(n) != 0 {
			t.Errorf("the rig is not quiet once the message arrived and was handled: %v", n)
		}
	})
}
