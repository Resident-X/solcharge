// Package scenariorun plays one generated scenario ([scenario.Scenario]) to
// the end of its day on the one simulated site ([simsite], DEC-ONE-SIMULATED-SITE)
// with the real core and its energy ledger, on a virtual clock. It reads no
// wall clock: time moves only as the run advances it.
package scenariorun

import (
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/realdays"
	"github.com/Resident-X/solcharge/internal/replay"
	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// MeterEvery is how often the simulated site meter delivers.
const MeterEvery = 10 * time.Second

// Day is the length of the day a scenario runs.
const Day = 24 * time.Hour

const installation = `broker:
  url: tcp://broker.invalid:1883
site:
  zone: UTC
  hard_limit_a: 40
  import_limit_w: 0
  import_limit_time: 45s
  fallback_grace: 3m
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: meter/grid
    unit: W
    freshness: 50s
    plausible: {min_w: -20000, max_w: 20000}
ocpp:
  listen: ":8887"
state_dir: /var/lib/solcharge
loads:
  - name: car
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    charge_point_id: cp-1
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
`

// batterySection declares the site battery, read from the simulated site's
// battery meter, in the installation's site section.
const batterySection = `  battery:
    power:
      topic: meter/battery
      unit: W
      freshness: 50s
      plausible: {min_w: -20000, max_w: 20000}
`

// socSection is the battery's state of charge binding, which a threshold on
// the battery's priority-list entry is judged against. The simulated site
// reports none, so the state of charge is unknown and below any threshold
// (REQ-BATTERY-PRIORITY-001.C3).
const socSection = `    state_of_charge:
      topic: meter/battery_soc
      unit: percent
      freshness: 5m
      plausible: {min_pct: 0, max_pct: 100}
`

// standingPolicy is the standing policy of a battery scenario: the car's one
// demand through every day, and where the battery sits beside it.
func standingPolicy(p scenario.BatteryPolicy) string {
	const day = "      load: car\n      days: [mon, tue, wed, thu, fri, sat, sun]\n      from: \"00:00\"\n      until: \"00:00\"\n"
	if p == scenario.KeptOff {
		return "standing_policy:\n  demands:\n    - name: day\n" + day +
			"      minimum_power_w: 1380\n      from_battery: false\n  priority:\n    - {load: car, demand: day}\n"
	}
	return "standing_policy:\n  demands:\n    - name: day\n" + day +
		"  priority:\n    - group:\n        - {load: car, demand: day, weight: 1}\n        - battery:\n            weight: 1\n" +
		"            threshold:\n              - state_of_charge: 80\n"
}

// Result is what a played day left.
type Result struct {
	Start, End time.Time
	// Ledger is the energy ledger at the end of the day.
	Ledger core.Ledger
	// Decisions is how many decisions the core took.
	Decisions int
	// Delivered counts the fault kinds the meter delivered, by name: every
	// reading it delivered of that kind, and for a silent meter the
	// deliveries it left out.
	Delivered map[scenario.FaultKind]int
	// Multi is what a multi-load day left for its verdicts, nil for a day of
	// one load.
	Multi *MultiTrace
}

// step is the core with the scenario's allowance in force and a count of its
// decisions.
type step struct {
	loop.Core
	minimumPower bool
	n            *atomic.Int64
	// cmd is the load's commanded watts at the latest decision, as float bits.
	cmd *atomic.Uint64
}

func (s step) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	s.n.Add(1)
	if s.minimumPower {
		in.AllowanceW = cfg.Load.FloorW // DEC-DEMAND-ALLOWANCE-MINIMUM-POWER: the floor
	}
	d, next := s.Core.Decide(cfg, in, prev, now)
	s.cmd.Store(math.Float64bits(d.Command.W()))
	return d, next
}

// Start is the virtual time a scenario's day begins.
func Start(sc scenario.Scenario) time.Time {
	return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, sc.DayOfYear-1)
}

// Run plays the scenario from the start of its day to the end of it.
func Run(sc scenario.Scenario) (Result, error) { return RunWindow(sc, 0, Day) }

// RunWindow plays the part of the scenario's day from offset from to offset to
// (both from the start of the day), with the scenario's faults, visits and
// weather at their day times. The full-day Run is the window 0 to Day; a
// shorter window keeps a few-scenario subset inside the fast suite.
func RunWindow(sc scenario.Scenario, from, to time.Duration) (Result, error) {
	return RunWindowTuned(sc, from, to, nil)
}

