package main

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/state"
)

// A charger that disagrees with a command, through the whole program against
// the simulated charger (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).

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

const wholeLogged = "so it is commanded in whole amps"

// limitsSince are the current limits above zero the program has sent the
// charger since the first n of its calls.
func limitsSince(t *testing.T, cp *simcp.ChargePoint, n int) []float64 {
	t.Helper()
	var out []float64
	for _, c := range cp.Calls()[n:] {
		if a, ok := limitOf(t, c); ok && a > 0 {
			out = append(out, a)
		}
	}
	return out
}

// limitOf is the current limit a call sends the charger now, where the call is
// one of the program's commands.
func limitOf(t *testing.T, c simcp.Call) (float64, bool) {
	t.Helper()
	if c.Action != "SetChargingProfile" || !strings.Contains(string(c.Payload), `"chargingProfileId":2`) {
		return 0, false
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
	return req.Profile.Schedule.Periods[0].Limit, true
}

// observation is how many calls the charger had had when the program logged
// that it observed a disagreement: every command after those is judged.
type observation struct{ calls atomic.Int64 }

func watchObservation(w *policyWalk) *observation {
	o := &observation{}
	o.calls.Store(-1)
	w.r.said = func(line string) {
		if strings.Contains(line, wholeLogged) {
			o.calls.CompareAndSwap(-1, int64(len(w.r.cp.Calls())))
		}
	}
	return o
}

// wholeSinceObserved checks every command sent since the observation was
// logged is a whole amp at or below the surplus: the most the simulated site
// had in the 10 s up to the command, within which the site is measured twice
// and so a command still answers the surplus before a change. voltsAt is the
// site's voltage at a time.
func wholeSinceObserved(t *testing.T, w *policyWalk, o *observation, voltsAt func(time.Time) float64) {
	t.Helper()
	n := int(o.calls.Load())
	if n < 0 {
		t.Error("no observation was logged")
		return
	}
	judged := 0
	for _, c := range w.r.cp.Calls()[n:] {
		a, ok := limitOf(t, c)
		if !ok || a == 0 {
			continue
		}
		judged++
		most := 0.0
		for _, s := range w.r.sample {
			if !s.at.Before(c.At.Add(-10*time.Second)) && !s.at.After(c.At.Add(w.r.step)) {
				most = max(most, s.surplusW)
			}
		}
		if !wholeMultiple(a, 1) || a*voltsAt(c.At) > most+1e-6 {
			t.Errorf("after the observation a limit of %v A was sent at %v, want whole amps within %g W", a, c.At.Format(time.TimeOnly), most)
			return
		}
	}
	if judged == 0 {
		t.Error("no command followed the observation")
	}
}

func at230(time.Time) float64 { return 230 }

func wholeMultiple(a, step float64) bool { return math.Abs(a/step-math.Round(a/step)) < 1e-9 }

// wholeAt checks every limit sent since call n is a whole number of step, that
// there is at least one, and that the last is within what the surplus allows at
// volts.
func wholeAt(t *testing.T, what string, cp *simcp.ChargePoint, n int, step, surplusW, volts float64) {
	t.Helper()
	got := limitsSince(t, cp, n)
	if len(got) == 0 {
		t.Errorf("%s: no limit was sent", what)
	}
	for i, a := range got {
		// Only the last is judged against the surplus: the ones before it
		// follow the change down.
		if !wholeMultiple(a, step) || i == len(got)-1 && a*volts > surplusW+1e-6 {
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

// offers has the charger report each current in turn as offered, one sample
// each. Its other samples carry none, so what follows one reading is the next.
func (w *policyWalk) offers(amps ...float64) {
	cp := w.r.cp
	for _, a := range amps {
		cp.SetReportedOffered(&a)
		cp.SetNoOffered(false)
		cp.SampleNow()
		w.r.settle()
		cp.SetNoOffered(true)
	}
}

// inForce is the last limit above zero sent to the charger.
func (w *policyWalk) inForce() float64 {
	got := limitsSince(w.t, w.r.cp, 0)
	if len(got) == 0 {
		w.t.Fatal("no limit was sent")
	}
	return got[len(got)-1]
}

// someFraction is whether a limit sent since call n is no whole amp.
func someFraction(t *testing.T, cp *simcp.ChargePoint, n int) bool {
	t.Helper()
	for _, a := range limitsSince(t, cp, n) {
		if !wholeMultiple(a, 1) {
			return true
		}
	}
	return false
}

// restate replaces the text old of the configuration file with new.
func restate(t *testing.T, w *policyWalk, old, new string) {
	t.Helper()
	b, err := os.ReadFile(w.r.path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("the configuration has no %q", old)
	}
	if err := os.WriteFile(w.r.path, []byte(strings.Replace(string(b), old, new, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

const chargePoint = "    charge_point_id: wallbox\n"

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a charger that rounds down or to the
// nearest step is from what it reports it offers commanded only in whole amps
// at or below the surplus: after surplus rises and falls, a relink, an unplug, a
// voltage change and a restart, on which a kept record of a coarser step is
// whole amps too. It is logged once, with what the installer can state.
func TestARoundingChargerIsCommandedInWholeAmps(t *testing.T) {
	for _, c := range []struct {
		name    string
		step    float64
		nearest bool
	}{{"1 A down", 1, false}, {"1 A nearest", 1, true}, {"2 A down", 2, false}} {
		t.Run(c.name, func(t *testing.T) {
			w := coarseWalk(t, func(cp *simcp.ChargePoint) {
				cp.SetCoarserResolution(c.step)
				cp.SetRoundNearest(c.nearest)
			})
			cp := w.r.cp
			seen := watchObservation(w)
			var raised time.Time // when the site's voltage rose
			voltsAt := func(at time.Time) float64 {
				if raised.IsZero() || at.Before(raised.Add(10*time.Second)) {
					return 230
				}
				return 241
			}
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
					wholeAt(t, what, cp, n, 1, surplusW, volts)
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
				after("a voltage change", 4600, 241, func() {
					raised = w.r.vclk.Now()
					cp.SetVoltage(241)
				})
			})
			wholeSinceObserved(t, w, seen, voltsAt)
			if strings.Count(log, wholeLogged) != 1 || !strings.Contains(log, "resolution_a: 1 and step_a: 1\n") {
				t.Errorf("want whole amps logged once, with what to state:\n%s", log)
			}
			b, err := os.ReadFile(state.Path(w.r.dir))
			if err != nil {
				t.Fatal(err)
			}
			coarser := regexp.MustCompile(`("step_a":\s*)1\b`).ReplaceAll(b, []byte("${1}2"))
			if string(coarser) == string(b) {
				t.Fatalf("no record of whole amps was kept:\n%s", b)
			}
			if err := os.WriteFile(state.Path(w.r.dir), coarser, 0o600); err != nil {
				t.Fatal(err)
			}
			n := len(cp.Calls())
			log = w.run(func() {
				w.r.pubOn = true
				w.surplusFor(3150, 5*time.Minute)
				w.surplusFor(5000, 3*time.Minute)
				wholeAt(t, "a restart", cp, n, 1, 5000, 241)
				// 5000 W is 20 A at 241 V, 4600 W is 18 A and 4400 W 17 A: an
				// odd level shows the step is 1 A and not the 2 A written.
				m := len(cp.Calls())
				w.surplusFor(4400, 4*time.Minute)
				odd := false
				for _, a := range limitsSince(t, cp, m) {
					odd = odd || !wholeMultiple(a, 2)
				}
				if !odd {
					t.Errorf("a kept record of 2 A is commanded in 2 A steps: %v", limitsSince(t, cp, m))
				}
			})
			if strings.Contains(log, wholeLogged) {
				t.Errorf("after a restart the kept record was observed afresh:\n%s", log)
			}
		})
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a charger that rejects a fraction of an
// amp, a whole number or a zero pause limit, or offers other than it was sent
// on two readings in a row, by a little or a lot, by equal or unequal amounts,
// is from then on commanded in whole amps.
func TestAnyDisagreementLeadsToWholeAmps(t *testing.T) {
	// refuseOnce rejects the first limit sent that match holds for.
	refuseOnce := func(match func(a float64) bool) func(*testing.T, *policyWalk) {
		return func(t *testing.T, w *policyWalk) {
			var done atomic.Bool
			w.r.cp.React(func(c simcp.Call) simcp.Reaction {
				if a, ok := limitOf(t, c); ok && match(a) && done.CompareAndSwap(false, true) {
					return simcp.Refuse
				}
				return simcp.Answer
			})
		}
	}
	offered := func(by ...float64) func(*testing.T, *policyWalk) {
		return func(t *testing.T, w *policyWalk) {
			a := w.inForce()
			var read []float64
			for _, d := range by {
				read = append(read, a-d)
			}
			w.offers(read...)
		}
	}
	for _, c := range []struct {
		name string
		do   func(*testing.T, *policyWalk)
		// pause is whether the surplus then goes, so a zero limit is sent.
		pause bool
	}{
		{"a fraction rejected", func(_ *testing.T, w *policyWalk) { w.r.cp.SetRefuseFiner(1) }, false},
		{"a whole number rejected", refuseOnce(func(a float64) bool { return a > 0 && wholeMultiple(a, 1) }), false},
		{"a zero limit rejected", refuseOnce(func(a float64) bool { return a == 0 }), true},
		{"a little less offered", offered(0.1, 0.1), false},
		{"a lot less offered", offered(8, 8), false},
		{"unequal amounts offered", offered(0.5, 4), false},
		{"more offered", offered(-0.5, -0.5), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := coarseWalk(t, func(cp *simcp.ChargePoint) { cp.SetNoOffered(true) })
			cp := w.r.cp
			seen := watchObservation(w)
			log := w.run(func() {
				w.r.pubOn = true
				w.surplusFor(3400, 5*time.Minute) // 14 A
				c.do(t, w)
				if c.pause {
					w.surplusFor(0, 10*time.Minute)
				}
				for _, s := range []float64{3300, 4550, 3150} {
					w.surplusFor(s, 4*time.Minute)
				}
				if d := cp.DrawW(w.r.vclk.Now()); d < 2500 {
					t.Errorf("the charger draws %.0f W of 3150 W surplus", d)
				}
			})
			wholeSinceObserved(t, w, seen, at230)
			if strings.Count(log, wholeLogged) != 1 || !observedKept(t, w) {
				t.Errorf("want whole amps logged once and kept:\n%s", log)
			}
		})
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: nothing is coarsened for a charger that
// offers what it was sent or applies it within its response time, one differing
// reading with a matching one after it, readings differing while it is not
// charging or of zero, one of an earlier limit or link beside one of the
// current limit, a vehicle drawing less than it is offered, or a charger that
// reports no offered current.
func TestNothingElseCoarsensACharger(t *testing.T) {
	lower := func(w *policyWalk) { w.offers(w.inForce() - 0.5) }
	for _, c := range []struct {
		name string
		sim  func(*simcp.ChargePoint)
		do   func(*testing.T, *policyWalk)
	}{
		{"offered equals the limit", func(*simcp.ChargePoint) {}, nil},
		{"a limit applied within the response time", func(cp *simcp.ChargePoint) { cp.SetSlowResponse(8 * time.Second) }, nil},
		{"a charger of 0.5 A steps", func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(0.5) }, nil},
		{"a vehicle drawing less", func(cp *simcp.ChargePoint) { cp.SetVehicleDraws(9) }, nil},
		{"no offered current", func(cp *simcp.ChargePoint) { cp.SetNoOffered(true); cp.SetCoarserResolution(2) }, nil},
		{"one differing reading, then a matching one", nil, func(_ *testing.T, w *policyWalk) {
			a := w.inForce()
			w.offers(a-0.5, a, a-0.5, a)
		}},
		{"differing while not charging", nil, func(_ *testing.T, w *policyWalk) {
			w.r.cp.Suspend(true)
			w.r.settle()
			lower(w)
			lower(w)
			w.r.cp.Suspend(false)
			w.r.settle()
		}},
		{"zero offered", nil, func(_ *testing.T, w *policyWalk) { w.offers(0, 0, 0) }},
		{"one reading of an earlier limit", nil, func(t *testing.T, w *policyWalk) {
			lower(w)
			was := w.inForce()
			w.surplusFor(4550, 4*time.Minute)
			if w.inForce() == was {
				t.Fatalf("the limit stayed at %v A", was)
			}
			lower(w)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			sim := c.sim
			if sim == nil {
				sim = func(cp *simcp.ChargePoint) { cp.SetNoOffered(true) }
			}
			w := coarseWalk(t, sim)
			cp := w.r.cp
			if c.name == "no offered current" {
				cp.DropLink() // so the program asks it for its readings again
			}
			n := len(cp.Calls())
			log := w.run(func() {
				w.r.pubOn = true
				w.surplusFor(3400, 5*time.Minute)
				if c.do != nil {
					c.do(t, w)
				}
				for _, s := range []float64{3150, 3850, 4550, 3400} {
					w.surplusFor(s, 3*time.Minute)
				}
				if cp.DrawW(w.r.vclk.Now()) == 0 {
					t.Error("the charger does not charge")
				}
			})
			if strings.Contains(log, wholeLogged) || observedKept(t, w) {
				t.Errorf("coarsened:\n%s", log)
			}
			if !someFraction(t, cp, n) {
				t.Errorf("no limit of half amps was sent: %v", limitsSince(t, cp, n))
			}
		})
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: one differing reading of an earlier link
// is not paired with one of the new link. Positive control: a second on the new
// link is.
func TestAReadingOfAnEarlierLinkIsNotPaired(t *testing.T) {
	w := coarseWalk(t, func(cp *simcp.ChargePoint) { cp.SetNoOffered(true) })
	cp := w.r.cp
	seen := watchObservation(w)
	lower := func() { w.offers(w.inForce() - 0.5) }
	w.run(func() {
		w.r.pubOn = true
		w.surplusFor(3400, 5*time.Minute)
		lower()
		cp.DropLink()
		w.r.settle()
		w.surplusFor(3400, 4*time.Minute)
		lower()
		if seen.calls.Load() >= 0 || observedKept(t, w) {
			t.Fatal("a reading of the earlier link was paired with one of the new")
		}
		lower()
		if seen.calls.Load() < 0 {
			t.Error("two readings on the new link were not observed")
		}
	})
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a differing reading exactly at the
// response time after a limit was first sent is not judged, and one after it
// is, so the pair takes two later readings.
func TestAReadingAtTheResponseTimeIsNotJudged(t *testing.T) {
	const response = 10 * time.Second // the charger's default response time
	w := coarseWalk(t, func(cp *simcp.ChargePoint) { cp.SetNoOffered(true) })
	cp := w.r.cp
	seen := watchObservation(w)
	log := w.run(func() {
		w.r.pubOn = true
		w.surplusFor(3400, 5*time.Minute)
		was, n := w.inForce(), len(cp.Calls())
		w.r.step = time.Second
		w.solarOf(4550 + relHouseW)
		var a float64 // the new limit, and when it was first sent
		var sent time.Time
		for i := 0; i < 600 && sent.IsZero(); i++ {
			w.r.advance(time.Second)
			for _, c := range cp.Calls()[n:] {
				if l, ok := limitOf(t, c); ok && l > 0 && l != was {
					a, sent = l, c.At
					break
				}
			}
		}
		if sent.IsZero() {
			t.Fatalf("no new limit was put in force after %v A", was)
		}
		differs := func(after time.Duration) {
			w.r.advance(sent.Add(after).Sub(w.r.vclk.Now()))
			if now := w.r.vclk.Now(); !now.Equal(sent.Add(after)) || w.inForce() != a {
				t.Fatalf("at %v the limit is %v A, want %v A, %v after it was sent", now, w.inForce(), a, after)
			}
			w.offers(a - 0.5)
		}
		differs(response)
		differs(response + time.Second)
		if seen.calls.Load() >= 0 || observedKept(t, w) {
			t.Fatal("the reading at the response time was judged")
		}
		differs(response + 2*time.Second)
		if seen.calls.Load() < 0 {
			t.Error("the two readings after the response time were not observed")
		}
		w.r.advance(10 * time.Second) // the next decision keeps it
	})
	if strings.Count(log, wholeLogged) != 1 || !observedKept(t, w) {
		t.Errorf("want whole amps logged once and kept:\n%s", log)
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR:
// while its fail-safe is unconfirmed a charger may offer what its fail-safe
// says rather than what it was last commanded, which is not a disagreement.
// Once confirmed it has its response time: a differing reading exactly that
// long after is not judged, and the two after it are.
func TestAChargerWithAnUnconfirmedFailSafeIsNotJudged(t *testing.T) {
	const response = 10 * time.Second // the charger's default response time
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w}
	cp := w.r.cp
	cp.SetNoOffered(true)
	cp.SetClockSkew(time.Hour) // the fail-safe is not confirmed
	seen := watchObservation(w)
	log := l.run(func() {
		l.start()
		l.drawsAfter(time.Minute)
		// A forced run at the floor: one limit is in force before and after.
		if _, a := l.c.ask("charger", forcedBody(floorW)); !a.Accepted {
			t.Fatalf("the forced run was answered %+v", a)
		}
		l.draws("the fail-safe unconfirmed", floorW)
		a := w.inForce()
		w.r.step = time.Second
		read := func() {
			w.offers(a - 0.5)
			cp.SetNoOffered(true)
		}
		for range 3 {
			w.r.advance(response + time.Second)
			read()
		}
		if seen.calls.Load() >= 0 || observedKept(t, w) {
			t.Fatal("a reading was judged while the fail-safe was unconfirmed")
		}
		cp.SetClockSkew(0)
		cp.SampleNow()
		w.r.settle()
		from := w.r.vclk.Now()
		at := func(after time.Duration) {
			w.r.advance(from.Add(after).Sub(w.r.vclk.Now()))
			if w.inForce() != a {
				t.Fatalf("the limit is %v A, want %v A still", w.inForce(), a)
			}
			read()
		}
		at(response)
		at(response + time.Second)
		if seen.calls.Load() >= 0 || observedKept(t, w) {
			t.Fatal("the reading at the response time after confirmation was judged")
		}
		at(response + 2*time.Second)
		if seen.calls.Load() < 0 {
			t.Error("a charger that differs once confirmed was not observed")
		}
		w.r.advance(10 * time.Second)
	})
	if strings.Count(log, wholeLogged) != 1 {
		t.Errorf("want whole amps logged once:\n%s", log)
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a charger whose limit has lapsed to its
// fail-safe before the next refresh offers the fail-safe, which is not a
// disagreement. A differing reading it stamps at the lapse is not judged; two
// it stamps just before are.
func TestALapsedLimitIsNotJudged(t *testing.T) {
	// A fail-safe of 5 minutes with two fifths of it tolerated as skew: a
	// command lapses 3 minutes after it is sent and is refreshed at 90 s, so a
	// charger 110 s ahead lapses it 70 s after it is sent.
	const lapse, ahead = 3 * time.Minute, 110 * time.Second
	for _, c := range []struct {
		name string
		// first is when the first of two differing readings is given, by the
		// charger's clock, after the command; zero for none given.
		first time.Duration
		want  bool
	}{
		{"its own readings after the lapse", 0, false},
		{"the second stamped at the lapse", lapse - time.Second, false},
		{"stamped just before the lapse", lapse - 2*time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := coarseWalk(t, func(cp *simcp.ChargePoint) {
				cp.SetClockSkew(ahead)
				cp.SetNoOffered(c.first != 0)
			})
			restate(t, w, "\ntuning:\n", "\ntuning:\n  clock_skew_share: 0.4\n")
			cp := w.r.cp
			seen := watchObservation(w)
			w.run(func() {
				w.r.pubOn = true
				w.surplusFor(3400, 5*time.Minute)
				if c.first == 0 {
					w.surplusFor(3400, 5*time.Minute)
					return
				}
				a, sent := w.inForce(), w.lastSent()
				w.r.step = time.Second
				for i := 0; w.lastSent().Equal(sent); i++ {
					if i > 200 {
						t.Fatal("the limit was not refreshed")
					}
					w.r.advance(time.Second)
				}
				sent = w.lastSent()
				for _, after := range []time.Duration{c.first, c.first + time.Second} {
					w.r.advance(sent.Add(after - ahead).Sub(w.r.vclk.Now()))
					w.offers(a - 0.5)
					cp.SetNoOffered(true)
				}
			})
			if got := seen.calls.Load() >= 0 || observedKept(t, w); got != c.want {
				t.Errorf("observed %v, want %v", got, c.want)
			}
		})
	}
}

// lastSent is when the latest current limit above zero was sent.
func (w *policyWalk) lastSent() time.Time {
	var at time.Time
	for _, c := range w.r.cp.Calls() {
		if a, ok := limitOf(w.t, c); ok && a > 0 {
			at = c.At
		}
	}
	return at
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1, REQ-LINK-ESTABLISHMENT-001.C2: arming the
// fail-safe again clears the command in force, so it is sent again, and the
// charger's fail-safe offered in its place is not a disagreement.
func TestACommandClearedByArmingAgainIsNotJudged(t *testing.T) {
	w := coarseWalk(t, func(*simcp.ChargePoint) {})
	cp := w.r.cp
	seen := watchObservation(w)
	w.run(func() {
		w.r.pubOn = true
		w.surplusFor(3400, 5*time.Minute)
		var clears atomic.Int64
		cp.React(func(c simcp.Call) simcp.Reaction {
			if c.Action == "ClearChargingProfile" && clears.Add(1) == 1 {
				return simcp.Refuse
			}
			return simcp.Answer
		})
		w.surplusFor(0, 15*time.Minute) // paused
		cp.DropLink()                   // its first arm on the new link fails
		w.r.settle()
		w.r.step = 2 * time.Second
		w.surplusFor(0, 5*time.Minute)
		if clears.Load() < 2 {
			t.Fatal("the fail-safe was not armed again")
		}
		if got := cp.DrawW(w.r.vclk.Now()); got != 0 {
			t.Errorf("after arming again the paused charger draws %v W", got)
		}
	})
	if seen.calls.Load() >= 0 || observedKept(t, w) {
		t.Error("the fail-safe offered for a cleared command was judged")
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a configured step that does not divide 1 A
// is commanded in whole amps too, and one of 1 A or coarser is kept, with
// nothing logged or recorded.
func TestTheConfiguredStepUnderAndFromAnAmp(t *testing.T) {
	for _, c := range []struct {
		name  string
		state string
		step  float64
		whole bool
		// held is whether a surplus too low for the floor then holds it there.
		held bool
	}{
		{"0.4 A", "    resolution_a: 0.4\n    step_a: 0.4\n", 0.4, true, false},
		{"0.4 A held at its floor", "    resolution_a: 0.4\n    step_a: 0.4\n    floor_a: 6.8\n", 0.4, true, true},
		{"1 A", "    step_a: 1\n", 1, false, false},
		{"1.5 A", "    step_a: 1.5\n", 1.5, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := coarseWalk(t, func(*simcp.ChargePoint) {})
			cp := w.r.cp
			restate(t, w, chargePoint, chargePoint+c.state)
			if c.held {
				restate(t, w, "pause_method: zero-limit", "pause_method: hold-floor")
			}
			cp.SetNoOffered(true)
			seen := watchObservation(w)
			log := w.run(func() {
				w.r.pubOn = true
				// The restated characteristics need their own passed check.
				cp.SetNoOffered(false)
				if code, out := w.r.client("commission", "charger"); code != exitOK {
					t.Fatalf("the check did not pass: exit %d\n%s", code, out)
				}
				cp.SetNoOffered(true)
				w.surplusFor(3400, 5*time.Minute)
				a := w.inForce()
				w.offers(a-0.2, a-0.2)
				n := len(cp.Calls())
				for _, s := range []float64{4550, 3150, 3850} {
					w.surplusFor(s, 4*time.Minute)
				}
				step := c.step
				if c.whole {
					step = 1
				}
				if c.held {
					w.surplusFor(500, 2*time.Minute)
					if cp.DrawW(w.r.vclk.Now()) == 0 {
						t.Error("the charger is not held at its floor")
					}
				}
				got := limitsSince(t, cp, n)
				for _, a := range got {
					if !wholeMultiple(a, step) {
						t.Errorf("limits of %v A sent, want steps of %g A", got, step)
						break
					}
				}
				if len(got) == 0 {
					t.Error("no limit was sent")
				}
			})
			if c.held {
				// Held, it draws above the surplus by design.
			} else if c.whole {
				wholeSinceObserved(t, w, seen, at230)
			} else if strings.Contains(log, wholeLogged) || observedKept(t, w) {
				t.Errorf("a step of %g A was not kept:\n%s", c.step, log)
			}
		})
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a commissioning check's own commands are
// never coarsened and what the charger does with them is not observed, so it
// fails on a charger that still rounds; a passed one clears the observation
// without a restart.
func TestAPassedCommissioningCheckClearsTheObservedStep(t *testing.T) {
	w := coarseWalk(t, func(cp *simcp.ChargePoint) { cp.SetNoOffered(true) })
	cp := w.r.cp
	seen := watchObservation(w)
	check := func() (int, string) {
		cp.SetNoOffered(false)
		cp.SetCoarserResolution(2)
		cp.SetRefuseFiner(1)
		code, out := w.r.client("commission", "charger")
		cp.SetNoOffered(true)
		cp.SetCoarserResolution(0)
		cp.SetRefuseFiner(0)
		return code, out
	}
	pass := func() {
		if code, out := w.r.client("commission", "charger"); code != exitOK {
			t.Fatalf("the check did not pass: exit %d\n%s", code, out)
		}
	}
	w.run(func() {
		w.r.pubOn = true
		// The control path has the load off, so nothing it sent is read while
		// the check is yet to take the load.
		w.surplusFor(0, 10*time.Minute)
		if code, out := check(); code == exitOK {
			t.Fatalf("the check of a rounding charger passed:\n%s", out)
		}
		if seen.calls.Load() >= 0 || observedKept(t, w) {
			t.Fatal("the check's own readings and rejections were observed")
		}
		pass()
		w.surplusFor(3400, 5*time.Minute)
		a := w.inForce()
		w.offers(a-0.5, a-0.5)
		n := len(cp.Calls())
		w.surplusFor(3850, 4*time.Minute)
		if seen.calls.Load() < 0 || someFraction(t, cp, n) {
			t.Fatalf("not commanded in whole amps: %v", limitsSince(t, cp, n))
		}
		w.surplusFor(0, 10*time.Minute)
		n = len(cp.Calls())
		if code, out := check(); code == exitOK {
			t.Fatalf("the check of a rounding charger passed:\n%s", out)
		}
		if !someFraction(t, cp, n) {
			t.Fatalf("the check's commands were coarsened: %v", limitsSince(t, cp, n))
		}
		// The failed check keeps the observation.
		if !observedKept(t, w) {
			t.Fatal("a failed check cleared the observation")
		}
		pass()
		n = len(cp.Calls())
		for _, s := range []float64{3150, 3850, 4550} {
			w.surplusFor(s, 3*time.Minute)
		}
		if !someFraction(t, cp, n) || observedKept(t, w) {
			t.Errorf("after the pass the limits are still coarse: %v", limitsSince(t, cp, n))
		}
	})
}

// observedKept is whether the state file's observed-step section holds any
// load's record.
func observedKept(t *testing.T, w *policyWalk) bool {
	t.Helper()
	b, err := os.ReadFile(state.Path(w.r.dir))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Sections map[string]map[string]any `json:"sections"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		var serr *json.UnmarshalTypeError
		if !errors.As(err, &serr) {
			t.Fatal(err)
		}
	}
	return len(f.Sections["observed-step"]) > 0
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a fractional floor is commanded from the
// next whole amp, which the log states and the configuration accepts; where
// that is more than the load may draw it is off, and no floor is advised.
func TestAFractionalFloorRisesToTheNextWholeAmp(t *testing.T) {
	for _, c := range []struct {
		name, hard string
		allowed    bool
	}{
		{"the next whole amp within the limit", "32", true},
		{"the next whole amp at the limit", "7", true},
		{"the next whole amp above the limit", "6.9", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := coarseWalk(t, func(*simcp.ChargePoint) {})
			cp := w.r.cp
			restate(t, w, "    hard_limit_a: 32\n", "")
			restate(t, w, chargePoint, chargePoint+"    floor_a: 6.5\n    hard_limit_a: "+c.hard+"\n")
			seen := watchObservation(w)
			log := w.run(func() {
				w.r.pubOn = true
				w.surplusFor(2000, 5*time.Minute) // above 6.5 A
				a := 1.0
				cp.SetReportedOffered(&a)
				w.surplusFor(2000, 2*time.Minute)
				if seen.calls.Load() < 0 {
					t.Fatal("no observation was logged")
				}
				n := int(seen.calls.Load())
				for _, s := range []float64{1680, 3000} { // under and over 7 A
					w.surplusFor(s, 6*time.Minute)
				}
				got := limitsSince(t, cp, n)
				if c.allowed && len(got) == 0 {
					t.Error("no limit was sent")
				}
				for _, a := range got {
					if a < 7 || !wholeMultiple(a, 1) || !c.allowed {
						t.Errorf("limits of %v A sent", got)
						break
					}
				}
				if d := cp.DrawW(w.r.vclk.Now()); c.allowed != (d > 0) {
					t.Errorf("the charger draws %.0f W", d)
				}
			})
			if !c.allowed {
				if !strings.Contains(log, wholeLogged) || !strings.Contains(log, "so it is off") || strings.Contains(log, "step_a: 1") || strings.Contains(log, "floor_a: 7") {
					t.Errorf("want nothing advised:\n%s", log)
				}
				return
			}
			if !strings.Contains(log, "resolution_a: 1 and step_a: 1 with floor_a: 7\n") {
				t.Fatalf("what to state was not logged:\n%s", log)
			}
			restate(t, w, "    floor_a: 6.5\n", "    floor_a: 7\n    resolution_a: 1\n    step_a: 1\n")
			if code, out := w.r.client("validate"); code != exitOK {
				t.Errorf("the configuration refuses what was advised: exit %d\n%s", code, out)
			}
		})
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a command the charger never answers is no
// disagreement.
func TestAnUnansweredCommandIsNotObserved(t *testing.T) {
	w := coarseWalk(t, func(cp *simcp.ChargePoint) { cp.SetNoOffered(true) })
	cp := w.r.cp
	restate(t, w, "\ntuning:\n", "\ntuning:\n  call_timeout: 1s\n")
	ignored := make(chan struct{})
	log := w.run(func() {
		w.r.pubOn = true
		w.surplusFor(4550, 5*time.Minute)
		var once sync.Once
		cp.React(func(c simcp.Call) simcp.Reaction {
			reaction := simcp.Answer
			if _, ok := limitOf(t, c); ok {
				once.Do(func() { reaction = simcp.Ignore; close(ignored) })
			}
			return reaction
		})
		w.solarOf(2500 + relHouseW) // cut at once, on the next measurement
		w.r.publish()
		select {
		case <-ignored:
		case <-time.After(10 * time.Second):
			t.Fatal("no command went unanswered")
		}
		w.r.vclk.Advance(2 * time.Second) // past the call's time to answer
		w.r.settle()
		w.surplusFor(3400, 4*time.Minute)
	})
	if strings.Contains(log, wholeLogged) || observedKept(t, w) {
		t.Errorf("coarsened:\n%s", log)
	}
}
