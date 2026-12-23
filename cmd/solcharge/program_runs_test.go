package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// Whole runs of the program against the simulated charger: its broker link cut
// and brought back, deciding stalled, a fail-safe that cannot be confirmed, and
// the energy it publishes. Each is a run of the entry point over real links in
// virtual time on the one release rig, judged from what the charger received
// and what the program published (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).
// The runs are slow: they run in the daily full run and on demand
// (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).

func programRunSlow(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: whole runs of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
}

// pubEntry is one message the program published, with the virtual instant the
// rig's reader saw it at.
type pubEntry struct {
	at       time.Time
	topic    string
	payload  string
	retained bool
}

// pubLog is the rig's own record of everything the program publishes, as its
// links made each publication, at the virtual instant it was made.
type pubLog struct {
	r  *relRig
	mu sync.Mutex
	es []pubEntry
}

func watchPublished(t *testing.T, r *relRig) *pubLog {
	t.Helper()
	l := &pubLog{r: r}
	r.observe = func(topic string, payload []byte, retain bool) {
		l.mu.Lock()
		l.es = append(l.es, pubEntry{at: r.vclk.Now(), topic: topic, payload: string(payload), retained: retain})
		l.mu.Unlock()
	}
	return l
}

func (l *pubLog) n() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.es)
}

// live is what was published on the topic from the mark on.
func (l *pubLog) live(from int, topic string) []pubEntry {
	return l.liveTo(from, -1, topic)
}

// liveTo is live up to publication number to (the whole log when negative).
func (l *pubLog) liveTo(from, to int, topic string) []pubEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if to < 0 {
		to = len(l.es)
	}
	var out []pubEntry
	for _, e := range l.es[from:to] {
		if e.topic == topic {
			out = append(out, e)
		}
	}
	return out
}

func (l *pubLog) topicsLive(from int) map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]int{}
	for _, e := range l.es[from:] {
		out[e.topic]++
	}
	return out
}

// lastTo is the last payload on the topic among the first n publications.
func (l *pubLog) lastTo(n int, topic string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := n - 1; i >= 0; i-- {
		if l.es[i].topic == topic {
			return l.es[i].payload, true
		}
	}
	return "", false
}

func (l *pubLog) last(topic string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.es) - 1; i >= 0; i-- {
		if l.es[i].topic == topic {
			return l.es[i].payload, true
		}
	}
	return "", false
}

const (
	programAlertsTopic = "solcharge/load/charger/alerts/attributes"
	programStateTopic  = "solcharge/load/charger/state"
	programFloorA      = 6.0
	programAllowanceA  = 10.0 // the allowance and the forced run, 2300 W
)

const programWindow = "      days: [mon, tue, wed, thu, fri, sat, sun]\n      from: \"00:00\"\n      until: \"00:00\"\n"

// programCfg sets the site up for one kind of load in force all day: none (the
// surplus-only default), a grid allowance of 2300 W, or a forced run at 2300 W.
// The site's import limit is raised for the two that draw from the grid, so the
// limit never cuts what the walk is about.
func programCfg(kind string) func(string) string {
	return func(cfg string) string {
		switch kind {
		case "allowance":
			return strings.Replace(cfg, "  import_limit_w: 500\n", "  import_limit_w: 5000\n", 1) +
				"\nstanding_policy:\n  demands:\n    - name: allow\n      load: charger\n" + programWindow +
				"      minimum_power_w: 2300\n  priority:\n    - {load: charger, demand: allow}\n"
		case "forced":
			return strings.Replace(cfg, "  import_limit_w: 500\n", "  import_limit_w: 5000\n", 1) +
				"\nstanding_policy:\n  forced_runs:\n    - name: force\n      load: charger\n" + programWindow +
				"      power_w: 2300\n  priority:\n    - {load: charger, demand: force}\n"
		}
		return cfg
	}
}

// programConfig is the shipped example as the program reads it, for the values
// a walk judges by: the timings are read from the configuration, never restated.
func programConfig(t *testing.T) *config.Installation {
	t.Helper()
	passwordSet(t)
	inst, code := read(example, io.Discard, io.Discard)
	if inst == nil {
		t.Fatalf("the example is refused: %d", code)
	}
	return inst
}

// cutRun is one run of the program with its broker link cut for a while.
type cutRun struct {
	r    *relRig
	inst *config.Installation
	log  *pubLog
	// t0 is the last site measurement the program handled before the cut; back
	// is the first it handled after the link returned. A reading is stale when
	// it is as old as the bound at a decision, so a cut is judged by the span
	// between those two.
	t0, back time.Time
	sends    []relEvent       // what the program said of its sends from t0 on: a reason to read beside the charger's commands, never proof of one
	cmds     []chargerCommand // the commands the simulated charger received from t0 on
	samples  []relSample
	marked   int // the publisher log's length when the link returned
	cutAt    int // the publisher log's length when the link was cut
	backAt   int // the publisher log's length once the link returned and nothing was in transit, before time moved on
	logOut   string
	// before is what the program had published live by the cut, by topic.
	before map[string]int
}

// runCut plays the program on kind of load with its broker link cut, from the
// last measurement it handled, for span: the next measurement it handles is span
// after that one (the site's measurements come each second). tail is how long
// the run goes on after the link returns.
func runCut(t *testing.T, kind string, span, tail time.Duration) *cutRun {
	t.Helper()
	return runCutWith(t, kind, shortDay().tuning, func(*config.Installation) time.Duration { return span }, tail, nil)
}

