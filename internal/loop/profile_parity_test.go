package loop_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// genericProfile is a synthetic continuous load commanded in watts, with the
// same limits as the compiled charger in watts at 230 V: a 1380 W floor
// (6 A x 230 V), a 115 W step (0.5 A x 230 V), a 10 s response and a fail-safe
// at the floor after 5 min. Its declared 3600 W maximum, in whole 115 W steps
// above the floor, tops out at 3565 W (1380 + 19 x 115 = 3565); the car's
// 15.5 A limit is 15.5 x 230 = 3565 W, so the two are equal limits (the 20 A
// hard limit is the charger's, above both).
const genericProfile = `declaration:
  shape: continuous
  unit: W
  min: 1380
  max: 3600
  resolution: 115
  response_time: 10s
  protections:
    min_on: 0s
    min_off: 0s
  fail_safe:
    after: 5m
    max_level: 1380
  reports:
    run_state: true
    availability: true
    fault: true
    fail_safe_armed: true
    draw: true
    voltage: false
    energy: false
  variants:
    - name: single-phase
      nominal_v: 230
      min_v: 180
      max_v: 270
roles:
  run_state:
    topic: state
    field: mode
    states: {"on": running, "off": stopped}
  availability:
    topic: availability
    states: {online: available, offline: unavailable}
  fault:
    topic: fault
    states: {"0": ok, "1": faulted}
  fail_safe_armed:
    topic: armed
    states: {"1": armed, "0": not-armed}
  draw:
    topic: power
    field: watts
    unit: W
  command:
    topic: set-level
    field: watts
    scale: 1
  fail_safe_refresh:
    topic: keepalive
    payload: refresh
`

// profileVan is the van as a profile-only load, with the car's limits.
const profileVan = `  - name: van
    profile: gen
    base_topic: home/van/
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
`

// mixedPair is the site of a compiled charger (car) and a profile-only
// continuous load (van) with equal limits, in the priority order given.
func mixedPair(t *testing.T, order string) *pair {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gen.yaml"), []byte(genericProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	charger := strings.Replace(fixture, "hard_limit_a: 20\n    fail_safe_confirm_time", "hard_limit_a: 15.5\n    fail_safe_confirm_time", 1)
	text := strings.Replace(charger, "state_dir", "profiles:\n  gen: gen.yaml\nstate_dir", 1) + profileVan +
		"standing_policy:\n  demands:\n" + daytime("car solar", "car") + daytime("van solar", "van") + "  priority:\n" + order
	path := filepath.Join(dir, "solcharge.yaml")
	inst, err := config.ParseFileEnv([]byte(text), path, device.Compiled(), nil)
	if err != nil {
		t.Fatal(err)
	}
	p := newPairFor(t, inst)
	p.site.SetHouse(simsite.Constant(500))
	// Surplus of 7000 W, then (after ten minutes) 2500 W: both loads are
	// raised by rank, then cut as the surplus falls.
	cut := t0.Add(10 * time.Minute)
	p.site.SetSolar(func(now time.Time) float64 {
		if now.Before(cut) {
			return 7500
		}
		return 3000
	})
	return p
}

// trace is a load's passed commands, one per decision, with the reason the
// load showed at that decision, the two loads' names replaced by their ranks.
func trace(p *pair, name, label string, other, otherLabel string) string {
	var b strings.Builder
	obs := map[time.Time]string{}
	for _, o := range p.obs {
		for _, v := range o.Loads {
			if v.Name == name {
				obs[o.At] = v.Reason
			}
		}
	}
	for _, d := range p.rec[name].decisions() {
		r := strings.NewReplacer(name, label, other, otherLabel).Replace(obs[d.at])
		fmt.Fprintf(&b, "%s sent=%v cmd=%.0f reason=%q\n", d.at.Format("15:04:05"), d.sent, d.cmd.W(), r)
	}
	return b.String()
}

// PER-MAINTAINER-001.C4: on a two-load site, a compiled charger and a
// profile-only continuous load with equal limits, in virtual time, the profile
// load is allocated by rank and cut as the surplus falls exactly as the
// charger is: whichever of the two ranks first gets the same commands and
// reasons, and so does whichever ranks second. Near-miss: the two ranks give
// different traces, so the comparison can tell loads apart.
func TestProfileOnlyLoadIsAllocatedAndCutExactlyAsTheCharger(t *testing.T) {
	carFirst := mixedPair(t, "    - {load: car, demand: car solar}\n    - {load: van, demand: van solar}\n")
	carFirst.run(25 * time.Minute)
	vanFirst := mixedPair(t, "    - {load: van, demand: van solar}\n    - {load: car, demand: car solar}\n")
	vanFirst.run(25 * time.Minute)

	same := func(what, a, b string) {
		t.Helper()
		if a == b {
			return
		}
		x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
		for i := range x {
			if i >= len(y) || x[i] != y[i] {
				other := "(none)"
				if i < len(y) {
					other = y[i]
				}
				t.Errorf("%s differ at line %d:\n%s\n%s", what, i+1, x[i], other)
				return
			}
		}
		t.Errorf("%s differ in length", what)
	}
	same("the load ranked first: car, then van", trace(carFirst, "car", "first", "van", "second"), trace(vanFirst, "van", "first", "car", "second"))
	same("the load ranked second: van, then car", trace(carFirst, "van", "second", "car", "first"), trace(vanFirst, "car", "second", "van", "first"))
	if carFirst.firstOn("car").IsZero() || carFirst.firstOn("van").IsZero() {
		t.Fatalf("with surplus for both, car first on at %v, van at %v: the scenario starts nothing",
			carFirst.firstOn("car"), carFirst.firstOn("van"))
	}
	if trace(carFirst, "car", "first", "van", "second") == trace(carFirst, "van", "second", "car", "first") {
		t.Error("the first and second ranked loads gave one trace: the comparison cannot tell ranks apart")
	}
	if !carFirst.stoppedAfterStart("van") {
		t.Errorf("the lower-ranked load was not cut as the surplus fell:\n%s", trace(carFirst, "van", "second", "car", "first"))
	}
}
