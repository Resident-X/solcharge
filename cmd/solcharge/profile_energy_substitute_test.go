package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simprofile"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// simulateTrial runs the simulate command on the shipped profile example, its
// profile file edited by edits (old, new), with dev applied to its continuous
// load once it is running, and gives what the load drew at the end and the
// program's log.
func simulateTrial(t *testing.T, edits [][2]string, dev func(d *simprofile.Device)) (drawW float64, log string) {
	t.Helper()
	_, _ = fakeBroker(t, nil)
	passwordSet(t)
	path := profileTrial(t)
	file := filepath.Join(filepath.Dir(path), "generic-device-profile.yaml")
	text := string(mustRead(t, file))
	for _, e := range edits {
		if !strings.Contains(text, e[0]) {
			t.Fatalf("the example profile has no %q", e[0])
		}
		text = strings.Replace(text, e[0], e[1], 1)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	vclk := simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
	var a *profiledev.Adapter
	var fleet *simprofile.Fleet
	advance := func(d time.Duration) {
		for done := time.Duration(0); done < d; done += time.Second {
			a.Quiesce()
			vclk.Advance(time.Second)
			a.Quiesce()
		}
	}
	wasClock, wasStop, wasProf := runClock, stopped, simulatedProfiles
	t.Cleanup(func() { runClock, stopped, simulatedProfiles = wasClock, wasStop, wasProf })
	runClock = func() (clock.Clock, func(time.Duration)) { return vclk, advance }
	simulatedProfiles = func(ad *profiledev.Adapter, f *simprofile.Fleet) { a, fleet = ad, f }
	stopped = func() {
		// only the profile load under test draws
		fleet.Device("onoff-device").SetUnavailable(true)
		fleet.Device("onoff-device").Report()
		dev(fleet.Device("device"))
		fleet.Device("device").Report()
		advance(40 * time.Minute)
		drawW = fleet.Device("device").DrawW(vclk.Now())
	}
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	return drawW, errOut.String()
}

// REQ-DEVICE-PROFILE-001.C5: in the released program's simulation mode a
// profile load that draws while its cumulative energy is unreadable is still
// raised above its floor, and the problem is reported naming the load and the
// role. Near miss: with the energy readable the same load is raised and nothing
// is reported.
func TestAnUnreadableEnergyDoesNotHoldASimulatedProfileLoad(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: whole simulated runs in virtual time; runs in the daily full run and on demand")
	}
	readable, log := simulateTrial(t, nil, func(*simprofile.Device) {})
	if readable <= 500 {
		t.Fatalf("with every value readable the load draws %.0f W, want it raised above its floor\n%s", readable, log)
	}
	if strings.Contains(log, "missing-value") {
		t.Errorf("a missing value is reported with every value readable:\n%s", log)
	}
	unreadable, log := simulateTrial(t, nil, func(d *simprofile.Device) { d.Garble("energy", true) })
	if unreadable <= 500 {
		t.Errorf("with its energy unreadable the load draws %.0f W, want it still raised above its floor (as %.0f W with it readable)\n%s", unreadable, readable, log)
	}
	if !strings.Contains(log, "missing-value: load device, role energy") {
		t.Errorf("an unreadable energy is not reported naming the load and the role:\n%s", log)
	}
}

// REQ-DEVICE-SIMULATOR-001.C3: in the released program's simulation mode a
// profile with commands in amps, a command scale other than one, a draw in
// kilowatts and a nested dotted field is commissioned by a passing check and
// then controlled: the device draws whole amps at nominal volts, above its
// floor.
func TestSimulateDrivesAProfileInAmpsWithAScaleAndKilowatts(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: whole simulated runs in virtual time; runs in the daily full run and on demand")
	}
	draw, log := simulateTrial(t, [][2]string{
		{"  unit: W\n", "  unit: A\n"},
		{"  min: 500\n", "  min: 3\n"},
		{"  max: 3000\n", "  max: 15\n"},
		{"  resolution: 100\n", "  resolution: 1\n"},
		{"    max_level: 500\n", "    max_level: 3\n"},
		{"    field: watts\n    unit: W\n  voltage:", "    field: reading.kw\n    unit: kW\n  voltage:"},
		{"    field: watts\n    scale: 1\n", "    field: amps\n    scale: 0.1\n"},
	}, func(*simprofile.Device) {})
	if !strings.Contains(log, "load device: commissioning check PASSED") {
		t.Fatalf("the simulated device of the profile in amps was not commissioned by a passing check:\n%s", log)
	}
	if !strings.Contains(log, "controlling the simulated devices from the simulated site") {
		t.Errorf("the control loop did not start on the passes:\n%s", log)
	}
	// 3 A at 230 V is the floor, 690 W
	if draw <= 690 {
		t.Errorf("the commissioned device draws %.0f W, want it raised above its 690 W floor\n%s", draw, log)
	}
	if amps := draw / 230; amps != float64(int(amps)) {
		t.Errorf("the device draws %.1f W, not a whole number of amps at 230 V", draw)
	}
}
