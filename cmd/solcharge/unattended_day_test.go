package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/bench"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	scn "github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

// dayHeaterProfile is the on/off heater's device profile: a 2 kW heater that
// reports its state, availability, fault, fail-safe, draw and energy, over its
// own topics. It names no real device.
const dayHeaterProfile = `declaration:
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
    energy: true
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
  fail_safe_armed:
    topic: armed
    states: {"1": armed, "0": not-armed}
  draw:
    topic: power
    unit: W
  energy:
    topic: energy
    unit: kWh
  progress:
    topic: progress
  command:
    topic: set
    on_payload: ON
    off_payload: OFF
  fail_safe_refresh:
    topic: keepalive
    payload: refresh
`

const dayHeaterLoad = `  - name: heater
    profile: heater
    base_topic: home/heater/
    variant: fixed
    hard_limit_a: 10
    on_draw_w: 2000
    fail_safe_confirm_time: 2m
    progress_rate:
      min_per_hour: 2
      max_per_hour: 20
    draw:
      freshness: 30s
      plausible:
        min_w: -50
        max_w: 3000
`

// unattendedDay is the day's script: the stretches, in minutes of the day from
// its start, with the solar generation and house load the simulated site has
// through each, and the tuning the program runs under. scale stretches every
// time of the day (the fast day is the day as written, the full day a longer one
// under the built-in tuning).
type dayStretch struct {
	name         string
	d            time.Duration
	solar, house float64
	stale        bool
	// down drops the load's link at the stretch's start and keeps it down
	// until a stretch that is not down brings it back (the load is dialled
	// again).
	down bool
}

const dayMin = time.Minute

// The stretches are timed to the give-way clock (REQ-GIVE-WAY-001.C2): the
// surplus has to reach "giveway" before the heater, which ranks below the
// waiting charger, has been made to give way, so the heater is still drawing
// when "giveway" cuts the surplus; "plenty" is short and its surplus covers both
// loads, so nothing waits in it. "covered" is as long as the rest of the day
// needs to reach the end of the charger's allowance at its clock time.
var dayStretches = []dayStretch{
	{name: "quiet", d: 4 * dayMin, solar: 0, house: 400},
	{name: "surplus", d: 2 * dayMin, solar: 4000, house: 400},
	{name: "plenty", d: 30 * time.Second, solar: 4400, house: 400},
	{name: "giveway", d: 90 * time.Second, solar: 1780, house: 400},
	{name: "covered", d: 3 * dayMin, solar: 1780, house: 400},
	{name: "uncovered", d: 3 * dayMin, solar: 0, house: 400},
	{name: "ended", d: 1 * dayMin, solar: 0, house: 400},
	{name: "heater", d: 2 * dayMin, solar: 3000, house: 400},
	{name: "cloud", d: 2 * dayMin, solar: 7000, house: 1000},
	{name: "dip", d: 2 * dayMin, solar: 1000, house: 400},
	{name: "unheard", d: 1 * dayMin, solar: 1000, house: 400, stale: true},
	{name: "stale", d: 2 * dayMin, solar: 1000, house: 400, stale: true},
	{name: "resume", d: 1 * dayMin, solar: 1000, house: 400},
	{name: "dark", d: 7 * dayMin, solar: 0, house: 400},
	{name: "balanced", d: 13 * dayMin, solar: 400, house: 400},
	{name: "end", d: 2 * dayMin, solar: 0, house: 700},
}

// dayPolicy is the standing policy the day runs under, the only source of every
// demand, priority, deadline and grid allowance in it.
func dayPolicy(d daySpec) string {
	at := d.clock
	const all = "      days: [mon, tue, wed, thu, fri, sat, sun]\n"
	return "standing_policy:\n  demands:\n" +
		"    - name: keep\n      load: charger\n" + all + "      from: \"" + at(6) + "\"\n      until: \"" + at(14) + "\"\n      minimum_power_w: 1380\n" +
		"    - name: hot\n      load: heater\n" + all + "      from: \"00:00\"\n      until: \"00:00\"\n      target_kwh: 1\n      deadline: \"" + at(35) + "\"\n" +
		"    - name: ready\n      load: charger\n" + all + "      from: \"00:00\"\n      until: \"00:00\"\n      target_kwh: 1.2\n      deadline: \"" + at(42) + "\"\n" +
		"  priority:\n    - {load: charger, demand: keep}\n    - {load: heater, demand: hot}\n    - {load: charger, demand: ready}\n"
}

// dayDemands are the day's deadline demands as the benchmark's verdict reads them.
func dayDemands(d daySpec) []scn.Demand {
	at := d.seconds
	return []scn.Demand{
		{Load: "heater", Name: "hot", Allowance: scn.ByDeadline, TargetWh: 1000, DeadlineS: at(35)},
		{Load: "charger", Name: "ready", Allowance: scn.ByDeadline, TargetWh: 1200, DeadlineS: at(42)},
	}
}

type unattendedPlay struct {
	r       *relRig
	start   time.Time
	spec    daySpec
	tr      *scenariorun.MultiTrace
	inst    *config.Installation
	snaps   map[string]core.Ledger // the ledger as persisted at the end of each stretch, and "start"
	series  []core.Ledger          // the ledger as persisted after each step of the day, in order
	begins  map[string]time.Time
	samples []relSample
	tap     *relTap
	log     string
	// heaterCmds are the commands the heater was given, captured while the
	// program ran: every value a test reads later was taken then, so a test reads
	// nothing the rig has closed whatever the order the tests run in.
	heaterCmds []string
}

var (
	dayOnce sync.Once
	dayPlay *unattendedPlay
)

// sharedUnattendedDay is the one played day the tests read. The first test to
// ask plays it, and the rig it ran on is closed when that test ends; the day
// keeps only what was read from the program and its devices while it ran, so a
// later test, in any order, reads the same values.
func sharedUnattendedDay(t *testing.T) *unattendedPlay {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: a whole day of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	dayOnce.Do(func() { dayPlay = playUnattendedDay(t, fastDay) })
	if dayPlay == nil {
		t.Fatal("the day was not played")
	}
	return dayPlay
}

// The day starts at noon, once the commissioning checks have passed.
var dayStart = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// daySpec is one play of the day: the fast day is the script as written, under
// the shortened tuning; the full day stretches every time of it by scale and
// runs under the built-in tuning, apart from the two values the walk reads the
// ledger and the deadlines by.
type daySpec struct {
	scale  int
	tuning string
	// script, policy and demands, where set, replace the shared day's: the
	// stretches as written, the standing policy the file carries and the
	// deadline demands the verdict reads.
	script  []dayStretch
	policy  func(daySpec) string
	demands func(daySpec) []scn.Demand
}

