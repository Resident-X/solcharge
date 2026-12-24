package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The battery's discharge is judged against the configured discharging
// threshold: a reading strictly above it is discharging, one at it or below is
// not (DEF-BATTERY-DISCHARGING). A demand the standing policy keeps off the
// battery is held to surplus while it discharges and is entitled again once it
// does not; every power is read from the rig's parameters, never written as a
// literal.

// keptOff is a standing demand entitled to draw the load's floor from the grid
// that may not draw from the battery while it discharges.
func keptOff(p rs.Params) rs.Window {
	w := allowanceAllDay(p.FloorW, 0)
	w.KeptOffBattery = true
	return w
}

// surplusOnly is the same demand with no grid allowance: the reference a kept
// off demand's level is compared with while the battery discharges.
func surplusOnly() rs.Window { return allowanceAllDay(0, 0) }

// batteryRig is a rig on a battery site with the demand, the battery at
// batteryW (positive while it discharges) and the surplus, run for d.
func batteryRig(t *testing.T, w rs.Window, batteryW, surplusW float64, d time.Duration) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{Battery: true, StandingDemands: []rs.Window{w}})
	r.SetBattery(batteryW)
	r.SetSurplus(surplusW)
	r.Run(d)
	return r
}

const settleTime = 6 * time.Minute

// REQ-BATTERY-DRAW-001.C1: a demand kept off the battery draws only surplus
// while the battery discharges. With no surplus its level is the surplus-only
// level, zero, at a discharge a watt above the configured threshold and well
// above it (positive and boundary), and its grid entitlement, the floor, at the
// threshold and below (boundary and near-miss); with surplus its commands are
// those of a surplus-only demand on the same site at every discharge.
func TestADemandKeptOffTheBatteryDrawsOnlySurplusWhileItDischarges(t *testing.T) {
	p := rs.New(t, rs.Setup{Battery: true}).Params()
	for _, c := range []struct {
		name     string
		batteryW float64
		entitled bool
	}{
		{"positive well above the threshold", p.BatteryDischargingW + 500, false},
		{"boundary one watt above the threshold", p.BatteryDischargingW + 1, false},
		{"boundary at the threshold", p.BatteryDischargingW, true},
		{"near-miss one watt below the threshold", p.BatteryDischargingW - 1, true},
	} {
		t.Run("no surplus/"+c.name, func(t *testing.T) {
			r := batteryRig(t, keptOff(p), c.batteryW, 0, settleTime)
			ref := batteryRig(t, surplusOnly(), c.batteryW, 0, settleTime)
			want := 0.0
			if c.entitled {
				want = p.FloorW
			}
			if r.LevelW() != want {
				t.Errorf("a demand kept off the battery with the battery at %v W (threshold %v W) was commanded %v W, want %v W", c.batteryW, p.BatteryDischargingW, r.LevelW(), want)
			}
			if !c.entitled && r.LevelW() != ref.LevelW() {
				t.Errorf("a kept-off demand was commanded %v W while a surplus-only demand was %v W", r.LevelW(), ref.LevelW())
			}
			if ref.LevelW() != 0 {
				t.Errorf("setup: a surplus-only demand with no surplus was commanded %v W", ref.LevelW())
			}
		})
		t.Run("surplus/"+c.name, func(t *testing.T) {
			const surplus = 3000
			r := batteryRig(t, keptOff(p), c.batteryW, surplus, settleTime)
			ref := batteryRig(t, surplusOnly(), c.batteryW, surplus, settleTime)
			// no discharge, whatever its size, leaves a surplus-only demand a surplus
			// to start on (REQ-BATTERY-SURPLUS-001.C2): the surplus level is zero
			if ref.LevelW() != 0 {
				t.Errorf("setup: a surplus-only demand with the battery at %v W was commanded %v W", c.batteryW, ref.LevelW())
			}
			switch {
			case c.entitled && r.LevelW() < p.FloorW:
				t.Errorf("with the battery at %v W (threshold %v W) a kept-off demand was commanded %v W, want at least its entitlement %v W", c.batteryW, p.BatteryDischargingW, r.LevelW(), p.FloorW)
			case !c.entitled && !sameCommands(r, ref):
				t.Errorf("with the battery at %v W and surplus a kept-off demand was commanded %v, a surplus-only demand %v", c.batteryW, r.Changes(), ref.Changes())
			}
		})
	}
}

