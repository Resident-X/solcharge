package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

// An off-site feature can act only as a client of the home-automation entry
// (OBL-LOCAL-CORE-001.C3), so one stands for it here: it is lost, and the whole
// program is compared with a run in which it was not
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).

// featureRun is what one day of the two-load walk commanded from the instant
// the client asked: every call the program made to the charger and every
// publication it made to the heater, with when it was made, when the charger
// was first commanded below the forced run's power after it reached it, and its
// draw a second before the request's bound.
type featureRun struct {
	commands []string
	ended    time.Duration
	before   float64
}

const (
	featureBound  = 10 * time.Minute
	featureForced = 3000.0
	// featureMeasured is how often the rig's site is measured.
	featureMeasured = 5 * time.Second
)

// featureDay runs the two loads through a day of changing surplus. A client of
// the broker connects and, where asks, asks for a forced run of the charger
// bounded to featureBound; a minute later it is dropped where lost. With no
// client the run has none at all.
func featureDay(t *testing.T, client, asks, lost bool) (day featureRun) {
	t.Helper()
	w := newPolicyWalk(t, filePolicy)
	w.r.step = time.Second
	var asked time.Time
	since := func() time.Duration { return w.r.vclk.Now().Sub(asked) }
	var published []string
	w.r.observe = func(topic string, payload []byte, _ bool) {
		if asked.IsZero() || strings.HasPrefix(topic, "solcharge/") || strings.HasPrefix(topic, "homeassistant/") {
			return
		}
		published = append(published, fmt.Sprintf("%v %s %s", since(), topic, payload))
	}
	w.run(func() {
		w.r.pubOn = true
		w.idle()
		var c mqtt.Client
		if client {
			c = mqtt.NewClient(mqtt.NewClientOptions().AddBroker(w.r.b.URL).SetClientID("off-site-feature").
				SetCleanSession(true).SetAutoReconnect(false))
			if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
				t.Fatalf("the client did not connect: %v", tok.Error())
			}
			defer c.Disconnect(0)
		}
		n := len(w.r.cp.Calls())
		asked = w.r.vclk.Now()
		if asks {
			const topic = "solcharge/load/charger/command"
			payload := []byte(fmt.Sprintf(`{"id":"feature","command":"forced_run","power_w":%v,"minutes":%v}`, featureForced, featureBound.Minutes()))
			_, was := w.answers.to("feature")
			w.r.subs.owe(topic, payload, w.r.subs.copies(topic))
			if tok := c.Publish(topic, 1, false, payload); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
				t.Fatalf("the client's request was not published: %v", tok.Error())
			}
			if a := w.wait("feature", was); !a.Accepted {
				t.Fatalf("the request was refused: %+v", a)
			}
		}
		w.r.advance(time.Minute)
		if lost {
			if !w.r.b.Drop("off-site-feature") {
				t.Fatal("the client was not connected to be dropped")
			}
			for end := time.Now().Add(5 * time.Second); c.IsConnectionOpen(); time.Sleep(time.Millisecond) {
				if !time.Now().Before(end) {
					t.Fatal("the client was never lost")
				}
			}
		}
		// The surplus keeps changing, on both sides of the request's bound.
		for _, s := range []struct {
			until time.Duration
			solar float64
		}{
			{3 * time.Minute, 0}, {5 * time.Minute, 6400}, {8 * time.Minute, 0},
		} {
			w.solarOf(s.solar)
			w.r.advance(s.until - since())
		}
		w.r.advance(featureBound - time.Second - since())
		day.before = w.r.cp.DrawW(w.r.vclk.Now())
		w.r.advance(time.Minute)
		for _, s := range []float64{6400, 0, 3000} {
			w.solarOf(s)
			w.r.advance(3 * time.Minute)
		}
		reached := false
		for _, call := range w.r.cp.Calls()[n:] {
			at := call.At.Sub(asked)
			day.commands = append(day.commands, fmt.Sprintf("%v %s %s", at, call.Action, call.Payload))
			if a, ok := limitOf(t, call); ok && day.ended == 0 {
				if a*230 >= featureForced-300 {
					reached = true
				} else if reached {
					day.ended = at
				}
			}
		}
		day.commands = append(day.commands, published...)
	})
	return day
}

// sameCommands fails where the two runs did not command the same, naming the
// first difference.
func sameCommands(t *testing.T, got, want featureRun) {
	t.Helper()
	if slices.Equal(got.commands, want.commands) {
		return
	}
	for i := 0; i < max(len(got.commands), len(want.commands)); i++ {
		g, w := "none", "none"
		if i < len(got.commands) {
			g = got.commands[i]
		}
		if i < len(want.commands) {
			w = want.commands[i]
		}
		if g != w {
			t.Errorf("command %d of %d (want %d):\n got  %s\n want %s", i, len(got.commands), len(want.commands), g, w)
			return
		}
	}
}

// OBL-LOCAL-CORE-001.C3: losing a client that stands for an off-site feature
// removes only what it added. Positive: after its forced run it is lost, and
// every command from then on is that of a run in which it stays, the program
// deciding on a changing surplus throughout. Boundary: the run it asked for is
// still in force a second before its bound and ends at the first decision after
// it. Near-miss: a client that asked nothing and is lost changes no command
// from those of a day without one.
func TestLosingAnOffSiteClientRemovesOnlyWhatItAdded(t *testing.T) {
	slowLimited(t)
	var stayed, lost, none, silent featureRun
	// One rig to a test, so each day is a subtest of its own.
	ok := t.Run("stays", func(t *testing.T) { stayed = featureDay(t, true, true, false) })
	ok = t.Run("lost", func(t *testing.T) { lost = featureDay(t, true, true, true) }) && ok
	ok = t.Run("no client", func(t *testing.T) { none = featureDay(t, false, false, false) }) && ok
	ok = t.Run("lost having asked nothing", func(t *testing.T) { silent = featureDay(t, true, false, true) }) && ok
	if !ok {
		t.Fatal("a day did not run")
	}
	sameCommands(t, lost, stayed)
	sameCommands(t, silent, none)
	if len(lost.commands) < 4 || len(none.commands) < 4 {
		t.Errorf("the program did not keep deciding: %d and %d commands", len(lost.commands), len(none.commands))
	}
	if slices.Equal(lost.commands, none.commands) {
		t.Error("the request added nothing, so losing its sender shows nothing")
	}
	for name, day := range map[string]featureRun{"stays": stayed, "lost": lost} {
		if day.before < featureForced-300 {
			t.Errorf("%s: a second before its bound the run draws %.0f W", name, day.before)
		}
		// A decision is made at the latest at the next measurement.
		if day.ended < featureBound || day.ended > featureBound+featureMeasured {
			t.Errorf("%s: the run's power was withdrawn %v after the request, want at the first decision after %v",
				name, day.ended, featureBound)
		}
	}
}
