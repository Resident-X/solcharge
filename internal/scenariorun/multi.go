package scenariorun

import (
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// The simulated chargers' limits, from the installation text: a single-phase
// 20 A charger at 230 V, floor 6 A.
const (
	chargerFloorW = 1380
	chargerMaxW   = 4600
)

// followLag is how long after a command a simulated load's draw follows it.
const followLag = 5 * time.Second

// LoadFacts is what a verdict needs to know of one load of a multi-load day,
// read from the configuration the day ran under.
type LoadFacts struct {
	Name string
	Kind scenario.LoadKind
	// FloorW and MaxW are the load's lowest and highest draw while on; an
	// on/off load's are both its on draw.
	FloorW, MaxW float64
	// The load's declared protections: MaxStops stops in StopPeriod, and the
	// minimum on and off times.
	MinOn, MinOff time.Duration
	// MinOffHold is the system's own hold on an automatic start after a stop,
	// and FailSafeConfirm how long it allows to confirm the load's fail-safe.
	MinOffHold, FailSafeConfirm time.Duration
	MaxStops                    int
	StopPeriod                  time.Duration
	// ExcusedStops are the moments a hard limit or a fault required a stop.
	ExcusedStops []time.Time
}

// DemandFacts is a demand with its place in the priority list: Rank 1 is the
// highest, and the members of a share group hold one rank.
type DemandFacts struct {
	scenario.Demand
	Rank int
}

// LoadTick is one load at one meter delivery: its true draw and whether it is
// available.
type LoadTick struct {
	DrawW     float64
	Available bool
	// Reason is the core's recorded reason for the load at this tick, in plain
	// words. It is for diagnosing a verdict and never decides one.
	Reason string
}

// Tick is the site at one meter delivery: the surplus the loads could share
// (solar generation less house load) and each load, in the order of Loads.
type Tick struct {
	At       time.Time
	SurplusW float64
	Loads    []LoadTick
}

// Command is a command passed to a load, and when.
type Command struct {
	At time.Time
	W  float64
}

// DeadlineOutcome is a deadline occurrence's persisted record, read back from
// the state file the run kept.
type DeadlineOutcome struct {
	Load, Demand string
	Deadline     time.Time
	Met          bool
	ReachedAt    time.Time
	UrgentAt     time.Time
	// EndedAt is when the occurrence closed: a demand late for its deadline
	// stays urgent until then.
	EndedAt time.Time
	// Open is an occurrence still pending when the run ended: it has no
	// outcome, only the moment it became urgent, and stays urgent to the end.
	Open        bool
	ShortfallWh float64
	// Words is the record's own account, with the cause of a miss.
	Words string
}

// MultiTrace is what a played multi-load day left for the benchmark's
// verdicts, all of it observed from outside the core: what each load drew,
// what it was commanded, and the persisted deadline records.
type MultiTrace struct {
	ID         string
	Loads      []LoadFacts
	Demands    []DemandFacts
	Ticks      []Tick
	Commands   map[string][]Command
	Deadlines  []DeadlineOutcome
	Start, End time.Time
	// Interval is the spacing of the ticks. Allow is how long the shared
	// surplus may be uncovered by a pair of loads before the share verdict
	// counts it: the configured start time twice (REQ-GIVE-WAY-001,
	// REQ-START-SUSTAINED-001) and one change per step (the load's response
	// time and one tick).
	Interval, Allow time.Duration
	// WaitFloor is twice the sum of the configured waits the core imposes on a
	// start: the start time twice, one change per step twice and the longest
	// fail-safe confirmation. The priority sustained period must exceed it
	// (OBL-OBJECTIVE-001.C5). ExportMarginW is the configured export margin a
	// start needs on top of the load's lowest draw.
	WaitFloor     time.Duration
	ExportMarginW float64
}

// heaterDeclaration is the simulated site's on/off load: a 2000 W heater on
// mains that declares no protection of its own, the installation tightening
// them.
func heaterDeclaration() device.Declaration {
	return device.Declaration{
		Type: "onoff-heater", Source: device.CompiledDriver, Shape: device.Discrete, Unit: device.Watts,
		Min: 2000, Max: 2000, Resolution: 1, ResponseTime: 10 * time.Second, Protections: &protect.Declared{},
		FailSafe: &device.FailSafe{After: 5 * time.Minute},
		States: []device.Report{{Name: "run state", Reported: true}, {Name: "availability", Reported: true},
			{Name: "fault", Reported: true}, {Name: "fail-safe armed", Reported: true}},
		Measurements: []device.Report{{Name: device.MeasureDraw, Reported: true}, {Name: device.MeasureVoltage, Reported: true},
			{Name: device.MeasureEnergy, Reported: true}},
		Variants: []device.Variant{{Name: "mains", NominalV: 230, MinV: 200, MaxV: 260}},
	}
}

func clock(sec int) string { return fmt.Sprintf("%02d:%02d", sec/3600%24, sec/60%60) }

// multiLoads is the installation text of the loads beside the car.
func multiLoads(sc scenario.Scenario) string {
	var b strings.Builder
	for i, l := range sc.Loads {
		if l.Kind == scenario.OnOff {
			fmt.Fprintf(&b, "  - name: %s\n    type: onoff-heater\n    variant: mains\n    hard_limit_a: 10\n    on_draw_w: %d\n    fail_safe_confirm_time: 90s\n"+
				"    protections: {min_on: %ds, min_off: %ds, max_stops: %d, stop_period: %ds}\n"+
				"    draw:\n      freshness: 25s\n      plausible: {min_w: -40, max_w: 4000}\n",
				l.Name, l.OnW, l.MinOnS, l.MinOffS, l.MaxStops, l.StopPeriodS)
			continue
		}
		fmt.Fprintf(&b, "  - name: %s\n    type: ocpp-charger\n    variant: single-phase\n    hard_limit_a: 20\n    fail_safe_confirm_time: 90s\n"+
			"    charge_point_id: cp-%d\n    draw:\n      freshness: 25s\n      plausible: {min_w: -40, max_w: 9000}\n", l.Name, i+2)
	}
	return b.String()
}

// multiPolicy is the standing policy of a multi-load day: the demands, the
// grid-first demands as forced runs bounded by their energy, and the priority
// list in the scenario's order with consecutive weighted demands as one share
// group (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
func multiPolicy(sc scenario.Scenario) string {
	const window = "      days: [mon, tue, wed, thu, fri, sat, sun]\n      from: \"00:00\"\n      until: \"00:00\"\n"
	var demands, runs, prio strings.Builder
	for _, d := range sc.Demands {
		if d.Allowance == scenario.GridFirst {
			fmt.Fprintf(&runs, "    - name: %s\n      load: %s\n%s      power_w: %d\n      bound: energy\n      energy_kwh: %g\n",
				d.Name, d.Load, window, d.PowerW, float64(d.EnergyWh)/1000)
			continue
		}
		fmt.Fprintf(&demands, "    - name: %s\n      load: %s\n%s", d.Name, d.Load, window)
		switch d.Allowance {
		case scenario.MinimumPower:
			fmt.Fprintf(&demands, "      minimum_power_w: %d\n", d.MinW)
		case scenario.ByDeadline:
			fmt.Fprintf(&demands, "      target_kwh: %g\n      deadline: \"%s\"\n", float64(d.TargetWh)/1000, clock(d.DeadlineS))
		}
	}
	for i := 0; i < len(sc.Demands); i++ {
		d := sc.Demands[i]
		if d.Weight == 0 {
			fmt.Fprintf(&prio, "    - {load: %s, demand: %s}\n", d.Load, d.Name)
			continue
		}
		prio.WriteString("    - group:\n")
		for ; i < len(sc.Demands) && sc.Demands[i].Weight > 0; i++ {
			fmt.Fprintf(&prio, "        - {load: %s, demand: %s, weight: %d}\n", sc.Demands[i].Load, sc.Demands[i].Name, sc.Demands[i].Weight)
		}
		i--
	}
	out := "standing_policy:\n  demands:\n" + demands.String()
	if runs.Len() > 0 {
		out += "  forced_runs:\n" + runs.String()
	}
	return out + "  priority:\n" + prio.String()
}

// countStep is the core's decision step with a count of its decisions.
type countStep struct {
	loop.Core
	n *atomic.Int64
}

func (s countStep) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	s.n.Add(1)
	return s.Core.Decide(cfg, in, prev, now)
}

