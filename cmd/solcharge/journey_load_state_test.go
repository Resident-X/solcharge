package main

import (
	"strings"
	"testing"
	"time"
)

// REQ-HA-LOAD-PROGRESS-001.C3, JRN-REVIEW-ENERGY-001.C1: the whole program with two loads over a real
// broker announces each load's state and reason entities on its device and
// updates them: a running load shows running, an on/off load with no standing demand kept waiting shows off with a reason, and it
// whose device reports itself satisfied shows idle, not faulted, from the
// decision after it does and off again once it needs energy (a demand-governed
// load at zero shows held: the loop tests).
func TestWalkLoadStateAndReasonAreAnnouncedAndFollowTheLoad(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	runUnreachableWalk(t, func(w *unreachableWalk) {
		w.advance(20 * time.Minute)
		const state, reason = "solcharge/load/onoff-device/state", "solcharge/load/onoff-device/reason"
		w.waitFor("the on/off load, kept waiting for the higher-ranked one, shows off with a reason", func() bool {
			return w.v.seen[state] == "off" && w.v.seen[reason] != ""
		})
		if got := w.v.seen["solcharge/load/device/state"]; got != "running" {
			t.Errorf("the continuous load shows %q, want running", got)
		}
		for _, k := range []string{"state", "reason"} {
			cfg := w.v.seen["homeassistant/sensor/solcharge_onoff-device/"+k+"/config"]
			if cfg == "" {
				cfg = w.v.seen["homeassistant/sensor/solcharge_onoff_device/"+k+"/config"]
			}
			if !strings.Contains(cfg, "decision/freshness") {
				t.Errorf("the %s entity is not announced with the decision freshness: %q", k, cfg)
			}
		}
		dev := w.fleet.Device("onoff-device")
		dev.Satisfy(true)
		dev.Report()
		w.advance(20 * time.Minute)
		w.waitFor("the satisfied load shows idle", func() bool { return w.v.seen[state] == "idle" })
		if got := w.v.seen["solcharge/load/onoff-device/availability"]; got != "online" {
			t.Errorf("the idle load is shown %q, want available", got)
		}
		dev.Satisfy(false)
		dev.Report()
		w.advance(20 * time.Minute)
		w.waitFor("the load in need is off again, not idle", func() bool { return w.v.seen[state] == "off" })
	})
}