// runCutWith is runCut with the span read from the configuration the rig
// wrote, and a hook run as the run begins, before time moves.
func runCutWith(t *testing.T, kind, tuning string, spanOf func(*config.Installation) time.Duration, tail time.Duration, begin func(*relRig)) *cutRun {
	t.Helper()
	r := newRelRig(t, tuning, time.Time{}, relOpt{cuttable: true, cfg: programCfg(kind)})
	c := &cutRun{r: r}
	c.log = watchPublished(t, r)
	r.pubOn = true
	r.step, r.every = time.Second, time.Second
	r.solar = func(time.Time) float64 { return 9000 }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("the check of the charger: exit %d\n%s", code, out)
	}
	inst, code := read(r.path, io.Discard, io.Discard)
	if inst == nil {
		t.Fatalf("the file is refused: %d", code)
	}
	c.inst = inst
	span := spanOf(inst)
	solar := 4400.0 // surplus enough to run the surplus-only load well above its floor
	if kind != "surplus" {
		solar = relHouseW // no surplus: the allowance and the forced run draw from the grid
	}
	r.solar = func(time.Time) float64 { return solar }
	from := len(r.sample)
	var topicsBefore map[string]int
	runCode, logOut, tap := r.control(func() {
		if begin != nil {
			begin(r)
		}
		r.advance(120 * time.Second)
		topicsBefore = c.log.topicsLive(0)
		c.t0 = r.vclk.Now()
		r.cutBroker()
		c.cutAt = c.log.n()
		r.advance(span - time.Second)
		c.marked = c.log.n()
		if c.marked != c.cutAt {
			t.Errorf("%d publications were made while the broker link was cut", c.marked-c.cutAt)
		}
		r.restoreBroker()
		c.backAt = c.log.n()
		r.advance(tail)
	})
	if runCode != exitOK {
		t.Fatalf("the program exited %d:\n%s", runCode, logOut)
	}
	c.logOut, c.samples, c.before = logOut, r.sample[from:], topicsBefore
	for _, k := range chargerCommands(t, r, 0) {
		if k.at.After(c.t0) {
			c.cmds = append(c.cmds, k)
		}
	}
	for _, e := range tap.events() {
		switch {
		case e.kind == "msg" && e.msg.Topic == inst.Site().Grid.Topic && e.at.After(c.t0) && c.back.IsZero():
			c.back = e.at
		case e.kind == "send" && e.at.After(c.t0):
			c.sends = append(c.sends, e)
		}
	}
	if !c.back.Equal(c.t0.Add(span)) {
		t.Fatalf("the first measurement after the cut was handled at %s, want %s after the last before it (%s)", c.back, span, c.t0)
	}
	return c
}

// firstSend is the first program send from t0 on with binding b: the reason the
// program gave, read beside what the charger received, never the proof of it.
func (c *cutRun) firstSend(b core.Binding, pick func(level float64) bool) (time.Time, bool) {
	for _, e := range c.sends {
		if e.p.Binding() == b && pick(e.p.Level()) {
			return e.at, true
		}
	}
	return time.Time{}, false
}

func anyLevel(float64) bool { return true }

// firstReceived is the first command from t0 on the simulated charger received
// at a level for which pick is true, and when.
func (c *cutRun) firstReceived(pick func(level float64) bool) (time.Time, bool) {
	for _, k := range c.cmds {
		if pick(k.level) {
			return k.at, true
		}
	}
	return time.Time{}, false
}

// JRN-OUTAGE-001.C1, OBL-SAFETY-001.C1, DEF-STALE-MEASUREMENT (positive,
// near-miss, boundary): a surplus-only load, with the program's own broker link cut and so no
// measurement arriving, falls to its floor when the last measurement is as old
// as the configured site freshness bound, at that decision and not before; a
// cut one second shorter leaves it as it was, and its command is never held
// down by stale data.
func TestARunWithTheBrokerLinkCutDropsASurplusOnlyLoadToItsFloorAtTheFreshnessBound(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	programRunSlow(t)
	fresh := programConfig(t).Site().Grid.Freshness
	for _, k := range []struct {
		name string
		span time.Duration
		cut  bool
	}{
		{"boundary: the cut spans the bound", fresh, true},
		{"near-miss: a cut one second shorter", fresh - time.Second, false},
		{"positive: a cut well past the bound", fresh + 40*time.Second, true},
	} {
		t.Run(k.name, func(t *testing.T) {
			c := runCut(t, "surplus", k.span, 30*time.Second)
			at, stale := c.firstSend(core.BindingStale, anyLevel)
			if !k.cut {
				if stale {
					t.Fatalf("a cut of %v, one second under the bound, put the load on stale data at %s", k.span, at.Sub(c.t0))
				}
				if len(c.cmds) == 0 {
					t.Fatal("the charger received no command in the run, so what it was held at shows nothing")
				}
				for _, e := range c.cmds {
					if e.level < 16 {
						t.Errorf("at %s the charger received %v A, below the %v A it ran at", e.at.Sub(c.t0), e.level, 16.5)
					}
				}
				return
			}
			if !stale {
				t.Fatalf("a cut of %v put the load on stale data at no decision", k.span)
			}
			if want := c.t0.Add(fresh); !at.Equal(want) {
				t.Errorf("the load first went onto stale data at %s after its last measurement, want %s", at.Sub(c.t0), fresh)
			}
			if got, ok := c.firstReceived(func(l float64) bool { return l <= programFloorA }); !ok || !got.Equal(c.t0.Add(fresh)) {
				t.Errorf("the charger first received a command at its floor at %v (received %v), want %s after the last measurement", got.Sub(c.t0), ok, fresh)
			}
			var held int
			for _, e := range c.cmds {
				if e.at.Before(c.t0.Add(fresh)) && e.level < 16 {
					t.Errorf("at %s, before the bound, the charger received %v A", e.at.Sub(c.t0), e.level)
				}
				if !e.at.Before(c.t0.Add(fresh)) && !e.at.After(c.back) {
					held++
					if e.level > programFloorA {
						t.Errorf("at %s on stale data the charger received %v A, want no more than its floor %v A", e.at.Sub(c.t0), e.level, programFloorA)
					}
				}
			}
			if held == 0 {
				t.Error("the charger received no command on stale data, so its hold there shows nothing")
			}
			// the charger itself is at the floor from then on, until data returns
			for _, s := range c.samples {
				if !s.at.Before(c.t0.Add(fresh+time.Second)) && s.at.Before(c.back) && s.limitA > programFloorA {
					t.Errorf("at %s the charger's limit was %v A, above the floor, on stale data", s.at.Sub(c.t0), s.limitA)
				}
			}
		})
	}
}

