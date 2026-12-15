package ocpp_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
)

// A charge-point call received counts as busy until its answer is written
// (REQ-DEVICE-SIMULATOR-001.C1).
func TestTrafficHoldsAReceivedCallBusyUntilAnswered(t *testing.T) {
	r := newRig(t)
	r.connect(r.cp)
	release := r.d.HoldWrite() // the answer cannot be written yet
	r.cp.Plug(false)           // a call from the charge point
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, busy, _ := r.d.Traffic(); busy == 1 {
			break
		}
		if time.Now().After(deadline) {
			release()
			t.Fatal("a received, unanswered call never read as busy")
		}
		time.Sleep(time.Millisecond)
	}
	release()
	r.settle() // answered: busy is back to zero
}

// PER-MAINTAINER-001.C2: a command handed to the link's worker reads as
// pending from the hand-over until its apply has returned, including while
// the apply is held inside a write and no frame has yet been counted.
func TestLinkSentHoldsACommandPendingWhileItsApplyIsHeld(t *testing.T) {
	r := newRig(t)
	r.connect(r.cp)
	r.advance(10*time.Second, 5*time.Second)
	if _, pending, up := r.d.LinkSent(); !up || pending {
		t.Fatalf("a settled link read up %v, pending %v", up, pending)
	}
	sentBefore, _, _ := r.d.LinkSent()
	release := r.d.HoldWrite()
	r.site.Measure()
	r.paths.Control.Pass([]load.Issued{{Load: "charger", Command: amps(10), Binding: core.BindingLatest}},
		r.paths.Control.Snapshot(), load.Passes{"charger": true})
	time.Sleep(20 * time.Millisecond) // the worker has had time to take it and block on the write
	sent, pending, _ := r.d.LinkSent()
	if !pending {
		release()
		t.Fatal("a command held inside its apply did not read as pending")
	}
	if sent != sentBefore {
		t.Errorf("a frame was counted (%d, was %d) while the write was held", sent, sentBefore)
	}
	release()
	r.settle()
	if _, pending, _ := r.d.LinkSent(); pending {
		t.Error("the command still read as pending after its apply returned")
	}
}
