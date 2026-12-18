package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/simsite"
)

// stateOf is the state the latest observation gives for the named load.
func (p *pair) stateOf(n string) string {
	for _, v := range p.obs[len(p.obs)-1].Loads {
		if v.Name == n {
			return v.State
		}
	}
	return "<no such load>"
}

// REQ-BATTERY-DRAW-001.C4: a load held back because the battery covers the
// site's draw names the battery in its shown reason and is held; the same load
// on a battery site whose battery is not discharging, held for want of
// surplus, does not name it; a demand that may draw from the battery does not
// name it either.
func TestLoadHeldForTheBatteryNamesIt(t *testing.T) {
	min := func(fromBattery string) string {
		return daytime("car min", "car") + "      minimum_power_w: 1380\n      from_battery: " + fromBattery + "\n"
	}
	run := func(fromBattery string, batteryW float64) *pair {
		p := newPairOn(t, batterySite+van, min(fromBattery), "", "    - {load: car, demand: car min}\n")
		p.site.SetHouse(simsite.Constant(600))
		p.site.SetBattery(simsite.Constant(batteryW))
		p.run(15 * time.Minute)
		return p
	}
	p := run("false", 600)
	if got := p.reasonOf("car"); !strings.Contains(got, "battery") {
		t.Errorf("a load kept off a discharging battery shows %q, want it to name the battery", got)
	}
	if got := p.stateOf("car"); got != "held" {
		t.Errorf("the load kept off the battery is %q, want held", got)
	}
	// Near-miss: the battery is not discharging, and there is no surplus.
	q := run("false", 0)
	if got := q.reasonOf("car"); strings.Contains(got, "battery") {
		t.Errorf("a load held with the battery idle shows %q, want no battery named", got)
	}
	if got := run("true", 600).reasonOf("car"); strings.Contains(got, "battery") {
		t.Errorf("a demand that may draw from the battery shows %q, want no battery named", got)
	}
}
