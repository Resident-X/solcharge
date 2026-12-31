package loop_test

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: no load gives way to one
// the load gate will never start for want of a commissioning pass, however it
// ranks.
func TestNothingGivesWayToAnUncommissionedLoad(t *testing.T) {
	t.Parallel()
	urgent := heaterDue("40", "09:30")
	d := newDuoPassing(t, t0, urgent+evening[len("  demands:\n"):], priorityHeaterFirst, protect.Declared{}, learned(t, 0),
		func(*device.Declaration) {}, limited(float64(4600+1000)/230, 0), load.Passes{"car": true})
	d.site.SetHouse(simsite.Constant(500))
	d.site.SetSolar(simsite.Constant(12000))
	d.loop.Start()
	defer d.loop.Stop()
	for _, at := range []time.Duration{5 * time.Minute, 15 * time.Minute} {
		car, heater := d.to(at)
		if heater != 0 || car != 4600 {
			t.Errorf("at %v the car draws %v W and the uncommissioned heater %v W, want 4600 and none", at, car, heater)
		}
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME, OBL-OBJECTIVE-001.C8: a
// stopped load's demand keeps time on the others only for a deadline after the
// stop's end, so no load imports early for one the household stopped. The car
// and the heater are due at 17:00 under an import cap that runs one at a time.
func TestAStoppedLoadKeepsTimeOnlyForADeadlineAfterTheStop(t *testing.T) {
	t.Parallel()
	car := plan{demands: carBy1700, priority: carFirst}
	both := plan{demands: carBy1700 + heaterDue("4", "17:00"), priority: heaterThenCar}
	start := func(p plan, stop *request.Request) time.Time {
		d := under(t, 3000, p)
		defer d.loop.Stop()
		if stop != nil {
			if err := d.loop.Request("heater", *stop); err != nil {
				t.Fatal(err)
			}
		}
		return d.latestStart(t, "car")
	}
	alone, beside := start(car, nil), start(both, nil)
	if !beside.Before(alone) {
		t.Fatalf("the car starts at %v beside the heater and %v alone, want earlier beside it", beside, alone)
	}
	for _, c := range []struct {
		name  string
		until time.Time
		want  time.Time
	}{
		{"no end", time.Time{}, alone},
		{"an end after the deadline", t0.Add(9 * time.Hour), alone},
		{"boundary: an end at the deadline", t0.Add(6 * time.Hour), alone},
		{"an end before the deadline", t0.Add(2 * time.Hour), beside},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := start(both, &request.Request{Kind: request.Stop, Until: c.until})
			if got.Sub(c.want).Abs() > time.Second {
				t.Errorf("the car starts at %v, want %v", got, c.want)
			}
		})
	}
}

// OBL-USABILITY-001.C3, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: room
// an urgent load holds now is a wait, so neither today's plan nor a preview of
// a policy or of a target says the other demand is held.
func TestRoomAnotherLoadHoldsIsNotSaidToHoldADemand(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		hardA float64
		capW  float64
	}{{"the hard limit", 11, 0}, {"an import cap", 0, 3000}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := plan{demands: heaterDue("40", "09:30") + strings.Replace(carBy1700, "target_kwh: 8", "target_kwh: 2", 1), priority: heaterThenCar}
			d := newDuoSite(t, t0, p.demands, p.priority, protect.Declared{}, learned(t, 0), func(*device.Declaration) {}, limited(c.hardA, c.capW))
			d.site.SetHouse(simsite.Constant(500))
			d.site.SetSolar(simsite.Constant(0))
			d.loop.Start()
			defer d.loop.Stop()
			if _, heater := d.to(5 * time.Minute); heater != 2000 {
				t.Fatalf("the urgent heater draws %v W, want 2000", heater)
			}
			decided := starts(d.latest.Today)
			rows := d.loop.PreviewPolicy(p.policy(t))
			for _, r := range rows {
				if r.Held {
					t.Errorf("the preview holds %s/%s: %v", r.Load, r.Entry.Name, r.Limit)
				}
			}
			if got := starts(rows); !maps.Equal(got, decided) {
				t.Errorf("the preview shows %v, today's plan %v", got, decided)
			}
			shown, err := d.loop.PreviewRequest("car", request.Request{Kind: request.Goal, WantWh: 4000, By: t0.Add(7 * time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			if shown.Limit.Holds() || shown.Hold.Holds() || shown.Expected.IsZero() {
				t.Errorf("the target's preview is held by %v %v, expected %v", shown.Limit, shown.Hold.Reason(), shown.Expected)
			}
		})
	}
}