// REQ-BATTERY-DRAW-001.C2: a demand kept off the battery takes its entitlement
// once the battery stops discharging. A battery discharging well above the
// threshold holds the demand at zero; when it recovers to idle (positive), to
// a watt under the threshold (near-miss) or to the threshold (boundary) the
// level rises to the grid entitlement, the floor, and at a watt above it stays
// held.
func TestADemandKeptOffTheBatteryTakesItsEntitlementOnceItStopsDischarging(t *testing.T) {
	p := rs.New(t, rs.Setup{Battery: true}).Params()
	for _, c := range []struct {
		name     string
		batteryW float64
		want     float64
	}{
		{"positive idle", 0, p.FloorW},
		{"near-miss a watt under the threshold", p.BatteryDischargingW - 1, p.FloorW},
		{"boundary the threshold", p.BatteryDischargingW, p.FloorW},
		{"boundary a watt above the threshold", p.BatteryDischargingW + 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := batteryRig(t, keptOff(p), p.BatteryDischargingW+500, 0, settleTime)
			if r.LevelW() != 0 {
				t.Fatalf("setup: the demand was commanded %v W while the battery discharged", r.LevelW())
			}
			r.SetBattery(c.batteryW)
			r.Run(settleTime)
			if r.LevelW() != c.want {
				t.Errorf("after the battery recovered to %v W (threshold %v W) the demand was commanded %v W, want %v W", c.batteryW, p.BatteryDischargingW, r.LevelW(), c.want)
			}
		})
	}
}

// REQ-BATTERY-DRAW-001.C3: a scheduled forced run draws its set power while
// the battery discharges; a forced run states no battery setting, so none keeps
// it off the battery. It draws a watt above the discharging threshold and well
// above it (positive and boundary), while a demand kept off the battery with no
// run is held (near-miss). A governing scheduled run carries no allowance, so
// the battery hold cannot meet it: the exemption is structural. The one-off
// forced request, where the exemption is a guard of its own, is proven in
// TestAOneOffForcedRunDrawsWhileTheBatteryDischarges.
func TestAScheduledForcedRunDrawsWhileTheBatteryDischarges(t *testing.T) {
	p := rs.New(t, rs.Setup{Battery: true}).Params()
	for _, c := range []struct {
		name     string
		batteryW float64
	}{
		{"positive well above the threshold", p.BatteryDischargingW + 500},
		{"boundary a watt above the threshold", p.BatteryDischargingW + 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{Battery: true, ScheduledRuns: []rs.Window{forcedRunAllDay(runW)}})
			r.SetBattery(c.batteryW)
			r.Run(settleTime)
			if r.LevelW() != runW {
				t.Errorf("a scheduled forced run with the battery at %v W was commanded %v W, want its set %v W", c.batteryW, r.LevelW(), float64(runW))
			}
		})
	}
	t.Run("near-miss a kept-off demand with no run", func(t *testing.T) {
		if r := batteryRig(t, keptOff(p), p.BatteryDischargingW+1, 0, settleTime); r.LevelW() != 0 {
			t.Errorf("a kept-off demand was commanded %v W while the battery discharged", r.LevelW())
		}
	})
}