// JRN-OUTAGE-001.C1, OBL-SAFETY-001.C12 (positive, near-miss, boundary): the
// surplus-only load at its floor on stale data is stopped when the data has been
// stale for the configured grace, counted from the bound being reached, at that
// decision and not before; a cut one second shorter never stops it.
func TestARunWithTheBrokerLinkCutStopsASurplusOnlyLoadOnceTheStaleGraceHasPassed(t *testing.T) {
	programRunSlow(t)
	site := programConfig(t).Site()
	fresh, grace := site.Grid.Freshness, site.FallbackGrace
	// the stop is what the charger received: a command to no current
	stoppedAt := func(c *cutRun) (time.Time, bool) {
		return c.firstReceived(func(l float64) bool { return l == 0 })
	}
	limitAt := func(c *cutRun, at time.Time) (float64, bool) {
		for _, s := range c.samples {
			if !s.at.Before(at) {
				return s.limitA, true
			}
		}
		return 0, false
	}
	t.Run("boundary: the cut spans the grace", func(t *testing.T) {
		c := runCut(t, "surplus", fresh+grace, 10*time.Second)
		at, ok := stoppedAt(c)
		if !ok {
			t.Fatalf("the charger received no stop for a cut of the bound %v and the stale grace %v", fresh, grace)
		}
		if want := c.t0.Add(fresh + grace); !at.Equal(want) {
			t.Errorf("the charger received its stop %s after the last measurement, want %s", at.Sub(c.t0), fresh+grace)
		}
		if l, ok := limitAt(c, c.t0.Add(fresh+grace-time.Second)); !ok || l != programFloorA {
			t.Errorf("a second before the grace passed the charger's limit was %v A (sampled %v), want its floor %v A", l, ok, programFloorA)
		}
		if l, ok := limitAt(c, c.t0.Add(fresh+grace+time.Second)); !ok || l != 0 {
			t.Errorf("a second after the grace passed the charger's limit was %v A (sampled %v), want it stopped", l, ok)
		}
		if _, stale := c.firstSend(core.BindingStale, func(l float64) bool { return l == 0 }); !stale {
			t.Error("the program gave no stale-data reason for the stop")
		}
	})
	t.Run("near-miss: a cut one second shorter", func(t *testing.T) {
		c := runCut(t, "surplus", fresh+grace-time.Second, 10*time.Second)
		if at, ok := stoppedAt(c); ok {
			t.Fatalf("the charger received a stop %s after the last measurement, inside the stale grace %v", at.Sub(c.t0), grace)
		}
		for _, s := range c.samples {
			if !s.at.Before(c.t0.Add(fresh+time.Second)) && s.at.Before(c.back) && s.limitA != programFloorA {
				t.Errorf("at %s the charger's limit was %v A, want its floor %v A until the grace passes", s.at.Sub(c.t0), s.limitA, programFloorA)
			}
		}
		if _, ok := c.firstReceived(func(l float64) bool { return l <= programFloorA && l > 0 }); !ok {
			t.Error("the charger was never held at its floor, so the near-miss shows nothing")
		}
	})
}

// JRN-OUTAGE-001.C1, OBL-OBJECTIVE-001.C7 (positive, near-miss, boundary): a load
// with a grid allowance, and a load with a forced run in force, keep their draw
// with the program's link cut, through the freshness bound and past the stale
// grace; a cut one second under the bound never puts them on stale data.
func TestARunWithTheBrokerLinkCutKeepsTheDrawOfAnAllowanceAndOfAForcedRun(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	programRunSlow(t)
	for _, kind := range []string{"allowance", "forced"} {
		t.Run(kind, func(t *testing.T) {
			site := programConfig(t).Site()
			fresh, grace := site.Grid.Freshness, site.FallbackGrace
			for _, k := range []struct {
				name  string
				span  time.Duration
				stale bool
			}{
				{"near-miss: one second under the bound", fresh - time.Second, false},
				{"boundary: the bound", fresh, true},
				{"positive: past the stale grace", grace + fresh + 30*time.Second, true},
			} {
				t.Run(k.name, func(t *testing.T) {
					c := runCut(t, kind, k.span, 30*time.Second)
					at, stale := c.firstSend(core.BindingStale, anyLevel)
					if stale != k.stale {
						t.Fatalf("on stale data: %v at %v, want %v", stale, at.Sub(c.t0), k.stale)
					}
					if k.stale && !at.Equal(c.t0.Add(fresh)) {
						t.Errorf("first on stale data %s after its last measurement, want %s", at.Sub(c.t0), fresh)
					}
					if len(c.cmds) == 0 {
						t.Error("the charger received no command in the run")
					}
					for _, e := range c.cmds {
						if e.level != programAllowanceA {
							t.Errorf("at %s the charger received %v A, want its %v A throughout", e.at.Sub(c.t0), e.level, programAllowanceA)
						}
					}
					kept := 0
					for _, s := range c.samples {
						if s.at.Before(c.t0) || s.at.After(c.t0.Add(k.span)) {
							continue
						}
						kept++
						if s.drawW < 2200 || s.drawW > 2400 {
							t.Errorf("at %s the charger drew %.0f W, want its 2300 W", s.at.Sub(c.t0), s.drawW)
						}
					}
					if kept == 0 {
						t.Error("no sample of the charger's draw in the cut")
					}
				})
			}
		})
	}
}

// stallRunOf plays the program steadily on a surplus, then skips the host's clock
// on by gap past the instant its last command lapses plus delta, as a stalled host
// would, and gives the charger's limit at that instant, before any late timer
// runs.
type stallOf struct {
	r            *relRig
	last, lapse  time.Time
	limitAtLapse float64
	commanded    float64
	after        []chargerCommand // the commands the charger received after the stall
	resumed      time.Time
}

type profileCall struct {
	Profile struct {
		Schedule struct {
			Start   string `json:"startSchedule"`
			Periods []struct {
				Limit float64 `json:"limit"`
			} `json:"chargingSchedulePeriod"`
		} `json:"chargingSchedule"`
	} `json:"csChargingProfiles"`
}

// parseProfile reads the start and first limit of a command profile; a profile
// with no start (the fail-safe default the driver installs) is not one.
func parseProfile(t *testing.T, c simcp.Call) (start time.Time, limit float64, ok bool) {
	t.Helper()
	var p profileCall
	if err := json.Unmarshal(c.Payload, &p); err != nil || len(p.Profile.Schedule.Periods) == 0 {
		t.Fatalf("a profile call %s that cannot be read: %v", c.Payload, err)
	}
	if p.Profile.Schedule.Start == "" {
		return time.Time{}, 0, false
	}
	at, err := time.Parse(time.RFC3339Nano, p.Profile.Schedule.Start)
	if err != nil {
		t.Fatalf("the profile's start %q: %v", p.Profile.Schedule.Start, err)
	}
	return at, p.Profile.Schedule.Periods[0].Limit, true
}

