package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/simstate"
)

// view is a home-automation system's view of the test broker: the latest
// message on each topic.
type view struct {
	c    mqtt.Client
	msgs chan [2]string
	seen map[string]string
	// log, once set, keeps every payload taken in, by topic.
	log map[string][]string
}

func watchBroker(t *testing.T, b *brokertest.Broker) *view {
	t.Helper()
	v := &view{seen: map[string]string{}, msgs: make(chan [2]string, 4096)}
	c := mqtt.NewClient(mqtt.NewClientOptions().AddBroker(b.URL).SetClientID("ha-view").SetCleanSession(true))
	if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the view cannot connect")
	}
	t.Cleanup(func() { c.Disconnect(100) })
	v.c = c
	if tok := c.Subscribe("#", 1, func(_ mqtt.Client, m mqtt.Message) { v.msgs <- [2]string{m.Topic(), string(m.Payload())} }); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the view cannot subscribe")
	}
	return v
}

// get is the latest payload on a topic as of now.
func (v *view) get(topic string) string {
	for {
		select {
		case m := <-v.msgs:
			v.seen[m[0]] = m[1]
			if v.log != nil {
				v.log[m[0]] = append(v.log[m[0]], m[1])
			}
		default:
			return v.seen[topic]
		}
	}
}

func (v *view) publish(t *testing.T, topic, payload string) {
	t.Helper()
	if tok := v.c.Publish(topic, 1, false, payload); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the view cannot publish")
	}
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

