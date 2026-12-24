package main

import (
	"testing"
	"time"
)

// JRN-UNATTENDED-DAY-001.C4, DEC-STOPPED-OCCURRENCE-IS-NOT-A-MISS: in the
// home-automation view a household stop held across a deadline leaves overdue
// off; one withdrawn before the deadline lets it turn on at the deadline, and
// not before; and one given after the deadline turns it off, its withdrawal
// turning it on again.
func TestAHouseholdStopDecidesWhetherAMissedDeadlineShowsAsOverdue(t *testing.T) {
	if testing.Short() {
		t.Skip(slowWalk)
	}
	const stop, withdraw = `"command":"stop"`, `"command":"withdraw","request":"stop"`
	for _, k := range []struct {
		name   string
		script func(deadline time.Time, ask func(string), check func(string, time.Time, string), soon func() time.Time)
	}{
		{"a stop held across the deadline", func(deadline time.Time, ask func(string), check func(string, time.Time, string), soon func() time.Time) {
			ask(stop)
			check("one decision before the deadline", deadline.Add(-time.Second), "OFF")
			check("at the deadline", deadline, "OFF")
			check("a minute past it", deadline.Add(time.Minute), "OFF")
		}},
		{"a stop withdrawn before the deadline", func(deadline time.Time, ask func(string), check func(string, time.Time, string), soon func() time.Time) {
			ask(stop)
			check("with the stop in force", soon(), "OFF")
			ask(withdraw)
			check("one decision before the deadline", deadline.Add(-time.Second), "OFF")
			check("at the deadline", deadline, "ON")
		}},
		{"a stop given after the deadline", func(deadline time.Time, ask func(string), check func(string, time.Time, string), soon func() time.Time) {
			check("past the deadline with no stop", deadline.Add(10*time.Second), "ON")
			ask(stop)
			check("with the stop given", soon(), "OFF")
			ask(withdraw)
			check("with the stop withdrawn", soon(), "ON")
		}},
	} {
		t.Run(k.name, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			w.run(func() {
				w.r.pubOn, w.r.step, w.r.every = true, time.Second, time.Second
				c := newCard(w)
				w.solarOf(0)
				// A deadline demand whose target the minutes to its deadline
				// cannot deliver, in a window that ends well after it.
				deadline := w.r.vclk.Now().Truncate(time.Minute).Add(3 * time.Minute)
				doc := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
					clauseDemand("charge", "charger", edgeAllDays+`,"from":"00:00","until":"`+deadline.Add(10*time.Minute).Format("15:04")+`","target_kwh":1.38,"deadline":"`+deadline.Format("15:04")+`"`),
					clauseDemand("hot", "heater", everyDay))
				if pv, a := c.askPolicy(doc); !pv.Accepted || !a.Accepted {
					t.Fatalf("the policy: preview %+v, change %+v", pv, a)
				}
				ask := func(body string) {
					t.Helper()
					if pv, a := c.ask("charger", body); !pv.Accepted || !a.Accepted {
						t.Fatalf("%s: preview %+v, answer %+v", body, pv, a)
					}
				}
				check := func(what string, x time.Time, want string) {
					t.Helper()
					w.r.advance(x.Sub(w.r.vclk.Now()))
					c.caughtUp()
					if got := c.view.get("solcharge/load/charger/overdue"); got != want {
						t.Errorf("%s: overdue reads %q, want %q", what, got, want)
					}
				}
				k.script(deadline, ask, check, func() time.Time { return w.r.vclk.Now().Add(10 * time.Second) })
			})
		})
	}
}
