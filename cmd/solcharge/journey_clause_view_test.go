package main

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The clause walks read each load at a decision as the card shows it. The rig
// settles once the program has published a decision; the broker's delivery to
// the card's own client is not part of that, so a read first sends a marker
// through the broker to the card and waits for it, and everything published
// before it has then arrived.

// viewSyncs counts the markers sent, so each is new.
var viewSyncs int

// caughtUp waits until the card's view holds everything the program published
// before now.
func (c *card) caughtUp() {
	c.w.t.Helper()
	c.w.r.settle()
	viewSyncs++
	mark := strconv.Itoa(viewSyncs)
	const topic = "solcharge/site/walk-marker"
	c.w.r.b.Publish(c.w.t, topic, []byte(mark), false)
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if c.view.get(topic) == mark {
			return
		}
	}
	c.w.t.Fatalf("the card never saw the marker %s", mark)
}

// interim is the reason a decision gives while it waits for every load's own
// measurement after a site measurement: the reasons are judged at a decision
// paired with the loads' own measurements instead.
const interim = "waiting for every load's own measurement first"

// loadView is a load as the card shows it at a decision: its state, its reason
// and its draw.
type loadView struct {
	State, Reason string
	DrawW         float64
}

func (v loadView) String() string {
	return fmt.Sprintf("%s, %.0f W, %q", v.State, v.DrawW, v.Reason)
}

// shown is the load as the card shows it now.
func (c *card) shown(load string) loadView {
	d, err := strconv.ParseFloat(c.view.get("solcharge/load/"+load+"/draw_w"), 64)
	if err != nil {
		d = -1
	}
	return loadView{State: c.view.get("solcharge/load/" + load + "/state"), Reason: c.view.get("solcharge/load/" + load + "/reason"), DrawW: d}
}

// paired moves on a control step at a time until the decision shown is paired
// with every load's own measurement, at most a minute, and gives each load as
// the card shows it then.
func (c *card) paired() (charger, heater loadView) {
	c.w.t.Helper()
	for waited := time.Duration(0); ; waited += c.w.r.step {
		c.caughtUp()
		charger, heater = c.shown("charger"), c.shown("heater")
		if !isInterim(charger) && !isInterim(heater) {
			return charger, heater
		}
		if waited >= time.Minute {
			c.w.t.Fatalf("no decision in a minute was paired with the loads' own measurements: charger %v, heater %v", charger, heater)
		}
		c.w.r.advance(c.w.r.step)
	}
}

// isInterim reports whether the reading says the system is still waiting, for
// the loads' own measurements or for a site measurement no load was mid-change
// at, rather than giving a decision's own reason.
func isInterim(v loadView) bool {
	r := strings.ToLower(v.Reason)
	return strings.Contains(r, interim) || strings.Contains(r, "waiting for a site measurement")
}

// says reports whether a reason says the words, whatever the case of its first
// letter.
func says(reason, words string) bool {
	return strings.Contains(strings.ToLower(reason), strings.ToLower(words))
}

// drawsAsDevice reports whether the draw the card shows is the load's own draw,
// as the simulated device has it, within want's tolerance: the entity is the
// load's measured draw (JRN-REVIEW-ENERGY-001.C1).
func drawsAsDevice(shown, device, want float64) bool {
	return within(shown, device, 60) && within(shown, want, 60)
}

// configuredDuration is the tuning duration the configuration text gives for
// key.
func configuredDuration(t *testing.T, path, key string) time.Duration {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(key) + `: (\S+)$`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("the configuration gives no %s", key)
	}
	d, err := time.ParseDuration(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return d
}