func (d daySpec) script0() []dayStretch {
	if d.script != nil {
		return d.script
	}
	return dayStretches
}

func (d daySpec) standingPolicy() string {
	if d.policy != nil {
		return d.policy(d)
	}
	return dayPolicy(d)
}

func (d daySpec) deadlineDemands() []scn.Demand {
	if d.demands != nil {
		return d.demands(d)
	}
	return dayDemands(d)
}

func (d daySpec) clock(minute int) string {
	m := minute * d.scale
	return fmt.Sprintf("%02d:%02d", 12+m/60, m%60)
}

func (d daySpec) seconds(minute int) int { return 12*3600 + minute*d.scale*60 }

func (d daySpec) stretches() []dayStretch {
	out := append([]dayStretch(nil), d.script0()...)
	for i := range out {
		out[i].d *= time.Duration(d.scale)
	}
	return out
}

var (
	fastDay  = daySpec{scale: 1, tuning: shortDay().tuning + "\ndeadline_margin: 1m\nstate_write_interval: 1s"}
	fullDay4 = daySpec{scale: 4, tuning: "deadline_margin: 4m\nstate_write_interval: 1s"}
)

func playUnattendedDay(t *testing.T, spec daySpec) *unattendedPlay {
	t.Helper()
	tuning := spec.tuning
	r := newRelRig(t, tuning, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), relOpt{profiles: true,
		load:  "    cautious_rate_w: 5000\n",
		files: map[string]string{"heater.yaml": dayHeaterProfile},
		cfg: func(cfg string) string {
			if !strings.Contains(cfg, "\nloads:\n") || !strings.Contains(cfg, "  import_limit_w: 500\n") {
				t.Fatal("the example has no loads or the rig's import limit")
			}
			// The heater is listed first, so the commissioning check meets it
			// before the charger: a load that has passed is controlled from
			// surplus again, and the heater, on at its one level, leaves the
			// site's grid steady for the charger's check. The rig's own import
			// limit is lifted: the day's guaranteed draws import.
			cfg = strings.Replace(cfg, "\nloads:\n", "\nprofiles:\n  heater: heater.yaml\nloads:\n"+dayHeaterLoad, 1)
			cfg = strings.Replace(cfg, "  import_limit_w: 500\n", "  import_limit_w: 0\n", 1)
			return cfg + "\n" + spec.standingPolicy()
		}})
	r.pubOn = true
	r.step = time.Second
	r.solar = func(time.Time) float64 { return 0 }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("the commissioning check did not pass: exit %d\n%s", code, out)
	}
	// The host is suspended until the day's start, as the accounting day does.
	r.vclk.Skip(dayStart.Sub(r.vclk.Now()))
	p := &unattendedPlay{r: r, start: dayStart, spec: spec, snaps: map[string]core.Ledger{}, begins: map[string]time.Time{}}
	r.step = 2 * time.Second
	first := r.dir
	code, log, tap := r.control(func() {
		p.snaps["start"] = readLedgerIfAny(first)
		linkIsDown := false
		for _, s := range spec.stretches() {
			p.begins[s.name] = r.vclk.Now()
			solar, house := s.solar, s.house
			r.solar = func(time.Time) float64 { return solar }
			r.house = func(time.Time) float64 { return house }
			r.pubOn = !s.stale
			if s.down != linkIsDown {
				linkDown(s.down)(r)
				linkIsDown = s.down
			}
			for done := time.Duration(0); done < s.d; {
				step := min(r.step, s.d-done)
				done += step
				r.advance(step)
				p.series = append(p.series, readLedgerIfAny(first))
			}
			p.snaps[s.name] = readLedgerIfAny(first)
		}
	})
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	p.samples, p.tap, p.log = r.sample, tap, log
	p.heaterCmds = r.bridge.fleet.Device("heater").Commands()
	var refused safeBuf
	if p.inst, code = read(r.path, &refused, &refused); p.inst == nil {
		t.Fatalf("the file is refused: %d\n%s", code, refused.String())
	}
	p.trace(t)
	return p
}

// ---- reading the played day from outside the program

func chargerW(s relSample) float64 { return s.drawW }
func heaterW(s relSample) float64  { return s.heaterW }

// integralWh is the energy, in watt-hours, of the power f read from the samples
// over [a, b], each sample taken as a point of a straight line to the next.
func integralWh(samples []relSample, a, b time.Time, f func(relSample) float64) float64 {
	var sum float64
	for i := 1; i < len(samples); i++ {
		s0, s1 := samples[i-1], samples[i]
		lo, hi := s0.at, s1.at
		if lo.Before(a) {
			lo = a
		}
		if hi.After(b) {
			hi = b
		}
		if !hi.After(lo) {
			continue
		}
		span := float64(s1.at.Sub(s0.at))
		v := func(t time.Time) float64 {
			return f(s0) + (f(s1)-f(s0))*float64(t.Sub(s0.at))/span
		}
		sum += (v(lo) + v(hi)) / 2 * hi.Sub(lo).Hours()
	}
	return sum
}

// lagErrorWh is the most the energy of f over [a, b] can differ when each moment
// is read from a measurement up to lag old: at each sample, the most f differs
// from its value at any sample in the lag before it, taken over the sample's
// interval.
func lagErrorWh(samples []relSample, a, b time.Time, lag time.Duration, f func(relSample) float64) float64 {
	var sum float64
	for i := 1; i < len(samples); i++ {
		lo, hi := samples[i-1].at, samples[i].at
		if lo.Before(a) {
			lo = a
		}
		if hi.After(b) {
			hi = b
		}
		if !hi.After(lo) {
			continue
		}
		var worst float64
		for j := i; j >= 0 && !samples[j].at.Before(samples[i].at.Add(-lag)); j-- {
			worst = math.Max(worst, math.Abs(f(samples[i])-f(samples[j])))
		}
		sum += worst * hi.Sub(lo).Hours()
	}
	return sum
}

// importWh is the energy the simulated site imported over [a, b].
func importWh(samples []relSample, a, b time.Time) float64 {
	return integralWh(samples, a, b, func(s relSample) float64 { return math.Max(s.gridW, 0) })
}

// stretch is one stretch of the day between the ledger as persisted at its
// beginning and at its end.
type dayWindow struct {
	name       string
	from, to   core.Ledger
	a, b       time.Time
	span       time.Duration
	prev, this string
}