// OBL-USABILITY-001.C3, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME:
// surplus needs no room under an import cap, so a cap below the car's floor
// holds no demand that surplus serves, in either preview.
func TestAnImportCapDoesNotHoldADemandThatSurplusServes(t *testing.T) {
	t.Parallel()
	for _, capW := range []float64{1000, 400} {
		p := plan{demands: carBy1700, priority: carFirst}
		d := newDuoSite(t, t0, p.demands, p.priority, protect.Declared{}, learned(t, 0), func(*device.Declaration) {}, limited(0, capW))
		d.site.SetHouse(simsite.Constant(500))
		d.site.SetSolar(simsite.Constant(8000))
		d.loop.Start()
		if car, _ := d.to(5 * time.Minute); car <= 0 {
			t.Fatalf("cap %v: the car draws %v W on surplus", capW, car)
		}
		for _, r := range d.loop.PreviewPolicy(p.policy(t)) {
			if r.Held {
				t.Errorf("cap %v: the preview holds %s/%s: %v", capW, r.Load, r.Entry.Name, r.Limit)
			}
		}
		shown, err := d.loop.PreviewRequest("car", request.Request{Kind: request.Goal, WantWh: 4000, By: t0.Add(7 * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if shown.Limit.Holds() || shown.Hold.Holds() || shown.Expected.IsZero() {
			t.Errorf("cap %v: the target's preview is held by %v %q, expected %v", capW, shown.Limit, shown.Hold.Reason(), shown.Expected)
		}
		d.loop.Stop()
	}
}

// REQ-LOSS-BY-CONSTRAINT-001.C1, PER-MAINTAINER-001.C3: an urgent load with no
// commissioning pass is told that, not that surplus or a limit keeps it down,
// whether or not a limit leaves it room.
func TestAnUncommissionedLoadIsToldItHasNoPass(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		limits string
	}{{"room for it", limited(0, 6000)}, {"no room beside the heater", limited(0, 3000)}} {
		t.Run(c.name, func(t *testing.T) {
			car := strings.Replace(carBy1700, "target_kwh: 8", "target_kwh: 40", 1)
			d := newDuoPassing(t, t0, strings.Replace(car, `"17:00"`, `"09:30"`, 1)+heaterDue("40", "09:30"), priorityHeaterFirst,
				protect.Declared{}, learned(t, 0), func(*device.Declaration) {}, c.limits, load.Passes{"heater": true})
			d.site.SetHouse(simsite.Constant(500))
			d.site.SetSolar(simsite.Constant(0))
			d.loop.Start()
			defer d.loop.Stop()
			d.to(5 * time.Minute)
			for _, l := range d.latest.Loads {
				if l.Name == "car" && !strings.HasPrefix(l.Reason, "The load has no passing commissioning check") {
					t.Errorf("the car is told %q", l.Reason)
				}
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-SELF-STOPPED-LOAD-001.C2: a load not restarted again takes no room from
// the others, and is still told what it was: it waits for none to give way, and
// is reported not responding though the others leave it no room to be
// commanded in.
func TestALoadNotRestartedAgainIsToldAsBeforeAndWaitsForNone(t *testing.T) {
	t.Parallel()
	car := strings.Replace(strings.Replace(carBy1700, "target_kwh: 8", "target_kwh: 40", 1), `"17:00"`, `"09:30"`, 1)
	for _, limits := range []string{limited(20, 0), limited(0, 3000)} {
		d := newDuoSite(t, t0, car+heaterDue("4", "17:00"), carThenHeater, protect.Declared{}, learned(t, 0),
			func(*device.Declaration) {}, limits)
		d.site.SetHouse(simsite.Constant(500))
		d.site.SetSolar(simsite.Constant(0))
		d.loop.Start()
		d.to(5 * time.Minute)
		for i := 1; i <= 8; i++ {
			d.car.StopByItself()
			d.to(5*time.Minute + time.Duration(i)*12*time.Minute)
		}
		d.to(110 * time.Minute)
		// REQ-LOSS-BY-CONSTRAINT-001.C1: with the heater holding the room it
		// is told why it is off, and no limit.
		told(t, d, "car", "The load stopped by itself. It is not restarted again.")
		for _, l := range d.latest.Loads {
			if l.Name != "car" {
				continue
			}
			if strings.HasPrefix(l.Reason, "Waiting for") {
				t.Errorf("the car is told %q", l.Reason)
			}
			if !slices.ContainsFunc(l.Alerts, func(a loop.Alert) bool { return a.Kind == loop.AlertNotResponding }) {
				t.Errorf("no not-responding alert among %v", l.Alerts)
			}
		}
		d.loop.Stop()
	}
}

// told asserts the start of the load's reason.
func told(t *testing.T, d *duo, name, reason string) {
	t.Helper()
	for _, l := range d.latest.Loads {
		if l.Name == name && !strings.HasPrefix(l.Reason, reason) {
			t.Errorf("the %s is told %q, want %q", name, l.Reason, reason)
		}
	}
}
