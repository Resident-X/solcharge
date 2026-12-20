package ha_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
)

const carTopic = "solcharge/load/car/"

func progressView(r *rig) loop.LoadView {
	l := up("car")
	l.Progress = loop.Progress{Demand: "by evening", Source: loop.SourceStanding, HasTarget: true, TargetWh: 8000, DeliveredWh: 2000,
		Deadline: t0.Add(8 * time.Hour), LatestStart: t0.Add(2 * time.Hour), Expected: t0.Add(5 * time.Hour), ImportNeeded: true}
	l.Energy = core.Totals{Today: core.Classes{SolarWh: 600, IntendedWh: 300, UnintendedWh: 100}, Total: core.Classes{SolarWh: 6000, IntendedWh: 3000, UnintendedWh: 1000}}
	return l
}

// REQ-HA-LOAD-PROGRESS-001.C1, .C2, .C4: each load's device shows the demand,
// its source, target, deadline, progress, expected completion, whether import is
// needed and whether it is overdue, announced on the load's own device with the
// system status and the load's availability, so every one shows unavailable and
// never its last value when it cannot be kept current.
func TestLoadDeviceShowsDemandProgressExpectationAndOverdue(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, progressView(r))
	r.w.expect(t, "solcharge/status", "online")
	for k, want := range map[string]string{"demand": "by evening", "demand_source": "standing policy", "target_wh": "8000.0",
		"delivered_wh": "2000.0", "progress_pct": "25.0", "deadline": t0.Add(8 * time.Hour).Format(time.RFC3339),
		"expected_completion": t0.Add(5 * time.Hour).Format(time.RFC3339), "expectation": "expected by its deadline",
		"grid_import_needed": "ON", "overdue": "OFF"} {
		r.w.expect(t, carTopic+k, want)
		r.w.expect(t, carTopic+k+"/availability", "online")
	}
	for _, k := range []string{"demand", "overdue", "expected_completion"} {
		raw := r.w.get("homeassistant/sensor/solcharge_car/" + k + "/config")
		if k == "overdue" {
			raw = r.w.get("homeassistant/binary_sensor/solcharge_car/overdue/config")
		}
		for _, want := range []string{`"topic":"solcharge/status"`, `"topic":"solcharge/load/car/availability"`, `"topic":"solcharge/load/car/` + k + `/availability"`, `"via_device":"solcharge"`} {
			if !strings.Contains(raw, want) {
				t.Errorf("%s config lacks %s: %s", k, want, raw)
			}
		}
	}
	// The expected time passes the deadline: the view says it will miss it.
	v := progressView(r)
	v.Progress.WillMiss, v.Progress.Overdue = true, true
	r.observe(-3000, 4500, v)
	r.w.expect(t, carTopic+"expectation", "will miss its deadline")
	r.w.expect(t, carTopic+"overdue", "ON")
}

// REQ-HA-LOAD-PROGRESS-001.C1: an entity whose value does not apply, and every
// entity of an unreachable load, is unavailable, never its last value.
func TestProgressEntitiesAreUnavailableWhenTheyDoNotApplyOrTheLoadIsLost(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, progressView(r))
	r.w.expect(t, carTopic+"target_wh/availability", "online")
	// The window ended: no demand, so no target, deadline, expectation or import.
	idle := up("car")
	r.clk.Advance(interval)
	r.observe(-3000, 4500, idle)
	r.w.expect(t, carTopic+"demand", "none")
	r.w.expect(t, carTopic+"demand_source", "none")
	for _, k := range []string{"target_wh", "delivered_wh", "progress_pct", "deadline", "expected_completion", "expectation", "grid_import_needed"} {
		r.w.expect(t, carTopic+k+"/availability", "offline")
	}
	r.w.expect(t, carTopic+"overdue", "OFF")
	r.w.expect(t, carTopic+"overdue/availability", "online")
	// The load is lost: its own availability, which every entity lists, goes offline.
	lost := progressView(r)
	lost.Lost = true
	r.observe(-3000, 4500, lost)
	r.w.expect(t, carTopic+"availability", "offline")
}

