package loop_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// windowText is the fixture with its load's standing policy. 2026-06-01 is a
// Monday and London is on summer time, so t0 is 11:00 local.
func windowText(policy string) string {
	text := fixture + "standing_policy:\n" + policy
	for _, m := range regexp.MustCompile(`- name: ([^\n]+)\n\s+load: ([^\n]+)\n`).FindAllStringSubmatch(policy, -1) {
		if !strings.Contains(text, "  priority:") {
			text += "  priority:\n"
		}
		text += "    - {load: " + m[2] + ", demand: " + m[1] + "}\n"
	}
	return text
}

const freePower = `  forced_runs:
    - name: free power
      load: car
      days: [mon]
      from: "11:30"
      until: "12:30"
      power_w: 3000
`

// step is the load's resolution at its nominal voltage: one amp.
const step = 230.0

// atLevel is whether got is the set power want, or the first level of the load's
// resolution above it.
func atLevel(got, want float64) bool {
	if want == 0 {
		return got == 0
	}
	return got >= want && got < want+step
}

// drawAt runs the rig's loop to the given offset from t0 and reports what the
// load is commanded to draw then.
type runner struct {
	r *rig
}

func (u runner) to(d time.Duration) float64 {
	u.r.clock.Advance(d - u.r.clock.Now().Sub(t0))
	return u.r.car.Report().Draw.Value
}

// REQ-DEMAND-WINDOWS-001.C2: the running program, on a simulated load and
// the standing policy in the configuration, holds the load at a scheduled
// forced run's set power inside its window and not outside it, on no surplus at
// all, where the same configuration with no policy leaves it off.
func TestProgramHoldsALoadAsItsScheduledRunStatesInsideTheWindow(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, windowText(freePower), load.Passes{"car": true}, nil)
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	stop := r.meter(time.Second)
	defer stop()
	u := runner{r}
	for _, c := range []struct {
		name string
		at   time.Duration
		want float64
	}{
		{"11:29:59, one second before the window", 29*time.Minute + 59*time.Second, 0},
		{"11:31, inside the window", 31 * time.Minute, 3000},
		{"12:29:59, one second before its end", 89*time.Minute + 59*time.Second, 3000},
		{"12:31, after the window", 91 * time.Minute, 0},
	} {
		// t0 is 11:00 local; offsets are from there. The command is the set
		// power rounded up to the load's step.
		if got := u.to(c.at); !atLevel(got, c.want) {
			t.Errorf("%s: the load is held at %v W, want %v W", c.name, got, c.want)
		}
	}
	for _, d := range r.rec.decisions() {
		if d.sent && d.in.Standing.RunW > 0 && d.cmd.W() > 0 && d.in.Request.Kind != 0 {
			t.Fatalf("a scheduled run rode in as a one-off request: %+v", d.in.Request)
		}
	}
	r.loop.Stop()
}

// REQ-DEMAND-WINDOWS-001.C2:
// A load with no standing policy runs as it did: off on no surplus.
func TestProgramLeavesALoadWithNoStandingPolicyAsItWas(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	stop := r.meter(time.Second)
	defer stop()
	r.clock.Advance(100 * time.Minute)
	if got := r.car.Report().Draw.Value; got != 0 {
		t.Errorf("a load with no standing policy draws %v W on no surplus", got)
	}
	r.loop.Stop()
}

const targeted = `  demands:
    - name: top up
      load: car
      days: [mon]
      from: "11:30"
      until: "15:00"
      minimum_power_w: 1500
      target_kwh: 1
`

func registerAt(r *rig, wh float64) {
	now := r.clock.Now()
	r.car.Set(func(rep *load.Report) { rep.Energy = site.Reading{Value: wh, Received: now} })
}