// chargerCommand is one limit command the simulated charger itself received,
// at the instant the program timed it (the profile's own start, put on by the
// skew it is back-dated by, which is the program's clock, not the charger's).
type chargerCommand struct {
	at    time.Time
	level float64
}

// chargerCommands are the limit commands the simulated charger received from
// the call with index from on, in order: the proof of what a load was commanded
// is what the charger took, not what the program says it sent.
func chargerCommands(t *testing.T, r *relRig, from int) []chargerCommand {
	t.Helper()
	var out []chargerCommand
	// A command's profile starts the tolerated clock skew, in whole seconds
	// rounded up, before the program sent it; the instant the program timed it
	// is that start plus the same.
	inst, code := read(r.path, io.Discard, io.Discard)
	if inst == nil {
		t.Fatalf("the file is refused: %d", code)
	}
	skew := time.Duration(float64(inst.Load(0).FailSafeAfter) * inst.Tuning().ClockSkewShare)
	back := (skew + time.Second - 1) / time.Second * time.Second
	calls := r.cp.Calls()
	if from > len(calls) {
		from = len(calls)
	}
	for _, c := range calls[from:] {
		if c.Action != "SetChargingProfile" {
			continue
		}
		if st, lv, ok := parseProfile(t, c); ok {
			out = append(out, chargerCommand{at: st.Add(back), level: lv})
		}
	}
	return out
}

// runStall steadies the program on a surplus, then stalls the host for as long as
// it takes the clock to reach delta past the lapse of the last command the
// charger took.
func runStall(t *testing.T, delta time.Duration) *stallOf {
	t.Helper()
	r := newRelRig(t, shortDay().tuning, time.Time{})
	s := &stallOf{r: r}
	r.pubOn = true
	r.step, r.every = time.Second, time.Second
	r.solar = func(time.Time) float64 { return 9000 }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("the check of the charger: exit %d\n%s", code, out)
	}
	inst, code := read(r.path, io.Discard, io.Discard)
	if inst == nil {
		t.Fatalf("the file is refused: %d", code)
	}
	ld := inst.Load(0)
	after := ld.FailSafeAfter
	lapse := (after - time.Duration(float64(after)*inst.Tuning().ClockSkewShare)) / time.Second * time.Second
	runCode, logOut, _ := r.control(func() {
		r.advance(300 * time.Second)
		var lastStart time.Time
		for _, c := range chargerCommands(t, r, 0) {
			lastStart, s.commanded = c.at, c.level
		}
		if s.commanded <= programFloorA {
			t.Fatalf("the charger was commanded %v A, not above its floor: nothing to lapse from", s.commanded)
		}
		s.last, s.lapse = lastStart, lastStart.Add(lapse)
		gap := s.lapse.Add(delta).Sub(r.vclk.Now())
		if gap <= inst.Tuning().DecisionBound {
			t.Fatalf("a stall of %v is not more than the decision bound", gap)
		}
		before := len(r.cp.Calls())
		r.vclk.Skip(gap)
		s.limitAtLapse = r.cp.LimitA() // before the timers that fell due in the gap run late
		r.vclk.Advance(0)
		r.settle()
		s.resumed = r.vclk.Now()
		s.after = chargerCommands(t, r, before)
	})
	if runCode != exitOK {
		t.Fatalf("the program exited %d:\n%s", runCode, logOut)
	}
	return s
}

// OBL-SAFETY-001.C4, DEC-DEVICES-OWN-THEIR-FAIL-SAFE (positive, near-miss,
// boundary): with deciding stalled in a run against the simulated charger, it
// reaches its own fail-safe limit at the lapse of the last command it took, the
// configured fail-safe time less the clock-skew share, in whole seconds, and no
// decision from before the stall sends it a command after; a stall one second
// shorter leaves it at the level it was commanded.
func TestAStallInDecidingLetsTheSimulatedChargersFailSafeEngage(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	programRunSlow(t)
	for _, k := range []struct {
		name  string
		delta time.Duration
		engd  bool
	}{
		{"boundary: the stall reaches the lapse", 0, true},
		{"positive: well past the lapse", 90 * time.Second, true},
		{"near-miss: one second short of the lapse", -time.Second, false},
	} {
		t.Run(k.name, func(t *testing.T) {
			s := runStall(t, k.delta)
			if k.engd && s.limitAtLapse != programFloorA {
				t.Errorf("at the lapse of its last command the charger's limit is %v A, want its fail-safe %v A", s.limitAtLapse, programFloorA)
			}
			if !k.engd && s.limitAtLapse != s.commanded {
				t.Errorf("one second before the lapse the charger's limit is %v A, want the %v A commanded", s.limitAtLapse, s.commanded)
			}
			for _, c := range s.after {
				start, level := c.at, c.level
				if !start.After(s.last) {
					t.Errorf("a command timed %s, no later than the last one before the stall (%s), was sent after it: a decision from before the stall", start, s.last)
				}
				if start.Before(s.resumed) {
					t.Errorf("a command timed %s, before the clock resumed at %s, was sent after the stall", start, s.resumed)
				}
				if level > programFloorA {
					t.Errorf("after the stall the charger was sent %v A before any measurement came", level)
				}
			}
		})
	}
}

// unconfirmedRun is one run of the program against a charger whose clock is far
// enough from the system's that its fail-safe cannot be confirmed, from its link
// being established until confirmedAt (zero: never), when the charger's clock is
// put right and it sends a timestamp.
type unconfirmedRun struct {
	r       *relRig
	t0      time.Time // the instant the link was established
	confirm time.Duration
	fix     time.Duration // the offset from t0 at which the charger confirmed, -1 for never
	// alertAt is the offset from t0 at which the alert was first published,
	// -1 for never.
	alertAt time.Duration
	cmds    []chargerCommand // the commands the simulated charger received on the link
	samples []relSample
	log     *pubLog
}

// alertedAtConfirm: the alert came at the confirmation time from the charger's
// first call, to within the virtual clock's first step (the run's origin is that
// call; the program counts from its own, slightly later, link report).
func (u *unconfirmedRun) alertedAtConfirm() bool {
	return u.alertAt >= u.confirm && u.alertAt < u.confirm+time.Millisecond
}

