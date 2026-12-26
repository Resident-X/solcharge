package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
)

// The front page's pictures of the card are drawn from what the program
// publishes through a synthetic sunny day (REQ-PROJECT-INTRODUCTION-001.C3,
// DEC-ONE-SIMULATED-SITE). This writes those messages out for
// docs/images/generate.sh. It runs only when the flag names a file.

var frontPageDay = flag.String("front-page-day", "", "write the front page's synthetic day, as a script for docs/images/card.html, to this file")

// frontPageHeaterLoad is the water heater's progress rate set to its 2 kW draw, so
// the energy it shows is the energy it takes.
var frontPageHeaterLoad = strings.Replace(dayHeaterLoad, "min_per_hour: 2\n      max_per_hour: 20", "min_per_hour: 1.8\n      max_per_hour: 2.2", 1)

const frontPagePolicy = `standing_policy:
  demands:
    - name: hot water
      load: heater
      days: [mon, tue, wed, thu, fri, sat, sun]
      from: "00:00"
      until: "23:59"
    - name: solar charging
      load: charger
      days: [mon, tue, wed, thu, fri, sat, sun]
      from: "00:00"
      until: "23:59"
  priority:
    - {load: heater, demand: hot water}
    - {load: charger, demand: solar charging}
`

// hump is a smooth bump of height 1 centred on at, in hours of the day.
func hump(h, at, width float64) float64 { return math.Exp(-math.Pow((h-at)/width, 2)) }

// frontPageSolarW is the day's smooth solar curve: a clear rise and fall with
// two passing clouds.
func frontPageSolarW(t time.Time, zone *time.Location) float64 {
	l := t.In(zone)
	h := float64(l.Hour()) + float64(l.Minute())/60 + float64(l.Second())/3600
	sun := math.Sin(math.Pi * (h - 6) / 13)
	if sun <= 0 {
		return 0
	}
	return 8200 * math.Pow(sun, 1.6) * (1 - 0.6*hump(h, 11, 0.45) - 0.45*hump(h, 14.25, 0.4))
}

type frontPageFrame struct {
	Time     string            `json:"time"`
	Messages map[string]string `json:"messages"`
}

// lastSaid keeps the last payload the program published on each topic.
type lastSaid struct {
	closer
	mu  *sync.Mutex
	all map[string]string
}

func (l lastSaid) Subscribed() bool { return l.closer.(interface{ Subscribed() bool }).Subscribed() }

func (l lastSaid) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	err := l.closer.Publish(topic, payload, retain, wait)
	if err == nil {
		l.mu.Lock()
		l.all[topic] = string(payload)
		l.mu.Unlock()
	}
	return err
}

// REQ-PROJECT-INTRODUCTION-001.C3: the pictures of the card are drawn from
// the program's own run on a synthetic day.
func TestWriteFrontPageDay(t *testing.T) {
	if *frontPageDay == "" {
		t.Skip("writes the front page's pictures' day only when -front-page-day names a file (docs/images/generate.sh)")
	}
	zone, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	at := func(h, m int) time.Time { return time.Date(2026, 6, 20, h, m, 0, 0, zone) }
	r := newRelRig(t, "", at(5, 0), relOpt{profiles: true,
		files: map[string]string{"heater.yaml": dayHeaterProfile},
		cfg: func(cfg string) string {
			const solar = "  # Where the site's solar generation"
			if !strings.Contains(cfg, "\nloads:\n") || !strings.Contains(cfg, solar) || !strings.Contains(cfg, "  import_limit_w: 500\n") || frontPageHeaterLoad == dayHeaterLoad {
				t.Fatal("the example has no loads, solar section or the rig's import limit, or the heater load has no progress rate to set")
			}
			cfg = strings.Replace(cfg, solar, "  solar:\n    topic: site/solar\n    field: power\n    unit: kW\n    freshness: 60s\n    plausible:\n      min_w: -100\n      max_w: 15000\n"+solar, 1)
			cfg = strings.Replace(cfg, "\nloads:\n", "\nprofiles:\n  heater: heater.yaml\nloads:\n"+frontPageHeaterLoad, 1)
			cfg = strings.Replace(cfg, "  import_limit_w: 500\n", "  import_limit_w: 0\n", 1)
			return cfg + "\n" + frontPagePolicy
		}})
	var mu sync.Mutex
	said := map[string]string{}
	was := connect
	t.Cleanup(func() { connect = was })
	connect = func(o broker.Options, handle func(broker.Message)) (closer, error) {
		l, err := was(o, handle)
		if err != nil {
			return l, err
		}
		return lastSaid{closer: l, mu: &mu, all: said}, nil
	}
	r.pubOn = true
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("the commissioning check did not pass: exit %d\n%s", code, out)
	}
	if wait := at(7, 0).Sub(r.vclk.Now()); wait > 0 {
		r.vclk.Skip(wait)
	} else {
		t.Fatalf("the commissioning check ran into the day, to %s", r.vclk.Now())
	}
	r.house = func(time.Time) float64 { return 500 }
	r.solar = func(now time.Time) float64 { return frontPageSolarW(now, zone) }
	r.step = 2 * time.Second
	// The solar and grid readings are sent together, by this loop.
	r.pubOn = false
	advance := func() {
		r.advance(r.step)
		r.send("site/solar", []byte(fmt.Sprintf(`{"power": %g, "time": %q}`, r.solar(r.vclk.Now())/1000, r.vclk.Now().Format(time.RFC3339Nano))))
		r.settle()
		r.publish()
		r.settle()
	}
	waiting := func(load string) bool {
		mu.Lock()
		defer mu.Unlock()
		reason := strings.ToLower(said["solcharge/load/"+load+"/reason"])
		// A decision that only waits for a load's own measurement has no
		// reason of its own yet.
		return strings.Contains(reason, interim) || strings.Contains(reason, "waiting for a site measurement")
	}
	var frames []frontPageFrame
	code, log, _ := r.control(func() {
		next := at(8, 0)
		for r.vclk.Now().Before(at(17, 45)) {
			advance()
			if r.vclk.Now().Before(next) {
				continue
			}
			// Each frame is taken at the next decision where every load has a
			// reason of its own, not the passing wait for another load's
			// measurement.
			for waited := time.Duration(0); waiting("charger") || waiting("heater"); waited += r.step {
				if waited > time.Minute {
					t.Errorf("no decision within a minute of %s gave every load its own reason", next)
					break
				}
				advance()
			}
			mu.Lock()
			m := make(map[string]string, len(said))
			for k, v := range said {
				m[k] = v
			}
			mu.Unlock()
			frames = append(frames, frontPageFrame{Time: r.vclk.Now().Format(time.RFC3339), Messages: m})
			next = next.Add(15 * time.Minute)
		}
	})
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	b, err := json.Marshal(frames)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(*frontPageDay, append(append([]byte("const DAY = "), b...), ";\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
}