// REQ-BATTERY-DRAW-001.C3: a scheduled forced run governing the load beside a
// live demand kept off the battery draws its set power while the battery
// discharges, well above the discharging threshold, a watt above it, at it and
// a watt below it, where the same demand without the run is held to surplus
// above the threshold (near-miss) and takes its entitlement at and below it. The run is ranked ahead of the demand in the
// standing policy; a run ranked below it would stay held under
// REQ-DEMANDS-ON-ONE-LOAD-001.
func TestAScheduledForcedRunBesideAKeptOffDemandDrawsWhileTheBatteryDischarges(t *testing.T) {
	p := rs.New(t, rs.Setup{Battery: true}).Params()
	for _, c := range []struct {
		name     string
		batteryW float64
		held     bool
	}{
		{"positive well above the threshold", p.BatteryDischargingW + 500, true},
		{"boundary a watt above the threshold", p.BatteryDischargingW + 1, true},
		{"boundary at the threshold", p.BatteryDischargingW, false},
		{"near-miss a watt below the threshold", p.BatteryDischargingW - 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			// One load cannot show a second draw on the same rig, so the demand's own
			// boundary is read on a demand-only rig and the run's draw on a run rig.
			near := batteryRig(t, keptOff(p), c.batteryW, 0, settleTime)
			switch {
			case c.held && (near.LevelW() != 0 || near.Binding() != heldForBattery):
				t.Fatalf("near-miss: the kept-off demand alone was commanded %v W (%s) with the battery at %v W, want it held for the battery", near.LevelW(), near.Binding(), c.batteryW)
			case !c.held && (near.LevelW() != p.FloorW || near.Binding() == heldForBattery):
				t.Fatalf("boundary: the kept-off demand alone was commanded %v W (%s) with the battery at %v W (threshold %v W), want its entitlement %v W not held", near.LevelW(), near.Binding(), c.batteryW, p.BatteryDischargingW, p.FloorW)
			}
			r := rs.New(t, rs.Setup{Battery: true, RunsFirst: true, StandingDemands: []rs.Window{keptOff(p)}, ScheduledRuns: []rs.Window{forcedRunAllDay(runW)}})
			r.SetBattery(c.batteryW)
			r.SetSurplus(0)
			r.Run(settleTime)
			if r.LevelW() != runW {
				t.Errorf("a scheduled forced run beside a kept-off demand with the battery at %v W was commanded %v W, want its set %v W", c.batteryW, r.LevelW(), float64(runW))
			}
		})
	}
}

// REQ-BATTERY-DRAW-001.C3: a one-off forced request draws its set power while
// the battery discharges, whatever the demand's battery setting: it is entered
// through the loop's request path for a duration on a battery site with a
// demand kept off the battery and no surplus. The load is held at zero while
// the battery discharges (near-miss), draws the set power at the decision at
// which the request comes into force, a watt above the discharging threshold and
// well above it (positive and boundary), keeps drawing one control interval
// before the request's end, where the request still sets the decision, and the
// request no longer sets the decision at its end, after which the demand is
// held to surplus again (boundary).
func TestAOneOffForcedRunDrawsWhileTheBatteryDischarges(t *testing.T) {
	p := rs.New(t, rs.Setup{Battery: true}).Params()
	const runFor = 3 * time.Minute
	for _, c := range []struct {
		name     string
		batteryW float64
	}{
		{"positive well above the threshold", p.BatteryDischargingW + 500},
		{"boundary a watt above the threshold", p.BatteryDischargingW + 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := batteryRig(t, keptOff(p), c.batteryW, 0, settleTime)
			if r.LevelW() != 0 {
				t.Fatalf("near-miss: the demand with no request was commanded %v W while the battery discharged", r.LevelW())
			}
			if err := r.RequestForcedFor(runW, runFor); err != nil {
				t.Fatalf("the one-off forced run was refused: %v", err)
			}
			if r.LevelW() != runW {
				t.Errorf("at the decision the request came into force the load was commanded %v W with the battery at %v W, want its set %v W", r.LevelW(), c.batteryW, float64(runW))
			}
			r.Run(runFor - every)
			if r.LevelW() != runW {
				t.Errorf("one interval before the request's end the load was commanded %v W, want its set %v W", r.LevelW(), float64(runW))
			}
			if r.Binding() != "request" {
				t.Errorf("one interval before the request's end the decision was set by %s, want request", r.Binding())
			}
			r.Run(every)
			if r.Binding() == "request" || r.LevelW() >= runW {
				t.Errorf("at the request's end the decision was set by %s at %v W, want the request over", r.Binding(), r.LevelW())
			}
			r.Run(settleTime)
			if r.LevelW() != 0 || r.Binding() != heldForBattery {
				t.Errorf("after the request ended the demand was commanded %v W (%s) while the battery discharged, want it held for the battery", r.LevelW(), r.Binding())
			}
		})
	}
}

