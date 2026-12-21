package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simprofile"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// satisfiedDay runs the simulate command on the shipped example with the
// on/off profile load added, in virtual time, and once both devices are
// commissioned and controlled, hands the simulated on/off device and a way to
// move virtual time to act, which returns what to give the test. The log of the
// run is returned with it.
func satisfiedDay(t *testing.T, act func(dev, other *simprofile.Device, advance func(time.Duration), now func() time.Time)) string {
	t.Helper()
	fakeBroker(t, nil)
	was := connect
	connect = func(o broker.Options, handle func(broker.Message)) (closer, error) {
		if _, err := was(o, handle); err != nil {
			return nil, err
		}
		return &recordingLink{}, nil
	}
	passwordSet(t)
	path := profileTrial(t)
	// A real minimum off time, well above one decision, so the protection
	// against starts, not the control, is what holds a restart.
	profPath := filepath.Join(filepath.Dir(path), "onoff.yaml")
	prof, err := os.ReadFile(profPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prof), "min_off: 1s") {
		t.Fatal("the example on/off profile declares no minimum off time to lengthen")
	}
	if err := os.WriteFile(profPath, []byte(strings.Replace(string(prof), "min_off: 1s", "min_off: 5m", 1)), 0o600); err != nil {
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
	defer func() { runClock, stopped, simulatedProfiles = wasClock, wasStop, wasProf }()
	runClock = func() (clock.Clock, func(time.Duration)) { return vclk, advance }
	simulatedProfiles = func(ad *profiledev.Adapter, f *simprofile.Fleet) { a, fleet = ad, f }
	stopped = func() { act(fleet.Device("onoff-device"), fleet.Device("device"), advance, vclk.Now) }
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	return errOut.String()
}

// starts is how many times the commands turn the load on after it was off.
func starts(cmds []string) (n int) {
	for i := 1; i < len(cmds); i++ {
		if cmds[i] == "ON" && cmds[i-1] == "OFF" {
			n++
		}
	}
	return n
}

// REQ-SELF-STOPPED-LOAD-001.C1, .C2, DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES,
// DEC-SIMULATION-EXERCISES-SYSTEM-NOT-DEVICE-MODEL: a run of the simulate
// command, with the simulated on/off device reached through its profile over
// the test broker (declaring a minimum off time of five minutes), judged by the
// commands the load receives. A device that stops and reports it has all it
// needs is left idle, never switched off and on, however long, and is commanded
// and draws again once it is in need; one that stops without that report is
// not commanded to run inside its minimum off time, and is then restarted once
// as its counted resume.
func TestASatisfiedProfileDeviceIsLeftIdleButASelfStoppedOneIsRestartedAfterItsMinimumOff(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole simulated run in virtual time; runs in the daily full run and on demand")
	}
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	log := satisfiedDay(t, func(dev, other *simprofile.Device, advance func(time.Duration), now func() time.Time) {
		// The other load is out of the way, so the surplus is this load's.
		other.SetUnavailable(true)
		other.Report()
		advance(20 * time.Minute)
		if w := dev.DrawW(now()); w != 2000 {
			fail("before it is satisfied the load draws %.0f W, want 2000 W", w)
		}
		mark := len(dev.Commands())
		since := func() []string {
			c := dev.Commands()[mark:]
			mark += len(c)
			return c
		}
		since()

		// A self-stop with no satisfied report: not commanded to run inside the
		// five minutes of its minimum off time, one decision short of it
		// included, then restarted once.
		dev.ChangeByItself(false)
		advance(5*time.Minute - 10*time.Second)
		if c := since(); starts(c) != 0 || dev.DrawW(now()) != 0 {
			fail("the load was commanded to run %v inside its minimum off time, drawing %.0f W", compress(c), dev.DrawW(now()))
		}
		advance(25*time.Minute + 10*time.Second)
		c := since()
		if n := starts(c); n != 1 {
			fail("the load was restarted %d times after its minimum off time, want its one resume: %v", n, compress(c))
		}
		if w := dev.DrawW(now()); w != 2000 {
			fail("the load draws %.0f W after its resume, want 2000 W", w)
		}

		// Satisfied: well past the retry interval, never switched off and on.
		dev.Satisfy(true)
		dev.Report()
		advance(30 * time.Minute)
		if c := since(); slices.Contains(c, "OFF") || starts(c) != 0 {
			fail("a satisfied load was switched off and on in 30 minutes: %v", compress(c))
		}
		if w := dev.DrawW(now()); w != 0 {
			fail("a satisfied load draws %.0f W", w)
		}

		// In need again: commanded, and draws.
		dev.Satisfy(false)
		dev.Report()
		advance(10 * time.Minute)
		if c := since(); !slices.Contains(c, "ON") {
			fail("a load that is in need again was not commanded on")
		}
		if w := dev.DrawW(now()); w != 2000 {
			fail("a load that is in need again draws %.0f W, want 2000 W", w)
		}
	})
	for _, f := range failures {
		t.Errorf("%s", f)
	}
	if t.Failed() {
		t.Logf("%s", log)
	}
}

func compress(c []string) []string {
	var out []string
	for _, x := range c {
		if len(out) == 0 || out[len(out)-1] != x {
			out = append(out, x)
		}
	}
	return out
}
