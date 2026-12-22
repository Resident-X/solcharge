package simprofile_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simprofile"
	"github.com/Resident-X/solcharge/internal/simsite"
)

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// contProfile is a synthetic continuous device that reports everything,
// progress included; onoffProfile is a synthetic on/off device that reports no
// energy, with progress in kWh. Neither names a real device, and no code names
// either.
const contProfile = `declaration:
  shape: continuous
  unit: W
  min: 1000
  max: 5000
  resolution: 100
  response_time: 10s
  protections:
    min_on: 0s
    min_off: 0s
  fail_safe:
    after: 60s
    max_level: 1000
  reports:
    run_state: true
    availability: true
    fault: true
    fail_safe_armed: true
    draw: true
    voltage: true
    energy: true
  progress_unit: percent
  variants:
    - name: fixed
      nominal_v: 230
      min_v: 200
      max_v: 255
roles:
  run_state:
    topic: state
    field: mode
    states: {"on": running, "off": stopped}
  availability:
    topic: avail
    states: {online: available, offline: unavailable}
  fault:
    topic: fault
    states: {"0": ok, "1": faulted}
  fail_safe_armed:
    topic: armed
    states: {"1": armed, "0": not-armed}
  draw:
    topic: power
    field: p
    unit: W
  voltage:
    topic: volts
    unit: V
  energy:
    topic: energy
    unit: kWh
  progress:
    topic: progress
  command:
    topic: set
    field: level
    scale: 1
  fail_safe_refresh:
    topic: keepalive
    payload: refresh
  identity:
    topic: serial
`

const onoffProfile = `declaration:
  shape: discrete
  unit: W
  min: 2000
  max: 2000
  resolution: 1
  response_time: 20s
  protections:
    min_on: 1s
    min_off: 1s
  fail_safe:
    after: 5m
    max_level: 0
  reports:
    run_state: true
    availability: true
    fault: true
    fail_safe_armed: true
    draw: true
    voltage: false
    energy: false
  progress_unit: kWh
  variants:
    - name: fixed
      nominal_v: 230
      min_v: 200
      max_v: 255
roles:
  run_state:
    topic: state
    states: {"on": running, "off": stopped}
  availability:
    topic: avail
    states: {online: available, offline: unavailable}
  fault:
    topic: fault
    states: {"0": ok, "1": faulted}
  satisfied:
    topic: need
    states: {"1": satisfied, "0": in-need}
  fail_safe_armed:
    topic: armed
    states: {"1": armed, "0": not-armed}
  draw:
    topic: power
    unit: W
  progress:
    topic: progress
    field: kwh
  command:
    topic: set
    on_payload: ON
    off_payload: OFF
  fail_safe_refresh:
    topic: keepalive
    payload: refresh
`

const siteText = `broker:
  url: tcp://broker.invalid:1883
site:
  hard_limit_a: 63
  import_limit_w: 0
  import_limit_time: 45s
  fallback_grace: 3m
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: meter/grid
    unit: W
    freshness: 50s
    plausible:
      min_w: -20000
      max_w: 20000
  zone: Europe/London
state_dir: STATE
profiles:
  cont: cont.yaml
  sw: sw.yaml
loads:
  - name: wa
    profile: cont
    base_topic: dev/a/
    variant: fixed
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    progress_rate:
      min_per_hour: 20
      max_per_hour: 60
    draw:
      freshness: 25s
      plausible:
        min_w: -50
        max_w: 5000
  - name: sw
    profile: sw
    base_topic: dev/s/
    variant: fixed
    hard_limit_a: 10
    fail_safe_confirm_time: 90s
    progress_rate:
      min_per_hour: 2
      max_per_hour: 6
    draw:
      freshness: 25s
      plausible:
        min_w: -50
        max_w: 3000
`

// rig is the real profile adapter and the real load interface, with the
// simulated devices in the one simulated site, on one virtual clock.
type rig struct {
	t     *testing.T
	clk   *simsite.Virtual
	site  *simsite.Site
	inst  *config.Installation
	a     *profiledev.Adapter
	fleet *simprofile.Fleet
	paths load.Paths
}