// RunWindowTuned is [RunWindow] with the given tuning values in force: each
// key and value is placed in the installation's tuning section, so it is read,
// checked and defaulted by the one tuning record
// (REQ-BENCH-COMPARE-001.C1: tuning chosen without changing code). A key the
// record does not hold, or a value it refuses, is an error.
func RunWindowTuned(sc scenario.Scenario, from, to time.Duration, tuning map[string]string) (Result, error) {
	return RunWindowObserved(sc, from, to, tuning, nil)
}

// RunWindowObserved is [RunWindowTuned] that also calls observe, when it is
// not nil, after each meter delivery has been decided on, with the energy
// ledger before and after it and the grid and battery readings that delivery
// brought. The ledgers differ by the energy of the decisions taken since the
// last call, so a test can judge the ledger's accounting interval by interval,
// against the raw readings, rather than only at the end of the day.
func RunWindowObserved(sc scenario.Scenario, from, to time.Duration, tuning map[string]string, observe func(before, after core.Ledger, grid, battery site.Reading)) (Result, error) {
	if observe == nil {
		return runObserved(sc, from, to, tuning, nil)
	}
	return runObserved(sc, from, to, tuning, func(o Observation) { observe(o.Before, o.After, o.Grid, o.Battery) })
}

// Observation is what a meter delivery left, as [RunWindowCommanded] hands it
// to the observer.
type Observation struct {
	// Before and After are the energy ledger before and after the delivery
	// was decided on.
	Before, After core.Ledger
	// Grid and Battery are the latest grid and battery readings: this
	// delivery's, unless a fault held the battery's back.
	Grid, Battery site.Reading
	// CommandW is the power the load was last commanded, at the decision
	// boundary: the command the delivery's decision left in force.
	CommandW float64
	// Config is what the run's installation gives the load's decision: its
	// floor, response time and freshness bounds, so a judgement is read from
	// configuration and never a literal.
	Config core.Config
	// DecisionBound is the installation's tuned bound on how soon a decision
	// follows a measurement.
	DecisionBound time.Duration
}

// RunWindowCommanded is [RunWindowObserved] whose observer is given the
// [Observation] of each meter delivery, which also carries the load's
// commanded power.
func RunWindowCommanded(sc scenario.Scenario, from, to time.Duration, tuning map[string]string, observe func(Observation)) (Result, error) {
	return runObserved(sc, from, to, tuning, observe)
}

func runObserved(sc scenario.Scenario, from, to time.Duration, tuning map[string]string, observe func(Observation)) (Result, error) {
	if sc.Multi != scenario.NoMulti {
		return runMulti(sc, from, to, tuning, observe)
	}
	day := Start(sc)
	start := day.Add(from)
	at := func(s int) time.Time { return day.Add(time.Duration(s) * time.Second) }
	rg, err := newRig(start, tuning, sc.Allowance == scenario.MinimumPower, sc.BatteryChargeW > 0 || sc.BatteryDischargeW > 0, sc.BatteryPolicy)
	if err != nil {
		return Result{}, err
	}
	c, s, car, lp, n := rg.c, rg.s, rg.car, rg.lp, rg.n
	batteryDeclared := sc.BatteryChargeW > 0 || sc.BatteryDischargeW > 0

	if err := conditions(s, sc, day); err != nil {
		return Result{}, err
	}

	for _, v := range sc.Visits {
		if !at(v.DepartS).After(start) {
			continue // left before the window opens
		}
		if arrive := at(v.ArriveS).Sub(start); arrive > 0 {
			c.AfterFunc(arrive, func() { car.Set(func(r *load.Report) { r.Available = true }) })
		} else {
			car.Set(func(r *load.Report) { r.Available = true }) // already there when the window opens
		}
		c.AfterFunc(at(v.DepartS).Sub(start), func() {
			car.Set(func(r *load.Report) { r.Available, r.Draw.Value = false, 0 })
		})
	}

	res := Result{Start: start, Delivered: map[scenario.FaultKind]int{}}
	var prev site.Reading
	var seen core.Ledger
	delivered := 0
	cfg := rg.inst.CoreConfig(0, site.Reading{}, start) // no reported voltage: the variant's nominal applies
	decisionBound := rg.inst.Tuning().DecisionBound
	cmd := rg.cmd
	stop := s.Meter(MeterEvery, func(r site.Reading) {
		delivered++
		switch {
		case !r.SourceAvailable:
			res.Delivered[scenario.Missing]++
		case math.Abs(r.Value) >= simsite.ImplausibleW:
			res.Delivered[scenario.Implausible]++
		case r.Received.Sub(r.SourceTime) > 0:
			if r.SourceTime.Equal(prev.SourceTime) {
				res.Delivered[scenario.Repeated]++
			} else {
				res.Delivered[scenario.Late]++
			}
		case batteryDeclared && !s.Battery().Received.Equal(r.Received):
			// the grid's reading came clean and the battery's did not: its
			// meter went silent, so its last reading ages
			res.Delivered[scenario.Stale]++
		}
		prev = r
		lp.Measured()
		if observe != nil {
			now := lp.Ledger()
			observe(Observation{Before: seen, After: now, Grid: s.Grid(), Battery: s.Battery(),
				CommandW: math.Float64frombits(cmd.Load()), Config: cfg, DecisionBound: decisionBound})
			seen = now
		}
	})
	lp.Start()
	c.Advance(to - from)
	stop()
	res.End = c.Now()
	res.Ledger = lp.Ledger()
	lp.Stop()
	res.Decisions = int(n.Load())
	if silent := int((to-from)/MeterEvery) - delivered; silent > 0 {
		res.Delivered[scenario.Stale] = silent
	}
	return res, nil
}

