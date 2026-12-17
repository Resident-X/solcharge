package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// REQ-COMMISSIONING-CHECK-001.C11: after each decision the loop hands the
// hook the commands the gate passed, for the loads it commanded, and never
// one for a load a check holds. Near-miss: with the load held, the hook sees
// none; once released, it sees them again.
func TestPassedHookSeesGatePassedCommandsOfCommandedLoadsOnly(t *testing.T) {
	var seen []load.Passed
	r := newRigAt(t, t0, fixture, load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.Passed = func(_ load.Snapshot, issued []load.Issued, passed []load.Passed) {
			if len(issued) != len(passed) {
				t.Errorf("%d commands issued, %d passed", len(issued), len(passed))
			}
			seen = append(seen, passed...)
		}
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(6000))
	release, err := r.loads.Commissioning.Claim("car")
	if err != nil {
		t.Fatal(err)
	}
	r.loop.Start()
	stop := r.meter(5 * time.Second)
	r.clock.Advance(2 * time.Minute)
	if len(seen) != 0 {
		t.Errorf("the hook saw %d commands of a load a check holds", len(seen))
	}
	release()
	r.clock.Advance(5 * time.Minute)
	stop()
	r.loop.Stop()
	if len(seen) == 0 {
		t.Fatal("the hook saw no command once the load was released")
	}
	ran := false
	for _, p := range seen {
		if p.Load() != "car" {
			t.Errorf("a command for %q", p.Load())
		}
		ran = ran || p.Command().Kind == load.Level && p.Command().W > 0
	}
	if !ran {
		t.Error("the hook saw no passed command to run the load")
	}
}