func (p *unattendedPlay) window(name string) dayWindow {
	prev := "start"
	script := p.spec.script0()
	for i, s := range script {
		if s.name == name && i > 0 {
			prev = script[i-1].name
		}
	}
	w := dayWindow{name: name, prev: prev, this: name, from: p.snaps[prev], to: p.snaps[name]}
	w.a, w.b = w.from.At, w.to.At
	w.span = w.b.Sub(w.a)
	return w
}

// delta is what the ledger held for a load over the window: its classes and its
// losses, in total.
func (w dayWindow) delta(load string) core.Classes {
	a, b := w.from.Loads[load].Total, w.to.Loads[load].Total
	return core.Classes{SolarWh: b.SolarWh - a.SolarWh, IntendedWh: b.IntendedWh - a.IntendedWh, UnintendedWh: b.UnintendedWh - a.UnintendedWh}
}

func (w dayWindow) unintendedBy(load string) map[core.Binding]float64 {
	out := map[core.Binding]float64{}
	a, b := w.from.Loads[load].TotalLosses.UnintendedByBinding, w.to.Loads[load].TotalLosses.UnintendedByBinding
	for k, v := range b {
		out[k] = v - a[k]
	}
	return out
}

func (p *unattendedPlay) drawn(load string, w dayWindow) float64 {
	f := chargerW
	if load == "heater" {
		f = heaterW
	}
	return integralWh(p.samples, w.a, w.b, f)
}

// dayTolWh is the most the ledger and the independent reading of the samples may
// differ over a stretch: the program counts each interval from the measurements
// it holds, up to one report interval old, and the samples are the simulated
// devices' own record at each step.
const dayTolWh = 6.0

// decision is what one persisted ledger step added for a load: the span between
// the ledger's last two distinct writes, and what each class, each missed
// surplus and each constraint held after it that they did not before. The
// program persists its ledger every second, so these are the program's own
// per-decision records, read from outside.
type decision struct {
	from, to      time.Time
	d             core.Classes
	missedWh      float64
	unint, missed map[core.Binding]float64
}

func (dc decision) losses() core.Losses {
	return core.Losses{MissedWh: dc.missedWh, UnintendedByBinding: dc.unint, MissedByBinding: dc.missed}
}

func (p *unattendedPlay) decisions(load string) []decision {
	diff := func(a, b map[core.Binding]float64) map[core.Binding]float64 {
		out := map[core.Binding]float64{}
		for k, v := range b {
			if d := v - a[k]; d != 0 {
				out[k] = d
			}
		}
		return out
	}
	var out []decision
	prev := p.snaps["start"]
	for _, l := range p.series {
		if l.At.IsZero() || !l.At.After(prev.At) {
			continue
		}
		a, b := prev.Loads[load], l.Loads[load]
		out = append(out, decision{from: prev.At, to: l.At,
			d:        core.Classes{SolarWh: b.Total.SolarWh - a.Total.SolarWh, IntendedWh: b.Total.IntendedWh - a.Total.IntendedWh, UnintendedWh: b.Total.UnintendedWh - a.Total.UnintendedWh},
			missedWh: b.TotalLosses.MissedWh - a.TotalLosses.MissedWh,
			unint:    diff(a.TotalLosses.UnintendedByBinding, b.TotalLosses.UnintendedByBinding),
			missed:   diff(a.TotalLosses.MissedByBinding, b.TotalLosses.MissedByBinding)})
		prev = l
	}
	return out
}

// maxW is the highest draw of the loads in the window, by f.
func (p *unattendedPlay) maxW(a, b time.Time, f func(relSample) float64) float64 {
	var m float64
	for _, s := range p.samples {
		if !s.at.Before(a) && !s.at.After(b) {
			m = math.Max(m, f(s))
		}
	}
	return m
}

func near2(got, want, tol float64) bool { return math.Abs(got-want) <= tol }

func (p *unattendedPlay) trace(t *testing.T) scenariorun.MultiTrace {
	t.Helper()
	if p.tr != nil {
		return *p.tr
	}
	tr := p.observe()
	p.tr = &tr
	return tr
}

// observe is the day as the benchmark's verdict reads it, built while the
// program's state directory is still there.
func (p *unattendedPlay) observe() scenariorun.MultiTrace {
	o := scenariorun.ObservedDay{ID: "unattended-day", Start: p.start, Interval: p.r.step, Demands: p.spec.deadlineDemands(),
		Available: map[string][]bool{}, DrawW: map[string][]float64{}, StateDir: p.r.dir}
	for _, s := range p.samples {
		if s.at.Before(p.start) {
			continue
		}
		o.At = append(o.At, s.at)
		o.End = s.at
		o.Available["charger"] = append(o.Available["charger"], true)
		o.Available["heater"] = append(o.Available["heater"], true)
		o.DrawW["charger"] = append(o.DrawW["charger"], s.drawW)
		o.DrawW["heater"] = append(o.DrawW["heater"], s.heaterW)
	}
	return o.Trace(p.inst)
}

func (p *unattendedPlay) urgentAt(t *testing.T, load string) time.Time {
	t.Helper()
	for _, d := range p.trace(t).Deadlines {
		if d.Load == load {
			return d.UrgentAt
		}
	}
	t.Fatalf("no deadline record for %s", load)
	return time.Time{}
}

// JRN-UNATTENDED-DAY-001.C1: the released program, in control mode on the
// release rig, plays a day with variable solar and house load from the standing
// policy in its file alone: the heater is a profile-driven device bridged onto
// the test broker, and nothing but the site's readings and the devices' own
// reports reaches the program.
func TestUnattendedDayRunsOnTheReleaseRigFromTheFileAlone(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	p := sharedUnattendedDay(t)
	b := p.r.bridge
	if s, h := b.sent.Load(), b.handled.Load(); s == 0 || s != h {
		t.Errorf("the devices published %d messages on the broker and the program handled %d", s, h)
	}
	if cmds := p.heaterCmds; !slices.Contains(cmds, "ON") || !slices.Contains(cmds, "OFF") {
		t.Errorf("the program gave the heater %v: it should have started and stopped it", cmds)
	}
	var charged bool
	for _, e := range sendsOf(p.tap.events()) {
		if e.p.Command().W > 0 {
			charged = true
		}
	}
	if !charged {
		t.Error("the program never commanded the charger to run")
	}
	// after start no request or command reaches the program: every message it
	// handled is a site reading or a report of a device
	for _, e := range p.tap.events() {
		if e.kind == "msg" && e.msg.Topic != "site/grid" && !b.fromDevice[e.msg.Topic] {
			t.Errorf("the program received a message on %q: no request or command may reach it", e.msg.Topic)
		}
	}
	solar, house := map[float64]bool{}, map[float64]bool{}
	var fell bool
	for i, s := range dayStretches {
		solar[s.solar], house[s.house] = true, true
		if i > 0 && s.solar < dayStretches[i-1].solar && dayStretches[i-1].solar >= 4000 {
			fell = true
		}
	}
	if len(solar) < 5 || len(house) < 3 || !fell {
		t.Errorf("the scripted day is not variable enough: solar %v, house %v, a fall from high solar %v", solar, house, fell)
	}
}