// conditions sets the day's house load, solar generation, battery and meter
// faults on the simulated site; the single-load and multi-load runs alike.
func conditions(s *simsite.Site, sc scenario.Scenario, day time.Time) error {
	at := func(s int) time.Time { return day.Add(time.Duration(s) * time.Second) }
	s.SetHouse(house(sc, day))
	s.SetSolar(solar(sc, day))
	switch sc.BatteryKind {
	case scenario.BatteryFixed:
		s.SetBattery(fixedCharging(sc, day))
	default:
		if sc.BatteryChargeW > 0 || sc.BatteryDischargeW > 0 {
			s.SetBatteryFollowing(float64(sc.BatteryChargeW), float64(sc.BatteryDischargeW))
		}
	}
	kinds := map[scenario.FaultKind]simsite.FaultKind{scenario.Stale: simsite.FaultSilent, scenario.Missing: simsite.FaultMissing,
		scenario.Repeated: simsite.FaultRepeated, scenario.Implausible: simsite.FaultImplausible, scenario.Late: simsite.FaultLate}
	var faults []simsite.MeterFault
	for _, f := range sc.Faults {
		k, ok := kinds[f.Kind]
		if !ok {
			return fmt.Errorf("scenario %s: no site fault for kind %q", sc.ID(), f.Kind)
		}
		target := simsite.TargetAll
		if f.Target == scenario.BatteryReading {
			target = simsite.TargetBattery
		}
		faults = append(faults, simsite.MeterFault{Kind: k, From: at(f.StartS), To: at(f.StartS + f.DurS),
			Lag: time.Duration(f.LagS) * time.Second, Target: target})
	}
	s.SetMeterFaults(faults)

	return nil
}

// house is the house load: the base, the events' watts while each lasts, and
// the cycling load's watts for the on part of each period.
func house(sc scenario.Scenario, start time.Time) simsite.Profile {
	return func(t time.Time) float64 {
		s := int(t.Sub(start) / time.Second)
		w := sc.HouseBaseW
		for _, e := range sc.HouseEvents {
			if s >= e.StartS && s < e.StartS+e.DurS {
				w += e.Size
			}
		}
		if sc.CyclePeriodS > 0 && s >= sc.CycleFromS && (s-sc.CycleFromS)%sc.CyclePeriodS < sc.CycleOnS {
			w += sc.CycleW
		}
		return float64(w)
	}
}

// fixedCharging is a battery that charges at its rate through the daylight
// whatever the site draws, so it never yields to a load: negative, as a
// charging battery's power is.
func fixedCharging(sc scenario.Scenario, start time.Time) simsite.Profile {
	return func(t time.Time) float64 {
		s := int(t.Sub(start) / time.Second)
		if s <= sc.SunriseS || s >= sc.SunsetS {
			return 0
		}
		return -float64(sc.BatteryChargeW)
	}
}

// solar is the generation: a half sine between sunrise and sunset at the
// day's peak, scaled by the sky and by each cloud's loss while it lasts.
func solar(sc scenario.Scenario, start time.Time) simsite.Profile {
	return func(t time.Time) float64 {
		s := int(t.Sub(start) / time.Second)
		if s <= sc.SunriseS || s >= sc.SunsetS {
			return 0
		}
		w := float64(sc.PeakW) * math.Sin(math.Pi*float64(s-sc.SunriseS)/float64(sc.SunsetS-sc.SunriseS))
		w *= float64(sc.SkyPct) / 100
		for _, e := range sc.Clouds {
			if s >= e.StartS && s < e.StartS+e.DurS {
				w *= float64(100-e.Size) / 100
			}
		}
		return w
	}
}

