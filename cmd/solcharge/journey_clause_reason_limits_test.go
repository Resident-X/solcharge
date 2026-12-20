package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	fullDrawWords   = "The load is at its full draw."
	hysteresisWords = "Surplus is not far enough above the level to raise the load."
	protectionWords = "The device's protection holds the load as it is. Its minimum off time has to pass before it is started."
	// limitsFullSolarW is the solar at which the charger is lifted to its
	// 7360 W maximum: the maximum, the house's 400 W, the configured export
	// margin of 100 W and the raise hysteresis of 92 W.
	limitsFullSolarW = 7952
	// limitsMinOff is the heater's minimum off time as tightened on its entry:
	// longer than the sustained-surplus wait and the 20 s response time, and
	// ending at a decision paired with the loads' own measurements.
	limitsMinOff = 10*time.Minute + 14*time.Second
)

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT: the charger at its maximum
// reads, from its own entity at a decision paired with the loads' own
// measurements, that it is at its full draw, with the draw its entity shows
// matching the device's. At ample solar it does (positive), at the solar that
// lifts it to exactly its maximum it does (boundary), and one watt under that
// it draws one step less and reads what holds it instead (near-miss).
func TestChargerAtItsMaximumReadsFullDrawInTheWalk(t *testing.T) {
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	for _, c := range []struct {
		name  string
		solar float64
		full  bool
	}{
		{"ample solar (positive)", 9000, true},
		{"exactly the solar for its maximum (boundary)", limitsFullSolarW, true},
		{"one watt under it (near-miss)", limitsFullSolarW - 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			w.run(func() {
				w.r.pubOn = true
				card := newCard(w)
				// A long settle: the charger's raise is paced.
				card.w.idle()
				card.w.solarOf(c.solar)
				card.w.r.advance(15 * time.Minute)
				ch, _ := card.paired()
				device := w.r.cp.DrawW(w.r.vclk.Now())
				if !within(ch.DrawW, device, 60) || ch.State != "running" {
					t.Errorf("the card shows the charger %v, the device draws %.0f W", ch, device)
				}
				if c.full {
					if ch.Reason != fullDrawWords || !within(ch.DrawW, 7360, 60) {
						t.Errorf("at %.0f W of solar the charger is %v, want 7360 W and %q", c.solar, ch, fullDrawWords)
					}
					return
				}
				if ch.Reason == fullDrawWords || ch.Reason != hysteresisWords || ch.DrawW >= 7360-60 || ch.DrawW <= 0 {
					t.Errorf("at %.0f W of solar the charger is %v, want one step under 7360 W and %q", c.solar, ch, hysteresisWords)
				}
			})
		})
	}
}

var untilClock = regexp.MustCompile(`until (\d\d):(\d\d):(\d\d) `)

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT: a heater held by a device
// protection, its minimum off time tightened on its installation entry to
// outlast the sustained-surplus and response-time waits, reads that the
// protection holds it, and when it ends, at a decision paired with the loads'
// own measurements. One control step before the time it ends it still reads
// the protection (near-miss); at that time it does not (boundary).
func TestHeaterHeldByItsProtectionReadsItUntilItEnds(t *testing.T) {
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	w := newPolicyWalk(t, filePolicy)
	// Tightened after the commissioning check, which a longer wait keeps valid.
	raw, err := os.ReadFile(w.r.path)
	b := string(raw)
	if err != nil {
		t.Fatal(err)
	}
	const entry = "    base_topic: home/heater/\n"
	if !strings.Contains(b, entry) {
		t.Fatal("the heater's installation entry was not found")
	}
	if err := os.WriteFile(w.r.path, []byte(strings.Replace(b, entry, entry+"    protections:\n      min_off: "+limitsMinOff.String()+"\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	w.run(func() {
		w.r.pubOn = true
		started := w.r.vclk.Now()
		c := newCard(w)
		// The heater first, with solar that covers its start from the outset.
		if pv, a := c.askPolicy(policyJSON(heaterFirst, "")); !pv.Accepted || !a.Accepted {
			t.Fatalf("heater first: preview %+v, change %+v", pv, a)
		}
		w.solarOf(3000)
		w.r.advance(4 * time.Minute)
		_, h := c.paired()
		device := w.r.heaterDrawW(w.r.vclk.Now())
		m := untilClock.FindStringSubmatch(h.Reason)
		if h.State != "held" || h.DrawW != 0 || device != 0 || !strings.HasPrefix(h.Reason, protectionWords) || m == nil {
			t.Fatalf("the heater is %v (the device draws %.0f W), want it held at 0 W by %q until a time", h, device, protectionWords)
		}
		now := w.r.vclk.Now()
		end := time.Date(now.Year(), now.Month(), now.Day(), atoi(m[1]), atoi(m[2]), atoi(m[3]), 0, now.Location())
		step := w.r.step
		// The protection counts from the first decision, which found the heater
		// stopped, for the minimum off time the entry declares.
		if end.Sub(started) != limitsMinOff {
			t.Fatalf("the protection ends at %v, %v after the program began; want the declared %v", end, end.Sub(started), limitsMinOff)
		}
		if !end.After(now.Add(step)) {
			t.Fatalf("the protection ends at %v, not after the next step from %v", end, now)
		}
		// One step before it ends the protection still holds the heater.
		w.r.advance(end.Sub(now) - step)
		c.caughtUp()
		h = c.shown("heater")
		if isInterim(h) {
			t.Fatalf("the decision one step before %v is not paired with the loads' own measurements: %v", end, h)
		}
		if h.State != "held" || h.DrawW != 0 || !strings.HasPrefix(h.Reason, protectionWords) || !strings.Contains(h.Reason, m[0]) {
			t.Errorf("one step before %v the heater is %v, want it held by the protection until then", end, h)
		}
		// At the time it ends it does not: that decision starts the heater, so it
		// waits for the heater's own measurement of the start, and the next one
		// paired with it shows the heater running.
		w.r.advance(step)
		c.caughtUp()
		h = c.shown("heater")
		if says(h.Reason, "protection") || h.Reason == fullDrawWords {
			t.Errorf("at %v the heater is %v, want no protection read", end, h)
		}
		if _, h = c.paired(); says(h.Reason, "protection") {
			t.Errorf("the first decision paired with the loads' own measurements after %v reads %v, want no protection read", end, h)
		}
		w.r.advance(4 * time.Minute)
		_, h = c.paired()
		device = w.r.heaterDrawW(w.r.vclk.Now())
		if h.State != "running" || !drawsAsDevice(h.DrawW, device, 2000) || says(h.Reason, "protection") {
			t.Errorf("after %v the heater is %v (the device draws %.0f W), want it running at 2000 W with no protection read", end, h, device)
		}
	})
}

func atoi(s string) int {
	n := 0
	for _, r := range s {
		n = n*10 + int(r-'0')
	}
	return n
}