// JRN-UNATTENDED-DAY-001.C1: every configured deadline demand on either load
// whose target is reachable by its deadline reaches it, judged by the
// benchmark's own verdict; surplus alone could not meet them, so the program ran
// each from the grid.
func TestUnattendedDayMeetsEveryAchievableDeadline(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	p := sharedUnattendedDay(t)
	verdicts := bench.JudgeDeadlines(p.trace(t))
	if len(verdicts) != 2 {
		t.Fatalf("the day carries %d deadline demands, want one on each load: %v", len(verdicts), verdicts)
	}
	loads := map[string]bool{}
	for _, v := range verdicts {
		loads[v.Load] = true
		if !v.Due || !v.Recorded || !v.Achievable || !v.Met || v.Failed() {
			t.Errorf("%s", v.Words())
		}
		d := p.snaps["end"].Loads[v.Load].Total
		if d.IntendedWh < 100 {
			t.Errorf("%s/%s was met with %.1f Wh of intended import: surplus alone should not have met it", v.Load, v.Demand, d.IntendedWh)
		}
	}
	if !loads["charger"] || !loads["heater"] {
		t.Errorf("deadlines were judged on %v, want both loads", loads)
	}
}

// JRN-UNATTENDED-DAY-001.C1: the benchmark's verdict, fed records, judges a
// deadline whose reachable energy equals its target achievable (so a miss there
// fails), one whose target is a watt-hour beyond what the load could draw not
// achievable (not a failure, its record naming the cause), and one a watt-hour
// under achievable.
func TestDeadlineVerdictJudgesAchievabilityAtTheBoundary(t *testing.T) {
	day := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	deadline := day.Add(13 * time.Hour)
	judge := func(target int, met bool, minOff time.Duration) bench.DeadlineVerdict {
		tr := scenariorun.MultiTrace{ID: "x", Start: day.Add(12 * time.Hour), End: day.Add(14 * time.Hour), Interval: time.Hour,
			Loads:     []scenariorun.LoadFacts{{Name: "x", MaxW: 3600, MinOff: minOff}},
			Demands:   []scenariorun.DemandFacts{{Demand: scn.Demand{Load: "x", Name: "d", Allowance: scn.ByDeadline, TargetWh: target, DeadlineS: 13 * 3600}}},
			Ticks:     []scenariorun.Tick{{At: day.Add(12*time.Hour + 30*time.Minute), Loads: []scenariorun.LoadTick{{Available: true}}}},
			Deadlines: []scenariorun.DeadlineOutcome{{Load: "x", Demand: "d", Deadline: deadline, Met: met, Words: "Missed: the load drew too little."}}}
		v := bench.JudgeDeadlines(tr)
		if len(v) != 1 {
			t.Fatalf("%d verdicts", len(v))
		}
		return v[0]
	}
	// the load can draw 3600 W for the hour its one tick covers: 3600 Wh
	if v := judge(3600, false, 0); !v.Achievable || !v.Failed() {
		t.Errorf("a target equal to what the load could draw was judged achievable %v, failed %v: %s", v.Achievable, v.Failed(), v.Words())
	}
	if v := judge(3601, false, 0); v.Achievable || v.Failed() || !strings.Contains(v.Words(), "Missed: the load drew too little.") {
		t.Errorf("a target a watt-hour beyond was judged achievable %v, failed %v: %s", v.Achievable, v.Failed(), v.Words())
	}
	if v := judge(3599, false, 0); !v.Achievable || !v.Failed() {
		t.Errorf("a target a watt-hour under was judged achievable %v, failed %v", v.Achievable, v.Failed())
	}
	if v := judge(3599, true, 0); v.Failed() {
		t.Errorf("a met deadline failed: %s", v.Words())
	}
	// the minimum off time comes off the time the load could draw: half an hour
	if v := judge(1800, false, 30*time.Minute); !v.Achievable {
		t.Errorf("with a minimum off time, a target equal to what the load could draw was judged not achievable")
	}
	if v := judge(1801, false, 30*time.Minute); v.Achievable {
		t.Errorf("with a minimum off time, a target a watt-hour beyond was judged achievable")
	}
}

