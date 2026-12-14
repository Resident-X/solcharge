package ocpp_test

import (
	"testing"
	"time"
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
