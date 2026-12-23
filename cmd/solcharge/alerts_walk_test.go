package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
)

// walkAlertTime is the walk's configured alert time: not the default, and one
// second over the decision bound.
const walkAlertTime = 6 * time.Second

// REQ-HA-ALERTS-001.C1, .C2, .C3: the whole program on a simulated device over a
// test broker: a load whose device reports a value that cannot be interpreted is
// shown as an alert on its own device within the configured alert time (run here at a
// non-default 6 s and judged at that value, in virtual time), keeps showing it while the cause holds,
// leaves the active list when the cause ends, and is then readable in the site's
// alert history with both times.
func TestWalkAnAlertIsRaisedClearedAndKeptInTheHistory(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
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
		inst, err := config.ReadFileEnv(w.path, device.Compiled(), getenv)
		if err != nil {
			t.Fatal(err)
		}
		alertTime := inst.Tuning().AlertTime
		if alertTime != walkAlertTime {
			t.Fatalf("the run's alert time is %v, want %v", alertTime, walkAlertTime)
		}
		// The load route is bounded by the decision, taken within a second here:
		// the alert is shown at the configured alert time at the latest.
		w.advance(alertTime)
		w.waitFor("the alert on the load's device by the configured alert time", func() bool { return count(alerts) == "1" })
		if t.Failed() {
			t.Fatalf("no alert on the load's device within %v of %s", alertTime, raised)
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
		w.advance(walkAlertTime)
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
	}, "  alert_time: "+walkAlertTime.String()+"\n")
}

type alertsPayload struct {
	Alerts []map[string]string `json:"alerts"`
}