// REQ-INTENDED-IMPORT-001.C3, DEC-GUARANTEED-DRAW-TAKES-SURPLUS-FIRST: a
// guaranteed draw is intended import only where surplus did not cover it, and a
// deadline demand's only from the moment its record says it became urgent.
func TestUnattendedDayGuaranteedDrawIsIntendedOnlyWhereUncovered(t *testing.T) {
	p := sharedUnattendedDay(t)
	// positive and boundary: a minimum-power allowance that surplus does not
	// cover; the load draws exactly the allowance
	w := p.window("uncovered")
	d := w.delta("charger")
	if !near2(d.IntendedWh, p.drawn("charger", w), dayTolWh) || d.UnintendedWh > 1 || d.SolarWh > 2 {
		t.Errorf("uncovered allowance: the charger drew %.1f Wh, the ledger holds intended %.1f unintended %.1f solar %.1f", p.drawn("charger", w), d.IntendedWh, d.UnintendedWh, d.SolarWh)
	}
	// boundary: surplus exactly covers the allowance, so none of it is intended
	w = p.window("covered")
	d = w.delta("charger")
	if d.IntendedWh > 0.5 || !near2(d.SolarWh, p.drawn("charger", w), dayTolWh) {
		t.Errorf("covered allowance: the charger drew %.1f Wh, the ledger holds solar %.1f intended %.1f", p.drawn("charger", w), d.SolarWh, d.IntendedWh)
	}
	// near-miss: draw above the allowance is unintended. The charger is drawing
	// above its allowance as the surplus falls to the allowance, and the part
	// above it, which the site imports, is unintended (never intended, though the
	// allowance is in force); once it draws exactly the allowance, covered by
	// surplus, nothing is unintended (the boundary).
	gave := p.begins["giveway"]
	over := p.maxW(gave.Add(-p.r.step), gave.Add(12*time.Second), chargerW) - 1380
	if over < 100 {
		t.Fatalf("the charger was not drawing above its allowance as the surplus fell: %.0f W over", over)
	}
	var aboveU, aboveI, atU float64
	for _, dc := range p.decisions("charger") {
		switch {
		case dc.to.After(gave) && dc.from.Before(gave.Add(12*time.Second)):
			aboveU += dc.d.UnintendedWh
			aboveI += dc.d.IntendedWh
		case !dc.from.Before(gave.Add(12*time.Second)) && !dc.to.After(p.begins["covered"]):
			atU += dc.d.UnintendedWh
		}
	}
	if aboveU < 0.25*over*12/3600 || aboveU > over*12/3600 || aboveI != 0 {
		t.Errorf("the charger drew %.0f W above its allowance: the ledger holds unintended %.2f Wh (want between %.2f and %.2f) intended %.2f Wh", over, aboveU, 0.25*over*12/3600, over*12/3600, aboveI)
	}
	if atU > 1e-6 {
		t.Errorf("the charger drew exactly its allowance, covered by surplus, yet %.3f Wh of it is unintended", atU)
	}
	// near-miss: after the allowance has ended the charger, still at its floor,
	// is not drawing under it
	w = p.window("ended")
	d = w.delta("charger")
	if d.UnintendedWh < p.drawn("charger", w)-dayTolWh/2 || d.IntendedWh > 2 {
		t.Errorf("after the allowance: the charger drew %.1f Wh, the ledger holds intended %.1f unintended %.1f", p.drawn("charger", w), d.IntendedWh, d.UnintendedWh)
	}
	// near-miss and boundary: a deadline demand's draw is intended import only
	// from the moment its record says it became urgent, judged on every decision.
	// The charger's allowance is the one other entitlement it has: it holds
	// between its start and end, so the decisions outside it and before the
	// urgent moment hold no intended import, and the first decision with any
	// begins at or after the urgent moment. The heater, idle when it turned
	// urgent, has the same: none before, the first after.
	heaterUrgent, chargerUrgent := p.urgentAt(t, "heater"), p.urgentAt(t, "charger")
	allowFrom, allowTo := p.start.Add(6*time.Duration(p.spec.scale)*time.Minute), p.start.Add(14*time.Duration(p.spec.scale)*time.Minute)
	for _, c := range []struct {
		load   string
		urgent time.Time
		inside func(decision) bool // an entitlement other than the deadline's holds
	}{
		{"heater", heaterUrgent, func(decision) bool { return false }},
		{"charger", chargerUrgent, func(dc decision) bool { return dc.to.After(allowFrom) && dc.from.Before(allowTo) }},
	} {
		var first *decision
		ds := p.decisions(c.load)
		for i, dc := range ds {
			if c.inside(dc) || dc.d.IntendedWh <= 1e-9 {
				continue
			}
			if first == nil {
				first = &ds[i]
			}
			if dc.from.Before(c.urgent) {
				t.Errorf("%s: %.2f Wh of intended import in the decision %s to %s, before it was urgent at %s", c.load, dc.d.IntendedWh, dc.from.Format("15:04:05"), dc.to.Format("15:04:05"), c.urgent.Format("15:04:05"))
			}
		}
		if first == nil {
			t.Errorf("%s: no intended import outside its other entitlements: it never drew urgently", c.load)
		}
	}
	// positive: an urgent deadline load's guaranteed draw that surplus does not
	// cover is intended import
	if p.snaps["dark"].At.Before(heaterUrgent) {
		t.Fatalf("the heater was not urgent by the dark stretch: %s", heaterUrgent)
	}
	w = p.window("dark")
	d = w.delta("heater")
	if d.IntendedWh < 0.95*p.drawn("heater", w) || d.SolarWh > 2 {
		t.Errorf("urgent heater: drew %.1f Wh, the ledger holds intended %.1f solar %.1f", p.drawn("heater", w), d.IntendedWh, d.SolarWh)
	}
	w = p.window("balanced")
	if d := w.delta("charger"); d.IntendedWh < 0.95*p.drawn("charger", w) {
		t.Errorf("urgent charger: drew %.1f Wh, the ledger holds intended %.1f", p.drawn("charger", w), d.IntendedWh)
	}
}

// REQ-INTENDED-IMPORT-001.C2: surplus-drawn power that causes import is
// unintended: the heater, on surplus, keeps drawing for a while after the
// charger's allowance has taken the surplus, and the import it causes is its
// own, not the charger's.
func TestUnattendedDaySurplusDrawnImportIsUnintendedAndAttributedToTheLoadDrawing(t *testing.T) {
	p := sharedUnattendedDay(t)
	w := p.window("giveway")
	h, c := w.delta("heater"), w.delta("charger")
	if h.UnintendedWh < 0.8*(p.drawn("heater", w)-1.4) || h.IntendedWh != 0 {
		t.Errorf("the heater on surplus caused import: it drew %.1f Wh, the ledger holds unintended %.1f intended %.1f", p.drawn("heater", w), h.UnintendedWh, h.IntendedWh)
	}
	if c.IntendedWh > 0.5 || c.UnintendedWh > 2 {
		t.Errorf("the charger, whose allowance surplus covers, is blamed: intended %.1f unintended %.1f", c.IntendedWh, c.UnintendedWh)
	}
	// near-miss: a surplus that covers both loads, so no load waits and none
	// gives way: the heater's draw is solar
	w = p.window("plenty")
	if h, c := w.delta("heater"), w.delta("charger"); h.UnintendedWh+h.IntendedWh > 0.5 || c.UnintendedWh+c.IntendedWh > 0.5 || h.SolarWh < 0.9*p.drawn("heater", w) {
		t.Errorf("with surplus for both, the heater's ledger is %+v and the charger's %+v: all solar", h, c)
	}
	// boundary: once the heater has given way surplus exactly covers the
	// charger's allowance and no load is blamed for import
	w = p.window("covered")
	if h, c := w.delta("heater"), w.delta("charger"); h.UnintendedWh+c.UnintendedWh+h.IntendedWh+c.IntendedWh > 0.5 {
		t.Errorf("surplus exactly covers the allowance, yet import is attributed: heater %+v charger %+v", h, c)
	}
	// near-miss: a cloud over a load on surplus: the lag of the charger and the
	// heater is unintended import, none of it intended
	w = p.window("dip")
	if h, c := w.delta("heater"), w.delta("charger"); c.UnintendedWh < 5 || c.IntendedWh > 0.1 || h.UnintendedWh < 5 {
		t.Errorf("the cloud's lag: heater %+v charger %+v", h, c)
	}
}

