package main

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/state"
)

// A charger that applies current more coarsely than configured, through the
// whole program against the simulated charger
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).

const chargerOnlyPolicy = `
standing_policy:
  demands:
    - name: charge
      load: charger
      days: [mon, tue, wed, thu, fri, sat, sun]
      from: "00:00"
      until: "00:00"
  priority:
    - {load: charger, demand: charge}
`

const coarseLogged = "its charger applies current in steps of"

// limitsSince are the current limits above zero the program has sent the
// charger since the first n of its calls.
func limitsSince(t *testing.T, cp *simcp.ChargePoint, n int) []float64 {
	t.Helper()
	var out []float64
	for _, c := range cp.Calls()[n:] {
		if c.Action != "SetChargingProfile" || !strings.Contains(string(c.Payload), `"chargingProfileId":2`) {
			continue
		}
		var req struct {
			Profile struct {
				Schedule struct {
					Periods []struct {
						Limit float64 `json:"limit"`
					} `json:"chargingSchedulePeriod"`
				} `json:"chargingSchedule"`
			} `json:"csChargingProfiles"`
		}
		if err := json.Unmarshal(c.Payload, &req); err != nil || len(req.Profile.Schedule.Periods) == 0 {
			t.Fatalf("a command that cannot be read: %v: %s", err, c.Payload)
		}
		if a := req.Profile.Schedule.Periods[0].Limit; a > 0 {
			out = append(out, a)
		}
	}
	return out
}

func wholeMultiple(a, step float64) bool { return math.Abs(a/step-math.Round(a/step)) < 1e-9 }

// wholeAt checks every limit sent since call n is a whole number of step, and
// that there is at least one, none above what the surplus allows at volts.
func wholeAt(t *testing.T, what string, cp *simcp.ChargePoint, n int, step, surplusW, volts float64) {
	t.Helper()
	got := limitsSince(t, cp, n)
	if len(got) == 0 {
		t.Errorf("%s: no limit was sent", what)
	}
	for _, a := range got {
		if !wholeMultiple(a, step) || a*volts > surplusW+1e-6 {
			t.Errorf("%s: limits of %v A sent, want whole steps of %g A within %g W", what, got, step, surplusW)
			return
		}
	}
}

func (w *policyWalk) surplusFor(surplusW float64, d time.Duration) {
	w.solarOf(surplusW + relHouseW)
	w.r.advance(d)
}

func coarseWalk(t *testing.T, sim func(*simcp.ChargePoint)) *policyWalk {
	t.Helper()
	slowLimited(t)
	w := newPolicyWalk(t, chargerOnlyPolicy)
	sim(w.r.cp) // after its commissioning check: what the check did not see
	return w
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a charger that rounds down or to the
// nearest step of 1 A or 2 A is commanded more coarsely from what it reports it
// offers, and then only at whole steps it applies, at or below the surplus:
// after surplus rises and falls, a relink, an unplug, a voltage change and a
// restart. The observation is logged and kept.
func TestARoundingChargerIsCommandedInItsOwnSteps(t *testing.T) {
	for _, c := range []struct {
		name    string
		step    float64
		nearest bool
	}{
		{"1 A down", 1, false}, {"1 A nearest", 1, true}, {"2 A down", 2, false}, {"2 A nearest", 2, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := coarseWalk(t, func(cp *simcp.ChargePoint) {
				cp.SetCoarserResolution(c.step)
				cp.SetRoundNearest(c.nearest)
			})
			cp := w.r.cp
			log := w.run(func() {
				w.r.pubOn = true
				// Levels of odd and half amps, so the rounding shows.
				for _, s := range []float64{3150, 3850, 3150, 4550, 3150} {
					w.surplusFor(s, 3*time.Minute)
				}
				after := func(what string, surplusW, volts float64, do func()) {
					n := len(cp.Calls())
					do()
					w.surplusFor(surplusW, 4*time.Minute)
					wholeAt(t, what, cp, n, c.step, surplusW, volts)
				}
				after("surplus rises", 6100, 230, func() {})
				after("surplus falls", 2700, 230, func() {})
				after("a relink", 5200, 230, func() { cp.DropLink(); w.r.settle() })
				after("an unplug", 5900, 230, func() {
					cp.Plug(false)
					w.r.advance(time.Minute)
					cp.Plug(true)
					w.surplusFor(5900, 4*time.Minute)
				})
				after("a voltage change", 4600, 241, func() { cp.SetVoltage(241) })
			})
			if !strings.Contains(log, coarseLogged) || !strings.Contains(log, "step_a: ") {
				t.Errorf("the observed step was not logged with what to state:\n%s", log)
			}
			if strings.Count(log, coarseLogged+" "+trim(c.step)+" A") != 1 {
				t.Errorf("the step of %g A was not logged once:\n%s", c.step, log)
			}
			n := len(cp.Calls())
			log = w.run(func() {
				w.r.pubOn = true
				w.surplusFor(3150, 5*time.Minute)
				w.surplusFor(5000, 3*time.Minute)
				wholeAt(t, "a restart", cp, n, c.step, 5000, 241)
			})
			if strings.Contains(log, coarseLogged) {
				t.Errorf("after a restart the kept step was observed afresh:\n%s", log)
			}
		})
	}
}

