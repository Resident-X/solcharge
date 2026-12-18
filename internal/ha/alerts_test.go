package ha_test

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/loop"
)

type alertAttrs struct {
	Alerts []map[string]string `json:"alerts"`
}

func attrs(t *testing.T, raw string) alertAttrs {
	t.Helper()
	var a alertAttrs
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		t.Fatalf("attributes %q: %v", raw, err)
	}
	return a
}

// REQ-HA-ALERTS-001.C1, .C2: a load's alert shows on its own device as a count
// with the list as attributes, in plain words, and lists the system status and
// decision freshness as its availability but not the load's own; the site's
// entities list only the system status.
func TestAlertEntitiesAreOnTheLoadAndSiteDevices(t *testing.T) {
	r := newRig(t)
	var site atomic.Pointer[loop.Alerts]
	site.Store(&loop.Alerts{})
	r.pub.ReadAlerts(func() loop.Alerts { return *site.Load() })
	l := up("car")
	l.Alerts = []loop.Alert{{Load: "car", Kind: loop.AlertFault, Words: "car reports a fault", Raised: t0}}
	r.observe(-3000, 4500, l)
	r.w.expect(t, carTopic+"alerts", "1")
	a := attrs(t, r.w.get(carTopic+"alerts/attributes"))
	if len(a.Alerts) != 1 || a.Alerts[0]["kind"] != "fault" || a.Alerts[0]["words"] != "car reports a fault" || a.Alerts[0]["since"] != t0.Format(time.RFC3339) {
		t.Errorf("the load's alert attributes are %+v", a)
	}
	cfg := r.w.get("homeassistant/sensor/solcharge_car/alerts/config")
	for _, want := range []string{`"topic":"solcharge/status"`, `"topic":"solcharge/load/car/decision/freshness"`, `"via_device":"solcharge"`, "json_attributes_topic"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("the load's alerts config lacks %s: %s", want, cfg)
		}
	}
	if strings.Contains(cfg, `"topic":"solcharge/load/car/availability"`) {
		t.Errorf("the load's alerts entity lists the load's own availability: %s", cfg)
	}
	for _, k := range []string{"alerts", "alert_history"} {
		c := r.w.get("homeassistant/sensor/solcharge/" + k + "/config")
		if !strings.Contains(c, `"availability":[{"topic":"solcharge/status"}]`) {
			t.Errorf("the site's %s lists more than the system status: %s", k, c)
		}
	}
	// A stall arises with no decision: the publisher's own tick shows it.
	site.Store(&loop.Alerts{Site: []loop.Alert{{Kind: loop.AlertStall, Words: "deciding has stalled", Raised: t0}}})
	r.clk.Advance(interval)
	r.w.expect(t, "solcharge/site/alerts", "1")
	if a := attrs(t, r.w.get("solcharge/site/alerts/attributes")); len(a.Alerts) != 1 || a.Alerts[0]["kind"] != "stall" {
		t.Errorf("the site's alert attributes are %+v", a)
	}
}

// REQ-HA-ALERTS-001.C3: the history is published newest first, with the count as
// its state and each entry's raised and cleared times as ISO times.
func TestAlertHistoryIsPublishedNewestFirstWithBothTimes(t *testing.T) {
	r := newRig(t)
	r.pub.ReadAlerts(func() loop.Alerts {
		return loop.Alerts{History: []loop.Alert{
			{Load: "car", Kind: loop.AlertFault, Words: "newer", Raised: t0.Add(time.Hour), Cleared: t0.Add(2 * time.Hour)},
			{Kind: loop.AlertStall, Words: "older", Raised: t0, Cleared: t0.Add(time.Minute)}}}
	})
	r.observe(-3000, 4500, up("car"))
	r.w.expect(t, "solcharge/site/alert_history", "2")
	a := attrs(t, r.w.get("solcharge/site/alert_history/attributes"))
	if len(a.Alerts) != 2 || a.Alerts[0]["words"] != "newer" || a.Alerts[1]["words"] != "older" {
		t.Fatalf("the history is %+v, want newest first", a)
	}
	if a.Alerts[0]["raised"] != t0.Add(time.Hour).Format(time.RFC3339) || a.Alerts[0]["cleared"] != t0.Add(2*time.Hour).Format(time.RFC3339) || a.Alerts[0]["load"] != "car" {
		t.Errorf("the entry is %+v", a.Alerts[0])
	}
	if _, has := a.Alerts[1]["load"]; has {
		t.Errorf("a site alert names a load: %+v", a.Alerts[1])
	}
}

