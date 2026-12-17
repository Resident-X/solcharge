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
}

const dayMin = time.Minute

var dayStretches = []dayStretch{
	{name: "quiet", d: 4 * dayMin, solar: 0, house: 400},
	{name: "surplus", d: 2 * dayMin, solar: 4000, house: 400},
	{name: "plenty", d: 2 * dayMin, solar: 4400, house: 400},
	{name: "giveway", d: 90 * time.Second, solar: 1780, house: 400},
	{name: "covered", d: 90 * time.Second, solar: 1780, house: 400},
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
		"    - name: hot\n      load: heater\n" + all + "      from: \"00:00\"\n      until: \"00:00\"\n      target_kwh: 1\n      deadline: \"" + at(33) + "\"\n" +
		"    - name: ready\n      load: charger\n" + all + "      from: \"00:00\"\n      until: \"00:00\"\n      target_kwh: 1.2\n      deadline: \"" + at(42) + "\"\n" +
		"  priority:\n    - {load: charger, demand: keep}\n    - {load: heater, demand: hot}\n    - {load: charger, demand: ready}\n"
}

// dayDemands are the day's deadline demands as the benchmark's verdict reads them.
func dayDemands(d daySpec) []scn.Demand {
	at := d.seconds
	return []scn.Demand{
		{Load: "heater", Name: "hot", Allowance: scn.ByDeadline, TargetWh: 1000, DeadlineS: at(33)},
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
	begins  map[string]time.Time
	samples []relSample
	tap     *relTap
	log     string
}

var (
	dayOnce sync.Once
	dayPlay *unattendedPlay
)

func sharedUnattendedDay(t *testing.T) *unattendedPlay {
	t.Helper()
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
}

func (d daySpec) clock(minute int) string {
	m := minute * d.scale
	return fmt.Sprintf("%02d:%02d", 12+m/60, m%60)
}

func (d daySpec) seconds(minute int) int { return 12*3600 + minute*d.scale*60 }

func (d daySpec) stretches() []dayStretch {
	out := append([]dayStretch(nil), dayStretches...)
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
			return cfg + "\n" + dayPolicy(spec)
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
		for _, s := range spec.stretches() {
			p.begins[s.name] = r.vclk.Now()
			solar, house := s.solar, s.house
			r.solar = func(time.Time) float64 { return solar }
			r.house = func(time.Time) float64 { return house }
			r.pubOn = !s.stale
			r.advance(s.d)
			p.snaps[s.name] = readLedgerIfAny(first)
		}
	})
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	p.samples, p.tap, p.log = r.sample, tap, log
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

// importWh is the energy the simulated site imported over [a, b].
func importWh(samples []relSample, a, b time.Time) float64 {
	return integralWh(samples, a, b, func(s relSample) float64 { return math.Max(s.gridW, 0) })
}

