package loop_test

import (
	"sync"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// REQ-HA-LOAD-PROGRESS-001.C4, JRN-UNATTENDED-DAY-001.C4: the running loop and
// the home-automation publisher, on a simulated load and a test broker, announce
// the progress entities on the load's device and update them through a deadline:
// the demand shown with its target, the load not overdue before the deadline,
// overdue from it, and not overdue once the target is reached.
func TestProgressEntitiesAreAnnouncedAndUpdateThroughADeadlineOverABroker(t *testing.T) {
	b := brokertest.Start(t)
	var mu sync.Mutex
	last := map[string]string{}
	w := mqtt.NewClient(mqtt.NewClientOptions().AddBroker(b.URL).SetClientID("watcher").SetCleanSession(true))
	if tok := w.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the watcher cannot connect")
	}
	t.Cleanup(func() { w.Disconnect(100) })
	if tok := w.Subscribe("#", 1, func(_ mqtt.Client, m mqtt.Message) {
		mu.Lock()
		last[m.Topic()] = string(m.Payload())
		mu.Unlock()
	}); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the watcher cannot subscribe")
	}
	get := func(k string) string {
		mu.Lock()
		defer mu.Unlock()
		return last[k]
	}
	var pub *ha.Publisher
	start := t0.Add(6*time.Hour + 30*time.Minute)
	r := newRigAt(t, start, windowText(evening), load.Passes{"car": true}, nil, func(o *loop.Options) {
		pub = ha.New(ha.Options{Clock: o.Clock, Names: config.HomeAutomation{BaseTopic: "solcharge", DiscoveryPrefix: "homeassistant", NodeID: "solcharge"},
			Interval: bound, Wait: time.Second})
		o.Observe = pub.Observe
	})
	l, err := broker.Connect(broker.Options{URL: b.URL, ClientID: "solcharge-program", Topics: pub.Topics(), Retry: 20 * time.Millisecond,
		Will: pub.Will(), OnConnect: pub.Connected}, pub.Receive)
	if err != nil {
		t.Fatal(err)
	}
	pub.Attach(l)
	t.Cleanup(func() { pub.Close(); l.Close() })
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	settle := func(topic, want string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
			if !pub.RoundPending() && get(topic) == want {
				return
			}
		}
		t.Fatalf("%s is %q, want %q", topic, get(topic), want)
	}
	const car = "solcharge/load/car/"
	r.clock.Advance(29*time.Minute + 58*time.Second) // 17:59:58
	registerAt(r, 2300)
	settle(car+"demand", "by evening")
	settle(car+"demand_source", "standing policy")
	settle(car+"target_wh", "8000.0")
	settle(car+"overdue", "OFF")
	settle(car+"grid_import_needed", "ON")
	if get("homeassistant/binary_sensor/solcharge_car/overdue/config") == "" || get("homeassistant/sensor/solcharge_car/expected_completion/config") == "" {
		t.Error("the progress entities were not announced on the load's device")
	}
	r.clock.Advance(2 * time.Second) // 18:00:00, the deadline
	settle(car+"overdue", "ON")
	settle(car+"expectation", "will miss its deadline")
	registerAt(r, 8000)
	r.clock.Advance(3 * time.Second)
	settle(car+"overdue", "OFF")
	stop()
	r.loop.Stop()
}
