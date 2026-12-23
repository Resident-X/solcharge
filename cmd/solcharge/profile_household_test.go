package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simprofile"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/simstate"
)

const (
	hhSat  = "solcharge/load/onoff-device/satisfied"
	hhDraw = "solcharge/load/onoff-device/draw_w"
)

// REQ-LIVE-SIMULATION-001.C3, REQ-LIVE-SIMULATION-001.C9,
// DEC-SIMULATION-EXERCISES-SYSTEM-NOT-DEVICE-MODEL,
// DEC-SIMULATED-STATE-SURVIVES-RESTART: a run of the simulate command on the
// shipped profile example, with an on/off profile load added, over the test
// broker. The on/off load that reports satisfied is offered one control, set
// from home automation: satisfied, it draws nothing whatever it is commanded and
// the view shows it idle; in need, it draws as commanded. A payload that is no
// state is not acted on (near-miss), the continuous load is offered no control
// (boundary), and after a restart the state is as the household left it, in each
// state, with a retained command to the opposite not acted on.
func TestAHouseholdSetsAProfileLoadSatisfiedAndItSurvivesARestart(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip("slow: whole simulated runs in virtual time over a real broker; runs in the daily full run and on demand")
	}
	for _, c := range []struct {
		name      string
		satisfied bool
	}{{"satisfied", true}, {"in need", false}} {
		t.Run(c.name, func(t *testing.T) {
			b := brokertest.Start(t)
			v := watchBroker(t, b)
			path := profileTrial(t)
			body, _ := os.ReadFile(path)
			text := strings.Replace(string(body), "tcp://broker.example:1883", b.URL, 1)
			// an on/off load whose profile reports no satisfied state
			text = strings.Replace(text, "  onoff: onoff.yaml\n", "  onoff: onoff.yaml\n  plain: plain.yaml\n", 1)
			i := strings.Index(text, "  - name: onoff-device")
			text += strings.Replace(strings.Replace(text[i:], "onoff-device", "plain-device", 1), "profile: onoff\n    base_topic: home/onoff/", "profile: plain\n    base_topic: home/plain/", 1)
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			noSat := strings.Replace(onOffExampleProfile, "  satisfied:\n    topic: need\n    states: {\"1\": satisfied, \"0\": in-need}\n", "", 1)
			if noSat == onOffExampleProfile {
				t.Fatal("the on/off profile has no satisfied role to remove")
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "plain.yaml"), []byte(noSat), 0o600); err != nil {
				t.Fatal(err)
			}
			passwordSet(t)
			vclk := simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
			var a *profiledev.Adapter
			var fleet *simprofile.Fleet
			var atStart bool
			advance := func(d time.Duration) {
				for done := time.Duration(0); done < d; done += time.Second {
					a.Quiesce()
					vclk.Advance(time.Second)
					a.Quiesce()
				}
			}
			wasClock, wasStop, wasProf, wasCheck := runClock, stopped, simulatedProfiles, checkLoad
			t.Cleanup(func() { runClock, stopped, simulatedProfiles, checkLoad = wasClock, wasStop, wasProf, wasCheck })
			simulatedProfiles = func(ad *profiledev.Adapter, f *simprofile.Fleet) {
				a, fleet = ad, f
				atStart = f.Device("onoff-device").Satisfied()
			}
			var failures []string
			fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
			waitFor := func(what string, ok func() bool) bool {
				for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
					if ok() {
						return true
					}
				}
				fail("never: %s", what)
				return false
			}

			// First run: the household sets the state.
			runClock = func() (clock.Clock, func(time.Duration)) { return vclk, advance }
			stopped = func() {
				dev := fleet.Device("onoff-device")
				fleet.Device("device").SetUnavailable(true)
				fleet.Device("device").Report()
				fleet.Device("plain-device").SetUnavailable(true) // keep it from taking the spare solar
				fleet.Device("plain-device").Report()
				if !waitFor("the control is shown in need", func() bool { return v.get(hhSat) == "OFF" }) {
					return
				}
				for k := range v.seen {
					if strings.Contains(k, "/load/device/satisfied") {
						fail("the continuous load is offered a control: %s", k)
					}
				}
				waitFor("the load with no satisfied role is published, so the absence of a control means something", func() bool { return v.get("solcharge/load/plain-device/draw_w") != "" })
				for k := range v.seen {
					if strings.Contains(k, "/load/plain-device/satisfied") {
						fail("a load whose profile reports no satisfied state is offered a control: %s", k)
					}
				}
				advance(20 * time.Minute)
				if w := dev.DrawW(vclk.Now()); w != 2000 {
					fail("in need the load draws %.0f W, want 2000 W", w)
				}
				// near-miss: no state
				v.publish(t, hhSat+"/set", "maybe")
				advance(time.Minute)
				if dev.Satisfied() || v.get(hhSat) != "OFF" {
					fail("a payload that is no state changed the load")
				}
				v.publish(t, hhSat+"/set", "on") // wrong case: the switch accepts only ON and OFF
				advance(time.Minute)
				if dev.Satisfied() || v.get(hhSat) != "OFF" {
					fail("a payload in the wrong case changed the load")
				}
				v.publish(t, hhSat+"/set", "ON")
				waitFor("the load is set satisfied", dev.Satisfied)
				waitFor("the view shows it satisfied", func() bool { return v.get(hhSat) == "ON" })
				advance(30 * time.Minute)
				if w := dev.DrawW(vclk.Now()); w != 0 {
					fail("a satisfied load draws %.0f W", w)
				}
				waitFor("the view shows the load idle", func() bool { return v.get(hhDraw) == "0.0" })
				if !c.satisfied {
					v.publish(t, hhSat+"/set", "OFF")
					waitFor("the load is set in need", func() bool { return !dev.Satisfied() })
					advance(20 * time.Minute)
					if w := dev.DrawW(vclk.Now()); w != 2000 {
						fail("set in need again, the load draws %.0f W, want 2000 W", w)
					}
				}
			}
			var out bytes.Buffer
			errOut := &safeBuf{}
			if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
				t.Fatalf("exit %d: %s", code, errOut.String())
			}
			for _, f := range failures {
				t.Errorf("%s", f)
			}
			if t.Failed() {
				t.Fatalf("%s", errOut.String())
			}
			stateDir := ""
			for _, l := range strings.Split(string(mustRead(t, path)), "\n") {
				if rest, ok := strings.CutPrefix(l, "state_dir: "); ok {
					stateDir = rest
				}
			}
			kept, err := simstate.Read(simstate.Dir(stateDir))
			if err != nil {
				t.Fatalf("the state was not kept for a run with no charger: %v", err)
			}
			if got := kept["onoff-device"].Satisfied; got != c.satisfied {
				t.Errorf("kept satisfied=%v, want %v", got, c.satisfied)
			}
			if _, ok := kept["device"]; ok {
				t.Errorf("state was kept for the continuous load: %+v", kept["device"])
			}

			// Restart: a retained command to the opposite is not acted on.
			opposite := "ON"
			if c.satisfied {
				opposite = "OFF"
			}
			b.Publish(t, hhSat+"/set", []byte(opposite), true)
			runClock = func() (clock.Clock, func(time.Duration)) { return vclk, advance }
			v.get(hhSat) // drain, then forget the first run's view so only the restarted run's shows
			delete(v.seen, hhSat)
			delete(v.seen, hhDraw)
			atStart, fleet = !c.satisfied, nil
			restartFired := false
			stopped = func() {
				restartFired = true
				for _, n := range []string{"device", "plain-device"} {
					fleet.Device(n).SetUnavailable(true) // as in the first run, so only this load can draw
					fleet.Device(n).Report()
				}
				advance(20 * time.Minute)
				wantSat, idle := "OFF", false
				if c.satisfied {
					wantSat, idle = "ON", true
				}
				waitFor("the restarted run shows the load as the household left it", func() bool { return v.get(hhSat) == wantSat })
				waitFor("the restarted run shows the draw", func() bool {
					d := v.get(hhDraw)
					return d != "" && (d == "0.0") == idle
				})
			}
			errOut2 := &safeBuf{}
			if code := run([]string{"simulate", path}, &out, errOut2); code != exitOK {
				t.Fatalf("restart: exit %d: %s", code, errOut2.String())
			}
			for _, f := range failures {
				t.Errorf("%s", f)
			}
			if !restartFired || fleet == nil {
				t.Fatal("the restarted run did not start the simulated fleet")
			}
			if atStart != c.satisfied {
				t.Errorf("after a restart the load starts satisfied=%v, want %v", atStart, c.satisfied)
			}
			if got := fleet.Device("onoff-device").Satisfied(); got != c.satisfied {
				t.Errorf("a retained command changed the load to satisfied=%v after the restart", got)
			}
		})
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// REQ-LIVE-SIMULATION-001.C3: the control is offered only for an on/off load
// driven by a profile that reports a satisfied state; a continuous load, a load
// whose profile reports none and a load with no profile are offered none.
func TestOnlyAnOnOffProfileLoadThatReportsSatisfiedIsOfferedTheControl(t *testing.T) {
	mk := func(profile string, shape device.Shape, roles ...string) config.Load {
		l := config.Load{Profile: profile, Roles: map[string]config.Role{}}
		l.Declaration.Shape = shape
		for _, r := range roles {
			l.Roles[r] = config.Role{}
		}
		return l
	}
	for _, c := range []struct {
		name string
		l    config.Load
		want bool
	}{
		{"on/off with the role", mk("p", device.Discrete, "satisfied", "draw"), true},
		{"on/off without the role", mk("p", device.Discrete, "draw"), false},
		{"continuous with the role", mk("p", device.Continuous, "satisfied"), false},
		{"no profile", mk("", device.Discrete, "satisfied"), false},
	} {
		if got := satisfiable(c.l); got != c.want {
			t.Errorf("%s: offered=%v, want %v", c.name, got, c.want)
		}
	}
}
