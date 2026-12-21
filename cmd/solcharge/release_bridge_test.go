package main

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simprofile"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// relBridge carries the simulated devices of the loads that select a device
// profile onto the release rig's broker, so the released program meets them as
// it meets the real ones: what a device publishes goes to the broker on the
// profile's own topics and in its own payloads, and what the program publishes
// to a device on the profile's command and refresh topics is read off the
// broker and handed to it. It exists only in test support, on the test broker
// (DEC-MULTI-LOAD-DAY-RUNS-IN-CONTROL-MODE-ON-THE-RELEASE-RIG,
// DEC-PROFILE-SIMULATOR-REACHED-IN-PROCESS).
type relBridge struct {
	r *relRig
	// publish puts what a device published on the broker.
	publish func(topic string, payload []byte)
	fleet   *simprofile.Fleet
	c       mqtt.Client
	// fromDevice and toDevice are the topics the devices publish and take.
	fromDevice, toDevice map[string]bool
	// on is set while the program runs: a message a device publishes while it
	// is down is not carried, as a broker with no subscriber would drop it.
	on atomic.Bool
	// sent counts what the devices published and handled what the program
	// handled of it; cmdOut counts what the program published to a device and
	// cmdIn what the devices took of it. The rig is quiet when each pair is.
	sent, handled, cmdOut, cmdIn atomic.Int64
	// heard is what the devices published and told what the program published
	// to them, each at the virtual instant the rig's clock stood at: the
	// record the program-level runs judge a device's meter and what it was
	// told from.
	logMu       sync.Mutex
	heard, told []bridgeMsg
}

// bridgeMsg is one message the bridge carried, with the virtual instant.
type bridgeMsg struct {
	at       time.Time
	topic    string
	payload  string
	retained bool
}

// note records one carried message, where the rig's clock is known.
func (b *relBridge) note(into *[]bridgeMsg, topic string, payload []byte, retained bool) {
	if b.r == nil {
		return
	}
	b.logMu.Lock()
	*into = append(*into, bridgeMsg{at: b.r.vclk.Now(), topic: topic, payload: string(payload), retained: retained})
	b.logMu.Unlock()
}

// toldOn is what the program published to the device on the topic, in order.
func (b *relBridge) toldOn(topic string) []bridgeMsg {
	b.logMu.Lock()
	defer b.logMu.Unlock()
	var out []bridgeMsg
	for _, m := range b.told {
		if m.topic == topic {
			out = append(out, m)
		}
	}
	return out
}

// heardOn is what the device published on the topic, in order.
func (b *relBridge) heardOn(topic string) []bridgeMsg {
	b.logMu.Lock()
	defer b.logMu.Unlock()
	var out []bridgeMsg
	for _, m := range b.heard {
		if m.topic == topic {
			out = append(out, m)
		}
	}
	return out
}

func newRelBridge(r *relRig) *relBridge {
	return startBridge(r.t, r.path, r.vclk, r.site, r.b.URL, func(topic string, payload []byte) { r.b.Publish(r.t, topic, payload, false) }, r)
}

// startBridge carries the simulated devices of the file's profile loads, on
// clk, onto the broker at url; publish puts a device's message on it. The
// release rig passes itself as r; a walk of the released program in real time
// has none (DEC-RELEASE-WALK-RUNS-THE-RELEASED-BINARY-IN-REAL-TIME).
func startBridge(t testing.TB, path string, clk clock.Clock, s *simsite.Site, url string, publish func(string, []byte), r *relRig) *relBridge {
	b := &relBridge{r: r, publish: publish, fromDevice: map[string]bool{}, toDevice: map[string]bool{}}
	var refused safeBuf
	inst, code := read(path, &refused, &refused)
	if inst == nil {
		t.Fatalf("the rig's file is refused: %d\n%s", code, refused.String())
	}
	for _, l := range inst.Loads() {
		if l.Profile == "" {
			continue
		}
		for role, rl := range l.Roles {
			if role == "command" || role == "fail_safe_refresh" {
				b.toDevice[rl.Topic] = true
			} else {
				b.fromDevice[rl.Topic] = true
			}
		}
	}
	b.fleet = simprofile.Start(inst, clk, s, b)
	c := mqtt.NewClient(mqtt.NewClientOptions().AddBroker(url).SetClientID("device-bridge").SetCleanSession(true))
	if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the device bridge cannot connect")
	}
	t.Cleanup(func() { c.Disconnect(100); b.fleet.Close() })
	for topic := range b.toDevice {
		tok := c.Subscribe(topic, 1, func(_ mqtt.Client, m mqtt.Message) {
			b.note(&b.told, m.Topic(), m.Payload(), m.Retained())
			_ = b.fleet.Publish(m.Topic(), m.Payload(), false, 0)
			b.cmdIn.Add(1)
		})
		if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
			t.Fatalf("the device bridge cannot subscribe to %s", topic)
		}
	}
	b.c = c
	return b
}

// Receive takes what a device published and puts it on the broker.
func (b *relBridge) Receive(m broker.Message) {
	if !b.on.Load() {
		return
	}
	b.sent.Add(1)
	b.note(&b.heard, m.Topic, m.Payload, false)
	b.publish(m.Topic, m.Payload)
}

// Connected is the adapter's seam; the program's own broker link is the one
// connection, so there is nothing to tell here.
func (b *relBridge) Connected() {}

// up has the devices report, as devices do once the program is on the broker.
func (b *relBridge) up(r *relRig) {
	r.settle()
	b.sent.Store(0)
	b.handled.Store(0)
	b.on.Store(true)
	b.fleet.Connect()
	for _, n := range b.fleet.Names() {
		b.fleet.Device(n).Report()
	}
	r.settle()
}

// unquiet names each count of the bridge that is not quiet.
func (b *relBridge) unquiet(a *profiledev.Adapter) []string {
	var not []string
	if b.on.Load() {
		if a != nil {
			a.Quiesce()
		}
		if s, h := b.sent.Load(), b.handled.Load(); s != h {
			not = append(not, fmt.Sprintf("the program has handled %d of the %d messages the devices published", h, s))
		}
	}
	if o, i := b.cmdOut.Load(), b.cmdIn.Load(); o != i {
		not = append(not, fmt.Sprintf("the devices have taken %d of the %d messages the program published to them", i, o))
	}
	return not
}