// liveSite is the example with its broker at b, its state kept in a fresh
// directory, and simulation.live set.
func liveSite(t *testing.T, b *brokertest.Broker, extra string) (path, dir string) {
	t.Helper()
	dir = t.TempDir()
	path = writeEdited(t, `  listen: ":8887"`, `  listen: ":`+freePort(t)+`"`+"\n\nsimulation:\n  live: true"+extra)
	body, _ := os.ReadFile(path)
	s := strings.Replace(string(body), "tcp://broker.example:1883", b.URL, 1)
	s = strings.Replace(s, "state_dir: /var/lib/solcharge", "state_dir: "+dir, 1)
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

// REQ-LIVE-SIMULATION-001.C1, .C2, .C3, .C5, .C7, .C9: a loopback run in virtual
// time on the real broker feeds real-style site readings over the broker,
// commissions the simulated charger with the real check, controls it on the
// combined measurement, sets its vehicle over the broker, shows the real and the
// combined grid in the home-automation view, states what it is, and finds the
// vehicle as the household left it after a restart.
func TestLiveSimulationLoopback(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: commissions a simulated charger over a real OCPP link and a real broker end to end; runs in the daily full run and on demand")
	}
	b := brokertest.Start(t)
	v := watchBroker(t, b)
	path, dir := liveSite(t, b, "")
	getenvWas := getenv
	getenv = func(k string) (string, bool) { return "pw", k == config.PasswordEnv }
	t.Cleanup(func() { getenv = getenvWas })
	vclk := simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))

	var gridSeen atomic.Int64
	wasConnect := connect
	t.Cleanup(func() { connect = wasConnect })
	connect = func(o broker.Options, h func(broker.Message)) (closer, error) {
		l, err := broker.Connect(o, func(m broker.Message) {
			h(m)
			if m.Topic == "site/grid" {
				gridSeen.Add(1)
			}
		})
		if err != nil {
			return nil, err
		}
		return l, nil
	}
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
		t.Errorf("the charge point never settled")
	}
	// Each virtual second the site meter publishes the real grid reading, an
	// export of 3 kW, over the broker, and the run has received it before time
	// moves on. The reading is taken once the charge point has settled, so it follows
	// the load's change as a real meter's sample would.
	var feedStopped atomic.Bool
	reading := func() {
		if feedStopped.Load() {
			return
		}
		before := gridSeen.Load()
		for end := time.Now().Add(5 * time.Second); gridSeen.Load() == before && time.Now().Before(end); time.Sleep(time.Millisecond) {
			b.Publish(t, "site/grid", []byte(`{"power": -3000}`), false)
		}
	}
	// The meter samples half way between whole seconds, where nothing the run
	// does falls, so a sample is never taken at the very instant of a change it
	// is judged against.
	advance := func(d time.Duration) {
		for done := time.Duration(0); done < d; done += time.Second {
			vclk.Advance(500 * time.Millisecond)
			settle()
			// the central system answers a call before its driver has updated
			// the load's report: give it that moment before the meter samples
			time.Sleep(2 * time.Millisecond)
			reading()
			vclk.Advance(500 * time.Millisecond)
			settle()
		}
	}
	wasSim, wasClock, wasStop := simulated, runClock, stopped
	t.Cleanup(func() { simulated, runClock, stopped = wasSim, wasClock, wasStop })
	runClock = func() (clock.Clock, func(time.Duration)) { return vclk, advance }
	simulated = func(c *simcp.ChargePoint) { cp = c }
	stopped = func() {
		advance(10 * time.Minute)
		// C1, C7: the real grid is the meter's, and the figure control decided
		// on has the charger's draw added to it.
		until(t, "the view shows the real and the combined grid", func() bool {
			return v.get("solcharge/site/real_grid_w") == "-3000.0" && v.get("solcharge/site/control_grid_w") != "" &&
				v.get("solcharge/site/control_grid_w") != "-3000.0"
		})
		if got := v.get("solcharge/site/run_mode"); got != "simulated devices on real site measurements" {
			t.Errorf("the run states %q", got)
		}
		if cp.LimitA() <= 6 {
			t.Errorf("the charger was left at %v A on 3 kW of real export, want it raised", cp.LimitA())
		}
		// REQ-LIVE-SIMULATION-001.C5: the real feed stops; once its last reading
		// is old the charger is not raised, and falls to its floor.
		feedStopped.Store(true)
		advance(10 * time.Minute)
		if cp.LimitA() > 6 {
			t.Errorf("the charger sits at %v A with no real reading for 10 minutes, want its floor", cp.LimitA())
		}
		// C3: set the vehicle over the broker.
		v.publish(t, "solcharge/load/charger/state_of_charge/set", "63")
		v.publish(t, "solcharge/load/charger/vehicle_connected/set", "OFF")
		until(t, "the vehicle is set from home automation", func() bool {
			pct, _ := cp.SoC()
			return !cp.Plugged() && pct >= 63 && pct < 70
		})
		until(t, "the set state is shown", func() bool { return v.get("solcharge/load/charger/vehicle_connected") == "OFF" })
	}
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	log := errOut.String()
	if !strings.Contains(log, "load charger: commissioning check PASSED") || !strings.Contains(log, "read live from the broker") {
		t.Fatalf("the live run did not commission the simulated charger and say it is live:\n%s", log)
	}
	// DEC-SIMULATE-LIVE-IS-EXPLICIT: a live run does not call the site simulated.
	if !strings.Contains(log, "controlling the simulated devices from the real site's measurements") || strings.Contains(log, "simulated site") {
		t.Errorf("the live run calls the real site simulated:\n%s", log)
	}
	// C9: the household's state was kept, apart from the site's state file.
	kept, err := simstate.Read(simstate.Dir(dir))
	if err != nil {
		t.Fatalf("the simulated devices' state was not kept: %v", err)
	}
	if d := kept["charger"]; d.Plugged || d.SoCPct < 63 || d.SoCPct > 70 {
		t.Errorf("kept state %+v, want the vehicle unplugged at about 63 %%", d)
	}
	if _, err := os.Stat(dir + "/state.json"); err == nil {
		t.Error("the simulation wrote the site's state file")
	}
	body, _ := os.ReadFile(dir + "/" + simstate.DirName + "/state.json")
	if strings.Contains(string(body), "pw") && strings.Contains(strings.ToLower(string(body)), "password") {
		t.Errorf("the simulation state holds a credential: %s", body)
	}

	// A restart finds the vehicle as the household left it, and a retained
	// command left on the broker is not acted on.
	b.Publish(t, "solcharge/load/charger/state_of_charge/set", []byte("5"), true)
	b.Publish(t, "solcharge/load/charger/vehicle_connected/set", []byte("ON"), true)
	checkWas := checkLoad
	t.Cleanup(func() { checkLoad = checkWas })
	checkLoad = func(context.Context, commission.Env) commission.Record { return commission.Record{} }
	var startedPlugged bool
	var startedSoC float64
	runClock = func() (clock.Clock, func(time.Duration)) { return vclk, func(time.Duration) {} }
	simulated = func(c *simcp.ChargePoint) { cp = c; startedPlugged = c.Plugged(); startedSoC, _ = c.SoC() }
	stopped = func() { time.Sleep(200 * time.Millisecond) }
	errOut2 := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut2); code != exitOK {
		t.Fatalf("restart: exit %d: %s", code, errOut2.String())
	}
	if startedPlugged || startedSoC < 63 || startedSoC > 70 {
		t.Errorf("after a restart the vehicle starts plugged=%v at %v %%, want unplugged at about 63 %%", startedPlugged, startedSoC)
	}
	if cp.Plugged() {
		t.Error("a retained command plugged the vehicle in after the restart")
	}
}

