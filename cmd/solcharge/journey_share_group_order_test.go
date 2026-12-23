package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

const (
	hotThenCharge = `{"group":[{"load":"heater","demand":"hot"},{"load":"charger","demand":"charge"}]}`
	chargeThenHot = `{"group":[{"load":"charger","demand":"charge"},{"load":"heater","demand":"hot"}]}`
)

// groupMembers lists the demands of the first share group of a published
// standing policy in the order the document gives them.
func groupMembers(doc string) ([]string, error) {
	var p struct {
		Policy struct {
			Priority []struct {
				Group []struct {
					Demand string `json:"demand"`
				} `json:"group"`
			} `json:"priority"`
		} `json:"policy"`
	}
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		return nil, err
	}
	for _, e := range p.Policy.Priority {
		if len(e.Group) > 0 {
			var out []string
			for _, m := range e.Group {
				out = append(out, m.Demand)
			}
			return out, nil
		}
	}
	return nil, fmt.Errorf("no share group in %s", doc)
}

// JRN-SET-POLICY-001.C8, DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS:
// the order the owner saves inside a share group is the order the published
// standing policy lists its members in, live and after a restart, and the
// listed order changes no draw. Each of the two orders is walked across its own
// restart, the retained policy topic cleared between runs as a broker restart
// would, so the restarted program's own publish is what is read.
func TestShareGroupOrderIsPublishedAsSavedLiveAndAfterRestart(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	cases := []struct {
		name  string
		group string
		want  []string
	}{
		{"heater listed first", hotThenCharge, []string{"hot", "charge"}},
		{"charger listed first", chargeThenHot, []string{"charge", "hot"}},
	}
	type draws struct{ ch, h float64 }
	var live, restarted []draws
	for _, tc := range cases {
		tc := tc
		// Each order has a rig of its own, as each rig patches the program's links
		// for the length of its test.
		t.Run(tc.name, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			r := w.r
			var failures []string
			fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
			sameOrder := func(what, doc string) {
				got, err := groupMembers(doc)
				if err != nil || len(got) != len(tc.want) || got[0] != tc.want[0] || got[1] != tc.want[1] {
					fail("%s: %s: the published group lists %v (%v), want %v", tc.name, what, got, err, tc.want)
				}
			}
			nonEmpty := func(s string) bool { return s != "" }
			var d draws
			w.run(func() {
				r.pubOn = true
				c := newCard(w)
				w.idle()
				if pv, a := c.askPolicy(walkDoc(tc.group, "", "")); !pv.Accepted || !pv.Preview || !a.Accepted || a.Preview {
					fail("%s: preview %+v, change %+v", tc.name, pv, a)
				}
				doc, ok := c.is("solcharge/site/policy", func(s string) bool {
					m, err := groupMembers(s)
					return err == nil && len(m) == 2 && m[0] == tc.want[0]
				})
				if !ok {
					fail("%s: live: the published policy never listed %v first: %s", tc.name, tc.want, doc)
				}
				sameOrder("live", doc)
				w.solarOf(6000)
				d.ch, d.h = w.drawsAfter(5 * time.Minute)
				live = append(live, d)
			})
			r.vclk.Advance(time.Second)
			// A broker restart drops the retained policy; the program's own publish
			// after its restart is what is judged, never the previous run's message.
			r.b.Publish(t, "solcharge/site/policy", nil, true)
			r.cp.Plug(true)
			w.run(func() {
				r.pubOn = true
				c := newCard(w)
				doc, ok := c.is("solcharge/site/policy", nonEmpty)
				if !ok {
					fail("%s: after a restart the program published no policy", tc.name)
				}
				sameOrder("after a restart", doc)
				w.idle()
				w.solarOf(6000)
				d.ch, d.h = w.drawsAfter(5 * time.Minute)
				restarted = append(restarted, d)
			})
			for _, f := range failures {
				t.Error(f)
			}
		})
	}
	if len(live) != 2 || len(restarted) != 2 {
		t.Fatalf("draws were read %d live and %d restarted times, want 2 of each", len(live), len(restarted))
	}
	for _, d := range append(append([]draws{}, live...), restarted...) {
		if d.ch < 100 || d.h < 100 {
			t.Errorf("at 6000 W of solar the charger draws %.0f W and the heater %.0f W, want both drawing", d.ch, d.h)
		}
	}
	for i, d := range []draws{live[1], restarted[0], restarted[1]} {
		if !within(d.ch, live[0].ch, 100) || !within(d.h, live[0].h, 100) {
			t.Errorf("draw set %d is charger %.0f W, heater %.0f W; the first order's is %.0f W and %.0f W: the order changed the allocation", i, d.ch, d.h, live[0].ch, live[0].h)
		}
	}
}