// REQ-WINDOW-ENERGY-001.C1: the energy counted
// toward a window's target is kept in the state file, so a restart inside the
// window goes on toward the same target and does not draw it again; the first
// run draws at the minimum power until the target is reached.
func TestWindowEnergySurvivesARestartAndIsNotDrawnAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r, _ := persistRig2(t, t0, dir, targeted)
	r.loop.Start()
	stop := r.meter(time.Second)
	u := runner{r}
	registerAt(r, 0)
	if got := u.to(35 * time.Minute); !atLevel(got, 1500) {
		t.Fatalf("inside the window the demand holds the minimum: %v W", got)
	}
	// 600 Wh drawn by 12:00; the target is 1000.
	r.clock.Advance(10 * time.Minute)
	registerAt(r, 600)
	r.clock.Advance(time.Minute)
	stop()
	r.loop.Stop()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]map[string]any
	if ok, err := f.Get(loop.WindowsSection, &saved); !ok || err != nil || saved["car"] == nil {
		t.Fatalf("the state file holds no window record: %v %v %v", ok, err, saved)
	}

	// Restart inside the window, the register 400 Wh further on: the target
	// of 1000 Wh is reached, so the load is not drawn again.
	restart := t0.Add(60 * time.Minute) // 12:00 local
	r2, _ := persistRig2(t, restart, dir, targeted)
	registerAt(r2, 1000)
	r2.loop.Start()
	stop2 := r2.meter(time.Second)
	r2.clock.Advance(5 * time.Minute)
	stop2()
	for _, p := range r2.car.Sent() {
		if p.Command().W > 0 {
			t.Fatalf("after the restart the load is drawn again at %v W", p.Command().W)
		}
	}
	r2.loop.Stop()

	// With no record kept, the restart starts the occurrence from zero and the
	// demand draws it again.
	r3, _ := persistRig2(t, restart, t.TempDir(), targeted)
	registerAt(r3, 1000)
	r3.loop.Start()
	stop3 := r3.meter(time.Second)
	r3.clock.Advance(5 * time.Minute)
	stop3()
	if got := r3.car.Report().Draw.Value; !atLevel(got, 1500) {
		t.Fatalf("with no record the occurrence starts afresh: %v W, want 1500", got)
	}
	r3.loop.Stop()

	// A restart after the window ended: the next occurrence starts from zero.
	next := t0.Add(7*24*time.Hour + 35*time.Minute) // the next Monday, 11:35 local
	r4, _ := persistRig2(t, next, dir, targeted)
	registerAt(r4, 1000)
	r4.loop.Start()
	stop4 := r4.meter(time.Second)
	r4.clock.Advance(2 * time.Minute)
	stop4()
	if got := r4.car.Report().Draw.Value; !atLevel(got, 1500) {
		t.Fatalf("the next occurrence starts from zero: %v W, want 1500", got)
	}
	r4.loop.Stop()
}

// persistRig2 is a rig on the installation text whose loop keeps its records
// in dir.
func persistRig2(t *testing.T, start time.Time, dir, policy string) (*rig, *int) {
	t.Helper()
	n := 0
	r := newRigAt(t, start, windowText(policy), load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = dir, time.Minute, 4, 3
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	return r, &n
}

const durationRun = `  forced_runs:
    - name: free power
      load: car
      days: [mon]
      from: "11:30"
      until: "12:30"
      power_w: 3000
      bound: duration
      duration: 10m
`

// ranOf stops the rig's loop and reads the running time its state file keeps
// for the car's scheduled run.
func ranOf(t *testing.T, r *rig, dir string) time.Duration {
	t.Helper()
	r.loop.Stop()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]struct {
		Occ map[string]struct {
			Ran time.Duration `json:"ran"`
		} `json:"occurrences"`
	}
	if ok, err := f.Get(loop.WindowsSection, &saved); !ok || err != nil {
		t.Fatalf("no window record: %v %v", ok, err)
	}
	return saved["car"].Occ["free power"].Ran
}

// REQ-WINDOW-ENERGY-001.C2: a duration-bound run counts the time the load
// ran only while its draw reading is fresh. Positive: a reporting load's
// running time counts. Near miss: the load goes silent after five minutes with
// its last draw above zero, so the minutes after the reading goes stale count
// none and the run is not ended early.
func TestDurationBoundCountsRunningTimeOnlyOnAFreshDraw(t *testing.T) {
	dir := t.TempDir()
	r, _ := persistRig2(t, t0, dir, durationRun)
	r.loop.Start()
	stop := r.meter(time.Second)
	u := runner{r}
	u.to(30*time.Minute + time.Second)
	u.to(35*time.Minute + time.Second)
	r.car.Silence()
	u.to(60 * time.Minute)
	stop()
	got := ranOf(t, r, dir)
	// Five minutes of fresh running, plus at most the reading's freshness (25 s)
	// and a decision interval after it went silent.
	if got < 4*time.Minute+30*time.Second || got > 5*time.Minute+45*time.Second {
		t.Fatalf("running time %v, want about 5m (not the 25m since the draw went stale)", got)
	}
}