// keptOffWindowStart is when the deadline demand's window begins (a Saturday
// evening, UTC) and keptOffTick the site meter's interval, the tick the
// decision is taken on.
var keptOffWindowStart = time.Date(2027, 6, 12, 22, 0, 0, 0, time.UTC)

const keptOffTick = 30 * time.Second

// keptOffDeadline is a standing demand with an energy target of 3 kWh by 01:30
// the next morning, its window running on to 06:00, kept off the battery.
func keptOffDeadline() rs.Window {
	return rs.Window{Days: allDaysList, From: "22:00", Until: "06:00", TargetKWh: 3, Deadline: "01:30", KeptOffBattery: true}
}

// keptOffDeadlineAt is the instant of that deadline.
var keptOffDeadlineAt = time.Date(2027, 6, 13, 1, 30, 0, 0, time.UTC)

// latestStartTick derives, from a control run on the same setup with the
// battery idle and no surplus, the first meter tick at which the deadline
// demand draws: its latest start, counted from the rig's epoch.
func latestStartTick(t *testing.T) time.Duration {
	t.Helper()
	r := rs.New(t, rs.Setup{Battery: true, Zone: "UTC", Start: keptOffWindowStart, MeterEvery: keptOffTick, StandingDemands: []rs.Window{keptOffDeadline()}})
	r.SetSurplus(0)
	for keptOffWindowStart.Add(r.Elapsed()).Before(keptOffDeadlineAt) {
		r.Run(keptOffTick)
		if r.LevelW() > 0 {
			if r.Elapsed() == keptOffTick {
				t.Fatalf("the control run draws from its start: no latest start to derive")
			}
			return r.Elapsed()
		}
	}
	t.Fatalf("the control run never draws before its deadline")
	return 0
}

// REQ-BATTERY-DRAW-001.C3: an urgent deadline demand draws from the battery
// while it discharges. Its latest start is derived from a control run with the
// battery idle. A demand kept off the battery is held to surplus, zero, until
// the tick before its latest start (near-miss), draws at it (boundary), and
// goes on drawing once the deadline has passed with its target unmet, the
// load drawing less than it is offered (positive).
func TestAUrgentDeadlineDemandDrawsWhileTheBatteryDischarges(t *testing.T) {
	t.Parallel()
	p := rs.New(t, rs.Setup{Battery: true}).Params()
	latest := latestStartTick(t)
	for _, c := range []struct {
		name     string
		batteryW float64
	}{
		{"positive well above the threshold", p.BatteryDischargingW + 500},
		{"boundary a watt above the threshold", p.BatteryDischargingW + 1},
		{"boundary at the threshold", p.BatteryDischargingW},
		{"near-miss a watt below the threshold", p.BatteryDischargingW - 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{Battery: true, Zone: "UTC", Start: keptOffWindowStart, MeterEvery: keptOffTick, StandingDemands: []rs.Window{keptOffDeadline()}})
			r.SetSurplus(0)
			r.SetBattery(c.batteryW)
			r.Cap(p.FloorW + p.StepW) // draws less than its offer, so the target is not reached
			r.Run(latest - keptOffTick)
			if r.LevelW() != 0 {
				t.Errorf("a kept-off deadline demand one tick before its latest start was commanded %v W with the battery at %v W", r.LevelW(), c.batteryW)
			}
			r.Run(keptOffTick)
			if r.LevelW() < p.FloorW {
				t.Errorf("a kept-off deadline demand at its latest start was commanded %v W with the battery at %v W, want it drawing", r.LevelW(), c.batteryW)
			}
			r.Run(keptOffDeadlineAt.Add(10 * time.Minute).Sub(keptOffWindowStart.Add(r.Elapsed())))
			if r.LevelW() < p.FloorW {
				t.Errorf("a kept-off deadline demand 10 minutes past its deadline with its target unmet was commanded %v W with the battery at %v W", r.LevelW(), c.batteryW)
			}
		})
	}
}