func runUnconfirmed(t *testing.T, fixAt func(confirm time.Duration) time.Duration, total func(confirm time.Duration) time.Duration) *unconfirmedRun {
	t.Helper()
	r := newRelRig(t, shortDay().tuning, time.Time{})
	u := &unconfirmedRun{r: r, alertAt: -1}
	log := watchPublished(t, r)
	u.log = log
	r.pubOn = true
	r.step, r.every = time.Second, time.Second
	r.solar = func(time.Time) float64 { return 9000 }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("the check of the charger: exit %d\n%s", code, out)
	}
	inst, code := read(r.path, io.Discard, io.Discard)
	if inst == nil {
		t.Fatalf("the file is refused: %d", code)
	}
	u.confirm = inst.Load(0).FailSafeConfirmTime
	fix, end := fixAt(u.confirm), total(u.confirm)
	u.fix = fix
	r.cp.SetClockSkew(time.Hour) // far beyond what is tolerated
	from, callsFrom := len(r.sample), len(r.cp.Calls())
	runCode, logOut, _ := r.control(func() {
		r.settle()
		// The link is established as time first moves; the run's seconds
		// are counted from that establishment, as the program counts the
		// time to confirm, so each decision lands on a whole second of it.
		r.advance(time.Nanosecond)
		var link time.Time
		for _, e := range r.tap.events() {
			if e.kind == "report" && !e.rep.Link.IsZero() {
				link = e.rep.Link
			}
		}
		if link.IsZero() {
			t.Fatal("no report of the charger carried the instant its link was established")
		}
		if d := link.Sub(r.vclk.Now()); d > 0 {
			r.advance(d)
		}
		// The origin is the charger's own side of it: the instant of the first
		// call the simulated charger took from the program on this link.
		calls := r.cp.Calls()
		if len(calls) <= callsFrom {
			t.Fatal("the simulated charger took no call from the program once the link was up")
		}
		if d := calls[callsFrom].At.Sub(link); d < -time.Second || d > time.Second {
			t.Fatalf("the charger's first call (%s) is not at the link's establishment (%s)", calls[callsFrom].At, link)
		}
		u.t0 = calls[callsFrom].At
		if r.vclk.Now().After(link) {
			t.Fatalf("the clock (%s) is past the link's establishment (%s)", r.vclk.Now(), link)
		}
		for at := time.Duration(0); at < end; at += time.Second {
			if fix >= 0 && at == fix {
				r.cp.SetClockSkew(0)
				r.cp.SampleNow()
				r.settle()
			}
			if at > 0 {
				r.advance(time.Second)
			}
			if u.alertAt < 0 {
				for _, e := range log.live(0, programAlertsTopic) {
					if strings.Contains(e.payload, "fail-safe-unconfirmed") {
						u.alertAt = e.at.Sub(u.t0)
						break
					}
				}
			}
		}
	})
	if runCode != exitOK {
		t.Fatalf("the program exited %d:\n%s", runCode, logOut)
	}
	u.samples = r.sample[from:]
	u.cmds = chargerCommands(t, r, callsFrom)
	return u
}

// OBL-SAFETY-001.C10, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR (positive,
// near-miss, boundary): a charger whose fail-safe cannot be confirmed is
// commanded at no more than its floor throughout, and the program publishes the
// fail-safe-unconfirmed alert at the configured confirmation time after the link
// was established, not a second before it.
func TestAnUnconfirmedFailSafeIsReportedAtTheConfirmationTimeAndTheLoadHeldAtItsFloor(t *testing.T) {
	programRunSlow(t)
	u := runUnconfirmed(t, func(time.Duration) time.Duration { return -1 }, func(c time.Duration) time.Duration { return c + 30*time.Second })
	if !u.alertedAtConfirm() {
		t.Errorf("the alert was published %v after the link was established, want %v", u.alertAt, u.confirm)
	}
	u.judgeHeld(t, func(time.Duration) bool { return true })
}

// OBL-SAFETY-001.C10, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR (near-miss and
// boundary): a charger that confirms one second before the confirmation time
// raises no alert and is released above its floor; one that confirms one
// second after it is reported at it.
func TestAFailSafeConfirmedInTimeRaisesNoAlertAndReleasesTheLoad(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	programRunSlow(t)
	t.Run("near-miss: confirmed one second before the time", func(t *testing.T) {
		u := runUnconfirmed(t, func(c time.Duration) time.Duration { return c - time.Second }, func(c time.Duration) time.Duration { return c + 60*time.Second })
		if u.alertAt >= 0 {
			t.Errorf("the alert was published %v after the link, though the fail-safe was confirmed one second before %v", u.alertAt, u.confirm)
		}
		u.judgeHeld(t, func(rel time.Duration) bool { return rel < u.fix })
		u.judgeReleased(t, func(rel time.Duration) bool { return rel >= u.fix })
	})
	t.Run("boundary: confirmed one second past the time, held through it and cleared after", func(t *testing.T) {
		u := runUnconfirmed(t, func(c time.Duration) time.Duration { return c + time.Second }, func(c time.Duration) time.Duration { return c + 60*time.Second })
		if !u.alertedAtConfirm() {
			t.Errorf("confirmed one second after the time, the alert was published at %v, want %v", u.alertAt, u.confirm)
		}
		u.judgeHeld(t, func(rel time.Duration) bool { return rel < u.fix })
		if last, ok := u.log.last(programAlertsTopic); !ok || strings.Contains(last, "fail-safe-unconfirmed") {
			t.Errorf("after the charger confirmed, the load's alerts were %q, want the alert cleared", last)
		}
		u.judgeReleased(t, func(rel time.Duration) bool { return rel >= u.fix })
	})
}

// judgeHeld judges the hold from what the simulated charger received: of the
// commands it received at an offset from its first call for which held is true,
// none is above the floor, and there is at least one such command, so the hold
// is shown by something received.
func (u *unconfirmedRun) judgeHeld(t *testing.T, held func(rel time.Duration) bool) {
	t.Helper()
	n := 0
	for _, c := range u.cmds {
		rel := c.at.Sub(u.t0)
		if !held(rel) {
			continue
		}
		n++
		if c.level > programFloorA {
			t.Errorf("at %s the charger received %v A, above its floor %v A, before its fail-safe was confirmed", rel, c.level, programFloorA)
		}
	}
	if n == 0 {
		t.Error("the charger received no command while it was to be held, so its hold shows nothing")
	}
}