// runMulti plays a multi-load day: the car and the scenario's other loads, each
// a simulated load with its own energy meter, under the day's standing policy,
// all read through the configuration parser as the program reads it. The
// deadline records are the ones the run persisted.
func runMulti(sc scenario.Scenario, from, to time.Duration, tuning map[string]string, observe func(Observation)) (Result, error) {
	day := Start(sc)
	start := day.Add(from)
	at := func(s int) time.Time { return day.Add(time.Duration(s) * time.Second) }
	text, err := multiText(sc, tuning)
	if err != nil {
		return Result{}, err
	}
	reg, err := device.NewRegistry(append(device.Compiled().All(), heaterDeclaration())...)
	if err != nil {
		return Result{}, err
	}
	inst, rep := config.Parse([]byte(text), reg)
	if len(rep) > 0 {
		return Result{}, fmt.Errorf("the simulated installation of %s: %s", sc.ID(), rep.Error())
	}
	dir, err := os.MkdirTemp("", "solcharge-multi-")
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	c := simsite.NewVirtual(start)
	s := simsite.New(c)
	if err := conditions(s, sc, day); err != nil {
		return Result{}, err
	}
	names, visits, facts := multiFacts(sc)
	sims := map[string]*loadtest.Simulated{}
	drivers := map[string]load.Driver{}
	passes := load.Passes{}
	for _, n := range names {
		m := loadtest.NewSimulated(c.Now, start.Add(-time.Hour), loadtest.Behaviour{EnergyMeter: true, FollowLag: followLag, Unavailable: true})
		sims[n], drivers[n], passes[n] = m, m, true
		s.Register(m)
	}
	loads, err := load.New(inst, c, s, drivers)
	if err != nil {
		return Result{}, err
	}
	n := &atomic.Int64{}
	reasons := map[string]string{}
	var reasonsMu sync.Mutex
	lp := loop.New(loop.Options{Clock: c, Loads: loads.Control, Log: io.Discard, Passes: passes, StateDir: dir, WriteInterval: time.Minute,
		MaxUnaccounted: 4, MaxSessions: 3, Steps: func(string) loop.Step { return countStep{n: n} },
		Observe: func(o loop.Observation) {
			reasonsMu.Lock()
			for _, v := range o.Loads {
				reasons[v.Name] = v.Reason
			}
			reasonsMu.Unlock()
		}})

	scheduleVisits(c, sims, visits, start, at)

	houseW, solarW := house(sc, day), solar(sc, day)
	cfg := inst.CoreConfig(0, site.Reading{}, start)
	decisionBound := inst.Tuning().DecisionBound
	tr := newMultiTrace(sc, inst, cfg, start, facts)
	res := Result{Start: start, Delivered: map[scenario.FaultKind]int{}}
	var seen core.Ledger
	stop := s.Meter(MeterEvery, func(r site.Reading) {
		lp.Measured()
		now := c.Now()
		k := Tick{At: now, SurplusW: solarW(now) - houseW(now)}
		for _, name := range names {
			reasonsMu.Lock()
			k.Loads = append(k.Loads, LoadTick{DrawW: sims[name].DrawW(now), Available: sims[name].Report().Available, Reason: reasons[name]})
			reasonsMu.Unlock()
		}
		tr.Ticks = append(tr.Ticks, k)
		if observe != nil {
			l := lp.Ledger()
			var cmdW float64
			if sent := commandsOf(sims["car"]); len(sent) > 0 {
				cmdW = sent[len(sent)-1].W
			}
			observe(Observation{Before: seen, After: l, Grid: s.Grid(), Battery: s.Battery(), CommandW: cmdW, Config: cfg, DecisionBound: decisionBound})
			seen = l
		}
	})
	lp.Start()
	c.Advance(to - from)
	stop()
	res.End = c.Now()
	res.Ledger = lp.Ledger()
	lp.Stop()
	res.Decisions = int(n.Load())
	tr.End = res.End
	for _, name := range names {
		tr.Commands[name] = commandsOf(sims[name])
	}
	tr.Deadlines = append(tr.Deadlines, deadlineOutcomes(dir, names)...)
	settleTrace(tr)
	res.Multi = tr
	return res, nil
}

