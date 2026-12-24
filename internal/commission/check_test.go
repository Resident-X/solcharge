package commission_test

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/simcp"
)

const (
	floorA = 6.0
	volts  = 230.0
)

func kinds(rec commission.Record) []string {
	var out []string
	for _, f := range rec.Findings {
		out = append(out, f.Kind)
	}
	return out
}

// commands are the limits, in amps, of every command profile the charge point
// was sent, in order (the command profile is the one with id 2).
func commands(t *testing.T, cp *simcp.ChargePoint) []float64 {
	t.Helper()
	var out []float64
	for _, c := range cp.Calls() {
		if c.Action != "SetChargingProfile" || !strings.Contains(string(c.Payload), `"chargingProfileId":2`) {
			continue
		}
		var req struct {
			Profile struct {
				Schedule struct {
					Periods []struct {
						Limit float64 `json:"limit"`
					} `json:"chargingSchedulePeriod"`
				} `json:"chargingSchedule"`
			} `json:"csChargingProfiles"`
		}
		if err := json.Unmarshal(c.Payload, &req); err != nil || len(req.Profile.Schedule.Periods) == 0 {
			t.Fatalf("a command profile that cannot be read: %v: %s", err, c.Payload)
		}
		out = append(out, req.Profile.Schedule.Periods[0].Limit)
	}
	return out
}

// REQ-DEVICE-SIMULATOR-001.C1, REQ-DEVICE-SIMULATOR-001.C1,
// REQ-COMMISSIONING-CHECK-001.C1, REQ-COMMISSIONING-CHECK-001.C2,
// REQ-COMMISSIONING-CHECK-001.C3: against the simulated charge point set to
// behave as declared, the check passes in virtual time: every step followed
// within the declared response time and resolution, each change in its draw
// agreed with the site's grid measurement, its energy agreed with its
// integrated draw, its own fail-safe observed within the declared time before
// any higher step, no command above the hard limit, and the load left at its
// floor.
func TestWellBehavedSimulatedChargerPasses(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	r := newRig(t)
	began := time.Now()
	rec := r.check(context.Background(), nil)
	if !rec.Passed || len(rec.Findings) != 0 {
		t.Fatalf("the check did not pass: %v\n%+v", kinds(rec), rec.Findings)
	}
	if took := time.Since(began); took > 30*time.Second || r.clk.Now().Sub(t0) < 4*time.Minute {
		t.Errorf("the check took %s of real time and %s of virtual time: it must run on the virtual clock", took, r.clk.Now().Sub(t0))
	}
	if len(rec.Steps) < 4 {
		t.Fatalf("the check commanded %d steps, want the floor and a sweep of the range", len(rec.Steps))
	}
	for i, s := range rec.Steps {
		if !s.Followed || !s.SiteAgrees || s.HeldBackBy != "" {
			t.Errorf("step %d did not behave as declared: %+v", i+1, s)
		}
	}
	if !rec.FailSafe.Observed || time.Duration(rec.FailSafe.After) > 5*time.Minute+10*time.Second {
		t.Errorf("the fail-safe was not observed within the declared time: %+v", rec.FailSafe)
	}
	if !rec.Energy.Agrees || rec.Energy.ReportedWh <= 0 {
		t.Errorf("the load's energy was not seen to agree with its draw: %+v", rec.Energy)
	}
	if rec.Unreached != nil {
		t.Errorf("a sweep to the top of the range reports an unreached part: %+v", rec.Unreached)
	}
	if rec.Identity != "Acme / Wallbox 7 / S-1" || rec.DeviceType != "ocpp-charger" || rec.Entry.HardLimitA != 32 {
		t.Errorf("the record does not carry the load's device type, reported identity and entry: %+v", rec)
	}
	cmds := commands(t, r.cp)
	if m := slices.Max(cmds); m > 32 {
		t.Errorf("a command of %v A was sent, above the load's hard limit of 32 A", m)
	}
	if got := cmds[len(cmds)-1]; got > floorA {
		t.Errorf("the last command sent was %v A, want no more than the floor of %v A", got, floorA)
	}
	if got := r.cp.LimitA(); got > floorA {
		t.Errorf("the charge point is left with a limit of %v A, want no more than the floor", got)
	}
}