// attributedImportWh is the import the controlled loads together caused over
// [a, b]: at each moment the lesser of the site's import and their total draw
// (REQ-IMPORT-CONSERVATION-001.C2).
func attributedImportWh(samples []relSample, a, b time.Time) float64 {
	return integralWh(samples, a, b, func(s relSample) float64 { return math.Min(math.Max(s.gridW, 0), s.drawW+s.heaterW) })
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
	for i, s := range dayStretches {
		if s.name == name && i > 0 {
			prev = dayStretches[i-1].name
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
	o := scenariorun.ObservedDay{ID: "unattended-day", Start: p.start, Interval: p.r.step, Demands: dayDemands(p.spec),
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
	p := sharedUnattendedDay(t)
	b := p.r.bridge
	if s, h := b.sent.Load(), b.handled.Load(); s == 0 || s != h {
		t.Errorf("the devices published %d messages on the broker and the program handled %d", s, h)
	}
	heater := b.fleet.Device("heater")
	if cmds := heater.Commands(); !slices.Contains(cmds, "ON") || !slices.Contains(cmds, "OFF") {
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
	// near-miss: draw above the allowance is unintended: the charger, still at
	// its floor in the minute after the allowance ended, is not drawing under it
	w = p.window("ended")
	d = w.delta("charger")
	if d.UnintendedWh < p.drawn("charger", w)-dayTolWh/2 || d.IntendedWh > 2 {
		t.Errorf("after the allowance: the charger drew %.1f Wh, the ledger holds intended %.1f unintended %.1f", p.drawn("charger", w), d.IntendedWh, d.UnintendedWh)
	}
	// near-miss: before each deadline load turned urgent its draw from the grid
	// is no intended import for the deadline
	heaterUrgent, chargerUrgent := p.urgentAt(t, "heater"), p.urgentAt(t, "charger")
	for _, s := range dayStretches[1:] {
		w := p.window(s.name)
		if !w.b.After(heaterUrgent) && w.delta("heater").IntendedWh > 0.1 {
			t.Errorf("%s: the heater has %.1f Wh of intended import before it was urgent at %s", s.name, w.delta("heater").IntendedWh, heaterUrgent.Format("15:04:05"))
		}
		if !w.b.After(chargerUrgent) && s.name != "uncovered" && s.name != "ended" && w.delta("charger").IntendedWh > 0.1 {
			t.Errorf("%s: the charger has %.1f Wh of intended import before it was urgent at %s", s.name, w.delta("charger").IntendedWh, chargerUrgent.Format("15:04:05"))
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
	// near-miss: with surplus enough for both, the heater's draw is solar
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
	p := sharedUnattendedDay(t)
	for _, s := range dayStretches[1:] {
		if s.stale {
			continue
		}
		w := p.window(s.name)
		var got, draws float64
		for _, n := range []string{"charger", "heater"} {
			d := w.delta(n)
			got += d.IntendedWh + d.UnintendedWh
			draws += p.drawn(n, w)
			if d.IntendedWh+d.UnintendedWh > p.drawn(n, w)+dayTolWh {
				t.Errorf("%s: %s is blamed for %.1f Wh of import though it drew %.1f Wh", s.name, n, d.IntendedWh+d.UnintendedWh, p.drawn(n, w))
			}
		}
		imp := importWh(p.samples, w.a, w.b)
		want := attributedImportWh(p.samples, w.a, w.b)
		if !near2(got, want, dayTolWh+0.03*want) {
			t.Errorf("%s: the loads are attributed %.1f Wh of import; the lesser of the site's import (%.1f Wh) and their draw (%.1f Wh) is %.1f Wh", s.name, got, imp, draws, want)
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
		seen := map[core.Binding]bool{}
		for _, m := range []map[core.Binding]float64{l.TotalLosses.UnintendedByBinding, l.TotalLosses.MissedByBinding} {
			for b, w := range m {
				if w > 0 {
					seen[b] = true
				}
			}
		}
		if len(seen) < 2 {
			t.Errorf("%s: the constraint in force never changed: only %v hold losses", n, seen)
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
		{"a negative total", 0, -1, core.BindingStale, true},
	} {
		cl, l := mk(c.class, c.sum, c.b)
		if got := closureErrors(c.name, cl, l); (len(got) > 0) != c.fail {
			t.Errorf("%s: judged %v, want failure %v", c.name, got, c.fail)
		}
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
	if !p.window("unheard").to.At.Before(w.from.At.Add(time.Second)) && p.window("unheard").to.At.After(w.a) {
		t.Fatal("the stale stretch does not follow the unheard one")
	}
	h := w.delta("heater")
	if drawn := p.drawn("heater", w); drawn < 60 || h.IntendedWh < 0.95*drawn || h.SolarWh != 0 || h.UnintendedWh > 1 {
		t.Errorf("stale: the heater drew %.1f Wh, the ledger holds solar %.1f intended %.1f unintended %.1f", drawn, h.SolarWh, h.IntendedWh, h.UnintendedWh)
	}
	// near-miss: the stretch before, with fresh readings, is not stale: the
	// heater's draw counts solar where surplus gave it
	if f := p.window("dip").delta("heater"); f.SolarWh < 5 {
		t.Errorf("fresh readings: the heater's solar was %.1f Wh", f.SolarWh)
	}
	// boundary: the first fresh readings return the load to ordinary classing,
	// where surplus covers a part of the guaranteed draw as solar
	w = p.window("resume")
	if r := w.delta("heater"); r.SolarWh < 5 || r.IntendedWh < 0.5*p.drawn("heater", w)-dayTolWh/2 {
		t.Errorf("after the stale stretch the heater's ledger is %+v for %.1f Wh drawn", r, p.drawn("heater", w))
	}
	// the entitlement ended: what was drawn after it is not classed under it
	w = p.window("uncovered")
	end := p.snaps["ended"].Loads["charger"].Total
	before := p.snaps["uncovered"].Loads["charger"].Total
	if end.IntendedWh-before.IntendedWh > 2 {
		t.Errorf("import drawn after the entitlement ended was classed under it: %.1f Wh", end.IntendedWh-before.IntendedWh)
	}
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the full day, stretched and under the
// built-in tuning, runs on demand and in the daily full run.
func TestUnattendedFullDay(t *testing.T) {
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