// newRig is the rig with each edit (a file of the fixture, the text to replace
// and what to replace it with) made.
func newRig(t *testing.T, edits ...[3]string) *rig {
	t.Helper()
	return newRigWrapping(t, nil, edits...)
}

// newRigWrapping is newRig with each load's driver passed through wrap, where
// given, before the load interface binds it.
func newRigWrapping(t *testing.T, wrap func(name string, d load.Driver) load.Driver, edits ...[3]string) *rig {
	t.Helper()
	return newRigSimulated(t, wrap, nil, edits...)
}

// readFixture reads the fixture with each edit made, as the validate command
// does.
func readFixture(t *testing.T, edits ...[3]string) *config.Installation {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{"site.yaml": strings.Replace(siteText, "STATE", filepath.Join(dir, "state"), 1),
		"cont.yaml": contProfile, "sw.yaml": onoffProfile}
	for _, e := range edits {
		if !strings.Contains(files[e[0]], e[1]) {
			t.Fatalf("%s of the fixture has no %q", e[0], e[1])
		}
		files[e[0]] = strings.Replace(files[e[0]], e[1], e[2], 1)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inst, err := config.ReadFile(filepath.Join(dir, "site.yaml"), device.Compiled())
	if err != nil {
		t.Fatalf("the fixture is refused: %v", err)
	}
	return inst
}

// newRigSimulated is newRigWrapping whose simulated devices are driven by a
// copy of the fixture with simEdits made as well, where given: the system is
// run against a device that differs from what its profile declares.
func newRigSimulated(t *testing.T, wrap func(name string, d load.Driver) load.Driver, simEdits [][3]string, edits ...[3]string) *rig {
	t.Helper()
	return newRigPrepared(t, wrap, simEdits, nil, edits...)
}

// newRigPrepared is newRigSimulated with prepare, where given, run on the
// simulated devices before the link first connects. Connecting queues the
// fail-safe refresh on another goroutine, so a deviation that must hold from the
// first report is set here.
func newRigPrepared(t *testing.T, wrap func(name string, d load.Driver) load.Driver, simEdits [][3]string, prepare func(*simprofile.Fleet), edits ...[3]string) *rig {
	t.Helper()
	inst := readFixture(t, edits...)
	simInst := inst
	if simEdits != nil {
		simInst = readFixture(t, append(append([][3]string(nil), edits...), simEdits...)...)
	}
	var err error
	r := &rig{t: t, clk: simsite.NewVirtual(t0), inst: inst}
	r.site = simsite.New(r.clk)
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(9000))
	r.a = profiledev.New(inst, r.clk)
	t.Cleanup(r.a.Close)
	ds := r.a.Drivers()
	if wrap != nil {
		for n, d := range ds {
			ds[n] = wrap(n, d)
		}
	}
	if r.paths, err = load.New(inst, r.clk, r.site, ds); err != nil {
		t.Fatal(err)
	}
	r.fleet = simprofile.Start(simInst, r.clk, r.site, r.a)
	t.Cleanup(r.fleet.Close)
	r.a.Attach(r.fleet)
	r.site.Measure()
	stop := r.site.Meter(5*time.Second, func(site.Reading) {})
	t.Cleanup(stop)
	if prepare != nil {
		prepare(r.fleet)
	}
	r.fleet.Connect()
	return r
}

// sleep moves the virtual clock on, a second at a time, letting what the
// adapter queued to publish be handled each side of the second.
func (r *rig) sleep(d time.Duration) {
	for done := time.Duration(0); done < d; done += time.Second {
		r.a.Quiesce()
		r.clk.Advance(time.Second)
		r.a.Quiesce()
	}
}

// check runs the real commissioning check on the named load.
func (r *rig) check(name string) commission.Record {
	r.t.Helper()
	return commission.Run(context.Background(), commission.Env{Path: r.paths.Commissioning, Load: name, Sleep: r.sleep})
}

func kinds(rec commission.Record) []string {
	var k []string
	for _, f := range rec.Findings {
		k = append(k, f.Kind)
	}
	return k
}

func has(rec commission.Record, kind string) bool {
	for _, f := range rec.Findings {
		if f.Kind == kind {
			return true
		}
	}
	return false
}