// judgeReleased judges the release: the charger received at least one command
// above its floor at an offset for which released is true.
func (u *unconfirmedRun) judgeReleased(t *testing.T, released func(rel time.Duration) bool) {
	t.Helper()
	for _, c := range u.cmds {
		if released(c.at.Sub(u.t0)) && c.level > programFloorA {
			return
		}
	}
	t.Error("the charger received no command above its floor once its fail-safe was confirmed")
}

// energyTopics are the published energy figures of the load, by class.
var energyClasses = []string{"solar", "intended_import", "other_import"}

// energyPoint is one instant at which the program had published the load's
// energy: today's and the total, summed over the classes, with the cumulative
// energy the simulated charger last reported by then.
type energyPoint struct {
	at           time.Time
	today, total float64
	byClass      [3]float64 // total
	register     float64
	registerAt   time.Time
}

// energyPoints reads what the program published about the load's energy, one
// point for each instant it published any of it, from the first instant all six
// figures were known.
func energyPoints(t *testing.T, l *pubLog, loadName string, metered []simcp.Metering) []energyPoint {
	t.Helper()
	get := func(s string) (float64, bool) {
		var v float64
		if _, err := fmt.Sscanf(s, "%g", &v); err != nil {
			return 0, false
		}
		return v, true
	}
	topic := func(class, span string) string {
		return "solcharge/load/" + loadName + "/" + class + "_" + span + "_wh"
	}
	have := map[string]float64{}
	var out []energyPoint
	l.mu.Lock()
	es := append([]pubEntry(nil), l.es...)
	l.mu.Unlock()
	for i := 0; i < len(es); {
		j, changed := i, false
		for ; j < len(es) && es[j].at.Equal(es[i].at); j++ {
			for _, c := range energyClasses {
				for _, span := range []string{"today", "total"} {
					if es[j].topic == topic(c, span) {
						v, ok := get(es[j].payload)
						if !ok {
							t.Fatalf("%s published %q, not a number", es[j].topic, es[j].payload)
						}
						have[es[j].topic], changed = v, true
					}
				}
			}
		}
		at := es[i].at
		i = j
		if !changed || len(have) < 6 {
			continue
		}
		p := energyPoint{at: at}
		for k, c := range energyClasses {
			p.today += have[topic(c, "today")]
			p.byClass[k] = have[topic(c, "total")]
			p.total += p.byClass[k]
		}
		for _, m := range metered {
			if m.At.After(at) {
				break
			}
			p.register, p.registerAt = m.EnergyWh, m.At
		}
		if p.registerAt.IsZero() {
			continue
		}
		out = append(out, p)
	}
	return out
}

// programEnergyDay is a played day with a standing allowance, so the day has
// solar, intended import and other load-caused import in it, across local
// midnight and a restart of the program.
func programEnergyDay(t *testing.T) (*playedDay, *pubLog) {
	t.Helper()
	var log *pubLog
	day := accountingShortDay()
	day.opts = []relOpt{{cfg: programCfg("allowance")}}
	day.onRig = func(r *relRig) { log = watchPublished(t, r) }
	return playReleaseDay(t, day), log
}

const (
	// registerStepWh is the simulated charger's cumulative register: whole
	// watt-hours. publishedRoundingWh is the most two published sums of the
	// three classes, each class rounded to a tenth, can differ from the unrounded
	// ones. Together they are how far two published sums may differ from the
	// register's own increase, a tolerance of this test, not a site setting.
	registerStepWh      = 1.0
	publishedRoundingWh = 0.3
)

// registerAgreement judges a published sum's departure from the register's
// increase: within one step of the register, and the rounding of what is published.
func registerAgreement(devWh float64) error {
	if tol := registerStepWh + publishedRoundingWh; math.Abs(devWh) > tol+1e-9 {
		return fmt.Errorf("%.2f Wh from the register's increase, more than one step (%.1f Wh) and the published rounding (%.1f Wh)", devWh, registerStepWh, publishedRoundingWh)
	}
	return nil
}

// REQ-UNOBSERVED-ENERGY-001.C1, REQ-IMPORT-CONSERVATION-001.C1 (positive,
// near-miss, boundary): the judgement of a published sum against the register is
// exact at one step and the rounding, and refuses a hundredth beyond it.
func TestRegisterAgreementIsJudgedAtOneStepAndTheRounding(t *testing.T) {
	for _, c := range []struct {
		dev float64
		ok  bool
	}{{0, true}, {0.9, true}, {1.3, true}, {-1.3, true}, {1.31, false}, {-1.31, false}, {2, false}} {
		if err := registerAgreement(c.dev); (err == nil) != c.ok {
			t.Errorf("%.2f Wh: %v, want ok %v", c.dev, err, c.ok)
		}
	}
}

// JRN-REVIEW-ENERGY-001.C2, REQ-IMPORT-CONSERVATION-001.C1, .C2, .C3,
// REQ-UNOBSERVED-ENERGY-001.C1, REQ-RECORDS-PERSIST-001.C2: over a played day
// with solar, intended import and other load-caused import, the load's published
// solar, intended-import and other-import figures add up to the energy the
// simulated charger's register last reported, to within one step of it, at every
// instant its reading is the one just taken, across local midnight and across a
// restart of the program; today's figures are the day's share of the total, and
// the two days' shares add up to the total's change across midnight.
func TestThePublishedEnergyClassesAddUpToTheSimulatedMetersEnergyAcrossMidnightAndARestart(t *testing.T) {
	programRunSlow(t)
	p, log := programEnergyDay(t)
	// The commissioning check's start is the program's last first call on a
	// fresh link before the first run's (the configuration read that opens a
	// link): the register's reading at that instant is the ledger's start.
	run1 := p.tap1.events()[0].at
	var checkAt time.Time
	for _, c := range p.r.cp.Calls() {
		if c.Action == "GetConfiguration" && c.At.Before(run1) {
			checkAt = c.At
		}
	}
	judgeLoadEnergy(t, p, log, "charger", p.r.cp.Metered(), peakDrawW(p.r.sample), checkAt)
}

