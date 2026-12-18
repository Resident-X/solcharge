package main

import (
	"encoding/json"
	"testing"
	"time"
)

// REQ-HA-ALERTS-001.C1, .C2, .C3: the whole program on a simulated device over a
// test broker: a load whose device reports a value that cannot be interpreted is
// shown as an alert on its own device within the configured alert time (30 s by
// default, counted in virtual time), keeps showing it while the cause holds,
// leaves the active list when the cause ends, and is then readable in the site's
// alert history with both times.
func TestWalkAnAlertIsRaisedClearedAndKeptInTheHistory(t *testing.T) {
	runUnreachableWalk(t, func(w *unreachableWalk) {
		const alerts, history = "solcharge/load/device/alerts", "solcharge/site/alert_history"
		count := func(topic string) string { return w.get(topic) }
		w.advance(20 * time.Minute)
		w.waitFor("no alert on a healthy load", func() bool { return count(alerts) == "0" })
		dev := w.fleet.Device("device")
		dev.Garble("energy", true)
		dev.Report()
		w.a.Quiesce()
		raised := w.vclk.Now()
		shown := false
		for step := time.Duration(0); step <= 30*time.Second && !shown; step += time.Second {
			w.advance(time.Second)
			w.waitFor("the broker round trip", func() bool { return true })
			shown = count(alerts) == "1"
		}
		if !shown {
			t.Fatalf("no alert on the load's device within 30s of %s", raised)
		}
		var a alertsPayload
		if err := json.Unmarshal([]byte(w.get(alerts+"/attributes")), &a); err != nil || len(a.Alerts) != 1 || a.Alerts[0]["kind"] != "unreadable" || a.Alerts[0]["words"] == "" {
			t.Fatalf("the load's alert is %q (%v)", w.get(alerts+"/attributes"), err)
		}
		w.advance(2 * time.Minute)
		w.waitFor("the alert holding while its cause does", func() bool { return count(alerts) == "1" && count(history) == "0" })
		dev.Garble("energy", false)
		dev.Report()
		w.a.Quiesce()
		w.advance(30 * time.Second)
		w.waitFor("the alert cleared", func() bool { return count(alerts) == "0" })
		w.waitFor("the alert in the history", func() bool { return count(history) == "1" })
		var h alertsPayload
		if err := json.Unmarshal([]byte(w.get(history+"/attributes")), &h); err != nil || len(h.Alerts) != 1 {
			t.Fatalf("the history is %q (%v)", w.get(history+"/attributes"), err)
		}
		e := h.Alerts[0]
		if e["load"] != "device" || e["kind"] != "unreadable" || e["raised"] == "" || e["cleared"] == "" || e["cleared"] <= e["raised"] {
			t.Errorf("the history entry is %+v, want the load's alert with both times", e)
		}
	})
}

type alertsPayload struct {
	Alerts []map[string]string `json:"alerts"`
}
