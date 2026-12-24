package simprofile_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/load"
)

// REQ-COMMISSIONING-CHECK-001.C3: a check of an on/off load stopped inside its
// minimum off time sends no start before that time ends, starts it at the poll
// on which it ends, and ends with the load off.
func TestACheckOfAnOnOffLoadWaitsOutItsMinimumOffTime(t *testing.T) {
	const minOff = 2 * time.Minute
	// Before its first start the check steps the load off, which takes it up
	// to half a minute. A check whose off step is done before the time ends
	// starts the load on the poll on which it ends.
	for _, c := range []struct {
		name   string
		after  time.Duration // how long after the stop the check begins
		onPoll bool          // the start is due on the poll on which the time ends
	}{
		{"well inside the minimum off time", 30 * time.Second, true},
		{"half a minute short of the minimum off time", minOff - 30*time.Second, true},
		{"a second short of the minimum off time", minOff - time.Second, false},
		{"at the minimum off time", minOff, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, [3]string{"sw.yaml", "min_off: 1s", "min_off: 2m"})
			dev := r.fleet.Device("sw")
			// A load found stopped is taken as just stopped, so the setup's own
			// start waits out the minimum off time.
			r.sleep(30 * time.Second)
			r.paths.Commissioning.Pass(nil, r.paths.Commissioning.Snapshot(), nil)
			r.sleep(minOff + time.Second)
			// The stop is one the system makes, through the one gate, which
			// records it at the time it is commanded.
			command := func(on bool) {
				t.Helper()
				p := r.paths.Commissioning.Pass([]load.Issued{{Load: "sw", Command: load.Command{Kind: load.OnOff, W: map[bool]float64{true: 2000}[on]}}},
					r.paths.Commissioning.Snapshot(), nil)[0]
				if p.Held() || p.Reason() != "" {
					t.Fatalf("the setup command on=%v was not passed: %v %q", on, p.Command(), p.Reason())
				}
			}
			command(true)
			r.sleep(30 * time.Second)
			command(false)
			stopped := r.clk.Now()
			r.sleep(25 * time.Second)
			if rep, _ := r.paths.Control.Snapshot().Report("sw"); rep.RunState != protect.Stopped {
				t.Fatalf("the setup left the load %v, want stopped", rep.RunState)
			}
			earlier := len(dev.Commands())
			r.sleep(c.after - 25*time.Second)

			var first time.Time
			note := func() {
				r.a.Quiesce() // the command just sent has reached the device
				if first.IsZero() && slices.Contains(dev.Commands()[earlier:], "ON") {
					first = r.clk.Now()
				}
			}
			rec := commission.Run(context.Background(), commission.Env{Path: r.paths.Commissioning, Load: "sw", Sleep: func(d time.Duration) {
				note()
				r.sleep(d)
			}})
			if !rec.Passed {
				t.Fatalf("the check did not pass: %v\n%s", kinds(rec), commission.Report("sw", rec, "site.yaml"))
			}
			if first.IsZero() {
				t.Fatal("the check never commanded a start")
			}
			since := first.Sub(stopped)
			if since < minOff {
				t.Errorf("a start was sent %s after the stop, inside the minimum off time of %s", since, minOff)
			}
			if c.onPoll && since != minOff {
				t.Errorf("the start was sent %s after the stop, want on the poll on which the minimum off time of %s ends", since, minOff)
			}
			if got := dev.Commands(); got[len(got)-1] != "OFF" {
				t.Errorf("the last command was %q, want OFF", got[len(got)-1])
			}
			r.sleep(30 * time.Second)
			if w := dev.DrawW(r.clk.Now()); w != 0 {
				t.Errorf("the load was left drawing %.0f W after the check", w)
			}
		})
	}
}
