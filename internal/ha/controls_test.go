package ha_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// simRig is a publisher of a simulated run, with a vehicle's two controls, on a
// real broker link.
type simRig struct {
	w   *watcher
	pub *ha.Publisher
	clk *simsite.Virtual

	mu    sync.Mutex
	on    []bool
	socs  []float64
	state string
}

func (r *simRig) got() ([]bool, []float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]bool(nil), r.on...), append([]float64(nil), r.socs...)
}

// newSimRig starts the publisher after retained holds been published to the
// broker, as a restart finds them.
func newSimRig(t *testing.T, live bool, retained map[string]string) *simRig {
	t.Helper()
	b := brokertest.Start(t)
	r := &simRig{clk: simsite.NewVirtual(t0), w: watch(t, b), state: "ON"}
	for topic, payload := range retained {
		b.Publish(t, topic, []byte(payload), true)
	}
	r.pub = ha.New(ha.Options{Clock: r.clk, Names: names, Interval: interval, Wait: 2 * time.Second,
		Simulation: &ha.Simulation{Live: live},
		Controls: []ha.Control{
			{Load: "car", Key: "vehicle_connected", Name: "Vehicle connected", Kind: ha.Switch,
				SetOn: func(on bool) { r.mu.Lock(); r.on = append(r.on, on); r.mu.Unlock() },
				Get:   func() (string, bool) { return r.state, true }},
			{Load: "car", Key: "state_of_charge", Name: "Vehicle state of charge", Kind: ha.Number, Min: 0, Max: 100, Unit: "%",
				SetNumber: func(v float64) { r.mu.Lock(); r.socs = append(r.socs, v); r.mu.Unlock() },
				Get:       func() (string, bool) { return "42.0", true }},
		}})
	l, err := broker.Connect(broker.Options{URL: b.URL, ClientID: clientID, Topics: r.pub.Topics(), Retry: 20 * time.Millisecond,
		Will: r.pub.Will(), OnConnect: r.pub.Connected}, func(m broker.Message) { r.pub.Receive(m) })
	if err != nil {
		t.Fatal(err)
	}
	r.pub.Attach(l)
	t.Cleanup(func() { r.pub.Close(); l.Close() })
	in := site.Inputs{Grid: site.Reading{Value: 10, Received: r.clk.Now()}}
	r.pub.Observe(loop.Observation{At: r.clk.Now(), Cfg: siteCfg, Real: in, Control: in,
		Loads: []loop.LoadView{{Name: "car", Linked: true, Draw: site.Reading{Received: r.clk.Now()}, Bounds: site.Bounds{MaxAge: 25 * time.Second, Min: -40, Max: 9000}}}})
	return r
}

// REQ-LIVE-SIMULATION-001.C7: wherever the household reads the system's state, a
// run with simulated devices states that its devices are simulated and whether
// its site measurements are real or scripted.
func TestRunStatesItIsSimulatedAndWhetherLive(t *testing.T) {
	for _, c := range []struct {
		live bool
		want string
	}{
		{false, "simulated devices on scripted site measurements"},
		{true, "simulated devices on real site measurements"},
	} {
		r := newSimRig(t, c.live, nil)
		r.w.expect(t, "solcharge/site/run_mode", c.want)
		var cfg map[string]any
		eventually(t, "the run mode is announced", func() bool {
			p := r.w.get("homeassistant/sensor/solcharge/run_mode/config")
			return p != "" && json.Unmarshal([]byte(p), &cfg) == nil
		})
		if cfg["state_topic"] != "solcharge/site/run_mode" {
			t.Errorf("the run mode entity reads %v", cfg["state_topic"])
		}
		eventually(t, "the load's device is announced", func() bool {
			return r.w.get("homeassistant/sensor/solcharge_car/draw_w/config") != ""
		})
		_ = json.Unmarshal([]byte(r.w.get("homeassistant/sensor/solcharge_car/draw_w/config")), &cfg)
		dev := cfg["device"].(map[string]any)
		if !strings.Contains(dev["name"].(string), "simulated") {
			t.Errorf("the load's device is named %v, which does not say it is simulated", dev["name"])
		}
	}
}

// REQ-LIVE-SIMULATION-001: a run with no simulated device is the real system
// and states no run mode.
func TestARunWithNoSimulatedDeviceStatesNoMode(t *testing.T) {
	r := newRig(t)
	r.observe(100, 0, up("car"))
	r.w.expect(t, siteTopic("real_grid_w"), "100.0")
	if r.w.count("solcharge/site/run_mode") != 0 || r.w.get("homeassistant/sensor/solcharge/run_mode/config") != "" {
		t.Error("a run with no simulated device announces a run mode")
	}
}