// rig is the one setup both runs share: the virtual clock, the simulated site,
// the car and the loop with the installation's tuning in force.
type rig struct {
	c   *simsite.Virtual
	s   *simsite.Site
	car *loadtest.Memory
	lp  *loop.Loop
	n   *atomic.Int64
	// cmd is the load's latest commanded watts, as float bits; inst the
	// installation the run reads its configuration from.
	cmd  *atomic.Uint64
	inst *config.Installation
}

// newRig builds the installation with the tuning values placed in its tuning
// section, the car registered on the site and unavailable, and the loop over
// them. A key the tuning record does not hold, or a value it refuses, is an
// error.
func newRig(start time.Time, tuning map[string]string, minimumPower, battery bool, policy scenario.BatteryPolicy) (*rig, error) {
	text := installation
	if battery {
		// The site declares the battery its scenario has, so the ledger reads it.
		text = strings.Replace(text, "ocpp:\n", batterySection+"ocpp:\n", 1)
	}
	if policy == scenario.SharedRank {
		text = strings.Replace(text, batterySection, batterySection+socSection, 1)
	}
	if policy != scenario.NoBatteryPolicy {
		text = strings.Replace(text, "state_dir:", standingPolicy(policy)+"state_dir:", 1)
	}
	if len(tuning) > 0 {
		keys := make([]string, 0, len(tuning))
		for k := range tuning {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if strings.ContainsFunc(k+tuning[k], unicode.IsControl) {
				return nil, fmt.Errorf("tuning value %q: control characters are not allowed", k)
			}
		}
		text += "tuning:\n"
		for _, k := range keys {
			text += "  " + k + ": " + tuning[k] + "\n"
		}
	}
	inst, rep := config.Parse([]byte(text), device.Compiled())
	if len(rep) > 0 {
		return nil, fmt.Errorf("the simulated installation: %s", rep.Error())
	}
	c := simsite.NewVirtual(start)
	s := simsite.New(c)
	s.SetBatteryThreshold(inst.Policy().Battery.Threshold())
	car := loadtest.Following(c.Now, start.Add(-time.Hour))
	car.Set(func(r *load.Report) { r.Available = false })
	s.Register(car)
	loads, err := load.New(inst, c, s, map[string]load.Driver{"car": car})
	if err != nil {
		return nil, err
	}
	n, cmd := &atomic.Int64{}, &atomic.Uint64{}
	lp := loop.New(loop.Options{Clock: c, Loads: loads.Control, Log: io.Discard, Passes: load.Passes{"car": true},
		Steps: func(string) loop.Step { return step{minimumPower: minimumPower, n: n, cmd: cmd} }})
	return &rig{c: c, s: s, car: car, lp: lp, n: n, cmd: cmd, inst: inst}, nil
}

// RunRecordedTuned plays a site recording on the simulated site from its first
// measurement to its last, with the tuning values in force and a car plugged
// in all day that is never full and has no deadline (as the predecessor's
// replays did). Each grid measurement with a value reaches the loop as it
// arrives, so it decides on it at once; the recording's own receive times set
// the meter's cadence (JRN-TUNE-CONTROL-001.C4).
func RunRecordedTuned(ms []realdays.Measurement, tuning map[string]string) (Result, error) {
	if len(ms) == 0 {
		return Result{}, errors.New("a recorded day with no measurement")
	}
	span := ms[len(ms)-1].Received.Sub(ms[0].Received)
	if span <= 0 {
		return Result{}, errors.New("a recorded day that spans no time")
	}
	r, err := newRig(ms[0].Received, tuning, false, false, scenario.NoBatteryPolicy)
	if err != nil {
		return Result{}, err
	}
	r.car.Set(func(rp *load.Report) { rp.Available = true })
	replay.Schedule(r.c, r.s, ms, func(m realdays.Measurement) {
		if m.Role == realdays.RoleSite && m.Name == realdays.NameGrid && !math.IsNaN(m.Value) {
			r.lp.Measured()
		}
	})
	res := Result{Start: ms[0].Received, Delivered: map[scenario.FaultKind]int{}}
	r.lp.Start()
	r.c.Advance(span)
	res.End = r.c.Now()
	res.Ledger = r.lp.Ledger()
	r.lp.Stop()
	res.Decisions = int(r.n.Load())
	return res, nil
}