// settleTrace rounds the recorded draws and states the stops the run excuses.
func settleTrace(tr *MultiTrace) {
	for i := range tr.Ticks {
		for j := range tr.Ticks[i].Loads {
			tr.Ticks[i].Loads[j].DrawW = math.Round(tr.Ticks[i].Loads[j].DrawW*10) / 10
		}
	}
	// A stop is excused only by what the run itself injected: a device fault or
	// the site's import over its configured limit, never a measurement fault.
	// This run injects neither.
	excused := ExcusedStops(nil, nil)
	for i := range tr.Loads {
		tr.Loads[i].ExcusedStops = excused
	}
}

// multiText is the simulated installation's configuration text: the standing
// policy, the loads and the given tuning values.
func multiText(sc scenario.Scenario, tuning map[string]string) (string, error) {
	text := strings.Replace(installation, "state_dir:", multiPolicy(sc)+"state_dir:", 1) + multiLoads(sc)
	if len(tuning) == 0 {
		return text, nil
	}
	keys := make([]string, 0, len(tuning))
	for k := range tuning {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.ContainsFunc(k+tuning[k], unicode.IsControl) {
			return "", fmt.Errorf("tuning value %q: control characters are not allowed", k)
		}
	}
	text += "tuning:\n"
	for _, k := range keys {
		text += "  " + k + ": " + tuning[k] + "\n"
	}
	return text, nil
}