// REQ-HA-ALERTS-001.C2 (near-miss): a load with no alert shows a count of zero
// and an empty list, not a stale one.
func TestALoadWithNoAlertShowsNone(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, up("car"))
	r.w.expect(t, carTopic+"alerts", "0")
	if a := attrs(t, r.w.get(carTopic+"alerts/attributes")); len(a.Alerts) != 0 {
		t.Errorf("attributes %+v", a)
	}
	if got := r.w.get(carTopic + "alerts/attributes"); !strings.Contains(got, "[]") {
		t.Errorf("an empty list is published as %q, want []", got)
	}
}

// REQ-HA-ALERTS-001.C1 (boundary and near-miss): an alert the loop raises between
// the publisher's ticks is presented at the next tick, which is one decision
// bound after the last, so within the configured alert time (never less than the
// decision bound): not shown a millisecond before that tick, shown at it.
func TestAnAlertIsPresentedAtTheNextPublisherTick(t *testing.T) {
	r := newRig(t)
	var site atomic.Pointer[loop.Alerts]
	site.Store(&loop.Alerts{})
	r.pub.ReadAlerts(func() loop.Alerts { return *site.Load() })
	r.observe(-3000, 4500, up("car"))
	r.w.expect(t, "solcharge/site/alerts", "0")
	r.clk.Advance(interval) // a tick has run: the next is one interval on
	time.Sleep(200 * time.Millisecond)
	site.Store(&loop.Alerts{Site: []loop.Alert{{Kind: loop.AlertStall, Words: "deciding has stalled", Raised: t0}}})
	r.clk.Advance(interval - time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	if got := r.w.get("solcharge/site/alerts"); got != "0" {
		t.Fatalf("the alert is shown as %q a millisecond before the tick, want it not yet", got)
	}
	r.clk.Advance(time.Millisecond)
	r.w.expect(t, "solcharge/site/alerts", "1")
}

// REQ-HA-ALERTS-001.C1, DEC-SYSTEM-OWNS-HOME-AUTOMATION-INTEGRATION: a site
// alert that arises with no decision (a stall) reaches the view within the
// configured alert time, judged at a non-default value of it (6 s, over the
// default 5 s decision bound) with the publisher run at the interval the
// configuration gives it: nothing before the condition, shown by the alert time.
func TestASiteAlertReachesTheViewWithinTheConfiguredAlertTime(t *testing.T) {
	tu := config.DefaultTuning()
	tu.AlertTime = 6 * time.Second
	if got := tu.PublishInterval(); got > tu.AlertTime {
		t.Fatalf("the publisher interval %v is over the alert time %v", got, tu.AlertTime)
	}
	r := newRigEvery(t, tu.PublishInterval())
	var site atomic.Pointer[loop.Alerts]
	site.Store(&loop.Alerts{})
	r.pub.ReadAlerts(func() loop.Alerts { return *site.Load() })
	r.observe(-3000, 4500)
	r.w.expect(t, "solcharge/site/alerts", "0")
	site.Store(&loop.Alerts{Site: []loop.Alert{{Kind: loop.AlertStall, Words: "deciding has stalled", Raised: r.clk.Now()}}})
	r.clk.Advance(tu.AlertTime - time.Nanosecond)
	r.clk.Advance(time.Nanosecond)
	r.w.expect(t, "solcharge/site/alerts", "1")
}
