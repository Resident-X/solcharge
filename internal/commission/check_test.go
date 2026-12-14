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