// heldForBattery is the binding of a decision that holds a demand off the
// battery's discharge.
const heldForBattery = "battery-covering-draw"

// REQ-BATTERY-DRAW-001.C6: a stale battery measurement does not withhold
// entitled draw. A demand kept off the battery is held to surplus while it
// discharges; when the battery's power reading goes silent it is still held
// one meter interval inside the configured freshness bound (near-miss) and
// is held no more at the bound, where a reading as old as the bound is stale
// (boundary): the decision is then set by stale measurements, which start no
// load, guaranteed draw included (REQ-RAISE-UNDER-CAP-001.C3), so a demand
// not already running is not started either. A demand running on its
// entitlement when the reading goes silent keeps it, well past the bound and
// the grace stale measurements allow, where a surplus-only demand is stopped
// (positive).
func TestAStaleBatteryMeasurementDoesNotWithholdEntitledDraw(t *testing.T) {
	p := rs.New(t, rs.Setup{Battery: true}).Params()
	held := func(t *testing.T, silence time.Duration) *rs.Rig {
		r := batteryRig(t, keptOff(p), p.BatteryDischargingW+500, 0, settleTime)
		if r.LevelW() != 0 || r.Binding() != heldForBattery {
			t.Fatalf("setup: the demand was commanded %v W (%s) while the battery discharged, want it held for the battery", r.LevelW(), r.Binding())
		}
		r.SilenceBattery(true)
		r.Run(silence)
		return r
	}
	t.Run("near-miss one interval inside the bound", func(t *testing.T) {
		r := held(t, p.BatteryFreshness-every)
		if r.Binding() != heldForBattery || r.LevelW() != 0 {
			t.Errorf("a battery reading %v old, inside its freshness bound %v, left the demand at %v W (%s), want it still held for the battery", p.BatteryFreshness-every, p.BatteryFreshness, r.LevelW(), r.Binding())
		}
	})
	t.Run("boundary at the bound", func(t *testing.T) {
		r := held(t, p.BatteryFreshness)
		if r.Binding() == heldForBattery {
			t.Errorf("a battery reading as old as its freshness bound %v still held the demand for the battery", p.BatteryFreshness)
		}
		if r.Binding() != "stale-measurements" {
			t.Errorf("a battery reading as old as its freshness bound %v left the decision set by %s, want stale-measurements", p.BatteryFreshness, r.Binding())
		}
	})
	t.Run("positive after the bound", func(t *testing.T) {
		r := held(t, p.BatteryFreshness+settleTime)
		if r.Binding() == heldForBattery {
			t.Errorf("a battery reading past its freshness bound held the demand for the battery")
		}
	})
	t.Run("positive running entitlement continues", func(t *testing.T) {
		run := func(w rs.Window, surplus float64) *rs.Rig {
			r := batteryRig(t, w, 0, surplus, settleTime)
			if r.LevelW() < p.FloorW {
				t.Fatalf("setup: the demand was commanded %v W with the battery idle, want it running", r.LevelW())
			}
			r.SilenceBattery(true)
			r.Run(p.BatteryFreshness + settleTime)
			return r
		}
		if r := run(keptOff(p), 0); r.LevelW() != p.FloorW {
			t.Errorf("a demand kept off the battery running on its entitlement was commanded %v W once the battery's reading was stale, want %v W", r.LevelW(), p.FloorW)
		}
		if r := run(surplusOnly(), 3000); r.LevelW() != 0 {
			t.Errorf("a surplus-only demand was commanded %v W once the battery's reading was stale, want it stopped", r.LevelW())
		}
	})
}