// holdText is the fixture with the car's device protection of a ten minute
// minimum on time.
func holdText(policy string) string {
	return strings.Replace(windowText(policy), "    charge_point_id: cp-1\n", "    charge_point_id: cp-1\n    protections:\n      min_on: 10m\n", 1)
}

const shortRun = `  forced_runs:
    - name: short
      load: car
      days: [mon]
      from: "11:30"
      until: "11:35"
      power_w: 3000
`

// REQ-DEMAND-WINDOWS-001.C2: a window that ends inside the load's minimum on
// time does not make the program stop the load early: the device protection
// holds it on until the time has run, then it goes off. Near miss: still on a
// minute before the minimum on time elapses. Boundary: off just after.
func TestWindowEndInsideMinimumOnTimeHoldsTheLoadThenStopsIt(t *testing.T) {
	r := newRigOn(t, holdText(shortRun), load.Passes{"car": true}, nil)
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	stop := r.meter(time.Second)
	defer stop()
	u := runner{r}
	if got := u.to(32 * time.Minute); !atLevel(got, 3000) {
		t.Fatalf("inside the window the run holds its power: %v W", got)
	}
	// The window ended at 11:35; the load started about 11:30, so it may not
	// stop before about 11:40.
	if got := u.to(36 * time.Minute); got <= 0 {
		t.Fatalf("the window ended inside the minimum on time and the load was stopped: %v W", got)
	}
	if got := u.to(38 * time.Minute); got <= 0 {
		t.Fatalf("a minute before the minimum on time elapses the load is stopped: %v W", got)
	}
	for _, d := range r.rec.decisions() {
		if d.sent && d.at.After(t0.Add(35*time.Minute)) && d.at.Before(t0.Add(39*time.Minute)) && d.cmd.W() <= 0 {
			t.Fatalf("a stop inside the minimum on time at %v: %+v", d.at, d.cmd)
		}
	}
	if got := u.to(42 * time.Minute); got != 0 {
		t.Fatalf("after the minimum on time the load goes off: %v W", got)
	}
	r.loop.Stop()
}

// REQ-WINDOW-ENERGY-001.C1: energy drawn in two sessions inside one window
// occurrence adds up toward its target though the second session's register
// restarts from zero. Near miss: just under the target in sum still draws.
// Boundary: at the target in sum the load stops.
func TestWindowEnergyAddsAcrossSessionsWhoseRegisterRestarts(t *testing.T) {
	r, _ := persistRig2(t, t0, t.TempDir(), targeted)
	r.loop.Start()
	stop := r.meter(time.Second)
	defer stop()
	u := runner{r}
	feed := func(at time.Duration, wh float64) float64 {
		u.to(at)
		registerAt(r, wh)
		return u.to(at + 3*time.Second)
	}
	if got := feed(35*time.Minute, 0); !atLevel(got, 1500) {
		t.Fatalf("inside the window the demand holds the minimum: %v W", got)
	}
	// First session: 600 Wh.
	if got := feed(40*time.Minute, 600); !atLevel(got, 1500) {
		t.Fatalf("600 of 1000 Wh: %v W", got)
	}
	// Second session: the register restarts and reads 399 Wh; the sum 999 is
	// one Wh short of the 1000 Wh target.
	if got := feed(45*time.Minute, 0); !atLevel(got, 1500) {
		t.Fatalf("the register restarted: %v W", got)
	}
	if got := feed(50*time.Minute, 399); !atLevel(got, 1500) {
		t.Fatalf("999 of 1000 Wh in sum still draws: %v W", got)
	}
	if got := feed(55*time.Minute, 400); got != 0 {
		t.Fatalf("1000 of 1000 Wh in sum stops: %v W", got)
	}
	r.loop.Stop()
}
