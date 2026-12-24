package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// simulatedCharge runs the simulation mode on the example with the simulation
// settings given, and once the check is past sets the running vehicle to the
// state of charge given. It gives the draw a few minutes later and the state of
// charge gained over the half hour from the setting.
func simulatedCharge(t *testing.T, settings string, fromPct float64) (drawW, gainedPct float64) {
	t.Helper()
	path := writeEdited(t, `  listen: ":8887"`, `  listen: ":`+freePort(t)+`"`+"\n\nsimulation:\n  meter_interval: 5s"+settings)
	vclk := simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
	var cp *simcp.ChargePoint
	settle := func() {
		if cp == nil {
			time.Sleep(5 * time.Millisecond)
			return
		}
		last, stable := [2]int{-1, -1}, 0
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
			time.Sleep(50 * time.Microsecond)
			sent, recv := cp.Frames()
			if cp.Awaiting() == 0 && [2]int{sent, recv} == last {
				if stable++; stable >= 3 {
					return
				}
			} else {
				stable = 0
			}
			last = [2]int{sent, recv}
		}
		t.Error("the charge point never settled")
	}
	advance := func(d time.Duration) {
		for done := time.Duration(0); done < d; done += time.Second {
			vclk.Advance(time.Second)
			settle()
		}
	}
	wasSim, wasClock, wasStop := simulated, runClock, stopped
	t.Cleanup(func() { simulated, runClock, stopped = wasSim, wasClock, wasStop })
	runClock = func() (clock.Clock, func(time.Duration)) { return vclk, advance }
	simulated = func(c *simcp.ChargePoint) { cp = c }
	stopped = func() {
		cp.SetSoC(fromPct)
		advance(10 * time.Minute)
		drawW = cp.DrawW(vclk.Now())
		advance(20 * time.Minute)
		pct, _ := cp.SoC()
		gainedPct = pct - fromPct
	}
	// The file is read with the broker password set and run without it, so the
	// run has no home-automation view and needs no broker.
	passwordSet(t)
	var out bytes.Buffer
	inst, code := read(path, &out, &out)
	if inst == nil {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	getenv = func(string) (string, bool) { return "", false }
	errOut := &safeBuf{}
	if code := simulate(path, inst, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "load charger: commissioning check PASSED") {
		t.Fatalf("the simulated charger was not commissioned:\n%s", errOut.String())
	}
	return drawW, gainedPct
}

// REQ-DEVICE-SIMULATOR-001.C1: the configured simulated vehicle's battery size
// and the state of charge its taper starts at change what the running simulated
// vehicle does.
func TestTheConfiguredSimulatedVehicleIsTheOneThatCharges(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs the simulation mode, its check included, three times over a real OCPP link; runs in the daily full run and on demand")
	}
	// A battery half the size gains twice the state of charge from the same
	// surplus, below where either taper starts.
	drawW, gained := simulatedCharge(t, "\n  vehicle_kwh: 60\n  vehicle_taper_from_pct: 90", 20)
	_, small := simulatedCharge(t, "\n  vehicle_kwh: 30\n  vehicle_taper_from_pct: 90", 20)
	t.Logf("60 kWh: %.0f W, %.2f%%; 30 kWh: %.2f%%", drawW, gained, small)
	if !(gained > 1) || small < 1.8*gained || small > 2.2*gained {
		t.Errorf("half the battery gained %.2f%% against %.2f%%, want about twice", small, gained)
	}
	// Above an early taper start the vehicle draws less than the same surplus
	// gives one whose taper starts later.
	late, _ := simulatedCharge(t, "\n  vehicle_kwh: 60\n  vehicle_taper_from_pct: 90", 80)
	early, _ := simulatedCharge(t, "\n  vehicle_kwh: 60\n  vehicle_taper_from_pct: 20", 80)
	t.Logf("at 80%%: taper from 90: %.0f W; from 20: %.0f W", late, early)
	if !(early > 0) || early > 0.75*late {
		t.Errorf("tapering from 20%% the vehicle drew %.0f W against %.0f W tapering from 90%%, want well under it", early, late)
	}
}
