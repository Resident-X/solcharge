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
	if inOwnProcess(t) {
		return
	}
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

// REQ-SELF-STOPPED-LOAD-001.C3, REQ-HA-ALERTS-001.C1: the alert that a load keeps
// stopping by itself says, in words the household reads on its device, when the
// load is restarted, while it awaits its restart.
func TestWalkTheKeepsStoppingAlertSaysWhenTheLoadIsRestarted(t *testing.T) {
	runUnreachableWalkWith(t, longMinOff(t), func(w *unreachableWalk) {
		const alerts = "solcharge/load/onoff-device/alerts"
		dev, other := w.fleet.Device("onoff-device"), w.fleet.Device("device")
		other.SetUnavailable(true)
		other.Report()
		w.advance(20 * time.Minute)
		for i := 1; i <= 3; i++ {
			dev.ChangeByItself(false)
			dev.Report()
			if i < 3 {
				w.advance(10 * time.Minute)
			}
		}
		w.advance(5 * time.Second)
		w.waitFor("the alert that the load keeps stopping by itself, with its restart", func() bool {
			return strings.Contains(w.v.seen[alerts+"/attributes"], `"kind":"keeps-stopping"`)
		})
		attrs := w.v.seen[alerts+"/attributes"]
		if !strings.Contains(attrs, "keeps stopping by itself") || !strings.Contains(attrs, "restarted") {
			t.Errorf("the alert is %s, want it said that the load keeps stopping by itself and when it is restarted", attrs)
		}
		if !strings.Contains(attrs, "restarted no earlier than 13:") {
			t.Errorf("the alert is %s, want the time of the restart in it", attrs)
		}
	}, "  retry_count: 5\n  retry_interval: 1m\n  self_stop_count: 3\n  self_stop_period: 1h\n")
}

// REQ-SELF-STOPPED-LOAD-001.C3: a load whose own report cannot tell a finished
// cycle from a trip (its profile maps no satisfied report), stopping by itself
// the configured number of times in the period, is shown on its device as
// stopped by itself and when it is restarted, and no keeps-stopping alert is
// raised, at the number or after it.
func TestWalkALoadThatCannotTellATripIsShownStoppedByItselfAndNeverAlerted(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	noSatisfied := func(profile string) string {
		const role = "  satisfied:\n    topic: need\n    states: {\"1\": satisfied, \"0\": in-need}\n"
		if !strings.Contains(profile, role) {
			t.Fatal("the on/off profile has no satisfied role to remove")
		}
		return strings.Replace(profile, role, "", 1)
	}
	minOff := longMinOff(t)
	runUnreachableWalkWith(t, func(p string) string { return minOff(noSatisfied(p)) }, func(w *unreachableWalk) {
		const base = "solcharge/load/onoff-device/"
		dev, other := w.fleet.Device("onoff-device"), w.fleet.Device("device")
		other.SetUnavailable(true)
		other.Report()
		w.advance(20 * time.Minute)
		for i := 1; i <= 4; i++ {
			dev.ChangeByItself(false)
			dev.Report()
			w.advance(5 * time.Second)
			said := func() bool {
				r := w.get(base + "reason")
				return strings.Contains(r, "The load stopped by itself.") && (strings.Contains(r, "lasts until 1") || strings.Contains(r, "restarted no earlier than 1"))
			}
			for n := 0; !said() && n < 60; n++ {
				w.advance(time.Second)
				time.Sleep(20 * time.Millisecond)
			}
			if !said() {
				t.Fatalf("self-stop %d: the load is shown as %q, want it said it stopped by itself and when it is restarted", i, w.v.seen[base+"reason"])
			}
			if count, attrs := w.v.seen[base+"alerts"], w.v.seen[base+"alerts/attributes"]; (count != "" && count != "0") || strings.Contains(attrs, "keeps-stopping") {
				t.Fatalf("self-stop %d: alerts %q %s, want none for a load that cannot tell a trip", i, count, attrs)
			}
			for waited := 0; dev.DrawW(w.vclk.Now()) != 2000; waited++ {
				if waited > 20 {
					t.Fatalf("self-stop %d: the load was not restarted within 20 minutes", i)
				}
				w.advance(time.Minute)
			}
			w.advance(time.Minute)
		}
	}, "  retry_count: 5\n  retry_interval: 1m\n  self_stop_count: 3\n  self_stop_period: 1h\n")
}

// longMinOff lengthens the on/off profile's minimum off time to five minutes, so
// a self-stopped load awaits its restart long enough to be read.
func longMinOff(t *testing.T) func(string) string {
	return func(profile string) string {
		if !strings.Contains(profile, "min_off: 1s") {
			t.Fatal("the example on/off profile declares no minimum off time to lengthen")
		}
		return strings.Replace(profile, "min_off: 1s", "min_off: 5m", 1)
	}
}