// REQ-HA-LOAD-PROGRESS-001.C1: the energy split, recent sessions and deadline
// outcomes are shown from the load's records: a session still open is current, an
// ended one carries its record, and each outcome its shortfall and cause; the
// site's device shows the missed surplus.
func TestLoadDeviceShowsEnergySplitSessionsAndDeadlineOutcomes(t *testing.T) {
	r := newRig(t)
	v := progressView(r)
	v.Sessions = []core.Session{{Load: "car", Start: t0, End: t0.Add(time.Hour), Energy: core.Classes{SolarWh: 750, IntendedWh: 250}, Cost: core.Cost{IntendedImport: 0.075, Solar: 0.0375}}}
	open := core.Session{Load: "car", Start: t0.Add(2 * time.Hour), Energy: core.Classes{SolarWh: 100}}
	v.Open = &open
	v.Outcomes = []deadline.Record{{Name: "by evening", Deadline: t0.Add(8 * time.Hour), Met: false, ShortfallWh: 1200, CauseWords: "the import cap", Words: "Missed. 1.2 kWh short."}}
	r.pub.Observe(loop.Observation{At: r.clk.Now(), Cfg: siteCfg, Loads: []loop.LoadView{withDraw(r, v)}})
	for k, want := range map[string]string{"solar_today_wh": "600.0", "intended_import_today_wh": "300.0", "other_import_today_wh": "100.0",
		"solar_total_wh": "6000.0", "intended_import_total_wh": "3000.0", "other_import_total_wh": "1000.0",
		"recent_sessions": "2", "deadline_outcomes": "missed"} {
		r.w.expect(t, carTopic+k, want)
	}
	r.w.expect(t, carTopic+"recent_sessions/attributes", r.w.get(carTopic+"recent_sessions/attributes"))
	var sess struct{ Sessions []map[string]any }
	if err := json.Unmarshal([]byte(r.w.get(carTopic+"recent_sessions/attributes")), &sess); err != nil || len(sess.Sessions) != 2 {
		t.Fatalf("sessions %q: %v", r.w.get(carTopic+"recent_sessions/attributes"), err)
	}
	ended, cur := sess.Sessions[0], sess.Sessions[1]
	if ended["current"] != false || ended["end"] == nil || ended["energy_wh"] != 1000.0 || ended["solar_share_pct"] != 75.0 || ended["cost"] != 0.1125 {
		t.Errorf("the ended session reads %v", ended)
	}
	if cur["current"] != true || cur["end"] != nil {
		t.Errorf("the open session reads %v, want current with no end", cur)
	}
	var out struct{ Outcomes []map[string]any }
	if err := json.Unmarshal([]byte(r.w.get(carTopic+"deadline_outcomes/attributes")), &out); err != nil || len(out.Outcomes) != 1 ||
		out.Outcomes[0]["met"] != false || out.Outcomes[0]["shortfall_wh"] != 1200.0 || out.Outcomes[0]["cause"] != "the import cap" {
		t.Errorf("outcomes %q: %v", r.w.get(carTopic+"deadline_outcomes/attributes"), err)
	}
	o := loop.Observation{At: r.clk.Now(), Cfg: siteCfg, Loads: []loop.LoadView{withDraw(r, v)}}
	o.Site.TodayLosses.MissedWh, o.Site.TotalLosses.MissedWh = 420, 5200
	r.pub.Observe(o)
	r.w.expect(t, "solcharge/site/missed_surplus_today_wh", "420.0")
	r.w.expect(t, "solcharge/site/missed_surplus_total_wh", "5200.0")
}

func withDraw(r *rig, l loop.LoadView) loop.LoadView {
	l.Draw = r.reading(0)
	l.Bounds.MaxAge = 25 * time.Second
	l.Bounds.Min, l.Bounds.Max = -40, 9000
	return l
}

// REQ-DEADLINE-OUTCOME-001.C1, REQ-HA-LOAD-PROGRESS-001.C4: the published views
// of an ended deadline occurrence name each of its three outcomes: the outcome
// entity's state and the list's flags for a stopped occurrence read stopped,
// with `met` false and the shortfall at the stop and no cause, and the plan's
// verdict reads stopped, never missed.
func TestAStoppedOccurrenceIsPublishedAsStopped(t *testing.T) {
	r := newRig(t)
	v := progressView(r)
	v.Outcomes = []deadline.Record{{Name: "by evening", Deadline: t0.Add(8 * time.Hour), Stopped: true, StoppedAt: t0.Add(7 * time.Hour),
		ShortfallWh: 1200, Words: "Stopped. The household stopped it at 15:00 on 1 Jan. The 8 kWh target was 1.2 kWh short then."}}
	r.pub.Observe(loop.Observation{At: r.clk.Now(), Cfg: siteCfg, Loads: []loop.LoadView{withDraw(r, v)}})
	r.w.expect(t, carTopic+"deadline_outcomes", "stopped")
	var out struct{ Outcomes []map[string]any }
	if err := json.Unmarshal([]byte(r.w.get(carTopic+"deadline_outcomes/attributes")), &out); err != nil || len(out.Outcomes) != 1 ||
		out.Outcomes[0]["met"] != false || out.Outcomes[0]["stopped"] != true || out.Outcomes[0]["shortfall_wh"] != 1200.0 || out.Outcomes[0]["cause"] != nil {
		t.Errorf("outcomes %q: %v", r.w.get(carTopic+"deadline_outcomes/attributes"), err)
	}
	dl := demand.Entry{Name: "by evening", Kind: demand.KindDemand, TargetWh: 8000, HasDeadline: true}
	for name, c := range map[string]struct {
		td   loop.TodayDemand
		want string
	}{
		"stopped": {loop.TodayDemand{Entry: dl, Applies: true, State: loop.TodayEnded, HasOutcome: true, OutcomeStopped: true, OutcomeWords: "Stopped."}, "stopped"},
		"missed":  {loop.TodayDemand{Entry: dl, Applies: true, State: loop.TodayEnded, HasOutcome: true, OutcomeWords: "Missed."}, "missed"},
		"met":     {loop.TodayDemand{Entry: dl, Applies: true, State: loop.TodayEnded, HasOutcome: true, OutcomeMet: true, OutcomeWords: "Met."}, "met"},
	} {
		if got := ha.ViewOf(c.td, t0).Verdict; got != c.want {
			t.Errorf("%s: the plan's verdict is %q, want %q", name, got, c.want)
		}
	}
}
