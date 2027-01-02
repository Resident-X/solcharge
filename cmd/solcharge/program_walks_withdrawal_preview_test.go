package main

import (
	"testing"
	"time"
)

// The withdrawal-preview walks: each withdrawal is previewed to the whole
// program, its words and expected after-state read from the latest-answers
// entity, then sent for real and judged by what the charger draws and what the
// program publishes of it (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY,
// DEC-HA-CARD-AND-ANSWERED-COMMANDS).

// chargerAfter is the charger as published once a withdrawal has taken effect:
// its draw, the source and name of the demand it serves, and its reason.
type chargerAfter struct {
	DrawW                  float64
	Source, Demand, Reason string
}

// chargerNow is the charger at a decision paired with the loads' own
// measurements.
func (c *card) chargerNow() chargerAfter {
	c.w.t.Helper()
	charger, _ := c.paired()
	return chargerAfter{DrawW: charger.DrawW, Source: c.view.get("solcharge/load/charger/demand_source"),
		Demand: c.view.get("solcharge/load/charger/demand"), Reason: charger.Reason}
}

// matches is whether the charger is as want says: the draw within the meter's
// tolerance and everything published exactly.
func (a chargerAfter) matches(want chargerAfter) bool {
	return within(a.DrawW, want.DrawW, 60) && a.Source == want.Source && a.Demand == want.Demand && a.Reason == want.Reason
}

// OBL-USABILITY-001.C3: a person previewing each withdrawal (of a target, a
// forced run and a stop) is told exactly what governs afterwards, and the load
// then does that once the same withdrawal is sent for real: its draw, the
// published source, the demand and the reason. Each is walked with a standing
// demand governing and with none covering at the time, and one with no
// standing demand for the load at all. The words and expected after-state are
// compared whole, so a preview saying anything else fails.
func TestEachWithdrawalIsPreviewedInTheWordsTheLoadThenBearsOut(t *testing.T) {
	if testing.Short() {
		t.Skip(slowWalk)
	}
	const command = "solcharge/load/charger/command"
	covers := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
		clauseDemand("charge", "charger", everyDay), clauseDemand("hot", "heater", weekendOnly))
	noneCovers := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
		clauseDemand("charge", "charger", weekendOnly), clauseDemand("hot", "heater", weekendOnly))
	noneAtAll := clauseDoc("", rank("heater", "hot"), clauseDemand("hot", "heater", weekendOnly))

	const (
		governed = `The standing demand "charge" then governs the load.`
		off      = "No standing demand covers now. The load is off."
		own      = "No standing demand governs it. It runs as the installation's own settings say."
	)
	forced := func(*policyWalk) string { return `"command":"forced_run","power_w":4600,"minutes":60` }
	urgent := func(w *policyWalk) string {
		return `"command":"target","kwh":20,"by":"` + w.r.vclk.Now().Add(time.Hour).Format(time.RFC3339) + `"`
	}
	stop := func(*policyWalk) string { return `"command":"stop"` }

	const (
		short  = "There is not enough surplus for this load to draw more right now."
		offWhy = "No standing demand covers this time. The load is off."
		notFar = "Surplus is not far enough above the level to raise the load."
	)
	served := chargerAfter{DrawW: 1955, Source: "standing policy", Demand: "charge", Reason: short}
	offNow := chargerAfter{DrawW: 0, Source: "none", Demand: "none", Reason: offWhy}
	// With no standing demand of its own the load runs on surplus, named by none.
	unnamed := chargerAfter{DrawW: 1955, Source: "none", Demand: "none", Reason: short}
	// A load resumed from a stop starts below the whole surplus and has not risen.
	resumed := chargerAfter{DrawW: 1840, Source: "standing policy", Demand: "charge", Reason: notFar}
	for _, c := range []struct {
		name, doc, kind, words, after string
		request                       func(*policyWalk) string
		before                        float64
		want                          chargerAfter
	}{
		{"forced run, a demand governs", covers, "forced_run", "Withdraws the forced run.", governed, forced, 4600, served},
		{"forced run, none covers", noneCovers, "forced_run", "Withdraws the forced run.", off, forced, 4600, offNow},
		{"forced run, no standing demand", noneAtAll, "forced_run", "Withdraws the forced run.", own, forced, 4600, unnamed},
		{"target, a demand governs", covers, "target", "Withdraws the target.", governed, urgent, 7360, served},
		{"target, none covers", noneCovers, "target", "Withdraws the target.", off, urgent, 7360, offNow},
		{"stop, a demand governs", covers, "stop", "Withdraws the stop.", governed, stop, 0, resumed},
		{"stop, none covers", noneCovers, "stop", "Withdraws the stop.", off, stop, 0, offNow},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			w.run(func() {
				w.r.pubOn = true
				card := newCard(w)
				w.solarOf(2500)
				if pv, a := card.askPolicy(c.doc); !pv.Accepted || !a.Accepted {
					t.Fatalf("the policy: preview %+v, change %+v", pv, a)
				}
				w.r.advance(3 * time.Minute)
				if _, a := card.ask("charger", c.request(w)); !a.Accepted {
					t.Fatalf("the request was answered %+v", a)
				}
				w.r.advance(3 * time.Minute)
				held := card.chargerNow()
				if !within(held.DrawW, c.before, 60) {
					t.Fatalf("with the request in force the charger draws %.0f W, want %.0f W (%q)", held.DrawW, c.before, held.Reason)
				}

				body := `"command":"withdraw","request":"` + c.kind + `"`
				pv := card.previewOnly(command, body)
				if want := c.words + " " + c.after; !pv.Accepted || !pv.Preview || pv.Words != want {
					t.Errorf("the preview says %q, want %q", pv.Words, want)
				}
				if pv.Expected["after"] != c.after || pv.Expected["outcome"] != "withdrawn" {
					t.Errorf("the preview expects %v, want withdrawn with after %q", pv.Expected, c.after)
				}
				if _, a := card.ask("charger", body); !a.Accepted {
					t.Fatalf("the withdrawal was answered %+v", a)
				}
				w.r.advance(8 * time.Minute)
				got := card.chargerNow()
				if device := w.r.cp.DrawW(w.r.vclk.Now()); !got.matches(c.want) || !drawsAsDevice(got.DrawW, device, c.want.DrawW) {
					t.Errorf("after the withdrawal the charger is %+v, want %+v (device %.0f W)", got, c.want, device)
				}
			})
		})
	}
}
