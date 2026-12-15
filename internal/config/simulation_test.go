package config

import (
	"strings"
	"testing"
)

// DEC-SIMULATE-LIVE-IS-EXPLICIT, REQ-LIVE-SIMULATION-001.C8: a simulated run
// is scripted unless the file explicitly asks for live measurements, and the
// vehicle's battery size and taper are configured values with realistic
// defaults, read strictly.
func TestSimulationLiveAndVehicleSettings(t *testing.T) {
	d := accepted(t, validFile).Simulation()
	if d.Live {
		t.Error("a file that does not ask for live measurements reads as live")
	}
	if d.Vehicle != (Vehicle{BatteryKWh: DefaultVehicleKWh, TaperFrom: DefaultVehicleTaperFrom, StartSoC: DefaultVehicleStartSoC}) {
		t.Errorf("the vehicle's defaults read as %+v", d.Vehicle)
	}
	got := accepted(t, validFile+"simulation:\n  live: true\n  vehicle_kwh: 82\n  vehicle_taper_from_pct: 70\n  vehicle_start_pct: 35\n").Simulation()
	if !got.Live || got.Vehicle != (Vehicle{BatteryKWh: 82, TaperFrom: 0.7, StartSoC: 0.35}) {
		t.Errorf("the settings read as %+v", got)
	}
	for _, c := range []struct{ line, key string }{
		{"live: yes please", "simulation.live"}, {"live: 1", "simulation.live"},
		{"vehicle_kwh: 0", "simulation.vehicle_kwh"}, {"vehicle_taper_from_pct: 100", "simulation.vehicle_taper_from_pct"},
		{"vehicle_taper_from_pct: 0", "simulation.vehicle_taper_from_pct"}, {"vehicle_start_pct: 101", "simulation.vehicle_start_pct"},
		{"vehicle_start_pct: -1", "simulation.vehicle_start_pct"},
	} {
		refused(t, validFile+"simulation:\n  "+c.line+"\n", [2]string{c.key, ""})
	}
}

const solarBinding = "  solar:\n    topic: inverter\n    field: p\n    unit: kW\n    sign: inverted\n    freshness: 2m\n    plausible: {min_w: -100, max_w: 15000}\n"

// REQ-LIVE-SIMULATION-001.C2: a simulation run on the file is refused, naming
// the clash, for every kind of clash with a real measurement or device, and is
// not refused when there is none.
func TestSimulationClashes(t *testing.T) {
	in := accepted(t, validFile)
	if c := in.SimulationClashes("/var/lib/solcharge/simulation"); len(c) != 0 {
		t.Errorf("a file with nothing in common is reported as clashing: %v", c)
	}
	for _, c := range []struct {
		name, file, want string
	}{
		{"a measurement under the base topic", edit(t, "topic: meter/grid", "topic: solcharge/site/grid"), "the grid measurement"},
		{"a measurement on a command topic", edit(t, "topic: meter/grid", "topic: solcharge/load/car/state_of_charge/set"), "the grid measurement"},
		{"a measurement under the discovery prefix", edit(t, "topic: meter/grid", "topic: homeassistant/sensor/x"), "the grid measurement"},
		{"a measurement that is the base topic itself", edit(t, "topic: meter/grid", "topic: solcharge"), "the grid measurement"},
		{"a solar measurement under the base topic", edit(t, "  zone: Europe/London\n", "  zone: Europe/London\n"+strings.Replace(solarBinding, "topic: inverter", "topic: solcharge/site/solar", 1)), "the solar measurement"},
		{"a battery power measurement under the base topic", withBattery(t, strings.Replace(batteryPower, "battery/state", "solcharge/site/battery", 1), ""), "the battery power measurement"},
		{"a battery charge measurement under the discovery prefix", withBattery(t, strings.Replace(batteryPower+batterySoC, "topic: battery/state\n      field: soc", "topic: homeassistant/sensor/soc\n      field: soc", 1), ""), "the battery charge measurement"},
	} {
		got := accepted(t, c.file).SimulationClashes("/var/lib/solcharge/simulation")
		if len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), c.want) {
			t.Errorf("%s: clashes %v, want one naming %q", c.name, got, c.want)
		}
	}
	// A charger reports its own draw, so the file cannot bind one from the broker;
	// the check still refuses a simulated load that would read one.
	bound := in.Clone()
	bound.loads[0].Draw.Topic = "car/power"
	if got := bound.SimulationClashes("/x"); len(got) != 1 || !strings.Contains(got[0], "has a broker draw binding") {
		t.Errorf("a simulated load with a broker draw binding: %v", got)
	}
	// a load's draw binding under the base topic is named as a clash of its own
	bound.loads[0].Draw.Topic = "solcharge/load/car/draw"
	if got := strings.Join(bound.SimulationClashes("/x"), "\n"); !strings.Contains(got, "the draw of load") {
		t.Errorf("a draw binding under the base topic is not reported as a clash: %q", got)
	}
	// The state-directory check is defensive: the run's directory is derived
	// from the site's, so it is not normally reachable, and is kept so a change
	// to that derivation cannot silently share the site's state.
	got := in.SimulationClashes("/var/lib/solcharge/")
	if len(got) != 1 || !strings.Contains(got[0], "state") {
		t.Errorf("a simulation state in the site's own directory: %v", got)
	}
	// a topic that merely shares a leading word does not clash
	if c := accepted(t, edit(t, "topic: meter/grid", "topic: solchargeish/site/grid")).SimulationClashes("/x"); len(c) != 0 {
		t.Errorf("a sibling topic is reported as a clash: %v", c)
	}
}