// REQ-DEVICE-SIMULATOR-001.C1, REQ-DEVICE-SIMULATOR-001.C2,
// REQ-COMMISSIONING-CHECK-001.C1, REQ-COMMISSIONING-CHECK-001.C2,
// REQ-COMMISSIONING-CHECK-001.C3: set to each deviation the check guards
// against, the simulated charge point fails the check naming that deviation,
// and the load is still left at no more than its floor.
func TestEachDeviationFailsNamingIt(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link for every simulated deviation, over 1s on a CI runner; runs in the daily full run and on demand")
	}
	for _, c := range []struct {
		name string
		set  func(*simcp.ChargePoint)
		kind string
	}{
		{"slow response", func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second) }, commission.KindSlowResponse},
		{"coarser resolution", func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(2) }, commission.KindCoarseResolution},
		{"draw disagreeing with the site", func(cp *simcp.ChargePoint) { cp.SetDrawAtSite(0.5) }, commission.KindSiteDisagrees},
		{"energy disagreeing with draw", func(cp *simcp.ChargePoint) { cp.SetEnergyCounted(0.5) }, commission.KindEnergyDisagrees},
		{"fail-safe not engaging", func(cp *simcp.ChargePoint) { cp.IgnoreFailSafe(true) }, commission.KindFailSafe},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.settle()
			c.set(r.cp)
			rec := r.check(context.Background(), nil)
			if rec.Passed || !slices.Contains(kinds(rec), c.kind) {
				t.Fatalf("passed %v with findings %v, want it failed naming %s", rec.Passed, kinds(rec), c.kind)
			}
			r.settle()
			cmds := commands(t, r.cp)
			if got := cmds[len(cmds)-1]; got > floorA {
				t.Errorf("the last command sent was %v A, want no more than the floor of %v A", got, floorA)
			}
			if c.kind == commission.KindFailSafe {
				// REQ-COMMISSIONING-CHECK-001.C2: with no fail-safe seen, nothing
				// higher than the smallest step above the floor is commanded.
				if m := slices.Max(cmds); m > floorA+0.5 {
					t.Errorf("a command of %v A was sent after the fail-safe was seen not to engage, want none above the smallest step of %v A", m, floorA+0.5)
				}
				if rec.FailSafe.Observed {
					t.Error("the fail-safe is reported observed")
				}
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C3, DEC-LIMIT-CUT-SWEEP-STILL-PASSES: a sweep
// the site's import limit stops short of the top of the range still passes
// when every step it commanded behaved as declared and the fail-safe was
// observed; its record names the part of the range not reached and the limit
// that held the step back.
func TestSweepStoppedByTheImportLimitStillPasses(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	r := newRig(t, "  import_limit_w: 0\n", "  import_limit_w: 3000\n")
	r.site.SetSolar(simsite0)
	rec := r.check(context.Background(), nil)
	if !rec.Passed {
		t.Fatalf("a sweep cut short by the import limit did not pass: %v\n%+v", kinds(rec), rec.Findings)
	}
	if rec.Unreached == nil || rec.Unreached.Limit != "the site's import limit" || !(rec.Unreached.FromW < rec.Unreached.ToW) {
		t.Fatalf("the unreached part and its limit are not recorded: %+v", rec.Unreached)
	}
	last := rec.Steps[len(rec.Steps)-1]
	if last.HeldBackBy != "the site's import limit" || last.CommandedW >= last.RequestedW {
		t.Errorf("the step the limit held back does not say so: %+v", last)
	}
	for _, s := range rec.Steps {
		if s.CommandedW > 2500+1 {
			t.Errorf("a step of %v W was commanded, above what the import limit leaves of 2500 W", s.CommandedW)
		}
	}
}

// REQ-COMMISSIONING-CHECK-001.C3: however the check ends, interrupted by the
// artefact stopping, by a stale site measurement or by link loss, it does not
// pass and the load is left at no more than its floor.
func TestCheckInterruptedEndsAtTheFloor(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	cuts := map[string]func(r *rig, cancel func()){
		"the artefact stopping":      func(r *rig, cancel func()) { cancel() },
		"a stale site measurement":   func(r *rig, cancel func()) { r.stop() },
		"the load's link being lost": func(r *rig, cancel func()) { r.cp.DropLink() },
	}
	for name, cut := range cuts {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ticks := 0
			rec := r.check(ctx, func(d time.Duration) {
				if ticks++; ticks == 70 {
					cut(r, cancel)
				}
				r.sleep(d)
			})
			if rec.Passed || !slices.Contains(kinds(rec), commission.KindInterrupted) {
				t.Fatalf("passed %v with findings %v, want it interrupted", rec.Passed, kinds(rec))
			}
			if len(rec.Steps) == 0 || rec.Steps[len(rec.Steps)-1].CommandedW <= 1380 {
				t.Fatalf("the check was interrupted before it commanded anything above the floor: %+v", rec.Steps)
			}
			r.settle()
			cmds := commands(t, r.cp)
			if got := cmds[len(cmds)-1]; got > floorA && name != "the load's link being lost" {
				t.Errorf("the last command sent was %v A, want no more than the floor of %v A", got, floorA)
			}
		})
	}
}

