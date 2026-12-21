package main

import (
	"strings"
	"testing"
	"time"
)

// JRN-OUTAGE-001.C2, REQ-SELF-STOPPED-LOAD-001.C3, REQ-HA-ALERTS-001.C1,
// DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY: the whole program over a real
// broker, with the simulated on/off device reached through its profile (which
// maps a satisfied report), read where the household reads it: a load that
// stops by itself and follows each restart is alerted, on its device, as
// stopping by itself at the last self-stop that reaches the configured number
// (three in an hour) and not one before, and the alert clears when the period
// passes with no further self-stop.
func TestWalkALoadThatKeepsStoppingByItselfIsAlertedAndTheAlertClears(t *testing.T) {
	runUnreachableWalk(t, func(w *unreachableWalk) {
		const alerts = "solcharge/load/onoff-device/alerts"
		dev, other := w.fleet.Device("onoff-device"), w.fleet.Device("device")
		// The other load is out of the way, so the surplus is this load's.
		other.SetUnavailable(true)
		other.Report()
		w.advance(20 * time.Minute)
		if got := dev.DrawW(w.vclk.Now()); got != 2000 {
			t.Fatalf("the load draws %.0f W before it stops by itself, want 2000 W", got)
		}
		var firstStop time.Time
		for i := 1; i <= 3; i++ {
			if i == 1 {
				firstStop = w.vclk.Now()
			}
			dev.ChangeByItself(false)
			w.advance(10 * time.Minute)
			if got := dev.DrawW(w.vclk.Now()); got != 2000 {
				t.Fatalf("self-stop %d: the load draws %.0f W after its restart, want 2000 W", i, got)
			}
			count, attrs := w.v.seen[alerts], w.v.seen[alerts+"/attributes"]
			if i < 3 {
				if (count != "" && count != "0") || strings.Contains(attrs, "keeps-stopping") {
					t.Fatalf("self-stop %d: alerts %q %s, want none one short of the number", i, count, attrs)
				}
				continue
			}
			w.waitFor("the alert that the load keeps stopping by itself", func() bool {
				return strings.Contains(w.v.seen[alerts+"/attributes"], `"kind":"keeps-stopping"`)
			})
			if attrs := w.v.seen[alerts+"/attributes"]; !strings.Contains(attrs, "keeps stopping by itself") {
				t.Errorf("the alert is %s, want it in words as stopping by itself", attrs)
			}
		}
		// The alert clears once the period has passed with no further self-stop.
		w.advance(firstStop.Add(time.Hour).Sub(w.vclk.Now()) + time.Minute)
		w.waitFor("the alert cleared", func() bool { return w.v.seen[alerts] == "0" })
	}, "  retry_count: 5\n  retry_interval: 1m\n  self_stop_count: 3\n  self_stop_period: 1h\n")
}
