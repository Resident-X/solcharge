package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// REQ-RAISE-UNDER-CAP-001.C2: after a program restart while one load runs, the
// loads together stay within the import cap, which has no room for both.
func TestARestartDoesNotStartALoadBesideAnotherOverTheImportCap(t *testing.T) {
	t.Parallel()
	const capW, houseW = 3000.0, 500.0
	dir := t.TempDir()
	rates, err := state.Empty().With(loop.LearnedRateSection, map[string]deadline.Learner{"car": {Samples: []float64{4600, 4600, 4600}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(dir, rates); err != nil {
		t.Fatal(err)
	}
	demand := func(name, load, kwh, at string) string {
		return "    - name: " + name + "\n      load: " + load + "\n      days: [mon]\n      from: \"09:00\"\n      until: \"21:00\"\n      target_kwh: " + kwh + "\n      deadline: \"" + at + "\"\n"
	}
	demands := demand("drive", "car", "5.75", "16:00") + demand("water", "heater", "6", "17:00")
	priority := "    - {load: heater, demand: water}\n    - {load: car, demand: drive}\n"
	text := strings.Replace(fixture, "import_limit_w: 0", "import_limit_w: 3000", 1)

	var d *duo
	start := func(at time.Time) {
		d = newDuoSite(t, at, demands, priority, protect.Declared{}, dir, func(*device.Declaration) {}, text)
		d.site.SetHouse(simsite.Constant(houseW))
		d.site.SetSolar(simsite.Constant(0))
		d.loop.Start()
	}
	// The meter is read every 45 s; the draw is looked at every 30 s.
	run := func(until time.Time) (over time.Duration) {
		stop := d.site.Meter(45*time.Second, func(site.Reading) { d.loop.Measured() })
		defer stop()
		const step = 30 * time.Second
		for d.clock.Now().Before(until) {
			d.clock.Advance(step)
			if houseW+d.car.Report().Draw.Value+d.heater.Report().Draw.Value > capW {
				over += step
			}
		}
		return over
	}

	// 15:00 local, four hours in.
	restart := t0.Add(4 * time.Hour)
	start(t0)
	run(restart)
	if d.car.Report().Draw.Value+d.heater.Report().Draw.Value == 0 {
		t.Fatal("no load is running at the restart: the case tests nothing")
	}
	d.loop.Stop()
	start(restart)
	// A minute is allowed for a reduction to take effect.
	if over := run(restart.Add(3 * time.Hour)); over > time.Minute {
		t.Errorf("after the restart the loads are over the import cap for %v", over)
	}
	d.loop.Stop()
}