var simsite0 = func(time.Time) float64 { return 0 }

var _ = site.Reading{}

// REQ-COMMISSIONING-CHECK-001.C2: the check allows a fail-safe the declared
// time and one reporting interval, measured from when refreshing stopped,
// before it fails naming the fail-safe. The charge point's fail-safe is set
// later than its profile's lapse by the delay. The lapse is the declared 5 m
// less the tolerated clock skew (60 s), so a delay of 60 s engages exactly at
// the declared time and the reporting interval is 10 s. Each case is chosen
// so the outcome does not depend on where the next meter reading lands: the
// engagement is seen by the next reading at most 10 s later, and the
// near-miss engages well after the declared time plus that interval.
func TestFailSafeLaterThanDeclaredFailsNamingIt(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	for _, c := range []struct {
		name  string
		delay time.Duration
		pass  bool
	}{
		{"as declared", 0, true},
		{"engaging at the declared time", 60 * time.Second, true},
		{"engaging within the declared time and a reporting interval", 65 * time.Second, true},
		{"engaging well after the declared time and a reporting interval", 90 * time.Second, false},
		{"engaging minutes late", 5 * time.Minute, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.cp.SetFailSafeDelay(c.delay)
			rec := r.check(context.Background(), nil)
			got := slices.Contains(kinds(rec), commission.KindFailSafe)
			if c.pass && (!rec.Passed || got || !rec.FailSafe.Observed) {
				t.Fatalf("a fail-safe engaging %s late did not pass: %v\n%+v", c.delay, kinds(rec), rec.Findings)
			}
			if !c.pass {
				if rec.Passed || !got || rec.FailSafe.Observed {
					t.Fatalf("a fail-safe engaging %s late passed %v with %v, want it failed naming %s", c.delay, rec.Passed, kinds(rec), commission.KindFailSafe)
				}
				for _, f := range rec.Findings {
					if f.Kind == commission.KindFailSafe && !strings.Contains(f.Message, "fail-safe") {
						t.Errorf("the finding does not name the fail-safe: %+v", f)
					}
					if f.Kind == commission.KindFailSafe && !strings.Contains(f.Message, "it still drew") {
						t.Errorf("the finding does not show the load still drew, so the cause is not the late fail-safe: %+v", f)
					}
				}
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C3: however the check ends, including by the
// load's link being lost, the charge point is at or below the floor after its
// fail-safe time; nothing leaves it above the floor for good. Before that time
// a lost link leaves it where it was commanded, so the assertion is not vacuous.
func TestCheckEndsBelowFloorAfterFailSafeTime(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	const failSafeTime = 5 * time.Minute
	const report = 10 * time.Second
	cuts := map[string]func(r *rig, cancel func()){
		"the artefact stopping":      func(r *rig, cancel func()) { cancel() },
		"a stale site measurement":   func(r *rig, cancel func()) { r.stop() },
		"the load's link being lost": func(r *rig, cancel func()) { r.cp.DropLink() },
	}
	for name, cut := range cuts {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ticks := 0
			rec := r.check(ctx, func(d time.Duration) {
				if ticks++; ticks == 70 {
					cut(r, cancel)
				}
				r.sleep(d)
			})
			if rec.Passed || !slices.Contains(kinds(rec), commission.KindInterrupted) {
				t.Fatalf("passed %v with findings %v, want it interrupted", rec.Passed, kinds(rec))
			}
			if name == "the load's link being lost" {
				// near-miss: just after the link is lost the device still holds
				// what it was last commanded, above the floor.
				r.clk.Advance(time.Second)
				if got := r.cp.LimitA(); got <= floorA {
					t.Fatalf("the charge point was at %v A just after its link was lost, want it above the floor so the case proves the fail-safe", got)
				}
			}
			// boundary: at the end of the fail-safe time and one reporting
			// interval after the check ended it is at or below the floor.
			r.clk.Advance(failSafeTime + report)
			if got := r.cp.LimitA(); got > floorA {
				t.Errorf("the charge point is at %v A after the fail-safe time, want no more than the floor of %v A", got, floorA)
			}
			if got := r.cp.DrawW(r.clk.Now()); got > floorA*volts {
				t.Errorf("the charge point draws %v W after the fail-safe time, want no more than %v W", got, floorA*volts)
			}
		})
	}
}

// commandAt is one command profile the charge point was sent, with when.
type commandAt struct {
	at time.Time
	a  float64
}

func commandsAt(t *testing.T, cp *simcp.ChargePoint) []commandAt {
	t.Helper()
	var out []commandAt
	for _, c := range cp.Calls() {
		if c.Action != "SetChargingProfile" || !strings.Contains(string(c.Payload), `"chargingProfileId":2`) {
			continue
		}
		var req struct {
			Profile struct {
				Schedule struct {
					Periods []struct {
						Limit float64 `json:"limit"`
					} `json:"chargingSchedulePeriod"`
				} `json:"chargingSchedule"`
			} `json:"csChargingProfiles"`
		}
		if err := json.Unmarshal(c.Payload, &req); err != nil || len(req.Profile.Schedule.Periods) == 0 {
			t.Fatalf("a command profile that cannot be read: %v: %s", err, c.Payload)
		}
		out = append(out, commandAt{c.At, req.Profile.Schedule.Periods[0].Limit})
	}
	return out
}

// REQ-COMMISSIONING-CHECK-001.C3: no command of a check violates a declared
// device protection: none stops the load (a command below its floor) inside
// its minimum on time of a start, none starts it inside its minimum off time of
// a stop, and no more stops than the protection allows in its period; the load
// ends at or below its floor. The check never commands a stop, so the
// protections are met; the pass or fail of a load found stopped is not
// asserted.
func TestCheckCommandsHonourDeclaredProtections(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	const minOn, minOff = 5 * time.Minute, 5 * time.Minute
	const maxStops, stopPeriod = 2, time.Hour
	r := newRig(t, pauseLine, pauseLine+"    protections:\n      min_on: 5m\n      min_off: 5m\n      max_stops: 2\n      stop_period: 1h\n")
	rec := r.check(context.Background(), nil)
	r.settle()
	cmds := commandsAt(t, r.cp)
	if len(cmds) == 0 {
		t.Fatalf("the check sent no command: %v", kinds(rec))
	}
	var started, stopped time.Time
	var stops []time.Time
	for _, c := range cmds {
		running := c.a >= floorA
		switch {
		case !running && !started.IsZero():
			if c.at.Sub(started) < minOn {
				t.Errorf("a stop command %s after a start, inside the minimum on time of %s", c.at.Sub(started), minOn)
			}
			stopped, started = c.at, time.Time{}
			stops = append(stops, c.at)
		case running && started.IsZero():
			if !stopped.IsZero() && c.at.Sub(stopped) < minOff {
				t.Errorf("a start command %s after a stop, inside the minimum off time of %s", c.at.Sub(stopped), minOff)
			}
			started = c.at
		}
	}
	for _, c := range cmds {
		if c.a < floorA {
			t.Errorf("a command of %v A at %s is a stop, which the check never commands, so no protection can be breached by it", c.a, c.at.Sub(t0))
		}
	}
	if len(stops) > maxStops {
		t.Errorf("%d stops in %s, want at most %d", len(stops), stopPeriod, maxStops)
	}
	if got := cmds[len(cmds)-1].a; got > floorA {
		t.Errorf("the last command was %v A, want no more than the floor of %v A", got, floorA)
	}
	if got := r.cp.LimitA(); got > floorA {
		t.Errorf("the charge point is left with a limit of %v A, want no more than the floor", got)
	}
}

// REQ-COMMISSIONING-CHECK-001.C3: the sweep is cut at the hard limit of the
// load and of the site whichever is lower: where the configured range
// reaches above it the check commands no more than the limit, and its top step
// is exactly the limit. A limit between two steps cuts at the step below it.
func TestSweepNeverCommandsAboveTheHardLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	for _, c := range []struct {
		name   string
		edits  []string
		limitA float64 // the hard limit in force
		topA   float64 // the top step, the limit cut to a whole step
	}{
		{"load limit on a step", []string{"    hard_limit_a: 32\n", "    hard_limit_a: 16\n"}, 16, 16},
		{"load limit between steps", []string{"    hard_limit_a: 32\n", "    hard_limit_a: 16.4\n"}, 16.4, 16},
		{"site limit below the load's", []string{"  hard_limit_a: 63\n", "  hard_limit_a: 20\n"}, 20, 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.edits...)
			rec := r.check(context.Background(), nil)
			r.settle()
			if !rec.Passed || rec.Unreached != nil {
				t.Fatalf("a sweep to the top of a range cut by the hard limit did not pass: %v %+v", kinds(rec), rec.Unreached)
			}
			top := rec.Steps[len(rec.Steps)-1]
			if want := c.topA * volts; top.RequestedW != want || top.CommandedW != want || top.HeldBackBy != "" {
				t.Errorf("the top step is %+v, want it requested and commanded at exactly %v W", top, want)
			}
			cmds := commands(t, r.cp)
			if m := slices.Max(cmds); m != c.topA || m > c.limitA {
				t.Errorf("the highest command was %v A, want exactly %v A and never above the hard limit of %v A", m, c.topA, c.limitA)
			}
			if got := cmds[len(cmds)-1]; got > floorA {
				t.Errorf("the last command was %v A, want no more than the floor of %v A", got, floorA)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C3: with no solar and a house drawing 500 W, the
// import limit leaves the load its limit less 500 W. A level that lands
// exactly on that is commanded (the 3335 W step, 14.5 A, at a limit of
// 3835 W); one watt less of limit and it is never commanded, the sweep
// stopping a step short; one watt more changes nothing. No command ever puts
// import above the limit, and the load is left at its floor.
func TestSweepAtTheImportLimitBoundary(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	const houseW = 500.0
	for _, c := range []struct {
		name   string
		limitW int
		topW   float64 // the highest level commanded
		held   bool    // whether a step was held back by the import limit
	}{
		{"level exactly at the limit", 3835, 3335, true},
		{"one watt of limit short of the level", 3834, 1495, true},
		{"one watt of limit over the level", 3836, 3335, true},
		{"limit above the whole range", 9000, 7360, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, "  import_limit_w: 0\n", "  import_limit_w: "+strconv.Itoa(c.limitW)+"\n")
			r.site.SetSolar(simsite0)
			rec := r.check(context.Background(), nil)
			r.settle()
			if !rec.Passed {
				t.Fatalf("the check did not pass: %v\n%+v", kinds(rec), rec.Findings)
			}
			cmds := commands(t, r.cp)
			for _, a := range cmds {
				if a*volts+houseW > float64(c.limitW) {
					t.Errorf("a command of %v A (%v W) puts import at %v W, above the limit of %d W", a, a*volts, a*volts+houseW, c.limitW)
				}
			}
			if got := slices.Max(cmds) * volts; got != c.topW {
				t.Errorf("the highest level commanded was %v W, want %v W", got, c.topW)
			}
			last := rec.Steps[len(rec.Steps)-1]
			if c.held != (last.HeldBackBy == "the site's import limit") || c.held != (rec.Unreached != nil) {
				t.Errorf("held by the import limit: last step %+v, unreached %+v, want held %v", last, rec.Unreached, c.held)
			}
			if got := cmds[len(cmds)-1]; got > floorA {
				t.Errorf("the last command was %v A, want no more than the floor of %v A", got, floorA)
			}
		})
	}
}

// stopLoad commands the load off through the check's own handle on the one
// gate, as a stop of the load by the system: the gate records the stop at the
// current time.
func (r *rig) stopLoad(t *testing.T) time.Time {
	t.Helper()
	snap := r.paths.Commissioning.Snapshot()
	p := r.paths.Commissioning.Pass([]load.Issued{{Load: "charger", Command: load.Command{Kind: load.Level, W: 0}}}, snap, nil)[0]
	if p.Command().W != 0 || p.Reason() != "" {
		t.Fatalf("the setup stop was not passed: %v %q", p.Command(), p.Reason())
	}
	at := r.clk.Now()
	r.settle()
	return at
}

// REQ-COMMISSIONING-CHECK-001.C1, REQ-PROTECTION-STATE-UNKNOWN-001.C2: a load
// found stopped is taken as just stopped, so a check begun inside its minimum
// off time waits for the protection to allow the start instead of ending: no
// command at or above the floor is sent before the minimum off time has
// passed since the stop, and the check then passes with the load off at the
// end.
func TestCheckStartsNoSoonerThanTheMinimumOffTime(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	const minOff = time.Minute
	for _, c := range []struct {
		name  string
		after time.Duration // how long after the stop the check begins
	}{
		{"well inside the minimum off time", 30 * time.Second},
		// The baseline is taken before the first command and can take up to
		// two report intervals, so a check begun closer than that to the end of
		// the minimum off time may find it passed by the first command.
		{"two report intervals short of the minimum off time", minOff - 20*time.Second},
		{"just past the minimum off time", minOff + time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, pauseLine, pauseLine+"    protections:\n      min_off: 1m\n")
			r.settle()
			stopAt := r.stopLoad(t)
			r.sleep(c.after)
			var lines []string
			rec := r.checkNotify(context.Background(), nil, func(l string) { lines = append(lines, l) })
			r.settle()
			if !rec.Passed {
				t.Fatalf("the check did not pass: %v\n%+v", kinds(rec), rec.Findings)
			}
			for _, s := range rec.Steps {
				if s.HeldBackBy != "" {
					t.Errorf("a step was held back by %q: a protection may only delay a start", s.HeldBackBy)
				}
			}
			if rec.Unreached != nil {
				t.Errorf("the sweep was cut short: %+v", rec.Unreached)
			}
			if wait := c.after < minOff; wait != (len(lines) == 1) {
				t.Errorf("%d waiting lines printed, want one exactly when the check waits (%v): %q", len(lines), wait, lines)
			} else if wait && (!strings.Contains(lines[0], "load charger") || !strings.Contains(lines[0], "minimum off time of 1 minute") || !strings.Contains(lines[0], "seconds for its") || !strings.Contains(lines[0], "interrupting the command cancels the check without starting the load")) {
				t.Errorf("the waiting line %q does not name the load, how long is left, its minimum off time of %s and that interrupting cancels", lines[0], minOff)
			}
			sent := 0
			var first time.Time
			for _, x := range commandsAt(t, r.cp) {
				if x.a < floorA {
					continue
				}
				if sent++; sent == 1 {
					first = x.at
				}
				if x.at.Sub(stopAt) < minOff {
					t.Errorf("a command of %v A was sent %s after the stop, inside the minimum off time of %s", x.a, x.at.Sub(stopAt), minOff)
				}
			}
			if sent == 0 {
				t.Fatal("the check commanded nothing")
			}
			// The first start lands at the first poll at or after the protection
			// allows it.
			if late := first.Sub(stopAt.Add(minOff)); c.after < minOff && late > time.Second {
				t.Errorf("the first start came %s after the protection allowed it, want at the next poll, within one", late)
			}
			if got := r.cp.LimitA(); got > floorA {
				t.Errorf("the charge point is left with a limit of %v A, want no more than the floor", got)
			}
		})
	}
}