// judgeLoadEnergy judges what the program published of one load's energy
// against the energy that load's own simulated meter reported, over a played
// day: at every instant its reading is the one just taken, across local
// midnight and a restart of the program. checkAt is the instant the load's
// commissioning check began, the register's reading at which is the ledger's
// start.
func judgeLoadEnergy(t *testing.T, p *playedDay, log *pubLog, loadName string, readings []simcp.Metering, peakW float64, checkAt time.Time) {
	t.Helper()
	pts := energyPoints(t, log, loadName, readings)
	restart := p.r.marks["restart"]
	// The ledger persists across processes through the state file; it starts at
	// the register's reading at the start of the commissioning check, and the
	// energy the check itself drew is inside the total
	// (DEC-LOAD-ENERGY-FOLLOWS-DEVICE-METER). off is that start, one stated
	// figure for the day: fitted at the first applied point as the register less
	// the total, and required to equal the register's reading at the start of the
	// commissioning check (the ledger's first reading), within one register step
	// and the rounding. The register's earlier 0 Wh reading predates the ledger
	// and is outside the total.
	run1 := p.tap1.events()[0].at
	var ledgerFrom []energyPoint
	for _, e := range pts {
		if e.at.After(run1) {
			ledgerFrom = append(ledgerFrom, e)
		}
	}
	pts = ledgerFrom
	off, found := 0.0, false
	for _, e := range pts {
		if e.at.Equal(e.registerAt) {
			off, found = e.register-e.total, true
			break
		}
	}
	if !found {
		t.Fatal("the first run applied no register report")
	}
	if len(readings) == 0 {
		t.Fatal("the simulated register gave no reading")
	}
	if checkAt.IsZero() {
		t.Fatal("the load's commissioning check began at no instant the run can find")
	}
	start, seen := 0.0, false
	for _, m := range readings {
		if m.At.After(checkAt) {
			break
		}
		start, seen = m.EnergyWh, true
	}
	if !seen {
		t.Fatalf("the simulated register gave no reading by the start of the commissioning check at %s", checkAt)
	}
	if math.Abs(off-start) > registerStepWh+publishedRoundingWh+1e-9 {
		t.Fatalf("the ledger's start fitted at %.1f Wh is not the register's reading of %.1f Wh at the start of the commissioning check (%.1f Wh apart): the check's own energy is missing from the total", off, start, off-start)
	}
	interval := p.tuning.StateWriteInterval
	var before, after, acrossMidnight, applied, appliedAfterMidnight int
	var pre, post *energyPoint    // the last point before the restart, the first at it
	runStarted := map[bool]bool{} // by "after the restart": its first applied report has come
	postApplied := false
	for i := range pts {
		e := pts[i]
		afterRestart := !e.at.Before(restart)
		if afterRestart && post == nil {
			post = &pts[i]
			if i > 0 {
				pre = &pts[i-1]
			}
		}
		if afterRestart && post == &pts[i] {
			continue // judged on its own below
		}
		isApplied := e.at.Equal(e.registerAt)
		if isApplied {
			runStarted[afterRestart] = true
		}
		if !runStarted[afterRestart] {
			continue // no register reading in this run yet
		}
		over := e.total - (e.register - off)
		if isApplied {
			applied++
			if err := registerAgreement(over); err != nil {
				t.Errorf("at %s the published classes %v sum to %.1f Wh, the register reading %.1f Wh less the ledger's start %.1f: %v", e.at.Format("15:04:05"), e.byClass, e.total, e.register, off, err)
			}
			if afterRestart && !postApplied {
				postApplied = true
			}
			// today's figures against the register's rise since local midnight
			if midnight := time.Date(2027, 3, 28, 0, 0, 0, 0, time.UTC); e.at.After(midnight) {
				appliedAfterMidnight++
				// the register's last reading before midnight is up to its
				// reporting period old, so the rise since then overstates the
				// day's by at most what the load could draw in that time
				var atMidnight float64
				var readAt time.Time
				for _, m := range readings {
					if m.At.After(midnight) {
						break
					}
					atMidnight, readAt = m.EnergyWh, m.At
				}
				rise := e.register - atMidnight
				if dev, slack := e.today-rise, peakW*midnight.Sub(readAt).Hours(); dev > registerStepWh+publishedRoundingWh || dev < -(slack+registerStepWh+publishedRoundingWh) {
					t.Errorf("at %s today's classes sum to %.1f Wh, the register's rise since its last reading before local midnight is %.1f Wh (at most %.1f Wh of it before midnight)", e.at.Format("15:04:05"), e.today, rise, slack)
				}
			}
		} else if afterRestart && !postApplied {
			continue
		} else if drawn := peakW * e.at.Sub(e.registerAt).Hours(); over < -(registerStepWh+publishedRoundingWh) || over > drawn+registerStepWh+publishedRoundingWh {
			t.Errorf("at %s the published classes sum to %.1f Wh, %.1f Wh from the register's reading of %v ago, at most %.1f Wh drawn since", e.at.Format("15:04:05"), e.total, over, e.at.Sub(e.registerAt), drawn)
		}
		if !afterRestart {
			before++
		} else {
			after++
		}
		if e.at.After(time.Date(2027, 3, 27, 23, 59, 0, 0, time.UTC)) && e.at.Before(time.Date(2027, 3, 28, 0, 1, 0, 0, time.UTC)) {
			acrossMidnight++
		}
	}
	if applied < 20 || before < 10 || after < 10 || acrossMidnight < 3 {
		t.Errorf("the day has %d applied reports, %d points judged before the restart, %d after it and %d about midnight", applied, before, after, acrossMidnight)
	}
	if appliedAfterMidnight < 5 {
		t.Errorf("only %d applied register reports after local midnight were checked against today's figure", appliedAfterMidnight)
	}
	// the restart may lose no more than the interval's draw, and the lost
	// energy does not come back as solar
	if pre == nil || post == nil {
		t.Fatal("the day has no points either side of the restart")
	}
	if lost := pre.total - post.total; lost > peakW*interval.Hours() {
		t.Errorf("the restart took the published total from %.1f to %.1f Wh, %.1f Wh lost, more than %v of draw (%.1f Wh)", pre.total, post.total, lost, interval, peakW*interval.Hours())
	}
	if post.byClass[0] > pre.byClass[0]+publishedRoundingWh {
		t.Errorf("the solar total rose over the restart, %.1f to %.1f Wh", pre.byClass[0], post.byClass[0])
	}
	// today's figures, a day's share of the total: the total less today's is
	// the energy of the days before, which only changes at local midnight, by
	// the day that ended
	var prev energyPoint
	var share0 float64
	midnights := 0
	for _, e := range pts {
		if !e.at.After(p.start.At) {
			continue
		}
		share := e.total - e.today
		switch {
		case prev.at.IsZero():
			share0 = share
		case e.today < prev.today-1 && e.total >= prev.total-1:
			midnights++
			grew := share - share0
			if drawn := peakW * e.at.Sub(prev.at).Hours(); grew < prev.today-publishedRoundingWh || grew > prev.today+drawn+publishedRoundingWh {
				t.Errorf("the days before grew by %.1f Wh at midnight, want the %.1f Wh last published for the day and at most %.1f Wh more", grew, prev.today, drawn)
			}
			share0 = share
		default:
			if ref := share0; math.Abs(share-ref) > 2*publishedRoundingWh && e.total >= prev.total-1 {
				t.Errorf("at %s the energy of the earlier days moved by %.1f Wh with no midnight", e.at.Format("15:04:05"), share-ref)
			}
		}
		prev = e
	}
	if midnights != 1 {
		t.Fatalf("the day showed %d local midnights, want one", midnights)
	}
	last := pts[len(pts)-1]
	for k, c := range energyClasses {
		if last.byClass[k] <= 0 {
			t.Errorf("the %s class was %v Wh in total over the day: the day does not exercise it", c, last.byClass[k])
		}
	}
}