// multiFacts is the run's load names, each load's visits and each load's
// facts, the car first.
func multiFacts(sc scenario.Scenario) ([]string, map[string][]scenario.Visit, []LoadFacts) {
	names := []string{"car"}
	visits := map[string][]scenario.Visit{"car": sc.Visits}
	facts := []LoadFacts{{Name: "car", Kind: scenario.Continuous, FloorW: chargerFloorW, MaxW: chargerMaxW}}
	for _, l := range sc.Loads {
		names = append(names, l.Name)
		visits[l.Name] = l.Visits
		f := LoadFacts{Name: l.Name, Kind: l.Kind, FloorW: chargerFloorW, MaxW: chargerMaxW}
		if l.Kind == scenario.OnOff {
			f.FloorW, f.MaxW = float64(l.OnW), float64(l.OnW)
			f.MinOn, f.MinOff = time.Duration(l.MinOnS)*time.Second, time.Duration(l.MinOffS)*time.Second
			f.MaxStops, f.StopPeriod = l.MaxStops, time.Duration(l.StopPeriodS)*time.Second
		}
		facts = append(facts, f)
	}
	return names, visits, facts
}

// scheduleVisits plugs and unplugs each load at its visits' times; a visit
// already over at the start is skipped.
func scheduleVisits(c *simsite.Virtual, sims map[string]*loadtest.Simulated, visits map[string][]scenario.Visit, start time.Time, at func(int) time.Time) {
	for name, vs := range visits {
		m := sims[name]
		for _, v := range vs {
			if !at(v.DepartS).After(start) {
				continue
			}
			if arrive := at(v.ArriveS).Sub(start); arrive > 0 {
				c.AfterFunc(arrive, func() { m.Plug(true) })
			} else {
				m.Plug(true)
			}
			c.AfterFunc(at(v.DepartS).Sub(start), func() { m.Plug(false) })
		}
	}
}

