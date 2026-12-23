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
	// ending within a second before a decision paired with the loads' own measurements.
	limitsMinOff = 10*time.Minute + 10*time.Second
	// limitsPairedAt is when, after the program began, the decision paired with
	// the loads' own measurements falls.
	limitsPairedAt = 10*time.Minute + 11*time.Second
)

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT: the charger at its maximum
// reads, from its own entity at a decision paired with the loads' own
// measurements, that it is at its full draw, with the draw its entity shows
// matching the device's. At ample solar it does (positive), at the solar that
// lifts it to exactly its maximum it does (boundary), and one watt under that
// it draws one step less and reads what holds it instead (near-miss).
func TestChargerAtItsMaximumReadsFullDrawInTheWalk(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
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
				if ch.Reason != hysteresisWords || ch.DrawW >= 7360-60 || ch.DrawW <= 0 {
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
// own measurements. The loads report on their own cadence, so the paired
// decision falls at one moment, 611 s after the program began, and the
// protection's end is placed either side of it: ending just after it (the
// near-miss) the decision still reads the protection until a time, ending just
// before it (the boundary) the decision does not, whatever the second the
// protection ends in.
func TestHeaterHeldByItsProtectionReadsItUntilItEnds(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	for _, c := range []struct {
		name   string
		minOff time.Duration
		holds  bool
	}{
		{"ending just after the decision (near-miss)", limitsMinOff + time.Second, true},
		{"ending just before the decision (boundary)", limitsMinOff, false},
	} {
		t.Run(c.name, func(t *testing.T) {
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
			if err := os.WriteFile(w.r.path, []byte(strings.Replace(b, entry, entry+"    protections:\n      min_off: "+c.minOff.String()+"\n", 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			w.run(func() {
				w.r.pubOn = true
				started := w.r.vclk.Now()
				card := newCard(w)
				// The heater first, with solar that covers its start from the outset.
				if pv, a := card.askPolicy(policyJSON(heaterFirst, "")); !pv.Accepted || !a.Accepted {
					t.Fatalf("heater first: preview %+v, change %+v", pv, a)
				}
				w.solarOf(3000)
				// The decision paired with the loads' own measurements.
				w.r.advance(limitsPairedAt - w.r.vclk.Now().Sub(started))
				card.caughtUp()
				h := card.shown("heater")
				if isInterim(h) {
					t.Fatalf("the decision %v after the program began is not paired with the loads' own measurements: %v", limitsPairedAt, h)
				}
				device := w.r.heaterDrawW(w.r.vclk.Now())
				if c.holds {
					if h.State != "held" || h.DrawW != 0 || device != 0 || !strings.HasPrefix(h.Reason, protectionWords) || !untilClock.MatchString(h.Reason) {
						t.Errorf("the protection ends after this decision, yet the heater is %v (the device draws %.0f W), want it held at 0 W by %q until a time", h, device, protectionWords)
					}
					return
				}
				if says(h.Reason, "protection") || h.Reason == fullDrawWords {
					t.Errorf("the protection ended before this decision, yet the heater is %v, want no protection read", h)
				}
				w.r.advance(4 * time.Minute)
				_, h = card.paired()
				device = w.r.heaterDrawW(w.r.vclk.Now())
				if h.State != "running" || !drawsAsDevice(h.DrawW, device, 2000) || says(h.Reason, "protection") {
					t.Errorf("after the protection the heater is %v (the device draws %.0f W), want it running at 2000 W with no protection read", h, device)
				}
			})
		})
	}
}
