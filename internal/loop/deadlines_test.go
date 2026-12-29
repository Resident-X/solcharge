package loop_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// evening is a demand to reach 8 kWh by 18:00 in a window of 09:00 to 20:00 on
// Mondays. The charger is 20 A at 230 V: 4600 W at most, 1380 W at its lowest,
// which is the rate it is predicted at until its own is known, so the demand is
// 5 h 47 m 49 s of charging at the cautious rate and its latest start, with
// the 15 minute margin, is 11:57:11 local (t0 is 11:00).
const evening = `  demands:
    - name: by evening
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 8
      deadline: "18:00"
`

// latestStart is the offset from t0 of that latest start.
const latestStart = 57*time.Minute + 11*time.Second

// seenFor is the reason of the heater's latest decision, in plain words.
type seenFor struct {
	mu     sync.Mutex
	reason string
}

func (s *seenFor) set(o loop.Observation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range o.Loads {
		if l.Name == "heater" {
			s.reason = l.Reason
		}
	}
}

// alerts is the alerts the heater's latest view showed.
func (s *seenAll) alerts() []loop.Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shown
}

// seenAll is the heater's reason at each of its decisions, by time.
type seenAll struct {
	mu sync.Mutex
	at []time.Time
	by map[time.Time]string
	// shown is the alerts of the latest view.
	shown []loop.Alert
}

func (s *seenAll) add(o loop.Observation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range o.Loads {
		if l.Name == "heater" {
			if s.by == nil {
				s.by = map[time.Time]string{}
			}
			s.shown = l.Alerts
			s.at = append(s.at, o.At)
			s.by[o.At] = l.Reason
		}
	}
}

func (s *seenFor) get() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}

// seen is what the loop's observer saw of the car's decisions: the reason of
// the latest, in plain words.
type seen struct {
	mu     sync.Mutex
	reason string
}

func (s *seen) set(o loop.Observation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range o.Loads {
		if l.Name == "car" {
			s.reason = l.Reason
		}
	}
}

func (s *seen) get() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}