// JRN-OUTAGE-001.C1 (extension 2a: the home-automation state is caught up on
// recovery), REQ-HA-UNAVAILABLE-001.C3 (positive, boundary): with the program's
// broker link back after a cut, it publishes the load's state, the load's alerts
// and the site's alerts again as the link returns, before time moves on to any
// decision that could have changed them; the alert in force is among them
// unchanged across the cut, and nothing was published while the link was down.
func TestARunWithTheBrokerLinkBackPublishesStateAndAlertsAgain(t *testing.T) {
	programRunSlow(t)
	confirm := programConfig(t).Load(0).FailSafeConfirmTime
	// the charger's clock is far off, so its fail-safe alert is in force across the cut
	c := runCutWith(t, "surplus", shortDay().tuning, func(*config.Installation) time.Duration { return 30 * time.Second }, 20*time.Second, func(r *relRig) {
		r.cp.SetClockSkew(time.Hour)
		r.advance(confirm + 5*time.Second)
	})
	topics := []string{programStateTopic, programAlertsTopic, "solcharge/load/charger/alerts", "solcharge/site/alerts/attributes", "solcharge/site/alerts"}
	for _, topic := range topics {
		if c.before[topic] == 0 {
			t.Errorf("%s was never published before the cut, so republishing it shows nothing", topic)
		}
		if n := len(c.log.liveTo(c.marked, c.backAt, topic)); n == 0 {
			t.Errorf("%s was not published again as the broker link returned, before time moved on", topic)
		}
	}
	// the alert in force is the same payload across the cut, so only a
	// republish on return, not a changed decision, puts it out again
	wasInForce, ok := c.log.lastTo(c.cutAt, programAlertsTopic)
	if !ok || !strings.Contains(wasInForce, "fail-safe-unconfirmed") {
		t.Fatalf("the load's alerts at the cut were %q, want the fail-safe alert in force", wasInForce)
	}
	for _, e := range c.log.liveTo(c.marked, c.backAt, programAlertsTopic) {
		if e.payload != wasInForce {
			t.Errorf("the load's alerts as the link returned were %q, want %q as at the cut", e.payload, wasInForce)
		}
	}
	last, ok := c.log.last(programAlertsTopic)
	if !ok || !strings.Contains(last, "fail-safe-unconfirmed") {
		t.Errorf("the load's alerts after the link returned were %q, want the fail-safe alert still in force", last)
	}
	if n, _ := c.log.last("solcharge/load/charger/alerts"); n != "1" {
		t.Errorf("the load's alert count after the link returned was %q, want 1", n)
	}
}

// JRN-OUTAGE-001.C1, OBL-SAFETY-001.C7, REQ-START-SUSTAINED-001,
// REQ-START-SUSTAINED-001.C1 (positive, near-miss, boundary): a
// surplus-only load the cut stopped, a cut at least as long as the stale bound,
// the stale grace and the configured minimum off hold, starts again once surplus
// has lasted the configured start time from the link's return, at that decision
// and not before.
func TestARunWithTheBrokerLinkBackStartsASurplusOnlyLoadOnceSurplusHasLastedTheStartTime(t *testing.T) {
	programRunSlow(t)
	// a start time longer than the rise evidence the example's short tuning
	// asks, so the start time alone decides when the load starts again
	tuning := strings.Replace(shortDay().tuning, "start_time: 20s", "start_time: 40s", 1)
	c := runCutWith(t, "surplus", tuning, func(inst *config.Installation) time.Duration {
		site, tune := inst.Site(), inst.Tuning()
		return site.Grid.Freshness + site.FallbackGrace + tune.MinOffHold + 10*time.Second
	}, 120*time.Second, nil)
	tune := c.inst.Tuning()
	startAt := c.back.Add(tune.StartTime)
	var started time.Time
	for _, e := range c.cmds {
		if !e.at.Before(c.back) && e.level > 0 {
			started = e.at
			break
		}
	}
	if started.IsZero() {
		t.Fatalf("the load was not started again within %v of the link returning", 120*time.Second)
	}
	if !started.Equal(startAt) {
		t.Errorf("the load was started %v after the link returned, want the start time %v", started.Sub(c.back), tune.StartTime)
	}
	for _, e := range c.cmds {
		if !e.at.Before(c.back) && e.at.Before(startAt) && e.level > 0 {
			t.Errorf("at %v after the link returned, inside the start time %v, the charger received %v A", e.at.Sub(c.back), tune.StartTime, e.level)
		}
	}
	var drawing, idle int
	for _, s := range c.samples {
		switch {
		case !s.at.Before(c.back) && s.at.Before(startAt) && s.drawW > 0:
			t.Errorf("at %v after the link returned the charger drew %.0f W before the start time %v", s.at.Sub(c.back), s.drawW, tune.StartTime)
		case !s.at.Before(c.back) && s.at.Before(startAt):
			idle++
		case s.at.After(startAt.Add(5*time.Second)) && s.drawW > relFloorW:
			drawing++
		}
	}
	if idle == 0 || drawing == 0 {
		t.Errorf("the charger was seen idle %d times before the start time and drawing %d times after it", idle, drawing)
	}
}
