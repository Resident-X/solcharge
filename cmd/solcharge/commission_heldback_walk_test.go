package main

import (
	"strings"
	"testing"
	"time"
)

// heldBackRig is the release rig whose charger is checked with the surplus
// short of the top of its range: the rig's import limit holds the sweep at the
// level the surplus allows, the check still passes and records the range not
// reached (DEC-LIMIT-CUT-SWEEP-STILL-PASSES): 5290 W of 7360 W reached.
func heldBackRig(t *testing.T) *relRig {
	t.Helper()
	r := newRelRig(t, shortDay().tuning, time.Time{})
	r.pubOn = true
	r.step = time.Second
	r.solar = func(time.Time) float64 { return 6000 }
	if code, out := r.commission(); code != exitOK || !strings.Contains(out, "range not reached") {
		t.Fatalf("the check was not held short: exit %d\n%s", code, out)
	}
	rec := recordOf(t, r.dir, "charger")
	un, _ := rec["unreached"].(map[string]any)
	if rec["passed"] != true || un == nil || un["from_w"] != 5290.0 || un["to_w"] != 7360.0 {
		t.Fatalf("the check's record: passed %v unreached %v, want a pass with 5290 W to 7360 W not reached", rec["passed"], un)
	}
	return r
}

// controlAt runs the system, no check asked for, with the given solar for d.
func controlAt(t *testing.T, r *relRig, solar float64, d time.Duration) (string, []relEvent) {
	t.Helper()
	code, log, tap := r.control(func() { r.play([]relSeg{{d: d, solar: solar}}) })
	if code != exitOK {
		t.Fatalf("the system exited %d:\n%s", code, log)
	}
	if strings.Contains(log, "under commissioning") {
		t.Errorf("a check was run:\n%s", log)
	}
	return log, sendsOf(tap.events())
}

// REQ-COMMISSIONING-CHECK-001.C11: the part of a range a limit held back is measured by the running
// system once control commands the load into it, with no check run and no
// installer action, and the measured step is in the state record after the
// system stops and again after it is started again. Near-misses: surplus that
// stays short of the range, and surplus that reaches the level the sweep
// reached but not above it, leave it unmeasured; the surplus one half amp
// above it (boundary) measures the next step.
func TestWalkHeldBackRangeIsMeasuredWhenControlReachesIt(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	for _, c := range []struct {
		name     string
		solar    float64
		measured bool
		from     float64 // the level the record says the sweep reached afterwards
	}{
		{"surplus short of the range", 4000, false, 5290},
		{"surplus reaching the level reached, not above it", 5900, false, 5290},
		{"surplus one step above the level reached", 6000, true, 5405},
		{"surplus reaching the top of the range", 9000, true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := heldBackRig(t)
			_, sent := controlAt(t, r, c.solar, 5*time.Minute)
			if top := distinctWatts(sent); top[len(top)-1] <= relFloorW {
				t.Fatalf("control never raised the charger: %v", top)
			}
			for restart := 0; restart < 2; restart++ {
				rec := recordOf(t, r.dir, "charger")
				steps, _ := rec["steps"].([]any)
				un, _ := rec["unreached"].(map[string]any)
				if rec["passed"] != true {
					t.Fatalf("restart %d: the load's pass was lost: %v", restart, rec["findings"])
				}
				switch {
				case !c.measured && (len(steps) != 5 || un == nil || un["from_w"] != c.from):
					t.Errorf("restart %d: %d steps, unreached %v: the range was measured without control commanding the load into it", restart, len(steps), un)
				case c.measured && len(steps) < 6:
					t.Errorf("restart %d: %d steps, want the extra measured step in the record", restart, len(steps))
				case c.measured && c.from != 0 && (un == nil || un["from_w"] != c.from):
					t.Errorf("restart %d: unreached %v, want the part measured now to start at %v W", restart, un, c.from)
				case c.measured && c.from == 0 && un != nil:
					t.Errorf("restart %d: the whole range was measured, yet unreached is %v", restart, un)
				}
				if c.measured {
					last := steps[len(steps)-1].(map[string]any)
					if last["measured_at"] == nil || last["followed"] != true {
						t.Errorf("restart %d: the extra step %v is not an observed one that the load followed", restart, last)
					}
				}
				// the system started again, no check asked for, leaves it as it was
				controlAt(t, r, 4000, 30*time.Second)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C11: the extra step the running system measures
// is judged by the check's own judgement: a load that misbehaves in the range
// the limits held back (here, it answers a command more slowly than the
// response time its entry states) has the finding recorded, the pass is
// withdrawn, and after a restart the load is held at its floor.
func TestWalkHeldBackRangeMisbehaviourWithdrawsThePass(t *testing.T) {
	r := heldBackRig(t)
	r.cp.SetSlowResponse(25 * time.Second)
	controlAt(t, r, 9000, 12*time.Minute)
	rec := recordOf(t, r.dir, "charger")
	findings, _ := rec["findings"].([]any)
	if rec["passed"] != false || len(findings) == 0 {
		t.Fatalf("passed %v findings %v: want a finding from the measured step and the pass withdrawn", rec["passed"], findings)
	}
	f := findings[0].(map[string]any)
	steps, _ := rec["steps"].([]any)
	if f["kind"] != "slow-response" || f["step"] != float64(len(steps)) || len(steps) < 6 {
		t.Errorf("finding %v, want a slow-response one about the measured step %d", f, len(steps))
	}
	if rec["proposal"] == nil {
		t.Errorf("the record carries no proposal for a response time the device does not meet: %v", rec)
	}
	// after a restart the load is held at its floor on surplus that would raise it
	log, sent := controlAt(t, r, 9000, 3*time.Minute)
	for _, e := range sent {
		if e.p.Command().W > relFloorW {
			t.Errorf("at %s the load without a pass was sent %v W, above its floor", e.at, e.p.Command().W)
		}
	}
	if !strings.Contains(log, "did not pass") {
		t.Errorf("the system did not say the load failed its check:\n%s", log)
	}
}
