package main

import (
	"fmt"
	"testing"
	"time"
)

// settledAt has both loads stopped, then the site generating solar watts (the
// surplus is that less the house's 400 W), and gives each load as the card
// shows it at the decision paired with the loads' own measurements once the
// start has had time to settle.
func (c *card) settledAt(solar float64) (charger, heater loadView) {
	c.w.idle()
	c.w.solarOf(solar)
	c.w.r.advance(4 * time.Minute)
	return c.paired()
}

// JRN-SET-POLICY-001.C8, DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS:
// the owner orders the two competing demands, or lets them share a rank equally
// or by weight, each change previewed and sent from the card, and the order or
// share decides the surplus at which the heater starts. The heater starts on a
// surplus of its 2000 W with the configured 100 W export margin, so on solar of
// 2500 W beside the house's 400 W, once no higher-ranked demand holds that
// surplus. Heater first: it starts at 2500 W and not at 2499 W, where the
// charger takes the surplus it cannot use. Charger first: it starts only once
// the charger has its full 7360 W, at 9860 W and not at 9859 W. Equal shares:
// from both stopped it starts alone at 2500 W and not at 2499 W; where the
// charger can use its half it takes the surplus, so the heater starts beside it
// only once its half covers its 2000 W, at 4500 W and not at 4499 W. A weight of
// 2 on the heater: it starts at 2500 W and not at 2499 W and keeps its share at
// 4499 W, where under equal shares it does not run.
func TestOrderAndSharesDecideWhereTheHeaterStarts(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time; it runs on demand for its area and
		// in full once a day against main.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	w := newPolicyWalk(t, filePolicy)
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	w.run(func() {
		w.r.pubOn = true
		c := newCard(w)
		order := func(what, priority string) {
			w.idle()
			if pv, a := c.askPolicy(policyJSON(priority, "")); !pv.Accepted || !pv.Preview || !a.Accepted || a.Preview {
				fail("%s: preview %+v, change %+v", what, pv, a)
			}
		}
		running := func(v loadView, want float64) bool { return v.State == "running" && within(v.DrawW, want, 60) }
		stopped := func(v loadView) bool { return v.State != "running" && v.DrawW == 0 }
		// starts judges the heater just under the solar at which it starts and
		// at it, and gives the charger as it is just under.
		starts := func(what string, at float64) (chargerUnder loadView) {
			ch, h := c.settledAt(at - 1)
			if !stopped(h) {
				fail("%s: at %.0f W of solar the heater is %v (charger %v), want it not started", what, at-1, h, ch)
			}
			if ch, h := c.settledAt(at); !running(h, 2000) {
				fail("%s: at %.0f W of solar the heater is %v (charger %v), want it running at 2000 W", what, at, h, ch)
			}
			return ch
		}

		order("heater first", heaterFirst)
		// Just under, the surplus the heater cannot use goes to the charger.
		if ch := starts("heater first", 2500); ch.State != "running" || ch.DrawW <= 0 {
			fail("heater first: at 2499 W of solar the charger is %v, want it running on the surplus the heater cannot use", ch)
		}

		order("charger first", chargerFirst)
		if ch := starts("charger first", 9860); !running(ch, 7360) {
			fail("charger first: at 9859 W of solar the charger is %v, want it at its full 7360 W", ch)
		}

		order("equal shares", equalGroup)
		starts("equal shares, from both stopped", 2500)
		if ch := starts("equal shares, beside the charger", 4500); ch.State != "running" || ch.DrawW <= 0 {
			fail("equal shares: at 4499 W of solar the charger is %v, want it alone on the surplus", ch)
		}

		order("weighted shares", weightedGroup)
		starts("weighted shares", 2500)
		if _, h := c.settledAt(4499); !running(h, 2000) {
			fail("weighted shares: at 4499 W of solar the heater is %v, want it keeping its weighted share", h)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}
