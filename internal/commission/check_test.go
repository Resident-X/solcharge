package commission_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/core/site"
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