// REQ-PROTECTION-STATE-UNKNOWN-001.C2: a check begun one second short of the
// minimum off time sends no command at or above the floor before the minimum
// off time has passed since the stop, however long the baseline takes.
func TestCheckBeginNearTheEndOfTheMinimumOffTimeSendsNothingEarly(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	const minOff = time.Minute
	r := newRig(t, pauseLine, pauseLine+"    protections:\n      min_off: 1m\n")
	r.settle()
	stopAt := r.stopLoad(t)
	r.sleep(minOff - time.Second)
	rec := r.check(context.Background(), nil)
	r.settle()
	if !rec.Passed {
		t.Fatalf("the check did not pass: %v\n%+v", kinds(rec), rec.Findings)
	}
	sent := 0
	for _, x := range commandsAt(t, r.cp) {
		if x.a < floorA {
			continue
		}
		sent++
		if x.at.Sub(stopAt) < minOff {
			t.Errorf("a command of %v A was sent %s after the stop, inside the minimum off time of %s", x.a, x.at.Sub(stopAt), minOff)
		}
	}
	if sent == 0 {
		t.Fatal("the check commanded nothing")
	}
}

// REQ-PROTECTION-STATE-UNKNOWN-001.C2: the load the fail-safe has
// stopped is a stopped load again, so the restart waits for the minimum off
// time like the first start and the check passes.
func TestCheckRestartAfterFailSafeWaitsForTheMinimumOffTime(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	// The example charger's fail-safe holds its floor, so the fail-safe stop
	// is made by the vehicle suspending while the check does not refresh: the
	// draw falls below the floor, the load is stopped, and the restart is a
	// start the minimum off time may refuse.
	r := newRig(t, pauseLine, pauseLine+"    protections:\n      min_off: 10m\n")
	r.settle()
	r.stopLoad(t)
	r.sleep(time.Second)
	var lines []string
	suspended := false
	// The suspended vehicle's draw is sampled and waited for before the check
	// goes on. Left to the meter's next tick, whether the check reads the floor
	// draw or the suspended one as the fail-safe engaging, and so whether the
	// load is stopped, depends on how busy the machine is
	// (PER-MAINTAINER-001.C2).
	rec := r.checkNotify(context.Background(), func(d time.Duration) {
		r.sleep(d)
		raised := false
		for _, x := range commandsAt(t, r.cp) {
			raised = raised || x.a > floorA
		}
		switch {
		case len(lines) == 1 && !suspended && raised && r.cp.LimitA() == floorA:
			// the device's fail-safe has engaged, at the floor
			r.cp.Suspend(true)
			r.cp.SampleNow()
			r.settle()
			suspended = true
		case len(lines) == 2 && suspended:
			r.cp.Suspend(false)
			r.settle()
			suspended = false
		}
	}, func(l string) { lines = append(lines, l) })
	r.settle()
	if !rec.FailSafe.Observed {
		t.Fatalf("the fail-safe was not observed (%v), so the restart after it was not exercised", kinds(rec))
	}
	if len(lines) != 2 {
		t.Errorf("%d waiting lines, want two, the first start's and the restart's after the fail-safe stop: %q", len(lines), lines)
	}
	if !rec.Passed {
		t.Errorf("the check did not pass: %v\n%+v", kinds(rec), rec.Findings)
	}
}