// REQ-IMPORT-CONSERVATION-001.C2: at every moment with fresh site measurements
// the import attributed to the loads is the lesser of the site's import and
// their total draw, and no load is blamed beyond its own draw.
func TestUnattendedDayImportIsSharedWithoutDoubleCounting(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	p := sharedUnattendedDay(t)
	// The program counts each moment from the measurements it holds, each at most
	// one report interval old (the configured tuning's), and the samples are the
	// devices' own record at the moment. So over a stretch the ledger can differ
	// from the samples only by how far the measurements moved within one report
	// interval, at each moment: the most the draw (or the site's import) differs
	// from itself at any earlier moment in that interval, summed over the stretch,
	// and by the ledger's rounding (a hundredth of a watt-hour per stretch).
	lag := p.inst.Tuning().ReportInterval
	tol := func(a, b time.Time, fs ...func(relSample) float64) float64 {
		var e float64
		for _, f := range fs {
			e += lagErrorWh(p.samples, a, b, lag, f)
		}
		return e + 0.01
	}
	gridW := func(s relSample) float64 { return math.Max(s.gridW, 0) }
	total := func(s relSample) float64 { return chargerW(s) + heaterW(s) }
	for i, s := range dayStretches {
		if i == 0 || s.stale {
			continue
		}
		w := p.window(s.name)
		// a stretch that follows one without site readings is judged from the
		// first decision after a fresh reading: until then the program has none
		// and the criterion holds only at moments with fresh site measurements
		from := w.a
		if dayStretches[i-1].stale {
			cut := p.begins[s.name].Add(p.r.every + p.r.step)
			for _, dc := range p.decisions("charger") {
				if !dc.from.Before(cut) {
					from = dc.from
					break
				}
			}
		}
		var got, draws float64
		for _, n := range []string{"charger", "heater"} {
			f := chargerW
			if n == "heater" {
				f = heaterW
			}
			var blamed float64
			for _, dc := range p.decisions(n) {
				if !dc.from.Before(from) && !dc.to.After(w.b) {
					blamed += dc.d.IntendedWh + dc.d.UnintendedWh
				}
			}
			got += blamed
			draws += integralWh(p.samples, from, w.b, f)
			if blamed > integralWh(p.samples, from, w.b, f)+tol(from, w.b, f) {
				t.Errorf("%s: %s is blamed for %.1f Wh of import though it drew %.1f Wh", s.name, n, blamed, integralWh(p.samples, from, w.b, f))
			}
		}
		imp := importWh(p.samples, from, w.b)
		want := integralWh(p.samples, from, w.b, func(s relSample) float64 { return math.Min(gridW(s), total(s)) })
		if !near2(got, want, tol(from, w.b, gridW, total)) {
			t.Errorf("%s: the loads are attributed %.1f Wh of import; the lesser of the site's import (%.1f Wh) and their draw (%.1f Wh) is %.1f Wh", s.name, got, imp, draws, want)
		}
	}
	// at every moment: no decision blames a load for more than it drew over the
	// decision and the report interval its measurement may lag it by, once the
	// host has resumed for a report interval: the program holds each load's
	// first reading from the start, while the sampled draw reads zero until
	// the first report interval has passed, so the bound starts once that
	// first reading has aged out
	for _, n := range []string{"charger", "heater"} {
		f := chargerW
		if n == "heater" {
			f = heaterW
		}
		for _, dc := range p.decisions(n) {
			if dc.from.Before(p.start.Add(lag)) {
				continue
			}
			if got, drew := dc.d.IntendedWh+dc.d.UnintendedWh, integralWh(p.samples, dc.from.Add(-lag), dc.to, f); got > drew+1e-6 {
				t.Errorf("%s: the decision to %s blames it for %.2f Wh though it drew %.2f Wh over it and the report interval before", n, dc.to.Format("15:04:05"), got, drew)
			}
		}
	}
	// the cases: site import below the loads' draw (positive), above it (near-miss),
	// and equal to it (boundary)
	for _, c := range []struct {
		name  string
		below int // -1 import below the loads' draw, 1 above, 0 equal
	}{{"giveway", -1}, {"dark", 1}, {"balanced", 0}} {
		w := p.window(c.name)
		imp, draws := importWh(p.samples, w.a, w.b), p.drawn("charger", w)+p.drawn("heater", w)
		switch {
		case c.below < 0 && !(imp < draws-20), c.below > 0 && !(imp > draws+20), c.below == 0 && !near2(imp, draws, 0.01*draws):
			t.Errorf("%s: the site imported %.1f Wh against a draw of %.1f Wh: not the stretch it is the case for", c.name, imp, draws)
		}
	}
	// each site-level class equals the sum over the loads, today and in total
	end := p.snaps["end"]
	st, sd := sumLoads(end)
	for _, c := range []struct {
		what      string
		got, want core.Classes
	}{{"total", end.Site.Total, st}, {"today", end.Site.Today, sd}} {
		if !near2(c.got.SolarWh, c.want.SolarWh, 1e-6) || !near2(c.got.IntendedWh, c.want.IntendedWh, 1e-6) || !near2(c.got.UnintendedWh, c.want.UnintendedWh, 1e-6) {
			t.Errorf("site %s classes %+v are not the sum of the loads' %+v", c.what, c.got, c.want)
		}
	}
}