// REQ-LIVE-SIMULATION-001.C7, DEC-SIMULATE-LIVE-IS-EXPLICIT: a run with no live
// request is scripted: it says so in the home-automation view, needs the real
// site's measurements not at all, and never subscribes to them.
func TestScriptedSimulationSaysScripted(t *testing.T) {
	b := brokertest.Start(t)
	v := watchBroker(t, b)
	path := writeEdited(t, `  listen: ":8887"`, `  listen: ":`+freePort(t)+`"`+fastMeter)
	body, _ := os.ReadFile(path)
	s := strings.Replace(string(body), "tcp://broker.example:1883", b.URL, 1)
	s = strings.Replace(s, "state_dir: /var/lib/solcharge", "state_dir: "+t.TempDir(), 1)
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	passwordSet(t)
	var topics []string
	wasConnect := connect
	t.Cleanup(func() { connect = wasConnect })
	connect = func(o broker.Options, h func(broker.Message)) (closer, error) {
		topics = o.Topics
		l, err := broker.Connect(o, h)
		if err != nil {
			return nil, err
		}
		return l, nil
	}
	checkWas, stopWas := checkLoad, stopped
	t.Cleanup(func() { checkLoad, stopped = checkWas, stopWas })
	checkLoad = func(context.Context, commission.Env) commission.Record { return commission.Record{} }
	stopped = func() {
		until(t, "the view says the run is scripted", func() bool {
			return v.get("solcharge/site/run_mode") == "simulated devices on scripted site measurements"
		})
		until(t, "the scripted figure is shown", func() bool { return v.get("solcharge/site/real_grid_w") != "" })
		wantZoneAnnounced(t, v.get)
	}
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	for _, tp := range topics {
		if tp == "site/grid" {
			t.Errorf("a scripted run subscribed to the real site's measurement %q", tp)
		}
	}
}

// REQ-LIVE-SIMULATION-001.C2: a simulation run is refused, naming the clash,
// before anything starts, when it would publish over a real measurement; and the
// validate command reports the same for a file that asks for live measurements.
func TestSimulationRefusesAClash(t *testing.T) {
	passwordSet(t)
	for _, live := range []bool{false, true} {
		extra := ""
		if live {
			extra = "\n\nsimulation:\n  live: true"
		}
		path := writeEdited(t, `  listen: ":8887"`, `  listen: ":`+freePort(t)+`"`+extra)
		body, _ := os.ReadFile(path)
		s := strings.Replace(string(body), "    topic: site/grid\n", "    topic: solcharge/site/grid\n", 1)
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		fakeBroker(t, nil)
		passwordSet(t)
		startedAny := false
		was := startSimulators
		startSimulators = func(*config.Installation, clock.Clock, *simsite.Site, string, *fleet) (func(), error) {
			startedAny = true
			return func() {}, nil
		}
		var out, errOut bytes.Buffer
		code := run([]string{"simulate", path}, &out, &errOut)
		startSimulators = was
		if code != exitRefused || !strings.Contains(errOut.String(), "refused") || !strings.Contains(errOut.String(), "the grid measurement") || startedAny {
			t.Errorf("live=%v: exit %d, started %v, want a refusal naming the clash:\n%s", live, code, startedAny, errOut.String())
		}
		out.Reset()
		errOut.Reset()
		code = run([]string{"validate", path}, &out, &errOut)
		if live && (code != exitRefused || !strings.Contains(out.String(), "the grid measurement")) {
			t.Errorf("validate of a live file with a clash: exit %d:\n%s", code, out.String())
		}
		if !live && code != exitOK {
			t.Errorf("validate of a scripted file: exit %d:\n%s", code, out.String())
		}
	}
}