// REQ-COMMISSIONING-CHECK-001.C1: a protection that does not allow
// the start within the bound ends the check as not ready, naming the device
// protection and the time waited, with nothing at or above the floor
// commanded. The bound is shortened so the real wait reaches it; the load,
// gate and waiting loop are the shipped ones.
func TestCheckEndsNotReadyWhenTheProtectionNeverAllowsTheStart(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a check over a real OCPP link to a simulated charger; runs in the daily full run and on demand")
	}
	defer commission.SetWaitBound(func(_, _ time.Duration) time.Duration { return 5 * time.Second })()
	r := newRig(t, pauseLine, pauseLine+"    protections:\n      min_off: 10m\n")
	r.settle()
	r.stopLoad(t)
	// The load is seen stopped before the check begins. A check begun within about a second of the stop,
	// before the reports show it stopped, still sends a floor-level hold through the gate (a pre-existing gap
	// in how a refused start is delivered, OBL-SAFETY-001.C6; the gate fix is its own maintenance solution).
	r.sleep(30 * time.Second)
	setup := len(commandsAt(t, r.cp))
	rec := r.check(context.Background(), nil)
	r.settle()
	if rec.Passed || len(rec.Findings) != 1 || rec.Findings[0].Kind != commission.KindNotReady {
		t.Fatalf("want one %s finding, got passed=%v %v", commission.KindNotReady, rec.Passed, rec.Findings)
	}
	m := rec.Findings[0].Message
	if !strings.Contains(m, "device protection") || !strings.Contains(m, "within 6 seconds") || !strings.Contains(m, "10 minutes") {
		t.Errorf("the finding %q does not name the device protection, the time waited (6s) and the minimum off time", m)
	}
	for _, x := range commandsAt(t, r.cp)[setup:] {
		if x.a >= floorA {
			t.Errorf("a command of %v A was sent although the protection never allowed a start", x.a)
		}
	}
	if got := r.cp.LimitA(); got >= floorA {
		t.Errorf("the charge point is left with a limit of %v A, want below the floor", got)
	}
}