// REQ-DEVICE-SIMULATOR-001.C1, REQ-DEVICE-SIMULATOR-001.C3: a simulated device
// driven only by its profile, set to behave as declared, passes the real
// commissioning check in virtual time, for a continuous load and for an on/off
// load, and its draw is in the one simulated site's grid reading.
func TestADeviceBehavingAsDeclaredPassesItsCheck(t *testing.T) {
	for _, name := range []string{"wa", "sw"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			rec := r.check(name)
			if !rec.Passed {
				t.Fatalf("the declared device failed: %v\n%s", kinds(rec), commission.Report(name, rec, "site.yaml"))
			}
			if !rec.FailSafe.Observed {
				t.Error("the device's fail-safe was not observed to engage")
			}
			for i, s := range rec.Steps {
				if s.CommandedW > 0 && !s.SiteAgrees {
					t.Errorf("step %d: the simulated site's grid change %.0f W does not agree with the device's %.0f W", i+1, s.SiteChangeW, s.LoadChangeW)
				}
			}
			if rec.Identity == "" {
				t.Error("the device reported no identity")
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C1, REQ-COMMISSIONING-CHECK-001.C2: an on/off
// load is swept off, then on, with its fail-safe level taken as zero, then run
// again for the comparisons that need it running, and left off.
func TestAnOnOffLoadIsSweptOffThenOn(t *testing.T) {
	r := newRig(t)
	rec := r.check("sw")
	if !rec.Passed {
		t.Fatalf("%v\n%s", kinds(rec), commission.Report("sw", rec, "site.yaml"))
	}
	var got []float64
	for _, s := range rec.Steps {
		got = append(got, s.CommandedW)
	}
	want := []float64{0, 2000, 2000}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("the steps commanded %v, want %v (off, on, on again after the fail-safe)", got, want)
	}
	if rec.FailSafe.DrawW != 0 {
		t.Errorf("the fail-safe was seen at %.0f W, want a stopped load", rec.FailSafe.DrawW)
	}
	if w := r.fleet.Device("sw").DrawW(r.clk.Now()); w != 0 {
		t.Errorf("the on/off load was left drawing %.0f W after the check", w)
	}
	if rec.Energy.ReportedWh != 0 || rec.Energy.IntegratedWh != 0 {
		t.Errorf("an energy comparison was made for a profile that reports none: %+v", rec.Energy)
	}
}

// REQ-COMMISSIONING-CHECK-001.C10, DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES: a role
// the declaration says is not reported is not compared and is not a failure; a
// reported one still is.
func TestARoleNotReportedIsNeitherComparedNorAFailure(t *testing.T) {
	r := newRig(t)
	if rec := r.check("sw"); has(rec, commission.KindNoReading) {
		t.Errorf("a profile without energy failed with no reading: %v", kinds(rec))
	}
	// A continuous load that declares no run state, whose simulated device would
	// otherwise report it opposite to its draw, is not compared.
	r = newRig(t, [3]string{"cont.yaml", "run_state: true", "run_state: false"},
		[3]string{"cont.yaml", "  run_state:\n    topic: state\n    field: mode\n    states: {\"on\": running, \"off\": stopped}\n", ""})
	r.fleet.Device("wa").FlipRunState(true)
	rec := r.check("wa")
	if !rec.Passed {
		t.Errorf("a role the declaration says is not reported failed the check: %v\n%s", kinds(rec), commission.Report("wa", rec, "site.yaml"))
	}
}

// REQ-COMMISSIONING-CHECK-001.C8: while the check commands the load on and
// off, a reported running state that disagrees with its measured draw is
// reported, for both control shapes; one that agrees is not.
func TestRunStateThatDisagreesWithDrawIsReported(t *testing.T) {
	for _, name := range []string{"wa", "sw"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.fleet.Device(name).FlipRunState(true)
			rec := r.check(name)
			if rec.Passed || !has(rec, commission.KindRunState) {
				t.Errorf("a run state opposite to the draw was not reported: passed %v, %v", rec.Passed, kinds(rec))
			}
			if !strings.Contains(commission.Report(name, rec, "site.yaml"), "[run-state-disagrees]") {
				t.Error("the finding is not shown with the check's other findings")
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C9: reported progress is compared with the
// configured plausible rate with one reported step allowed either way: a rate
// at the minimum and at the maximum is slow but working or fast but plausible
// and passes; one well below or above, one that fell and one that never moved
// are reported. mid is the rate the simulated device moves at by default.
func TestProgressIsComparedWithThePlausibleRate(t *testing.T) {
	const mid = (20.0 + 60.0) / 2
	cases := []struct {
		name   string
		factor float64
		want   string // the finding kind, empty for a pass
	}{
		{"at the minimum rate, slow but working", 20 / mid, ""},
		{"at the declared middle", 1, ""},
		{"at the maximum rate", 60 / mid, ""},
		{"above the maximum rate", 3 * 60 / mid, commission.KindProgress},
		{"going the wrong way", -1, commission.KindProgress},
		{"not moving", 0, commission.KindProgressStuck},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.fleet.Device("wa").SetProgressRate(c.factor)
			rec := r.check("wa")
			switch {
			case c.want == "" && !rec.Passed:
				t.Errorf("a plausible progress failed the check: %v\n%s", kinds(rec), commission.Report("wa", rec, "site.yaml"))
			case c.want != "" && (rec.Passed || !has(rec, c.want)):
				t.Errorf("want a %s finding: passed %v, %v", c.want, rec.Passed, kinds(rec))
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C9: a load whose progress does not move is
// held at the top of its range until the time its configured minimum rate needs
// has passed, not for longer, and then reported as having not moved.
func TestProgressThatDoesNotMoveIsHeldForTheMinimumRateTime(t *testing.T) {
	r := newRig(t)
	r.fleet.Device("sw").SetProgressRate(0)
	start := r.clk.Now()
	rec := r.check("sw")
	took := r.clk.Now().Sub(start)
	if !has(rec, commission.KindProgressStuck) {
		t.Fatalf("a progress that never moved was not reported: %v", kinds(rec))
	}
	// Two steps at the minimum of 2 per hour take an hour.
	if took < time.Hour {
		t.Errorf("the check gave up after %s, before the time the minimum rate needs (1h0m0s)", took)
	}
	if took > time.Hour+30*time.Minute {
		t.Errorf("the check held the load for %s, well past the time the minimum rate needs", took)
	}
}

// REQ-DEVICE-SIMULATOR-001.C2: each deviation the safety and commissioning
// criteria guard against can be set on a simulated device, and the check
// reports it (or the device is held back, never controlled).
func TestEveryGuardedDeviationIsReported(t *testing.T) {
	cases := []struct {
		name string
		set  func(d *simprofile.Device)
		want []string // any one of these finding kinds
	}{
		{"refused commands", func(d *simprofile.Device) { d.RefuseCommands(true) }, []string{commission.KindCoarseResolution, commission.KindNoReading, commission.KindSlowResponse}},
		{"slow response", func(d *simprofile.Device) { d.SetSlowResponse(20 * time.Second) }, []string{commission.KindSlowResponse, commission.KindCoarseResolution}},
		{"coarser resolution", func(d *simprofile.Device) { d.SetCoarserResolution(1500) }, []string{commission.KindCoarseResolution}},
		{"an ignored fail-safe", func(d *simprofile.Device) { d.IgnoreFailSafe(true) }, []string{commission.KindFailSafe}},
		{"a late fail-safe", func(d *simprofile.Device) { d.SetFailSafeDelay(5 * time.Minute) }, []string{commission.KindFailSafe}},
		{"a fail-safe never armed", func(d *simprofile.Device) { d.NeverArmed(true) }, []string{commission.KindNotReady}},
		{"a fail-safe never reported", func(d *simprofile.Device) { d.WithholdArmed(true) }, []string{commission.KindNotReady}},
		{"a fault", func(d *simprofile.Device) { d.SetFault(true) }, []string{commission.KindNotReady, commission.KindInterrupted, commission.KindCoarseResolution}},
		{"unavailable", func(d *simprofile.Device) { d.SetUnavailable(true) }, []string{commission.KindNotReady, commission.KindInterrupted, commission.KindCoarseResolution}},
		{"a draw that cannot be read", func(d *simprofile.Device) { d.Garble("draw", true) }, []string{commission.KindNotReady, commission.KindInterrupted}},
		{"an implausible draw", func(d *simprofile.Device) { d.SetImplausible("draw", true) }, []string{commission.KindNotReady, commission.KindInterrupted}},
		{"a state that cannot be read", func(d *simprofile.Device) { d.Garble("run_state", true) }, []string{commission.KindNotReady, commission.KindInterrupted}},
		{"silence", func(d *simprofile.Device) { d.Silence(true) }, []string{commission.KindNotReady, commission.KindInterrupted}},
		{"a draw the site does not see", func(d *simprofile.Device) { d.SetDrawAtSite(0.2) }, []string{commission.KindSiteDisagrees}},
		{"energy not counted", func(d *simprofile.Device) { d.SetEnergyCounted(0.3) }, []string{commission.KindEnergyDisagrees}},
		{"a run state that disagrees with its draw", func(d *simprofile.Device) { d.FlipRunState(true) }, []string{commission.KindRunState}},
		{"implausible progress", func(d *simprofile.Device) { d.SetProgressRate(10) }, []string{commission.KindProgress}},
	}
	// Once a device has reported the fail-safe armed it stays confirmed until
	// the link breaks, so withholding the report has to start before the link.
	fromTheStart := map[string]bool{"a fail-safe never reported": true}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var r *rig
			if fromTheStart[c.name] {
				r = newRigPrepared(t, nil, nil, func(f *simprofile.Fleet) { c.set(f.Device("wa")) })
			} else {
				r = newRig(t)
				c.set(r.fleet.Device("wa"))
			}
			r.sleep(12 * time.Second) // a report interval, so the device's next report carries it
			rec := r.check("wa")
			if rec.Passed {
				t.Fatalf("the deviation was not reported: the check passed\n%s", commission.Report("wa", rec, "site.yaml"))
			}
			for _, w := range c.want {
				if has(rec, w) {
					return
				}
			}
			t.Errorf("want one of %v, got %v\n%s", c.want, kinds(rec), commission.Report("wa", rec, "site.yaml"))
		})
	}
}

// REQ-DEVICE-SIMULATOR-001.C2, REQ-LINK-ESTABLISHMENT-001.C3: link loss is simulated
// by cutting the exchange and connecting again: a check that sees it ends as
// interrupted, and the load's link is a new establishment that must confirm
// the fail-safe again.
func TestLinkLossIsAnInterruptionAndANewEstablishment(t *testing.T) {
	r := newRig(t)
	cut := false
	var before time.Time
	rec := commission.Run(context.Background(), commission.Env{Path: r.paths.Commissioning, Load: "wa", Sleep: func(d time.Duration) {
		r.sleep(d)
		if !cut && r.clk.Now().Sub(t0) > 50*time.Second {
			cut = true
			rep, _ := r.paths.Control.Snapshot().Report("wa")
			before = rep.Link
			r.fleet.Cut()
			r.sleep(3 * time.Second)
			r.fleet.Restore()
		}
	}})
	if rec.Passed || !has(rec, commission.KindInterrupted) {
		t.Errorf("a link cut and made again during the check was not reported: passed %v, %v", rec.Passed, kinds(rec))
	}
	r.sleep(40 * time.Second)
	rep, _ := r.paths.Control.Snapshot().Report("wa")
	if !rep.Link.After(before) {
		t.Errorf("the load's link is %s, want a new establishment after %s", rep.Link, before)
	}
	if !rep.FailSafeConfirmed() {
		t.Error("the new establishment did not confirm the device fail-safe again")
	}
}

// REQ-DEVICE-SIMULATOR-001.C2: a device that changes its own state with no
// command is reported as it is: drawing and running while held off.
func TestAStateChangeTheDeviceMakesItselfIsReported(t *testing.T) {
	r := newRig(t)
	r.sleep(30 * time.Second)
	gridBefore := r.site.GridW()
	r.fleet.Device("sw").ChangeByItself(true)
	r.sleep(40 * time.Second)
	rep, _ := r.paths.Control.Snapshot().Report("sw")
	if rep.Draw.Value < 1900 || rep.RunState != protect.Running {
		t.Fatalf("the load reports %.0f W; the device's own start was not reported", rep.Draw.Value)
	}
	if got := r.site.GridW(); got-gridBefore < 1900 {
		t.Errorf("the site's grid reading rose %.0f W, which does not count the device's own start of 2000 W", got-gridBefore)
	}
}

// DEC-PROFILE-SIMULATOR-REACHED-IN-PROCESS: the device publishes only through
// the adapter's own seam, on the profile's topics: with the exchange cut it
// delivers nothing and a command published to it fails as a link that is not
// connected does.
func TestTheDeviceIsReachedOnlyThroughTheSeam(t *testing.T) {
	r := newRig(t)
	r.sleep(30 * time.Second)
	r.fleet.Cut()
	if err := r.fleet.Publish("dev/a/set", []byte(`{"level":3000}`), false, time.Second); err == nil {
		t.Error("a command was taken while the exchange was cut")
	}
	before := r.fleet.Device("wa").DrawW(r.clk.Now())
	r.sleep(30 * time.Second)
	if after := r.fleet.Device("wa").DrawW(r.clk.Now()); after != before {
		t.Errorf("the device's draw changed from %.0f W to %.0f W with the exchange cut", before, after)
	}
}

// satisfiedCheck runs the real commissioning check on the on/off load while
// its simulated device reports it has all it needs, until the device is in need
// again after leaveAfter of virtual time (never, for zero).
func (r *rig) satisfiedCheck(leaveAfter time.Duration) commission.Record {
	r.t.Helper()
	dev := r.fleet.Device("sw")
	dev.Satisfy(true)
	dev.Report()
	start := r.clk.Now()
	left := leaveAfter == 0
	return commission.Run(context.Background(), commission.Env{Path: r.paths.Commissioning, Load: "sw", Sleep: func(d time.Duration) {
		r.sleep(d)
		if !left && r.clk.Now().Sub(start) >= leaveAfter {
			left = true
			dev.Satisfy(false)
			dev.Report()
		}
	}})
}

// REQ-SELF-STOPPED-LOAD-001.C1, REQ-COMMISSIONING-CHECK-001: commissioning a
// load whose device reports it has all it needs waits until the device is in
// need before it measures the load's draw, and does not fail it for drawing
// nothing while satisfied; the wait is the time the load is given to be ready
// (its fail-safe confirm time and two report intervals), counted as the check
// counts it, one poll past it still ready and the next not.
func TestCommissioningWaitsForASatisfiedDeviceToBeInNeed(t *testing.T) {
	r := newRig(t)
	limit := 90*time.Second + 2*r.inst.Tuning().ReportInterval
	for _, tc := range []struct {
		name  string
		leave time.Duration
		pass  bool
	}{
		{"leaves at once", time.Second, true},
		{"leaves a poll past the time given", limit + time.Second, true},
		{"leaves two polls past the time given", limit + 2*time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			rec := r.satisfiedCheck(tc.leave)
			if rec.Passed != tc.pass {
				t.Fatalf("passed = %v, want %v after the device was in need at %s: %v\n%s", rec.Passed, tc.pass, tc.leave, kinds(rec), commission.Report("sw", rec, "site.yaml"))
			}
			if !tc.pass {
				if len(rec.Findings) != 1 || rec.Findings[0].Kind != commission.KindNotReady || len(rec.Steps) != 0 {
					t.Errorf("a load that stays satisfied is not reported as not ready without a measured step: %v, %d steps", kinds(rec), len(rec.Steps))
				}
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1: a device that never leaves satisfied is
// reported as not ready, naming why, and never as a load that draws nothing.
func TestALoadThatNeverLeavesSatisfiedIsNotTestedNotFaulty(t *testing.T) {
	r := newRig(t)
	rec := r.satisfiedCheck(0)
	if rec.Passed || len(rec.Findings) != 1 || rec.Findings[0].Kind != commission.KindNotReady {
		t.Fatalf("a load that never leaves satisfied: passed %v, findings %v", rec.Passed, kinds(rec))
	}
	if !strings.Contains(rec.Findings[0].Message, "has all it needs") {
		t.Errorf("the finding does not say the device is satisfied: %s", rec.Findings[0].Message)
	}
	for _, k := range []string{commission.KindNoReading} {
		if has(rec, k) {
			t.Errorf("the load was failed for %s while satisfied", k)
		}
	}
}