func trim(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a charger that rejects a fraction of an
// amp is commanded in whole amps, which it accepts and which is kept.
func TestAChargerRefusingFractionsIsCommandedInWholeAmps(t *testing.T) {
	w := coarseWalk(t, func(cp *simcp.ChargePoint) { cp.SetRefuseFiner(1) })
	cp := w.r.cp
	log := w.run(func() {
		w.r.pubOn = true
		w.surplusFor(3150, 5*time.Minute)
		n := len(cp.Calls())
		w.surplusFor(4550, 4*time.Minute)
		wholeAt(t, "after the refusal", cp, n, 1, 4550, 230)
		if d := cp.DrawW(w.r.vclk.Now()); d < 4000 {
			t.Errorf("the charger draws %.0f W of 4550 W surplus", d)
		}
	})
	if strings.Count(log, coarseLogged+" 1 A") != 1 {
		t.Errorf("whole amps were not logged once:\n%s", log)
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: nothing is coarsened for a vehicle drawing
// less than it is offered, a charger whose offered current is the limit, one
// that reports no offered current (whose draw is still read), or one that
// refuses every limit (which stays reported as refused).
func TestNothingElseCoarsensACharger(t *testing.T) {
	for _, c := range []struct {
		name string
		sim  func(*simcp.ChargePoint)
		// fine is whether limits of half amps are still sent.
		fine bool
	}{
		{"a vehicle drawing less", func(cp *simcp.ChargePoint) { cp.SetVehicleDraws(9) }, false},
		{"offered equals the limit", func(*simcp.ChargePoint) {}, true},
		{"no offered current", func(cp *simcp.ChargePoint) { cp.SetNoOffered(true); cp.SetCoarserResolution(2) }, true},
		{"every limit refused", func(cp *simcp.ChargePoint) { cp.RefuseProfiles(true) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := coarseWalk(t, c.sim)
			cp := w.r.cp
			if c.name == "no offered current" {
				cp.DropLink() // so the program asks it for its readings again
			}
			n := len(cp.Calls())
			log := w.run(func() {
				w.r.pubOn = true
				for _, s := range []float64{3150, 3850, 4550, 3150} {
					w.surplusFor(s, 3*time.Minute)
				}
				if c.name == "no offered current" && cp.DrawW(w.r.vclk.Now()) == 0 {
					t.Error("the charger does not charge")
				}
			})
			if strings.Contains(log, coarseLogged) {
				t.Errorf("coarsened:\n%s", log)
			}
			fine := false
			for _, a := range limitsSince(t, cp, n) {
				fine = fine || !wholeMultiple(a, 1)
			}
			if c.fine && !fine {
				t.Errorf("no limit of half amps was sent: %v", limitsSince(t, cp, n))
			}
			b, _ := os.ReadFile(state.Path(w.r.dir))
			if strings.Contains(string(b), "observed-step") {
				t.Error("an observed step was kept")
			}
		})
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: the commissioning check of a charger read
// as rounding is judged on commands at the configured step, so it fails on a
// charger that still rounds; a passed one clears the observation without a
// restart.
func TestAPassedCommissioningCheckClearsTheObservedStep(t *testing.T) {
	w := coarseWalk(t, func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(2) })
	cp := w.r.cp
	w.run(func() {
		w.r.pubOn = true
		for _, s := range []float64{3150, 3850, 3150} {
			w.surplusFor(s, 3*time.Minute)
		}
		n := len(cp.Calls())
		code, out := w.r.client("commission", "charger")
		if code == exitOK {
			t.Fatalf("the check of a rounding charger passed:\n%s", out)
		}
		fine := false
		for _, a := range limitsSince(t, cp, n) {
			fine = fine || !wholeMultiple(a, 2)
		}
		if !fine {
			t.Errorf("the check's commands were coarsened: %v", limitsSince(t, cp, n))
		}
		cp.SetCoarserResolution(0)
		if code, out := w.r.client("commission", "charger"); code != exitOK {
			t.Fatalf("the check did not pass: exit %d\n%s", code, out)
		}
		n = len(cp.Calls())
		for _, s := range []float64{3150, 3850, 4550} {
			w.surplusFor(s, 3*time.Minute)
		}
		fine = false
		for _, a := range limitsSince(t, cp, n) {
			fine = fine || !wholeMultiple(a, 1)
		}
		if !fine {
			t.Errorf("after the pass the limits are still coarse: %v", limitsSince(t, cp, n))
		}
	})
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: where the floor is not a whole observed
// step the lowest level commanded is the first whole step above it, and the
// load is off where that is more than it may draw.
func TestAFloorBetweenObservedStepsRisesToTheNextOne(t *testing.T) {
	for _, c := range []struct {
		name    string
		limits  string
		allowed bool
	}{
		{"within the most it may draw", "    floor_a: 7\n", true},
		{"above the most it may draw", "    floor_a: 7\n    hard_limit_a: 7\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := coarseWalk(t, func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(2) })
			cp := w.r.cp
			b, err := os.ReadFile(w.r.path)
			if err != nil {
				t.Fatal(err)
			}
			text := string(b)
			if !c.allowed {
				text = strings.Replace(text, "    hard_limit_a: 32\n", "", 1)
			}
			text = strings.Replace(text, "    charge_point_id: wallbox\n", "    charge_point_id: wallbox\n"+c.limits, 1)
			if err := os.WriteFile(w.r.path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			w.run(func() {
				w.r.pubOn = true
				for _, s := range []float64{2400, 2000, 2400, 2000} {
					w.surplusFor(s, 4*time.Minute)
				}
				n := len(cp.Calls())
				w.surplusFor(3000, 4*time.Minute)
				w.surplusFor(2000, 4*time.Minute) // between 7 A and 9 A
				got := limitsSince(t, cp, n)
				if c.allowed && len(got) == 0 {
					t.Error("no limit was sent")
				}
				for _, a := range got {
					if a < 8 || !wholeMultiple(a, 2) || !c.allowed {
						t.Errorf("limits of %v A sent", got)
						break
					}
				}
				if d := cp.DrawW(w.r.vclk.Now()); c.allowed != (d > 0) {
					t.Errorf("the charger draws %.0f W", d)
				}
			})
		})
	}
}