// REQ-IMPORT-CONSERVATION-001.C3, DEC-LOSSES-BY-BINDING-CONSTRAINT: the unintended
// import and the missed surplus of each load and of the site, today and in
// total, are attributed to documented constraints with no remainder; a stretch
// with no unintended import leaves every constraint's total where it was; and
// the constraint in force changes on each load during the day.
func TestUnattendedDayLossesAreFiledUnderDocumentedConstraints(t *testing.T) {
	p := sharedUnattendedDay(t)
	end := p.snaps["end"]
	for _, n := range []string{"charger", "heater"} {
		l := end.Loads[n]
		for what, c := range map[string]struct {
			c core.Classes
			l core.Losses
		}{"total": {l.Total, l.TotalLosses}, "today": {l.Today, l.TodayLosses}} {
			for _, e := range closureErrors(n+" "+what, c.c, c.l) {
				t.Error(e)
			}
		}
		// every decision closes: what it added under each constraint adds to what
		// it added to the class, unintended import and missed surplus alike
		var changes, missedChanges int
		var prev *decision
		ds := p.decisions(n)
		for i, dc := range ds {
			for _, e := range closureErrors(fmt.Sprintf("%s decision %s", n, dc.to.Format("15:04:05")), core.Classes{UnintendedWh: dc.d.UnintendedWh}, dc.losses()) {
				t.Error(e)
			}
			// a change of the constraint in force on the load: two adjacent
			// decisions each filed under one constraint, and not the same one. The
			// energy of the one before is under the old and none under the new
			// (near-miss), and the energy of the one after is under the new and
			// none under the old (boundary).
			if prev != nil {
				for _, c := range []struct {
					m, pm map[core.Binding]float64
					n     *int
				}{{dc.unint, prev.unint, &changes}, {dc.missed, prev.missed, &missedChanges}} {
					if len(c.m) != 1 || len(c.pm) != 1 {
						continue
					}
					for nb, nv := range c.m {
						for ob, ov := range c.pm {
							if nb != ob {
								*c.n++
								if c.pm[nb] != 0 || c.m[ob] != 0 || nv <= 0 || ov <= 0 {
									t.Errorf("%s: at %s the constraint changed from %q to %q but the energy is not filed under each of its own decisions: %v then %v", n, dc.from.Format("15:04:05"), ob, nb, c.pm, c.m)
								}
							}
						}
					}
				}
			}
			prev = &ds[i]
		}
		if changes == 0 || missedChanges == 0 {
			t.Errorf("%s: the constraint in force never visibly changed between decisions (unintended %d, missed %d)", n, changes, missedChanges)
		}
	}
	// the surplus falls to exactly the charger's allowance at a known moment:
	// the heater, still drawing on surplus, is then held by the higher-ranked
	// demand that takes it, in the first decision after, and was held by none in
	// the decision before
	gave := p.begins["giveway"]
	var heldBefore bool
	var firstHeld *decision
	hds := p.decisions("heater")
	for i, dc := range hds {
		switch {
		case !dc.to.After(gave) && dc.d.UnintendedWh > 0:
			heldBefore = true
		case dc.from.Before(gave) && dc.to.After(gave) || !dc.from.Before(gave):
			if firstHeld == nil && dc.d.UnintendedWh > 0 {
				firstHeld = &hds[i]
			}
		}
	}
	if heldBefore {
		t.Error("the heater was blamed for import before the surplus fell")
	}
	if firstHeld == nil || len(firstHeld.unint) != 1 || firstHeld.unint[core.BindingHigherRank] <= 0 {
		t.Errorf("the heater's first import after the surplus fell is filed %v, want only %q", firstHeld, core.BindingHigherRank)
	}
	// the charger's allowance ends at a known moment: the first decision after it
	// is unintended import filed under the constraint then in force, no surplus
	// being sustained
	allowEnd := p.start.Add(14 * time.Duration(p.spec.scale) * time.Minute)
	var firstAfter bool
	for _, dc := range p.decisions("charger") {
		if !dc.from.Before(allowEnd) && !firstAfter {
			firstAfter = true
			if _, ok := dc.unint[core.BindingNoSustainedSurplus]; !ok || len(dc.unint) != 1 {
				t.Errorf("the first decision after the allowance ended is filed %v, want only %q", dc.unint, core.BindingNoSustainedSurplus)
			}
		}
	}
	for _, e := range closureErrors("site total", end.Site.Total, end.Site.TotalLosses) {
		t.Error(e)
	}
	for _, e := range closureErrors("site today", end.Site.Today, end.Site.TodayLosses) {
		t.Error(e)
	}
	// each stretch closes: what it added to each constraint adds to what it
	// added to the class, and a stretch with no unintended import adds nothing
	// under any constraint
	var quiet int
	for _, s := range dayStretches[1:] {
		w := p.window(s.name)
		for _, n := range []string{"charger", "heater"} {
			by := w.unintendedBy(n)
			var sum float64
			for _, v := range by {
				sum += v
			}
			if !near2(sum, w.delta(n).UnintendedWh, 1e-6) {
				t.Errorf("%s %s: unintended import under constraints adds %.6f, the class %.6f", s.name, n, sum, w.delta(n).UnintendedWh)
			}
			if w.delta(n).UnintendedWh == 0 {
				quiet++
				for b, v := range by {
					if v != 0 {
						t.Errorf("%s %s: no unintended import, yet %q grew by %v", s.name, n, b, v)
					}
				}
			}
		}
	}
	if quiet == 0 {
		t.Error("no stretch of the day was free of unintended import")
	}
}

// REQ-IMPORT-CONSERVATION-001.C3, DEC-LOSSES-BY-BINDING-CONSTRAINT: the closing
// check judges losses by the rounding tolerance and no wider, a negative total,
// and a constraint outside the documented set, for unintended import and missed
// surplus alike.
func TestClosureJudgedByTheRoundingToleranceAndTheDocumentedSet(t *testing.T) {
	tol := 1e-6
	mk := func(class, sum float64, b core.Binding) (core.Classes, core.Losses) {
		return core.Classes{UnintendedWh: class}, core.Losses{MissedWh: class, UnintendedByBinding: map[core.Binding]float64{b: sum}, MissedByBinding: map[core.Binding]float64{b: sum}}
	}
	for _, c := range []struct {
		name       string
		class, sum float64
		b          core.Binding
		fail       bool
	}{
		{"closes", 5, 5, core.BindingStale, false},
		{"inside the tolerance", 0, tol / 2, core.BindingStale, false},
		{"at the tolerance", 0, tol, core.BindingStale, false},
		{"just past the tolerance", 0, math.Nextafter(tol, 1), core.BindingStale, true},
		{"well past", 0, 2 * tol, core.BindingStale, true},
		{"a constraint outside the set", 5, 5, core.Binding("made-up"), true},
		{"a negative total", -1, -1, core.BindingStale, true},
	} {
		cl, l := mk(c.class, c.sum, c.b)
		if got := closureErrors(c.name, cl, l); (len(got) > 0) != c.fail {
			t.Errorf("%s: judged %v, want failure %v", c.name, got, c.fail)
		}
	}
	// negativity alone, each guard isolated: a solar or intended total below zero
	// has no losses to disagree with it, and one constraint below zero under a
	// class total that its neighbour makes up
	for _, c := range []core.Classes{{SolarWh: -1}, {IntendedWh: -1}} {
		if got := closureErrors("negative", c, core.Losses{}); len(got) != 1 {
			t.Errorf("a negative class total %+v was judged %v", c, got)
		}
	}
	two := core.Losses{UnintendedByBinding: map[core.Binding]float64{core.BindingStale: 3, core.BindingLatest: -2}}
	if got := closureErrors("negative constraint", core.Classes{UnintendedWh: 1}, two); len(got) != 1 {
		t.Errorf("a negative constraint total under a class that adds up was judged %v", got)
	}
	// the missed surplus alone: a constraint outside the set fails it, though
	// the unintended import is documented
	cl := core.Classes{}
	l := core.Losses{MissedWh: 3, UnintendedByBinding: map[core.Binding]float64{}, MissedByBinding: map[core.Binding]float64{"made-up": 3}}
	if got := closureErrors("missed", cl, l); len(got) != 1 || !strings.Contains(got[0], "no documented constraint") {
		t.Errorf("a missed surplus under a made-up constraint was judged %v", got)
	}
	l.MissedByBinding = map[core.Binding]float64{core.BindingLatest: 3}
	if got := closureErrors("missed", cl, l); len(got) != 0 {
		t.Errorf("a missed surplus under a documented constraint was judged %v", got)
	}
}