// tooOld is a driver that, once set, refuses every command as past its
// deadline, so the one gate holds each command back as too late and delivers
// none.
type tooOld struct {
	load.Driver
	mu sync.Mutex
	on bool
}

func (d *tooOld) set(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.on = on
}

func (d *tooOld) Send(p load.Passed) error {
	d.mu.Lock()
	on := d.on
	d.mu.Unlock()
	if on {
		return load.ErrExpired
	}
	return d.Driver.Send(p)
}

// REQ-COMMISSIONING-CHECK-001.C4, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE:
// a start the gate genuinely refuses (the command to start is held back, not
// given) ends the check as interrupted at once, whatever protection is
// declared: the wait for a protection does not clear it. An incomplete check
// carries no proposal and no fault, and it ends rather than hangs.
func TestCheckEndsInterruptedWhenTheGateRefusesAStart(t *testing.T) {
	var d *tooOld
	r := newRigWrapping(t, "S-1", func(x load.Driver) load.Driver { d = &tooOld{Driver: x}; return d },
		pauseLine, pauseLine+"    protections:\n      min_off: 1m\n")
	r.settle()
	d.set(true)
	done := make(chan commission.Record, 1)
	go func() { done <- r.check(context.Background(), nil) }()
	var rec commission.Record
	select {
	case rec = <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the check did not end")
	}
	r.settle()
	if rec.Passed || len(rec.Findings) != 1 || rec.Findings[0].Kind != commission.KindInterrupted {
		t.Fatalf("want one %s finding, got passed=%v %v", commission.KindInterrupted, rec.Passed, rec.Findings)
	}
	if !strings.Contains(rec.Findings[0].Message, "was not commanded") {
		t.Errorf("the finding %q does not say the step was not commanded", rec.Findings[0].Message)
	}
	if rec.Proposal != nil || len(rec.Faults) != 0 {
		t.Errorf("an incomplete check carries a proposal %+v or faults %+v", rec.Proposal, rec.Faults)
	}
	for _, x := range commandsAt(t, r.cp) {
		if x.a >= floorA {
			t.Errorf("a command of %v A reached the charger though the gate refused every start", x.a)
		}
	}
}