// dlRig is the car's loop on the site at start, its records kept in dir.
func dlRig(t *testing.T, start time.Time, dir, policy string) (*rig, *seen) {
	t.Helper()
	s := &seen{}
	r := newRigAt(t, start, windowText(policy), load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = dir, time.Minute, 4, 3
		o.Observe = s.set
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	return r, s
}

// deadlinesOf reads the car's deadline book from the state file.
func deadlinesOf(t *testing.T, dir string) deadline.Book {
	t.Helper()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var books map[string]deadline.Book
	if ok, err := f.Get(loop.DeadlinesSection, &books); !ok || err != nil {
		t.Fatalf("no deadlines section: %v %v", ok, err)
	}
	return books["car"]
}

// REQ-LATE-DEADLINE-001, DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST:
// in the running program a deadline demand is served from surplus only until
// its latest start, with no surplus not at all, and from that moment the load
// draws the most it may, with the grid making up the rest. Near-miss: a step
// before the latest start the load draws nothing. The decision says it is
// urgent, and what ends it, in plain words.
func TestDeadlineDemandIsUrgentAtItsLatestStartAndTheGridMakesUpTheRest(t *testing.T) {
	t.Parallel()
	r, reason := dlRig(t, t0, t.TempDir(), evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	u := runner{r}
	registerAt(r, 0)
	for _, c := range []struct {
		name string
		at   time.Duration
		want float64
	}{
		{"a minute before the latest start", latestStart - time.Minute, 0},
		{"a step before the latest start", latestStart - 2*time.Second, 0},
		{"after the latest start", latestStart + 5*time.Second, 4600},
		{"later", latestStart + 30*time.Minute, 4600},
	} {
		if got := u.to(c.at); !atLevel(got, c.want) {
			t.Errorf("%s: the load draws %v W, want %v W", c.name, got, c.want)
		}
	}
	words := reason.get()
	for _, w := range []string{"urgent", "18:00", "8 kWh", "the window ends at 20:00"} {
		if !strings.Contains(words, w) {
			t.Errorf("the decision's reason %q does not say %q", words, w)
		}
	}
	for _, internal := range []string{"-first", "DEC-", "REQ-", "binding"} {
		if strings.Contains(words, internal) {
			t.Errorf("the reason %q holds %q, an identifier internal to the code", words, internal)
		}
	}
	stop()
	r.loop.Stop()
}

// REQ-TIME-TO-TARGET-001.C3, REQ-LATE-DEADLINE-001: what is known about a
// load and an urgent demand survive a restart. A demand urgent before it stays
// urgent on a restart that finds it almost complete, where the same state with
// no record leaves it waiting for its latest start; and a learned rate kept in
// the state file is the prediction on the first decision, so the load that
// the cautious rate would call urgent at once is not.
func TestUrgencyAndLearnedRateSurviveARestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r, _ := dlRig(t, t0, dir, evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	u := runner{r}
	registerAt(r, 0)
	if got := u.to(latestStart + time.Minute); !atLevel(got, 4600) {
		t.Fatalf("setup: the demand is urgent: %v W", got)
	}
	registerAt(r, 300)
	r.clock.Advance(2 * time.Minute)
	stop()
	r.loop.Stop()
	if b := deadlinesOf(t, dir); b.Pending["by evening"] == nil || !b.Pending["by evening"].Urgent {
		t.Fatalf("the state file holds no urgent occurrence: %+v", b)
	}

	// 7600 Wh more by the register: the target has 100 Wh to go, so the latest
	// start worked out afresh is 17:40, hours away.
	restart := t0.Add(70 * time.Minute) // 12:10 local
	r2, _ := dlRig(t, restart, dir, evening)
	registerAt(r2, 7900)
	r2.loop.Start()
	stop2 := r2.meter(time.Second)
	r2.clock.Advance(5 * time.Minute)
	stop2()
	if got := r2.car.Report().Draw.Value; !atLevel(got, 4600) {
		t.Errorf("after a restart that kept the record the demand draws %v W, want it still urgent at 4600 W", got)
	}
	r2.loop.Stop()

	// The same state file with the deadline occurrences left out: the window's
	// energy is kept, so the demand is almost complete, and with no record of
	// its urgency it waits for its latest start.
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	delete(f.Sections, loop.DeadlinesSection)
	noRecord := t.TempDir()
	if err := state.Write(noRecord, f); err != nil {
		t.Fatal(err)
	}
	r3, _ := dlRig(t, restart, noRecord, evening)
	registerAt(r3, 7900)
	r3.loop.Start()
	stop3 := r3.meter(time.Second)
	r3.clock.Advance(5 * time.Minute)
	stop3()
	if got := r3.car.Report().Draw.Value; got != 0 {
		t.Errorf("with the window's energy kept but no record of the urgency the demand draws %v W, want it waiting for its latest start", got)
	}
	r3.loop.Stop()

	// A learned rate kept across a restart: 4600 W is known, so 8 kWh needs
	// 1 h 44 m and the latest start is 16:00, not the cautious 11:57.
	known := t.TempDir()
	f, err = state.Empty().With(loop.LearnedRateSection, map[string]deadline.Learner{"car": {Samples: []float64{4600, 4600, 4600}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(known, f); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		dir  string
		want float64
	}{{"a learned rate in the state file", known, 0}, {"no record of the load", t.TempDir(), 4600}} {
		k, _ := dlRig(t, t0.Add(65*time.Minute), c.dir, evening) // 12:05 local
		registerAt(k, 0)
		k.loop.Start()
		stopK := k.meter(time.Second)
		k.clock.Advance(2 * time.Minute)
		stopK()
		if got := k.car.Report().Draw.Value; !atLevel(got, c.want) {
			t.Errorf("%s: the load draws %v W, want %v W", c.name, got, c.want)
		}
		k.loop.Stop()
	}
}

// REQ-DEADLINE-OUTCOME-001.C1, REQ-DEADLINE-OUTCOME-001.C2, REQ-LATE-DEADLINE-001.C2:
// a demand that is active after its latest start is urgent at once; its
// deadline passes unmet and it stays urgent; when the target is reached the
// occurrence's record says missed, how far short it was at the deadline, when
// it was reached, and what held the load below the draw it needed; and the
// record is in the state file, which a restart keeps.
func TestAMissedDeadlineStaysUrgentAndIsRecordedWithItsCause(t *testing.T) {
	dir := t.TempDir()
	start := t0.Add(6*time.Hour + 30*time.Minute) // 17:30 local, half an hour before the deadline
	r, reason := dlRig(t, start, dir, evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	u := func(d time.Duration) float64 {
		r.clock.Advance(d - r.clock.Now().Sub(start))
		return r.car.Report().Draw.Value
	}
	registerAt(r, 0)
	if got := u(30 * time.Second); !atLevel(got, 4600) {
		t.Fatalf("a demand that starts late draws %v W, want the most it may at once", got)
	}
	registerAt(r, 2250)
	u(29*time.Minute + 30*time.Second)
	registerAt(r, 2300) // at 17:59:30; the deadline falls a step later
	if got := u(35 * time.Minute); !atLevel(got, 4600) || !strings.Contains(reason.get(), "stays urgent") {
		t.Errorf("after the deadline the load draws %v W and reads %q, want it still urgent, saying so", got, reason.get())
	}
	if recs := deadlinesOf(t, dir).Records; len(recs) != 0 {
		t.Errorf("a record before the occurrence ended: %+v", recs)
	}
	registerAt(r, 8000)
	u(37 * time.Minute)
	if got := u(40 * time.Minute); got != 0 {
		t.Errorf("with the target reached the load draws %v W", got)
	}
	stop()
	r.loop.Stop()
	recs := deadlinesOf(t, dir).Records
	if len(recs) != 1 {
		t.Fatalf("records %+v, want one", recs)
	}
	rec := recs[0]
	if rec.Met || rec.ShortfallWh < 5000 || rec.ShortfallWh > 6000 || rec.ReachedAt.IsZero() ||
		rec.ReachedAt.Before(start.Add(35*time.Minute)) || rec.UrgentAt.After(start.Add(time.Minute)) {
		t.Errorf("the record %+v, want missed, about 5.7 kWh short at 18:00, reached later, urgent from the start", rec)
	}
	known := false
	for _, b := range core.Bindings() {
		known = known || string(b) == rec.Cause
	}
	if !known || rec.CauseWords != core.BindingWords(core.Binding(rec.Cause)) || rec.CauseWords == "" {
		t.Errorf("the cause %q (%q), want one of the documented binding constraints, in plain words", rec.Cause, rec.CauseWords)
	}
	for _, w := range []string{rec.Words, rec.CauseWords, rec.EndedBy} {
		if strings.Contains(w, rec.Cause) && strings.Contains(rec.Cause, "-") {
			t.Errorf("%q holds the identifier %q", w, rec.Cause)
		}
	}
	for _, f := range plain.Faults(rec.Words) {
		t.Errorf("the record %q has %s", rec.Words, f)
	}
	if !strings.HasPrefix(rec.Words, "Missed.") {
		t.Errorf("the record reads %q", rec.Words)
	}

	// The record survives a restart: a second run on the same state file keeps it.
	r2, _ := dlRig(t, start.Add(2*time.Hour), dir, evening)
	registerAt(r2, 8000)
	r2.loop.Start()
	stop2 := r2.meter(time.Second)
	r2.clock.Advance(3 * time.Minute)
	stop2()
	r2.loop.Stop()
	if got := deadlinesOf(t, dir).Records; len(got) != 1 || got[0].Met || got[0].ShortfallWh != rec.ShortfallWh {
		t.Errorf("after a restart the records are %+v, want the miss kept", got)
	}
}

// REQ-DEADLINE-OUTCOME-001.C1: a target reached before the deadline is recorded
// as met, with when it was reached.
func TestATargetReachedInTimeIsRecordedAsMet(t *testing.T) {
	dir := t.TempDir()
	r, _ := dlRig(t, t0, dir, evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	u := runner{r}
	registerAt(r, 0)
	u.to(latestStart + time.Minute)
	registerAt(r, 8100)
	u.to(latestStart + 5*time.Minute)
	stop()
	r.loop.Stop()
	recs := deadlinesOf(t, dir).Records
	if len(recs) != 1 || !recs[0].Met || recs[0].ReachedAt.Before(t0.Add(latestStart)) || recs[0].ReachedAt.After(t0.Add(latestStart+2*time.Minute)) {
		t.Fatalf("records %+v, want one met just after the load was drawn", recs)
	}
	for _, f := range plain.Faults(recs[0].Words) {
		t.Errorf("the record %q has %s", recs[0].Words, f)
	}
	if !strings.HasPrefix(recs[0].Words, "Met.") {
		t.Errorf("the record reads %q", recs[0].Words)
	}
}

// heaterLoad is an on/off load of 2000 W, as a second load of the site.
const heaterLoad = `  - name: heater
    type: onoff-heater
    variant: mains
    hard_limit_a: 10
    on_draw_w: 2000
    fail_safe_confirm_time: 90s
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 4000}
`

// duo is the car and a heater on the simulated site, each a simulated load with
// its own energy meter, read through the real installation file.
type duo struct {
	clock       *simsite.Virtual
	site        *simsite.Site
	car, heater *loadtest.Simulated
	rec         map[string]*recorder
	loop        *loop.Loop
	dir         string
	heaterWhy   seenFor
	heaterObs   seenAll
	latest      loop.Observation // the latest decision's observation
	log         strings.Builder
}

func newDuo(t *testing.T, start time.Time, demands, priority string) *duo {
	t.Helper()
	return newDuoOff(t, start, demands, priority, 0)
}

// newDuoOff is newDuo with the heater declaring a minimum off time of minOff.
func newDuoOff(t *testing.T, start time.Time, demands, priority string, minOff time.Duration) *duo {
	t.Helper()
	return newDuoProtected(t, start, demands, priority, protect.Declared{MinOff: minOff})
}

// newDuoProtected is newDuo with the heater's declared protections given.
func newDuoProtected(t *testing.T, start time.Time, demands, priority string, decl protect.Declared) *duo {
	t.Helper()
	return newDuoIn(t, start, demands, priority, decl, t.TempDir())
}

// newDuoIn is newDuoProtected over the state directory given, so a second duo
// over the same one is a restart.
func newDuoIn(t *testing.T, start time.Time, demands, priority string, decl protect.Declared, dir string) *duo {
	t.Helper()
	return newDuoWith(t, start, demands, priority, decl, dir, func(*device.Declaration) {})
}

// newDuoWith is newDuoIn with the heater's declaration adjusted first.
func newDuoWith(t *testing.T, start time.Time, demands, priority string, decl protect.Declared, dir string, tweak func(*device.Declaration)) *duo {
	t.Helper()
	return newDuoSite(t, start, demands, priority, decl, dir, tweak, fixture)
}

// newDuoSite is newDuoWith on the site's installation text given.
func newDuoSite(t *testing.T, start time.Time, demands, priority string, decl protect.Declared, dir string, tweak func(*device.Declaration), siteText string) *duo {
	t.Helper()
	return newDuoPassing(t, start, demands, priority, decl, dir, tweak, siteText, load.Passes{"car": true, "heater": true})
}

// newDuoPassing is newDuoSite with the commissioning passes given.
func newDuoPassing(t *testing.T, start time.Time, demands, priority string, decl protect.Declared, dir string, tweak func(*device.Declaration), siteText string, passes load.Passes) *duo {
	t.Helper()
	hd := heater()
	tweak(&hd)
	hd.Protections = &decl
	reg, err := device.NewRegistry(append(device.Compiled().All(), hd)...)
	if err != nil {
		t.Fatal(err)
	}
	text := siteText + heaterLoad + "standing_policy:\n  demands:\n" + demands + "  priority:\n" + priority
	inst, rep := config.Parse([]byte(text), reg)
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	c := simsite.NewVirtual(start)
	s := simsite.New(c)
	d := &duo{clock: c, site: s, rec: map[string]*recorder{}, dir: dir}
	b := loadtest.Behaviour{EnergyMeter: true}
	d.car = loadtest.NewSimulated(c.Now, start.Add(-time.Hour), b)
	d.heater = loadtest.NewSimulated(c.Now, start.Add(-time.Hour), b)
	s.Register(d.car)
	s.Register(d.heater)
	loads, err := load.New(inst, c, s, map[string]load.Driver{"car": d.car, "heater": d.heater})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"car", "heater"} {
		check := safetycheck.New(t)
		check.Gated()
		d.rec[n] = &recorder{check: check, clock: c}
	}
	d.loop = loop.New(loop.Options{Clock: c, Loads: loads.Control, Log: &d.log, StateDir: d.dir,
		WriteInterval: time.Minute, MaxUnaccounted: 4, MaxSessions: 3, Observe: func(o loop.Observation) { d.latest = o; d.heaterWhy.set(o); d.heaterObs.add(o) },
		Steps:  func(n string) loop.Step { return d.rec[n] },
		Passes: passes})
	return d
}

// to runs the loop with the site meter reading every 5 s until the offset
// from t0, and gives the car's and the heater's draws then.
func (d *duo) to(offset time.Duration) (car, heater float64) {
	stop := d.site.Meter(5*time.Second, func(site.Reading) { d.loop.Measured() })
	d.clock.Advance(offset - d.clock.Now().Sub(t0))
	stop()
	return d.car.Report().Draw.Value, d.heater.Report().Draw.Value
}

// firstOn is when the load was first passed a command above off.
func (d *duo) firstOn(n string) time.Time {
	for _, x := range d.rec[n].decisions() {
		if x.sent && x.cmd.W() > 0 {
			return x.at
		}
	}
	return time.Time{}
}

func (d *duo) records(t *testing.T, name string) []deadline.Record {
	t.Helper()
	d.loop.Stop()
	f, err := state.Read(d.dir)
	if err != nil {
		t.Fatal(err)
	}
	var books map[string]deadline.Book
	if ok, err := f.Get(loop.DeadlinesSection, &books); !ok || err != nil {
		t.Fatalf("no deadlines section: %v %v", ok, err)
	}
	return books[name].Records
}

// The heater's demand is 4 kWh by 15:30 (2000 W: two hours, a latest start of
// 13:15 at its cautious rate); the car's is the evening demand, by 18:00 for
// 8 kWh (a latest start of 11:57:11).
const (
	heaterBy1530 = `    - name: water
      load: heater
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 4
      deadline: "15:30"
`
	priorityHeaterFirst = "    - {load: heater, demand: water}\n    - {load: car, demand: by evening}\n"
)

// DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST, REQ-DEADLINE-OUTCOME-001.C1: with a continuous and an on/off load whose
// demands interleave in the priority list, in virtual time at the decision
// boundary: the car's demand ranks below the heater's, yet once it is urgent it
// takes the surplus and the grid ahead of the heater's, which is not urgent and
// waits (urgent first); the heater's turns urgent at its own latest start and
// is served too; and each reaches its target by its deadline, both records
// saying met.
func TestUrgentDemandOfALowerPriorityLoadIsServedFirstAndBothDeadlinesAreMet(t *testing.T) {
	t.Parallel()
	d := newDuo(t, t0, heaterBy1530+evening[len("  demands:\n"):], priorityHeaterFirst)
	d.site.SetHouse(simsite.Constant(500))
	d.site.SetSolar(simsite.Constant(0)) // all of it from the grid, as the deadlines need
	d.loop.Start()
	if car, heater := d.to(latestStart - time.Minute); car != 0 || heater != 0 {
		t.Fatalf("before either latest start: car %v W, heater %v W, want both waiting", car, heater)
	}
	if car, heater := d.to(latestStart + 10*time.Minute); !atLevel(car, 4600) || heater != 0 {
		t.Errorf("with only the car urgent: car %v W, heater %v W, want the car drawing the most it may", car, heater)
	}
	// 13:20: the car, started at 11:57, has delivered its 8 kWh by about 13:41, so
	// is still urgent; the heater, urgent from 13:15, is served beside it.
	if car, heater := d.to(2*time.Hour + 20*time.Minute); !atLevel(car, 4600) || heater != 2000 {
		t.Errorf("with both urgent: car %v W, heater %v W, want both drawing", car, heater)
	}
	d.to(4*time.Hour + 30*time.Minute) // 15:30 local: both are done
	for _, name := range []string{"car", "heater"} {
		if recs := d.records(t, name); len(recs) != 1 || !recs[0].Met {
			t.Errorf("%s: records %+v, want one, met", name, recs)
		}
	}
}

// DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST: urgent demands are served among themselves by
// priority: with both loads' demands urgent at once only one load is started
// in a step, the higher-priority one first, and with the priorities swapped
// the other.
func TestAmongUrgentDemandsThePriorityListDecidesWhoStartsFirst(t *testing.T) {
	late := t0.Add(6 * time.Hour) // 17:00 local: both demands are already past their latest start
	heaterLate := strings.Replace(heaterBy1530, `"15:30"`, `"18:30"`, 1)
	for _, c := range []struct {
		name, priority, first, second string
	}{
		{"the heater listed first", priorityHeaterFirst, "heater", "car"},
		{"the car listed first", "    - {load: car, demand: by evening}\n    - {load: heater, demand: water}\n", "car", "heater"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDuo(t, late, heaterLate+evening[len("  demands:\n"):], c.priority)
			d.site.SetHouse(simsite.Constant(500))
			d.site.SetSolar(simsite.Constant(0))
			d.loop.Start()
			stop := d.site.Meter(5*time.Second, func(site.Reading) { d.loop.Measured() })
			d.clock.Advance(10 * time.Minute)
			stop()
			a, b := d.firstOn(c.first), d.firstOn(c.second)
			if a.IsZero() || b.IsZero() || !a.Before(b) {
				t.Fatalf("%s first on at %v, %s at %v: want the higher-priority one first and both started", c.first, a, c.second, b)
			}
			d.loop.Stop()
		})
	}
}

// REQ-DEADLINE-OUTCOME-001.C2, REQ-LATEST-START-001.C3: a deadline the limits cannot allow is recorded
// missed, naming its binding constraint in plain words (near-miss); one the
// limits just allow is met (boundary), and one they do not quite allow
// is missed by what the limits fall short of.
func TestADeadlineTheLimitsCannotAllowIsMissedAndOneTheyJustAllowIsMet(t *testing.T) {
	t.Parallel()
	// The heater draws 2000 W: from 11:00 to the deadline it delivers 2 kWh in
	// the first hour, 0.5 kWh in the first quarter.
	run := func(by, targetKWh string) deadline.Record {
		demand := strings.Replace(strings.Replace(heaterBy1530, `"15:30"`, `"`+by+`"`, 1), "target_kwh: 4", "target_kwh: "+targetKWh, 1)
		d := newDuo(t, t0, demand, "    - {load: heater, demand: water}\n")
		d.site.SetHouse(simsite.Constant(500))
		d.site.SetSolar(simsite.Constant(0))
		d.loop.Start()
		d.to(100 * time.Minute)
		recs := d.records(t, "heater")
		if len(recs) != 1 {
			t.Fatalf("a target of %s kWh by %s: records %+v, want one", targetKWh, by, recs)
		}
		return recs[0]
	}
	if rec := run("12:00", "1.9"); !rec.Met {
		t.Errorf("a target the limits allow with room: %+v, want met", rec)
	}
	rec := run("12:00", "2.1")
	if rec.Met || rec.ShortfallWh < 80 || rec.ShortfallWh > 130 || rec.Cause != "load-maximum" || rec.CauseWords != "The load is at its full draw." {
		t.Errorf("a target just beyond the limits: %+v, want missed, about 100 Wh short, naming a binding constraint", rec)
	}
	if rec := run("11:15", "2"); rec.Met || rec.ShortfallWh < 1400 || rec.Cause != "load-maximum" || strings.Contains(rec.Words, rec.Cause) {
		t.Errorf("a target far beyond the limits: %+v, want missed by most of it, with its cause in plain words", rec)
	}
}

// REQ-LATEST-START-001.C3, REQ-DEADLINE-OUTCOME-001.C2: the draw a load can
// receive is bounded by the import cap value, so a deadline the cap does not
// allow is missed and the record names the import cap as what held it down.
func TestAMissThatTheImportCapCausedNamesTheImportCap(t *testing.T) {
	dir := t.TempDir()
	start := t0.Add(6*time.Hour + 30*time.Minute) // 17:30 local: 8 kWh in half an hour is out of reach
	text := strings.Replace(windowText(evening), "import_limit_w: 0", "import_limit_w: 3000", 1)
	r := newRigAt(t, start, text, load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = dir, time.Minute, 4, 3
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(35 * time.Minute)
	if got := r.car.Report().Draw.Value; got > 3000 || got < 1380 {
		t.Errorf("under a 3000 W import limit the load draws %v W", got)
	}
	registerAt(r, 8000)
	r.clock.Advance(2 * time.Minute)
	stop()
	r.loop.Stop()
	recs := deadlinesOf(t, dir).Records
	if len(recs) != 1 || recs[0].Met || recs[0].Cause != "import-cap" {
		t.Errorf("records %+v, want one miss naming the import cap", recs)
	}
}

// DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST: an urgent
// demand takes the surplus ahead of a higher-ranked demand that is not urgent,
// on another load: the car, urgent at once, has the surplus and the grid, and
// the heater, ranked above it with a deadline hours away, waits though surplus
// is there, naming in its decision that the car's draw is served first.
func TestUrgentDemandTakesTheSurplusAheadOfAHigherRankedNonUrgentOne(t *testing.T) {
	late := t0.Add(6 * time.Hour) // 17:00 local, an hour before the car's deadline
	heaterLater := strings.Replace(strings.Replace(heaterBy1530, `"15:30"`, `"20:00"`, 1), "target_kwh: 4", "target_kwh: 1", 1)
	d := newDuo(t, late, heaterLater+evening[len("  demands:\n"):], priorityHeaterFirst)
	d.site.SetHouse(simsite.Constant(500))
	d.site.SetSolar(simsite.Constant(3000)) // 2500 W of surplus: enough for the heater alone
	d.loop.Start()
	stop := d.site.Meter(5*time.Second, func(site.Reading) { d.loop.Measured() })
	d.clock.Advance(20 * time.Minute)
	stop()
	car, heater := d.car.Report().Draw.Value, d.heater.Report().Draw.Value
	if !atLevel(car, 4600) || heater != 0 {
		t.Errorf("car %v W, heater %v W, want the urgent car at 4600 W and the heater waiting", car, heater)
	}
	if !d.firstOn("heater").IsZero() && d.firstOn("heater").Before(d.firstOn("car")) {
		t.Errorf("the heater started at %v before the urgent car at %v", d.firstOn("heater"), d.firstOn("car"))
	}
	d.loop.Stop()
}

// offProbe is what the heater's decision and its kept plan said at a probe.
type offProbe struct {
	urgent      bool
	latestStart time.Time
}

// offTimeRun runs the heater's demand (8 kWh by the given time, window to 20:00) with
// the declared minimum off time minOff: it runs on surplus until solar ends at
// 12:30, which stops it, and solar stays at nothing. It gives the stop time
// and, at each probe offset from the stop (in order), whether the decision
// then says the demand is urgent and the latest start the kept plan holds.
//
// The program writes its state file from a goroutine of its own, so a file read
// while it runs may lag the virtual instant by a write. Each probe is therefore
// a fresh run to its instant that is stopped, which writes whatever is waiting,
// before the file is read: the run is in virtual time, so every run repeats the
// same decisions and the file read is exactly what the program kept by then.
func offTimeRun(t *testing.T, minOff time.Duration, by string, probes []time.Duration) (stopAt time.Time, got []offProbe) {
	t.Helper()
	demand := `    - name: water
      load: heater
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 8
      deadline: "` + by + `"
`
	fresh := func() *duo {
		d := newDuoOff(t, t0, demand, "    - {load: heater, demand: water}\n", minOff)
		// The car is unplugged: were it plugged in, it would take the surplus
		// while the heater is held (REQ-SURPLUS-PASSES-ON-001.C2), and the
		// heater would then wait out the give-way time (REQ-GIVE-WAY-001) once
		// the hold ends, shifting its start. That interaction is not under
		// test here; it is proven in
		// TestCarKeepsDrawingWhileTheHeaterIsHeldAndTheHeaterWaitsOutTheGiveWay.
		d.car.Plug(false)
		d.site.SetHouse(simsite.Constant(500))
		d.site.SetSolar(func(at time.Time) float64 {
			if at.Before(t0.Add(150 * time.Minute)) {
				return 3000
			}
			return 0
		})
		d.loop.Start()
		return d
	}
	d := fresh()
	d.to(151 * time.Minute)
	var lastOn time.Time
	for _, x := range d.rec["heater"].decisions() {
		if x.sent && x.cmd.W() > 0 {
			lastOn = x.at
		}
	}
	for _, x := range d.rec["heater"].decisions() {
		if x.sent && x.at.After(lastOn) {
			stopAt = x.at // the first command to stop it after it last ran
			break
		}
	}
	d.loop.Stop()
	for _, p := range probes {
		d := fresh()
		d.to(stopAt.Add(p).Sub(t0))
		pr := offProbe{urgent: strings.Contains(d.heaterWhy.get(), "urgent, or it would miss")}
		d.loop.Stop() // writes the kept plan the run holds at this instant
		if f, err := state.Read(d.dir); err == nil {
			var books map[string]deadline.Book
			if ok, _ := f.Get(loop.DeadlinesSection, &books); ok {
				for _, o := range books["heater"].Pending {
					pr.latestStart = o.LatestStart
				}
			}
		}
		got = append(got, pr)
	}
	return stopAt, got
}

// REQ-LATEST-START-001.C3: in the running program
// the declared minimum off time still to pass of a stopped on/off load brings
// its demand's latest start forward by that much, and the demand is urgent
// once the stop plus the off time reaches its latest start.
//   - Positive: with a short off time the kept latest start is earlier by about
//     what remains of it, and not urgent.
//   - Near-miss: once the off time has passed the latest start no longer moves.
//   - Boundary (either side, with a wide margin because the stop is seen a few
//     minutes after it is commanded): with the off time ending 30 minutes before
//     the latest start the demand is not urgent, with it ending 5 minutes after it is (a near-miss margin kept clear of the
//     give-way delay a plugged-in car would add, REQ-GIVE-WAY-001), at
//     once after the stop; the exact edge is proven in the deadline package.
func TestMinimumOffTimeBringsTheLatestStartForwardAtTheDecision(t *testing.T) {
	t.Parallel()
	const off, by = 10 * time.Minute, "16:30"
	const probeDuring = 3 * time.Minute
	stop, got := offTimeRun(t, off, by, []time.Duration{probeDuring, 12 * time.Minute, 20 * time.Minute})
	during, after, later := got[0], got[1], got[2]
	if during.latestStart.IsZero() || after.latestStart.IsZero() {
		t.Fatalf("no kept latest start read: %+v", got)
	}
	if d := later.latestStart.Sub(after.latestStart); d < -time.Minute || d > time.Minute {
		t.Errorf("the off time has passed, yet the latest start moved from %v to %v", after.latestStart, later.latestStart)
	}
	// The kept plan the 3 minute probe reads was written at some moment after
	// the stop was commanded and no later than the probe, because the running
	// program writes it every minute and the loop sees the stop a little after
	// commanding it. The off time had then run for no more than the probe
	// offset, so it had at least off minus that to run and at most all of off.
	if fwd := after.latestStart.Sub(during.latestStart); fwd < off-probeDuring || fwd > off {
		t.Errorf("during the off time the latest start was %v earlier than after it, want between %v and %v still to pass", fwd, off-probeDuring, off)
	}
	if during.urgent || after.urgent {
		t.Errorf("urgent with the latest start hours away: %+v", got)
	}
	gap := after.latestStart.Sub(stop) // the stop to the latest start, off time spent
	for _, c := range []struct {
		name   string
		minOff time.Duration
		urgent bool
	}{
		{"the off time ends 5 minutes after the latest start", gap + 5*time.Minute, true},
		{"the off time ends 30 minutes before the latest start", gap - 30*time.Minute, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, p := offTimeRun(t, c.minOff, by, []time.Duration{time.Minute})
			if !s.Equal(stop) {
				t.Fatalf("the heater stopped at %v, want %v as before", s, stop)
			}
			if p[0].urgent != c.urgent {
				t.Errorf("a minute after the stop with an off time of %v: urgent %v, want %v (latest start %v, stop %v)", c.minOff, p[0].urgent, c.urgent, after.latestStart.UTC(), stop)
			}
		})
	}
}