// REQ-LIVE-SIMULATION-001.C3: each simulated device's household-driven state is
// offered as a control on the load's device, setting it reaches the device, a
// command out of bounds or not understood is ignored, and a retained or
// replayed command is not acted on.
func TestControlsSetTheSimulatedDevice(t *testing.T) {
	r := newSimRig(t, false, map[string]string{
		"solcharge/load/car/vehicle_connected/set": "OFF",
		"solcharge/load/car/state_of_charge/set":   "5",
	})
	var sw, num map[string]any
	eventually(t, "the controls are announced", func() bool {
		a, b := r.w.get("homeassistant/switch/solcharge_car/vehicle_connected/config"), r.w.get("homeassistant/number/solcharge_car/state_of_charge/config")
		return json.Unmarshal([]byte(a), &sw) == nil && json.Unmarshal([]byte(b), &num) == nil
	})
	if sw["command_topic"] != "solcharge/load/car/vehicle_connected/set" || sw["state_topic"] != "solcharge/load/car/vehicle_connected" ||
		sw["payload_on"] != "ON" || sw["payload_off"] != "OFF" {
		t.Errorf("the switch is announced as %v", sw)
	}
	if num["command_topic"] != "solcharge/load/car/state_of_charge/set" || num["min"] != 0.0 || num["max"] != 100.0 {
		t.Errorf("the number is announced as %v", num)
	}
	r.w.expect(t, "solcharge/load/car/vehicle_connected", "ON")
	r.w.expect(t, "solcharge/load/car/state_of_charge", "42.0")
	// commands retained before the run started were delivered marked replayed
	time.Sleep(100 * time.Millisecond)
	if on, socs := r.got(); len(on) != 0 || len(socs) != 0 {
		t.Fatalf("a retained command was acted on: %v %v", on, socs)
	}
	for _, c := range []struct{ topic, payload string }{
		{"solcharge/load/car/state_of_charge/set", "101"}, {"solcharge/load/car/state_of_charge/set", "-1"},
		{"solcharge/load/car/state_of_charge/set", "NaN"}, {"solcharge/load/car/state_of_charge/set", "full"},
		{"solcharge/load/car/vehicle_connected/set", "maybe"}, {"solcharge/load/other/vehicle_connected/set", "ON"},
	} {
		r.w.publish(t, c.topic, c.payload, false)
	}
	r.w.publish(t, "solcharge/load/car/vehicle_connected/set", "OFF", false)
	r.w.publish(t, "solcharge/load/car/state_of_charge/set", " 77.5 ", false)
	eventually(t, "the valid commands arrive", func() bool { on, socs := r.got(); return len(on) == 1 && len(socs) == 1 })
	time.Sleep(50 * time.Millisecond)
	on, socs := r.got()
	if len(on) != 1 || on[0] || len(socs) != 1 || socs[0] != 77.5 {
		t.Errorf("acted on %v and %v, want only OFF and 77.5", on, socs)
	}
}

func dispatchPub(t *testing.T, c ...ha.Control) *ha.Publisher {
	t.Helper()
	p := ha.New(ha.Options{Clock: simsite.NewVirtual(t0), Names: names, Interval: interval, Wait: time.Second, Simulation: &ha.Simulation{}, Controls: c})
	t.Cleanup(p.Close)
	return p
}

func cmdTopic(key string) string { return names.BaseTopic + "/load/car/" + key + "/set" }

// OBL-SAFETY-001.C11: a control whose Set blocks (a slow charger write or a
// stalled state write) never delays Receive, which runs on the broker's
// intake, so the real grid feed behind it is still delivered on time; a full
// queue never blocks the receiver, and the last value sent is the one that
// ends up applied.
func TestBlockedControlNeverStallsReceive(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	var socs []float64
	p := dispatchPub(t, ha.Control{Load: "car", Key: "state_of_charge", Name: "SoC", Kind: ha.Number, Min: 0, Max: 100,
		SetNumber: func(v float64) {
			<-release
			mu.Lock()
			socs = append(socs, v)
			mu.Unlock()
		}, Get: func() (string, bool) { return "1", true }})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 1; i <= 500; i++ {
			p.Receive(broker.Message{Topic: cmdTopic("state_of_charge"), Payload: []byte(strconv.Itoa(i % 100))})
		}
		p.Receive(broker.Message{Topic: cmdTopic("state_of_charge"), Payload: []byte("77")})
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("Receive was held up by a control whose Set blocks")
	}
	close(release)
	eventually(t, "the last command is applied", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(socs) > 0 && socs[len(socs)-1] == 77
	})
	mu.Lock()
	if len(socs) > 40 {
		t.Errorf("%d commands applied from a queue that is bounded", len(socs))
	}
	mu.Unlock()
}

// OBL-SAFETY-001.C11: commands for one control are applied in the order they
// arrived, off the receiver's goroutine.
func TestCommandsApplyInOrderOffTheReceiver(t *testing.T) {
	var mu sync.Mutex
	var on []bool
	p := dispatchPub(t, ha.Control{Load: "car", Key: "vehicle_connected", Name: "c", Kind: ha.Switch,
		SetOn: func(v bool) { mu.Lock(); on = append(on, v); mu.Unlock() }, Get: func() (string, bool) { return "ON", true }})
	for _, v := range []string{"ON", "OFF", "ON", "OFF", "OFF", "ON"} {
		p.Receive(broker.Message{Topic: cmdTopic("vehicle_connected"), Payload: []byte(v)})
	}
	p.Receive(broker.Message{Topic: cmdTopic("vehicle_connected"), Payload: []byte("ON"), Replayed: true})
	want := []bool{true, false, true, false, false, true}
	eventually(t, "every command is applied in order", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(on) >= len(want)
	})
	mu.Lock()
	defer mu.Unlock()
	if len(on) != len(want) {
		t.Fatalf("applied %v, want %v", on, want)
	}
	for i := range want {
		if on[i] != want[i] {
			t.Fatalf("applied %v, want %v", on, want)
		}
	}
}
