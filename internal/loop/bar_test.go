package loop_test

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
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
	both := plan{demands: carBy1700 + heaterDue("4", "17:00"), priority: carThenHeater}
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
	p := plan{demands: heaterDue("40", "09:30") + strings.Replace(carBy1700, "target_kwh: 8", "target_kwh: 2", 1), priority: heaterThenCar}
	d := newDuoSite(t, t0, p.demands, p.priority, protect.Declared{}, learned(t, 0), func(*device.Declaration) {}, limited(11, 0))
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
}
