package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// REQ-NO-OVERSTATED-SURPLUS-001.C2: several commands a commissioning check
// sends to a load between two decisions all reach the loop, and the load's held
// state after them is the one they leave in the order sent, each at its own send
// time: the last command is the command in force, the earlier ones stay in the
// record the other loads' mid-change readings are judged from (positive: a raise
// then a lower; a fold in any other order, or of only the last, leaves a
// different record). Near-miss: a single command is held as it was sent.
func TestSeveralCheckCommandsBetweenDecisionsAreHeldInTheOrderSent(t *testing.T) {
	type cmd struct {
		after time.Duration
		w     float64
	}
	for _, c := range []struct {
		name string
		cmds []cmd
	}{
		{"positive: a raise then a lower", []cmd{{0, 2000}, {2 * time.Second, 4000}, {2 * time.Second, 3000}}},
		{"near-miss: one command", []cmd{{0, 3000}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			both := daytime("car solar", "car") + daytime("van solar", "van")
			p := newPair(t, both, "", "    - {load: car, demand: car solar}\n    - {load: van, demand: van solar}\n")
			p.site.SetHouse(simsite.Constant(500))
			p.site.SetSolar(simsite.Constant(12000))
			// The van has settled and reported before the check holds it.
			p.loop.Start()
			stop := p.site.Meter(5*time.Second, func(_ site.Reading) { p.loop.Measured() })
			p.clock.Advance(10 * time.Minute)
			stop()
			release, err := p.paths.Commissioning.Claim("van")
			if err != nil {
				t.Fatal(err)
			}
			var sentAt []time.Time
			for _, k := range c.cmds {
				p.clock.Advance(k.after)
				ps := p.paths.Commissioning.Pass([]load.Issued{{Load: "van", Command: load.Command{Kind: load.Level, W: k.w}}},
					p.paths.Commissioning.Snapshot(), nil)
				if ps[0].Held() {
					t.Fatalf("the gate held the check's %v W back (%s)", k.w, ps[0].Reason())
				}
				// The independent safety check is told of the command, as the load now
				// follows it.
				snap := p.paths.Commissioning.Snapshot()
				p.rec["van"].check.Follow(ps[0].Command().Core(snap.Config("van").Levels()), p.clock.Now())
				sentAt = append(sentAt, p.clock.Now())
			}
			n0 := len(sentAt)
			release()
			// The first decision after the last command (the one at start came before).
			p.clock.Advance(time.Second)
			p.loop.Measured()
			p.loop.Stop()
			ds := p.rec["van"].decisions()
			if len(ds) < 2 || !ds[len(ds)-1].at.After(sentAt[n0-1]) {
				t.Fatal("the van was not decided after the check ended")
			}
			got := ds[len(ds)-1].prev.Control.Commands
			// The record ends with the commands in the order sent, each at its time.
			n := len(c.cmds)
			if len(got) < n {
				t.Fatalf("the held record has %d commands, want the last %d sent: %+v", len(got), n, got)
			}
			for i, k := range c.cmds {
				e := got[len(got)-n+i]
				if !e.At.Equal(sentAt[i]) || e.W != k.w {
					t.Errorf("held command %d is %v W at %v, want %v W at %v (record %+v)", i, e.W, e.At.Sub(sentAt[0]), k.w, sentAt[i].Sub(sentAt[0]), got)
				}
			}
		})
	}
}