// newMultiTrace is the trace a run fills: its loads' facts with the installed
// protections, the allowances the verdict judges by, and the ranked demands.
func newMultiTrace(sc scenario.Scenario, inst *config.Installation, cfg core.Config, start time.Time, facts []LoadFacts) *MultiTrace {
	tr := &MultiTrace{ID: sc.ID(), Loads: facts, Start: start, Interval: MeterEvery, Commands: map[string][]Command{},
		// REQ-GIVE-WAY-001 and REQ-START-SUSTAINED-001: the lower load gives way
		// after the start time, and the higher load then starts after its own.
		Allow: 2*inst.Tuning().StartTime + 2*(cfg.Control.ResponseTime+MeterEvery), ExportMarginW: inst.Tuning().ExportMarginW}
	var maxConfirm time.Duration
	for i := range tr.Loads {
		tr.Loads[i].MinOffHold = inst.Tuning().MinOffHold
		for _, il := range inst.Loads() {
			if il.Name == tr.Loads[i].Name {
				tr.Loads[i].FailSafeConfirm = il.FailSafeConfirmTime
			}
		}
		maxConfirm = max(maxConfirm, tr.Loads[i].FailSafeConfirm)
	}
	tr.WaitFloor = 2 * (tr.Allow + maxConfirm)
	rank := 0
	for i, d := range sc.Demands {
		if i == 0 || d.Weight == 0 || sc.Demands[i-1].Weight == 0 {
			rank++
		}
		tr.Demands = append(tr.Demands, DemandFacts{Demand: d, Rank: rank})
	}
	return tr
}

// deadlineOutcomes reads the deadline records the run persisted: each open
// urgent occurrence and each recorded one.
func deadlineOutcomes(dir string, names []string) []DeadlineOutcome {
	f, err := state.Read(dir)
	if err != nil {
		return nil
	}
	var books map[string]deadline.Book
	if ok, err := f.Get(loop.DeadlinesSection, &books); !ok || err != nil {
		return nil
	}
	var out []DeadlineOutcome
	for _, name := range names {
		for key, p := range books[name].Pending {
			if !p.UrgentAt.IsZero() && !p.Done {
				out = append(out, DeadlineOutcome{Load: name, Demand: key, Deadline: p.Deadline, UrgentAt: p.UrgentAt, Open: true})
			}
		}
		for _, r := range books[name].Records {
			out = append(out, DeadlineOutcome{Load: name, Demand: r.Name, Deadline: r.Deadline, Met: r.Met,
				ReachedAt: r.ReachedAt, UrgentAt: r.UrgentAt, EndedAt: r.EndedAt, ShortfallWh: r.ShortfallWh, Words: r.Words})
		}
	}
	return out
}

// ExcusedStops are the moments a stop is required: when a device reported a
// fault and when the site's import exceeded its configured limit, in order
// (OBL-SAFETY-001.C13). A fault in the meter's data is never among them.
func ExcusedStops(deviceFaults, importOverLimit []time.Time) []time.Time {
	out := append(append([]time.Time(nil), deviceFaults...), importOverLimit...)
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

// commandsOf is the commands a simulated load received that set its level or
// switched it, with when.
func commandsOf(m *loadtest.Simulated) []Command {
	var out []Command
	for _, d := range m.Sent() {
		if d.Cmd.Kind == load.Level || d.Cmd.Kind == load.OnOff {
			out = append(out, Command{At: d.At, W: d.Cmd.W})
		}
	}
	return out
}