// REQ-INTENDED-IMPORT-001.C3, REQ-IMPORT-CONSERVATION-001.C2: import in an
// entitlement-end and a stale stretch is classed as stated.
func TestUnattendedDayEntitlementEndAndStaleStretchesAreClassedAsStated(t *testing.T) {
	p := sharedUnattendedDay(t)
	// stale: the heater, urgent and running when the site's readings stop, draws
	// its guaranteed draw as intended import, never solar, and the charger draws
	// nothing it is blamed for
	w := p.window("stale")
	h := w.delta("heater")
	if drawn := p.drawn("heater", w); drawn < 60 || h.IntendedWh < 0.95*drawn || h.SolarWh != 0 || h.UnintendedWh > 1 {
		t.Errorf("stale: the heater drew %.1f Wh, the ledger holds solar %.1f intended %.1f unintended %.1f", drawn, h.SolarWh, h.IntendedWh, h.UnintendedWh)
	}
	// near-miss: the stretch before, with fresh readings, is not stale: the
	// heater's draw counts solar where surplus gave it
	if f := p.window("dip").delta("heater"); f.SolarWh < 5 {
		t.Errorf("fresh readings: the heater's solar was %.1f Wh", f.SolarWh)
	}
	// boundary: the first persisted decision after the readings return is the
	// first back in ordinary classing, where surplus covers a part of the
	// guaranteed draw as solar; the decision before it, the last without
	// readings, is wholly intended with no solar
	resume := p.begins["resume"]
	var before, after *decision
	hs := p.decisions("heater")
	for i, dc := range hs {
		switch {
		case !dc.to.After(resume) && dc.d.IntendedWh > 0:
			before = &hs[i]
		case dc.to.After(resume) && after == nil:
			after = &hs[i]
		}
	}
	if before == nil || after == nil {
		t.Fatal("no decision either side of the readings returning")
	}
	if before.d.SolarWh != 0 || before.d.UnintendedWh != 0 || before.d.IntendedWh < 1 {
		t.Errorf("the last decision without readings (to %s) is %+v: want all intended, no solar", before.to.Format("15:04:05"), before.d)
	}
	if after.d.SolarWh <= 0 {
		t.Errorf("the first decision after the readings returned (to %s) is %+v: want solar", after.to.Format("15:04:05"), after.d)
	}
	// the entitlement ended: import drawn after it is not classed under it, but
	// import metered in the first decision after it, drawn while it was in force,
	// is. The last decision in force is intended, the decision across the end
	// still holds intended import, and the first decision wholly after it holds
	// none and is unintended.
	allowEnd := p.start.Add(14 * time.Duration(p.spec.scale) * time.Minute)
	var last, across, first *decision
	cs := p.decisions("charger")
	for i, dc := range cs {
		switch {
		case !dc.to.After(allowEnd) && dc.d.IntendedWh > 0:
			last = &cs[i]
		case dc.from.Before(allowEnd) && dc.to.After(allowEnd):
			across = &cs[i]
		case !dc.from.Before(allowEnd) && first == nil:
			first = &cs[i]
		}
	}
	if last == nil || across == nil || first == nil {
		t.Fatal("no decision before, across and after the end of the allowance")
	}
	if last.d.IntendedWh <= 0 || last.d.UnintendedWh != 0 {
		t.Errorf("the last decision in force (to %s) is %+v: want intended only", last.to.Format("15:04:05"), last.d)
	}
	if across.d.IntendedWh <= 0 {
		t.Errorf("the decision across the end of the allowance (to %s) is %+v: the draw metered in it while the allowance held is intended", across.to.Format("15:04:05"), across.d)
	}
	// carried whole: what the load drew while the allowance held, from the start
	// of its uncovered stretch to the end, is intended import except for the
	// part of the decision across the end that the samples place after it
	var inI float64
	for _, dc := range cs {
		if !dc.from.Before(p.begins["uncovered"]) && dc.from.Before(allowEnd) {
			inI += dc.d.IntendedWh
		}
	}
	drewIn := integralWh(p.samples, p.begins["uncovered"], allowEnd, chargerW)
	if lo := drewIn - integralWh(p.samples, allowEnd, across.to, chargerW) - 0.05; inI < lo {
		t.Errorf("the draw while the allowance held was drawn %.2f Wh and intended %.2f Wh: at least %.2f Wh should be intended, the decision across the end carrying its part", drewIn, inI, lo)
	}
	if first.d.IntendedWh != 0 || first.d.UnintendedWh <= 0 {
		t.Errorf("the first decision after the allowance ended (from %s) is %+v: want unintended only", first.from.Format("15:04:05"), first.d)
	}
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the full day, stretched and under the
// built-in tuning, runs on demand and in the daily full run. It is a long-day
// smoke by intent: it asserts the deadlines and the closing check alone. The
// classing clauses are proved on the fast day, the same script at one scale;
// the full day shows the program still meets its deadlines and still closes
// under the built-in tuning at four times the stretch.
func TestUnattendedFullDay(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip("slow: the whole program over a real broker through a stretched day in virtual time; runs in the daily full run and on demand")
	}
	p := playUnattendedDay(t, fullDay4)
	for _, v := range bench.JudgeDeadlines(p.trace(t)) {
		if !v.Due || !v.Recorded || !v.Achievable || !v.Met || v.Failed() {
			t.Errorf("%s", v.Words())
		}
	}
	end := p.snaps["end"]
	for _, n := range []string{"charger", "heater"} {
		l := end.Loads[n]
		for _, e := range closureErrors(n, l.Total, l.TotalLosses) {
			t.Error(e)
		}
	}
	for _, e := range closureErrors("site", end.Site.Total, end.Site.TotalLosses) {
		t.Error(e)
	}
}
