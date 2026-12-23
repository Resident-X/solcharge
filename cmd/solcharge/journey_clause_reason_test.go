package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The words the card shows for the reasons the walk judges by their sentence.
const (
	notLastedWords   = "Surplus has not lasted long enough, or its allowance without it is spent. The load is not started or kept on."
	notEnoughWords   = "The newest site measurement does not leave enough surplus."
	staleWords       = "A measurement it relies on is out of date. Nothing is started or raised."
	requestWords     = "A one-off request sets the load."
	unavailableWords = "The load is not available, so it stays off."
	noDemandWords    = "No standing demand covers this time. The load is off."
)

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT: each load shows its state,
// its draw, read from its own entity and matching the device's, and the
// constraint behind the decision in words, each read at a decision paired with
// the loads' own measurements. The charger: just under the solar of 1972 W at
// which it starts (its 1380 W floor with the export margin and the rise
// hysteresis, beside the house's 400 W) it is held at 0 W because the newest
// measurement does not leave enough surplus, and at it it runs at 1380 W; before
// that surplus has lasted it is held for it; a higher-ranked demand and a shared
// rank hold it at 0 W, naming the heater and the rank (their sentences are the
// wording item's); a forced run sets it, the peak-import cap holds it down,
// stale site readings hold it, and it is off unplugged and with no demand
// today. The heater: held for surplus that has not lasted, held at 0 W by the
// charger's higher-ranked demand and by its shared rank, and running on stale
// site readings says so.
func TestEachLoadShowsItsStateDrawAndReasonInWords(t *testing.T) {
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
		now := func() time.Time { return w.r.vclk.Now() }
		// is judges a load as the card shows it: its state, its draw against the
		// device's own and the draw wanted, and its reason.
		is := func(what string, v loadView, device float64, state string, drawW float64, reason func(string) bool) {
			if v.State != state || !drawsAsDevice(v.DrawW, device, drawW) || !reason(v.Reason) {
				fail("%s: the card shows %v (the device draws %.0f W), want %s at %.0f W", what, v, device, state, drawW)
			}
		}
		// A shared rank names the other load and its rank, and is not the
		// higher-ranked-demand reason, which also contains "rank".
		rankShared := func(other string) func(string) bool {
			return func(s string) bool { return says(s, "rank") && says(s, other) && !says(s, "higher-ranked") }
		}
		words := func(want string) func(string) bool { return func(s string) bool { return s == want } }
		names := func(parts ...string) func(string) bool {
			return func(s string) bool {
				for _, p := range parts {
					if !says(s, p) {
						return false
					}
				}
				return true
			}
		}
		policy := func(what, doc string) {
			if pv, a := c.askPolicy(doc); !pv.Accepted || !a.Accepted {
				fail("%s: preview %+v, change %+v", what, pv, a)
			}
		}
		cp, heater := func() float64 { return w.r.cp.DrawW(now()) }, func() float64 { return w.r.heaterDrawW(now()) }

		// --- The charger's start (the file's order: charger first). Just under:
		// held, nothing drawn, not enough surplus.
		ch, _ := c.settledAt(1971)
		is("the charger just under its start", ch, cp(), "held", 0, words(notEnoughWords))
		// At it: before the surplus has lasted the charger is held for it, and
		// once it has the charger runs at its floor; the heater is held by the
		// charger's higher-ranked demand.
		w.idle()
		w.solarOf(1972)
		w.r.advance(w.r.step)
		ch, h := c.paired()
		_ = h // the heater is judged once the charger has started
		is("the charger before its surplus has lasted", ch, cp(), "held", 0, words(notLastedWords))
		w.r.advance(4 * time.Minute)
		ch, h = c.paired()
		is("the charger at its start", ch, cp(), "running", 1380, words(notEnoughWords))
		is("the heater below the charger's demand", h, heater(), "held", 0, names("higher-ranked demand", "charger"))

		// --- Heater first, sent from the card: the heater is held until its
		// surplus has lasted, and then the charger is held by its demand.
		w.idle()
		policy("heater first", policyJSON(heaterFirst, ""))
		w.solarOf(2500)
		w.r.advance(w.r.step)
		_, h = c.paired()
		is("the heater before its surplus has lasted", h, heater(), "held", 0, words(notLastedWords))
		w.r.advance(4 * time.Minute)
		ch, h = c.paired()
		is("the charger below the heater's demand", ch, cp(), "held", 0, names("higher-ranked demand", "heater"))
		if h.State != "running" || !drawsAsDevice(h.DrawW, heater(), 2000) {
			fail("heater first at 2500 W of solar the heater is %v", h)
		}
		// Stale site readings: neither load is started or raised, and each says
		// so; the running heater keeps its draw.
		w.r.pubOn = false
		w.r.advance(90 * time.Second)
		ch, h = c.paired()
		is("the charger on stale site readings", ch, cp(), "held", 0, words(staleWords))
		is("the heater on stale site readings", h, heater(), "running", 2000, words(staleWords))
		w.r.pubOn = true

		// --- Equal shares: the stopped member is held by the rank it shares.
		policy("equal shares", policyJSON(equalGroup, ""))
		ch, _ = c.settledAt(2500)
		is("the charger sharing the heater's rank", ch, cp(), "held", 0, rankShared("heater"))
		_, h = c.settledAt(4499)
		is("the heater sharing the charger's rank", h, heater(), "held", 0, rankShared("charger"))

		// --- A forced run sets the charger; the peak-import cap holds it down.
		w.idle()
		policy("the household's limits", walkDoc(chargerFirst, oneOffLimits, ""))
		if _, a := c.ask("charger", `"command":"forced_run","power_w":4600,"minutes":60`); !a.Accepted {
			fail("a forced run of 4600 W was answered %+v", a)
		}
		w.r.advance(3 * time.Minute)
		ch, _ = c.paired()
		is("the charger in a forced run", ch, cp(), "running", 4600, func(s string) bool { return strings.HasPrefix(s, requestWords) })
		policy("a peak-import cap of 2000 W", walkDoc(chargerFirst, oneOffLimits+`"peak_import_cap_w":2000,`, ""))
		w.r.advance(3 * time.Minute)
		ch, _ = c.paired()
		// REQ-LIMITED-FORCED-RUN-002.C1: the run says it is limited, and by which limit.
		is("the charger at the import cap", ch, cp(), "running", 1495, func(s string) bool {
			return strings.HasPrefix(s, "The forced run is limited to 1.495 kW by the policy's peak-import cap. It holds until ")
		})
		if _, a := c.ask("charger", `"command":"withdraw","request":"forced_run"`); !a.Accepted {
			fail("withdrawing the forced run was answered %+v", a)
		}
		policy("no cap", walkDoc(chargerFirst, "", ""))

		// --- Unplugged, the charger is not available.
		w.r.cp.Plug(false)
		w.r.advance(time.Minute)
		ch, _ = c.paired()
		is("the charger unplugged", ch, cp(), "held", 0, words(unavailableWords))
		w.r.cp.Plug(true)

		// --- A demand of the weekend only: on the rig's Monday no demand covers
		// the charger.
		w.solarOf(4000)
		policy("the charger at the weekend only", clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", weekendOnly), clauseDemand("hot", "heater", everyDay)))
		w.r.advance(2 * time.Minute)
		ch, _ = c.paired()
		is("the charger with no demand today", ch, cp(), "off", 0, words(noDemandWords))
	})
	for _, f := range failures {
		t.Error(f)
	}
}