// DEC-SIMULATE-LIVE-IS-EXPLICIT: a scripted run whose broker password cannot be
// read when it starts (the file read as valid, then went) runs without the
// home-automation view and says so; a live run refuses to start. The file is read
// as valid with the password set, then the password goes.
func TestSimulationWithoutABrokerPassword(t *testing.T) {
	for _, live := range []bool{false, true} {
		extra := fastMeter
		if live {
			extra = "\n\nsimulation:\n  live: true"
		}
		path := writeEdited(t, `  listen: ":8887"`, `  listen: ":`+freePort(t)+`"`+extra)
		fakeBroker(t, nil)
		passwordSet(t)
		var out bytes.Buffer
		inst, code := read(path, &out, &out)
		if inst == nil {
			t.Fatalf("exit %d: %s", code, out.String())
		}
		getenv = func(string) (string, bool) { return "", false } // and the password file is absent on this host
		connected := false
		connect = func(broker.Options, func(broker.Message)) (closer, error) { connected = true; return &link{}, nil }
		checkWas, stopWas := checkLoad, stopped
		checkLoad = func(context.Context, commission.Env) commission.Record { return commission.Record{} }
		stopped = func() {}
		errOut := &safeBuf{}
		code = simulate(path, inst, errOut)
		checkLoad, stopped = checkWas, stopWas
		if connected {
			t.Errorf("live=%v: connected to the broker with no password", live)
		}
		switch {
		case live && (code != exitRefused || !strings.Contains(errOut.String(), "password")):
			t.Errorf("a live run with no password: exit %d, want it refused naming the password:\n%s", code, errOut.String())
		case !live && (code != exitOK || !strings.Contains(errOut.String(), "runs without the home-automation view")):
			t.Errorf("a scripted run with no password: exit %d, want it to run and say it has no view:\n%s", code, errOut.String())
		}
	}
}

// REQ-LIVE-SIMULATION-001.C4: the shipped example documents a trial's load entry
// as the real device's entry differing only in where the device is reached, its
// simulation section (every setting of it accepted as shown) switches on live
// measurements, and the setup docs explain running a trial, with reserved
// example names only.
func TestShippedExampleAndDocsExplainTheLiveTrial(t *testing.T) {
	passwordSet(t)
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	ex := string(b)
	for _, want := range []string{"A trial's load entry is the real device's entry, unchanged", "simulation.live", "base_topic and node_id"} {
		if !strings.Contains(ex, want) {
			t.Errorf("the example does not say %q", want)
		}
	}
	// the simulation section, uncommented as shown, is accepted
	a := strings.Index(ex, "# simulation:")
	z := strings.Index(ex[a:], "\n\n")
	block := ex[a : a+z]
	var open []string
	for _, l := range strings.Split(block, "\n") {
		l = strings.TrimPrefix(l, "# ")
		l = strings.TrimPrefix(l, "#")
		if strings.TrimSpace(l) == "" || strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		open = append(open, l)
	}
	path := writeEdited(t, `  listen: ":8887"`, `  listen: ":8887"`+"\n\n"+strings.Join(open, "\n"))
	var out, errOut bytes.Buffer
	if code := run([]string{"validate", path}, &out, &errOut); code != exitOK {
		t.Fatalf("the example's simulation section as shown is refused:\n%s\n%s", out.String(), strings.Join(open, "\n"))
	}
	setup, err := os.ReadFile("../../docs/SETUP.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"simulation.live: true", "home_automation.base_topic", "node_id", "Vehicle connected", "state of charge", "needs no broker"} {
		if !strings.Contains(string(setup), want) {
			t.Errorf("SETUP.md does not say %q", want)
		}
	}
	if strings.Contains(string(setup), "It needs no broker and no real charger") {
		t.Error("SETUP.md still says the simulation mode needs no broker")
	}
}

// wantZoneAnnounced checks that the site's time zone is announced for the card,
// which finds it by name (OBL-USABILITY-001.C1,
// DEC-HA-CARD-AND-ANSWERED-COMMANDS).
func wantZoneAnnounced(t *testing.T, get func(string) string) {
	t.Helper()
	const config, state = "homeassistant/sensor/solcharge/time_zone/config", "solcharge/site/time_zone"
	until(t, "the time zone is announced", func() bool { return get(config) != "" && get(state) != "" })
	var c struct {
		Name  string              `json:"name"`
		State string              `json:"state_topic"`
		Avail []map[string]string `json:"availability"`
	}
	if err := json.Unmarshal([]byte(get(config)), &c); err != nil || c.Name != "Time zone" || c.State != state ||
		len(c.Avail) != 1 || c.Avail[0]["topic"] != "solcharge/status" {
		t.Errorf("the time zone is announced as %q: %v", get(config), err)
	}
	if got := get(state); got != "Europe/London" {
		t.Errorf("the time zone is %q, want the configured Europe/London", got)
	}
}
