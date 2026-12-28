package main

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// REQ-HA-UNAVAILABLE-001.C1: with the link to the broker left silent, not
// closed or taken down, the site and every load are shown unavailable within
// one and a half times the configured keep-alive since the broker last heard
// from the system. The keep-alive is the broker's and the link's own wall
// clock, so a short one is configured.
//   - Positive: silent for longer than that time.
//   - Near-miss: silent for clearly less and then restored, nothing is shown
//     unavailable.
//   - Boundary: still available just before the time, unavailable a moment
//     after it.
func TestASilentBrokerLinkShowsTheSiteAndEveryLoadUnavailable(t *testing.T) {
	const keepAlive = 2 * time.Second
	const within = keepAlive * 3 / 2
	const margin, allowance = 250 * time.Millisecond, 750 * time.Millisecond
	r := newRelRig(t, shortDay().tuning+"\nbroker_keepalive: "+keepAlive.String(), time.Time{},
		relOpt{cuttable: true, profiles: true, files: map[string]string{"heater.yaml": dayHeaterProfile},
			cfg: func(cfg string) string {
				return strings.Replace(cfg, "\nloads:\n", "\nprofiles:\n  heater: heater.yaml\nloads:\n"+dayHeaterLoad, 1)
			}})
	r.pubOn, r.step = true, time.Second
	// The reader is on the broker's side of the path, and reads through no
	// part of it.
	view := watchBroker(t, r.b)
	var last atomic.Pointer[time.Time]
	r.proxy.OnHeard(func() { now := time.Now(); last.Store(&now) })
	status := func() string { return view.get("solcharge/status") }
	code, out, _ := r.control(func() {
		r.advance(30 * time.Second)
		if got := status(); got != "online" {
			t.Fatalf("premise: the system is %q", got)
		}
		// Each load's and the site's entities are available only while the
		// system is.
		entities := map[string]int{}
		view.get("solcharge/status") // takes in all published so far
		for topic, config := range view.seen {
			if !strings.HasSuffix(topic, "/config") || config == "" {
				continue
			}
			if !strings.Contains(config, `"topic":"solcharge/status"`) {
				t.Errorf("%s does not list the system status as availability: %s", topic, config)
			}
			for _, of := range []string{"solcharge/site/", "solcharge/load/charger/", "solcharge/load/heater/"} {
				if strings.Contains(config, of) {
					entities[of]++
				}
			}
		}
		if len(entities) != 3 {
			t.Fatalf("premise: entities of the site and of each load: %v", entities)
		}

		// Near-miss.
		view.log = map[string][]string{}
		r.proxy.Silence()
		time.Sleep(time.Second)
		r.proxy.Restore()
		time.Sleep(within)
		if got := status(); got != "online" {
			t.Fatalf("after a second of silence the system is %q", got)
		}
		if got := view.log["solcharge/status"]; slices.Contains(got, "offline") {
			t.Fatalf("a second of silence showed the system unavailable: %q", got)
		}

		// Positive and boundary.
		r.proxy.Silence()
		defer r.proxy.Restore()
		time.Sleep(50 * time.Millisecond) // what was already on its way arrives
		heard := *last.Load()
		time.Sleep(time.Until(heard.Add(within - margin)))
		if got := status(); got != "online" {
			t.Errorf("%v after the broker last heard, the system is %q, want online until %v", time.Since(heard), got, within)
		}
		for status() != "offline" && time.Since(heard) < within+allowance {
			time.Sleep(10 * time.Millisecond)
		}
		if got := status(); got != "offline" {
			t.Errorf("%v after the broker last heard, the system is %q, want offline at %v", time.Since(heard), got, within)
		}
	})
	if code != exitOK {
		t.Fatalf("the program exited %d:\n%s", code, out)
	}
}
