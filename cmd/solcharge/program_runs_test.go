package main

import (
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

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

// pubLog is the rig's own reader of everything the program publishes, on the
// broker's side of the path the program's links take, in arrival order.
type pubLog struct {
	r  *relRig
	mu sync.Mutex
	es []pubEntry
}

func watchPublished(t *testing.T, r *relRig) *pubLog {
	t.Helper()
	l := &pubLog{r: r}
	c := mqtt.NewClient(mqtt.NewClientOptions().AddBroker(r.b.URL).SetClientID("program-runs-watch").SetCleanSession(true))
	if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the reader cannot connect")
	}
	t.Cleanup(func() { c.Disconnect(100) })
	tok := c.Subscribe("solcharge/#", 1, func(_ mqtt.Client, m mqtt.Message) {
		l.mu.Lock()
		l.es = append(l.es, pubEntry{at: r.vclk.Now(), topic: m.Topic(), payload: string(m.Payload()), retained: m.Retained()})
		l.mu.Unlock()
	})
	if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatalf("the reader cannot subscribe: %v", tok.Error())
	}
	return l
}

func (l *pubLog) n() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.es)
}

// live is what was published, not replayed from the broker's retained copy,
// from the mark on.
func (l *pubLog) live(from int, topic string) []pubEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []pubEntry
	for _, e := range l.es[from:] {
		if e.topic == topic && !e.retained {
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
		if !e.retained {
			out[e.topic]++
		}
	}
	return out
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
	sends    []relEvent // the commands the load received from t0 on
	samples  []relSample
	marked   int // the publisher log's length when the link returned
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
	return runCutWith(t, kind, func(*config.Installation) time.Duration { return span }, tail, nil)
}

// runCutWith is runCut with the span read from the configuration the rig
// wrote, and a hook run as the run begins, before time moves.
func runCutWith(t *testing.T, kind string, spanOf func(*config.Installation) time.Duration, tail time.Duration, begin func(*relRig)) *cutRun {
	t.Helper()
	r := newRelRig(t, shortDay().tuning, time.Time{}, relOpt{cuttable: true, cfg: programCfg(kind)})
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
		r.advance(span - time.Second)
		r.restoreBroker()
		c.marked = c.log.n()
		r.advance(tail)
	})
	if runCode != exitOK {
		t.Fatalf("the program exited %d:\n%s", runCode, logOut)
	}
	c.logOut, c.samples, c.before = logOut, r.sample[from:], topicsBefore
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

// firstSend is the first command from t0 on with binding b, and its level.
func (c *cutRun) firstSend(b core.Binding, pick func(level float64) bool) (time.Time, bool) {
	for _, e := range c.sends {
		if e.p.Binding() == b && pick(e.p.Level()) {
			return e.at, true
		}
	}
	return time.Time{}, false
}

func anyLevel(float64) bool { return true }

// JRN-OUTAGE-001.C1, REQ-FRESHNESS-001.C2 (positive, near-miss, boundary): a
// surplus-only load, with the program's own broker link cut and so no
// measurement arriving, falls to its floor when the last measurement is as old
// as the configured site freshness bound, at that decision and not before; a
// cut one second shorter leaves it as it was, and its command is never held
// down by stale data.
func TestARunWithTheBrokerLinkCutDropsASurplusOnlyLoadToItsFloorAtTheFreshnessBound(t *testing.T) {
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
				for _, e := range c.sends {
					if e.p.Level() < 16 {
						t.Errorf("at %s the load was commanded %v A, below the %v A it ran at", e.at.Sub(c.t0), e.p.Level(), 16.5)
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
			for _, e := range c.sends {
				if e.at.Before(c.t0.Add(fresh)) && e.p.Level() < 16 {
					t.Errorf("at %s, before the bound, the load was commanded %v A", e.at.Sub(c.t0), e.p.Level())
				}
				if e.p.Binding() == core.BindingStale && e.p.Level() != programFloorA && e.p.Level() != 0 {
					t.Errorf("at %s on stale data the load was commanded %v A, want its floor %v A", e.at.Sub(c.t0), e.p.Level(), programFloorA)
				}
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

// JRN-OUTAGE-001.C1, REQ-FRESHNESS-001.C2 (positive, near-miss, boundary): the
// surplus-only load at its floor on stale data is stopped when the data has been
// stale for the configured grace, counted from the bound being reached, at that
// decision and not before; a cut one second shorter never stops it.
func TestARunWithTheBrokerLinkCutStopsASurplusOnlyLoadOnceTheStaleGraceHasPassed(t *testing.T) {
	programRunSlow(t)
	site := programConfig(t).Site()
	fresh, grace := site.Grid.Freshness, site.FallbackGrace
	stoppedAt := func(c *cutRun) (time.Time, bool) {
		return c.firstSend(core.BindingStale, func(l float64) bool { return l == 0 })
	}
	t.Run("boundary: the cut spans the grace", func(t *testing.T) {
		c := runCut(t, "surplus", fresh+grace, 10*time.Second)
		at, ok := stoppedAt(c)
		if !ok {
			t.Fatalf("the load was not stopped by a cut of the bound %v and the stale grace %v", fresh, grace)
		}
		if want := c.t0.Add(fresh + grace); !at.Equal(want) {
			t.Errorf("the load was stopped %s after its last measurement, want %s", at.Sub(c.t0), fresh+grace)
		}
	})
	t.Run("near-miss: a cut one second shorter", func(t *testing.T) {
		c := runCut(t, "surplus", fresh+grace-time.Second, 10*time.Second)
		if at, ok := stoppedAt(c); ok {
			t.Fatalf("the load was stopped %s after its last measurement, inside the stale grace %v", at.Sub(c.t0), grace)
		}
		if _, ok := c.firstSend(core.BindingStale, anyLevel); !ok {
			t.Error("the load was never put on stale data, so the near-miss shows nothing")
		}
	})
}

// JRN-OUTAGE-001.C1, OBL-SAFETY-001.C12 (positive, near-miss, boundary): a load
// with a grid allowance, and a load with a forced run in force, keep their draw
// with the program's link cut, through the freshness bound and past the stale
// grace; a cut one second under the bound never puts them on stale data.
func TestARunWithTheBrokerLinkCutKeepsTheDrawOfAnAllowanceAndOfAForcedRun(t *testing.T) {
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
					for _, e := range c.sends {
						if e.p.Level() != programAllowanceA {
							t.Errorf("at %s the load was commanded %v A, want its %v A throughout", e.at.Sub(c.t0), e.p.Level(), programAllowanceA)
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
	after        []simcp.Call
	resumed      time.Time
}

func (c *stallOf) callsAfter(t time.Time) (n int) {
	for _, k := range c.after {
		if k.Action == "SetChargingProfile" {
			n++
		}
	}
	return n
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
		for _, c := range r.cp.Calls() {
			if c.Action == "SetChargingProfile" {
				if st, lv, ok := parseProfile(t, c); ok {
					lastStart, s.commanded = st, lv
				}
			}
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
		s.after = r.cp.Calls()[before:]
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
				if c.Action != "SetChargingProfile" {
					continue
				}
				start, level, ok := parseProfile(t, c)
				if !ok {
					continue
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
